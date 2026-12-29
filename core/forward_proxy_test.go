package gateway_test

import (
	"bufio"
	"github.com/api-go/discover"
	gateway "github.com/api-go/gateway/core"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestExplicitForward(t *testing.T) {
	m, _, _ := manager(t)
	host := gateway.ForwardConfig{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "CONNECT" {
			c, b, e := http.NewResponseController(w).Hijack()
			if e != nil {
				return
			}
			defer c.Close()
			b.WriteString("HTTP/1.1 200 OK\r\n\r\n")
			b.Flush()
			io.CopyN(c, b, 4)
			return
		}
		if (r.RequestURI != "http://example.test/demo?q=1" && r.RequestURI != "http://sub.example.test:8080/demo") || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("bad proxy request", r.RequestURI)
		}
		w.WriteHeader(201)
	}))
	defer backend.Close()
	host.Backend = backend.Listener.Addr().String()
	savePublish(t, m, baseHost(), 0)
	srv := httptest.NewServer(m.Handler())
	defer srv.Close()
	ask := func(req string, expect int) {
		t.Helper()
		c, e := net.Dial("tcp", srv.Listener.Addr().String())
		if e != nil {
			t.Fatal(e)
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		io.WriteString(c, req)
		b := bufio.NewReader(c)
		res, e := http.ReadResponse(b, nil)
		if e != nil {
			t.Fatal(e)
		}
		if res.StatusCode != expect {
			t.Fatalf("got %s want %d", res.Status, expect)
		}
		if expect == 200 {
			var buf [4]byte
			if _, e = io.ReadFull(b, buf[:]); e != nil || string(buf[:]) != "ping" {
				t.Fatal("tunnel", e)
			}
		}
	}
	tunnel := "CONNECT example.test:443 HTTP/1.1\r\nHost: example.test:443\r\n\r\nping"
	ask(tunnel, 403)
	host.Enabled = true
	host = saveForward(t, m, host)
	ask(tunnel, 200)
	ask("GET http://example.test/demo?q=1 HTTP/1.1\r\nHost: example.test\r\n\r\n", 201)
	host.ACL = []gateway.ACLRule{{ID: "test", Enabled: true, Allow: []gateway.ACLGrant{{Conditions: []gateway.MatchCondition{{Source: "ip", Operator: "equals", Value: "127.0.0.1"}}}}}}
	host = saveForward(t, m, host)
	ask(tunnel, 200)
	ask("GET http://example.test/demo?q=1 HTTP/1.1\r\nHost: example.test\r\nProxy-Authorization: sample\r\n\r\n", 201)
	ask("CONNECT example.test:0 HTTP/1.1\r\nHost: example.test:0\r\n\r\n", 400)

	host.ACL[0].Except[0].Conditions = append(host.ACL[0].Except[0].Conditions, gateway.MatchCondition{Source: "port", Operator: "regex", Value: "^(8080|8443)$"})
	host = saveForward(t, m, host)
	ask("CONNECT sub.example.test:8443 HTTP/1.1\r\nHost: sub.example.test:8443\r\n\r\nping", 200)
	ask("CONNECT sub.example.test:22 HTTP/1.1\r\nHost: sub.example.test:22\r\n\r\n", 403)
	ask("GET http://sub.example.test:8080/demo HTTP/1.1\r\nHost: sub.example.test:8080\r\n\r\n", 201)
	for _, addr := range []string{"proxy.example.com:8080", "203.0.113.8:8080", "[2001:db8::1]:80"} {
		host.Backend = addr
		host = saveForward(t, m, host)
	}
}

func TestProxyServiceACLAndRotation(t *testing.T) {
	m, _, _ := manager(t)
	host := gateway.ForwardConfig{}
	host.Enabled = true
	host.Backend = "demo-proxy-test"
	host.ACL = []gateway.ACLRule{{ID: "trusted", Enabled: true, Scope: []gateway.MatchCondition{{Source: "method", Operator: "equals", Value: "GET"}}, Allow: []gateway.ACLGrant{{Conditions: []gateway.MatchCondition{{Source: "ip", Operator: "cidr", Value: "192.0.2.0/24"}}}}}}
	host = saveForward(t, m, host)
	check := func(method, ip string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "http://example.test/echo", nil)
		r.RemoteAddr = ip + ":12345"
		r.Header.Set("X-Real-IP", "192.0.2.7")
		r.Header.Set("X-Request-Id", "test")
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("got %d for %s from %s, want %d", w.Code, method, ip, want)
		}
	}
	check("GET", "198.51.100.1", 403)

	for _, status := range []int{201, 202} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) }))
		addr := server.Listener.Addr().String()
		discover.SetNode(host.Backend, addr, 1)
		check("GET", "192.0.2.1", status)
		check("HEAD", "192.0.2.1", status)
		discover.SetNode(host.Backend, addr, 0)
		server.Close()
	}
	host.ACL[0].Mode = "observe"
	host = saveForward(t, m, host)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer server.Close()
	addr := server.Listener.Addr().String()
	discover.SetNode(host.Backend, addr, 1)
	defer discover.SetNode(host.Backend, addr, 0)
	check("GET", "198.51.100.1", 204)
}

func saveForward(t *testing.T, m *gateway.Manager, f gateway.ForwardConfig) gateway.ForwardConfig {
	t.Helper()
	cfg, err := m.SaveForward(f, "test")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
