package gateway_test

import (
	"fmt"
	"github.com/api-go/cast"
	"github.com/api-go/safe"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestLocalCallDelivery(t *testing.T) {
	m, _, _ := manager(t)
	dir, e := os.MkdirTemp("/tmp", "gateway-calls-")
	if e != nil {
		t.Fatal(e)
	}
	defer os.RemoveAll(dir)
	syncCalls, e := m.TestLocalCaller(t.Context(), dir)
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, "processes", "a", fmt.Sprintf(".calls-%d", os.Getpid()))
	l, e := net.Listen("unix", path)
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	if e = os.Chmod(path, 0600); e != nil {
		t.Fatal(e)
	}
	var hits atomic.Int32
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		defer safe.ZeroMemory(raw)
		snap, e := cast.FromJSON[struct {
			App    string
			Tokens map[string]string
			Clear  bool
		}](raw)
		n := hits.Add(1)
		if e != nil || snap.App != "caller" || (n < 3 && snap.Tokens["target"] == "") || (n == 3 && !snap.Clear) {
			t.Error("bad managed snapshot")
		}
		if n == 1 {
			w.WriteHeader(503)
			return
		}
		w.WriteHeader(204)
	})}
	go server.Serve(l)
	defer server.Close()
	syncCalls(true)
	syncCalls(true)
	syncCalls(true)
	syncCalls(false)
	syncCalls(false)
	if hits.Load() != 3 {
		t.Fatalf("expected retry, successful delivery and revocation, got %d", hits.Load())
	}
}

func TestRemoteCallDelivery(t *testing.T) {
	m, _, _ := manager(t)
	var counts [2]atomic.Int32
	err := m.TestRemoteGrantBatch(t.Context(), func(id string, raw []byte) error {
		snap, e := cast.FromJSON[struct {
			App    string
			Tokens map[string]string
			Clear  bool
		}](raw)
		i := 0
		if id == "b" {
			i = 1
		}
		n := counts[i].Add(1)
		if e != nil || snap.App != "caller" || n == 1 && snap.Tokens["dst"] == "" || n == 2 && !snap.Clear {
			t.Error("invalid remote snapshot")
		}
		return nil
	})
	if err != nil || counts[0].Load() != 2 || counts[1].Load() != 2 {
		t.Fatal("unexpected remote deliveries", err)
	}
}
