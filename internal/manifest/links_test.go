package manifest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/secret"
)

func TestUnsafeLink(t *testing.T) {
	safe := [][2]string{
		{"a", "b"}, {"a", "dir/b"}, {"d/a", "../b"}, {"d/e/a", "../../b"}, {"a", "."},
		{"a", "./b/"}, {"d/a", ".."}, {"a", "missing"}, {"a", "name:with-colon-later"},
		{"sub/a", "../.devboxrc"},
	}
	for _, c := range safe {
		if why := UnsafeLink(c[0], c[1]); why != "" {
			t.Errorf("UnsafeLink(%q, %q) = %q, want safe", c[0], c[1], why)
		}
	}
	unsafe := [][2]string{
		{"a", ""}, {"a", "/etc/passwd"}, {"a", `C:\Windows`}, {"a", "C:/Windows"}, {"a", "c:x"},
		{"a", `\\host\share`}, {"a", `..\..\x`}, {"a", ".."}, {"a", "../x"}, {"d/a", "../.."},
		{"d/a", "../../x"}, {"a", "d/../.."}, {"a", "d/.."}, {"a", "d/../../etc"},
		{"a", ".devbox"}, {"a", ".devbox/hooks"}, {"a", ".DevBox/x"}, {"a", ".devbox./x"},
		{"d/a", "../.devbox/x"}, {"a", "up/.devbox/hooks"}, {"a", "x\ny"}, {"a", "x\x00"},
		{".devbox/a", "b"}, {"../a", "b"}, {"/a", "b"}, {".devignore", "b"}, {"d/.devignore", "b"},
		{"a" + LinkSuffix, "b"}, {"a/.devbox/x", "../../t"}, {"a/b/.DevBox./x", "../../../c"}, {".", "b"}, {"..", "b"}, {"d/", "b"},
	}
	for _, c := range unsafe {
		if UnsafeLink(c[0], c[1]) == "" {
			t.Errorf("UnsafeLink(%q, %q) = safe, want refused", c[0], c[1])
		}
	}
}

func TestDecodeLinkIsStrict(t *testing.T) {
	if got, ok := DecodeLink(EncodeLink("../x")); !ok || got != "../x" {
		t.Fatalf("round trip = %q, %v", got, ok)
	}
	for _, bad := range []string{"", "x", "devbox-symlink v1\n", "devbox-symlink v1\n\n", "devbox-symlink v1\nx", "devbox-symlink v1\nx\ny\n", "devbox-symlink v2\nx\n"} {
		if _, ok := DecodeLink([]byte(bad)); ok {
			t.Errorf("DecodeLink(%q) accepted", bad)
		}
	}
}

func mustLink(t *testing.T, root, name, target string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, p); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
}

func TestBuildEncodesLinksWithoutFollowing(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret-outside"), []byte("x"), 0o644)
	os.MkdirAll(filepath.Join(root, "d"), 0o755)
	os.WriteFile(filepath.Join(root, "d", "f"), []byte("f"), 0o644)
	mustLink(t, root, "file", "d/f")
	mustLink(t, root, "dir", "d")
	mustLink(t, root, "dangling", "nope")
	mustLink(t, root, "d/cycle", "..") // must not loop the walk
	mustLink(t, root, "self", "self")
	mustLink(t, root, "abs", outside)
	mustLink(t, root, "esc", "../x")
	mustLink(t, root, "ignored", "d/f")
	mustLink(t, root, ".env", "d/f")
	mustLink(t, root, "clash", "d/f")
	os.WriteFile(filepath.Join(root, "clash"+LinkSuffix), []byte("real bytes"), 0o644)
	os.WriteFile(filepath.Join(root, ".devignore"), []byte("ignored\n"), 0o644)
	ig, _ := ignore.Load(root, nil)
	guard, _ := secret.New(nil)

	m, blocked, sources, err := BuildWithSources(root, ig, guard)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Entry{}
	for _, e := range m.Entries {
		got[e.Path] = e
	}
	want := []string{".devignore", "d/f", "d/cycle" + LinkSuffix, "file" + LinkSuffix, "dir" + LinkSuffix, "dangling" + LinkSuffix, "self" + LinkSuffix, "clash" + LinkSuffix}
	if len(got) != len(want) {
		t.Fatalf("entries = %v", got)
	}
	for _, p := range want {
		if _, ok := got[p]; !ok {
			t.Fatalf("missing %s in %v", p, got)
		}
	}
	if got["clash"+LinkSuffix].Size != int64(len("real bytes")) {
		t.Fatal("a real file must win over a link with the same stub name")
	}
	if len(blocked) != 1 || blocked[0] != ".env" {
		t.Fatalf("blocked = %v", blocked)
	}
	e := got["file"+LinkSuffix]
	src := sources[e.Chunks[0]]
	if string(src.Data) != "devbox-symlink v1\nd/f\n" || e.Mode != 0o644 {
		t.Fatalf("stub = %q mode %o", src.Data, e.Mode)
	}
	cur, ok, err := BuildFile(root, "file"+LinkSuffix, ig, guard)
	if err != nil || !ok || !SameContent(cur, e) {
		t.Fatalf("BuildFile disagrees with Build: %v %v %v", cur, ok, err)
	}
	if _, ok, _ := BuildFile(root, "file", ig, guard); ok {
		t.Fatal("BuildFile followed a link")
	}
	if _, ok, _ := BuildFile(root, "dir/f", ig, guard); ok {
		t.Fatal("BuildFile read through a linked directory")
	}

	skipped, err := SkippedLinks(root, ig, guard)
	if err != nil {
		t.Fatal(err)
	}
	why := map[string]string{}
	for _, s := range skipped {
		why[s.Path] = s.Reason
	}
	if len(why) != 4 || why["abs"] == "" || why["esc"] == "" || why[".env"] == "" || why["clash"] == "" {
		t.Fatalf("skipped = %v", why)
	}

	SetSymlinks(false)
	defer SetSymlinks(true)
	m, _, _, err = BuildWithSources(root, ig, guard)
	if err != nil || len(m.Entries) != 3 {
		t.Fatalf("opt-out entries = %v, %v", m.Entries, err)
	}
}
