//go:build !windows

package upgrade

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func fake(version string) []byte {
	return []byte("#!/bin/sh\necho 'devbox " + version + "'\n")
}

// release serves a release directory the way the distribution repository does.
type release struct {
	version  string // "" publishes no VERSION asset
	binary   []byte
	sums     string // "" publishes no SHA256SUMS; "auto" lists the binary
	truncate bool
	hits     map[string]int
}

func (r *release) start(t *testing.T) string {
	t.Helper()
	r.hits = map[string]int{}
	asset := NewSource("", "devbox").Asset()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		name := filepath.Base(req.URL.Path)
		r.hits[name]++
		switch {
		case name == "VERSION" && r.version != "":
			fmt.Fprintln(w, r.version)
		case name == "SHA256SUMS" && r.sums == "auto":
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256(r.binary), asset)
		case name == "SHA256SUMS" && r.sums != "":
			fmt.Fprint(w, r.sums)
		case name == asset && r.truncate:
			w.Header().Set("Content-Length", strconv.Itoa(len(r.binary)+100))
			w.Write(r.binary[:5])
		case name == asset:
			w.Write(r.binary)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(ts.Close)
	return ts.URL
}

type harness struct {
	app      App
	target   string
	restarts []string
	fail     map[string]error // restart error per version
}

func newHarness(t *testing.T, current string) *harness {
	t.Helper()
	h := &harness{target: filepath.Join(t.TempDir(), "devbox"), fail: map[string]error{}}
	if err := os.WriteFile(h.target, fake(current), 0o750); err != nil {
		t.Fatal(err)
	}
	h.app = App{Program: "devbox", Current: current, Target: h.target, TTY: func() bool { return false },
		Restart: func(_ context.Context, _, v string) (string, error) {
			h.restarts = append(h.restarts, v)
			return "restart " + v, h.fail[v]
		}}
	return h
}

func (h *harness) run(stdin string, args ...string) (string, error) {
	var out bytes.Buffer
	cmd := Command(h.app)
	cmd.SetArgs(args)
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func (h *harness) holds(t *testing.T, path, version string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(b, fake(version)) {
		t.Fatalf("%s holds %q (%v), want %s", path, b, err, version)
	}
}

func (h *harness) untouched(t *testing.T) {
	t.Helper()
	h.holds(t, h.target, h.app.Current)
	entries, _ := os.ReadDir(filepath.Dir(h.target))
	if len(entries) != 1 && !(len(entries) == 2 && entries[1].Name() == filepath.Base(h.target)+".lock") {
		t.Fatalf("left files behind: %v", entries)
	}
}

func TestUpgradeAndRollback(t *testing.T) {
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	out, err := h.run("", "--yes", "--release-url", url)
	if err != nil {
		t.Fatal(err, out)
	}
	h.holds(t, h.target, "v2.0.0")
	h.holds(t, PreviousPath(h.target), "v1.0.0")
	if st, _ := os.Stat(h.target); st.Mode().Perm() != 0o750 {
		t.Fatalf("mode = %v", st.Mode())
	}
	if p, err := ReadPrevious(h.target); err != nil || p.Version != "v1.0.0" {
		t.Fatal(p, err)
	}

	h.app.Current = "v2.0.0"
	if out, err = h.run("", "--rollback", "--yes"); err != nil {
		t.Fatal(err, out)
	}
	h.holds(t, h.target, "v1.0.0")
	h.holds(t, PreviousPath(h.target), "v2.0.0")
	if got := strings.Join(h.restarts, ","); got != "v2.0.0,v1.0.0" {
		t.Fatalf("restarts = %s", got)
	}
}

func TestRefusals(t *testing.T) {
	good := fake("v2.0.0")
	for name, tc := range map[string]struct {
		rel  release
		want string
	}{
		"bad checksum": {release{version: "v2.0.0", binary: good, sums: strings.Repeat("0", 64) + "  " + NewSource("", "devbox").Asset() + "\n"}, "checksum mismatch"},
		"missing sums": {release{version: "v2.0.0", binary: good}, "SHA256SUMS"},
		"unlisted":     {release{version: "v2.0.0", binary: good, sums: "abc  other\n"}, "not listed"},
		"truncated":    {release{version: "v2.0.0", binary: good, sums: "auto", truncate: true}, "interrupted"},
		"broken":       {release{version: "v2.0.0", binary: []byte("#!/bin/sh\nexit 3\n"), sums: "auto"}, "does not run"},
		"wrong binary": {release{version: "v2.0.0", binary: []byte("#!/bin/sh\necho other v2.0.0\n"), sums: "auto"}, "not devbox"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, "v1.0.0")
			_, err := h.run("", "--yes", "--release-url", tc.rel.start(t))
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Options:") {
				t.Fatalf("err = %v, want %q with options", err, tc.want)
			}
			h.untouched(t)
		})
	}
}

func TestSizeCap(t *testing.T) {
	old := maxBinary
	maxBinary = 8
	t.Cleanup(func() { maxBinary = old })
	h := newHarness(t, "v1.0.0")
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	if _, err := h.run("", "--yes", "--release-url", url); err == nil || !strings.Contains(err.Error(), "larger than") {
		t.Fatal(err)
	}
	h.untouched(t)
}

