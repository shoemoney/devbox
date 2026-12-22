//go:build !windows

package upgrade

import (
	"os"
	"strings"
	"testing"
)

// Item 6: a run of the .previous binary puts a missing target back.
func TestRollbackRecoversMissingTarget(t *testing.T) {
	h := newHarness(t, "v1.0.0")
	if err := os.Rename(h.target, PreviousPath(h.target)); err != nil {
		t.Fatal(err)
	}
	h.app.Target = PreviousPath(h.target) // what the running binary reports
	out, err := h.run("", "--rollback", "--yes")
	if err != nil {
		t.Fatal(out, err)
	}
	h.holds(t, h.target, "v1.0.0")
}

// Item 7: no set-id bits, and nothing is executable before its checksum passed.
func TestDownloadModes(t *testing.T) {
	h := newHarness(t, "v1.0.0")
	os.Chmod(h.target, 0o750|os.ModeSetuid|os.ModeSetgid)
	path, _, err := fill(h.target, "linux", strings.NewReader("unverified"))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(path)
	os.Remove(path)
	if st.Mode().Perm()&0o111 != 0 {
		t.Fatal("executable before verification:", st.Mode())
	}
	url := (&release{version: "v2.0.0", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	if out, err := h.run("", "--yes", "--release-url", url); err != nil {
		t.Fatal(out, err)
	}
	st, _ = os.Stat(h.target)
	if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || st.Mode().Perm() != 0o750 {
		t.Fatal(st.Mode())
	}
}

// Item 8: VERSION must agree with the binary for an explicit --version too.
func TestVersionAssetCheckedWithExplicitVersion(t *testing.T) {
	url := (&release{version: "v2.0.1", binary: fake("v2.0.0"), sums: "auto"}).start(t)
	h := newHarness(t, "v1.0.0")
	if _, err := h.run("", "--yes", "--version", "v2.0.0", "--release-url", url); err == nil {
		t.Fatal("installed although the release contradicts itself")
	}
	h.holds(t, h.target, "v1.0.0")
}

// Item 9.
func TestCheckMessage(t *testing.T) {
	url := (&release{binary: fake("v2.0.0"), sums: "auto"}).start(t)
	out, err := newHarness(t, "v1.0.0").run("", "--check", "--release-url", url)
	if err != nil || !strings.Contains(out, "does not state its version") || !strings.Contains(out, "devbox upgrade (downloads, verifies the checksum and asks before running it)") {
		t.Fatal(out, err)
	}
}

// kimi: a failed swap must not lose the record of what .previous holds.
func TestFailedSwapKeepsPreviousRecord(t *testing.T) {
	h := newHarness(t, "v2.0.0")
	if err := Install("linux", h.target, h.target+".absent", Previous{Version: "v2.0.0", Schema: 10}); err == nil {
		t.Fatal("expected a failure")
	}
	p, err := ReadPrevious(h.target) // .previous now holds the installed binary
	if err != nil || p.Version != "v2.0.0" || p.Schema != 10 {
		t.Fatal(p, err)
	}
}
