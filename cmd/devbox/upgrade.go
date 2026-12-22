package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/control"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/internal/upgrade"
)

func init() { transport.Version = version } // the hub shows what each box runs

func upgradeCmd() *cobra.Command {
	return upgrade.Command(upgrade.App{Program: "devbox", Current: version, Restart: func(ctx context.Context, target, _ string) (string, error) {
		s, err := hostService()
		if err != nil {
			return "Installed. Restart the daemon yourself: devbox stop, then devbox start (" + err.Error() + ")", nil
		}
		return s.restart(ctx, target)
	}})
}

// clientService is what restarting the background daemon needs from the host.
type clientService struct {
	goos, home, dir, uid string
	run                  func(name string, args ...string) ([]byte, error)
	daemonPid            func() int  // 0 when no daemon runs
	answers              func() bool // the control socket replies
	wait, settle         time.Duration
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
		run: func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).CombinedOutput() },
		daemonPid: func() int {
			pid, _ := runningPid(dir)
			return pid
		},
		answers: func() bool {
			_, err := control.DialState(dir)
			return err == nil
		},
		wait: 30 * time.Second, settle: 3 * time.Second,
	}, nil
}

type installedService struct {
	name    string
	restart [][]string
}

// find returns the installed, running service that starts exe. reason says why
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
			_, err = s.run("systemctl", "--user", "is-active", name+".service")
			active = err == nil
			restart = [][]string{{"systemctl", "--user", "restart", name + ".service"}}
		case "darwin":
			label := "ai.shoemoney." + name
			b, err := os.ReadFile(filepath.Join(s.home, "Library", "LaunchAgents", label+".plist"))
			if err != nil {
				continue
			}
			unit = string(b)
			out, err := s.run("launchctl", "print", "gui/"+s.uid+"/"+label)
			active = err == nil && strings.Contains(string(out), "state = running")
			restart = [][]string{{"launchctl", "kickstart", "-k", "gui/" + s.uid + "/" + label}}
		case "windows":
			out, err := s.powershell(`$t=Get-ScheduledTask -TaskName ` + servicePS(name) + ` -ErrorAction Stop; $t.State; $t.Actions.Execute`)
			if err != nil {
				continue
			}
			unit = string(out)
			active = strings.HasPrefix(strings.TrimSpace(unit), "Running")
			restart = [][]string{{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Stop-ScheduledTask -TaskName " + servicePS(name) + "; Start-ScheduledTask -TaskName " + servicePS(name)}}
		default:
			continue
		}
		switch {
		case !unitRuns(unit, exe):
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
func unitRuns(unit, exe string) bool {
	for _, field := range strings.FieldsFunc(unit, func(r rune) bool { return r == '\n' || r == '\r' || r == '"' || r == '<' || r == '>' || r == '=' }) {
		for _, p := range []string{field, strings.TrimSuffix(field, " start")} {
			p = strings.NewReplacer(`%%`, `%`, `$$`, `$`, `&amp;`, `&`, `&#39;`, `'`, `\\`, `\`).Replace(strings.TrimSpace(p))
			if p == exe || runtime.GOOS == "windows" && strings.EqualFold(p, exe) {
				return true
			}
			if resolved, err := filepath.EvalSymlinks(p); err == nil && filepath.IsAbs(p) && resolved == exe {
				return true
			}
		}
	}
	return false
}

// restart restarts the daemon's service and waits for the new process to answer.
func (s clientService) restart(ctx context.Context, exe string) (string, error) {
	svc, reason := s.find(exe)
	if svc.name == "" {
		if s.daemonPid() > 0 {
			reason += " A daemon is running now and still uses the old version."
		}
		return reason, nil
	}
	old := s.daemonPid()
	for _, c := range svc.restart {
		if out, err := s.run(c[0], c[1:]...); err != nil {
			return "", fmt.Errorf("restart %s: %w: %s", svc.name, err, strings.TrimSpace(string(out)))
		}
	}
	healthy := func() (int, bool) {
		if s.goos == "windows" { // no control socket or pid probe there: ask the task
			out, err := s.powershell(`(Get-ScheduledTask -TaskName ` + servicePS(svc.name) + `).State`)
			return 0, err == nil && strings.TrimSpace(string(out)) == "Running"
		}
		pid := s.daemonPid()
		return pid, pid > 0 && pid != old && s.answers()
	}
	deadline := time.Now().Add(s.wait)
	for {
		pid, ok := healthy()
		if ok {
			// A crash loop can answer once; require the same process to stay up.
			time.Sleep(s.settle)
			if again, still := healthy(); still && again == pid {
				return fmt.Sprintf("Service %s restarted and answering.", svc.name), nil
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
