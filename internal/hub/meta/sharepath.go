package meta

import (
	"fmt"
	"strings"
)

// UserError is a plain-language message that is safe to show to a dashboard user.
// Anything that is not a UserError (database failures and the like) must never
// reach a response body.
type UserError string

func (e UserError) Error() string { return string(e) }

var systemDirs = []string{
	"/etc", "/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/boot", "/dev", "/proc", "/sys",
	"/var", "/run", "/system", "/library", "/private", "/applications", "/root/.ssh",
}
var winSystemDirs = []string{"windows", "program files", "program files (x86)", "programdata", "$recycle.bin", "system volume information"}
var sensitiveDirs = map[string]bool{".ssh": true, ".gnupg": true, ".aws": true, ".kube": true, ".config": true, ".docker": true}

// CheckSharePath refuses folders that must never be synced from a remote
// assignment: dot-folders under a home directory (~/.ssh, ~/.config/autostart),
// home itself, filesystem roots and system directories. An empty path is fine
// (the box picks its default managed folder).
func CheckSharePath(path string) error {
	if path == "" {
		return nil
	}
	refuse := func(why string) error {
		return UserError(fmt.Sprintf("Path %q is %s, so it cannot be set up from the dashboard. Options: (1) leave the path empty to use the default folder ~/devbox/<share> (recommended); (2) choose a normal folder such as ~/devbox/<name>; (3) mount that folder on the box itself with the devbox command line.", path, why))
	}
	p := strings.ReplaceAll(path, "\\", "/")
	parts := []string{}
	for _, c := range strings.Split(p, "/") {
		if c != "" && c != "." {
			parts = append(parts, c)
		}
	}
	for _, c := range parts {
		if c == ".." {
			return refuse("not a clean path (it contains ..)")
		}
		if sensitiveDirs[strings.ToLower(c)] {
			return refuse("a credentials or settings folder")
		}
	}
	var rest []string // components below the home directory, when home is known
	home := false
	switch {
	case len(parts) == 0:
		return refuse("a filesystem root")
	case parts[0] == "~":
		home, rest = true, parts[1:]
		if len(rest) == 0 {
			return refuse("your whole home folder")
		}
	case strings.HasPrefix(p, "/"):
		low := strings.ToLower(p)
		for _, d := range systemDirs {
			if low == d || strings.HasPrefix(low, d+"/") {
				return refuse("a system folder")
			}
		}
		if (strings.EqualFold(parts[0], "home") || strings.EqualFold(parts[0], "users")) && len(parts) == 1 {
			return refuse("the folder holding every home directory")
		}
		switch {
		case (strings.EqualFold(parts[0], "home") || strings.EqualFold(parts[0], "users")) && len(parts) >= 2:
			home, rest = true, parts[2:]
		case parts[0] == "root":
			home, rest = true, parts[1:]
		}
		if home && len(rest) == 0 {
			return refuse("a whole home folder")
		}
	case len(parts[0]) == 2 && parts[0][1] == ':':
		low := strings.ToLower(strings.Join(parts[1:], "/"))
		if len(parts) == 1 {
			return refuse("a drive root")
		}
		for _, d := range winSystemDirs {
			if low == d || strings.HasPrefix(low, d+"/") {
				return refuse("a system folder")
			}
		}
		if strings.EqualFold(parts[1], "users") && len(parts) == 2 {
			return refuse("the folder holding every home directory")
		}
		if strings.EqualFold(parts[1], "users") && len(parts) >= 3 {
			home, rest = true, parts[3:]
			if len(rest) == 0 {
				return refuse("a whole home folder")
			}
		}
	}
	if home && len(rest) > 0 && (strings.HasPrefix(rest[0], ".") || strings.EqualFold(rest[0], "appdata") || strings.EqualFold(rest[0], "library") || strings.EqualFold(rest[0], "bin")) {
		return refuse("a hidden, settings or programs folder in a home directory")
	}
	return nil
}

// CheckDestination is the extra rule for where a box writes an assigned share:
// under ~/devbox, which every box accepts. A box only accepts other folders when
// its owner opted in locally, which the hub cannot see, so the dashboard asks for
// an explicit acknowledgement. Publish sources are not destinations.
func CheckDestination(path string) error {
	if path == "" {
		return nil
	}
	p := strings.ReplaceAll(path, "\\", "/")
	if p == "~/devbox" || strings.HasPrefix(p, "~/devbox/") {
		return nil
	}
	return UserError(fmt.Sprintf("Path %q is outside ~/devbox, and a box refuses assigned folders there unless its owner turned on allow_any_path in its devbox config. Options: (1) use ~/devbox/<name> or leave the path empty (recommended); (2) enable allow_any_path on that box, then retry with \"allow_outside\": true; (3) mount the folder on the box itself with the devbox command line.", path))
}
