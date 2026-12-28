package gateway

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/api-go/cast"
	"golang.org/x/net/http/httpguts"
)

type adminAsset struct {
	raw, compressed []byte
	version         string
}

func newAdminAsset(data []byte) adminAsset {
	var buf bytes.Buffer
	z := gzip.NewWriter(&buf)
	_, _ = z.Write(data)
	_ = z.Close()
	return adminAsset{data, buf.Bytes(), fmt.Sprintf("%x", sha256.Sum256(data))}
}

// Only immutable, embedded scripts and styles may be reused without revalidation.
// The HTML document always comes from the current binary.
var adminAssets = sync.OnceValue(func() map[string]adminAsset {
	assets := make(map[string]adminAsset)
	html, _ := adminFiles.ReadFile("web/index.html")
	_ = fs.WalkDir(adminFiles, "web", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		ext := path.Ext(name)
		if d.IsDir() || (ext != ".js" && ext != ".css") {
			return nil
		}
		data, err := adminFiles.ReadFile(name)
		if err != nil {
			return err
		}
		key := strings.TrimPrefix(name, "web")
		asset := newAdminAsset(data)
		assets[key] = asset
		html = bytes.ReplaceAll(html, []byte(`="`+key+`"`), []byte(`="`+key+"?v="+asset.version+`"`))
		return nil
	})
	assets["/"] = newAdminAsset(html)
	return assets
})

func acceptsAdminGzip(r *http.Request) bool {
	return r.Header.Get("Range") == "" && httpguts.HeaderValuesContainsToken(r.Header.Values("Accept-Encoding"), "gzip")
}

func serveAdminAsset(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != "GET" && r.Method != "HEAD" {
		return false
	}
	name := r.URL.Path
	if name == "" {
		name = "/"
	}
	if name != "/" && !strings.HasSuffix(name, ".js") && !strings.HasSuffix(name, ".css") {
		return false
	}
	asset, ok := adminAssets()[name]
	if !ok {
		return false
	}
	h := w.Header()
	data, tag := asset.raw, asset.version
	h.Add("Vary", "Accept-Encoding")
	if acceptsAdminGzip(r) {
		data = asset.compressed
		tag += "-gzip"
		h.Set("Content-Encoding", "gzip")
	}
	if name == "/" {
		name = "index.html"
	} else {
		h.Set("Cache-Control", "private, no-cache")
		if r.URL.Query().Get("v") == asset.version {
			h.Set("Cache-Control", "private, max-age=31536000, immutable")
		}
		h.Set("ETag", `"`+tag+`"`)
	}
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(data))
	return true
}

// Compress large read-only views. Authentication, credentials and streams
// continue to use their original response handlers.
func writeAdminView(w http.ResponseWriter, r *http.Request, value any) {
	w.Header().Add("Vary", "Accept-Encoding")
	if !acceptsAdminGzip(r) {
		writeJSON(w, 200, value)
		return
	}
	raw, err := cast.ToJSONBytes(value)
	if err != nil {
		http.Error(w, "serialization failed", 500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if len(raw) < 2048 {
		_, _ = w.Write(raw)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	z, _ := gzip.NewWriterLevel(w, gzip.BestSpeed)
	_, _ = z.Write(raw)
	_ = z.Close()
}
