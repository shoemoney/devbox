//go:build !windows

package upgrade

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Item 9: a failed manual rollback puts the working binary back.
func TestFailedRollbackRestoresTheWorkingBinary(t *testing.T) {
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	if out, err := h.run("", "--yes", "--release-url", url); err != nil {
		t.Fatal(out, err)
	}
	h.app.Current = "v2.0.0"
	h.fail["v1.0.0"] = errors.New("daemon silent")
	_, err := h.run("", "--rollback", "--yes")
	if err == nil {
		t.Fatal("expected a failure")
	}
	h.holds(t, h.target, "v2.0.0")
}

// Item 11.
func TestInvalidVersionAssetIsNotCurrent(t *testing.T) {
	url := (&release{version: "garbage", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	out, err := newHarness(t, "v1.0.0").run("", "--check", "--release-url", url)
	if err != nil || strings.Contains(out, "up to date") {
		t.Fatal(out, err)
	}
}

func TestUpdateAvailableAfterProbe(t *testing.T) {
	url := (&release{binary: fake("v2.0.0"), sums: "auto"}).start(t)
	out, err := newHarness(t, "v1.0.0").run("", "--yes", "--json", "--release-url", url)
	var r result
	if err != nil || json.Unmarshal([]byte(out), &r) != nil || !r.UpdateAvailable {
		t.Fatal(out, err)
	}
}

func TestCredentialsAreNotPrinted(t *testing.T) {
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	url = strings.Replace(url, "http://", "http://bob:hunter2@", 1)
	out, err := newHarness(t, "v1.0.0").run("", "--yes", "--release-url", url)
	if err != nil || strings.Contains(out, "hunter2") || strings.Contains(out, "bob") {
		t.Fatal(out, err)
	}
	_, err = newHarness(t, "v1.0.0").run("", "--yes", "--release-url", "https://bob:hunter2@127.0.0.1:1/x")
	if err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "bob") {
		t.Fatal(err)
	}
}

// Item 6: a failed recovery is reported, not claimed.
func TestRecoverReportsItsFailure(t *testing.T) {
	h := newHarness(t, "v1.0.0")
	os.Rename(h.target, PreviousPath(h.target))
	old := rename
	rename = func(string, string) error { return errors.New("sharing violation") }
	t.Cleanup(func() { rename = old })
	if ok, err := Recover("linux", h.target); ok || err == nil {
		t.Fatal(ok, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(h.target), ".devbox-upgrade-*")); left != nil {
		t.Fatal("left behind", left)
	}
}

// Item 8: a hung service manager cannot hang the upgrade.
func TestCommandsAreBounded(t *testing.T) {
	old := CommandTimeout
	CommandTimeout = 100 * time.Millisecond
	t.Cleanup(func() { CommandTimeout = old })
	start := time.Now()
	if _, err := RunBounded("sh", "-c", "sleep 30"); err == nil || time.Since(start) > 10*time.Second {
		t.Fatal(err, time.Since(start))
	}
}

// (f) run from the kept copy, the installed (older) binary is what gets recorded.
func TestRollbackFromKeptBinary(t *testing.T) {
	h := newHarness(t, "v2.6.3")
	if err := os.WriteFile(PreviousPath(h.target), fake("v2.7.0"), 0o750); err != nil {
		t.Fatal(err)
	}
	h.app.Current, h.app.Target = "v2.7.0", PreviousPath(h.target)
	if out, err := h.run("", "--rollback", "--yes"); err != nil {
		t.Fatal(out, err)
	}
	h.holds(t, h.target, "v2.7.0")
	h.holds(t, PreviousPath(h.target), "v2.6.3")
	if p, err := ReadPrevious(h.target); err != nil || p.Version != "v2.6.3" {
		t.Fatal(p, err)
	}
}
