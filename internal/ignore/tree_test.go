package ignore

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNestedLayeringAndCache(t *testing.T) {
	root := t.TempDir()
	put := func(p, s string) {
		t.Helper()
		name := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(name), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	put(".devignore", "*.log\nclosed/\n")
	put("sub/.devignore", "!keep.log\n!local\n!target/\n")
	put("closed/.devignore", "!anything\n")
	m, e := Load(root, append([]string{"sub/local"}, Defaults...))
	if e != nil {
		t.Fatal(e)
	}
	for p, want := range map[string]bool{"sub/keep.log": false, "sub/drop.log": true, "other/keep.log": true, "sub/local": true, "sub/target/a": true, "closed/anything": true} {
		if got := m.Match(p, false); got != want {
			t.Errorf("%s=%v want %v", p, got, want)
		}
	}
	if _, ok := m.tree.scopes["closed"]; ok {
		t.Fatal("read inside excluded directory")
	}
	cached := m.tree.scopes["sub"]
	m.Refresh()
	m.Match("sub/keep.log", false)
	if cached != m.tree.scopes["sub"] {
		t.Fatal("unchanged rules recompiled")
	}
	put("sub/.devignore", "keep.log\n")
	m.Refresh()
	if !m.Match("sub/keep.log", false) {
		t.Fatal("edited rules not refreshed")
	}
}
