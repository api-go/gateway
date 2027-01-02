package gateway

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/api-go/cast"
	"github.com/api-go/discover"
)

type Layer4Rule struct {
	SocksUDP                                      bool
	Label, App, Port, Target, Algorithm, Affinity string
	Enabled                                       bool
	Allow                                         []string
	Limit, IdleSeconds, DialSeconds               int
}
type Layer4Version struct {
	Key     string // Empty in snapshots created before listener edits were supported.
	Version int64
	Rule    Layer4Rule
}
type Layer4Record struct {
	DraftKey          string // Empty keeps the published protocol and port.
	Revision, Version int64
	Draft             Layer4Rule
	Current           *Layer4Rule
	History           []Layer4Version
}
type Layer4Change struct {
	Key, DraftKey, Action string
	Revision, Version     int64
	Rule                  Layer4Rule
}
type Layer4Status struct {
	Key, Address                                                   string
	Version, Active, Accepted, Rejected, Failed, BytesIn, BytesOut int64
}
type streamStats struct {
	active, accepted, rejected, failed, in, out atomic.Int64
}
type streamRule struct {
	owner   *Manager
	rule    Layer4Rule
	version int64
	allowed []netip.Prefix
	cursor  atomic.Uint64
	mu      sync.Mutex
	load    map[string]int
}

var streamKey = regexp.MustCompile("^(tcp|udp)/[1-9][0-9]{0,4}$")

func validStreamKey(key string) bool {
	_, port, _ := strings.Cut(key, "/")
	return streamKey.MatchString(key) && cast.Int(port) <= 65535
}
func transportKey(network, addr string) string {
	_, port, _ := net.SplitHostPort(addr)
	return network + "/" + port
}

// Translate legacy split application/port fields only at the runtime edge.
// Stored drafts and rollback history keep their original wire representation.
func compileStream(key string, r Layer4Rule, version int64) (*streamRule, error) {
	if !validStreamKey(key) || len(r.Label) > 128 {
		return nil, errors.New("无效的监听标识或名称")
	}
	network, _, _ := strings.Cut(key, "/")
	if r.Target != "" {
		if r.App != "" || r.Port != "" {
			return nil, errors.New("只能指定一个转发目标")
		}
		if scheme, addr, url := strings.Cut(r.Target, "://"); url {
			if scheme == "socks5" && network == "tcp" {
				r.SocksUDP = true
			} else if scheme != network {
				return nil, errors.New("目标地址协议与监听不匹配")
			}
			if !forwardEndpoint(addr) {
				return nil, errors.New("固定地址须为 host:port 或 [IPv6]:port")
			}
			r.Target = addr
		} else if app, port, ok := discover.ParseTarget(r.Target); ok {
			r.App, r.Port, r.Target = app, port, ""
		} else if !forwardEndpoint(r.Target) {
			return nil, errors.New("请输入应用名、应用名:端口名或固定地址")
		}
	} else {
		raw := r.App
		if r.Port != "" {
			raw += ":" + r.Port
		}
		app, port, ok := discover.ParseTarget(raw)
		if !ok || r.App == "" {
			return nil, errors.New("请输入有效的应用及命名端口")
		}
		r.App, r.Port = app, port
	}
	if r.SocksUDP && network != "tcp" {
		return nil, errors.New("SOCKS5 仅支持 TCP 控制连接")
	}
	if r.Affinity != "" && r.Affinity != "off" && r.Affinity != "sourceIP" {
		return nil, errors.New("会话保持方式无效")
	}
	if r.Algorithm == "" {
		r.Algorithm = "roundRobin"
	}
	if r.Algorithm != "roundRobin" && r.Algorithm != "leastActive" {
		return nil, errors.New("调度算法无效")
	}
	if r.Limit == 0 {
		r.Limit = 1024
	}
	if r.IdleSeconds == 0 {
		r.IdleSeconds = 300
		if strings.HasPrefix(key, "udp/") {
			r.IdleSeconds = 60
		}
	}
	if r.DialSeconds == 0 {
		r.DialSeconds = 5
	}
	if r.Limit < 1 || r.Limit > 100000 || r.IdleSeconds < 1 || r.IdleSeconds > 86400 || r.DialSeconds < 1 || r.DialSeconds > 60 || len(r.Allow) > 128 {
		return nil, errors.New("检查连接限制和超时设置")
	}
	s := &streamRule{rule: r, version: version, load: map[string]int{}}
	for _, v := range r.Allow {
		p, e := netip.ParsePrefix(v)
		if ip, err := netip.ParseAddr(v); err == nil && ip.Zone() == "" {
			ip = ip.Unmap()
			p = netip.PrefixFrom(ip, ip.BitLen())
			e = nil
		}
		if e != nil || p.Addr().Is4In6() {
			return nil, fmt.Errorf("无效来源网段 %q", v)
		}
		s.allowed = append(s.allowed, p)
	}
	if r.Enabled && len(s.allowed) == 0 {
		return nil, errors.New("启用前请填写来源 IP 或网段，允许全部来源请单独填写 *")
	}
	return s, nil
}
func (m *Manager) prepareStreams(active *activeHosts) error {
	active.streams = map[string]*streamRule{}
	old := m.active.Load()
	for key, rec := range m.state.Streams {
		if rec.Current == nil || !rec.Current.Enabled {
			continue
		}
		if old != nil {
			if prev := old.streams[key]; prev != nil && prev.version == rec.Version {
				active.streams[key] = prev
				continue
			}
		}
		s, e := compileStream(key, *rec.Current, rec.Version)
		if e != nil {
			return e
		}
		s.owner = m
		active.streams[key] = s
	}
	return nil
}
func (m *Manager) streamStatus() []Layer4Status {
	var out []Layer4Status
	for _, b := range m.server.TransportBindings() {
		key := transportKey(b.Network, b.Address)
		v := Layer4Status{Key: key, Address: b.Address}
		if a := m.active.Load(); a != nil {
			if s := a.streams[key]; s != nil {
				v.Version = s.version
			}
		}
		if raw, ok := m.streamStats.Load(key); ok {
			st := raw.(*streamStats)
			v.Active = st.active.Load()
			v.Accepted = st.accepted.Load()
			v.Rejected = st.rejected.Load()
			v.Failed = st.failed.Load()
			v.BytesIn = st.in.Load()
			v.BytesOut = st.out.Load()
		}
		out = append(out, v)
	}
	return out
}

