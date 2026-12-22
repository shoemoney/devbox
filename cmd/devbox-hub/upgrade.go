package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/upgrade"
)

func versionCmd() *cobra.Command {
	var schema bool
	cmd := &cobra.Command{
		Use:   "version",
		Short: "print version",
		Run: func(c *cobra.Command, _ []string) {
			if schema {
				fmt.Fprintln(c.OutOrStdout(), meta.SchemaVersion())
				return
			}
			fmt.Fprintln(c.OutOrStdout(), "devbox-hub", version)
		},
	}
	cmd.Flags().BoolVar(&schema, "schema", false, "print the newest database version this build opens")
	return cmd
}

// clientView is the version part of a `device ls` entry.
type clientView struct {
	ClientVersion   string `json:"client_version"`
	ClientOS        string `json:"client_os"`
	ClientArch      string `json:"client_arch"`
	UpdateAvailable bool   `json:"update_available"`
}

func viewClient(d meta.DeviceRow) clientView {
	return clientView{d.ClientVersion, d.ClientOS, d.ClientArch, !d.Revoked && upgrade.Outdated(d.ClientVersion, version)}
}

func (v clientView) String() string {
	if v.ClientVersion == "" {
		return "client unknown"
	}
	s := v.ClientVersion + " " + v.ClientOS + "/" + v.ClientArch
	if v.UpdateAvailable {
		s += " (update available)"
	}
	return s
}

func upgradeCmd() *cobra.Command {
	h := &hubUpgrade{
		goos: runtime.GOOS, root: os.Geteuid() == 0,
		systemDir: "/etc/systemd/system",
		run:       func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).CombinedOutput() },
		wait:      30 * time.Second, settle: 3 * time.Second,
	}
	if c, err := os.UserConfigDir(); err == nil {
		h.userDir = filepath.Join(c, "systemd", "user")
	}
	cmd := upgrade.Command(h.app())
	cmd.Flags().StringVar(&h.data, "data", "./devbox-hub-data", "hub data directory (default: the installed service's --data)")
	inner := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		h.dataSet = c.Flags().Changed("data")
		return inner(c, args)
	}
	return cmd
}

type hubUpgrade struct {
	data               string
	dataSet            bool
	goos               string
	root               bool
	systemDir, userDir string
	run                func(name string, args ...string) ([]byte, error)
	wait, settle       time.Duration
}

func (h *hubUpgrade) app() upgrade.App {
	return upgrade.App{
		Program: "devbox-hub", Current: version, Schema: meta.SchemaVersion(),
		Restart: h.restart, Advice: h.advice,
		AllowStaged: h.allowStaged, AllowPrevious: h.allowPrevious,
	}
}

// hubUnit is an installed systemd unit that runs this hub.
type hubUnit struct {
	user bool
	exec []string
	dir  string
}

