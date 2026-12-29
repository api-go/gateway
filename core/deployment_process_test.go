package gateway_test

import (
	"github.com/api-go/cast"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	app["ports"] = []map[string]int{{"host": 19345}}
	app["service"] = "bad/name"
	rejected()
	app["service"] = "example-entry"
	r := adminRequest(t, h, "/api/deployment/publish", map[string]any{"app": app}, c, csrf)
	if r.Code/100 != 2 {
		t.Fatalf("named local deployment: %d %s", r.Code, r.Body.String())
	}
	state := adminRequest(t, h, "/api/deployment", nil, c, csrf)
	parsed, err := cast.FromJSON[struct {
		Apps map[string]struct{ Service string }
	}](state.Body.Bytes())
	if err != nil || parsed.Apps["local-service"].Service != "example-entry" {
		t.Fatal("service name lost")
	}
}

func TestManagedProcessConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.yaml")
	install := func(raw string) error {
		return gateway.InstallProcessConfigForTest(dir, map[string]string{"env.yaml": raw})
	}
	for _, raw := range []string{"app: one", "app: two"} {
		if err := install(raw); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("unsafe permissions", err)
		}
		text, err := file.Read(path)
		if err != nil || len(text) < len(raw) || text[len(text)-len(raw):] != raw {
			t.Fatal("configuration mismatch", err)
		}
	}
	if err := gateway.InstallProcessConfigForTest(dir, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("stale config")
	}
	if err := file.WriteBytes(path, []byte("app: custom")); err != nil {
		t.Fatal(err)
	}
	if install("app: overwrite") == nil {
		t.Fatal("unmanaged file replaced")
	}
}

func TestRemoteNativeForeground(t *testing.T) {
	scripts, err := gateway.RemoteNativeTestScripts()
	if err != nil {
		t.Fatal(err)
	}
	for _, script := range scripts {
		cmd := exec.Command("sh", "-n")
		cmd.Stdin = strings.NewReader(script)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("%s: %v", b, e)
		}
	}
	home := t.TempDir()
	base := filepath.Join(home, ".gateway-process", "demo")
	work := filepath.Join(base, "work")
	app := filepath.Join(base, "r1", "app")
	for _, dir := range []string{app, filepath.Join(work, "logs")} {
		if err = os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err = file.WriteBytes(filepath.Join(app, "server"), []byte(`#!/bin/sh
printf '%s|%s|%s|%s|%s' "$1" "$2" "$DEPLOYMENT_NODE_IP" "$DEPLOYMENT_INSTANCE_PORT" "$EXAMPLE"
`)); err != nil {
		t.Fatal(err)
	}
	if err = os.Chmod(filepath.Join(app, "server"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", scripts[0])
	cmd.Dir = work
	cmd.Env = []string{"HOME=" + home, "PATH=/bin:/usr/bin"}
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("%s: %v", out, e)
	}
	output, e := file.Read(filepath.Join(work, "logs", "console.log"))
	if e != nil || output != "a b|arg'$HOME|192.0.2.1|19876|sample" {
		t.Fatalf("unexpected output %q %v", output, e)
	}
}
