package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/control"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/internal/upgrade"
)

func init() {
	transport.Version = version // the hub shows what each box runs
	control.Version = version   // upgrade checks the daemon runs what it installed
}

func upgradeCmd() *cobra.Command { return upgrade.Command(clientApp(hostService)) }

func clientApp(host func() (clientService, error)) upgrade.App {
	return upgrade.App{Program: "devbox", Current: version, Caution: linksCaution, Gate: linksGate(host),
		Begin: func(_ context.Context, target string, old upgrade.Previous) (upgrade.Change, error) {
			s, err := host()
			if err != nil {
				return &clientChange{reason: "Installed. Restart the daemon yourself: devbox stop, then devbox start (" + err.Error() + ")"}, nil
			}
			// Find the service now: after a failed start it no longer looks alive.
			c := &clientChange{s: s, target: target, old: old.Version}
			switch {
			case s.sudo != nil:
				c.reason = s.underSudo()
			default:
				c.svc, c.reason = s.find(target)
			}
			return c, nil
		}}
}

// predatesLinks reports a release without symlink sync. Its daemon reads a
// synced link as a deleted file.
func predatesLinks(v string) bool {
	c, ok := upgrade.Compare(v, "v2.7.0")
	return ok && c < 0
}

const discardLinks = "discard-links-everywhere"

// linksGate refuses such a release until every mount this binary serves is
// prepared, checked against the hub as it is now.
func linksGate(host func() (clientService, error)) *upgrade.Gate {
	return &upgrade.Gate{Flag: discardLinks,
		Usage: "install a release without symlink sync on unprepared mounts: synced links are DELETED from every box",
		Refuse: func(ctx context.Context, target, to string) error {
			if !predatesLinks(to) {
				return nil
			}
			own, err := config.Dir()
			if err != nil {
				return err
			}
			dirs := []string{own}
			var left []string
			var others, unreadable []string
			s, err := host()
			if err == nil {
				others, unreadable, err = s.otherConfigs(target, own)
			}
			if err != nil {
				left = append(left, "other configurations of this binary cannot be ruled out: "+err.Error())
			}
			dirs = append(dirs, others...)
			for _, name := range unreadable {
				left = append(left, "service "+name+" runs this binary and its configuration cannot be read")
			}
			for _, dir := range dirs {
				bad, err := unpreparedMounts(ctx, dir)
				if err != nil {
					bad = []string{"could not check " + dir + ": " + err.Error()}
				}
				if dir != own {
					for i := range bad {
						bad[i] += " (prepare with XDG_CONFIG_HOME=" + shellArg(filepath.Dir(dir)) + ")"
					}
				}
				left = append(left, bad...)
			}
			if len(left) == 0 {
				return nil
			}
			return fmt.Errorf("%s predates symlink sync: its next sync would delete synced links from every box; nothing was changed\n"+
				"Not prepared:\n  %s\n"+
				"Options: [1 recommended] devbox stop, then devbox links prepare-downgrade, then run this again; [2] keep the current version; [3] add --%s (the links are deleted from every box)",
				to, strings.Join(left, "\n  "), discardLinks)
		}}
}

// linksCaution warns about a downgrade below the first release that syncs symlinks.
func linksCaution(to string) string {
	if !predatesLinks(to) {
		return ""
	}
	return "⚠️  " + to + " predates symlink sync. Run `devbox links prepare-downgrade` first, or links may be damaged."
}

type clientChange struct {
	s      clientService
	target string
	svc    installedService
	reason string
	old    string // the version being replaced
	ran    bool   // a daemon with symlink sync was started
}

func (c *clientChange) Start(ctx context.Context, want string) (string, error) {
	if c.svc.name == "" {
		if c.s.sudo == nil && c.s.daemonPid != nil && c.s.daemonPid() > 0 {
			return c.reason + " A daemon is running now and still uses the old version.", nil
		}
		return c.reason, nil
	}
	if !predatesLinks(want) {
		c.ran = true
	}
	return c.s.restartService(ctx, c.svc, c.target, want)
}

// Revert runs after the new daemon failed, before the old binary goes back. If
// that one predates symlink sync and a newer daemon ran, stop the service and
// prepare the mounts, so the old daemon finds stubs and not links. When that
// cannot be done, the error keeps the new binary installed: the service may
// start on its own, and the old release must not be what it finds.
func (c *clientChange) Revert(ctx context.Context) (string, error) {
	if !c.ran || !predatesLinks(c.old) || c.svc.name == "" {
		return "", nil
	}
	err := c.s.stopService(&c.svc)
	if err == nil {
		err = c.s.prepareForOldDaemon(ctx, c.target)
	}
	if err != nil {
		return "", fmt.Errorf("the new release stays installed, because %s would delete your links from every box: %w\n"+
			"Run, in this order: devbox stop, devbox links prepare-downgrade, devbox upgrade --rollback. Or start this release again: devbox start", c.old, err)
	}
	return "The new daemon was stopped and every mount prepared for the old release.", nil
}

