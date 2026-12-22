package main

import (
	"context"
	"encoding/json"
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
	"slices"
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
		goos: runtime.GOOS, root: os.Geteuid() == 0, sudo: upgrade.SudoInvoker(),
		systemDir: "/etc/systemd/system",
		run:       upgrade.RunBounded,
		wait:      30 * time.Second, settle: 3 * time.Second,
	}
	if c, err := os.UserConfigDir(); err == nil {
		h.userDir = filepath.Join(c, "systemd", "user")
	}
	cmd := upgrade.Command(h.app())
	cmd.Flags().StringVar(&h.data, "data", "./devbox-hub-data", "hub data directory (default: the one the installed service serves)")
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
	sudo               *upgrade.Invoker
	systemDir, userDir string
	run                func(name string, args ...string) ([]byte, error)
	wait, settle       time.Duration
}

func (h *hubUpgrade) app() upgrade.App {
	return upgrade.App{
		Program: "devbox-hub", Current: version, Schema: meta.SchemaVersion(),
		Begin: h.begin, Advice: h.advice, Preflight: h.preflight,
		AllowStaged: h.allowStaged, AllowPrevious: h.allowPrevious,
	}
}

// hubUnit is an installed systemd unit that runs a hub.
type hubUnit struct {
	user    bool
	invoker *upgrade.Invoker // set when the unit belongs to the person behind sudo
	exec    []string
	dir     string
	// opaque: the command uses %specifiers or $variables only systemd can expand.
	opaque bool
	// opaqueDir: the same for WorkingDirectory.
	opaqueDir bool
}

var (
	unitFieldRE     = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'[^']*'|\S+`)
	unitSpecifierRE = regexp.MustCompile(`%[a-zA-Z]|\$\{?[A-Za-z_]`)
)

// readHubUnit reads a unit and its drop-ins the way systemd combines them.
func readHubUnit(path string, dropins []string) (u hubUnit, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return u, false
	}
	for _, p := range dropins {
		if d, err := os.ReadFile(p); err == nil {
			b = append(append(b, '\n'), d...)
		}
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(b), "\\\n", " "), "\n") {
		k, v, _ := strings.Cut(strings.TrimSpace(line), "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "ExecStart":
			if v == "" { // resets what came before
				u.exec, u.opaque = nil, false
				continue
			}
			if u.exec != nil {
				continue
			}
			u.opaque = unitSpecifierRE.MatchString(strings.NewReplacer("%%", "", "$$", "").Replace(v))
			argv0 := false
			for i, f := range unitFieldRE.FindAllString(v, -1) {
				if i == 0 {
					rest := strings.TrimLeft(f, "-@:+!")
					argv0 = strings.Contains(f[:len(f)-len(rest)], "@")
					f = rest
				} else if i == 1 && argv0 {
					continue
				}
				if q, err := strconv.Unquote(f); err == nil && !strings.HasPrefix(f, "'") {
					f = q
				} else {
					f = strings.Trim(f, "'")
				}
				u.exec = append(u.exec, strings.NewReplacer("%%", "%", "$$", "$").Replace(f))
			}
		case "WorkingDirectory":
			v = strings.TrimPrefix(v, "-")
			u.opaqueDir = unitSpecifierRE.MatchString(strings.NewReplacer("%%", "", "$$", "").Replace(v))
			u.dir = strings.ReplaceAll(v, "%%", "%")
		}
	}
	return u, len(u.exec) > 0
}

// flag reads a flag as serve does: the last occurrence wins.
func (u hubUnit) flag(name string) (value string, found bool) {
	for i, a := range u.exec {
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			value, found = v, true
		} else if a == name {
			value, found = "", true
			if i+1 < len(u.exec) && !strings.HasPrefix(u.exec[i+1], "-") {
				value = u.exec[i+1]
			}
		}
	}
	return value, found
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// unitFiles is where systemd loaded the unit from, wherever that is. The
// conventional directory covers a manager that cannot be asked.
func (h *hubUpgrade) unitFiles(p hubUnit) (string, []string) {
	if p.invoker == nil {
		show := func(property string) string {
			args := []string{"show", "-p", property, "--value", "devbox-hub.service"}
			if p.user {
				args = append([]string{"--user"}, args...)
			}
			out, err := h.run("systemctl", args...)
			if err != nil {
				return ""
			}
			return strings.TrimSpace(string(out))
		}
		if path := show("FragmentPath"); filepath.IsAbs(path) {
			return path, strings.Fields(show("DropInPaths"))
		}
	}
	path := filepath.Join(p.dir, "devbox-hub.service")
	dropins, _ := filepath.Glob(filepath.Join(path+".d", "*.conf"))
	return path, dropins
}

