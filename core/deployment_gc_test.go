package gateway_test

import (
	"fmt"
	"github.com/api-go/cast"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/log"
	"github.com/api-go/redis"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestHistoryLimit(t *testing.T) {
	if m, err := gateway.NewManager(gateway.Config{DataDir: t.TempDir(), VersionRetentionCount: -1}, nil); err == nil {
		m.Close()
		t.Fatal("negative limit accepted")
	}
	for _, tc := range []struct{ limit, want int }{{0, 5}, {2, 2}, {30, 20}} {
		dir := t.TempDir()
		m, err := gateway.NewManager(gateway.Config{DataDir: dir, VersionRetentionCount: tc.limit}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		root := filepath.Join(dir, "deployment")
		if err = file.Mkdir(root); err != nil {
			t.Fatal(err)
		}
		var rows []string
		for i := range 20 {
			rows = append(rows, fmt.Sprintf(`{"app":{"id":"demo","tag":"v%d"}}`, i))
		}
		path := filepath.Join(root, "config.json")
		if err = file.WriteBytes(path, []byte(`{"releasehistory":{"demo":[`+strings.Join(rows, ",")+`]}}`)); err != nil {
			t.Fatal(err)
		}
		if err = m.PruneArtifactsForTest(); err != nil {
			t.Fatal(err)
		}
		raw, err := file.ReadBytes(path)
		if err != nil {
			t.Fatal(err)
		}
		state, err := cast.FromJSON[struct {
			ReleaseHistory map[string][]struct{ App struct{ Tag string } }
		}](raw)
		h := state.ReleaseHistory["demo"]
		if err != nil || len(h) != tc.want || h[0].App.Tag != fmt.Sprintf("v%d", 20-tc.want) || h[len(h)-1].App.Tag != "v19" {
			t.Fatalf("limit %d: %v %v", tc.limit, h, err)
		}
	}
}

func TestDeploymentRetention(t *testing.T) {
	dir := t.TempDir()
	m, e := gateway.NewManager(gateway.Config{DataDir: dir}, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	root := filepath.Join(dir, "deployment")
	write := func(name, data string, old bool) {
		p := filepath.Join(root, name)
		if e := file.Mkdir(filepath.Dir(p)); e != nil {
			t.Fatal(e)
		}
		if e := file.WriteBytes(p, []byte(data)); e != nil {
			t.Fatal(e)
		}
		if old {
			at := time.Now().Add(-48 * time.Hour)
			if e := os.Chtimes(p, at, at); e != nil {
				t.Fatal(e)
			}
		}
	}
	history := strings.Repeat(`{"started":"2025-01-01T00:00:00Z","app":{"id":"demo","tag":"rollback"}},`, 20)
	write("config.json", `{"releasehistory":{"demo":[`+strings.TrimSuffix(history, ",")+`]},"releases":{"demo":{"app":{"id":"demo","tag":"current"}}}}`, false)
	for _, tag := range []string{"current", "rollback", "old"} {
		p := "versions/demo/" + tag
		write(p+"/bin", "data", false)
		if e := os.Chtimes(filepath.Join(root, p), time.Unix(1, 0), time.Unix(1, 0)); e != nil {
			t.Fatal(e)
		}
	}
	shared, orphan, fresh := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	write("packages/"+shared, `{"fullarchive":true,"app":"demo","tag":"current","chunks":["`+shared+`"]}`, false)
	write("packages/"+orphan, `{"fullarchive":true,"app":"demo","tag":"old","chunks":["`+shared+`","`+orphan+`"]}`, false)
	for _, id := range []string{shared, orphan, fresh} {
		write("chunks/"+id, "data", id != fresh)
	}
	for range 2 {
		if e := m.PruneArtifactsForTest(); e != nil {
			t.Fatal(e)
		}
	}
	for _, name := range []string{"versions/demo/old", "packages/" + orphan, "chunks/" + orphan} {
		if _, e := os.Stat(filepath.Join(root, name)); !os.IsNotExist(e) {
			t.Errorf("not removed %s", name)
		}
	}
	for _, name := range []string{"versions/demo/current/bin", "versions/demo/rollback/bin", "chunks/" + shared, "chunks/" + fresh, "packages/" + shared} {
		if _, e := os.Stat(filepath.Join(root, name)); e != nil {
			t.Error(e)
		}
	}
}

func TestRedisArtifactRetention(t *testing.T) {
	addr := os.Getenv("GATEWAY_RETENTION_TEST_REDIS")
	if addr == "" {
		t.Skip("requires disposable Redis")
	}
	prefix := fmt.Sprintf("gateway-retention-%d", time.Now().UnixNano())
	rd := redis.GetRedis(addr, log.DefaultLogger)
	dir := t.TempDir()
	m, err := gateway.NewManager(gateway.Config{DataDir: dir, Redis: addr, Prefix: prefix, AdminDisabled: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		for _, k := range rd.Do("KEYS", prefix+":*").Strings() {
			rd.Do("DEL", k)
		}
	}()
	defer m.Close()
	k := prefix + ":deployment:"
	d := strings.Repeat("a", 64)
	for _, tag := range []string{"base", "old", "delta"} {
		if err = file.Mkdir(filepath.Join(dir, "deployment", "versions", "demo", tag)); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"app":"demo","tag":"%s","fullarchive":true,"chunks":["%s"]}`, tag, d)
		if tag == "delta" {
			raw = fmt.Sprintf(`{"app":"demo","tag":"delta","base":"base","files":[{"path":"bin","digest":"%s","size":1}]}`, d)
		}
		if e := rd.Do("SET", k+"version:demo/"+tag, raw).Error; e != nil {
			t.Fatal(e)
		}
		if e := rd.Do("RPUSH", k+"versions", "demo/"+tag).Error; e != nil {
			t.Fatal(e)
		}
	}
	now := time.Now().Add(time.Second).UnixNano()
	if e := rd.Do("SET", k+"configuration", fmt.Sprintf(`{"retiredtags":{"demo":{"base":%d,"old":%d}},"apps":{"demo":{"id":"demo","tag":"delta"}}}`, now, now)).Error; e != nil {
		t.Fatal(e)
	}
	if err = m.PruneArtifactsForTest(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rd.Do("LRANGE", k+"versions", 0, -1).Strings(), ","); got != "demo/base,demo/delta" {
		t.Fatal(got)
	}
	if file.Exists(filepath.Join(dir, "deployment", "versions", "demo", "old")) || !file.Exists(filepath.Join(dir, "deployment", "versions", "demo", "base")) {
		t.Fatal("unexpected retained trees")
	}
}
