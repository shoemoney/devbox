package backup

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// created records what a restore wrote, so a failure removes that and nothing
// else.
type created struct {
	root  string
	files []string
}

// restoreTemp names a temp file that fsck and listings skip.
func restoreTemp(p string) string {
	return filepath.Join(filepath.Dir(p), ".tmp-restore-"+filepath.Base(p))
}

// add writes root/rel without ever replacing a file that is already there.
func (c *created) add(rel string, r io.Reader) error {
	p := filepath.Join(c.root, filepath.FromSlash(rel))
	tmp := restoreTemp(p)
	if err := writeAtomic(tmp, r); err != nil {
		return err
	}
	defer os.Remove(tmp)
	// A hard link fails if the name is taken, where a rename would replace it.
	err := os.Link(tmp, p)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		err = copyExclusive(p, tmp) // a filesystem without hard links
	}
	if err != nil {
		return err
	}
	c.files = append(c.files, p)
	return nil
}

func copyExclusive(dst, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dst) // ours: O_EXCL created it
	}
	return err
}

// below reports whether dir is strictly inside the target, however the target
// was spelled.
func (c *created) below(dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(c.root), dir)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

// remove deletes the recorded files and the directories left empty. If someone
// else's database has appeared, its hub may rely on blobs written here, so
// everything stays.
func (c *created) remove() {
	db := filepath.Join(c.root, dbName)
	if _, err := os.Lstat(db); err == nil {
		ours := false
		for _, p := range c.files {
			ours = ours || p == db
		}
		if !ours {
			return
		}
	}
	for _, p := range c.files {
		_ = os.Remove(p)
		for dir := filepath.Dir(p); c.below(dir) && os.Remove(dir) == nil; dir = filepath.Dir(dir) {
		}
	}
	_ = os.Remove(filepath.Join(c.root, "blobs")) // only if empty
}
