package gateway_test

import (
	"compress/gzip"
	"io"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/api-go/file"
)

func TestAdminAssetsCacheAndCompression(t *testing.T) {
	m, _, _ := manager(t)
	h := m.AdminHandler()
	get := func(path, encoding, tag string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Accept-Encoding", encoding)
		if tag != "" {
			r.Header.Set("If-None-Match", tag)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	index := get("/", "", "")
	ref := regexp.MustCompile(`/app.js\?v=[0-9a-f]{64}`).FindString(index.Body.String())
	if ref == "" || index.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("missing asset fingerprint or unsafe index caching")
	}
	raw := get("/app.js", "gzip;q=0", "")
	packed := get(ref, "gzip", "")
	if raw.Header().Get("Content-Encoding") != "" || packed.Header().Get("Content-Encoding") != "gzip" || !strings.Contains(packed.Header().Get("Cache-Control"), "immutable") {
		t.Fatal("invalid cache or encoding")
	}
	z, err := gzip.NewReader(packed.Body)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	body, err := io.ReadAll(z)
	if err != nil || string(body) != raw.Body.String() {
		t.Fatal("asset mismatch")
	}
	if get(ref, "gzip", packed.Header().Get("ETag")).Code != 304 || get(ref, "", packed.Header().Get("ETag")).Code != 200 {
		t.Fatal("variant validation failed")
	}
	if get("/api/deployment", "gzip", "").Header().Get("Cache-Control") != "no-store" {
		t.Fatal("private response cached")
	}
}

func TestDeploymentCardIsolation(t *testing.T) {
	m, _, config := manager(t)
	handler := m.AdminHandler()
	cookie, csrf := login(t, handler, "admin", "gateway-test-password")
	raw := `{"apps":{"off":{"id":"off","service":"shared","replicas":0,"files":{"note":"only-on-edit"}},"live":{"id":"live","service":"shared","replicas":1}},"releases":{"off":{"app":{"id":"off","replicas":0,"revision":"r1"},"done":true,"serviceConfig":"private-value"},"live":{"app":{"id":"live","replicas":1,"revision":"r2"},"done":true,"nodes":[{"endpoint":"127.0.0.1:8000"}]}}}`
	if err := file.Write(filepath.Join(config.DataDir, "deployment", "config.json"), raw); err != nil {
		t.Fatal(err)
	}
	get := func(query string) string {
		res := adminRequest(t, handler, "/api/deployment?"+query, nil, cookie, csrf)
		if res.Code != 200 {
			t.Fatal(res.Code)
		}
		return res.Body.String()
	}
	cards := get("view=cards")
	if !strings.Contains(cards, `"stopped":true`) || !strings.Contains(cards, `"stopped":false`) || strings.Contains(cards, "only-on-edit") || strings.Contains(cards, "private-value") {
		t.Fatal("bad overview")
	}
	edit := get("view=edit&id=off")
	if !strings.Contains(edit, "only-on-edit") || strings.Contains(edit, "private-value") || strings.Contains(edit, "r2") {
		t.Fatal("wrong scope for editor")
	}
	if !strings.Contains(get(""), "only-on-edit") {
		t.Fatal("full API changed")
	}
}
