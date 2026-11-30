package gateway_test

import (
	"context"
	"fmt"
	"github.com/api-go/cast"
	goCrypto "github.com/api-go/crypto"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/log"
	"github.com/api-go/redis"
	"github.com/api-go/service"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCompactMonitorCapsAndStickyFailure(t *testing.T) {
	m, _, config := manager(t)
	status := 503
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); fmt.Fprint(w, status) }))
	defer server.Close()
	host := baseHost()
	host.Proxies = []service.ProxyRule{{Path: "/*", To: server.URL}}
	savePublish(t, m, host, 0)
	// Legacy 35-day migration must fold daily counts and keep only 30 days/24 hours.
	legacy := []gateway.MonitorBucket{}
	for i := 0; i < 35*24; i++ {
		legacy = append(legacy, gateway.MonitorBucket{Time: time.Now().Truncate(time.Hour).Add(-time.Duration(i) * time.Hour), Checks: 2, Successes: 2, DurationTotalMS: 10})
	}
	// Legacy reader supports its original 720-hour maximum.
	legacy = legacy[:720]
	raw, _ := cast.ToJSONBytes(legacy)
	path := filepath.Join(config.DataDir, "monitor-hours", goCrypto.SHA256ToHex([]byte(host.ID))+".json")
	if err := file.WriteBytes(path, raw); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 15; i++ {
		if i == 1 {
			status = 200
		}
		if _, err := m.RunMonitorCheck(context.Background(), host.ID); err != nil {
			t.Fatal(err)
		}
	}
	history, err := m.MonitorHistory(host.ID)
	if err != nil || len(history) != 10 {
		t.Fatal("recent ring not capped", len(history), err)
	}
	rows, err := m.MonitorMatrix()
	if err != nil || len(rows[0].Days) > 30 || len(rows[0].Buckets) > 24 || len(rows[0].Days) < 29 {
		t.Fatal("period retention", rows, err)
	}
	current := rows[0].Buckets[len(rows[0].Buckets)-1]
	if current.Errors != 1 || current.LegacyErrors || current.Output == nil || current.Output.Status != 503 || current.Output.Body != "503" {
		t.Fatal("failed response/count not retained", current)
	}
	if current.Error == "" || current.Checks != 17 {
		t.Fatal("success cleared prior period failure", current)
	}
	raw, err = file.ReadBytes(filepath.Join(config.DataDir, "monitor-compact", goCrypto.SHA256ToHex([]byte(host.ID))+".json"))
	if err != nil {
		t.Fatal(err)
	}
	fields, _ := cast.FromJSON[map[string]string](raw)
	if len(fields) > 64 {
		t.Fatal("too many fields", len(fields))
	}
	for field, value := range fields {
		if strings.HasPrefix(field, "d:") || strings.HasPrefix(field, "h:") {
			counter, _ := cast.FromJSON[map[string]any]([]byte(value))
			if len(counter) != 8 || counter["total"] == nil || counter["times"] == nil || counter["error"] == nil {
				t.Fatal("unexpected counter schema", counter)
			}
		}
	}
	if file.Exists(path) {
		t.Fatal("legacy hourly artifact not removed")
	}
}
func TestRedisCompactRingAndAtomicCounters(t *testing.T) {
	if os.Getenv("GATEWAY_REDIS_INTEGRATION") != "1" {
		t.Skip("set GATEWAY_REDIS_INTEGRATION=1")
	}
	prefix := fmt.Sprintf("gateway-compact-test-%d", time.Now().UnixNano())
	rd := redis.GetRedis("127.0.0.1:6379", log.DefaultLogger)
	t.Cleanup(func() {
		for _, key := range rd.Do("KEYS", prefix+":*").Strings() {
			rd.Do("DEL", key)
		}
	})
	m, err := gateway.NewManager(gateway.Config{Redis: "127.0.0.1:6379", Prefix: prefix, DataDir: t.TempDir(), AdminDisabled: true}, service.NewWebServer())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) }))
	defer server.Close()
	host := baseHost()
	host.Proxies = []service.ProxyRule{{Path: "/*", To: server.URL}}
	savePublish(t, m, host, 0)
	for i := 0; i < 15; i++ {
		rd.Do("DEL", prefix+":monitor-lease:"+host.ID)
		if _, err := m.RunMonitorCheck(context.Background(), host.ID); err != nil {
			t.Fatal(err)
		}
	}
	fields := rd.Do("HGETALL", prefix+":monitor:"+host.ID).StringMap()
	if len(fields) != 12 {
		t.Fatal("expected 1 day + 1 hour + 10 recent fields", len(fields))
	}
	history, err := m.MonitorHistory(host.ID)
	if err != nil || len(history) != 10 {
		t.Fatal(err, len(history))
	}
	rows, err := m.MonitorMatrix()
	if err != nil || rows[0].Buckets[0].Checks != 15 || rows[0].Days[0].Checks != 15 || rows[0].Days[0].Errors != 15 || rows[0].Buckets[0].Errors != 15 {
		t.Fatal("lost counter increments", rows, err)
	}
	if history[len(history)-1].Failures != 15 {
		t.Fatal("streak counter lost when ring wrapped", history[len(history)-1].Failures)
	}

}

