package gateway_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/api-go/discover"
	"github.com/api-go/service"
)

func TestGatewayDiscoverCookieIsolation(t *testing.T) {
	if os.Getenv("GATEWAY_REDIS_INTEGRATION") != "1" {
		t.Skip("requires Redis-backed Service lifecycle")
	}
	m, server, _ := manager(t)
	startAffinityServer(t, server)
	for _, version := range []string{"1", "2"} {
		t.Run(version, func(t *testing.T) {
			backend := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login" {
					w.Header().Add("Set-Cookie", "sid=alice; Path=/; HttpOnly")
				}
				fmt.Fprintf(w, "%d:%s", r.ProtoMajor, r.Header.Get("Cookie"))
			}))
			protocols := new(http.Protocols)
			protocols.SetHTTP1(true)
			protocols.SetUnencryptedHTTP2(true)
			backend.Config.Protocols = protocols
			backend.Start()
			defer backend.Close()
			app := fmt.Sprintf("gateway-cookie-%d", affinitySequence.Add(1))
			discover.AddExternalApp(app, version)
			addr := backend.Listener.Addr().String()
			affinityFixtureNode(t, app, addr, 100)
			defer affinityFixtureNode(t, app, addr, 0)
			host := baseHost()
			host.Proxies = []service.ProxyRule{{Path: "/*", To: app + "/"}}
			var revision int64
			for _, record := range m.Hosts() {
				revision = record.Revision
			}
			savePublish(t, m, host, revision)
			for _, step := range []struct{ path, cookie string }{{"/login", ""}, {"/me", ""}, {"/me", "sid=bob"}, {"/me", ""}} {
				req := httptest.NewRequest(http.MethodGet, "http://example.test"+step.path, nil)
				if step.cookie != "" {
					req.Header.Set("Cookie", step.cookie)
				}
				response := httptest.NewRecorder()
				m.Handler().ServeHTTP(response, req)
				if response.Code != 200 || response.Body.String() != version+":"+step.cookie {
					t.Fatalf("%s cookie %q: status %d, body %q", step.path, step.cookie, response.Code, response.Body.String())
				}
				if step.path == "/login" && response.Header().Get("Set-Cookie") != "sid=alice; Path=/; HttpOnly" {
					t.Fatal("missing login cookie")
				}
			}
		})
	}
}
