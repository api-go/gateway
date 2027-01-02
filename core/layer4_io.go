package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/api-go/discover"
)

func (m *Manager) statsFor(key string) *streamStats {
	v, _ := m.streamStats.LoadOrStore(key, &streamStats{})
	return v.(*streamStats)
}
func (s *streamRule) permits(ip netip.Addr) bool {
	if s != nil {
		for _, p := range s.allowed {
			if p.Contains(ip.Unmap()) {
				return true
			}
		}
	}
	return false
}
func (m *Manager) admit(key string, ip netip.Addr, st *streamStats) *streamRule {
	s := m.active.Load().streams[key]
	if s.permits(ip) {
		if st.active.Add(1) <= int64(s.rule.Limit) {
			st.accepted.Add(1)
			return s
		}
		st.active.Add(-1)
	}
	st.rejected.Add(1)
	return nil
}

type streamDial func(context.Context, string, string) (net.Conn, error)

type streamEndpoint struct {
	address string
	node    *discover.NodeInfo
	score   uint64
}

func (s *streamRule) serviceTarget() string {
	if s.rule.Port != "" {
		return s.rule.App + ":" + s.rule.Port
	}
	return s.rule.App
}
func (s *streamRule) candidates(source netip.Addr) []streamEndpoint {
	if s.rule.Target != "" {
		return []streamEndpoint{{address: s.rule.Target}}
	}
	app := s.serviceTarget()
	client := discover.AppClient{App: app}
	if !client.CheckApp(app) {
		return nil
	}
	var list []streamEndpoint
	var assigned map[string]bool
	if s.owner != nil {
		if routing := s.owner.deploymentRouting.Load(); routing != nil {
			assigned = routing.Services[s.rule.App]
		}
	}
	for addr, n := range discover.GetAppNodes(app) {
		if assigned != nil {
			primary := n.PrimaryAddr()
			host, _, _ := net.SplitHostPort(primary)
			if !assigned[host] && !assigned[primary] {
				continue
			}
		}
		if weight, _, _ := n.State(); weight <= 0 || !forwardEndpoint(addr) {
			continue
		}
		item := streamEndpoint{address: addr, node: n}
		if s.rule.Affinity == "sourceIP" {
			// Rendezvous hashing keeps surviving clients stable across membership
			// changes. The same source gets the same ranking on every gateway.
			score := sha256.Sum256([]byte(source.Unmap().String() + "\x00" + addr))
			item.score = binary.BigEndian.Uint64(score[:])
		}
		list = append(list, item)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].score != list[j].score {
			return list[i].score > list[j].score
		}
		return list[i].address < list[j].address
	})
	if len(list) > 1 && s.rule.Affinity != "sourceIP" {
		i := int((s.cursor.Add(1) - 1) % uint64(len(list)))
		list = append(list[i:], list[:i]...)
	}
	return list
}

func (s *streamRule) reserve(list []streamEndpoint) (streamEndpoint, func()) {
	s.mu.Lock()
	best := 0
	if s.rule.Affinity != "sourceIP" && s.rule.Algorithm == "leastActive" {
		for i, v := range list {
			if s.load[v.address] < s.load[list[best].address] {
				best = i
			}
		}
	}
	endpoint := list[best]
	list[0], list[best] = endpoint, list[0]
	s.load[endpoint.address]++
	s.mu.Unlock()
	return endpoint, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.load[endpoint.address]--
		if s.load[endpoint.address] == 0 {
			delete(s.load, endpoint.address)
		}
	}
}

// Retry only before sending any user traffic. Capabilities come from the
// exact endpoint chosen for this connection, including during rolling updates.
func (s *streamRule) dial(ctx context.Context, network string, source netip.Addr, dial streamDial) (net.Conn, bool, func(), error) {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(s.rule.DialSeconds)*time.Second)
	defer cancel()
	list := s.candidates(source)
	for len(list) > 0 && ctx.Err() == nil {
		target, release := s.reserve(list)
		list = list[1:]
		deadline, _ := ctx.Deadline()
		attempt, stop := context.WithTimeout(ctx, time.Until(deadline)/time.Duration(min(len(list)+1, 4)))
		socks := s.rule.SocksUDP
		if target.node != nil {
			p := target.node.Port()
			if network == "udp" && (p.StreamCertificate != "" || p.SOCKS5UDP) {
				stop()
				release()
				continue
			}
			socks = socks || p.SOCKS5UDP
		}
		c, e := dial(attempt, network, target.address)
		if e == nil && target.node != nil && network == "tcp" {
			raw := c
			c, e = target.node.OpenStream(attempt, s.serviceTarget(), raw)
			if e != nil {
				raw.Close()
			}
		}
		stop()
		if e == nil {
			return c, socks, release, nil
		}
		release()
	}
	return nil, false, nil, errors.New("no available transport endpoint")
}

