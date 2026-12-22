package syncer

// A restore or deploy saves the bytes it is about to replace in its staging
// folder and turns them into conflict copies at the end. Killed in between, the
// folder is all that holds them: the next run under the lock places them.

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/shoemoney/devbox/internal/secret"
)

const savedIndex = "saved.json"

type savedFile struct {
	Path string `json:"path"`
	File string `json:"file"`
}

func indexEdits(staging string, edits map[string][]edit) error {
	var out []savedFile
	for p, versions := range edits {
		for _, v := range versions {
			out = append(out, savedFile{p, filepath.Base(v.file)})
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return err
	}
	return atomicWrite(filepath.Join(staging, savedIndex), b, 0o600)
}

// recoverStaging places what killed runs left behind. The caller holds the
// mount lock, so no staging folder is in use.
func recoverStaging(root, host string, now int64, guard *secret.Guard) error {
	entries, err := os.ReadDir(filepath.Join(root, ".devbox"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "staging-") {
			continue
		}
		dir := filepath.Join(root, ".devbox", entry.Name())
		var saved []savedFile
		if b, err := os.ReadFile(filepath.Join(dir, savedIndex)); err == nil {
			if err := json.Unmarshal(b, &saved); err != nil {
				return err
			}
		} else if !os.IsNotExist(err) {
			return err
		}
		for _, s := range saved {
			file := filepath.Join(dir, filepath.Base(s.File))
			dst, err := safeJoin(root, s.Path)
			if _, serr := os.Lstat(file); serr != nil || err != nil {
				continue // already placed
			}
			if sameFileBytes(file, dst) {
				continue // never replaced
			}
			if _, err := copyAside(root, s.Path, file, host, now, guard); err != nil {
				return err
			}
		}
		if err := os.RemoveAll(dir); err != nil {
			return err
		}
	}
	return nil
}

// sameFileBytes compares by hash: either file may be larger than memory.
func sameFileBytes(a, b string) bool {
	if info, err := os.Lstat(b); err != nil || !info.Mode().IsRegular() {
		return false
	}
	x, errX := hashFile(a)
	y, errY := hashFile(b)
	return errX == nil && errY == nil && x == y
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	sum := sha256.New()
	if _, err := io.Copy(sum, f); err != nil {
		return "", err
	}
	return string(sum.Sum(nil)), nil
}
