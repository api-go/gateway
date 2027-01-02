package gateway_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
	"github.com/quic-go/quic-go/http3"
)

func TestHTTP3OriginOnly(t *testing.T) {
	m, _, _ := manager(t)
	for _, target := range []string{"https://example.test:443/", "https://example.test/.well-known/masque/udp/example.test/443/"} {
		r := httptest.NewRequest("GET", target, nil)
		r.Method = "CONNECT"
		r.ProtoMajor = 3
		r.ProtoMinor = 0
		r.Proto = "HTTP/3.0"
		r.Header.Set("Proxy-Authorization", "Fixture")
		rec := httptest.NewRecorder()
		m.Handler().ServeHTTP(rec, r)
		if rec.Code != 403 || r.Header.Get("Proxy-Authorization") != "" {
			t.Fatal(rec.Code)
		}
	}
}

// Run with a UDP-capable test host and the Service HTTP/3 implementation.
func TestHTTP3Gateway(t *testing.T) {
	if os.Getenv("GATEWAY_HTTP3_INTEGRATION") != "1" {
		t.Skip("set GATEWAY_HTTP3_INTEGRATION=1")
	}
	for _, ip := range []string{"127.0.0.1", "::1"} {
		t.Run(ip, func(t *testing.T) {
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Proxy-Authorization") != "" || r.Header.Get("X-Forwarded-Proto") != "https" {
					t.Error("incorrect upstream identity")
				}
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Alt-Svc", `h3=":9876"`)
				w.Write([]byte(r.URL.RequestURI()))
				w.(http.Flusher).Flush()
				w.Write(body)
			}))
			defer origin.Close()
			m, ws, _ := managerListening(t, net.JoinHostPort(ip, "0")+",https")
			h := baseHost()
			h.HTTPS.Redirect = "off"
			h.Proxies = []service.ProxyRule{{Path: "/*", To: origin.URL + "/*"}}
			h.ACL = []gateway.ACLRule{{ID: "deny", Enabled: true, Action: "deny", Conditions: []gateway.MatchCondition{{Source: "path", Operator: "equals", Value: "/blocked"}}}}
			rec, err := m.SaveDraft(h, 0, "test")
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				cert, key := certificate(t, "example.test")
				saved, e := m.SetCertificate(h.ID, rec.Revision, string(cert), key, "test")
				if e != nil {
					t.Fatal(e)
				}
				rec, e = m.Publish(h.ID, saved.Revision, "test")
				if e != nil {
					t.Fatal(e)
				}
				if i == 0 {
					if e = ws.Start(t.Context(), nil); e != nil {
						t.Fatal(e)
					}
					defer ws.Stop(t.Context())
				}
				roots := x509.NewCertPool()
				if !roots.AppendCertsFromPEM(cert) {
					t.Fatal("invalid certificate")
				}
				tr := &http3.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: "example.test"}}
				defer tr.Close()
				client := http.Client{Transport: tr, Timeout: 4 * time.Second}
				for _, test := range []struct {
					path string
					code int
				}{{"/stream?x=1", 200}, {"/blocked", 403}, {"/_discover/health", 404}} {
					req, _ := http.NewRequest("POST", "https://"+ws.Addr+test.path, bytes.NewBufferString("body"))
					req.Host = "example.test"
					req.Header.Set("Proxy-Authorization", "Fixture")
					res, e := client.Do(req)
					if e != nil {
						t.Fatal(e)
					}
					b, e := io.ReadAll(res.Body)
					res.Body.Close()
					if e != nil || res.ProtoMajor != 3 || res.StatusCode != test.code || res.Header.Get("Alt-Svc") != "" || test.code == 200 && string(b) != test.path+"body" {
						t.Fatalf("%s %d %q %v", res.Proto, res.StatusCode, b, e)
					}
				}
				tr.Close()
			}
		})
	}
}