// stopService stops svc and waits for its daemon to exit.
func (s clientService) stopService(svc *installedService) error {
	var stop []string
	switch s.goos {
	case "linux":
		stop = []string{"systemctl", "--user", "stop", svc.name + ".service"}
	case "darwin":
		label := "ai.shoemoney." + svc.name
		stop = []string{"launchctl", "bootout", "gui/" + s.uid + "/" + label}
		// Unloaded now, so starting it again loads it first.
		svc.restart = append([][]string{{"launchctl", "bootstrap", "gui/" + s.uid, filepath.Join(s.home, "Library", "LaunchAgents", label+".plist")}}, svc.restart...)
	default:
		stop = []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `Stop-ScheduledTask -TaskName ` + servicePS(svc.name)}
	}
	if out, err := s.run(stop[0], stop[1:]...); err != nil {
		return fmt.Errorf("could not stop %s: %w: %s", svc.name, err, strings.TrimSpace(string(out)))
	}
	for deadline := time.Now().Add(s.wait); s.goos != "windows" && s.daemonPid() > 0; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			return errors.New("the daemon did not exit after stopping " + svc.name)
		}
	}
	return nil
}

// prepareForOldDaemon prepares this configuration's mounts and requires those
// of every other configuration the binary serves to be prepared already.
func (s clientService) prepareForOldDaemon(ctx context.Context, exe string) error {
	dir, err := config.Dir()
	if err != nil {
		return err
	}
	others, unreadable, err := s.otherConfigs(exe, dir)
	if err != nil {
		return err
	}
	if len(unreadable) > 0 {
		return fmt.Errorf("cannot read the configuration of %s", strings.Join(unreadable, ", "))
	}
	for _, other := range others {
		if left, err := unpreparedMounts(ctx, other); err != nil || len(left) > 0 {
			return fmt.Errorf("another configuration this binary serves is not prepared: XDG_CONFIG_HOME=%s (%s) %v",
				shellArg(filepath.Dir(other)), strings.Join(left, ", "), err)
		}
	}
	all, err := prepareMounts(ctx, dir, false)
	if err != nil {
		return err
	}
	for _, m := range all {
		if why := m.problem(); why != "" {
			return fmt.Errorf("%s: %s", m.Local, why)
		}
	}
	return nil
}
func (*clientChange) Abort(context.Context) {}
func (*clientChange) Close()                {}

// clientService is what restarting the background daemon needs from the host.
type clientService struct {
	goos, home, dir, uid string
	run                  func(name string, args ...string) ([]byte, error)
	daemonPid            func() int                       // 0 when no daemon runs
	answers              func() (version string, ok bool) // the control socket replies
	wait, settle         time.Duration
	sudo                 *upgrade.Invoker
}

