package gateway_test

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/api-go/cast"
	"github.com/api-go/file"
	gateway "github.com/api-go/gateway/core"
	"github.com/api-go/service"
)

func TestOrderedACL(t *testing.T) {
	allow := gateway.ACLRule{ID: "office", Enabled: true, Action: "allow", Conditions: []gateway.MatchCondition{
		{Source: "ip", Operator: "equals", Value: "192.0.2.1", AdditionalValues: []string{"192.0.2.2"}},
		{Source: "path", Operator: "directory", Value: "/admin"},
	}}
	deny := gateway.ACLRule{ID: "block", Enabled: true, Action: "deny", Conditions: []gateway.MatchCondition{{Source: "method", Operator: "equals", Value: "GET"}}}
	observe := deny
	observe.ID = "audit"
	observe.Mode = "observe"
	for _, tc := range []struct {
		rules                           []gateway.ACLRule
		path, method, ip, defaultAction string
		want                            bool
	}{
		{[]gateway.ACLRule{observe, allow, deny}, "/admin/a", "GET", "192.0.2.2", "deny", true},
		{[]gateway.ACLRule{deny, allow}, "/admin/a", "GET", "192.0.2.2", "deny", false},
		{[]gateway.ACLRule{allow}, "/outside", "POST", "192.0.2.2", "deny", false},
		{[]gateway.ACLRule{allow}, "/admin", "POST", "192.0.2.3", "deny", false},
		{[]gateway.ACLRule{deny}, "/admin", "POST", "192.0.2.3", "allow", true},
		{nil, "/admin", "POST", "192.0.2.3", "deny", false},
	} {
		acl, e := gateway.NewACLWithDefault(tc.rules, tc.defaultAction)
		if e != nil {
			t.Fatal(e)
		}
		req := httptest.NewRequest(tc.method, tc.path, nil)
		req.RemoteAddr = tc.ip + ":80"
		if d := acl.Evaluate(service.NewRequest(req)); d.Allowed != tc.want {
			t.Fatal(tc, d)
		}
	}
	if _, e := gateway.NewACLWithDefault(nil, "invalid"); e == nil {
		t.Fatal("invalid fallback")
	}
}
func TestOrderedACLMigrationRestart(t *testing.T) {
	cfg := gateway.Config{DataDir: t.TempDir(), AdminDisabled: true}
	h := baseHost()
	h.ACL = append([]gateway.ACLRule{{ID: "late", Enabled: true, Action: "allow"}}, scopeACL()...)
	h.ACL = append(h.ACL, gateway.ACLRule{ID: "nested", Enabled: true, Scope: []gateway.MatchCondition{{Source: "path", Operator: "prefix", Value: "/admin/secret"}}})
	rec := gateway.HostRecord{Draft: h, Current: &h, Version: 1, Revision: 1, History: []gateway.HostVersion{{Host: h, Version: 1}}}
	state := gateway.State{Format: 1, Revision: 3, Hosts: map[string]gateway.HostRecord{h.ID: rec}, Trash: map[string]gateway.DeletedHost{"deleted": {Record: rec}}, Forward: gateway.ForwardConfig{ACL: h.ACL}}
	path := filepath.Join(cfg.DataDir, "state.json")
	raw, e := cast.ToJSONBytes(state)
	if e != nil {
		t.Fatal(e)
	}
	if e = file.WriteBytes(path, raw); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		m, e := gateway.NewManager(cfg, service.NewWebServer())
		if e != nil {
			t.Fatal(e)
		}
		m.Close()
		data, e := file.ReadBytes(path)
		if e != nil {
			t.Fatal(e)
		}
		got, e := cast.FromJSON[gateway.State](data)
		if e != nil || got.Revision != 4 {
			t.Fatal(got.Revision, e)
		}
		r := got.Hosts[h.ID]
		for _, rows := range [][]gateway.ACLRule{r.Draft.ACL, r.Current.ACL, r.History[0].Host.ACL, got.Trash["deleted"].Record.Draft.ACL, got.Forward.ACL} {
			if len(rows) != 3 || rows[0].Action != "deny" || len(rows[0].Except) != 2 || rows[2].ID != "late" {
				t.Fatal(rows)
			}
			acl, e := gateway.NewACL(rows)
			if e != nil {
				t.Fatal(e)
			}
			for _, path := range []string{"/admin", "/admin/secret"} {
				req := httptest.NewRequest("GET", path, nil)
				req.RemoteAddr = "192.0.2.1:80"
				if acl.Evaluate(service.NewRequest(req)).Allowed != (path == "/admin") {
					t.Fatal(path)
				}
			}
		}
	}
	backup, e := file.ReadBytes(filepath.Join(cfg.DataDir, "before-ordered-acl-3.json"))
	if e != nil || string(backup) != string(raw) {
		t.Fatal("backup mismatch", e)
	}
}
