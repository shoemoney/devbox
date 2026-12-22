package syncer

// A deploy marks its mount so that a daemon which has not yet read the new
// config neither pushes the older files nor pulls over them. The mark holds the
// deployed snapshot: a re-mount syncs from it, whatever the daemon saved since.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/shoemoney/devbox/internal/chunk"
)

func pinPath(root, share, subpath string) string {
	return filepath.Join(root, ".devbox", "pinned-"+chunk.Hash([]byte(share+"\x00"+subpath)))
}

func pinned(root, share, subpath string) (string, bool) {
	b, err := os.ReadFile(pinPath(root, share, subpath))
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(b)), true
}

// Unpin lets a deployed mount sync again and returns the snapshot it holds.
func Unpin(root, share, subpath string) (snapshot string, ok bool) {
	snapshot, ok = pinned(root, share, subpath)
	if ok {
		_ = os.Remove(pinPath(root, share, subpath))
	}
	return snapshot, ok
}
