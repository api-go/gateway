package gateway_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/log"
	"github.com/api-go/service"
)

func TestProxyProtocolIngress(t *testing.T) {
	const local = "\r\n\r\n\x00\r\nQUIT\n\x20\x00\x00\x00"
	const ipv6 = "PROXY TCP6 2001:db8::7 2001:db8::1 1234 80\r\n"
	const v1 = "PROXY TCP4 192.0.2.7 192.0.2.1 1234 80\r\n"
	const v2 = "\r\n\r\n\x00\r\nQUIT\n\x21\x11\x00\x0c\xc0\x00\x02\x07\xc0\x00\x02\x01\x04\xd2\x00\x50"
	for _, tc := range []struct{ name, mode, proxy, want, plain string }{
		{"tls", "trusted", "127.0.0.1", "192.0.2.7", "203.0.113.1"},
		{"empty", "", "", "127.0.0.1", "127.0.0.1"},
		{"emptyTrusted", "trusted", "", "127.0.0.1", "127.0.0.1"},
		{"other", "trusted", "192.0.2.0/24", "127.0.0.1", "127.0.0.1"},
		{"trusted", "", "127.0.0.1", "192.0.2.7", "203.0.113.1"},
		{"cidr", "trusted", "127.0.0.0/8", "192.0.2.7", "203.0.113.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := service.NewWebServer()
			cfg := gateway.Config{DataDir: t.TempDir(), AdminDisabled: true}
			cfg.ClientIP.Mode = tc.mode
			if tc.proxy != "" {
				cfg.ClientIP.TrustedProxies = []string{tc.proxy}
			}
			m, err := gateway.NewManager(cfg, ws)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			ws.Config.Listen = "127.0.0.1:0,http"
			if tc.name == "tls" {
				cert, key := certificate(t, "example.test")
				pair, err := tls.X509KeyPair(cert, key)
				if err != nil {
					t.Fatal(err)
				}
				ws.SetCertificateProvider(func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return &pair, nil })
				ws.Config.Listen = "127.0.0.1:0,https"
			}
			ws.Config.ClientIP.Mode = "legacy"
			ws.SetRequestGate(func(r *service.Request, w *service.Response) bool {
				fmt.Fprint(w, r.ClientIp())
				return true
			})
			if err := ws.Start(context.Background(), log.DefaultLogger); err != nil {
				t.Fatal(err)
			}
			defer ws.Stop(context.Background())
			for _, frame := range []string{"", v1, v2, local, ipv6, "PROXY UNKNOWN\r\n"} {
				c, err := net.DialTimeout("tcp", ws.Addrs[0], 3*time.Second)
				if err != nil {
					t.Fatal(err)
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(3 * time.Second))
				if _, err := io.WriteString(c, frame); err != nil {
					t.Fatal(err)
				}
				if tc.name == "tls" {
					c = tls.Client(c, &tls.Config{ServerName: "example.test", InsecureSkipVerify: true})
				}
				rd := bufio.NewReader(c)
				for i := 0; i < 2; i++ {
					if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: example.test\r\nX-Request-ID: fake\r\nX-Real-IP: 203.0.113.1\r\nX-Forwarded-For: 198.51.100.9\r\n\r\n"); err != nil {
						t.Fatal(err)
					}
					resp, err := http.ReadResponse(rd, nil)
					if err != nil {
						t.Fatalf("%q: %v", frame, err)
					}
					body, err := io.ReadAll(resp.Body)
					resp.Body.Close()
					want := tc.want
					if frame == "" {
						want = tc.plain
					} else if frame == ipv6 && tc.want == "192.0.2.7" {
						want = "2001:db8::7"
					} else if frame == local || frame == "PROXY UNKNOWN\r\n" {
						want = "127.0.0.1"
					}
					if err != nil || string(body) != want {
						t.Fatalf("%q: got %s, %v, want %s", frame, body, err, want)
					}
				}
			}
		})
	}
}

func TestGatewayToDefaultServiceRelay(t *testing.T) {
	last := service.NewWebServer()
	last.SetRequestGate(func(r *service.Request, w *service.Response) bool {
		if r.Header().Get("X-Test-First-ID") != r.Header().Get("X-Request-ID") || r.Header().Get("X-Test-First-IP") != r.ClientIp() {
			w.WriteHeader(500)
			return true
		}
		fmt.Fprintf(w, "%s %s %s", r.ClientIp(), r.Header().Get("X-Real-IP"), r.Header().Get("X-Request-ID"))
		return true
	})
	backend := httptest.NewServer(last.Handler())
	defer backend.Close()
	middle := service.NewWebServer()
	middle.SetRequestGate(func(r *service.Request, w *service.Response) bool {
		// Keep the first downstream hop's values for comparison at the last hop.
		r.Header().Set("X-Test-First-ID", r.Header().Get("X-Request-ID"))
		r.Header().Set("X-Test-First-IP", r.ClientIp())
		return false
	})
	middle.Host("*").Proxy(0, "/", backend.URL+"/")
	relay := httptest.NewServer(middle.Handler())
	defer relay.Close()

	for _, tc := range []struct{ name, proxy, want, id string }{
		{"direct", "", "127.0.0.1", "relay-test"},
		{"trusted", "127.0.0.1", "192.0.2.7", "relay-test"},
		{"generated", "127.0.0.1", "192.0.2.7", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ws := service.NewWebServer()
			cfg := gateway.Config{DataDir: t.TempDir(), AdminDisabled: true}
			if tc.proxy != "" {
				cfg.ClientIP.TrustedProxies = []string{tc.proxy}
			}
			m, err := gateway.NewManager(cfg, ws)
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			host := baseHost()
			host.Proxies = []service.ProxyRule{{Path: "/*", To: relay.URL}}
			savePublish(t, m, host, 0)
			ws.Config.Listen = "127.0.0.1:0,http"
			if err := ws.Start(context.Background(), log.DefaultLogger); err != nil {
				t.Fatal(err)
			}
			defer ws.Stop(context.Background())
			c, err := net.DialTimeout("tcp", ws.Addrs[0], 3*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(5 * time.Second))
			idHeader := ""
			if tc.id != "" {
				idHeader = "X-Request-ID: " + tc.id + "\r\n"
			}
			if _, err := io.WriteString(c, "PROXY TCP4 192.0.2.7 192.0.2.1 1234 80\r\nGET / HTTP/1.1\r\nHost: example.test\r\n"+idHeader+"X-Real-IP: 203.0.113.9\r\nX-Forwarded-For: 203.0.113.10\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			resp, err := http.ReadResponse(bufio.NewReader(c), nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			fields := strings.Fields(string(body))
			if err != nil || len(fields) != 3 || fields[0] != tc.want || fields[1] != tc.want || (tc.id != "" && fields[2] != tc.id) {
				t.Fatalf("got %d %q, %v, want both IPs %q and request ID %q (generated if empty)", resp.StatusCode, body, err, tc.want, tc.id)
			}
		})
	}
}
