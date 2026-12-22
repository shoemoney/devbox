//go:build unix

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// (a) a failed unit is restarted by the upgrade, not left for "next time".
func TestFailedUnitIsStartedAgain(t *testing.T) {
	h, _ := newHubUpgrade(t)
	state := "failed"
	var verbs []string
	h.run = func(name string, args ...string) ([]byte, error) {
		verb := args[len(args)-2]
		verbs = append(verbs, verb)
		if verb == "start" {
			state = "active"
		}
		return fakeSystemd(state, func() string { return "42" })(name, args...)
	}
	exe := unitFor(t, h, "--tailscale")
	note, err := h.restart(context.Background(), exe, "v2.0.0")
	all := strings.Join(verbs, " ")
	if err != nil || !strings.Contains(all, "reset-failed") || !strings.Contains(all, "start") || strings.Contains(note, "next time") {
		t.Fatal(note, err, verbs)
	}
}

// (b) --data must agree with every installed unit, running or not.
func TestExplicitDataMustMatchAStoppedUnit(t *testing.T) {
	h, _ := newHubUpgrade(t)
	exe := unitFor(t, h, "") // serves h.data, and is not running
	h.data = t.TempDir()
	if _, err := h.database(exe); err == nil || !strings.Contains(err.Error(), "Options:") {
		t.Fatal(err)
	}
}

// (c) a specifier in WorkingDirectory leaves the path unknown.
func TestWorkingDirectorySpecifierIsUnknown(t *testing.T) {
	h, _ := newHubUpgrade(t)
	h.dataSet, h.data = false, "./devbox-hub-data"
	exe := filepath.Join(t.TempDir(), "devbox-hub")
	os.WriteFile(exe, nil, 0o700)
	os.WriteFile(filepath.Join(h.userDir, "devbox-hub.service"), []byte("[Service]\nWorkingDirectory=/var/lib/%N\nExecStart="+exe+" serve\n"), 0o600)
	if db, err := h.database(exe); err == nil || !strings.Contains(err.Error(), "--data") {
		t.Fatal(db, err)
	}
}

// (d) a wrong answer is not forgotten when the same process falls silent.
func TestWrongAnswerSticks(t *testing.T) {
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n++; n == 1 {
			w.WriteHeader(500)
			return
		}
		w.WriteHeader(401)
	}))
	defer ts.Close()
	h, _ := newHubUpgrade(t)
	h.run = fakeSystemd("active", func() string { return "42" })
	exe := unitFor(t, h, "--listen "+strings.TrimPrefix(ts.URL, "http://"))
	if note, err := h.restart(context.Background(), exe, "v2.0.0"); err == nil {
		t.Fatal("accepted:", note)
	}
}
