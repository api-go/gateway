package gateway_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/api-go/discover"
	"github.com/api-go/dns"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
	wire "github.com/miekg/dns"
)

func dnsQuery(t *testing.T, addr, network, name string, typ uint16) *wire.Msg {
	t.Helper()
	client := wire.Client{Net: network, Timeout: 2 * time.Second}
	result, _, err := client.Exchange(new(wire.Msg).SetQuestion(wire.Fqdn(name), typ), addr)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func TestDNSAdmin(t *testing.T) {
	m, _, _ := manager(t)
	h := m.AdminHandler()
	if adminRequest(t, h, "/api/dns", nil, nil, "").Code != 401 {
		t.Fatal("DNS exposed")
	}
	cookie, csrf := login(t, h, "admin", "gateway-test-password")
	settings := gateway.DNSSettings{Policy: dns.Config{Log: true, Rules: []dns.Rule{{Domain: "deny.test", Action: "block", TTL: 5}}}, Resolver: "[::1]:53", Docker: []string{"192.0.2.3"}}
	if r := adminRequest(t, h, "/api/dns", settings, cookie, csrf); r.Code != 200 || !strings.Contains(r.Body.String(), "deny.test") {
		t.Fatal(r.Code, r.Body.String())
	}
	args, ok := m.DNSDeploymentForTest("[::1]:53")
	if !ok || !slices.Equal(args, []string{"--dns", "192.0.2.3"}) {
		t.Fatal("deployment DNS injection")
	}
	if r := adminRequest(t, h, "/api/dns", settings, cookie, csrf); r.Code != 409 {
		t.Fatal("stale update", r.Code)
	}
}
func TestDNSCluster(t *testing.T) {
	registry, _ := streamRegistry(t)
	makeNode := func(id string) (*gateway.Manager, *service.WebServer) {
		ws := service.NewWebServer()
		ws.Config.Listen = "127.0.0.1:0,dns"
		m, e := gateway.NewManager(gateway.Config{DataDir: t.TempDir(), AdminDisabled: true, Redis: registry, Prefix: "dns-test", NodeID: id}, ws)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(m.Close)
		return m, ws
	}
	a, _ := makeNode("one")
	b, ws := makeNode("two")
	startStreams(t, ws)
	s := gateway.DNSSettings{Policy: dns.Config{Rules: []dns.Rule{{Domain: "alias.test", Action: "rewrite", Value: "inside.test"}, {Domain: "inside.test", Action: "records", Value: "A 192.0.2.9"}}}}
	published, e := a.ChangeDNS(s, "test")
	if e != nil {
		t.Fatal(e)
	}
	if e = b.Reconcile(); e != nil {
		t.Fatal(e)
	}
	if r := dnsQuery(t, ws.Addr, "udp", "alias.test", 1); len(r.Answer) != 2 {
		t.Fatal(r)
	}
	if _, e = b.ChangeDNS(s, "test"); !errors.Is(e, gateway.ErrConflict) {
		t.Fatal(e)
	}
	published.Policy.Rules[0].Action = "block"
	if _, e = b.ChangeDNS(published, "test"); e != nil {
		t.Fatal(e)
	}
	if r := dnsQuery(t, ws.Addr, "tcp", "alias.test", 1); r.Rcode != 3 {
		t.Fatal(r)
	}
}
func TestDNSDiscovery(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "::1"} {
		t.Run(ip, func(t *testing.T) {
			registry, retry := streamRegistry(t)
			listen := net.JoinHostPort(ip, "0")
			backend := func(body string) *httptest.Server {
				s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, body) }))
				s.Listener.Close()
				l, err := net.Listen("tcp", listen)
				if err != nil {
					t.Fatal(err)
				}
				s.Listener = l
				s.Start()
				t.Cleanup(s.Close)
				return s
			}
			primary, named := backend("primary"), backend("named")
			m, ws, _ := managerListening(t, listen+",http|"+listen+",dns|"+listen+",h2c")
			discover.Init()
			old := discover.Config
			ws.Config.Register = registry
			ws.Config.App = "dns-test-gateway"
			if e := ws.Start(t.Context(), nil); e != nil {
				t.Fatal(e)
			}
			defer func() { ws.Stop(context.Background()); discover.Config = old }()
			discover.Stop()
			discover.Config.Registry = registry
			discover.Config.App = "follow"
			discover.Config.Calls = map[string]string{"follow": "http"}
			if !discover.StartWithPorts(primary.Listener.Addr().String(), map[string]int{"metrics": named.Listener.Addr().(*net.TCPAddr).Port}) {
				t.Fatal("registration")
			}
			retry(func() error {
				if len(discover.GetAppNodes("follow:metrics")) != 1 {
					return errors.New("waiting for named port")
				}
				return nil
			})
			h := baseHost()
			h.Domains = []string{"follow", "inside.test"}
			h.Proxies = []service.ProxyRule{{Path: "/*", To: "follow/*"}}
			savePublish(t, m, h, 0)
			typ := uint16(1)
			record := "A " + ip
			if ip == "::1" {
				typ = 28
				record = "AAAA " + ip
			}
			settings := gateway.DNSSettings{Policy: dns.Config{Rules: []dns.Rule{
				{Domain: "follow", Action: "records", Value: record},
				{Domain: "inside.test", Action: "records", Value: record},
				{Domain: "follow.svc.test", Action: "discover", Value: "follow", TTL: 5},
				{Domain: "*", Action: "discover", Value: "*", TTL: 5},
			}}}
			if _, e := m.ChangeDNS(settings, "test"); e != nil {
				t.Fatal(e)
			}
			addr := ws.Addrs[2]
			resolver, e := service.DNSResolver(addr)
			if e != nil {
				t.Fatal(e)
			}
			dial := net.Dialer{Resolver: resolver, Timeout: time.Second}
			tr := &http.Transport{DialContext: dial.DialContext}
			defer tr.CloseIdleConnections()
			client := http.Client{Transport: tr, Timeout: 3 * time.Second}
			fetch := func(url, want string) {
				t.Helper()
				res, e := client.Get(url)
				if e != nil {
					t.Fatal(e)
				}
				body, e := io.ReadAll(res.Body)
				res.Body.Close()
				if e != nil || string(body) != want {
					t.Fatal(url, res.Status, string(body), e)
				}
			}
			for _, network := range []string{"udp", "tcp"} {
				if msg := dnsQuery(t, addr, network, "_metrics._tcp.follow", 33); len(msg.Answer) != 1 || int(msg.Answer[0].(*wire.SRV).Port) != named.Listener.Addr().(*net.TCPAddr).Port {
					t.Fatal(msg)
				}
				for svc, s := range map[string]*httptest.Server{"http": primary, "metrics": named} {
					r := dnsQuery(t, addr, network, "_"+svc+"._tcp.follow.svc.test", 33)
					if len(r.Answer) != 1 {
						t.Fatal(r)
					}
					srv := r.Answer[0].(*wire.SRV)
					if int(srv.Port) != s.Listener.Addr().(*net.TCPAddr).Port {
						t.Fatal("port mismatch")
					}
					addresses := dnsQuery(t, addr, network, srv.Target, typ)
					if len(addresses.Answer) != 1 {
						t.Fatal(addresses)
					}
					want := "primary"
					if svc == "metrics" {
						want = "named"
					}
					fetch(fmt.Sprintf("http://%s:%d/x", srv.Target, srv.Port), want)
				}
			}
			_, port, _ := net.SplitHostPort(ws.Addr)
			url := "http://follow:" + port + "/x"
			fetch(url, "primary")
			fetch("http://inside.test:"+port+"/xxx", "primary")
			protocols := new(http.Protocols)
			protocols.SetUnencryptedHTTP2(true)
			h2 := &http.Transport{Protocols: protocols, DialContext: dial.DialContext}
			defer h2.CloseIdleConnections()
			_, port2, _ := net.SplitHostPort(ws.Addrs[1])
			res, e := (&http.Client{Transport: h2, Timeout: 3 * time.Second}).Get("http://follow:" + port2 + "/x")
			if e != nil {
				t.Fatal(e)
			}
			body, _ := io.ReadAll(res.Body)
			res.Body.Close()
			if res.ProtoMajor != 2 || string(body) != "primary" {
				t.Fatal(res.Status, res.Proto)
			}
			if os.Getenv("GATEWAY_DNS_TIMINGS") == "1" {
				direct := func() {
					r := discover.NewCaller(nil, nil).Get("follow", "/x")
					if r.Error != nil || r.Response == nil || r.Response.StatusCode != 200 || r.String() != "primary" {
						t.Fatal("caller", r.Error)
					}
				}
				_, primaryPort, _ := net.SplitHostPort(primary.Listener.Addr().String())
				for _, op := range []struct {
					name string
					fn   func()
				}{
					{"discover", direct},
					{"dns-direct", func() { fetch("http://follow.svc.test:"+primaryPort+"/x", "primary") }},
					{"dns-gw", func() { fetch(url, "primary") }},
					{"dns-direct-new", func() { tr.CloseIdleConnections(); fetch("http://follow.svc.test:"+primaryPort+"/x", "primary") }},
					{"dns-gw-new", func() { tr.CloseIdleConnections(); fetch(url, "primary") }},
					{"udp-query", func() { dnsQuery(t, addr, "udp", "follow", typ) }},
					{"tcp-query", func() { dnsQuery(t, addr, "tcp", "follow", typ) }},
				} {
					op.fn()
					var values []int64
					for range 200 {
						start := time.Now()
						op.fn()
						values = append(values, time.Since(start).Microseconds())
					}
					slices.Sort(values)
					t.Logf("timing %s %s p50=%d p95=%d us", ip, op.name, values[100], values[190])
				}
			}
		})
	}
}
