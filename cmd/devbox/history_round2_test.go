package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestContentHintsNameTheSnapshotThatHasTheFile(t *testing.T) {
	dir, box, _ := historyFixture(t, map[string]string{"gone.bin": "\x00\x01", "gone.big": strings.Repeat("a\n", 600_000), "keep": "k\n"})
	for _, f := range []string{"gone.bin", "gone.big"} {
		if err := os.Remove(filepath.Join(box, f)); err != nil {
			t.Fatal(err)
		}
	}
	pushMount(t, dir, box)
	ids := snapshotIDs(t)
	for _, f := range []string{"gone.bin", "gone.big"} {
		out := mustRun(t, diffCmd(), "proj", ids[0], "--content", f)
		if !strings.Contains(out, "devbox show proj "+ids[1]+" "+f) || !strings.Contains(out, "devbox restore proj "+ids[1]+" "+f) || strings.Contains(out, ids[0]) {
			t.Fatalf("%s hints:\n%s", f, out)
		}
	}
}

func TestFullIDMustBelongToTheShare(t *testing.T) {
	_, _, _ = historyFixture(t, map[string]string{"a": "a\n"})
	src := t.TempDir()
	writeFixture(t, src, "secret", "other share\n")
	mustRun(t, publishCmd(), src, "other")
	v, err := openHistory("other")
	if err != nil {
		t.Fatal(err)
	}
	foreign := v.ids()[0]
	for name, c := range map[string]func() error{
		"show": func() error { _, err := runCmd(t, showCmd(), "proj", foreign); return err },
		"diff": func() error { _, err := runCmd(t, diffCmd(), "proj", foreign, foreign); return err },
		"restore": func() error {
			_, err := runCmd(t, historyRestoreCmd(restoreCmd()), "proj", foreign)
			return err
		},
	} {
		if err := c(); err == nil || !strings.Contains(err.Error(), "not in the history of proj") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Past the listed window membership cannot be checked, and the command says so.
func TestFullIDOutsideTruncatedWindowIsFlagged(t *testing.T) {
	ids := make([]string, hubLogCap)
	for i := range ids {
		ids[i] = strings.Repeat("a", 64)
	}
	var warn bytes.Buffer
	old := strings.Repeat("b", 64)
	got, err := resolveSnapshot(&warn, ids, "proj", old)
	if err != nil || got != old || !strings.Contains(warn.String(), "could not be checked") {
		t.Fatalf("%q %v %q", got, err, warn.String())
	}
}

func TestLogPathWithoutEventsMentionsPrunedSnapshots(t *testing.T) {
	dir, box, _ := historyFixture(t, map[string]string{"keep": "k\n", "brief": "b\n"})
	if err := os.Remove(filepath.Join(box, "brief")); err != nil {
		t.Fatal(err)
	}
	pushMount(t, dir, box)
	ids := snapshotIDs(t)
	deleteFixtureBlob(t, ids[1]) // the only snapshot that had the file
	out := mustRun(t, historyLogCmd(logCmd()), "proj", "--path", "brief")
	if !strings.Contains(out, "garbage collection") {
		t.Fatal(out)
	}
}

func TestContentDiffModeOnlyChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no permission bits")
	}
	dir, box, gets := historyFixture(t, map[string]string{"run.sh": "echo\n"})
	if err := os.Chmod(filepath.Join(box, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	pushMount(t, dir, box)
	ids := snapshotIDs(t)
	before := gets.Load()
	out := mustRun(t, diffCmd(), "proj", ids[0], "--content", "run.sh")
	if strings.Contains(out, "is unchanged") || !strings.Contains(out, "permissions went from 0644 to 0755") || gets.Load()-before != 2 {
		t.Fatalf("%d downloads:\n%s", gets.Load()-before, out)
	}
	var res struct {
		Unchanged bool   `json:"unchanged"`
		OldMode   uint32 `json:"old_mode"`
		NewMode   uint32 `json:"new_mode"`
	}
	if err := json.Unmarshal([]byte(mustRun(t, diffCmd(), "proj", ids[0], "--content", "run.sh", "--json")), &res); err != nil {
		t.Fatal(err)
	}
	if res.Unchanged || res.OldMode != 0o644 || res.NewMode != 0o755 {
		t.Fatalf("%+v", res)
	}
}