func hostService() (clientService, error) {
	dir, err := config.Dir()
	if err != nil {
		return clientService{}, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return clientService{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return clientService{}, err
	}
	u, err := user.Current()
	if err != nil {
		return clientService{}, err
	}
	return clientService{
		goos: runtime.GOOS, home: home, dir: dir, uid: u.Uid,
		run: upgrade.RunBounded,
		daemonPid: func() int {
			pid, _ := runningPid(dir)
			return pid
		},
		answers: func() (string, bool) {
			st, err := control.DialState(dir)
			return st.Version, err == nil
		},
		wait: 30 * time.Second, settle: 3 * time.Second,
		sudo: upgrade.SudoInvoker(),
	}, nil
}

type installedService struct {
	name    string
	restart [][]string
}

// find returns the installed service that is running or crash-looping and that starts exe. reason says why
// there is none.
func (s clientService) find(exe string) (found installedService, reason string) {
	names := []string{serviceName(s.dir)}
	if legacyApplies(s.goos, s.home, s.dir) {
		names = append(names, "devbox") // what install.sh and install.ps1 create
	}
	reason = "No background service is installed. Restart a running daemon with devbox stop, then devbox start."
	for _, name := range names {
		var unit string
		var active bool
		var restart [][]string
		switch s.goos {
		case "linux":
			b, err := os.ReadFile(filepath.Join(filepath.Dir(s.dir), "systemd", "user", name+".service"))
			if err != nil {
				continue
			}
			unit = string(b)
			out, err := s.run("systemctl", "--user", "is-active", name+".service")
			state := strings.TrimSpace(string(out))
			active = err == nil || state == "activating" || state == "reloading" || state == "failed"
			restart = [][]string{{"systemctl", "--user", "restart", name + ".service"}}
		case "darwin":
			label := "ai.shoemoney." + name
			b, err := os.ReadFile(filepath.Join(s.home, "Library", "LaunchAgents", label+".plist"))
			if err != nil {
				continue
			}
			unit = string(b)
			out, err := s.run("launchctl", "print", "gui/"+s.uid+"/"+label)
			active = err == nil && (strings.Contains(string(out), "state = running") || strings.Contains(string(out), "state = spawn scheduled"))
			restart = [][]string{{"launchctl", "kickstart", "-k", "gui/" + s.uid + "/" + label}}
		case "windows":
			out, err := s.powershell(`$t=Get-ScheduledTask -TaskName ` + servicePS(name) + ` -ErrorAction Stop; $t.State; "result=$((Get-ScheduledTaskInfo -TaskName ` + servicePS(name) + `).LastTaskResult)"; $t.Actions.Execute`)
			if err != nil {
				continue
			}
			unit = string(out)
			state := strings.TrimSpace(unit)
			active = strings.HasPrefix(state, "Running") || !strings.HasPrefix(state, "Disabled") && crashedTask(unit)
			restart = [][]string{{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsRestart(name)}}
		default:
			continue
		}
		switch {
		case !unitRuns(unit, exe, s.goos):
			reason = fmt.Sprintf("The service %s starts a different binary, so it was not restarted. Run devbox service install to point it at %s.", name, exe)
		case !active:
			reason = fmt.Sprintf("The service %s is installed but not running; it starts on the new version next time.", name)
		default:
			return installedService{name, restart}, ""
		}
	}
	return installedService{}, reason
}

func (s clientService) powershell(script string) ([]byte, error) {
	return s.run("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script)
}

// unitRuns reports whether a unit, plist or task starts exe, directly or
// through a symlink.
func unitRuns(unit, exe, goos string) bool {
	// "=" is legal in a path, so only the key itself is cut off.
	for _, field := range strings.FieldsFunc(unit, func(r rune) bool { return r == '\n' || r == '\r' || r == '"' || r == '<' || r == '>' }) {
		if k, v, ok := strings.Cut(field, "="); ok && strings.TrimSpace(k) == "ExecStart" {
			field = strings.TrimLeft(strings.TrimSpace(v), "-@:+!")
		}
		for _, p := range []string{field, strings.TrimSuffix(field, " start")} {
			p = strings.NewReplacer(`%%`, `%`, `$$`, `$`, `&amp;`, `&`, `&#39;`, `'`, `\\`, `\`).Replace(strings.TrimSpace(p))
			if p == exe || goos == "windows" && strings.EqualFold(p, exe) {
				return true
			}
			if resolved, err := filepath.EvalSymlinks(p); err == nil && filepath.IsAbs(p) && resolved == exe {
				return true
			}
		}
	}
	return false
}

// crashedTask reports a task waiting to be retried after failing: its last
// result is neither success, running, never run nor stopped by the user.
func crashedTask(info string) bool {
	_, rest, ok := strings.Cut(info, "result=")
	if !ok {
		return false
	}
	line, _, _ := strings.Cut(rest, "\n")
	switch strings.TrimSpace(line) {
	case "", "0", "267009", "267011", "267014":
		return false
	}
	return true
}

// windowsRestart waits for the task to stop before starting it: Stop returns at
// once, and Task Scheduler drops a start while the old instance still runs.
func windowsRestart(name string) string {
	n := servicePS(name)
	return `$ErrorActionPreference='Stop'; Stop-ScheduledTask -TaskName ` + n +
		`; $until=(Get-Date).AddSeconds(30); while ((Get-ScheduledTask -TaskName ` + n + `).State -eq 'Running') { if ((Get-Date) -gt $until) { throw 'the task did not stop' }; Start-Sleep -Milliseconds 250 }` +
		`; Start-ScheduledTask -TaskName ` + n
}

// windowsProcesses lists other processes running a binary named like exe.
func (s clientService) windowsProcesses(exe string) (map[int]bool, bool) {
	base := exe[strings.LastIndexAny(exe, `\/`)+1:]
	if n := len(base) - 4; n > 0 && strings.EqualFold(base[n:], ".exe") {
		base = base[:n]
	}
	out, err := s.powershell(fmt.Sprintf(`Get-Process -Name %s -ErrorAction SilentlyContinue | Where-Object { $_.Id -ne %d } | ForEach-Object { $_.Id }; exit 0`, servicePS(base), os.Getpid()))
	if err != nil {
		return nil, false
	}
	pids := map[int]bool{}
	for _, f := range strings.Fields(string(out)) {
		if pid, err := strconv.Atoi(f); err == nil {
			pids[pid] = true
		}
	}
	return pids, true
}

// underSudo names the commands for the person behind sudo, whose session and
// services this process cannot see.
func (s clientService) underSudo() string {
	u := s.sudo
	dir := filepath.Join(u.Home, ".config", "devbox")
	var cmds []string
	for _, name := range []string{serviceName(dir), "devbox"} {
		switch s.goos {
		case "linux":
			if _, err := os.Stat(filepath.Join(u.Home, ".config", "systemd", "user", name+".service")); err == nil {
				cmds = append(cmds, fmt.Sprintf("sudo -u %s XDG_RUNTIME_DIR=/run/user/%s systemctl --user restart %s.service", u.Name, u.UID, name))
			}
		case "darwin":
			if _, err := os.Stat(filepath.Join(u.Home, "Library", "LaunchAgents", "ai.shoemoney."+name+".plist")); err == nil {
				cmds = append(cmds, fmt.Sprintf("sudo -u %s launchctl kickstart -k gui/%s/ai.shoemoney.%s", u.Name, u.UID, name))
			}
		}
	}
	if len(cmds) == 0 {
		cmds = []string{fmt.Sprintf("sudo -u %s devbox stop, then start it again as %s", u.Name, u.Name)}
	}
	return fmt.Sprintf("Installed, not restarted and unverified: sudo cannot see %s's session. Run:\n  %s", u.Name, strings.Join(cmds, "\n  "))
}

// restartService restarts svc, whatever state it is in now, and waits for the
// new process to answer.
func (s clientService) restartService(ctx context.Context, svc installedService, exe, want string) (string, error) {
	if s.goos == "linux" { // a crash loop may have hit the start limit
		_, _ = s.run("systemctl", "--user", "reset-failed", svc.name+".service")
	}
	old := s.daemonPid()
	var before map[int]bool
	listed := false
	if s.goos == "windows" {
		before, listed = s.windowsProcesses(exe)
	}
	for _, c := range svc.restart {
		if out, err := s.run(c[0], c[1:]...); err != nil {
			return "", fmt.Errorf("restart %s: %w: %s", svc.name, err, strings.TrimSpace(string(out)))
		}
	}
	running := "" // what the daemon says it is
	unverified := func(why string) string {
		return fmt.Sprintf("Service %s restarted; health is unverified (%s). Check with devbox status.", svc.name, why)
	}
	healthy := func() (int, bool) {
		if s.goos == "windows" { // no control socket there: a running task with a new process
			out, err := s.powershell(`(Get-ScheduledTask -TaskName ` + servicePS(svc.name) + `).State`)
			if err != nil || strings.TrimSpace(string(out)) != "Running" {
				return 0, false
			}
			if !listed {
				return 0, true
			}
			now, ok := s.windowsProcesses(exe)
			newest := 0
			for pid := range now {
				if !before[pid] {
					newest = max(newest, pid)
				}
			}
			return newest, ok && newest > 0
		}
		pid := s.daemonPid()
		if pid <= 0 || pid == old {
			return pid, false
		}
		v, ok := s.answers()
		running = v
		return pid, ok
	}
	deadline := time.Now().Add(s.wait)
	for {
		pid, ok := healthy()
		if ok {
			// A crash loop can answer once; require the same process to stay up.
			time.Sleep(s.settle)
			if again, still := healthy(); still && again == pid {
				switch {
				case s.goos == "windows" && !listed:
					return unverified("processes cannot be listed"), nil
				case s.goos == "windows":
					return unverified("Windows has no control socket to ask which build runs"), nil
				case running == "":
					return unverified("the daemon does not say which build it runs"), nil
				case running != want:
					return unverified("the daemon answers as " + running + ", not " + want + "; does the service start another binary?"), nil
				}
				return fmt.Sprintf("Service %s restarted and answering as %s.", svc.name, running), nil
			}
		}
		if time.Now().After(deadline) {
			return "", errors.New("the daemon did not answer after restarting " + svc.name)
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// updateCheckTimeout keeps doctor quick when the release host is slow.
var updateCheckTimeout = 2 * time.Second

// checkUpdate adds doctor's update line. It never fails doctor and says nothing
// when it cannot tell (development build, offline, release without VERSION).
func checkUpdate(ctx context.Context, dir string, check func(ok, warn bool, name, detail string)) {
	if s, err := config.LoadSettings(dir); err != nil || s.Update.DisableCheck || !upgrade.IsRelease(version) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, updateCheckTimeout)
	defer cancel()
	latest, ok, err := upgrade.NewSource(upgrade.ReleaseURL(""), "devbox").Version(ctx)
	if err != nil || !ok {
		return
	}
	if upgrade.Outdated(version, latest) {
		check(false, true, "update", latest+" is available — run: devbox upgrade (opt out: [update] disable_check = true in config.toml)")
		return
	}
	check(true, false, "update", version+" is current")
}
