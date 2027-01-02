package gateway_test

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/discover"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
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

func TestRetiredAuthCallback(t *testing.T) {
	m, _, _ := manager(t)
	legacy := gateway.ForwardConfig{Enabled: true, Backend: "default-proxy", AuthBackends: "selected-proxy", AuthApp: "proxy-auth-app"}
	if _, err := m.SaveForward(legacy, "test"); err == nil {
		t.Fatal("retired authentication callback accepted")
	}
	// A gateway must still start with a persisted legacy callback. Forwarding
	// stays denied until the owner explicitly migrates to a service route.
	cfg := gateway.Config{AdminDisabled: true, DataDir: t.TempDir()}
	data, err := cast.ToJSONBytes(gateway.State{Format: 1, Revision: 5, Forward: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if err := file.WriteBytes(filepath.Join(cfg.DataDir, "state.json"), data); err != nil {
		t.Fatal(err)
	}
	restarted, err := gateway.NewManager(cfg, service.NewWebServer())
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	for _, method := range []string{"GET", "CONNECT"} {
		uri := "http://example.test/path"
		if method == "CONNECT" {
			uri = "example.test:443"
		}
		req := httptest.NewRequest(method, uri, nil)
		req.TLS = &tls.ConnectionState{ServerName: "proxy.example"}
		req.Header.Set("Proxy-Authorization", "Basic YTpi")
		w := httptest.NewRecorder()
		restarted.Handler().ServeHTTP(w, req)
		if w.Code != 403 {
			t.Fatalf("legacy callback %s yielded %d", method, w.Code)
		}
	}
}

func TestHostForwardMigrationAndIsolation(t *testing.T) {
	m, _, _ := manager(t)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "CONNECT" {
			conn, buf, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
			io.CopyN(conn, buf, 4)
			return
		}
		if r.URL.Host != "destination.test" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("bad forwarded request")
		}
		w.WriteHeader(201)
	}))
	defer target.Close()
	f := saveForward(t, m, gateway.ForwardConfig{Enabled: true, Backend: target.Listener.Addr().String()})
	h := baseHost()
	h.HTTPS.Mode = "adaptive"
	h.Domains = []string{"example.test", "*.sub.test"}
	h.Forward = &f
	check := func(name string, code int) {
		t.Helper()
		req := httptest.NewRequest("GET", "http://destination.test/path", nil)
		if name != "" {
			req.TLS = &tls.ConnectionState{ServerName: name}
		}
		req.Header.Set("Proxy-Authorization", "test")
		w := httptest.NewRecorder()
		m.Handler().ServeHTTP(w, req)
		if w.Code != code {
			t.Fatalf("%s: %d want %d", name, w.Code, code)
		}
	}
	check("", 201)
	rec := savePublish(t, m, h, 0)
	check("", 403)
	check("other.test", 403)
	check("example.test", 201)
	check("PRODUCT.sub.test", 201)
	exact := baseHost()
	exact.ID = "other"
	exact.Domains = []string{"product.sub.test"}
	savePublish(t, m, exact, 0)
	check("product.sub.test", 403)
	if _, e := m.SaveForward(f, "admin"); e == nil {
		t.Fatal("global gate resurrected")
	}
	// Outer TLS SNI chooses this Host even when the target is completely different.
	site := httptest.NewTLSServer(m.Handler())
	defer site.Close()
	cfg := site.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.test"
	cfg.InsecureSkipVerify = true // isolated server certificate has only an IP SAN
	c, e := tls.Dial("tcp", site.Listener.Addr().String(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	io.WriteString(c, "CONNECT other.test:443 HTTP/1.1\r\nHost: other.test:443\r\n\r\nping")
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != 200 {
		t.Fatal("CONNECT", res, err)
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(br, b); err != nil || string(b) != "ping" {
		t.Fatal(err)
	}
	c.Close()
	h.Forward.DisableHTTP = true
	rec = savePublish(t, m, h, rec.Revision)
	check("example.test", 403)
	rec, err = m.Rollback(h.ID, 1, rec.Revision, "test")
	if err != nil {
		t.Fatal(err)
	}
	check("example.test", 201)
	if err = m.Delete(h.ID, rec.Revision, "test"); err != nil {
		t.Fatal(err)
	}
	check("example.test", 403)
	check("", 403)
}

func TestHostForwardValidation(t *testing.T) {
	h := baseHost()
	h.Forward = &gateway.ForwardConfig{Enabled: true, Backend: "proxy"}
	if gateway.ValidateHost(h) == nil {
		t.Fatal("no HTTPS")
	}
	h.HTTPS.Mode = "adaptive"
	if e := gateway.ValidateHost(h); e != nil {
		t.Fatal(e)
	}
	h.Forward.DisableHTTP = true
	h.Forward.DisableConnect = true
	if gateway.ValidateHost(h) == nil {
		t.Fatal("missing method")
	}
	h.Forward.DisableConnect = false
	h.Domains = []string{"*"}
	if gateway.ValidateHost(h) == nil {
		t.Fatal("wildcard proxy")
	}
	h.Domains = []string{"example.test"}
	h.Forward.DefaultAction = "unrecognized"
	if gateway.ValidateHost(h) == nil {
		t.Fatal("bad ACL")
	}
}
