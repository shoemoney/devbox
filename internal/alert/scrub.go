package alert

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	anyURL = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^\s"<>]+`)
	// user:password@host written without a scheme, as proxy errors do.
	bareUserinfo = regexp.MustCompile(`[^\s"'/@=]+:[^\s"'/@]+@`)
	// Absolute and home-relative paths, unix and Windows. A match runs to the
	// next quote or ": " so a path with spaces goes whole. URLs do not match:
	// their slashes follow a colon.
	localPath = regexp.MustCompile(`(^|[\s"'=(\[])((?:~|[A-Za-z]:)?[/\\](?:[^"'\n:]|:[^ \n"'])*)`)
)

// Scrub removes credentials, URL queries and local paths from error text before
// it leaves a machine or reaches a webhook. The daemon and the hub both run it:
// the hub does not trust what a client sends.
func Scrub(msg string) string {
	msg = anyURL.ReplaceAllStringFunc(msg, func(match string) string {
		s := strings.TrimRight(match, ".,:;)'") // the sentence's, not the URL's
		tail := match[len(s):]
		u, err := url.Parse(s)
		if err != nil || strings.EqualFold(u.Scheme, "file") {
			return "<url>" + tail
		}
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return u.String() + tail
	})
	msg = bareUserinfo.ReplaceAllString(msg, "<redacted>@")
	return localPath.ReplaceAllString(msg, "${1}<path>")
}
