package gateway_test

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/log"
	"github.com/api-go/redis"
	"github.com/api-go/service"
	"github.com/api-go/timer"
)

func TestDeploymentWriteIsNotReplayedAfterUpstreamBlackhole(t *testing.T) {
	if _, err := exec.LookPath("redis-server"); err != nil {
		t.Skip("redis-server is required for the isolated Gateway process fixture")
	}
	socket, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := socket.Addr().String()
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	_ = socket.Close()
	child := exec.Command("redis-server", "--bind", "127.0.0.1", "--port", port, "--save", "", "--appendonly", "no", "--dir", t.TempDir())
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	if err := timer.Retry(func() error {
		conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err != nil {
			return err
		}
		return conn.Close()
	}, timer.WithMaxRetries(40), timer.WithBackoff(25*time.Millisecond, 1)); err != nil {
		t.Fatal(err)
	}
	setting := "redis://" + address
	rd := redis.GetRedis(setting, log.DefaultLogger)
	var primaryWrites, secondaryWrites atomic.Int32
	release := make(chan struct{})
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/write" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		primaryWrites.Add(1)
		// The write has happened, but all response bytes are withheld.
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(primary.Close)
	t.Cleanup(func() { close(release) })
	secondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/write" {
			http.NotFound(w, r)
			return
		}
		secondaryWrites.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(secondary.Close)
	serviceName := "blackhole-test"
	first := strings.TrimPrefix(primary.URL, "http://")
	second := strings.TrimPrefix(secondary.URL, "http://")
	for _, address := range []string{first, second} {
		if result := rd.Do("HSET", serviceName, address, 100); result.Error != nil {
			t.Fatal(result.Error)
		}
		if result := rd.Do("SETEX", serviceName+"_"+address, 60, "1"); result.Error != nil {
			t.Fatal(result.Error)
		}
	}
	config := gateway.Config{DataDir: t.TempDir(), Redis: setting, Prefix: "gateway-write-test", NodeID: "seed", AdminDisabled: true}
	seed, err := gateway.NewManager(config, service.NewWebServer())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seed.Close)
	host := baseHost()
	host.Monitor = gateway.MonitorConfig{Configured: true}
	host.Proxies = []service.ProxyRule{{Path: "/*", To: serviceName + "/*"}}
	host.Affinity = gateway.AffinityConfig{Mode: "manual", Source: "header", Name: "route", Missing: "reject",
		Mappings: []gateway.AffinityMapping{{Values: []string{"primary"}, Nodes: []string{first, second}},
			{Values: []string{"secondary"}, Nodes: []string{second}}}}
	savePublish(t, seed, host, 0)
	config.NodeID, config.DataDir = "worker", t.TempDir()
	node := startAffinityLVSNode(t, config, serviceName)
	if err := timer.Retry(func() error {
		response, err := http.Get(node.control)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		content, err := io.ReadAll(response.Body)
		if err != nil {
			return err
		}
		if !strings.Contains(string(content), first) || !strings.Contains(string(content), second) {
			return errors.New("waiting for both Discover upstreams")
		}
		return nil
	}, timer.WithMaxRetries(40), timer.WithBackoff(50*time.Millisecond, 1)); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Timeout: 12 * time.Second}
	send := func(route string, body io.Reader) int {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, node.address+"/write", body)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host.Domains[0]
		req.Header.Set("Route", route)
		req.Header.Set("Idempotency-Key", fmt.Sprintf("test-write-%d", primaryWrites.Load()+secondaryWrites.Load()))
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.StatusCode
	}
	if code := send("secondary", strings.NewReader("control")); code != http.StatusOK {
		t.Fatal("healthy secondary did not accept the control write", code)
	}
	for i, body := range []io.Reader{strings.NewReader("payload"), nil} {
		if status := send("primary", body); status < 500 {
			t.Fatal(fmt.Sprintf("blackholed write status is %d", status))
		}
		if primaryWrites.Load() != int32(i+1) || secondaryWrites.Load() != 1 {
			t.Fatalf("write replayed or missed: primary=%d secondary=%d", primaryWrites.Load(), secondaryWrites.Load())
		}
	}
}
