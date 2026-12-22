package upgrade

import (
	"cmp"
	"regexp"
	"strconv"
)

var (
	versionRE  = regexp.MustCompile(`^v?(\d{1,9})\.(\d{1,9})\.(\d{1,9})(?:-([0-9A-Za-z.+_-]+))?$`)
	describeRE = regexp.MustCompile(`^(?:(\d{1,9})-g[0-9a-f]+(?:-dirty)?|dirty)$`)
)

type semver struct {
	core   [3]int
	suffix string
	// phase orders builds sharing a core: pre-release < release < commits after it.
	phase, commits int
}

func parseVersion(s string) (semver, bool) {
	m := versionRE.FindStringSubmatch(s)
	if m == nil {
		return semver{}, false
	}
	v := semver{suffix: m[4], phase: 1}
	for i := range v.core {
		v.core[i], _ = strconv.Atoi(m[i+1])
	}
	if d := describeRE.FindStringSubmatch(v.suffix); d != nil {
		v.phase = 2
		v.commits, _ = strconv.Atoi(d[1])
	} else if v.suffix != "" {
		v.phase = 0
	}
	return v, true
}

// Compare orders two versions; ok is false when either is not a version.
func Compare(a, b string) (int, bool) {
	x, okA := parseVersion(a)
	y, okB := parseVersion(b)
	if !okA || !okB {
		return 0, false
	}
	for i := range x.core {
		if c := cmp.Compare(x.core[i], y.core[i]); c != 0 {
			return c, true
		}
	}
	return cmp.Or(cmp.Compare(x.phase, y.phase), cmp.Compare(x.commits, y.commits), cmp.Compare(x.suffix, y.suffix)), true
}

// IsDevelopment reports a build that cannot be placed among releases: not a
// version at all, or one with a suffix that is not "commits after a tag".
func IsDevelopment(s string) bool {
	v, ok := parseVersion(s)
	return !ok || v.phase == 0
}

// IsRelease reports whether s is a plain vMAJOR.MINOR.PATCH.
func IsRelease(s string) bool {
	v, ok := parseVersion(s)
	return ok && v.suffix == ""
}

// Outdated reports whether current is a release older than latest. Development
// builds are never outdated.
func Outdated(current, latest string) bool {
	c, ok := Compare(current, latest)
	return ok && c < 0 && IsRelease(current)
}
