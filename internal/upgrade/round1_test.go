//go:build !windows

package upgrade

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Item 2: downloaded code must not run before the user says yes.
func TestNothingRunsBeforeConfirmation(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	bin := []byte("#!/bin/sh\ntouch '" + marker + "'\necho devbox v2.0.0\n")
	url := (&release{version: "v2.0.0", binary: bin, sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	h.app.TTY = func() bool { return true }
	out, err := h.run("n\n", "--release-url", url)
	if err != nil || !strings.Contains(out, "Nothing changed") {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the downloaded binary ran although the upgrade was declined")
	}
}

// Item 3: a version that cannot be ordered is refused.
func TestUnparseableVersionRefused(t *testing.T) {
	url := (&release{binary: fake("abc1234"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	if _, err := h.run("", "--yes", "--release-url", url); err == nil {
		t.Fatal("installed a binary with an unparseable version")
	}
	h.holds(t, h.target, "v1.0.0")
}

// Item 5: a second upgrade of the same binary is refused while one runs.
func TestConcurrentUpgradeRefused(t *testing.T) {
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	var second error
	inner := h.app
	h.app.Restart = func(context.Context, string, string) (string, error) {
		other := &harness{app: inner, target: h.target}
		_, second = other.run("", "--rollback", "--yes")
		return "ok", nil
	}
	if out, err := h.run("", "--yes", "--release-url", url); err != nil {
		t.Fatal(out, err)
	}
	if second == nil || !strings.Contains(second.Error(), "another upgrade") {
		t.Fatal("concurrent rollback was allowed:", second)
	}
}
