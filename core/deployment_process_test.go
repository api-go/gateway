package gateway_test

import (
	"github.com/api-go/cast"
	gateway "github.com/api-go/gateway/core"
	"net/http"
	"testing"
)

func TestNativeNodeSelection(t *testing.T) {
	_, _, cfg := manager(t)
	m, e := gateway.NewManager(cfg, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	h := m.AdminHandler()
	c, csrf := login(t, h, "admin", "gateway-test-password")
	resp := adminRequest(t, h, "/api/deployment", nil, c, csrf)
	s, e := cast.FromJSON[struct {
		Nodes map[string]struct{ Address, Fingerprint string }
	}](resp.Body.Bytes())
	if e != nil || s.Nodes["gw-local"].Address != "127.0.0.1:0" || s.Nodes["gw-local"].Fingerprint != "local-process" {
		t.Fatal("missing built-in node", resp.Code, e)
	}
	app := map[string]any{"id": "local-service", "replicas": 1, "ports": []map[string]int{{"host": 19345}}, "image": "ubuntu:24.04", "nodes": []string{"gw-local"}}
	rejected := func() {
		t.Helper()
		r := adminRequest(t, h, "/api/deployment/publish", map[string]any{"app": app}, c, csrf)
		if r.Code != http.StatusConflict {
			t.Fatal(r.Code, r.Body.String())
		}
	}
	rejected()
	app["image"] = "process"
	app["pinned"] = true
	app["tag"] = "v1"
	app["command"] = []string{"../forbidden"}
	rejected()
	app["command"] = []string{"./service"}
	app["ports"] = []map[string]int{{"host": 19345, "container": 80}}
	rejected()
}
