package gateway_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
)

func TestGatewayHealthHost(t *testing.T) {
	probe := baseHost()
	probe.ID = "gateway-probe"
	probe.Domains = []string{"probe.test"}
	probe.ACL = []gateway.ACLRule{{
		ID: "health-access", Enabled: true,
		Scope: []gateway.MatchCondition{{Source: "path", Operator: "equals", Value: "/healthz"}},
		Allow: []gateway.ACLGrant{{Conditions: []gateway.MatchCondition{{
			Source: "header", Name: "X-Probe", Operator: "equals", Value: "allowed",
		}}}},
	}}
	business := baseHost()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("upstream got path %q, want /healthz", r.URL.Path)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer upstream.Close()
	for _, host := range []*gateway.Host{&probe, &business} {
		host.Proxies = []service.ProxyRule{{Path: "/*", To: upstream.URL + "/"}}
	}
	config := gateway.Config{DataDir: t.TempDir(), AdminDisabled: true, HealthHostID: probe.ID}
	m, err := gateway.NewManager(config, service.NewWebServer())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	savePublish(t, m, probe, 0)
	savePublish(t, m, business, 0)

	for _, tc := range []struct {
		name, method, host, path, credential string
		status                               int
		body                                 string
	}{
		{"ACL denies", "GET", "probe.test", "/healthz", "", 403, "access denied"},
		{"ACL allows local response", "GET", "probe.test", "/healthz", "allowed", 200, "OK"},
		{"unsupported method", "POST", "probe.test", "/healthz", "allowed", 405, ""},
		{"business health forwarded", "GET", "example.test", "/healthz", "", 202, ""},
		{"unmatched host", "GET", "unknown.test", "/healthz", "allowed", 404, ""},
		{"old path on probe host", "GET", "probe.test", "/_discover/health", "allowed", 404, ""},
		{"old path on business host", "GET", "example.test", "/_discover/health", "", 404, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(tc.method, "http://"+tc.host+tc.path, nil)
			request.Header.Set("X-Probe", tc.credential)
			response := httptest.NewRecorder()
			m.Handler().ServeHTTP(response, request)
			if response.Code != tc.status || tc.body != "" && response.Body.String() != tc.body {
				t.Fatalf("got status %d and body %q, want status %d and body %q", response.Code, response.Body.String(), tc.status, tc.body)
			}
		})
	}
}
