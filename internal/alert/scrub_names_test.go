package alert

import (
	"strings"
	"testing"
)

func TestScrubSecretSoundingNames(t *testing.T) {
	const s = "correcthorsebatterystaple"
	for _, name := range []string{"passphrase", "PassPhrase", "passcode", "credential", "credentials", "db_credentials", "creds",
		"auth", "x-auth", "authentication", "pwd", "private key", "private_key", "privatekey", "access-key", "secret key",
		"client_secret_value", "session_id", "sig"} {
		for _, sep := range []string{"=", " = ", ": "} {
			in := "failed with " + name + sep + s + " here"
			want := "failed with " + name + sep + "<redacted> here"
			if got := Scrub(in); got != want || Scrub(got) != got {
				t.Errorf("%q -> %q, want %q", in, got, want)
			}
		}
	}
	// Filesystem errors about files with such names stay readable.
	for _, in := range []string{
		"open <mount>/credentials: permission denied",
		"open <mount>/.aws/auth: no such file or directory",
		"open credentials: permission denied",
		"read private_key: is a directory",
		`remove C:<path>\passphrase: Access is denied.`,
		"open <mount>/session: file name too long",
		"devbox: missing bearer token (status 401)",
		"monkey: banana",
	} {
		if got := Scrub(in); got != in {
			t.Errorf("%q -> %q, want it unchanged", in, got)
		}
	}
	if got := Scrub(`{"passphrase": "` + s + ` two"}`); strings.Contains(got, s) || strings.Contains(got, "two") {
		t.Error(got)
	}
}
