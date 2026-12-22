package syncer

import (
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/shoemoney/devbox/internal/hooks"
)

// A vetoed restore changes nothing and must not be reported as a success.
func TestVetoedRestoreIsAnError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	h := newLinkHub(t)
	alice := h.box("alice")
	alice.write("a.txt", "v1\n")
	alice.sync()
	v1 := alice.base
	alice.write("a.txt", "v2\n")
	alice.sync()
	head := h.head(alice.c)
	alice.write(".devbox/hooks/pre-push", "#!/bin/sh\nexit 1\n")
	if err := os.Chmod(diskPath(alice.root, ".devbox/hooks/pre-push"), 0o755); err != nil {
		t.Fatal(err)
	}
	ig, _ := LoadIgnore(alice.root)
	_, err := Restore(alice.c, alice.root, "s", "", alice.base, v1, "", "a", 1, ig, newGuard(t), hooks.New(alice.root, "s", "alice", h.url))
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("err = %v", err)
	}
	if h.head(alice.c) != head || readFile(t, alice.root, "a.txt") != "v2\n" {
		t.Error("a vetoed restore changed something")
	}
}