// units lists the installed units whose ExecStart is target.
func (h *hubUpgrade) units(target string) []hubUnit {
	if h.goos != "linux" {
		return nil
	}
	places := []hubUnit{{user: true, dir: h.userDir}, {dir: h.systemDir}}
	if h.sudo != nil && h.sudo.Home != "" {
		places = append(places, hubUnit{user: true, invoker: h.sudo, dir: filepath.Join(h.sudo.Home, ".config", "systemd", "user")})
	}
	var out []hubUnit
	for _, p := range places {
		if p.dir == "" {
			continue
		}
		u, ok := readHubUnit(h.unitFiles(p))
		if ok && resolved(u.exec[0]) == resolved(target) {
			u.user, u.invoker = p.user, p.invoker
			out = append(out, u)
		}
	}
	return out
}

func (h *hubUpgrade) systemctl(u hubUnit, verb string) ([]byte, error) {
	var args []string
	if u.user {
		args = []string{"--user"}
	}
	return h.run("systemctl", append(args, verb, "devbox-hub.service")...)
}

// active includes a unit that is starting, crash-looping or failed: left alone it
// would run whatever binary is in place, or stay down after a good upgrade. Another user's session cannot be asked.
func (h *hubUpgrade) active(u hubUnit) bool {
	if u.invoker != nil {
		return false
	}
	out, err := h.systemctl(u, "is-active")
	state := strings.TrimSpace(string(out))
	return err == nil || state == "activating" || state == "reloading" || state == "failed"
}

// served is the database a unit's hub opens.
func (u hubUnit) served() (string, error) {
	data, ok := u.flag("--data")
	if !ok || data == "" {
		data = "./devbox-hub-data"
	}
	base := u.dir
	switch {
	case base == "~" || base == "" && u.user:
		if u.invoker != nil {
			base = u.invoker.Home
		} else {
			base, _ = os.UserHomeDir()
		}
	case base == "":
		base = "/" // systemd's default for system services
	}
	unknown := false
	if !filepath.IsAbs(data) {
		data, unknown = filepath.Join(base, data), u.opaqueDir
	}
	if unknown || u.opaque && unitSpecifierRE.MatchString(data) || !filepath.IsAbs(data) {
		return "", fmt.Errorf("cannot work out the data directory from the service (%s)\nOptions: [1 recommended] pass --data with the hub's data directory; [2] keep the current version", data)
	}
	return filepath.Join(data, "devbox-hub.db"), nil
}

// database is the hub database that replacing target concerns: what the units
// running it serve (active ones first), which --data must agree with. known is
// false for the bare default, which is only a guess.
func (h *hubUpgrade) locate(target string) (db string, known bool, err error) {
	units := h.units(target)
	if h.dataSet {
		explicit, err := filepath.Abs(filepath.Join(h.data, "devbox-hub.db"))
		if err != nil {
			return "", false, err
		}
		// Every installed unit, running or not: it will run this binary.
		for _, u := range units {
			p, err := u.served()
			if err != nil {
				if h.active(u) {
					return "", false, err
				}
				continue
			}
			if resolved(filepath.Dir(p)) != resolved(filepath.Dir(explicit)) {
				return "", false, fmt.Errorf("the installed service serves %s, not %s\nOptions: [1 recommended] drop --data; [2] change or remove that unit first", filepath.Dir(p), filepath.Dir(explicit))
			}
		}
		return explicit, true, nil
	}
	var running []hubUnit
	for _, u := range units {
		if h.active(u) {
			running = append(running, u)
		}
	}
	if len(running) > 0 {
		units = running
	}
	found := map[string]bool{}
	for _, u := range units {
		p, err := u.served()
		if err != nil {
			return "", false, err
		}
		db, found[p] = p, true
	}
	if len(found) > 1 {
		list := make([]string, 0, len(found))
		for p := range found {
			list = append(list, p)
		}
		slices.Sort(list)
		return "", false, fmt.Errorf("the installed services disagree about the database: %s\nOptions: [1 recommended] remove the unused unit; [2] pass --data with the hub's data directory", strings.Join(list, ", "))
	}
	if len(found) == 1 {
		return db, true, nil
	}
	abs, err := filepath.Abs(filepath.Join(h.data, "devbox-hub.db"))
	return abs, false, err
}