func TestInsecureURLRefused(t *testing.T) {
	h := newHarness(t, "v1.0.0")
	if _, err := h.run("", "--yes", "--release-url", "http://192.0.2.1/latest"); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatal(err)
	}
	ts := httptest.NewServer(http.RedirectHandler("http://192.0.2.1/x", http.StatusFound))
	defer ts.Close()
	if _, err := h.run("", "--yes", "--release-url", ts.URL); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatal(err)
	}
	h.untouched(t)
}

func TestFailedRestartRollsBack(t *testing.T) {
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	h.fail["v2.0.0"] = errors.New("daemon silent")
	_, err := h.run("", "--yes", "--release-url", url)
	if err == nil || !strings.Contains(err.Error(), "rolled back to v1.0.0") {
		t.Fatal(err)
	}
	h.holds(t, h.target, "v1.0.0")
	if got := strings.Join(h.restarts, ","); got != "v2.0.0,v1.0.0" {
		t.Fatalf("restarts = %s", got)
	}

	h.app.Begin = func(context.Context, string, Previous) (Change, error) { return stuck{h.app, h.target}, nil }
	_, err = h.run("", "--yes", "--release-url", url)
	if err == nil || !strings.Contains(err.Error(), "Not rolled back") {
		t.Fatal(err)
	}
	h.holds(t, h.target, "v2.0.0")
}

func TestCheckAndDowngrade(t *testing.T) {
	rel := &release{version: "v1.0.0", binary: fake("v1.0.0"), sums: "auto"}
	url := rel.start(t)
	h := newHarness(t, "v2.0.0")
	for _, args := range [][]string{{"--check"}, {"--yes"}} {
		out, err := h.run("", append(args, "--release-url", url)...)
		if err != nil {
			t.Fatal(err, out)
		}
		h.untouched(t)
	}
	if n := rel.hits[NewSource("", "devbox").Asset()]; n != 0 {
		t.Fatalf("downloaded %d times without need", n)
	}
	out, err := h.run("", "--check", "--json", "--release-url", url)
	var r result
	if err != nil || json.Unmarshal([]byte(out), &r) != nil || r.Latest != "v1.0.0" || r.UpdateAvailable {
		t.Fatal(out, err)
	}
	// Explicit --version downgrades; a release that is not that version is refused.
	if _, err := h.run("", "--yes", "--version", "v1.5.0", "--release-url", url); err == nil {
		t.Fatal("wrong version installed")
	}
	h.untouched(t)
	if out, err := h.run("", "--yes", "--version", "v1.0.0", "--release-url", url); err != nil {
		t.Fatal(err, out)
	}
	h.holds(t, h.target, "v1.0.0")
}

func TestReleaseWithoutVersionAsset(t *testing.T) {
	// The installed bytes are the release's: up to date without downloading.
	rel := &release{binary: fake("v1.0.0"), sums: "auto"}
	url := rel.start(t)
	h := newHarness(t, "v1.0.0")
	out, err := h.run("", "--release-url", url)
	if err != nil || !strings.Contains(out, "already installed") {
		t.Fatal(out, err)
	}
	h.untouched(t)

	url = (&release{binary: fake("v2.0.0"), sums: "auto"}).start(t)
	if out, err = h.run("", "--check", "--release-url", url); err != nil || !strings.Contains(out, "does not state its version") {
		t.Fatal(out, err)
	}
	if out, err = h.run("", "--yes", "--release-url", url); err != nil {
		t.Fatal(out, err)
	}
	h.holds(t, h.target, "v2.0.0")
}

func TestConfirmation(t *testing.T) {
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	if _, err := h.run("", "--release-url", url); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatal(err)
	}
	h.app.TTY = func() bool { return true }
	if _, err := h.run("", "--release-url", url); err == nil || !strings.Contains(err.Error(), "--yes") {
		t.Fatal("EOF at the prompt must not pass silently:", err)
	}
	if out, err := h.run("n\n", "--release-url", url); err != nil || !strings.Contains(out, "Nothing changed") {
		t.Fatal(out, err)
	}
	h.untouched(t)
	// With advice (the hub), Enter cancels.
	h.app.Advice = func(string) string { return "BACK UP FIRST" }
	if out, err := h.run("\n", "--release-url", url); err != nil || !strings.Contains(out, "BACK UP FIRST") {
		t.Fatal(out, err)
	}
	h.untouched(t)
	if out, err := h.run("yes\n", "--release-url", url); err != nil {
		t.Fatal(out, err)
	}
	h.holds(t, h.target, "v2.0.0")
}

func TestUnwritableDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere")
	}
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	dir := filepath.Dir(h.target)
	os.Chmod(dir, 0o500)
	t.Cleanup(func() { os.Chmod(dir, 0o700) })
	if _, err := h.run("", "--yes", "--release-url", url); err == nil || !strings.Contains(err.Error(), "sudo") {
		t.Fatal(err)
	}
}

// stuck is a change whose data cannot be restored.
type stuck struct {
	a      App
	target string
}

func (s stuck) Start(ctx context.Context, v string) (string, error) {
	return s.a.Restart(ctx, s.target, v)
}
func (stuck) Revert(context.Context) (string, error) {
	return "", errors.New("schema too new")
}
func (stuck) Abort(context.Context) {}
func (stuck) Close()                {}
