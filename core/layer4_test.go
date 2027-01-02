package gateway_test

import (
	"context"
	"errors"
	"fmt"
	"github.com/api-go/cast"
	"github.com/api-go/discover"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
	"github.com/api-go/timer"
	"io"
	"net"
	"os/exec"
	"testing"
	"time"
)

func streamEcho(t *testing.T, addr string, mark byte) string {
	t.Helper()
	l, e := net.Listen("tcp", addr)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { l.Close() })
	u, e := net.ListenPacket("udp", l.Addr().String())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { u.Close() })
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go func() {
				defer c.Close()
				b := make([]byte, 1024)
				for {
					n, e := c.Read(b)
					if e != nil {
						return
					}
					b[0] = mark
					c.Write(b[:n])
				}
			}()
		}
	}()
	go func() {
		b := make([]byte, 65535)
		for {
			n, a, e := u.ReadFrom(b)
			if e != nil {
				return
			}
			b[0] = mark
			u.WriteTo(b[:n], a)
		}
	}()
	return l.Addr().String()
}
func streamCheck(t *testing.T, c net.Conn, mark byte) {
	t.Helper()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, e := c.Write([]byte("x\x00hello")); e != nil {
		t.Fatal(e)
	}
	b := make([]byte, 7)
	if _, e := io.ReadFull(c, b); e != nil || b[0] != mark || string(b[1:]) != "\x00hello" {
		t.Fatal("echo", c.RemoteAddr(), b, e)
	}
}
func startStreams(t *testing.T, ws *service.WebServer) {
	t.Helper()
	if e := ws.Start(context.Background(), nil); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { ws.Stop(context.Background()) })
}
func publishStream(t *testing.T, m *gateway.Manager, key string, r gateway.Layer4Rule, rev int64) gateway.Layer4Record {
	t.Helper()
	ch := gateway.Layer4Change{Key: key, Rule: r, Action: "draft", Revision: rev}
	rec, e := m.ChangeLayer4(ch, "test")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = m.ChangeLayer4(ch, "stale"); !errors.Is(e, gateway.ErrConflict) {
		t.Fatal("missing revision guard", e)
	}
	ch.Action = "publish"
	ch.Revision = rec.Revision
	rec, e = m.ChangeLayer4(ch, "test")
	if e != nil {
		t.Fatal(e)
	}
	return rec
}
func TestLayer4DualStack(t *testing.T) {
	for _, host := range []string{"127.0.0.1:0", "[::1]:0"} {
		m, ws, _ := managerListening(t, host+",tcp|"+host+",udp")
		startStreams(t, ws)
		first, second := streamEcho(t, host, 'A'), streamEcho(t, host, 'B')
		for _, binding := range ws.TransportBindings() {
			network, addr := binding.Network, binding.Address
			_, port, _ := net.SplitHostPort(addr)
			key := network + "/" + port
			connect := func() net.Conn {
				c, e := net.DialTimeout(network, addr, time.Second)
				if e != nil {
					t.Fatal(e)
				}
				t.Cleanup(func() { c.Close() })
				return c
			}
			blocked := connect()
			blocked.SetDeadline(time.Now().Add(120 * time.Millisecond))
			blocked.Write([]byte("deny"))
			if n, _ := blocked.Read(make([]byte, 8)); n > 0 {
				t.Fatal("unconfigured listener forwarded")
			}
			rule := gateway.Layer4Rule{Enabled: true, Target: first, Allow: []string{"127.0.0.1/32", "::1/128"}, IdleSeconds: 10}
			v := publishStream(t, m, key, rule, 0)
			old := connect()
			streamCheck(t, old, 'A')
			rule.Target = second
			next := publishStream(t, m, key, rule, v.Revision)
			streamCheck(t, old, 'A')
			streamCheck(t, connect(), 'B')
			restored, e := m.ChangeLayer4(gateway.Layer4Change{Key: key, Revision: next.Revision, Action: "rollback", Version: v.Version}, "test")
			if e != nil {
				t.Fatal(e)
			}
			streamCheck(t, connect(), 'A')
			rule.Allow = []string{"192.0.2.0/24"}
			publishStream(t, m, key, rule, restored.Revision)
			blocked = connect()
			blocked.SetDeadline(time.Now().Add(120 * time.Millisecond))
			blocked.Write([]byte("deny"))
			if n, _ := blocked.Read(make([]byte, 8)); n > 0 {
				t.Fatal("ACL failed")
			}
		}
	}
}