func (h *hubUpgrade) database(target string) (string, error) {
	db, _, err := h.locate(target)
	return db, err
}

func (h *hubUpgrade) advice(target string) string {
	db, err := h.database(target)
	if err != nil {
		db = filepath.Join(h.data, "devbox-hub.db")
	}
	data := filepath.Dir(db)
	_, known, _ := h.locate(target)
	switch _, err := os.Stat(db); {
	case !known:
		return "Hub databases only migrate forward. No installed service says where this hub keeps its database: pass --data."
	case err != nil:
		return fmt.Sprintf("Hub databases only migrate forward. There is no database at %s, so no backup will be made.", db)
	}
	return fmt.Sprintf("Hub databases only migrate forward. A copy of %s is saved beside it before the swap. For a backup you can `devbox-hub restore`, run first:\n  devbox-hub backup %q --data %q", db, data+"-backups", data)
}

// mustKnow refuses to act on a database location that is only a guess.
func mustKnow(db string, known bool) error {
	if known {
		return nil
	}
	return fmt.Errorf("no installed service runs this binary, so the database location is only a guess (%s)\nOptions: [1 recommended] pass --data with the hub's data directory; [2] keep the current version", db)
}

// schemaFits refuses a binary that cannot open the current database.
func (h *hubUpgrade) schemaFits(target string, supports int) error {
	db, known, err := h.locate(target)
	if err != nil {
		return err
	}
	if err := mustKnow(db, known); err != nil {
		return err
	}
	cur, err := meta.ReadSchemaVersion(db)
	if errors.Is(err, fs.ErrNotExist) {
		return nil // no database yet, nothing to strand
	}
	if err != nil {
		return fmt.Errorf("cannot check the database version at %s: %w\nOptions: [1 recommended] pass --data with the hub's data directory; [2] keep the current version", db, err)
	}
	if supports == 0 {
		return fmt.Errorf("the database is at version %d and that binary does not say which versions it opens, so it may not start.\nOptions: [1 recommended] stay on the current version; [2] choose a release from v2.4.0 on", cur)
	}
	if cur > supports {
		data := filepath.Dir(db)
		return fmt.Errorf("the database is at version %d, but that binary opens up to version %d, so it could not start.\nOptions: [1 recommended] stay on the current version; [2] stop the hub, run `devbox-hub restore %s-backups --data %s-restored` with a backup taken at version %d or lower (`devbox-hub backup ls` shows them), point the hub's --data at the restored directory and retry — changes made since that backup are lost; [3] without such a backup, the automatic copy %s.pre-upgrade-* holds the database alone: put it in place of %s and delete its -wal and -shm files", cur, supports, data, data, supports, db, db)
	}
	return nil
}

// supportedSchema asks a binary which databases it opens. Releases from before
// that question are known by version; anything else is 0 (unknown).
func supportedSchema(ctx context.Context, path string) int {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, path, "version", "--schema").Output(); err == nil {
		n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
		return n
	}
	v, err := upgrade.BinaryVersion(ctx, path, "devbox-hub")
	if err != nil || !upgrade.IsRelease(v) {
		return 0
	}
	between := func(low, high string) bool {
		a, _ := upgrade.Compare(v, low)
		b, _ := upgrade.Compare(v, high)
		return a >= 0 && b <= 0
	}
	switch {
	case between("v2.4.0", "v2.6.3"):
		return 9
	case between("v2.1.0", "v2.3.0"):
		return 3
	}
	return 0
}

func (h *hubUpgrade) allowPrevious(ctx context.Context, target string, st *upgrade.Staged) error {
	st.Schema = supportedSchema(ctx, st.Path)
	return h.schemaFits(target, st.Schema)
}

