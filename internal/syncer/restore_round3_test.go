package syncer

import (
	"testing"

	"github.com/shoemoney/devbox/internal/secret"
)

// B guards a path A syncs, never pulled A's copy (so holds no withheld mark),
// and restores a snapshot from before the file existed. A's file must survive.
func TestRestoreBeforeAGuardedFileExistedKeepsIt(t *testing.T) {
	for _, only := range []string{"a.txt", ""} {
		h := newLinkHub(t)
		alice, bob := h.box("alice"), h.box("bob")
		blocking, err := secret.New([]string{"private.cfg"})
		if err != nil {
			t.Fatal(err)
		}
		alice.write("a.txt", "a-v1\n")
		alice.sync()
		v1 := alice.base
		bob.syncWith(blocking)
		alice.write("a.txt", "a-v2\n")
		alice.write("private.cfg", "alice-private\n")
		alice.sync()
		bob.write("private.cfg", "bob-private\n")

		if _, err := bob.tryRestore(v1, only, blocking); err != nil {
			t.Fatal(err)
		}
		if got := h.files()["private.cfg"]; got != "alice-private\n" {
			t.Errorf("only=%q: head after restore = %q", only, got)
		}
		for i := 0; i < 2; i++ {
			bob.syncWith(blocking)
			alice.sync()
		}
		if got := h.files()["private.cfg"]; got != "alice-private\n" {
			t.Errorf("only=%q: head after syncs = %q", only, got)
		}
		if a, b := tree(t, alice.root)["private.cfg"], tree(t, bob.root)["private.cfg"]; a != "alice-private\n" || b != "bob-private\n" {
			t.Errorf("only=%q: alice = %q, bob = %q", only, a, b)
		}
	}
}
