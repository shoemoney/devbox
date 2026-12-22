package syncer

// An undoLog reverses an apply that fails partway. A half-applied tree would
// otherwise sync as the user's own edits and deletions, on top of the hub.

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"

	"github.com/shoemoney/devbox/internal/manifest"
)

// errRollbackFailed marks a half-applied tree whose staging folder must stay.
var errRollbackFailed = errors.New("putting the old files back failed")

type undoLog struct {
	root, staging string
	n             int
	undo          []func() error
}

// keep records what is at rel before it is replaced or removed, and, for a link
// stub, what is at the link's own path.
func (j *undoLog) keep(rel string) error {
	if err := j.keepOne(rel); err != nil {
		return err
	}
	if q, ok := manifest.LinkPath(rel); ok {
		return j.keepOne(q)
	}
	return nil
}

func (j *undoLog) keepOne(rel string) error {
	if manifest.HasLinkParent(j.root, rel) {
		return nil // never written through a link
	}
	p := diskPath(j.root, rel)
	info, err := os.Lstat(p)
	switch {
	case err != nil: // nothing there: take away whatever appears
		j.keepMissingDirs(rel)
		j.undo = append(j.undo, func() error {
			if info, err := os.Lstat(p); err != nil || info.IsDir() || manifest.HasLinkParent(j.root, rel) {
				return nil
			}
			return os.Remove(p)
		})
	case info.IsDir(): // a folder about to make way for a file or a link
		j.undo = append(j.undo, func() error {
			if now, err := os.Lstat(p); err == nil && now.IsDir() {
				return nil
			}
			return j.replace(rel, func() error { return os.Mkdir(p, info.Mode().Perm()) })
		})
	case info.Mode()&os.ModeSymlink != 0:
		target, err := os.Readlink(p)
		if err != nil {
			return err
		}
		j.undo = append(j.undo, func() error {
			if now, err := os.Readlink(p); err == nil && now == target {
				return nil
			}
			return j.replace(rel, func() error { return os.Symlink(target, p) })
		})
	case info.Mode().IsRegular():
		j.n++
		saved := filepath.Join(j.staging, fmt.Sprint("undo-", j.n))
		// Writes rename over p, so a second name keeps the old content as is.
		if err := os.Link(p, saved); err != nil {
			if _, err := copyFile(p, saved, info.Mode().Perm()); err != nil {
				return err
			}
		}
		j.undo = append(j.undo, func() error {
			if now, err := os.Lstat(p); err == nil && os.SameFile(now, info) {
				return nil
			}
			return j.replace(rel, func() error { return moveFile(saved, p, info.Mode().Perm()) })
		})
	}
	return nil
}

// keepMissingDirs notes the folders a write of rel is going to make. They are
// taken away again, deepest first, or an old file could not return to a name
// that is now a folder.
func (j *undoLog) keepMissingDirs(rel string) {
	var missing []string
	for d := path.Dir(rel); d != "."; d = path.Dir(d) {
		if _, err := os.Lstat(diskPath(j.root, d)); err == nil {
			break
		}
		missing = append(missing, d)
	}
	for i := len(missing) - 1; i >= 0; i-- { // rollback runs backwards
		d := missing[i]
		j.undo = append(j.undo, func() error {
			if info, err := os.Lstat(diskPath(j.root, d)); err == nil && info.IsDir() && !manifest.HasLinkParent(j.root, d) {
				_ = os.Remove(diskPath(j.root, d)) // only if empty
			}
			return nil
		})
	}
}

// replace clears rel (a file, link or empty folder) and puts the old thing
// back, never through a link.
func (j *undoLog) replace(rel string, put func() error) error {
	if manifest.HasLinkParent(j.root, rel) {
		return fmt.Errorf("a symlink is in the way of %q", rel)
	}
	p := diskPath(j.root, rel)
	if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return put()
}

func (j *undoLog) rollback() error {
	var errs []error
	for i := len(j.undo) - 1; i >= 0; i-- {
		errs = append(errs, j.undo[i]())
	}
	return errors.Join(errs...)
}
