package gateway_test

import (
	"bytes"
	"crypto/ed25519"
	gateway "github.com/api-go/gateway/core"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	"github.com/api-go/safe"
	"golang.org/x/crypto/ssh"
)

func TestDeploymentDelete(t *testing.T) {
	m, _, config := manager(t)
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	path := filepath.Join(config.DataDir, "deployment", "config.json")
	remove := func(revision string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, "http://example.com/api/deployment/apps?id=demo&revision="+revision, nil)
		req.AddCookie(cookie)
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", csrf)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("want %d, got %d %s", want, response.Code, response.Body.String())
		}
	}
	for _, tc := range []struct {
		name, release  string
		replicas, want int
	}{
		{"stopped", `{"done":true}`, 0, 202},
		{"running", `{"done":true,"nodes":[{"id":"a"}]}`, 1, 409},
		{"publishing", `{"app":{"revision":"v1"}}`, 0, 409},
		{"scaling", `{"done":true,"scalePending":{"id":"a"}}`, 0, 409},
		{"missing node", `{"app":{"id":"demo","revision":"v1"},"error":"unavailable","nodes":[{"id":"a"}]}`, 1, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			release, err := cast.FromJSON[map[string]any](tc.release)
			if err != nil {
				t.Fatal(err)
			}
			state, err := cast.ToJSON(map[string]any{"apps": map[string]any{"demo": map[string]any{"id": "demo", "replicas": tc.replicas}}, "releases": map[string]any{"demo": release}})
			if err != nil {
				t.Fatal(err)
			}
			if err = file.Write(path, state); err != nil {
				t.Fatal(err)
			}
			revision := ""
			if release["app"] != nil {
				revision = "v1"
			}
			remove(revision, tc.want)
		})
	}
}

func TestDeleteFailedDeploymentVerifiesContainers(t *testing.T) {
	_, _, config := manager(t)
	config.DeploymentInstallURL = "https://example.com"
	m, err := gateway.NewManager(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	seed := safe.MakeSafeToken(ed25519.SeedSize)
	defer safe.ZeroMemory(seed)
	key := ed25519.NewKeyFromSeed(seed)
	defer safe.ZeroMemory(key)
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	server := &ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil }}
	server.AddHostKey(signer)
	node := map[string]any{"id": "local", "address": listener.Addr().String(), "fingerprint": ssh.FingerprintSHA256(signer.PublicKey()), "cpu": 2, "memoryKiB": 2048000}
	payload, err := cast.ToJSONBytes(node)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPut, "http://example.com/api/deployment/nodes", bytes.NewReader(payload))
	req.AddCookie(cookie)
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-CSRF-Token", csrf)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	if response.Code != 200 {
		t.Fatal(response.Body.String())
	}
	path := filepath.Join(config.DataDir, "deployment", "config.json")
	read := func() map[string]any {
		raw, err := file.Read(path)
		if err != nil {
			t.Fatal(err)
		}
		state, err := cast.FromJSON[map[string]any](raw)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	state := read()
	node["instanceID"] = "instanceA"
	state["apps"] = map[string]any{"demo": map[string]any{"id": "demo", "service": "shared", "replicas": 1}, "other": map[string]any{"id": "other", "service": "shared"}}
	state["releases"] = map[string]any{"demo": map[string]any{"app": map[string]any{"id": "demo", "revision": "v1", "service": "shared"}, "error": "probe timeout", "nodes": []any{node}}}
	raw, err := cast.ToJSON(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.Write(path, raw); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		revision, output string
		want             int
	}{{"old", "", 409}, {"v1", "container-id", 409}, {"v1", "", 202}} {
		if tc.revision == "v1" {
			go serveDeleteProbe(t, listener, server, tc.output)
		}
		req = httptest.NewRequest(http.MethodDelete, "http://example.com/api/deployment/apps?id=demo&revision="+tc.revision, nil)
		req.AddCookie(cookie)
		req.Header.Set("Origin", "http://example.com")
		req.Header.Set("X-CSRF-Token", csrf)
		response = httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != tc.want {
			t.Fatalf("want %d, got %d %s", tc.want, response.Code, response.Body.String())
		}
		apps := read()["apps"].(map[string]any)
		if apps["other"] == nil || (apps["demo"] == nil) != (tc.want == 202) {
			t.Fatal("incorrect deletion scope")
		}
	}
}

func serveDeleteProbe(t *testing.T, listener net.Listener, config *ssh.ServerConfig, output string) {
	conn, err := listener.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	server, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		t.Error(err)
		return
	}
	defer server.Close()
	go ssh.DiscardRequests(requests)
	ch, reqs, err := (<-channels).Accept()
	if err != nil {
		t.Error(err)
		return
	}
	defer ch.Close()
	req := <-reqs
	cmd := string(req.Payload)
	if req.Type != "exec" || !strings.Contains(cmd, "gateway.app=demo") || !strings.Contains(cmd, "demo-instanceA") || strings.Contains(cmd, "shared") || strings.Contains(cmd, "docker rm") {
		t.Error("unexpected container probe")
	}
	req.Reply(true, nil)
	ch.Write([]byte(output))
	ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
}