func TestMonitorPeriodKeepsLatestSuccess(t *testing.T) {
	m, _, _ := manager(t)
	count := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { count++; fmt.Fprint(w, count) }))
	defer server.Close()
	host := baseHost()
	host.Proxies = []service.ProxyRule{{Path: "/*", To: server.URL}}
	savePublish(t, m, host, 0)
	for i := 0; i < 2; i++ {
		if _, err := m.RunMonitorCheck(context.Background(), host.ID); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := m.MonitorMatrix()
	if err != nil {
		t.Fatal(err)
	}
	for _, bucket := range []gateway.MonitorBucket{rows[0].Buckets[len(rows[0].Buckets)-1], rows[0].Days[len(rows[0].Days)-1]} {
		if bucket.Checks != 2 || bucket.Errors != 0 || bucket.Error != "" || bucket.Output == nil || bucket.Output.Body != "2" {
			t.Fatal("latest success not retained", bucket)
		}
	}
}

func TestMonitorPeriodRecentResults(t *testing.T) {
	for _, storage := range []string{"local", "redis"} {
		t.Run(storage, func(t *testing.T) {
			if storage == "redis" && os.Getenv("GATEWAY_REDIS_INTEGRATION") != "1" {
				t.Skip("requires isolated Redis")
			}
			config := gateway.Config{DataDir: t.TempDir(), AdminDisabled: true, Prefix: fmt.Sprintf("gateway-recent-%d", time.Now().UnixNano())}
			var rd *redis.Redis
			if storage == "redis" {
				config.Redis = "127.0.0.1:6379"
				rd = redis.GetRedis(config.Redis, log.DefaultLogger)
				t.Cleanup(func() {
					for _, key := range rd.Do("KEYS", config.Prefix+":*").Strings() {
						rd.Do("DEL", key)
					}
				})
			}
			m, err := gateway.NewManager(config, service.NewWebServer())
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			status := 503
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); fmt.Fprint(w, status) }))
			defer upstream.Close()
			host := baseHost()
			host.Proxies = []service.ProxyRule{{Path: "/*", To: upstream.URL}}
			savePublish(t, m, host, 0)
			results := []bool{false, true, false, true, true, false, true}
			failures := 0
			for i, ok := range results {
				status = 503
				if ok {
					status = 200
				} else {
					failures++
				}
				if rd != nil {
					rd.Do("DEL", config.Prefix+":monitor-lease:"+host.ID)
				}
				if _, err := m.RunMonitorCheck(context.Background(), host.ID); err != nil {
					t.Fatal(err)
				}
				rows, err := m.MonitorMatrix()
				if err != nil {
					t.Fatal(err)
				}
				want := results[max(0, i-4) : i+1]
				for _, bucket := range []gateway.MonitorBucket{rows[0].Buckets[len(rows[0].Buckets)-1], rows[0].Days[len(rows[0].Days)-1]} {
					if !slices.Equal(bucket.Recent, want) || bucket.Checks != i+1 || bucket.Errors != failures || bucket.Successes != i+1-failures {
						t.Fatalf("period results/counts lost: got %+v, recent want %v", bucket, want)
					}
					if bucket.Output == nil || bucket.Output.Status != 503 {
						t.Fatal("recovery lost failure response", bucket)
					}
				}
			}
			restarted, err := gateway.NewManager(config, service.NewWebServer())
			if err != nil {
				t.Fatal(err)
			}
			defer restarted.Close()
			rows, err := restarted.MonitorMatrix()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(rows[0].Buckets[len(rows[0].Buckets)-1].Recent, results[2:]) || !slices.Equal(rows[0].Days[len(rows[0].Days)-1].Recent, results[2:]) {
				t.Fatal("recent results lost after restart")
			}
		})
	}
}

func TestLocalCompactMonitorOrdersChecksAfterTimestampCollision(t *testing.T) {
	m, _, config := manager(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	host := baseHost()
	host.Proxies = []service.ProxyRule{{Path: "/*", To: server.URL}}
	savePublish(t, m, host, 0)
	ctx := context.Background()
	first, err := m.RunMonitorCheck(ctx, host.ID)
	if err != nil || first.Failures != 1 {
		t.Fatalf("first failure count = %d, err = %v", first.Failures, err)
	}

	// Put the ordering timestamp ahead of the probe clock so every subsequent
	// sample requires a successor timestamp even when the test runs slowly.
	path := filepath.Join(config.DataDir, "monitor-compact", goCrypto.SHA256ToHex([]byte(host.ID))+".json")
	data, err := file.ReadBytes(path)
	if err != nil {
		t.Fatal(err)
	}
	fields, err := cast.FromJSON[map[string]string](data)
	if err != nil {
		t.Fatal(err)
	}
	latest := first.Time.Add(time.Hour).UnixMilli()
	fields["r:00"], err = cast.ToJSON(struct {
		At     int64
		Sample gateway.MonitorSample
	}{latest, first})
	if err != nil {
		t.Fatal(err)
	}
	data, err = cast.ToJSONBytes(fields)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.WriteBytes(path, data); err != nil {
		t.Fatal(err)
	}

	last := first
	for failures := 2; failures <= 12; failures++ {
		last, err = m.RunMonitorCheck(ctx, host.ID)
		if err != nil || last.Failures != failures {
			t.Fatalf("failure %d: count = %d, err = %v", failures, last.Failures, err)
		}
	}
	history, err := m.MonitorHistory(host.ID)
	if err != nil || len(history) != 10 {
		t.Fatalf("history length = %d, err = %v", len(history), err)
	}
	for i, sample := range history {
		if sample.Failures != i+3 {
			t.Fatalf("history[%d] failure count = %d, want %d", i, sample.Failures, i+3)
		}
	}
	if got := history[len(history)-1].Time.UnixMilli(); got != last.Time.UnixMilli() {
		t.Fatalf("last sample time = %d, want %d", got, last.Time.UnixMilli())
	}
}
