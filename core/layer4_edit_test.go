package gateway_test

import (
	"errors"
	"net"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
)

func TestLayer4EditCluster(t *testing.T) {
	registry, _ := streamRegistry(t)
	newNode := func(id string, server *service.WebServer) *gateway.Manager {
		t.Helper()
		m, err := gateway.NewManager(gateway.Config{
			DataDir: t.TempDir(), Redis: registry, AdminDisabled: true, NodeID: id, Prefix: "test-edit",
		}, server)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		return m
	}
	writer := newNode("writer", service.NewWebServer())
	ws := service.NewWebServer()
	ws.Config.Listen = "127.0.0.1:0,tcp|[::1]:0,udp"
	worker := newNode("worker", ws)
	startStreams(t, ws)
	sockets := ws.TransportBindings()
	key := func(i int) string {
		_, port, _ := net.SplitHostPort(sockets[i].Address)
		return sockets[i].Network + "/" + port
	}
	connect := func(i int) net.Conn {
		t.Helper()
		c, err := net.DialTimeout(sockets[i].Network, sockets[i].Address, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	syncNode := func() {
		t.Helper()
		if err := worker.Reconcile(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(sockets, ws.TransportBindings()) {
			t.Fatal("rules changed local listeners")
		}
	}
	post := func(m *gateway.Manager, ch gateway.Layer4Change) gateway.Layer4Record {
		t.Helper()
		r, err := m.ChangeLayer4(ch, "test")
		if err != nil {
			t.Fatalf("%s %s to %s: %v", ch.Action, ch.Key, ch.DraftKey, err)
		}
		return r
	}
	conflict := func(m *gateway.Manager, ch gateway.Layer4Change) {
		t.Helper()
		if _, err := m.ChangeLayer4(ch, "test"); !errors.Is(err, gateway.ErrConflict) {
			t.Fatalf("expected conflict for %s %s to %s, got %v", ch.Action, ch.Key, ch.DraftKey, err)
		}
	}
	tcp, udp := key(0), key(1)
	a, b := streamEcho(t, "127.0.0.1:0", 'T'), streamEcho(t, "[::1]:0", 'U')
	original := gateway.Layer4Rule{Enabled: true, Target: "tcp://" + a, Allow: []string{"127.0.0.1"}}
	v1 := publishStream(t, writer, tcp, original, 0)
	syncNode()
	held := connect(0)
	streamCheck(t, held, 'T')
	edit := gateway.Layer4Change{Action: "preview", Key: tcp, DraftKey: udp, Revision: v1.Revision, Rule: original}
	if _, err := writer.ChangeLayer4(edit, "test"); err == nil {
		t.Fatal("preview did not check the destination protocol")
	}
	edit.Rule = gateway.Layer4Rule{Enabled: true, Target: "udp://" + b, Allow: []string{"::1"}}
	preview := post(writer, edit)
	if preview.DraftKey != udp || preview.Revision != v1.Revision {
		t.Fatal("preview changed revision")
	}
	edit.Action = "draft"
	draft := post(writer, edit)
	if draft.Current.Target != original.Target || draft.DraftKey != udp || draft.Version != v1.Version || draft.Revision == draft.Version {
		t.Fatal("draft replaced current")
	}
	syncNode()
	streamCheck(t, connect(0), 'T')
	conflict(worker, edit)
	conflict(worker, gateway.Layer4Change{Key: udp, Rule: edit.Rule, Action: "draft"})
	conflict(worker, gateway.Layer4Change{Key: tcp, DraftKey: "tcp/1", Action: "publish", Revision: draft.Revision})
	publish := gateway.Layer4Change{Key: tcp, Action: "publish", Revision: draft.Revision}
	v2 := post(worker, publish)
	if v2.Current.Target != edit.Rule.Target || v2.DraftKey != "" || len(v2.History) != 1 || v2.History[0].Key != tcp {
		t.Fatal("incorrect history")
	}
	syncNode()
	conflict(writer, publish)
	streamCheck(t, connect(1), 'U')
	streamCheck(t, held, 'T')
	denied := connect(0)
	denied.SetDeadline(time.Now().Add(time.Second))
	denied.Write([]byte("test"))
	if n, _ := denied.Read(make([]byte, 4)); n != 0 {
		t.Fatal("old listener still forwarding new connections")
	}
	// A new draft on the old port blocks rollback until it is removed.
	taken := post(writer, gateway.Layer4Change{Key: tcp, Action: "draft", Rule: original})
	rollback := gateway.Layer4Change{Key: udp, Action: "rollback", Version: v1.Version, Revision: v2.Revision}
	conflict(worker, rollback)
	streamCheck(t, connect(1), 'U')
	post(writer, gateway.Layer4Change{Key: tcp, Action: "delete", Revision: taken.Revision})
	restored := post(writer, rollback)
	if restored.Current.Target != original.Target || restored.History[0].Key != udp || restored.Version <= v2.Version {
		t.Fatal("rollback lost protocol")
	}
	syncNode()
	streamCheck(t, connect(0), 'T')
}

func TestLayer4EditLegacyPortHistory(t *testing.T) {
	cfg := gateway.Config{AdminDisabled: true, DataDir: t.TempDir()}
	const old = "tcp/8080"
	const dest = "tcp/9080"
	r := gateway.Layer4Rule{Target: "orders", Allow: []string{"127.0.0.1"}}
	legacy := gateway.State{Format: 1, Revision: 11, Streams: map[string]gateway.Layer4Record{
		old: {Revision: 9, Version: 9, Current: &r, Draft: r, History: []gateway.Layer4Version{{Version: 3, Rule: gateway.Layer4Rule{Target: "orders:rpc"}}}},
	}}
	data, err := cast.ToJSONBytes(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err = file.WriteBytes(filepath.Join(cfg.DataDir, "state.json"), data); err != nil {
		t.Fatal(err)
	}
	m, err := gateway.NewManager(cfg, service.NewWebServer())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, k := range []string{"TCP/10", "tcp/0", "udp/65536", "bad"} {
		if _, err = m.ChangeLayer4(gateway.Layer4Change{Key: old, Action: "preview", Rule: r, DraftKey: k, Revision: 9}, "test"); err == nil {
			t.Fatal("invalid key", k)
		}
	}
	post := func(ch gateway.Layer4Change) gateway.Layer4Record {
		t.Helper()
		rec, err := m.ChangeLayer4(ch, "test")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	draft := post(gateway.Layer4Change{Action: "draft", Key: old, DraftKey: dest, Rule: r, Revision: 9})
	if draft.Revision != 12 || draft.Version != 9 {
		t.Fatal("revision is not global")
	}
	published := post(gateway.Layer4Change{Action: "publish", Key: old, Revision: draft.Revision})
	if len(published.History) != 2 || published.History[1].Key != old {
		t.Fatal("missing key for legacy version")
	}
	restored := post(gateway.Layer4Change{Action: "rollback", Key: dest, Revision: published.Revision, Version: 3})
	if restored.Current.Target != "orders:rpc" || restored.History[0].Key != dest {
		t.Fatal("legacy rollback")
	}
	post(gateway.Layer4Change{Action: "delete", Key: old, Revision: restored.Revision})
}
