package main

import (
	"fmt"
	"html"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// otherConfigs finds the config directories of the other installed services
// that run exe: replacing the binary changes their daemon too. unreadable names
// the services that run it with a configuration that cannot be told.
// An error means the services could not be listed at all, which is not the same
// as there being none.
func (s clientService) otherConfigs(exe, own string) (dirs, unreadable []string, _ error) {
	units, err := s.installedUnits()
	if err != nil {
		return nil, nil, fmt.Errorf("could not list the installed services: %w", err)
	}
	for name, unit := range units {
		if !unitRuns(unit, exe, s.goos) {
			continue
		}
		dir, ok := unitConfig(unit, s.goos)
		if !ok && name == "devbox" { // install.sh and install.ps1: `devbox start`, default config
			dir, ok = filepath.Join(s.home, ".config", "devbox"), true
			if s.goos == "windows" {
				if base, err := os.UserConfigDir(); err == nil {
					dir = filepath.Join(base, "devbox")
				}
			}
		}
		switch {
		case !ok:
			unreadable = append(unreadable, name)
		case filepath.Clean(dir) != filepath.Clean(own) && !slices.Contains(dirs, dir):
			dirs = append(dirs, dir)
		}
	}
	slices.Sort(dirs)
	slices.Sort(unreadable)
	return dirs, unreadable, nil
}

// installedUnits reads every devbox unit, agent or task of this user, by name.
// Only what does not exist is skipped.
func (s clientService) installedUnits() (map[string]string, error) {
	units := map[string]string{}
	read := func(folder, prefix, suffix, trim string) error {
		entries, err := os.ReadDir(folder)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, suffix) {
				continue
			}
			b, err := os.ReadFile(filepath.Join(folder, name))
			if os.IsNotExist(err) {
				continue // a link to a unit that is gone
			}
			if err != nil {
				return err
			}
			units[strings.TrimPrefix(strings.TrimSuffix(name, suffix), trim)] = string(b)
		}
		return nil
	}
	switch s.goos {
	case "linux":
		// `systemctl --user enable` links a unit kept elsewhere into here.
		for _, config := range []string{filepath.Join(s.home, ".config"), filepath.Dir(s.dir)} {
			if err := read(filepath.Join(config, "systemd", "user"), "devbox", ".service", ""); err != nil {
				return nil, err
			}
		}
	case "darwin":
		if err := read(filepath.Join(s.home, "Library", "LaunchAgents"), "ai.shoemoney.devbox", ".plist", "ai.shoemoney."); err != nil {
			return nil, err
		}
	case "windows":
		out, err := s.powershell("Get-ScheduledTask -TaskName 'devbox*' -ErrorAction Stop | ForEach-Object { $_.TaskName + \"`t\" + $_.Actions.Execute + \"`t\" + $_.Actions.Arguments }")
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(string(out), "\n") {
			if f := strings.Split(strings.TrimRight(line, "\r"), "\t"); len(f) == 3 {
				units[f[0]] = f[1] + "\n" + f[2]
			}
		}
	}
	return units, nil
}

var (
	systemdRun = regexp.MustCompile(`(?m)^ExecStart=.* service run "((?:\\.|[^"\\])*)"\s*$`)
	plistRun   = regexp.MustCompile(`<string>service</string><string>run</string><string>([^<]*)</string>`)
	windowsRun = regexp.MustCompile(`service run "([^"]*)"`)
)

// unitConfig reads the config directory from a unit this program wrote (see
// planService).
func unitConfig(unit, goos string) (string, bool) {
	re := map[string]*regexp.Regexp{"linux": systemdRun, "darwin": plistRun, "windows": windowsRun}[goos]
	if re == nil {
		return "", false
	}
	m := re.FindStringSubmatch(unit)
	if m == nil {
		return "", false
	}
	xdg := m[1]
	switch goos {
	case "linux":
		xdg = strings.NewReplacer(`\\`, `\`, `\"`, `"`, `%%`, `%`, `$$`, `$`).Replace(xdg)
	case "darwin":
		xdg = html.UnescapeString(xdg)
	}
	return filepath.Join(xdg, "devbox"), true
}
