package syncer

// An apply fetches everything it will write before it removes anything, and
// keeps the bytes it is about to replace on disk, not in memory. Both live in
// a staging folder inside the mount's .devbox, on the same filesystem.

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/transport"
)

func newStaging(root string) (string, error) {
	dir := filepath.Join(root, ".devbox")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return os.MkdirTemp(dir, "staging-*")
}

// stageEntries downloads and verifies the entries into dir.
func stageEntries(c *transport.Client, dir string, entries []manifest.Entry) (map[string]string, error) {
	staged := map[string]string{}
	for i, e := range entries {
		dst := filepath.Join(dir, fmt.Sprint("new-", i))
		mode := os.FileMode(e.Mode)
		if mode == 0 {
			mode = 0o644
		}
		err := atomicWriteStream(dst, mode, func(w io.Writer) error {
			_, err := streamEntry(c, e, w)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("fetching %q: %w", e.Path, err)
		}
		staged[e.Path] = dst
	}
	return staged, nil
}

// moveFile renames src onto dst, copying if a mount point is in between.
func moveFile(src, dst string, mode os.FileMode) error {
	err := os.Rename(src, dst)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	if _, err := copyFile(src, dst, mode); err != nil {
		return err
	}
	return os.Remove(src)
}

// copyFile streams src to dst and returns the content's hash.
func copyFile(src, dst string, mode os.FileMode) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	sum := sha256.New()
	err = atomicWriteStream(dst, mode, func(w io.Writer) error {
		_, err := io.Copy(io.MultiWriter(w, sum), in)
		return err
	})
	return hex.EncodeToString(sum.Sum(nil)), err
}
