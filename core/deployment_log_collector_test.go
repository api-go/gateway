package gateway_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/api-go/cast"
	gateway "github.com/api-go/gateway/core"
)

func TestLogCollectorDefaultsToDisabled(t *testing.T) {
	_, _, config := manager(t)
	m, err := gateway.NewManager(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	request := func(method, body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://example.com/api/log-collector", strings.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", csrf)
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		return resp
	}
	resp := request(http.MethodGet, "")
	if resp.Code != http.StatusOK {
		t.Fatalf("collector settings: %d %s", resp.Code, resp.Body.String())
	}
	settings, err := cast.FromJSON[struct {
		Policy struct{ Node string }
		Owner  string
	}](resp.Body.Bytes())
	if err != nil || settings.Policy.Node != "" || settings.Owner != "" {
		t.Fatalf("collector must start disabled: %+v %v", settings, err)
	}
	resp = request(http.MethodPost, `{"node":"unknown","interval":60}`)
	if resp.Code != http.StatusConflict {
		t.Fatalf("unknown node accepted: %d %s", resp.Code, resp.Body.String())
	}
	resp = request(http.MethodPost, `{"interval":120}`)
	if resp.Code != http.StatusOK {
		t.Fatalf("disabled settings could not be saved: %d %s", resp.Code, resp.Body.String())
	}
	resp = request(http.MethodGet, "")
	if resp.Code != http.StatusOK || !strings.Contains(resp.Body.String(), `"interval":120`) {
		t.Fatalf("monitor interval not persisted: %d %s", resp.Code, resp.Body.String())
	}
}