func (m *Manager) ChangeLayer4(ch Layer4Change, actor string) (Layer4Record, error) {
	var empty Layer4Record
	if !validStreamKey(ch.Key) {
		return empty, errors.New("监听标识应为 tcp/端口 或 udp/端口")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadLocked(); err != nil {
		return empty, err
	}
	next := cloneState(m.state)
	if next.Streams == nil {
		next.Streams = map[string]Layer4Record{}
	}
	rec, exists := next.Streams[ch.Key]
	if ch.Revision != rec.Revision {
		return empty, ErrConflict
	}
	rev := next.Revision + 1
	key := ch.Key
	switch ch.Action {
	case "draft", "preview":
		// Keep the stored form readable by nodes that only support CIDRs.
		// Empty sources never enable a rule, even on a mixed-version cluster.
		for _, source := range ch.Rule.Allow {
			if source == "*" {
				if len(ch.Rule.Allow) != 1 {
					return empty, errors.New("全部来源 * 需单独填写")
				}
				ch.Rule.Allow = []string{"0.0.0.0/0", "::/0"}
				break
			}
		}
		rec.Draft = ch.Rule
		rec.DraftKey = ch.DraftKey
		if rec.DraftKey == key {
			rec.DraftKey = ""
		}
		if !exists && rec.DraftKey != "" {
			return empty, ErrConflict
		}
	case "publish", "rollback":
		if !exists {
			return empty, ErrConflict
		}
		if ch.Action == "rollback" {
			found := false
			for _, v := range rec.History {
				if v.Version == ch.Version {
					rec.DraftKey, rec.Draft = v.Key, v.Rule
					found = true
					break
				}
			}
			if !found {
				return empty, errors.New("历史版本不存在")
			}
		}
	case "delete":
		if !exists || rec.Current != nil && rec.Current.Enabled {
			return empty, errors.New("请先发布停用版本")
		}
	default:
		return empty, errors.New("未知操作")
	}
	action := ch.Action + " " + ch.Key
	if ch.Action == "delete" {
		rec.Revision = rev
		delete(next.Streams, key)
	} else {
		// A draft reserves its destination but keeps the old stream serving.
		// Recheck on publish/rollback under the same revision guard.
		dest := rec.DraftKey
		if dest == "" {
			dest = key
		}
		if ch.Action == "publish" && ch.DraftKey != "" && ch.DraftKey != dest {
			return empty, ErrConflict
		}
		if _, err := compileStream(dest, rec.Draft, rev); err != nil {
			return empty, err
		}
		for other, r := range next.Streams {
			if other != key && (other == dest || r.DraftKey == dest) {
				return empty, fmt.Errorf("%s 已被其他规则或草稿占用 (%w)", dest, ErrConflict)
			}
		}
		if ch.Action == "preview" {
			return rec, nil
		}
		if dest != key {
			action += " -> " + dest
		}
		if ch.Action == "publish" || ch.Action == "rollback" {
			if rec.Current != nil {
				rec.History = append([]Layer4Version{{Key: key, Version: rec.Version, Rule: *rec.Current}}, rec.History...)
				if len(rec.History) > 20 {
					rec.History = rec.History[:20]
				}
			}
			if dest != key {
				// Older versions implicitly used the original map key.
				for i := range rec.History {
					if rec.History[i].Key == "" {
						rec.History[i].Key = key
					}
				}
				delete(next.Streams, key)
				key = dest
			}
			current := rec.Draft
			rec.Current = &current
			rec.Version = rev
			rec.DraftKey = ""
		}
		rec.Revision = rev
		next.Streams[key] = rec
	}
	addAudit(&next, Event{Type: "layer4", Action: action, Actor: actor})
	next = cloneState(next)
	if err := m.saveLocked(next); err != nil {
		return empty, err
	}
	if err := m.applyLocked(); err != nil {
		return rec, err
	}
	m.ackLocked()
	return rec, nil
}
func (m *Manager) layer4API(w http.ResponseWriter, r *http.Request, actor string) {
	if r.Method == "GET" {
		if m.Reconcile() != nil {
			http.Error(w, "configuration unavailable", 503)
			return
		}
		m.mu.Lock()
		records := cloneState(m.state).Streams
		m.mu.Unlock()
		nodes := map[string][]Layer4Status{}
		for _, n := range m.Nodes() {
			nodes[n.ID] = n.Transports
		}
		writeJSON(w, 200, map[string]any{"rules": records, "nodes": nodes})
		return
	}
	if r.Method != "POST" {
		http.Error(w, "method not allowed", 405)
		return
	}
	var ch Layer4Change
	if err := readJSON(w, r, &ch); err != nil {
		http.Error(w, "invalid request", 400)
		return
	}
	rec, err := m.ChangeLayer4(ch, actor)
	if err != nil {
		status := 400
		if errors.Is(err, ErrConflict) {
			status = 409
		}
		http.Error(w, err.Error(), status)
		return
	}
	writeJSON(w, 200, rec)
}