var unitFieldRE = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|\S+`)

func readHubUnit(path string) (u hubUnit, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return u, false
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		switch k {
		case "ExecStart":
			for _, f := range unitFieldRE.FindAllString(v, -1) {
				if q, err := strconv.Unquote(f); err == nil {
					f = q
				}
				u.exec = append(u.exec, strings.NewReplacer("%%", "%", "$$", "$").Replace(f))
			}
		case "WorkingDirectory":
			u.dir = v
		}
	}
	return u, len(u.exec) > 0
}

func (u hubUnit) flag(name string) (string, bool) {
	for i, a := range u.exec {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, true
		}
		if a == name {
			if i+1 < len(u.exec) && !strings.HasPrefix(u.exec[i+1], "-") {
				return u.exec[i+1], true
			}
			return "", true
		}
	}
	return "", false
}

func (h *hubUpgrade) units() []hubUnit {
	var out []hubUnit
	if h.goos != "linux" {
		return nil
	}
	for _, c := range []struct {
		dir  string
		user bool
	}{{h.userDir, true}, {h.systemDir, false}} {
		if c.dir == "" {
			continue
		}
		if u, ok := readHubUnit(filepath.Join(c.dir, "devbox-hub.service")); ok {
			u.user = c.user
			out = append(out, u)
		}
	}
	return out
}

// database is the hub database the upgrade concerns: --data, else the one the
// installed service serves.
func (h *hubUpgrade) database() string {
	data := h.data
	if !h.dataSet {
		for _, u := range h.units() {
			if v, ok := u.flag("--data"); ok && v != "" {
				data = v
				if !filepath.IsAbs(data) && u.dir != "" {
					data = filepath.Join(u.dir, data)
				}
				break
			}
		}
	}
	return filepath.Join(data, "devbox-hub.db")
}

func (h *hubUpgrade) advice() string {
	data := filepath.Dir(h.database())
	return fmt.Sprintf("Hub databases only migrate forward. Back up first:\n  devbox-hub backup %q --data %q", data+"-backup-"+time.Now().Format("20060102-150405"), data)
}

// schemaFits refuses a binary that cannot open the current database.
func (h *hubUpgrade) schemaFits(supports int) error {
	db := h.database()
	cur, err := meta.ReadSchemaVersion(db)
	if err != nil {
		return fmt.Errorf("cannot check the database version at %s: %w\nOptions: [1 recommended] pass --data with the hub's data directory; [2] keep the current version", db, err)
	}
	if supports == 0 || cur > supports {
		known := fmt.Sprintf("opens up to version %d", supports)
		if supports == 0 {
			known = "does not say which database versions it opens"
		}
		return fmt.Errorf("the database is at version %d, but the older binary %s, so it could not start.\nOptions: [1 recommended] stay on the current version; [2] stop the hub, restore the backup taken before the upgrade (or %s.pre-v2.bak, written by the last migration) over %s, delete its -wal and -shm files, then run devbox-hub upgrade --rollback — changes made since that backup are lost", cur, known, db, db)
	}
	return nil
}

func (h *hubUpgrade) allowPrevious(p upgrade.Previous) error { return h.schemaFits(p.Schema) }

// allowStaged guards an explicit downgrade; newer builds migrate forward.
func (h *hubUpgrade) allowStaged(ctx context.Context, st upgrade.Staged) error {
	if c, ok := upgrade.Compare(st.Version, version); !ok || c >= 0 {
		return nil
	}
	if _, err := os.Stat(h.database()); errors.Is(err, fs.ErrNotExist) && h.dataSet {
		return nil // no database yet, nothing to strand
	}
	out, err := exec.CommandContext(ctx, st.Path, "version", "--schema").Output()
	supports := 0
	if err == nil {
		supports, _ = strconv.Atoi(strings.TrimSpace(string(out)))
	}
	return h.schemaFits(supports)
}

func (h *hubUpgrade) restart(ctx context.Context, target, want string) (string, error) {
	const manual = "Installed. Restart the hub the way you started it (Docker: rebuild or recreate the container)."
	for _, u := range h.units() {
		exe := u.exec[0]
		if resolved, err := filepath.EvalSymlinks(exe); err == nil {
			exe = resolved
		}
		if exe != target {
			continue
		}
		systemctl := []string{}
		restartHint := "sudo systemctl restart devbox-hub"
		if u.user {
			systemctl = []string{"--user"}
			restartHint = "systemctl --user restart devbox-hub"
		}
		ctl := func(verb string) ([]byte, error) {
			return h.run("systemctl", append(append([]string{}, systemctl...), verb, "devbox-hub.service")...)
		}
		if _, err := ctl("is-active"); err != nil {
			return "The devbox-hub service is installed but not running; it starts on the new version next time.", nil
		}
		if !u.user && !h.root {
			return "Installed. The system service needs root to restart: " + restartHint, nil
		}
		if out, err := ctl("restart"); err != nil {
			return "", fmt.Errorf("restart devbox-hub: %w: %s", err, strings.TrimSpace(string(out)))
		}
		return h.verify(ctx, u, ctl, want)
	}
	return manual, nil
}

// healthURL is the hub's local probe, or "" when it listens only on a tailnet.
func healthURL(u hubUnit) string {
	if v, ok := u.flag("--tailscale"); ok && v != "false" {
		return ""
	}
	listen, ok := u.flag("--listen")
	if !ok {
		listen = ":8080"
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return ""
	}
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz"
}

func (h *hubUpgrade) verify(ctx context.Context, u hubUnit, ctl func(string) ([]byte, error), want string) (string, error) {
	url := healthURL(u)
	healthy := func() bool {
		if _, err := ctl("is-active"); err != nil {
			return false
		}
		if url == "" {
			return true
		}
		resp, err := (&http.Client{Timeout: 2 * time.Second}).Get(url)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return resp.StatusCode == http.StatusOK && strings.TrimSpace(string(b)) == "ok "+want
	}
	deadline := time.Now().Add(h.wait)
	for {
		if healthy() {
			time.Sleep(h.settle)
			if healthy() {
				return "Service devbox-hub restarted and healthy.", nil
			}
		}
		if time.Now().After(deadline) {
			return "", errors.New("the hub did not become healthy after the restart")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