func streamRegistry(t *testing.T) (string, func(func() error)) {
	t.Helper()
	if _, e := exec.LookPath("redis-server"); e != nil {
		t.Skip("requires isolated redis-server")
	}
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := l.Addr().String()
	l.Close()
	_, port, _ := net.SplitHostPort(addr)
	child := exec.Command("redis-server", "--bind", "127.0.0.1", "--port", port, "--save", "", "--appendonly", "no", "--dir", t.TempDir())
	if e = child.Start(); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { child.Process.Kill(); child.Wait() })
	retry := func(fn func() error) {
		if e := timer.Retry(fn, timer.WithMaxRetries(60), timer.WithBackoff(50*time.Millisecond, 1)); e != nil {
			t.Fatal(e)
		}
	}
	retry(func() error {
		c, e := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if e != nil {
			return e
		}
		return c.Close()
	})
	return "redis://" + addr, retry
}
func TestLayer4ClusterDiscovery(t *testing.T) {
	registry, retry := streamRegistry(t)
	cfg := gateway.Config{DataDir: t.TempDir(), Redis: registry, AdminDisabled: true, NodeID: "writer", Prefix: "test-stream"}
	writer, e := gateway.NewManager(cfg, service.NewWebServer())
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(writer.Close)
	cfg.NodeID = "worker"
	cfg.DataDir = t.TempDir()
	ws := service.NewWebServer()
	ws.Config.Listen = "127.0.0.1:0,tcp|127.0.0.1:0,udp"
	worker, e := gateway.NewManager(cfg, ws)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(worker.Close)
	startStreams(t, ws)
	dst := streamEcho(t, "127.0.0.1:0", 'D')
	_, named, _ := net.SplitHostPort(dst)
	discover.Init()
	old := discover.Config
	discover.Config.Registry = cfg.Redis
	discover.Config.App = "streamtest"
	discover.Config.Weight = 100
	discover.Config.Calls = map[string]string{"streamtest": ""}
	primary := streamEcho(t, "127.0.0.1:0", 'P')
	if !discover.StartWithPorts(primary, map[string]int{"echo": cast.Int(named)}) {
		t.Fatal("registration failed")
	}
	t.Cleanup(func() { discover.Stop(); discover.Config = old })
	retry(func() error {
		if v, ok := discover.GetAppNodes("streamtest")[primary].Endpoint("echo"); ok && v == dst {
			return nil
		}
		return fmt.Errorf("named endpoint unavailable")
	})
	for _, b := range ws.TransportBindings() {
		_, p, _ := net.SplitHostPort(b.Address)
		key := b.Network + "/" + p
		rule := gateway.Layer4Rule{Enabled: true, App: "streamtest", Port: "echo", Allow: []string{"127.0.0.1/32"}}
		rec := publishStream(t, writer, key, rule, 0)
		if e = worker.Reconcile(); e != nil {
			t.Fatal(e)
		}
		c, e := net.DialTimeout(b.Network, b.Address, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		streamCheck(t, c, 'D')
		c.Close()
		rule.App, rule.Port, rule.Target = "", "", "streamtest:echo"
		rec = publishStream(t, writer, key, rule, rec.Revision)
		if e = worker.Reconcile(); e != nil {
			t.Fatal(e)
		}
		c, e = net.DialTimeout(b.Network, b.Address, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		streamCheck(t, c, 'D')
		c.Close()
		rule.Target = "streamtest:missing"
		publishStream(t, writer, key, rule, rec.Revision)
		if e = worker.Reconcile(); e != nil {
			t.Fatal(e)
		}
		c, e = net.DialTimeout(b.Network, b.Address, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		c.SetDeadline(time.Now().Add(350 * time.Millisecond))
		c.Write([]byte("probe"))
		if n, _ := c.Read(make([]byte, 16)); n > 0 {
			t.Fatal("fell back to primary")
		}
		c.Close()
	}
}

func TestLayer4Admin(t *testing.T) {
	m, ws, _ := managerListening(t, "127.0.0.1:0,tcp")
	startStreams(t, ws)
	h := m.AdminHandler()
	cookie, csrf := login(t, h, "admin", "gateway-test-password")
	_, port, _ := net.SplitHostPort(ws.TransportBindings()[0].Address)
	key := "tcp/" + port
	ch := gateway.Layer4Change{Key: key, Action: "draft", Rule: gateway.Layer4Rule{App: "orders", Port: "socks5"}}
	if w := adminRequest(t, h, "/api/layer4", nil, nil, ""); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := adminRequest(t, h, "/api/layer4", ch, cookie, csrf)
	saved, e := cast.FromJSON[gateway.Layer4Record](w.Body.Bytes())
	if w.Code != 200 || e != nil || saved.Revision == 0 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = adminRequest(t, h, "/api/layer4", nil, cookie, csrf)
	view, e := cast.FromJSON[struct {
		Rules map[string]gateway.Layer4Record
		Nodes map[string][]gateway.Layer4Status
	}](w.Body.Bytes())
	if w.Code != 200 || e != nil || view.Rules[key].Draft.Port != "socks5" || len(view.Nodes) != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, bindings := range view.Nodes {
		if len(bindings) != 1 || bindings[0].Key != key {
			t.Fatal(bindings)
		}
	}

	// Use the same field names as the browser. A draft can also change
	// bindings before its first publication.
	change := map[string]any{"key": key, "draftKey": "udp/5053", "action": "draft", "revision": saved.Revision, "rule": map[string]any{"target": "orders:echo", "allow": []string{"*"}}}
	w = adminRequest(t, h, "/api/layer4", change, cookie, csrf)
	updated, e := cast.FromJSON[gateway.Layer4Record](w.Body.Bytes())
	if w.Code != 200 || e != nil || updated.DraftKey != "udp/5053" || updated.Current != nil {
		t.Fatalf("invalid saved draft %d %v", w.Code, e)
	}
	if got := adminRequest(t, h, "/api/layer4", change, cookie, csrf); got.Code != 409 {
		t.Fatal("stale change", got.Code)
	}
	change["revision"], change["action"] = updated.Revision, "publish"
	w = adminRequest(t, h, "/api/layer4", change, cookie, csrf)
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	w = adminRequest(t, h, "/api/layer4", nil, cookie, csrf)
	after, e := cast.FromJSON[struct {
		Rules map[string]gateway.Layer4Record
	}](w.Body.Bytes())
	if w.Code != 200 || e != nil || len(after.Rules) != 1 || after.Rules["udp/5053"].Current == nil || after.Rules["udp/5053"].DraftKey != "" {
		t.Fatal("unexpected binding after publish")
	}
}

func TestLayer4SharedPortAndExpiry(t *testing.T) {
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	addr := l.Addr().String()
	_, port, _ := net.SplitHostPort(addr)
	m, w, _ := managerListening(t, addr+",tcp|"+addr+",udp")
	l.Close()
	startStreams(t, w)
	if len(w.TransportBindings()) != 2 {
		t.Fatal("missing listener")
	}
	for _, network := range []string{"tcp", "udp"} {
		mark := network[0]
		r := gateway.Layer4Rule{Enabled: true, Target: streamEcho(t, "127.0.0.1:0", mark), Limit: 1, IdleSeconds: 1, Allow: []string{"127.0.0.1/32"}}
		publishStream(t, m, network+"/"+port, r, 0)
		c, e := net.DialTimeout(network, addr, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		streamCheck(t, c, mark)
		blocked, e := net.DialTimeout(network, addr, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		blocked.SetDeadline(time.Now().Add(180 * time.Millisecond))
		blocked.Write([]byte("blocked"))
		if n, _ := blocked.Read(make([]byte, 20)); n != 0 {
			t.Fatal("limit exceeded")
		}
		blocked.Close()
	}
	if e := timer.Retry(func() error {
		if err := m.Reconcile(); err != nil {
			return err
		}
		stats := m.Nodes()[0].Transports
		if len(stats) != 2 {
			return errors.New("missing counters")
		}
		for _, s := range stats {
			if s.Active != 0 || s.Rejected == 0 || s.Accepted != 1 || s.BytesIn != 7 || s.BytesOut != 7 {
				return fmt.Errorf("unexpected counters %+v", s)
			}
		}
		return nil
	}, timer.WithMaxRetries(60), timer.WithBackoff(50*time.Millisecond, 1)); e != nil {
		t.Fatal(e)
	}
	for _, network := range []string{"tcp", "udp"} {
		c, e := net.DialTimeout(network, addr, time.Second)
		if e != nil {
			t.Fatal(e)
		}
		streamCheck(t, c, network[0])
		c.Close()
	}
}

func TestLayer4SourceWildcardAndLocalBindings(t *testing.T) {
	m, ws, _ := managerListening(t, ":0,tcp|:0,udp")
	startStreams(t, ws)
	bindings := ws.TransportBindings()
	for _, binding := range bindings {
		network := binding.Network
		_, port, _ := net.SplitHostPort(binding.Address)
		key := network + "/" + port
		r := gateway.Layer4Rule{Enabled: true, Target: network + "://" + streamEcho(t, "127.0.0.1:0", 'W')}
		for _, sources := range [][]string{nil, {""}, {"*", "127.0.0.1"}, {"::/0", "*"}, {"*", "*"}, {"0.0.0.0/33"}} {
			r.Allow = sources
			if _, err := m.ChangeLayer4(gateway.Layer4Change{Action: "preview", Key: key, Rule: r}, "test"); err == nil {
				t.Fatalf("ambiguous or empty sources accepted %v", sources)
			}
		}
		r.Allow = []string{"*"}
		published := publishStream(t, m, key, r, 0)
		// Peers reading the persisted rule only need existing CIDR support.
		if got := published.Current.Allow; len(got) != 2 || got[0] != "0.0.0.0/0" || got[1] != "::/0" {
			t.Fatal("wildcard persistence", got)
		}
		for _, ip := range []string{"127.0.0.1", "::1"} {
			c, err := net.DialTimeout(network, net.JoinHostPort(ip, port), 2*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			streamCheck(t, c, 'W')
			c.Close()
		}
		unused := "1"
		if port == unused {
			unused = "2"
		}
		publishStream(t, m, network+"/"+unused, r, 0)
	}
	if fmt.Sprint(ws.TransportBindings()) != fmt.Sprint(bindings) {
		t.Fatal("rules changed the server bindings")
	}
}
