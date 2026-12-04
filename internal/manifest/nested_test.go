package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/ignore"
)

func TestRootIgnoreManifestCompatibility(t *testing.T) {
	root := buildTree(t)
	pats := "node_modules/\n*.log\n"
	write(t, root, ".devignore", pats)
	old, _ := ignore.Compile(strings.Split(pats, "\n"))
	tree, err := ignore.Load(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	a, ab, err := Build(root, old, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, bb, err := Build(root, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	// Captured by running this fixture with the original matcher and Build at
	// the branch base. Compare canonical bytes through their content address.
	if runtime.GOOS != "windows" && b.ID() != "8134cf67229bc877fac3f0ec3e54182cf1bce4a8b1e29062cf9a9944a40b117b" {
		t.Fatalf("base manifest changed: %s", b.ID())
	}
	if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(ab, bb) {
		t.Fatal("root-only manifest changed")
	}
}

func TestNestedRulesRefresh(t *testing.T) {
	root := t.TempDir()
	write(t, root, ".devignore", "*.log\nclosed/\n")
	write(t, root, "sub/.devignore", "!keep.log\n")
	write(t, root, "sub/keep.log", "keep")
	write(t, root, "sub/drop.log", "drop")
	write(t, root, "closed/.devignore", "!keep.log\n")
	write(t, root, "closed/keep.log", "closed")
	m, err := ignore.Load(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want bool) {
		t.Helper()
		man, _, e := Build(root, m, nil)
		if e != nil {
			t.Fatal(e)
		}
		found := false
		for _, v := range man.Entries {
			if v.Path == "sub/keep.log" {
				found = true
			}
			if strings.HasPrefix(v.Path, "closed/") {
				t.Fatal("descended excluded directory")
			}
		}
		if found != want {
			t.Fatalf("keep.log present=%v want %v", found, want)
		}
	}
	check(true)
	write(t, root, "sub/.devignore", "*.log\n")
	check(false)
	if err := os.Remove(filepath.Join(root, "sub/.devignore")); err != nil {
		t.Fatal(err)
	}
	check(false)
	write(t, root, "sub/.devignore", "!keep.log\n")
	check(true)
}

// 20,000 files and 200 potential nested rules files. Setup is outside timing.
// RootOnly and Nested use identical data and do not exclude benchmark data.
func BenchmarkLargeIgnoreTree(b *testing.B) {
	for _, nested := range []bool{false, true} {
		name := "RootOnly"
		if nested {
			name = "Nested"
		}
		b.Run(name, func(b *testing.B) {
			root := b.TempDir()
			must := func(err error) {
				if err != nil {
					b.Fatal(err)
				}
			}
			must(os.WriteFile(filepath.Join(root, ".devignore"), []byte("*.unused\n"), 0644))
			for d := 0; d < 200; d++ {
				dir := filepath.Join(root, fmt.Sprintf("d%03d", d))
				must(os.Mkdir(dir, 0755))
				if nested {
					must(os.WriteFile(filepath.Join(dir, ".devignore"), []byte("*.unused\n!keep.unused\n"), 0644))
				}
				for f := 0; f < 100; f++ {
					must(os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%03d.txt", f)), []byte("benchmark\n"), 0644))
				}
			}
			m, err := ignore.Load(root, nil)
			must(err)
			_, _, err = Build(root, m, nil)
			must(err) // warm compiled-file and filesystem caches
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				_, _, err := Build(root, m, nil)
				must(err)
			}
		})
	}
}
