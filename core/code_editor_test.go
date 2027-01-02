package gateway_test

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedEditorAssets(t *testing.T) {
	m, _, _ := manager(t)
	handler := m.AdminHandler()
	for _, path := range []string{"/", "/code-input.js", "/ui/utilities/Editor.min.js", "/ui/components/editor/CodeEditor.min.js", "/ui/libraries/CodeMirror.min.js", "/ui/libraries/CodeMirrorJavaScript.min.js", "/ui/libraries/CodeMirrorJSON.min.js", "/ui/libraries/CodeMirrorYAML.min.js", "/ui/libraries/CodeMirrorPlain.min.js", "/ui/libraries/CodeMirrorShell.min.js"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Body.Len() == 0 {
			t.Fatalf("%s returned %d", path, w.Code)
		}
		if path == "/" {
			html := w.Body.String()
			if !strings.Contains(html, "/code-input.js") || strings.Contains(html, "CodeMirror.min.js") || strings.Contains(html, "CodeEditor.min.js") {
				t.Fatal("editor must be loaded on demand")
			}
		} else if !strings.Contains(w.Header().Get("Content-Type"), "javascript") {
			t.Fatalf("%s is not a script", path)
		}
	}
}

func TestAdminRuleControls(t *testing.T) {
	m, _, _ := manager(t)
	w := httptest.NewRecorder()
	m.AdminHandler().ServeHTTP(w, httptest.NewRequest("GET", "/", nil))
	html := w.Body.String()
	for _, id := range []string{"hostDefault", "aclRows", "monitorHeaders", "monitorCheckScript", "limitsTab", "forwardPage", "hostForwardDefault", "fpDefaultTarget", "fpRows", "fpAdd", "l4Protocol", "l4Listen", "l4Allow", "l4Target", "l4Options", "l4Affinity", "ruleSaveHint", "ruleFields"} {
		if strings.Count(html, `id="`+id+`"`) != 1 {
			t.Errorf("missing or duplicate admin control %s", id)
		}
	}
	for _, id := range []string{"fpACL", "fpLimits", "fpAuthApp", "fpAuthBackends", "l4Socks", "l4Nodes", "l4Type", "l4Port"} {
		if strings.Contains(html, `id="`+id+`"`) {
			t.Errorf("obsolete control %s", id)
		}
	}
	for _, pair := range [][2]string{{"hostDefault", "aclRows"}, {"hostForwardDefault", "aclRows"}} {
		if strings.Index(html, `id="`+pair[0]+`"`) > strings.Index(html, `id="`+pair[1]+`"`) {
			t.Error("fallback must appear before rules", pair)
		}
	}
}
