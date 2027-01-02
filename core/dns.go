package gateway

import (
	"errors"
	"net/http"
	"net/netip"
	"os"
	"sync"

	"github.com/api-go/discover"
	"github.com/api-go/dns"
)

type DNSSettings struct {
	Revision int64
	Policy   dns.Config
	Resolver string
	Docker   []string
}
type dnsRuntime struct {
	settings DNSSettings
	policy   *dns.Policy
}
type dnsHistory struct {
	mu    sync.Mutex
	items []dns.Event
}

func (h *dnsHistory) add(e dns.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.items) >= 200 {
		h.items = h.items[1:]
	}
	h.items = append(h.items, e)
}
func (h *dnsHistory) read() []dns.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]dns.Event(nil), h.items...)
}
func (m *Manager) dockerDNSArgs() []string {
	var args []string
	if a := m.active.Load(); a != nil && a.dns != nil {
		for _, ip := range a.dns.settings.Docker {
			args = append(args, "--dns", ip)
		}
	}
	return args
}
func (m *Manager) compileDNS(s DNSSettings) (*dnsRuntime, error) {
	if s.Resolver != "" {
		if _, err := dns.Resolver(s.Resolver); err != nil {
			return nil, err
		}
	}
	for _, ip := range s.Docker {
		if a, e := netip.ParseAddr(ip); e != nil || a.IsUnspecified() || a.IsMulticast() {
			return nil, errors.New("Docker DNS 需要有效的 IP 地址")
		}
	}
	fixed := map[string]bool{}
	var local []netip.Addr
	for _, r := range s.Policy.Rules {
		if r.Action == "discover" && r.Value != "*" {
			app, _, ok := discover.ParseTarget(r.Value)
			if !ok {
				return nil, errors.New("Discover 目标应为应用名或应用名:端口名")
			}
			fixed[app] = true
		}
		if r.Action == "gateway" && len(local) == 0 {
			// The default internet route may be a VPN. Reuse Discover's LAN
			// selection unless this node explicitly announces SERVICE_IP.
			a, err := netip.ParseAddr(os.Getenv("SERVICE_IP"))
			if err != nil {
				a, _ = netip.AddrFromSlice(discover.PrivateIP())
			}
			if a.IsValid() && !a.IsUnspecified() && !a.IsLoopback() {
				local = append(local, a.Unmap())
			}
		}
	}
	opts := dns.Options{Observe: m.dnsLog.add, Gateway: func() []netip.Addr { return local }}
	opts.Lookup = func(target string) []dns.Endpoint {
		app, _, ok := discover.ParseTarget(target)
		if !ok {
			return nil
		}
		nodes := discover.GetAppNodes(target)
		// Never create registry subscriptions from arbitrary DNS labels.
		if len(nodes) == 0 && len(discover.GetAppNodes(app)) == 0 {
			// The registry catalog guards subscription creation only. Endpoints
			// always come from live Discover snapshots, including grant revocation.
			if !fixed[app] && !m.dnsRegistered(app) {
				return nil
			}
			client := discover.AppClient{App: app}
			if client.CheckApp(app) {
				nodes = discover.GetAppNodes(target)
			}
		}
		var endpoints []dns.Endpoint
		for _, node := range nodes {
			weight, _, _ := node.State()
			a, e := netip.ParseAddrPort(node.Addr)
			if e == nil && weight > 0 && !a.Addr().IsUnspecified() {
				endpoints = append(endpoints, dns.Endpoint{Address: a, Weight: uint16(min(weight, 65535))})
			}
		}
		return endpoints
	}
	p, e := dns.Compile(s.Policy, opts)
	if e != nil {
		return nil, e
	}
	return &dnsRuntime{s, p}, nil
}
func (m *Manager) ServeDNS(w dns.ResponseWriter, q *dns.Message) {
	m.active.Load().dns.policy.ServeDNS(w, q)
}
func (m *Manager) ChangeDNS(s DNSSettings, actor string) (DNSSettings, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.loadLocked(); err != nil {
		return DNSSettings{}, err
	}
	if s.Revision != m.state.DNS.Revision {
		return DNSSettings{}, ErrConflict
	}
	if _, err := m.compileDNS(s); err != nil {
		return DNSSettings{}, err
	}
	s.Revision = m.state.Revision + 1
	next := cloneState(m.state)
	next.DNS = s
	addAudit(&next, Event{Type: "dns", Action: "publish", Actor: actor, Version: s.Revision})
	if err := m.saveLocked(cloneState(next)); err != nil {
		return DNSSettings{}, err
	}
	if err := m.applyLocked(); err != nil {
		return DNSSettings{}, err
	}
	m.ackLocked()
	return s, nil
}
func (m *Manager) dnsAPI(w http.ResponseWriter, r *http.Request, actor string) {
	switch r.Method {
	case "GET":
		if m.Reconcile() != nil {
			http.Error(w, "configuration unavailable", 503)
			return
		}
	case "POST":
		var s DNSSettings
		if readJSON(w, r, &s) != nil {
			http.Error(w, "invalid DNS settings", 400)
			return
		}
		if _, err := m.ChangeDNS(s, actor); err != nil {
			if errors.Is(err, ErrConflict) {
				http.Error(w, "配置已变化，请刷新后重试", 409)
				return
			}
			http.Error(w, err.Error(), 400)
			return
		}
	default:
		http.Error(w, "method not allowed", 405)
		return
	}
	a := m.active.Load().dns
	data := map[string]any{"settings": a.settings}
	if a.settings.Policy.Log {
		data["events"] = m.dnsLog.read()
	}
	data["listeners"] = m.server.DNSBindings()
	writeJSON(w, 200, data)
}

func (m *Manager) dnsRegistered(app string) bool {
	entries, err := m.registryView()
	if err != nil {
		return false
	}
	for _, s := range entries {
		if s.Name == app && !s.Self {
			for _, n := range s.Nodes {
				if n.Alive {
					return true
				}
			}
		}
	}
	return false
}
