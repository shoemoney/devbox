package upgrade

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsSwapRenamesAside(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "devbox.exe")
	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	read := func(p string) string { b, _ := os.ReadFile(p); return string(b) }
	write(target, "one")
	for _, next := range []string{"two", "three"} {
		staged := filepath.Join(dir, "staged.exe")
		write(staged, next)
		if err := Install("windows", target, staged, Previous{Version: "v1.0.0"}); err != nil {
			t.Fatal(err)
		}
	}
	if read(target) != "three" || read(PreviousPath(target)) != "two" {
		t.Fatal(read(target), read(PreviousPath(target)))
	}
	// A failed second rename puts the running binary back.
	if err := Install("windows", target, filepath.Join(dir, "absent"), Previous{}); err == nil || read(target) != "three" {
		t.Fatal(err, read(target))
	}
}

func TestNamesAndURLs(t *testing.T) {
	for _, tc := range []struct{ goos, goarch, want string }{{"linux", "arm", "devbox-hub_linux_arm"}, {"windows", "amd64", "devbox-hub_windows_amd64.exe"}} {
		if got := (Source{Program: "devbox-hub", GOOS: tc.goos, GOARCH: tc.goarch}).Asset(); got != tc.want {
			t.Errorf("Asset = %s", got)
		}
	}
	if got := VersionURL("https://x/releases/download/latest", "v1.2.3"); got != "https://x/releases/download/v1.2.3" {
		t.Error(got)
	}
	if got := VersionURL("https://x/mirror", "v1.2.3"); got != "https://x/mirror" {
		t.Error(got)
	}
}

func TestVersions(t *testing.T) {
	order := []string{"0.0.0-dev", "v1.9.0", "v1.10.0-rc1", "v1.10.0", "v1.10.0-2-gabc123", "v1.10.0-11-gabc123-dirty", "v2.0.0"}
	for i := 1; i < len(order); i++ {
		if c, ok := Compare(order[i-1], order[i]); !ok || c >= 0 {
			t.Errorf("%s should sort before %s (%d %v)", order[i-1], order[i], c, ok)
		}
	}
	for _, tc := range []struct {
		client, hub string
		want        bool
	}{
		{"v2.6.3", "v2.7.0", true},
		{"v2.7.0", "v2.7.0", false},
		{"v2.8.0", "v2.7.0", false},
		{"0.0.0-dev", "v2.7.0", false},
		{"v2.6.3-1-gabc", "v2.7.0", false},
		{"v2.6.3", "0.0.0-dev", false},
		{"", "v2.7.0", false},
		{"v2.6.3", "nonsense", false},
	} {
		if got := Outdated(tc.client, tc.hub); got != tc.want {
			t.Errorf("Outdated(%q,%q) = %v", tc.client, tc.hub, got)
		}
	}
}
