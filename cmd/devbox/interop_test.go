package main

import (
	"archive/tar"
	"bytes"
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

// TestInteropWithOldRelease runs a real old devbox binary, built from its tag,
// against this hub and client. Opt in with DEVBOX_INTEROP=1; it needs the tag
// in the local clone, and nothing from the network beyond Go's module cache.
func TestInteropWithOldRelease(t *testing.T) {
	const tag = "v2.6.3"
	if os.Getenv("DEVBOX_INTEROP") != "1" {
		t.Skip("set DEVBOX_INTEROP=1 to run against a real " + tag)
	}
	if runtime.GOOS == "windows" {
		t.Skip("needs symlinks")
	}
	tmp := t.TempDir()
	run := func(dir string, env []string, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir, cmd.Env = dir, append(os.Environ(), env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", filepath.Base(name), args, err, out)
		}
		return string(out)
	}

	archive, err := exec.Command("git", "-C", "../..", "archive", "--format=tar", tag).Output()
	if err != nil {
		t.Fatalf("git archive %s (fetch tags first): %v", tag, err)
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
	oldBin, newBin, hubBin := filepath.Join(tmp, "devbox-old"), filepath.Join(tmp, "devbox-new"), filepath.Join(tmp, "hub")
	run(src, nil, "go", "build", "-o", oldBin, "./cmd/devbox")
	run(".", nil, "go", "build", "-o", newBin, ".")
	run(".", nil, "go", "build", "-o", hubBin, "../devbox-hub")

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	data := filepath.Join(tmp, "data")
	hub := exec.Command(hubBin, "serve", "--data", data, "--listen", addr)
	if err := hub.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hub.Process.Kill(); _ = hub.Wait() }()
	for i := 0; ; i++ {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			c.Close()
			break
		}
		if i > 100 {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	box := func(name, bin string, args ...string) string {
		return run(tmp, []string{"XDG_CONFIG_HOME=" + filepath.Join(tmp, "cfg-"+name)}, bin, args...)
	}
	join := func(name, bin string) {
		token := strings.TrimSpace(run(tmp, nil, hubBin, "token", "--data", data))
		box(name, bin, "join", "http://"+addr, token)
	}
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
		for _, link := range []string{"tofile", "todir", "dangling"} {
			if _, err := os.Readlink(filepath.Join(tmp, "check", link)); err == nil {
				n++
			}
		}
		return n
	}
	join("check", newBin)
	downgrade(true)
	wantInterop(t, filepath.Join(b, "d", "f"), "edited after downgrade true")
	wantInterop(t, filepath.Join(b, "tofile.devboxlink"), "devbox-symlink v1\nd/f\n")
	if n := entries(); n != 3 {
		t.Fatalf("links after a prepared downgrade = %d, want 3", n)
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
	t.Logf("%s and this build converged; %d bytes of snapshot log unchanged over rounds", tag, len(before))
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
