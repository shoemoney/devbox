//go:build !windows

package upgrade

import (
	"context"
	"fmt"
	"testing"
)

// The gate holds for a named version too, whatever --yes and --json say.
func TestGateRefusesBeforeInstalling(t *testing.T) {
	h := newHarness(t, "v2.7.0")
	h.app.Gate = &Gate{Flag: "anyway", Refuse: func(_ context.Context, _, v string) error { return fmt.Errorf("no %s\nOptions: keep", v) }}
	r := &release{version: "v2.6.3", binary: fake("v2.6.3"), sums: "auto"}
	url := r.start(t)
	for _, extra := range []string{"--yes", "--json"} {
		if out, err := h.run("", "--version", "v2.6.3", "--release-url", url, "--yes", extra); err == nil {
			t.Fatal(out)
		}
		h.holds(t, h.target, "v2.7.0")
	}
	if out, err := h.run("", "--version", "v2.6.3", "--release-url", url, "--yes", "--anyway"); err != nil {
		t.Fatal(err, out)
	}
	h.holds(t, h.target, "v2.6.3")
}
