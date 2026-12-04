package main

import (
	"crypto/sha256"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/spf13/cobra"
)

var deviceNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._ -]{0,62}$`)

func validateDeviceName(name string) error {
	if !deviceNamePattern.MatchString(name) || strings.TrimSpace(name) != name {
		return fmt.Errorf("device name must be 1–63 ASCII letters, digits, spaces, dots, underscores or hyphens, starting with a letter or digit")
	}
	return nil
}

// Service names are scoped to the enrolled config, so isolated homes and demos
// cannot overwrite an existing installation's background service.
func serviceName(dir string) string { return fmt.Sprintf("devbox-%x", sha256.Sum256([]byte(dir)))[:19] }
func servicePS(s string) string {
	return "'" + strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛").Replace(s) + "'"
}
func serviceXML(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

// systemd performs specifier and environment expansion even inside quotes.
func serviceSystemd(s string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`, "\n", `\n`, "\r", `\r`, "\t", `\t`).Replace(s) + `"`
}

// Windows command-line parsing doubles backslashes before a quote or the end
// of a quoted argument (including a drive root such as C:\\).
func serviceWindowsArg(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	slashes := 0
	for _, c := range s {
		if c == '\\' {
			slashes++
			continue
		}
		if c == '"' {
			b.WriteString(strings.Repeat(`\`, slashes*2+1))
		} else {
			b.WriteString(strings.Repeat(`\`, slashes))
		}
		slashes = 0
		b.WriteRune(c)
	}
	b.WriteString(strings.Repeat(`\`, slashes*2))
	b.WriteByte('"')
	return b.String()
}

type servicePlan struct {
	path, content string
	commands      [][]string
}

func planService(platform, home, dir, exe, username, uid string, install bool) (servicePlan, error) {
	name := serviceName(dir)
	xdg := filepath.Dir(dir)
	var p servicePlan
	switch platform {
	case "linux":
		p.path = filepath.Join(xdg, "systemd", "user", name+".service")
		p.content = "[Unit]\nDescription=devbox sync daemon\nAfter=network-online.target\n\n[Service]\nExecStart=" + serviceSystemd(exe) + " service run " + serviceSystemd(xdg) + "\nRestart=always\nRestartSec=3\nRestartPreventExitStatus=75\n\n[Install]\nWantedBy=default.target\n"
		if install {
			p.commands = [][]string{{"loginctl", "--no-ask-password", "enable-linger", username}, {"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "--now", p.path}, {"systemctl", "--user", "restart", name + ".service"}}
		} else {
			p.commands = [][]string{{"systemctl", "--user", "disable", "--now", name + ".service"}}
		}
	case "darwin":
		label := "ai.shoemoney." + name
		p.path = filepath.Join(home, "Library", "LaunchAgents", label+".plist")
		p.content = `<?xml version="1.0" encoding="UTF-8"?><plist version="1.0"><dict><key>Label</key><string>` + label + `</string><key>ProgramArguments</key><array><string>` + serviceXML(exe) + `</string><string>service</string><string>run</string><string>` + serviceXML(xdg) + `</string></array><key>RunAtLoad</key><true/><key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict><key>ThrottleInterval</key><integer>5</integer></dict></plist>`
		domain := "gui/" + uid
		if install {
			p.commands = [][]string{{"launchctl", "bootstrap", domain, p.path}}
		} else {
			p.commands = [][]string{{"launchctl", "bootout", domain + "/" + label}}
		}
	case "windows":
		// Task Scheduler owns the executable/argument parsing. The config argument
		// is Windows command-line quoted; PowerShell then receives only literals.
		args := "service run " + serviceWindowsArg(xdg)
		script := `$ErrorActionPreference='Stop'; Stop-ScheduledTask -TaskName ` + servicePS(name) + `; Unregister-ScheduledTask -TaskName ` + servicePS(name) + ` -Confirm:$false -ErrorAction Stop`
		if install {
			script = `$ErrorActionPreference='Stop'; $a=New-ScheduledTaskAction -Execute ` + servicePS(exe) + ` -Argument ` + servicePS(args) + `; $u=[Security.Principal.WindowsIdentity]::GetCurrent().Name; $t=New-ScheduledTaskTrigger -AtLogOn -User $u; $p=New-ScheduledTaskPrincipal -UserId $u -LogonType Interactive -RunLevel Limited; $s=New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; Stop-ScheduledTask -TaskName ` + servicePS(name) + ` -ErrorAction SilentlyContinue; Register-ScheduledTask -TaskName ` + servicePS(name) + ` -Action $a -Trigger $t -Principal $p -Settings $s -Force | Out-Null; Start-ScheduledTask -TaskName ` + servicePS(name)
		}
		p.commands = [][]string{{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script}}
	default:
		return p, fmt.Errorf("background service unsupported on %s; run devbox start in a supervised session", platform)
	}
	return p, nil
}

// legacyService describes the unit/agent/task that install.sh and install.ps1
// created before per-config services existed. It runs `devbox start` on the same
// config dir, so leaving it next to devbox-<hash> makes the second one crash-loop
// on the pidfile. Install retires it; uninstall leaves it alone.
func planLegacyService(platform, home, dir, uid string) servicePlan {
	var p servicePlan
	switch platform {
	case "linux":
		p.path = filepath.Join(filepath.Dir(dir), "systemd", "user", "devbox.service")
		p.commands = [][]string{{"systemctl", "--user", "disable", "--now", "devbox.service"}}
	case "darwin":
		label := "ai.shoemoney.devbox"
		p.path = filepath.Join(home, "Library", "LaunchAgents", label+".plist")
		p.commands = [][]string{{"launchctl", "bootout", "gui/" + uid + "/" + label}}
	case "windows":
		p.commands = [][]string{{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", `if (Get-ScheduledTask -TaskName 'devbox' -ErrorAction SilentlyContinue) { Stop-ScheduledTask -TaskName 'devbox' -ErrorAction SilentlyContinue; Unregister-ScheduledTask -TaskName 'devbox' -Confirm:$false -ErrorAction SilentlyContinue }`}}
	}
	return p
}

// planKick restarts the per-config service after the legacy one released the pidfile.
func planKick(platform, dir, uid string) [][]string {
	name := serviceName(dir)
	switch platform {
	case "linux":
		return [][]string{{"systemctl", "--user", "restart", name + ".service"}}
	case "darwin":
		return [][]string{{"launchctl", "kickstart", "-k", "gui/" + uid + "/ai.shoemoney." + name}}
	case "windows":
		return [][]string{{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Start-ScheduledTask -TaskName " + servicePS(name)}}
	}
	return nil
}

// retireLegacyService removes the old single-name service, best effort: it is
// only acted on when its file exists (linux/macOS) and failures never block install.
// The legacy services ran `devbox start` on the default config dir, so they only
// conflict with a service for that same dir.
func legacyApplies(platform, home, dir string) bool {
	def := filepath.Join(home, ".config", "devbox")
	if platform == "windows" {
		if b, err := os.UserConfigDir(); err == nil {
			def = filepath.Join(b, "devbox")
		}
	}
	return filepath.Clean(dir) == filepath.Clean(def)
}

func retireLegacyService(p servicePlan) bool {
	if p.path != "" {
		if _, err := os.Stat(p.path); err != nil {
			return false
		}
	}
	for _, args := range p.commands {
		_ = exec.Command(args[0], args[1:]...).Run()
	}
	if p.path != "" {
		_ = os.Remove(p.path)
	}
	return true
}

var noManagerPattern = regexp.MustCompile(`(?i)failed to connect to bus|not been booted with systemd|system has not been booted|XDG_RUNTIME_DIR|no medium found|executable file not found|no such file or directory|connection refused|could not find domain|bootstrap failed.*(input/output|domain does not support)`)

// noUserManager reports whether this session has no user service manager to
// install into (containers, WSL1, `sudo` root shells, bare SSH on a minimal box).
func noUserManager(platform string, lookPath func(string) (string, error), getenv func(string) string) bool {
	if platform != "linux" {
		return false
	}
	if _, err := lookPath("systemctl"); err != nil {
		return true
	}
	return getenv("XDG_RUNTIME_DIR") == ""
}

func noUserManagerError(detail string) error {
	msg := "no user service manager is available in this session"
	if d := strings.TrimSpace(detail); d != "" {
		msg += " (" + d + ")"
	}
	return fmt.Errorf("%s\nOptions: [1 recommended] devbox start (run the sync in this session now); [2] log in with a desktop or systemd user session and retry devbox service install; [3] exit without a background service", msg)
}

func serviceCmd() *cobra.Command {
	root := &cobra.Command{Use: "service", Short: "install or remove the current user's background sync service"}
	for _, action := range []string{"install", "uninstall"} {
		install := action == "install"
		root.AddCommand(&cobra.Command{Use: action, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) (result error) {
			defer func() {
				if result != nil && !strings.Contains(result.Error(), "Options:") {
					result = fmt.Errorf("%w\nOptions: [1 recommended] inspect the error and retry devbox service %s; [2] run devbox start in a foreground session; [3] exit without starting sync", result, cmd.Name())
				}
			}()
			dir, err := config.Dir()
			if err != nil {
				return err
			}
			dir, err = filepath.Abs(dir)
			if err != nil {
				return err
			}
			if install {
				cfg, e := config.LoadDaemon(dir)
				if e != nil {
					return e
				}
				// No mounts is fine: shares assigned from the dashboard arrive later.
				if cfg.Hub == "" || cfg.Bearer == "" {
					return fmt.Errorf("join first: devbox join <hub> <token>; then retry devbox service install")
				}
			}
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			exe, err := os.Executable()
			if err != nil {
				return err
			}
			u, err := user.Current()
			if err != nil {
				return err
			}
			p, err := planService(runtime.GOOS, home, dir, exe, u.Username, u.Uid, install)
			if err != nil {
				return err
			}
			if install && noUserManager(runtime.GOOS, exec.LookPath, os.Getenv) {
				return noUserManagerError("systemctl or XDG_RUNTIME_DIR missing")
			}
			if install && p.path != "" {
				if err = os.MkdirAll(filepath.Dir(p.path), 0700); err != nil {
					return err
				}
				if err = os.WriteFile(p.path, []byte(p.content), 0600); err != nil {
					return err
				}
			}
			if install && runtime.GOOS == "darwin" {
				target := "gui/" + u.Uid + "/ai.shoemoney." + serviceName(dir)
				if exec.Command("launchctl", "print", target).Run() == nil {
					if b, e := exec.Command("launchctl", "bootout", target).CombinedOutput(); e != nil {
						return fmt.Errorf("reload LaunchAgent: %w: %s; retry devbox service install or exit", e, b)
					}
				}
			}
			for _, args := range p.commands {
				c := exec.Command(args[0], args[1:]...)
				b, e := c.CombinedOutput()
				if e != nil {
					if install && noManagerPattern.Match(b) {
						return noUserManagerError(strings.TrimSpace(string(b)))
					}
					return fmt.Errorf("%s: %w: %s\nOptions: [1 recommended] fix the user service/session and retry devbox service %s; [2] run devbox start in the foreground; [3] exit and inspect with devbox doctor", args[0], e, b, cmd.Name())
				}
			}
			if install && legacyApplies(runtime.GOOS, home, dir) {
				// Only now that the new service is up: never leave a box with none.
				if retireLegacyService(planLegacyService(runtime.GOOS, home, dir, u.Uid)) {
					// The new service may have bounced off the old one's pidfile.
					for _, args := range planKick(runtime.GOOS, dir, u.Uid) {
						_ = exec.Command(args[0], args[1:]...).Run()
					}
				}
			}
			if !install && p.path != "" {
				if err = os.Remove(p.path); err != nil && !os.IsNotExist(err) {
					return err
				}
				if runtime.GOOS == "linux" {
					if b, e := exec.Command("systemctl", "--user", "daemon-reload").CombinedOutput(); e != nil {
						return fmt.Errorf("reload: %w: %s", e, b)
					}
				}
			}
			if install {
				fmt.Fprintf(cmd.OutOrStdout(), "Service install complete (%s). Options: [1 recommended] devbox status; [2] devbox service uninstall; [3] close this terminal.\n", serviceName(dir))
			} else {
				fmt.Fprintln(cmd.OutOrStdout(), "Service removed. Options: [1 recommended] close this terminal; [2] devbox service install; [3] devbox status.")
			}
			return nil
		}})
	}
	root.AddCommand(&cobra.Command{Use: "run <config-parent>", Hidden: true, Args: cobra.ExactArgs(1), RunE: func(cmd *cobra.Command, args []string) error {
		if !filepath.IsAbs(args[0]) {
			return fmt.Errorf("service config parent must be absolute")
		}
		if err := os.Setenv("XDG_CONFIG_HOME", args[0]); err != nil {
			return err
		}
		dir, err := config.Dir()
		if err != nil {
			return err
		}
		if _, running := runningPid(dir); running {
			// Another daemon owns this config. Exit 75 so the unit (which lists it in
			// RestartPreventExitStatus) stays down instead of crash-looping.
			fmt.Fprintln(cmd.ErrOrStderr(), "devbox is already running for this config; not starting a second copy")
			if runtime.GOOS == "darwin" {
				os.Exit(0) // launchd KeepAlive/SuccessfulExit=false: a clean exit stays down
			}
			os.Exit(75)
		}
		return startCmd().RunE(cmd, nil)
	}})
	return root
}
