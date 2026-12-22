package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
)

func TestFindRestoreMount(t *testing.T) {
	root := t.TempDir()
	ro := config.Mount{Share: "s", Local: filepath.Join(root, "ro"), ReadOnly: true}
	rw := config.Mount{Share: "s", Local: filepath.Join(root, "rw"), Subpath: "sub"}
	two := []config.Mount{ro, rw, {Share: "other", Local: root}}
	inside := func(m config.Mount) string { return filepath.Join(m.Local, "deep", "er") }

	for _, c := range []struct {
		name, flag, cwd string
		mounts          []config.Mount
		want            string   // Local of the chosen mount
		errHas          []string // otherwise
	}{
		{name: "only mount", mounts: []config.Mount{rw}, cwd: root, want: rw.Local},
		{name: "cwd inside writable", mounts: two, cwd: inside(rw), want: rw.Local},
		{name: "cwd is the mount", mounts: two, cwd: rw.Local, want: rw.Local},
		{name: "cwd inside read-only", mounts: two, cwd: inside(ro), errHas: []string{"read-only", ro.Local}},
		{name: "flag", mounts: two, cwd: inside(ro), flag: rw.Local, want: rw.Local},
		{name: "flag read-only", mounts: two, cwd: root, flag: ro.Local, errHas: []string{"read-only"}},
		{name: "flag unknown", mounts: two, cwd: root, flag: root + "/no", errHas: []string{"--mount", rw.Local, ro.Local}},
		{name: "never pick silently", mounts: two, cwd: root, errHas: []string{"--mount " + rw.Local, ro.Local, "nothing was changed"}},
		{name: "same folder twice, named", mounts: []config.Mount{rw, {Share: "s", Local: rw.Local, Subpath: "b"}}, flag: rw.Local, cwd: root, errHas: []string{"/sub", "/b", "nothing was changed", "devbox unmount"}},
		{name: "same folder twice, cwd", mounts: []config.Mount{rw, {Share: "s", Local: rw.Local, Subpath: "b"}}, cwd: rw.Local, errHas: []string{"/sub", "/b", "nothing was changed"}},
		{name: "only read-only", mounts: []config.Mount{ro}, cwd: root, errHas: []string{"read-only", "devbox deploy"}},
		{name: "not mounted", cwd: root, errHas: []string{"devbox mount"}},
	} {
		m, err := findRestoreMount(c.mounts, "s", c.flag, c.cwd)
		if c.want != "" {
			if err != nil || m.Local != c.want {
				t.Errorf("%s: got %q, %v; want %q", c.name, m.Local, err, c.want)
			}
			continue
		}
		for _, s := range c.errHas {
			if err == nil || !strings.Contains(err.Error(), s) {
				t.Errorf("%s: err = %v, want it to mention %q", c.name, err, s)
			}
		}
	}
}

// MCP runs the CLI outside any mount, so it has to be able to name one.
func TestMCPRestoreCanNameTheMount(t *testing.T) {
	spec := mcpToolSpec{name: "restore", fields: []string{"share", "snapshot", "path", "local_dir"}, required: []string{"share", "snapshot"}, write: true}
	dir := t.TempDir()
	raw, _ := json.Marshal(map[string]any{"share": "s", "snapshot": strings.Repeat("a", 64), "local_dir": dir})
	args, err := mcpCommandArgs(spec, raw)
	if err != nil {
		t.Fatal(err)
	}
	if i := slices.Index(args, "--mount="+dir); i < 0 || i > slices.Index(args, "--") {
		t.Fatalf("args = %q", args)
	}
}

// The pre-push hook of the mount guards `devbox restore` as it guards sync.
func TestRestoreRunsTheMountsPrePushHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell hook")
	}
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	defer srv.Close()
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	if err := db.CreateToken(hub.HashToken("veto-fixture"), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := joinHub(filepath.Join(cfg, "devbox"), srv.URL, "veto-fixture"); err != nil {
		t.Fatal(err)
	}
	src, box := t.TempDir(), t.TempDir()
	write := func(p, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(src, "a.txt"), "v1\n", 0o644)
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", box)
	var first []struct{ ID string }
	if err := json.Unmarshal([]byte(mustRun(t, historyLogCmd(logCmd()), "proj", "--json")), &first); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(box, "a.txt"), "v2\n", 0o644)
	mustRun(t, mountCmd(), "proj", box)
	write(filepath.Join(box, ".devbox", "hooks", "pre-push"), "#!/bin/sh\nexit 1\n", 0o755)

	cmd := historyRestoreCmd(restoreCmd())
	cmd.SetArgs([]string{"--mount", box, "proj", first[0].ID})
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	err = cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "vetoed") {
		t.Fatalf("err = %v, output %q", err, out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(box, "a.txt")); string(b) != "v2\n" {
		t.Fatalf("a.txt = %q after a vetoed restore", b)
	}
}
