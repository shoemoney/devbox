package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// The interop tests run real binaries built from an old release's tag. Opt in
// with DEVBOX_INTEROP=1; they need the tag in the local clone.
const oldTag = "v2.6.3"

// interop is one hub with its boxes, each with its own config dir.
type interop struct {
	t                      *testing.T
	tmp, addr, data        string
	oldBin, newBin, hubBin string
}

func (i *interop) run(dir string, env []string, name string, args ...string) string {
	i.t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		i.t.Fatalf("%s %v: %v\n%s", filepath.Base(name), args, err, out)
	}
	return string(out)
}

func (i *interop) box(name, bin string, args ...string) string {
	i.t.Helper()
	return i.run(i.tmp, []string{"XDG_CONFIG_HOME=" + filepath.Join(i.tmp, "cfg-"+name)}, bin, args...)
}

func (i *interop) join(name, bin string) {
	i.t.Helper()
	token := strings.TrimSpace(i.run(i.tmp, nil, i.hubBin, "token", "--data", i.data))
	i.box(name, bin, "join", "http://"+i.addr, token)
}

// newInterop builds both client releases and starts a hub of the current code,
// or of the old release when oldHub is set.
func newInterop(t *testing.T, oldHub bool) *interop {
	t.Helper()
	if os.Getenv("DEVBOX_INTEROP") != "1" {
		t.Skip("set DEVBOX_INTEROP=1 to run against a real " + oldTag)
	}
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	tmp := t.TempDir()
	i := &interop{t: t, tmp: tmp, data: filepath.Join(tmp, "data"),
		oldBin: filepath.Join(tmp, "devbox-old"), newBin: filepath.Join(tmp, "devbox-new"), hubBin: filepath.Join(tmp, "hub")}

	archive, err := exec.Command("git", "-C", "../..", "archive", "--format=tar", oldTag).Output()
	if err != nil {
		t.Fatalf("git archive %s (fetch tags first): %v", oldTag, err)
	}
	src := filepath.Join(tmp, "old-src")
	for r := tar.NewReader(bytes.NewReader(archive)); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) {
			continue
		}
		b, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		writeInterop(t, filepath.Join(src, filepath.FromSlash(h.Name)), string(b))
	}
	i.run(src, nil, "go", "build", "-o", i.oldBin, "./cmd/devbox")
	i.run(".", nil, "go", "build", "-o", i.newBin, ".")
	if oldHub {
		i.run(src, nil, "go", "build", "-o", i.hubBin, "./cmd/devbox-hub")
	} else {
		i.run(".", nil, "go", "build", "-o", i.hubBin, "../devbox-hub")
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	i.addr = l.Addr().String()
	l.Close()
	hub := exec.Command(i.hubBin, "serve", "--data", i.data, "--listen", i.addr)
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Process.Kill(); _ = hub.Wait() })
	for n := 0; ; n++ {
		c, err := net.Dial("tcp", i.addr)
		if err == nil {
			c.Close()
			return i
		}
		if n > 100 {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A new client against a hub that predates symlink support.
func TestInteropOldHubNewClient(t *testing.T) {
	i := newInterop(t, true)
	a, b, c := filepath.Join(i.tmp, "a"), filepath.Join(i.tmp, "b"), filepath.Join(i.tmp, "c")
	writeInterop(t, filepath.Join(a, "d", "f"), "data")
	for link, target := range map[string]string{"tofile": "d/f", "todir": "d", "dangling": "nothing"} {
		if err := os.Symlink(target, filepath.Join(a, link)); err != nil {
			t.Fatal(err)
		}
	}
	i.join("a", i.newBin)
	i.join("b", i.newBin)
	i.join("c", i.oldBin)
	i.box("a", i.newBin, "publish", a, "s")
	i.box("b", i.newBin, "mount", "s", b)
	i.box("c", i.oldBin, "mount", "s", c)
	before := i.box("a", i.newBin, "log", "s", "--json")
	for range 3 {
		i.box("a", i.newBin, "mount", "s", a)
		i.box("b", i.newBin, "mount", "s", b)
		i.box("c", i.oldBin, "mount", "s", c)
	}
	if after := i.box("a", i.newBin, "log", "s", "--json"); after != before {
		t.Fatalf("ping-pong:\nbefore %s\nafter %s", before, after)
	}
	for link, target := range map[string]string{"tofile": "d/f", "todir": "d", "dangling": "nothing"} {
		if got, err := os.Readlink(filepath.Join(b, link)); err != nil || got != target {
			t.Fatalf("%s -> %q (%v)", link, got, err)
		}
	}
	wantInterop(t, filepath.Join(c, "tofile.devboxlink"), "devbox-symlink v1\nd/f\n")
	// Retarget and remove through the old hub.
	if err := os.Remove(filepath.Join(b, "tofile")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("todir/f", filepath.Join(b, "tofile")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(b, "dangling")); err != nil {
		t.Fatal(err)
	}
	i.box("b", i.newBin, "mount", "s", b)
	i.box("a", i.newBin, "mount", "s", a)
	if got, err := os.Readlink(filepath.Join(a, "tofile")); err != nil || got != "todir/f" {
		t.Fatalf("retarget: %q %v", got, err)
	}
	if _, err := os.Lstat(filepath.Join(a, "dangling")); !os.IsNotExist(err) {
		t.Fatal("removal did not propagate")
	}
}

// Real old and new clients against this hub, including a downgrade.
func TestInteropWithOldRelease(t *testing.T) {
	i := newInterop(t, false)
	tmp, oldBin, newBin := i.tmp, i.oldBin, i.newBin
	box, join := i.box, i.join
	a, b := filepath.Join(tmp, "a"), filepath.Join(tmp, "b")
	writeInterop(t, filepath.Join(a, "d", "f"), "data")
	for link, target := range map[string]string{"tofile": "d/f", "todir": "d", "dangling": "nothing"} {
		if err := os.Symlink(target, filepath.Join(a, link)); err != nil {
			t.Fatal(err)
		}
	}
	join("new", newBin)
	join("old", oldBin)
	box("new", newBin, "publish", a, "s")
	box("old", oldBin, "mount", "s", b)
	snapshots := func() string { return box("new", newBin, "log", "s", "--json") }
	rounds := func() {
		for range 3 {
			box("new", newBin, "mount", "s", a)
			box("old", oldBin, "mount", "s", b)
		}
	}
	before := snapshots()
	rounds()
	if after := snapshots(); after != before {
		t.Fatalf("ping-pong:\nbefore %s\nafter %s", before, after)
	}
	wantInterop(t, filepath.Join(b, "tofile.devboxlink"), "devbox-symlink v1\nd/f\n")

	writeInterop(t, filepath.Join(b, "from-old"), "old edit")
	box("old", oldBin, "mount", "s", b)
	box("new", newBin, "mount", "s", a)
	wantInterop(t, filepath.Join(a, "from-old"), "old edit")
	before = snapshots()
	rounds()
	if after := snapshots(); after != before {
		t.Fatalf("ping-pong after an old-box edit:\nbefore %s\nafter %s", before, after)
	}
	for link, target := range map[string]string{"tofile": "d/f", "todir": "d", "dangling": "nothing"} {
		if got, err := os.Readlink(filepath.Join(a, link)); err != nil || got != target {
			t.Fatalf("%s -> %q (%v)", link, got, err)
		}
	}
	wantInterop(t, filepath.Join(b, "tofile.devboxlink"), "devbox-symlink v1\nd/f\n")

	// Downgrade: the box holding real links is put back on the old release,
	// which shares its config, state and tree.
	downgrade := func(prepare bool) {
		t.Helper()
		if prepare {
			t.Log(box("new", newBin, "links", "prepare-downgrade"))
			// A link from another box arrives after preparation.
			if err := os.Symlink("d/f", filepath.Join(tmp, "late-box", "late")); err != nil {
				t.Fatal(err)
			}
			box("late-box", newBin, "mount", "s", filepath.Join(tmp, "late-box"))
			box("new", newBin, "mount", "s", a)
		}
		writeInterop(t, filepath.Join(a, "d", "f"), fmt.Sprint("edited after downgrade ", prepare))
		for range 2 {
			box("new", oldBin, "mount", "s", a)
			box("old", oldBin, "mount", "s", b)
		}
	}
	entries := func() int {
		box("check", newBin, "mount", "s", filepath.Join(tmp, "check"))
		n := 0
		for _, link := range []string{"tofile", "todir", "dangling", "late"} {
			if _, err := os.Readlink(filepath.Join(tmp, "check", link)); err == nil {
				n++
			}
		}
		return n
	}
	join("check", newBin)
	join("late-box", newBin)
	box("late-box", newBin, "mount", "s", filepath.Join(tmp, "late-box"))
	downgrade(true)
	wantInterop(t, filepath.Join(b, "d", "f"), "edited after downgrade true")
	wantInterop(t, filepath.Join(b, "tofile.devboxlink"), "devbox-symlink v1\nd/f\n")
	if n := entries(); n != 4 {
		t.Fatalf("links after a prepared downgrade = %d, want 4 (one arrived late)", n)
	}
	if _, err := os.Readlink(filepath.Join(a, "tofile")); err != nil {
		t.Fatalf("the downgraded box lost its link: %v", err)
	}

	// The same without the step: upgrade again, let the stub files be cleared,
	// then downgrade. This is the loss the documentation warns about.
	box("new", newBin, "links", "prepare-downgrade", "--undo")
	box("new", newBin, "mount", "s", a)
	downgrade(false)
	if err := os.RemoveAll(filepath.Join(tmp, "check")); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(tmp, "cfg-check")); err != nil {
		t.Fatal(err)
	}
	join("check", newBin)
	if n := entries(); n != 0 {
		t.Fatalf("expected the unprepared downgrade to delete the links, %d survive", n)
	}
	if _, err := os.Lstat(filepath.Join(b, "tofile.devboxlink")); !os.IsNotExist(err) {
		t.Fatal("the other old box kept the stub")
	}
	t.Logf("%s and this build converged; %d bytes of snapshot log unchanged over rounds", oldTag, len(before))
}

func writeInterop(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantInterop(t *testing.T, p, content string) {
	t.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != content {
		t.Fatalf("%s = %q (%v), want %q", filepath.Base(p), b, err, content)
	}
}

// A box on the old release pulls a head that `devbox restore` composed.
func TestInteropRestoredHead(t *testing.T) {
	i := newInterop(t, false)
	a, b := filepath.Join(i.tmp, "a"), filepath.Join(i.tmp, "b")
	writeInterop(t, filepath.Join(a, "d", "f"), "v1")
	if err := os.Symlink("d/f", filepath.Join(a, "l")); err != nil {
		t.Fatal(err)
	}
	i.join("new", i.newBin)
	i.join("old", i.oldBin)
	i.box("new", i.newBin, "publish", a, "s")
	i.box("new", i.newBin, "mount", "s", a)
	var first []struct{ ID string }
	if err := json.Unmarshal([]byte(i.box("new", i.newBin, "log", "s", "--json")), &first); err != nil || len(first) != 1 {
		t.Fatalf("log: %v %v", first, err)
	}
	writeInterop(t, filepath.Join(a, "d", "f"), "v2")
	writeInterop(t, filepath.Join(a, "extra"), "added")
	i.box("new", i.newBin, "mount", "s", a)
	i.box("old", i.oldBin, "mount", "s", b)
	wantInterop(t, filepath.Join(b, "extra"), "added")

	i.box("new", i.newBin, "restore", "--mount", a, "s", first[0].ID)
	restored := i.box("new", i.newBin, "log", "s", "--json")
	for range 3 {
		i.box("old", i.oldBin, "mount", "s", b)
		i.box("new", i.newBin, "mount", "s", a)
	}
	wantInterop(t, filepath.Join(b, "d", "f"), "v1")
	wantInterop(t, filepath.Join(b, "l.devboxlink"), "devbox-symlink v1\nd/f\n")
	if _, err := os.Lstat(filepath.Join(b, "extra")); !os.IsNotExist(err) {
		t.Fatal("the old box kept a file the restore removed")
	}
	if after := i.box("new", i.newBin, "log", "s", "--json"); after != restored {
		t.Fatalf("the restored head moved:\nbefore %s\nafter %s", restored, after)
	}
}
