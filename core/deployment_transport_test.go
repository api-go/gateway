package gateway_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"

	gateway "github.com/api-go/gateway/core"
)

func TestDeploymentChunkRequiresAuthentication(t *testing.T) {
	manager, err := gateway.NewManager(gateway.Config{
		DataDir: t.TempDir(),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()

	chunk := []byte("deployment artifact")
	path := fmt.Sprintf("/api/v1/deployment/chunks/%x", sha256.Sum256(chunk))
	response := httptest.NewRecorder()
	manager.AdminHandler().ServeHTTP(response, httptest.NewRequest(
		http.MethodPut, path, bytes.NewReader(chunk),
	))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated upload returned %d", response.Code)
	}
}

func TestDeploymentDeltaReconstructsCompleteVersion(t *testing.T) {
	_, _, config := manager(t)
	m, err := gateway.NewManager(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	put := func(path string, body []byte, status int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPut, "http://example.com"+path, bytes.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s returned %d, want %d: %s", path, w.Code, status, w.Body)
		}
	}
	digest := func(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
	manifestFile := func(name, content string) map[string]any {
		return map[string]any{"path": name, "digest": digest([]byte(content)), "size": len(content)}
	}
	baseTime := time.Date(2026, 12, 15, 3, 4, 5, 0, time.UTC)
	upload := func(tag, base string, updates map[string]string, files ...map[string]any) {
		t.Helper()
		var data bytes.Buffer
		archive := zip.NewWriter(&data)
		for name, contents := range updates {
			modified := baseTime
			if tag == "v2" {
				modified = modified.Add(time.Hour)
			}
			out, err := archive.CreateHeader(&zip.FileHeader{Name: name, Modified: modified, Method: zip.Deflate})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := out.Write([]byte(contents)); err != nil {
				t.Fatal(err)
			}
		}
		if err := archive.Close(); err != nil {
			t.Fatal(err)
		}
		chunk := digest(data.Bytes())
		put("/api/deployment/chunks/"+chunk, data.Bytes(), http.StatusNoContent)
		body, err := cast.ToJSONBytes(map[string]any{"app": "example", "tag": tag, "base": base, "chunks": []string{chunk}, "files": files})
		if err != nil {
			t.Fatal(err)
		}
		put("/api/deployment/versions", body, http.StatusCreated)
		if tag == "v1" {
			manifest, _ := cast.ToJSONBytes(map[string]any{"app": "worker", "tag": "a", "chunks": []string{chunk}, "fullArchive": true})
			put("/api/deployment/versions", manifest, http.StatusCreated)
			req := httptest.NewRequest("GET", "http://example.com/api/deployment/versions?packages=1", nil)
			req.AddCookie(cookie)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			catalog, e := cast.FromJSON[struct{ Packages []struct{ Chunks []string } }](rec.Body.Bytes())
			if e != nil || rec.Code != 200 || len(catalog.Packages) != 1 || catalog.Packages[0].Chunks[0] != chunk {
				t.Fatal(rec.Body.String())
			}
			reuse, _ := cast.ToJSONBytes(map[string]any{"app": "worker2", "tag": "b", "chunks": catalog.Packages[0].Chunks, "fullArchive": true})
			put("/api/deployment/versions", reuse, http.StatusCreated)
		}
	}
	upload("v1", "", map[string]string{"binary": "old", "keep": "unchanged", "remove": "obsolete"},
		manifestFile("binary", "old"), manifestFile("keep", "unchanged"), manifestFile("remove", "obsolete"))
	upload("v2", "v1", map[string]string{"binary": "new"}, manifestFile("binary", "new"), manifestFile("keep", "unchanged"))
	root := filepath.Join(config.DataDir, "deployment", "versions", "example")
	if err := file.Remove(filepath.Join(root, "v1")); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"binary": "new", "keep": "unchanged"} {
		path := filepath.Join(root, "v2", name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		modified := baseTime
		if name == "binary" {
			modified = modified.Add(time.Hour)
		}
		if !info.ModTime().Equal(modified) {
			t.Fatalf("%s: modification time %v, want %v", name, info.ModTime(), modified)
		}
		content, err := file.Read(path)
		if err != nil || content != want {
			t.Fatalf("%s: got %q (%v), want %q", name, content, err, want)
		}
	}
	if f, err := file.Open(filepath.Join(root, "v2", "remove")); err == nil {
		f.Close()
		t.Fatal("deleted file was retained")
	}
}

func TestDeploymentEnrollmentRegistersOnlyOnce(t *testing.T) {
	_, _, config := manager(t)
	config.DeploymentInstallURL = "https://example.com"
	m, err := gateway.NewManager(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	out := adminRequest(t, handler, "/api/deployment/nodes/install", map[string]string{}, cookie, csrf)
	if out.Code != http.StatusOK {
		t.Fatalf("installer creation: %d %s", out.Code, out.Body)
	}
	result, err := cast.FromJSON[map[string]string](out.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(result["install"], "'")
	if len(parts) != 3 {
		t.Fatal("installer command did not contain one URL")
	}
	verify := func(method, payload string, want int) {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, parts[1], strings.NewReader(payload)))
		if response.Code != want {
			t.Fatalf("%s: got %d, want %d: %s", method, response.Code, want, response.Body)
		}
		if method == http.MethodGet && want == http.StatusOK &&
			!strings.Contains(response.Body.String(), "ssh-keygen -lf") {
			t.Fatal("installer lacks host key collection")
		}
	}
	verify(http.MethodGet, "", http.StatusOK)
	payload := "node-a\n127.0.0.1\nSHA256:" + strings.Repeat("a", 43) + "\n8\n16384000\n"
	verify(http.MethodPost, payload, http.StatusCreated)
	verify(http.MethodPost, payload, http.StatusNotFound)
	out = adminRequest(t, handler, "/api/deployment", nil, cookie, csrf)
	if out.Code != http.StatusOK || !strings.Contains(out.Body.String(), "node-a") || !strings.Contains(out.Body.String(), "16384000") {
		t.Fatalf("registered hardware missing: %d %s", out.Code, out.Body)
	}
}

func TestDeploymentAutoscalingSettings(t *testing.T) {
	_, _, config := manager(t)
	m, err := gateway.NewManager(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")

	for _, tc := range []struct {
		name   string
		fields map[string]any
		status int
	}{
		{"fixed replicas", map[string]any{}, http.StatusAccepted},
		{"tcp health port", map[string]any{"healthProtocol": "tcp", "healthPort": 9000}, http.StatusAccepted},
		{"tcp published port", map[string]any{"healthProtocol": "tcp", "ports": []map[string]int{{"host": 9000}}}, http.StatusAccepted},
		{"tcp missing port", map[string]any{"healthProtocol": "tcp"}, http.StatusConflict},
		{"tcp with URL", map[string]any{"healthProtocol": "tcp", "healthPort": 9000, "healthURL": "/healthz"}, http.StatusConflict},
		{"unknown protocol", map[string]any{"healthProtocol": "udp", "healthPort": 9000}, http.StatusConflict},
		{"explicit fixed replicas", map[string]any{"maxReplicas": 2, "concurrency": 0}, http.StatusAccepted},
		{"custom startup and drain timeouts", map[string]any{"startTimeout": 120, "drainTimeout": 90}, http.StatusAccepted},
		{"startup timeout out of range", map[string]any{"startTimeout": 301}, http.StatusConflict},
		{"autoscaling and quotas", map[string]any{"maxReplicas": 5, "concurrency": 4, "cpuMilli": 250, "memoryMiB": 128}, http.StatusAccepted},
		{"inverted range", map[string]any{"maxReplicas": 1, "concurrency": 4}, http.StatusConflict},
		{"no concurrency target", map[string]any{"maxReplicas": 5}, http.StatusAccepted},
		{"no Discover service", map[string]any{"maxReplicas": 5, "concurrency": 4, "service": "", "healthPort": 8080}, http.StatusConflict},
		{"negative cpu", map[string]any{"cpuMilli": -1}, http.StatusConflict},
		{"negative memory", map[string]any{"memoryMiB": -1}, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := map[string]any{"id": "test-service", "image": "alpine", "replicas": 2, "service": "test-service"}
			for field, value := range tc.fields {
				app[field] = value
			}
			body, err := cast.ToJSONBytes(app)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPut, "http://example.com/api/deployment/apps", bytes.NewReader(body))
			request.AddCookie(cookie)
			request.Header.Set("Origin", "http://example.com")
			request.Header.Set("X-CSRF-Token", csrf)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", response.Code, tc.status, response.Body)
			}
		})
	}
}