func (m *Manager) ServeTCP(ctx context.Context, l net.Listener) {
	dial := guardOrigin(l.Addr().String())
	key := transportKey("tcp", l.Addr().String())
	st := m.statsFor(key)
	for {
		client, e := l.Accept()
		if e != nil {
			return
		}
		s := m.admit(key, client.RemoteAddr().(*net.TCPAddr).AddrPort().Addr(), st)
		if s == nil {
			client.Close()
			continue
		}
		go s.bridge(ctx, client, st, dial, func() bool { return m.active.Load().streams[key] == s })
	}
}

func (s *streamRule) bridge(ctx context.Context, client net.Conn, st *streamStats, dial streamDial, current func() bool) {
	defer st.active.Add(-1)
	defer client.Close()
	target, socks, release, e := s.dial(ctx, "tcp", client.RemoteAddr().(*net.TCPAddr).AddrPort().Addr(), dial)
	if e != nil {
		st.failed.Add(1)
		return
	}
	defer release()
	defer target.Close()
	closeBoth := func() { client.Close(); target.Close() }
	stop := context.AfterFunc(ctx, closeBoth)
	defer stop()
	idle := time.Duration(s.rule.IdleSeconds) * time.Second
	touch := func() { deadline := time.Now().Add(idle); client.SetDeadline(deadline); target.SetDeadline(deadline) }
	touch()
	if socks {
		maxHandshake := time.Now().Add(min(10*time.Second, idle))
		client.SetDeadline(maxHandshake)
		target.SetDeadline(maxHandshake)
		if !bridgeSOCKS(client, target, st, touch, current) {
			return
		}
		touch()
	}
	transfer := func(dst, src net.Conn, count *atomic.Int64) {
		b := make([]byte, 32768)
		for {
			n, err := src.Read(b)
			if n > 0 {
				touch()
				written, e := dst.Write(b[:n])
				count.Add(int64(written))
				if e != nil || written != n {
					closeBoth()
					return
				}
			}
			if err != nil {
				if err == io.EOF {
					if half, ok := dst.(interface{ CloseWrite() error }); ok {
						half.CloseWrite()
						return
					}
				}
				closeBoth()
				return
			}
		}
	}
	done := make(chan struct{})
	go func() { defer close(done); transfer(target, client, &st.in) }()
	transfer(client, target, &st.out)
	<-done
}

type datagramFlow struct {
	rule  *streamRule
	queue chan []byte
}

func (m *Manager) ServeUDP(ctx context.Context, u net.PacketConn) {
	dial := guardOrigin(u.LocalAddr().String())
	key := transportKey("udp", u.LocalAddr().String())
	st := m.statsFor(key)
	var mu sync.Mutex
	flows := map[netip.AddrPort]*datagramFlow{}
	buf := make([]byte, 65535)
	for {
		n, from, e := u.ReadFrom(buf)
		if e != nil {
			return
		}
		addr := from.(*net.UDPAddr).AddrPort()
		mu.Lock()
		f := flows[addr]
		if f != nil && !m.active.Load().streams[key].permits(addr.Addr()) {
			st.rejected.Add(1)
			mu.Unlock()
			continue
		}
		if f == nil {
			s := m.admit(key, addr.Addr(), st)
			if s == nil {
				mu.Unlock()
				continue
			}
			f = &datagramFlow{s, make(chan []byte, 8)}
			flows[addr] = f
			go func() {
				defer func() { mu.Lock(); delete(flows, addr); mu.Unlock(); st.active.Add(-1) }()
				f.run(ctx, u, from, st, dial, func() bool { return m.active.Load().streams[key].permits(addr.Addr()) })
			}()
		}
		mu.Unlock()
		select {
		case f.queue <- append([]byte(nil), buf[:n]...):
		default:
			st.rejected.Add(1)
		}
	}
}
func (f *datagramFlow) run(ctx context.Context, u net.PacketConn, from net.Addr, st *streamStats, dial streamDial, allowed func() bool) {
	target, _, release, e := f.rule.dial(ctx, "udp", from.(*net.UDPAddr).AddrPort().Addr(), dial)
	if e != nil {
		st.failed.Add(1)
		return
	}
	defer release()
	defer target.Close()
	stop := context.AfterFunc(ctx, func() { target.Close() })
	defer stop()
	idle := time.Duration(f.rule.rule.IdleSeconds) * time.Second
	target.SetDeadline(time.Now().Add(idle))
	done := make(chan struct{})
	go func() {
		defer close(done)
		b := make([]byte, 65535)
		for {
			n, err := target.Read(b)
			if err != nil {
				return
			}
			target.SetDeadline(time.Now().Add(idle))
			if !allowed() {
				return
			}
			if _, err = u.WriteTo(b[:n], from); err != nil {
				return
			}
			st.out.Add(int64(n))
		}
	}()
	defer func() { target.Close(); <-done }()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case data := <-f.queue:
			if !allowed() {
				return
			}
			target.SetDeadline(time.Now().Add(idle))
			if _, err := target.Write(data); err != nil {
				st.failed.Add(1)
				return
			}
			st.in.Add(int64(len(data)))
		}
	}
}
