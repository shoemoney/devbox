package alert

import (
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const redacted = "<redacted>"

var (
	anyURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"<>]+`)
	// The hub's own routes. Any other URL path can itself be the secret.
	hubRoute = regexp.MustCompile(`^/(healthz|readyz|metrics|v1/(join|publish|have|blob/[0-9a-f]{64}|push|head|log|events|members|invite|invite/revoke|peers|peer-report|assignments|assignments/status|health))$`)
	// Token-in-path webhooks written without a scheme.
	webhookPath = regexp.MustCompile(`(?i)(hooks\.slack\.com/services/|/api/push/)[^\s"'<>]+`)
	// user:password@host written without a scheme, as proxy errors do.
	bareUserinfo  = regexp.MustCompile(`[^\s"'/@=]+:[^\s"'/@]+@`)
	authorization = regexp.MustCompile(`(?i)(authorization["']?\s*[:=]\s*["']?)(?:(?:bearer|basic|token)\s+)?[^\s,;"'<]+`)
	bearer        = regexp.MustCompile(`(?i)\b(bearer|basic)(\s+)[A-Za-z0-9._~+/=-]{8,}`)
	// name=value for secret-sounding names. A colon counts only where the name
	// cannot be ordinary prose: quoted, compound (api_key), password/secret, or
	// the bare word a header or config line would use.
	assignment = regexp.MustCompile(`(?i)([\w-]*(?:token|key|password|passwd|pwd|secret|signature|session|sessionid|cookie)\s*=\s*|` +
		`\b(?:token|key|apikey|api-key|session|cookie)\s*:\s*|` +
		`["'][\w-]*(?:token|key|password|passwd|pwd|secret|signature)["']\s*:\s*|` +
		`(?:[\w-]*[_-](?:token|key|secret)|[\w-]*(?:password|passwd|secret))\s*:\s*)` +
		`("[^"]*"|'[^']*'|[^\s&,;"'}]+)`)
	// Shapes that are credentials wherever they appear.
	knownToken = regexp.MustCompile(`\b(?:sk-|gh[pousr]_|github_pat_|xox[abposr]-|AKIA|tk_|eyJ)[A-Za-z0-9_.-]{8,}|\b[0-9a-fA-F]{32,}\b`)
	word       = regexp.MustCompile(`[A-Za-z0-9_+=-]{20,}`)
	// Absolute and home-relative paths, unix and Windows. A match runs to the
	// next quote or ": " so a path with spaces goes whole. URLs do not match:
	// their slashes follow a colon.
	localPath = regexp.MustCompile(`(^|[\s"'=(\[])((?:~|[A-Za-z]:)?[/\\](?:[^"'\n:]|:[^ \n"'])*)`)
)

// Scrub removes credentials and local paths from error text before it leaves a
// machine or reaches a webhook, erring towards removing too much. The daemon
// and the hub both run it: the hub does not trust what a client sends.
func Scrub(msg string) string {
	msg = anyURL.ReplaceAllStringFunc(msg, scrubURL)
	msg = webhookPath.ReplaceAllString(msg, "${1}"+redacted)
	msg = bareUserinfo.ReplaceAllString(msg, redacted+"@")
	msg = authorization.ReplaceAllString(msg, "${1}"+redacted)
	msg = bearer.ReplaceAllString(msg, "${1}${2}"+redacted)
	msg = assignment.ReplaceAllString(msg, "${1}"+redacted)
	msg = knownToken.ReplaceAllString(msg, redacted)
	msg = word.ReplaceAllStringFunc(msg, func(s string) string {
		if looksRandom(s) {
			return redacted
		}
		return s
	})
	return localPath.ReplaceAllString(msg, "${1}<path>")
}

// scrubURL keeps scheme and host, and the path only when it is a hub route.
func scrubURL(match string) string {
	s := strings.TrimRight(match, ".,:;)'") // the sentence's, not the URL's
	tail := match[len(s):]
	u, err := url.Parse(s)
	if err != nil || strings.EqualFold(u.Scheme, "file") || u.Opaque != "" {
		return "<url>" + tail
	}
	out := u.Scheme + "://" + u.Host
	if u.Path == "/" || hubRoute.MatchString(u.Path) {
		out += u.Path
	}
	return out + tail
}

// looksRandom tells a generated secret from a file name: letters and digits
// that keep alternating. Separators are ignored, so dates and counters in names
// do not count as alternation.
func looksRandom(s string) bool {
	changes, last := 0, 0
	for _, r := range s {
		kind := 0
		switch {
		case unicode.IsLetter(r):
			kind = 1
		case unicode.IsDigit(r):
			kind = 2
		default:
			continue
		}
		if last != 0 && kind != last {
			changes++
		}
		last = kind
	}
	return changes >= 4
}
