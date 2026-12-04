package dashboard

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// A single syntax error in the embedded page blanks the whole dashboard, so
// parse every inline script with node when it is available.
func TestInlineScriptsParse(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	page, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?s)<script(?:\s[^>]*)?>(.*?)</script>`)
	for i, m := range re.FindAllSubmatch(page, -1) {
		f := filepath.Join(t.TempDir(), "s.js")
		if err := os.WriteFile(f, m[1], 0o600); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(node, "--check", f).CombinedOutput(); err != nil {
			t.Fatalf("inline script %d does not parse:\n%s", i, out)
		}
	}
}