// preflight refuses whatever can be refused without running the download.
func (h *hubUpgrade) preflight(_ context.Context, target, to string, explicit bool) error {
	if upgrade.IsDevelopment(version) && !explicit {
		if to == "" {
			to = "vX.Y.Z"
		}
		return fmt.Errorf("this hub is a development build (%s), so it cannot tell whether a release is newer\nOptions: [1 recommended] name it: devbox-hub upgrade --version %s; [2] keep this build", version, to)
	}
	db, known, err := h.locate(target)
	if err != nil {
		return err
	}
	if err := mustKnow(db, known); err != nil {
		return err
	}
	if _, err := meta.ReadSchemaVersion(db); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cannot check the database version at %s: %w\nOptions: [1 recommended] pass --data with the hub's data directory; [2] keep the current version", db, err)
	}
	return nil
}

// allowStaged checks every downloaded hub against the database, whatever the
// version numbers say.
func (h *hubUpgrade) allowStaged(ctx context.Context, target string, st *upgrade.Staged, _ bool) error {
	st.Schema = supportedSchema(ctx, st.Path)
	return h.schemaFits(target, st.Schema)
}

// hubChange is one replacement of the hub binary: stopped services, the data
// lock and the database backup.
type hubChange struct {
	h          *hubUpgrade
	db, backup string
	old        upgrade.Previous
	stopped    []hubUnit
	idle       string // why nothing was restarted
	release    func() // data lock
	serve      func() // exclusive serve lock: nobody else owns the database
	target     string
}

// begin stops the hub's service and saves the database, under the data lock so
// gc cannot remove blobs the backup refers to until the upgrade is over.
func (h *hubUpgrade) begin(_ context.Context, target string, old upgrade.Previous) (_ upgrade.Change, err error) {
	db, known, err := h.locate(target)
	if err != nil {
		return nil, err
	}
	if err := mustKnow(db, known); err != nil {
		return nil, err
	}
	c := &hubChange{h: h, db: db, old: old, target: target, release: func() {}, serve: func() {},
		idle: "Installed. Restart the hub the way you started it. In a container, do not use upgrade: rebuild the image with the new release, or the old binary comes back."}
	defer func() {
		if err != nil {
			c.Abort(context.Background())
			c.Close()
		}
	}()
	for _, u := range h.units(target) {
		switch {
		case u.invoker != nil:
			c.idle = fmt.Sprintf("Installed, not restarted and unverified: sudo cannot see %s's services. Run:\n  sudo -u %s XDG_RUNTIME_DIR=/run/user/%s systemctl --user restart devbox-hub.service", u.invoker.Name, u.invoker.Name, u.invoker.UID)
		case !h.active(u):
			if len(c.stopped) == 0 {
				c.idle = "The devbox-hub service is installed but not running; it starts on the new version next time."
			}
		case !u.user && !h.root:
			c.idle = "Installed, not restarted and unverified: the system service needs root. Run: sudo systemctl restart devbox-hub"
		default:
			if out, err := h.systemctl(u, "stop"); err != nil {
				return nil, fmt.Errorf("stop devbox-hub: %w: %s", err, strings.TrimSpace(string(out)))
			}
			c.stopped = append(c.stopped, u)
		}
	}
	if err = c.own(); err != nil {
		return nil, err
	}
	// Looked at only now: a starting hub may have just created it.
	info, statErr := os.Stat(db)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return nil, statErr
	}
	// Locked only now: the hub's own backups wait for this lock, and stopping it
	// waits for them.
	if statErr == nil {
		if err = c.lock(info); err != nil {
			return nil, err
		}
		if c.backup, err = backupDatabase(db, info, old.Version); err != nil {
			return nil, fmt.Errorf("back up the database before upgrading: %w", err)
		}
	}
	return c, nil
}

func (c *hubChange) lock(info os.FileInfo) (err error) {
	release, err := dataLock(filepath.Dir(c.db))
	if err != nil {
		return fmt.Errorf("lock the hub data directory: %w", err)
	}
	chownLike(filepath.Join(filepath.Dir(c.db), ".lock"), info)
	c.release = release
	return nil
}

