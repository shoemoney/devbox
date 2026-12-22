package manifest

import (
	"os"
	"path/filepath"
	"testing"
)

// The hash cache of a mount is released also when its folder is already gone.
func TestForgetMissingRoot(t *testing.T) {
	real := filepath.Join(t.TempDir(), "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Build(real, nil, nil); err != nil {
		t.Fatal(err)
	}
	key, err := RealRoot(real)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(real); err != nil {
		t.Fatal(err)
	}
	Forget(real)
	caches.Lock()
	defer caches.Unlock()
	if caches.roots[key] != nil {
		t.Error("the cache of a removed folder was kept")
	}
}
