package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/upgrade"
)

// joinedConfig is a config directory joined to a fresh hub.
func joinedConfig(t *testing.T) (cfg string) {
	t.Helper()
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(hub.NewServer(db, store).Handler())
	t.Cleanup(srv.Close)
	root := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", root)
	cfg = filepath.Join(root, "devbox")
	if err := db.CreateToken(hub.HashToken("round5"), time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := joinHub(cfg, srv.URL, "round5"); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func put(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// pinnedMount configures root as a pinned mount of share "s" on a fresh hub.
func pinnedMount(t *testing.T, root string) (dir string, m config.Mount) {
	t.Helper()
	dir = joinedConfig(t)
	src := t.TempDir()
	put(t, filepath.Join(src, "seed"), "seed\n")
	mustRun(t, publishCmd(), src, "s")
	d, err := config.LoadDaemon(dir)
	if err != nil {
		t.Fatal(err)
	}
	m = config.Mount{Share: "s", Local: root, Hub: d.Hub, Pinned: true}
	d.Mounts = []config.Mount{m}
	if err := config.SaveDaemon(dir, d); err != nil {
		t.Fatal(err)
	}
	return dir, m
}

// ignore_defaults means the same to restore and deploy as to the daemon.
func TestRestoreAndDeployHonourIgnoreDefaults(t *testing.T) {
	cfg := joinedConfig(t)
	put(t, filepath.Join(cfg, "config.toml"), "[sync]\nignore_defaults = true\n")
	src, box := t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "a.txt"), "v1\n")
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", box)
	var first []struct{ ID string }
	if err := json.Unmarshal([]byte(mustRun(t, historyLogCmd(logCmd()), "proj", "--json")), &first); err != nil {
		t.Fatal(err)
	}
	junk := []string{".git/HEAD", "node_modules/m/index.js"}
	for _, p := range junk {
		put(t, filepath.Join(box, p), "local only\n")
	}
	check := func(after string) {
		t.Helper()
		for _, p := range junk {
			if b, err := os.ReadFile(filepath.Join(box, p)); err != nil || string(b) != "local only\n" {
				t.Errorf("%s destroyed %s: %q %v", after, p, b, err)
			}
		}
		if found, _ := filepath.Glob(filepath.Join(box, "*", "*.conflict-*")); len(found) > 0 {
			t.Errorf("%s made %q", after, found)
		}
	}
	mustRun(t, restoreCmd(), "--mount", box, "proj", first[0].ID)
	check("restore")
	mustRun(t, deployCmd(), "proj", first[0].ID)
	check("deploy")
}

// Going back below symlink sync needs every mount prepared, --yes or not.
func TestDowngradeNeedsPreparedMounts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell binary")
	}
	cfg := joinedConfig(t)
	src, box := t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "a.txt"), "v1\n")
	if err := os.Symlink("a.txt", filepath.Join(src, "l")); err != nil {
		t.Skip(err)
	}
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", box)
	_ = cfg

	run := func(args ...string) (string, string, error) {
		t.Helper()
		target := filepath.Join(t.TempDir(), "devbox")
		old := "#!/bin/sh\necho 'devbox v2.6.3'\n"
		cur := "#!/bin/sh\necho 'devbox v2.7.0'\n"
		for p, body := range map[string]string{target: cur, upgrade.PreviousPath(target): old} {
			if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(upgrade.PreviousPath(target)+".json", []byte(`{"version":"v2.6.3"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		app := clientApp(func() (clientService, error) { return clientService{}, os.ErrNotExist })
		app.Current, app.Target = "v2.7.0", target
		cmd := upgrade.Command(app)
		cmd.SetArgs(args)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		err := cmd.ExecuteContext(context.Background())
		b, _ := os.ReadFile(target)
		installed := "v2.7.0"
		if string(b) == old {
			installed = "v2.6.3"
		}
		return out.String(), installed, err
	}
	for _, args := range [][]string{{"--rollback", "--yes"}, {"--rollback", "--yes", "--json"}} {
		out, installed, err := run(args...)
		if err == nil || installed != "v2.7.0" {
			t.Fatalf("%v: downgraded unprepared (%v): %s", args, err, out)
		}
		for _, want := range []string{"prepare-downgrade", "--discard-links-everywhere", box} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("%v: error lacks %q: %v", args, want, err)
			}
		}
	}
	if out, installed, err := run("--rollback", "--yes", "--discard-links-everywhere"); err != nil || installed != "v2.6.3" {
		t.Fatal(installed, err, out)
	}
	mustRun(t, linksCmd(), "prepare-downgrade")
	if out, installed, err := run("--rollback", "--yes"); err != nil || installed != "v2.6.3" {
		t.Fatal("prepared:", installed, err, out)
	}
}

// Recovery from a failed upgrade never leaves an old daemon running over links
// it would delete: it prepares first, or keeps the new one and says what to run.
func TestFailedUpgradeRecoveryPreparesOrStaysStopped(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("linux service fixture")
	}
	for _, preparable := range []bool{true, false} {
		cfg := joinedConfig(t)
		src, box := t.TempDir(), t.TempDir()
		put(t, filepath.Join(src, "a.txt"), "v1\n")
		if err := os.Symlink("a.txt", filepath.Join(src, "l")); err != nil {
			t.Skip(err)
		}
		mustRun(t, publishCmd(), src, "proj")
		mustRun(t, mountCmd(), "proj", box)
		if !preparable {
			put(t, filepath.Join(cfg, "daemon.toml"), "not [ toml")
		}
		const exe = "/usr/local/bin/devbox"
		h := newFakeHost(t, "linux", exe)
		var ran []string
		inner := h.s.run
		h.s.run = func(name string, args ...string) ([]byte, error) {
			ran = append(ran, strings.Join(args, " "))
			out, err := inner(name, args...)
			if strings.Contains(strings.Join(args, " "), " stop ") {
				h.pid = 0
			}
			return out, err
		}
		app := clientApp(func() (clientService, error) { return h.s, nil })
		ctx := context.Background()
		ch, err := app.Begin(ctx, exe, upgrade.Previous{Version: "v2.6.3"})
		if err != nil {
			t.Fatal(err)
		}
		h.build = "v2.7.0"
		if _, err := ch.Start(ctx, "v2.7.0"); err != nil {
			t.Fatal(err)
		}
		_, err = ch.Revert(ctx)
		if !strings.Contains(strings.Join(ran, "\n"), "--user stop ") {
			t.Fatalf("the new daemon was not stopped first: %q", ran)
		}
		if !preparable {
			// An error keeps the new binary where the service would find it.
			if err == nil || !strings.Contains(err.Error(), "devbox links prepare-downgrade") {
				t.Fatalf("the old binary would have gone back: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		ran, h.build = nil, "v2.6.3"
		_, err = ch.Start(ctx, "v2.6.3")
		restarted := strings.Contains(strings.Join(ran, "\n"), "--user restart ")
		if _, serr := os.Stat(filepath.Join(box, "l.devboxlink")); err != nil || serr != nil || !restarted {
			t.Fatalf("not prepared and restarted: %v %v %q", err, serr, ran)
		}
	}
}

// A pinned mount is checked against the hub like any other.
func TestPrepareDowngradeChecksTheHubForPinnedMounts(t *testing.T) {
	for _, unreachable := range []bool{true, false} {
		cfg := joinedConfig(t)
		src, box, other := t.TempDir(), t.TempDir(), t.TempDir()
		put(t, filepath.Join(src, "data", "f"), "f\n")
		if err := os.Symlink("data", filepath.Join(src, "assets")); err != nil {
			t.Skip(err)
		}
		mustRun(t, publishCmd(), src, "proj")
		var first []struct{ ID string }
		if err := json.Unmarshal([]byte(mustRun(t, historyLogCmd(logCmd()), "proj", "--json")), &first); err != nil {
			t.Fatal(err)
		}
		mustRun(t, mountCmd(), "proj", box, "--ro")
		mustRun(t, deployCmd(), "proj", first[0].ID)
		want := "assets"
		if unreachable {
			d, err := config.LoadDaemon(cfg)
			if err != nil {
				t.Fatal(err)
			}
			d.Mounts[0].Hub = "http://127.0.0.1:1"
			if err := config.SaveDaemon(cfg, d); err != nil {
				t.Fatal(err)
			}
			want = "127.0.0.1:1"
		} else {
			// Another box turns the link into a folder of files on the hub.
			mustRun(t, mountCmd(), "proj", other)
			if err := os.Remove(filepath.Join(other, "assets")); err != nil {
				t.Fatal(err)
			}
			put(t, filepath.Join(other, "assets", "logo"), "logo\n")
			mustRun(t, mountCmd(), "proj", other)
		}
		cmd := linksCmd()
		cmd.SetArgs([]string{"prepare-downgrade"})
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceUsage = true
		err := cmd.Execute()
		if err == nil || !strings.Contains(out.String()+err.Error(), want) {
			t.Fatalf("unreachable=%v: %v\n%s", unreachable, err, out.String())
		}
	}
}

// `conflicts --rm` deletes only copies devbox made.
func TestConflictsRemovesOnlyGeneratedCopies(t *testing.T) {
	joinedConfig(t)
	src, box := t.TempDir(), t.TempDir()
	put(t, filepath.Join(src, "a.txt"), "v1\n")
	mustRun(t, publishCmd(), src, "proj")
	mustRun(t, mountCmd(), "proj", box)
	mine := filepath.Join(box, "merge.conflict-notes.md")
	copied := filepath.Join(box, "a.conflict-my-laptop-1797917807024611831.txt")
	put(t, mine, "mine\n")
	put(t, copied, "copy\n")
	mustRun(t, conflictsCmd(), "--rm")
	if _, err := os.Stat(mine); err != nil {
		t.Error("removed the user's own file")
	}
	if _, err := os.Stat(copied); err == nil {
		t.Error("left the conflict copy")
	}
}