// own takes the database: the exclusive serve lock, then SQLite's own word
// that nothing (such as a hub too old to take the lock) has it open.
func (c *hubChange) own() error {
	dir := filepath.Dir(c.db)
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	refuse := func(err error) error {
		hint := "stop whatever runs on it, then rerun"
		if c.idle != "" && len(c.stopped) == 0 {
			hint = "stop the hub, then rerun. " + c.idle
		}
		return fmt.Errorf("not touching the hub database: %w\nOptions: [1 recommended] %s; [2] rerun with sudo so the service can be stopped; [3] keep the current version", err, hint)
	}
	c.disown() // taking it twice would collide with ourselves
	release, err := serveLockExclusive(dir)
	if err != nil {
		return refuse(err)
	}
	c.serve = release
	info, err := os.Stat(c.db)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	chownLike(filepath.Join(dir, ".serve.lock"), info)
	if err := meta.Idle(c.db); err != nil {
		return refuse(err)
	}
	return nil
}

func (c *hubChange) disown() {
	c.serve()
	c.serve = func() {}
}

func (c *hubChange) unlock() {
	c.release()
	c.release = func() {}
}

func stamp() string { return time.Now().Format("20060102-150405.000000") }

func backupDatabase(db string, info os.FileInfo, version string) (string, error) {
	need := uint64(info.Size()) + 16<<20
	if wal, err := os.Stat(db + "-wal"); err == nil {
		need += uint64(wal.Size())
	}
	if free, ok := diskFree(filepath.Dir(db)); ok && free < need {
		return "", fmt.Errorf("not enough space in %s: need %d MiB, have %d MiB", filepath.Dir(db), need>>20, free>>20)
	}
	backup := db + ".pre-upgrade-" + version + "-" + stamp()
	if err := meta.CopyDatabase(db, backup); err != nil {
		return "", err
	}
	chownLike(backup, info)
	syncDir(filepath.Dir(db))
	return backup, nil
}

func syncDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

// restoreDatabase replaces the database with backup, keeping the replaced one
// (with its write-ahead log) under a new name. The hub must be stopped. A file
// is at db at every moment: the old one is linked aside, then atomically
// renamed over.
func restoreDatabase(db, backup string) (string, error) {
	info, err := os.Stat(db)
	if err != nil {
		return "", err
	}
	// Refuse a database in use. This also folds the log into the main file, so
	// that file alone is complete if the process dies below.
	if err := meta.Idle(db); err != nil {
		return "", fmt.Errorf("not replacing %s: %w", db, err)
	}
	tmp := db + ".restore-" + stamp()
	if err := copyFile(backup, tmp, info.Mode().Perm()); err != nil {
		return "", err
	}
	defer os.Remove(tmp)
	chownLike(tmp, info)
	aside := db + ".newer-" + stamp()
	if err := keep(db, aside); err != nil {
		return "", err
	}
	hasWAL := true
	if err := keep(db+"-wal", aside+"-wal"); errors.Is(err, fs.ErrNotExist) {
		hasWAL = false
	} else if err != nil {
		return "", err
	}
	// The old log must not meet the restored file.
	if err := os.Remove(db + "-shm"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.Remove(db + "-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	if err := os.Rename(tmp, db); err != nil {
		if hasWAL {
			err = errors.Join(err, keep(aside+"-wal", db+"-wal"))
		}
		return "", err
	}
	syncDir(filepath.Dir(db))
	return aside, nil
}

// keep gives src a second name, copying where hard links are not available.
func keep(src, dst string) error {
	if err := os.Link(src, dst); err == nil || errors.Is(err, fs.ErrNotExist) {
		return err
	}
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if err := copyFile(src, dst, 0o600); err != nil {
		return err
	}
	chownLike(dst, info)
	return nil
}

// copyFile writes a new, flushed copy. O_EXCL never follows a planted link.
func copyFile(src, dst string, mode os.FileMode) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if e := out.Chmod(mode); err == nil {
		err = e
	}
	if e := out.Sync(); err == nil {
		err = e
	}
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		_ = os.Remove(dst)
	}
	return err
}