func TestDeploymentRegistryConfigMovesToEnvEditor(t *testing.T) {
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
		path := "/api/deployment"
		if method == http.MethodPut {
			path += "/apps"
		}
		r := httptest.NewRequest(method, "http://example.com"+path, strings.NewReader(body))
		r.AddCookie(cookie)
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("X-CSRF-Token", csrf)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	if response := request(http.MethodPut, `{"id":"example","image":"alpine","files":{"registry":"redis://redis.test:6379/0","settings":"keep"}}`); response.Code != http.StatusAccepted {
		t.Fatalf("seed legacy config: %d %s", response.Code, response.Body)
	}
	type editorApp struct {
		Files map[string]string
	}
	type editorResponse struct {
		Apps map[string]editorApp
	}
	view := func() map[string]string {
		t.Helper()
		response := request(http.MethodGet, "")
		if response.Code != http.StatusOK {
			t.Fatalf("read config: %d %s", response.Code, response.Body)
		}
		state, err := cast.FromJSON[editorResponse](response.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		return state.Apps["example"].Files
	}
	files := view()
	if files["registry"] != "" || !strings.Contains(files["env.yaml"], "\n  Register: redis://redis.test:6379/0") || files["settings"] != "keep" {
		t.Fatalf("editor should show migrated env.yaml and preserve unrelated files: %#v", files)
	}
	if response := request(http.MethodPut, `{"id":"example","image":"alpine","files":{"env.yaml":"service:\n  Register: redis://new.test:6379/0\n","settings":"keep"}}`); response.Code != http.StatusAccepted {
		t.Fatalf("save converted configuration: %d %s", response.Code, response.Body)
	}
	files = view()
	if files["registry"] != "" || !strings.Contains(files["env.yaml"], "redis://new.test:6379/0") {
		t.Fatal("editor should show the updated Redis URL without a separate file")
	}
	raw, err := file.Read(filepath.Join(config.DataDir, "deployment", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"registry":"redis://new.test:6379/0\n"`) {
		t.Fatal("stored config must retain the compatibility file for older workers")
	}
	if response := request(http.MethodPut, `{"id":"example","image":"alpine","files":{"registry":"","settings":"keep"}}`); response.Code != http.StatusAccepted {
		t.Fatalf("retire legacy file: %d %s", response.Code, response.Body)
	}
	raw, err = file.Read(filepath.Join(config.DataDir, "deployment", "config.json"))
	if err != nil || strings.Contains(raw, `"registry"`) {
		t.Fatal("explicit legacy file retirement must remove the stored compatibility file")
	}
}

func TestDeploymentPersistsThreeInstancesOnOneDockerNode(t *testing.T) {
	_, _, config := manager(t)
	config.DeploymentInstallURL = "https://example.com"
	m, err := gateway.NewManager(config, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	payload, err := cast.ToJSONBytes(map[string]any{
		"id": "local", "address": "127.0.0.1:22", "cpu": 4, "memoryKiB": 8 * 1024 * 1024,
		"fingerprint": "SHA256:" + strings.Repeat("A", 43),
	})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "http://example.com/api/deployment/nodes", bytes.NewReader(payload))
	request.AddCookie(cookie)
	request.Header.Set("Origin", "http://example.com")
	request.Header.Set("X-CSRF-Token", csrf)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("node setup returned %d: %s", response.Code, response.Body)
	}
	release := adminRequest(t, handler, "/api/deployment/publish", map[string]any{
		"app": map[string]any{"id": "example", "service": "example", "image": "alpine:3.24.2",
			"nodes": []string{"local"}, "replicas": 3, "cpuMilli": 500, "memoryMiB": 128},
	}, cookie, csrf)
	if release.Code != http.StatusAccepted {
		t.Fatalf("publish returned %d: %s", release.Code, release.Body)
	}
	raw, err := file.Read(filepath.Join(config.DataDir, "deployment", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	type placement struct{ ID, InstanceID string }
	type state struct {
		Releases map[string]struct{ Nodes []placement }
	}
	persisted, err := cast.FromJSON[state](raw)
	if err != nil {
		t.Fatal(err)
	}
	nodes := persisted.Releases["example"].Nodes
	seen := map[string]bool{}
	for _, node := range nodes {
		if node.ID != "local" || len(node.InstanceID) != 10 || seen[node.InstanceID] {
			t.Fatalf("unexpected persisted placement: %+v", node)
		}
		seen[node.InstanceID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("expected three persisted placements, got %+v", nodes)
	}
}
