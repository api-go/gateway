package gateway_test

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
	"golang.org/x/net/http2"
)

// Use a real Service TLS listener so HTTP/2 request classification is exercised.
// The ordinary origin and the proxy share one connection and the same SNI.
func TestForwardH2Streams(t *testing.T) {
	const credential = "Basic dGVzdDp0ZXN0"
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Access-Token") != "" || r.Header.Get("X-Example-Forward-Context") != "" {
			t.Error("leaked internal credential")
		}
		if r.Header.Get("Proxy-Authorization") != credential {
			w.Header().Add("Proxy-Authenticate", "Basic realm=\"test\"")
			w.Header().Add("Proxy-Authenticate", "Bearer")
			w.WriteHeader(407)
			return
		}
		if r.Method != http.MethodConnect {
			if r.RequestURI != "http://target.test/file?q=1" {
				t.Error("incorrect proxy URI", r.RequestURI)
			}
			w.WriteHeader(204)
			return
		}
		if r.Host != "[2001:db8::1]:443" {
			t.Error("incorrect authority", r.Host)
		}
		c, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(8 * time.Second))
		io.WriteString(c, "HTTP/1.1 200 OK\r\n\r\nhello")
		if _, err := io.Copy(c, rw.Reader); err == nil {
			io.WriteString(c, "end")
		}
	}))
	defer backend.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Error("leaked proxy credential to origin")
		}
		w.WriteHeader(201)
	}))
	defer origin.Close()
	m, ws, _ := managerListening(t, "127.0.0.1:0,https")
	h := baseHost()
	h.Domains = []string{"example.com"}
	h.HTTPS.Mode = "adaptive"
	h.HTTPS.Redirect = "off"
	h.Forward = &gateway.ForwardConfig{Enabled: true, DefaultTarget: backend.URL}
	h.ACL = []gateway.ACLRule{{ID: "scope", Direction: "forward", Enabled: true, Action: "allow", Conditions: []gateway.MatchCondition{{Source: "ip", Operator: "equals", Value: "127.0.0.1"}, {Source: "port", Operator: "regex", Value: "^(443|80)$"}}}}
	h.Proxies = []service.ProxyRule{{Path: "/*", To: origin.URL + "/*"}}
	savePublish(t, m, h, 0)
	cert := httptest.NewTLSServer(http.NotFoundHandler())
	defer cert.Close()
	ws.SetCertificateProvider(func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &cert.TLS.Certificates[0], nil })
	startStreams(t, ws)
	cfg := cert.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.ServerName = "example.com"
	cfg.NextProtos = []string{"h2"}
	sock, err := tls.DialWithDialer(&net.Dialer{Timeout: 3 * time.Second}, "tcp", ws.Addrs[0], cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sock.Close()
	sock.SetDeadline(time.Now().Add(10 * time.Second))
	cc, err := new(http2.Transport).NewClientConn(sock)
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	call := func(method, addr, auth string, body io.Reader, status int) *http.Response {
		t.Helper()
		r, e := http.NewRequestWithContext(ctx, method, addr, body)
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("X-Example-Forward-Context", "forged")
		r.Header.Set("Access-Token", "forged")
		if auth != "" {
			r.Header.Set("Proxy-Authorization", auth)
		}
		res, e := cc.RoundTrip(r)
		if e != nil {
			t.Fatal(e)
		}
		if res.ProtoMajor != 2 || res.StatusCode != status {
			res.Body.Close()
			t.Fatalf("%s %s: got %d want %d", method, addr, res.StatusCode, status)
		}
		if status == 407 && len(res.Header.Values("Proxy-Authenticate")) != 2 {
			t.Error("missing authentication challenges")
		}
		return res
	}
	const dst = "https://[2001:db8::1]:443"
	call("CONNECT", dst, "", nil, 407).Body.Close()
	call("CONNECT", "https://target.test:22", credential, nil, 403).Body.Close()
	call("GET", "http://target.test/file?q=1", "", nil, 407).Body.Close()
	call("GET", "http://target.test/file?q=1", credential, nil, 204).Body.Close()
	in, out := io.Pipe()
	defer out.Close()
	res := call("CONNECT", dst, credential, in, 200)
	defer res.Body.Close()
	expect := func(s string) {
		t.Helper()
		b := make([]byte, len(s))
		if _, e := io.ReadFull(res.Body, b); e != nil || string(b) != s {
			t.Fatalf("tunnel: got %q want %q (%v)", b, s, e)
		}
	}
	expect("hello")
	for _, s := range []string{"ping", "test\x00payload"} {
		if _, e := io.WriteString(out, s); e != nil {
			t.Fatal(e)
		}
		expect(s)
	}
	call("GET", "https://example.com/reverse", credential, nil, 201).Body.Close()
	out.Close()
	expect("end")
	if b, e := io.ReadAll(res.Body); len(b) != 0 || e != nil {
		t.Fatal("trailing data", len(b), e)
	}
	// Resetting one stream must not close unrelated streams on this session.
	in2, out2 := io.Pipe()
	defer out2.Close()
	reset := call("CONNECT", dst, credential, in2, 200)
	if _, e := io.ReadFull(reset.Body, make([]byte, 5)); e != nil {
		t.Fatal(e)
	}
	reset.Body.Close()
	call("GET", "https://example.com/after", credential, nil, 201).Body.Close()
}