func (c *hubChange) Start(ctx context.Context, want string) (string, error) {
	saved := "\nThere was no database at " + c.db + ", so no backup was made."
	if c.backup != "" {
		saved = "\nDatabase backup: " + c.backup
	}
	if len(c.stopped) == 0 {
		return c.idle + saved, nil
	}
	c.disown() // the hub takes the serve lock itself
	note := ""
	for _, u := range c.stopped {
		_, _ = c.h.systemctl(u, "reset-failed") // a crash loop may have hit the start limit
		if out, err := c.h.systemctl(u, "start"); err != nil {
			return "", fmt.Errorf("start devbox-hub: %w: %s", err, strings.TrimSpace(string(out)))
		}
		n, err := c.h.verify(ctx, u, want)
		if err != nil {
			return "", err
		}
		note = n
	}
	return note + saved, nil
}

// accepted refuses to go back over work the new hub has acknowledged.
func (c *hubChange) accepted() error {
	changed, err := meta.AcceptedChanges(c.backup, c.db)
	if err == nil && len(changed) == 0 {
		return nil
	}
	what := "has accepted changes since the upgrade (" + strings.Join(changed, ", ") + ")"
	if err != nil {
		what = "may have accepted changes that cannot be checked (" + err.Error() + ")"
	}
	ctl := "systemctl"
	if len(c.stopped) > 0 && c.stopped[0].user {
		ctl = "systemctl --user"
	}
	data := filepath.Dir(c.db)
	return fmt.Errorf("the new hub %s, so the database was not reverted and the new binary stays\nOptions: [1 recommended] keep it: read the logs (journalctl -u devbox-hub), fix the cause and run %s restart devbox-hub; [2] go back and lose those changes: %s stop devbox-hub, keep a copy of %s, then either `devbox-hub restore %s-backups --data %s-restored` or put %s in its place (delete -wal and -shm), and run devbox-hub upgrade --rollback; [3] change nothing and get help, keeping %s and %s", what, ctl, ctl, c.db, data, data, c.backup, c.db, c.backup)
}

// Revert runs after the new hub failed. It restores the database taken before
// the swap only if the new one migrated it and accepted nothing.
func (c *hubChange) Revert(context.Context) (string, error) {
	c.unlock()
	migrated := false
	if c.backup != "" {
		cur, err := meta.ReadSchemaVersion(c.db)
		migrated = err != nil || cur > c.old.Schema
	}
	if migrated {
		if err := c.accepted(); err != nil {
			return "", err // leave the hub as it is
		}
	}
	for _, u := range c.stopped {
		if out, err := c.h.systemctl(u, "stop"); err != nil {
			return "", fmt.Errorf("stop the new hub: %w: %s", err, strings.TrimSpace(string(out)))
		}
	}
	if err := c.own(); err != nil {
		return "", err
	}
	if !migrated {
		if c.backup == "" {
			return "", nil
		}
		return "The database was not migrated and is unchanged.", nil
	}
	if err := c.accepted(); err != nil { // anything that arrived while stopping
		c.disown()
		c.Abort(context.Background())
		return "", err
	}
	info, err := os.Stat(c.db)
	if err != nil {
		return "", err
	}
	if err := c.lock(info); err != nil {
		return "", err
	}
	aside, err := restoreDatabase(c.db, c.backup)
	if err != nil {
		return "", fmt.Errorf("restore %s over %s: %w", c.backup, c.db, err)
	}
	return fmt.Sprintf("The hub had accepted nothing, so the database was restored from %s. The migrated one is kept at %s.", c.backup, aside), nil
}

func (c *hubChange) Abort(context.Context) {
	c.disown()
	for _, u := range c.stopped {
		_, _ = c.h.systemctl(u, "start")
	}
}

func (c *hubChange) Close() {
	c.unlock()
	c.disown()
}

