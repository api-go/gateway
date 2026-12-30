package gateway_test

import (
	"github.com/api-go/service"
	"net/http"
	"net/http/httptest"

	"testing"
)

func TestOriginLoop(t *testing.T) {
	loop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(418) }))
	defer loop.Close()
	m, server, _ := managerListening(t, loop.Listener.Addr().String()+",http")
	normal := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	defer normal.Close()
	h := baseHost()

	var rev int64
	for _, tc := range []struct {
		url  string
		want int
	}{{normal.URL, 204}, {loop.URL, 502}, {normal.URL, 204}} {
		h.Proxies = []service.ProxyRule{{Path: "/*", To: tc.url + "/"}}
		v := savePublish(t, m, h, rev)
		rev = v.Revision
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, httptest.NewRequest("GET", "http://example.test/", nil))
		if w.Code != tc.want {
			t.Fatalf("got %d want %d", w.Code, tc.want)
		}
	}
}
