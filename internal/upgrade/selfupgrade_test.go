package upgrade

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestRealSelfUpgrade builds two real devbox binaries and lets the older one
// replace itself from a loopback release, then roll back, while a second process
// still runs the first build. CI runs it on Windows, where a running .exe can be
// renamed but not overwritten or deleted.
func TestRealSelfUpgrade(t *testing.T) {
	if os.Getenv("DEVBOX_SELFUPGRADE") != "1" {
		t.Skip("set DEVBOX_SELFUPGRADE=1 to build and replace real binaries")
	}
	dir := t.TempDir()
	src := NewSource("", "devbox")
	exe := ""
	if runtime.GOOS == "windows" {
		exe = ".exe"
	}
	build := func(version, out string) {
		t.Helper()
		cmd := exec.Command("go", "build", "-ldflags", "-X main.version="+version, "-o", out, "../../cmd/devbox")
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatal(err, string(b))
		}
	}
	target, next := filepath.Join(dir, "devbox"+exe), filepath.Join(dir, "release", src.Asset())
	build("v1.0.0", target)
	build("v2.0.0", next)
	bin, err := os.ReadFile(next)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "VERSION":
			fmt.Fprintln(w, "v2.0.0")
		case "SHA256SUMS":
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(bin), src.Asset())
		case src.Asset():
			w.Write(bin)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	env := append(os.Environ(), "XDG_CONFIG_HOME="+filepath.Join(dir, "config"), "DEVBOX_RELEASE_URL="+ts.URL)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(target, args...)
		cmd.Env = env
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("devbox %v: %v\n%s", args, err, b)
		}
		t.Logf("devbox %v:\n%s", args, b)
		return string(b)
	}

	// A long-running process of the first build, as a daemon would be.
	held := exec.Command(target, "mcp")
	held.Env = env
	stdin, err := held.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := held.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		stdin.Close()
		_ = held.Process.Kill()
		_ = held.Wait()
	}()

	expect := func(version string) {
		t.Helper()
		if got := strings.TrimSpace(run("version")); got != "devbox "+version {
			t.Fatalf("version = %q, want %s", got, version)
		}
	}
	run("upgrade", "--yes")
	expect("v2.0.0")
	run("upgrade", "--rollback", "--yes") // .previous is still running as "held"
	expect("v1.0.0")
	run("upgrade", "--yes") // and again, over the renamed-aside file
	expect("v2.0.0")
}