// probe returns the local endpoint that shows which version is serving, or "".
// A tailnet-only hub has none unless its local dashboard is on; that starts only
// after the tailnet join and listener succeeded.
func probe(u hubUnit) (url string, dashboard bool) {
	if v, ok := u.flag("--tailscale"); ok && v != "false" {
		if d, ok := u.flag("--dashboard"); !ok || d == "false" {
			return "", false
		}
		if t, ok := u.flag("--dashboard-token"); ok && t != "" {
			return "", false
		}
		// The same rule serve applies: with these flags loopback is not trusted.
		public, _ := u.flag("--dashboard-public-url")
		var hosts []string
		if v, ok := u.flag("--dashboard-host"); ok {
			hosts = []string{v}
		}
		trust, changed := u.flag("--dashboard-trust-loopback")
		if !dashboardLoopbackTrusted(hosts, public, changed, trust != "false") {
			return "", false
		}
		addr, ok := u.flag("--dashboard-addr")
		if !ok {
			addr = "127.0.0.1:8099"
		}
		if host, _, err := net.SplitHostPort(addr); err != nil || host != "" && host != "0.0.0.0" && host != "::" && !isLoopback(addr) {
			return "", false
		}
		return localURL(addr, "/api/state"), true
	}
	listen, ok := u.flag("--listen")
	if !ok {
		listen = ":8080"
	}
	return localURL(listen, "/healthz"), false
}

func localURL(listen, path string) string {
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
	return "http://" + net.JoinHostPort(host, port) + path
}

// probeClient asks a hub on this machine, so never through a proxy: a failed
// probe rolls back the binary and the database.
var probeClient = &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}

// mainPid is the process of a unit that is really running: not starting, not
// between restarts. 0 otherwise.
func (h *hubUpgrade) mainPid(u hubUnit) int {
	out, err := h.systemctl(u, "is-active")
	if err != nil || strings.TrimSpace(string(out)) != "active" {
		return 0
	}
	args := []string{"show", "-p", "MainPID", "--value", "devbox-hub.service"}
	if u.user {
		args = append([]string{"--user"}, args...)
	}
	out, err = h.run("systemctl", args...)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	return pid
}

// verify fails, and so rolls back, only when the unit is not really running,
// keeps restarting, or the hub's own endpoint answers wrongly. A steady process
// that cannot be asked is unverified: a false rollback would revert a live
// database. Only the latest process counts: one restart, then steady, is steady.
func (h *hubUpgrade) verify(ctx context.Context, u hubUnit, want string) (string, error) {
	url, dashboard := probe(u)
	// ask reports whether the hub judged itself (spoke) and as the wanted build.
	ask := func() (ok, spoke bool) {
		resp, err := probeClient.Get(url)
		if err != nil {
			return false, false
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			return false, false // refused entry says nothing about health
		}
		if !dashboard {
			return resp.StatusCode == http.StatusOK && strings.TrimSpace(string(b)) == "ok "+want, true
		}
		var state struct {
			Hub struct {
				Version string `json:"version"`
			} `json:"hub"`
		}
		// Anything else on that port may not be the hub at all.
		if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &state) != nil || state.Hub.Version == "" {
			return false, false
		}
		return state.Hub.Version == want, true
	}
	unverified := func(why string) string {
		return "Service devbox-hub restarted; health is unverified (" + why + "). Check it with devbox status on a box."
	}
	var last, confirmed int
	var since time.Time
	var spoke bool
	look := func() int {
		pid := h.mainPid(u)
		if pid != last {
			last, since, spoke = pid, time.Now(), false
		}
		return pid
	}
	deadline := time.Now().Add(h.wait)
	for {
		if pid := look(); pid != 0 {
			ok := false
			if url != "" {
				var said bool
				ok, said = ask()
				spoke = spoke || said // a process that answered wrongly stays wrong
			}
			if url == "" || ok {
				time.Sleep(h.settle)
				if look() == pid {
					switch {
					case url == "" && confirmed == pid: // still there on a second look
						return unverified("it serves only the tailnet and there is no local endpoint to ask"), nil
					case url == "":
						confirmed = pid
					default:
						ok, said := ask()
						if ok {
							return "Service devbox-hub restarted and healthy.", nil
						}
						spoke = spoke || said
					}
				}
			}
		}
		if time.Now().After(deadline) {
			// The latest process has been up for a good part of the wait and
			// nothing said it is wrong.
			if !spoke && last != 0 && time.Since(since) >= h.wait/3 {
				return unverified("no endpoint would say how it is"), nil
			}
			return "", errors.New("the hub did not become healthy after the restart")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}
