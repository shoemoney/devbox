package syncer

// A deploy marks its mount so that a daemon which has not yet read the new
// config neither pushes the older files nor pulls over them. The mark holds the
// deployed snapshot: a re-mount syncs from it, whatever the daemon saved since.

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/shoemoney/devbox/internal/chunk"
)

func pinPath(root, share, subpath string) string {
	return filepath.Join(root, ".devbox", "pinned-"+chunk.Hash([]byte(share+"\x00"+subpath)))
}

// pinned reads the mark. Only a missing one means "not deployed": an
// unreadable mark must stop a sync, not let it run over the deployment.
func pinned(root, share, subpath string) (string, bool, error) {
	b, err := os.ReadFile(pinPath(root, share, subpath))
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("reading the deploy mark: %w", err)
	}
	return strings.TrimSpace(string(b)), true, nil
}

// CheckPin reads a mount's deploy mark, to fail before anything is removed.
func CheckPin(root, share, subpath string) error {
	_, _, err := pinned(root, share, subpath)
	return err
}

// Unpin lets a deployed mount sync again and returns the snapshot it holds.
func Unpin(root, share, subpath string) (snapshot string, ok bool, err error) {
	snapshot, ok, err = pinned(root, share, subpath)
	if err != nil || !ok {
		return "", false, err
	}
	if err := os.Remove(pinPath(root, share, subpath)); err != nil && !os.IsNotExist(err) {
		return "", false, fmt.Errorf("the deploy mark could not be removed, so the mount stays pinned: %w", err)
	}
	return snapshot, true, nil
}
