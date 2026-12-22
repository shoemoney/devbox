package alert

import (
	"strings"
	"testing"
)

func TestScrubCredentials(t *testing.T) {
	const s = "SECRETTOKENXYZ"
	for in, want := range map[string]string{
		"post https://hooks.slack.com/services/T000/B000/" + s + ": EOF": "post https://hooks.slack.com: EOF",
		"get https://kuma.example/api/push/" + s:                         "get https://kuma.example",
		"see hooks.slack.com/services/T000/B000/" + s:                    "see hooks.slack.com/services/<redacted>",
		"Authorization: Bearer " + s:                                     "Authorization: <redacted>",
		`header "Authorization":"Basic ` + s + `" rejected`:              `header "Authorization":"<redacted>" rejected`,
		"sent Bearer " + s + " and failed":                               "sent Bearer <redacted> and failed",
		"token=" + s + " refused":                                        "token=<redacted> refused",
		"api_key=" + s + "&x=1":                                          "api_key=<redacted>&x=1",
		"PASSWORD='" + s + " two'":                                       "PASSWORD=<redacted>",
		"password: " + s:                                                 "password: <redacted>",
		`{"client_secret":"` + s + `"}`:                                  `{"client_secret":<redacted>}`,
		"x-auth-token: " + s:                                             "x-auth-token: <redacted>",
		"bad value ghp_" + s:                                             "bad value <redacted>",
		"bad value 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b":             "bad value <redacted>",
		"bad value aB3xK9mQ2pL7vR4tY8wZ1nC5":                             "bad value <redacted>",

		// Ordinary errors stay readable, the hub's own API included.
		`Get "http://hub.example:8080/v1/head?share=a": EOF`:               `Get "http://hub.example:8080/v1/head": EOF`,
		"open <mount>/MyReport2024FinalVersion.docx: access denied":        "open <mount>/MyReport2024FinalVersion.docx: access denied",
		"open <mount>/IMG_20240101_123456789.jpg: file too large":          "open <mount>/IMG_20240101_123456789.jpg: file too large",
		"rename <mount>/report-2024-01-01-v2.txt: no space left on device": "rename <mount>/report-2024-01-01-v2.txt: no space left on device",
		"devbox: missing bearer token (status 401)":                        "devbox: missing bearer token (status 401)",
		"devbox: invalid or expired join token (status 401)":               "devbox: invalid or expired join token (status 401)",
		"devbox: stale parent (status 409)":                                "devbox: stale parent (status 409)",
	} {
		got := Scrub(in)
		if got != want {
			t.Errorf("%q -> %q, want %q", in, got, want)
		}
		if again := Scrub(got); again != got {
			t.Errorf("second pass changed %q to %q", got, again)
		}
		if strings.Contains(got, s) {
			t.Errorf("%q still holds the secret", got)
		}
	}
}
