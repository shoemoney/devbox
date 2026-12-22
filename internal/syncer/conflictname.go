package syncer

import "regexp"

// IsConflictName reports a name devbox itself gives a conflict copy (see
// freeConflictName): <stem>.conflict-<host>-<time>[-n]<ext>. With host "" it
// may come from any box, and the time must then be a nanosecond stamp.
func IsConflictName(name, host string) bool {
	who, when := `.+`, `\d{16,}`
	if host != "" {
		who, when = regexp.QuoteMeta(host), `\d+`
	}
	return regexp.MustCompile(`\.conflict-` + who + `-` + when + `(-\d+)?(\.[^.]*)?(\.devboxlink)?$`).MatchString(name)
}
