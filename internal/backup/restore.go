package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Check is the verification outcome for one snapshot.
type Check struct {
	Name     string   `json:"name"`
	OK       bool     `json:"ok"`
	Blobs    int      `json:"blobs"`
	Repaired int      `json:"repaired,omitempty"`
	Problems []string `json:"problems,omitempty"`
}

// identityFile reads one Tailscale file of a snapshot and checks it.
func identityFile(ctx context.Context, d Dest, s Snapshot, f fileInfo) ([]byte, error) {
	if !validRel(f.Path) {
		return nil, fmt.Errorf("unsafe identity path %q", f.Path)
	}
	b, err := d.Get(ctx, snapKey(s.Name, "tailscale/"+f.Path))
	if err != nil || sha(b) != f.SHA256 {
		return nil, fmt.Errorf("tailscale/%s: missing or corrupt", f.Path)
	}
	return b, nil
}

// Verify hashes the database, every referenced blob and any identity file of the
// snapshots matching at, or of all of them when at is empty. An empty result
// means there is nothing to verify. With repair (a verified reader of the hub's
// blobs), bad or missing blobs are copied again. Scratch space is taken beside
// a local destination, else in scratch (default: the working directory).
func Verify(ctx context.Context, d Dest, at string, repair func(string) ([]byte, error), scratch ...string) ([]Check, error) {
	lock := func() (func(), error) { return readLock(ctx, d) }
	if repair != nil {
		// Repair writes: never into a hub's data directory.
		if err := refuseHubDir(ctx, d); err != nil {
			return nil, err
		}
		if l, ok := d.(localDest); ok {
			found, err := holdsBackup(ctx, d)
			if err != nil {
				return nil, err
			}
			if found {
				lock = func() (func(), error) { return lockDir(l.root, ".backup.lock") }
			}
		}
	}
	release, err := lock()
	if err != nil {
		return nil, err
	}
	defer release()
	all, err := List(ctx, d)
	if err != nil {
		return nil, err
	}
	var targets []Snapshot
	for _, s := range all {
		if (s.Complete || s.Problem != "") && strings.HasPrefix(s.Name, at) {
			targets = append(targets, s)
		}
	}
	// --at is resolved against exactly what gets verified.
	if at != "" {
		if i := slices.IndexFunc(targets, func(s Snapshot) bool { return s.Name == at }); i >= 0 {
			targets = targets[i : i+1]
		}
		switch {
		case len(targets) > 1:
			return nil, fmt.Errorf("--at %q matches %d snapshots; options: 1) give the full name from `backup ls` (recommended); 2) omit --at to verify all", at, len(targets))
		case len(targets) == 0:
			_, err := pick(nil, at)
			return nil, err
		}
	}
	if len(targets) == 0 {
		return []Check{}, nil
	}
	tmp, err := scratchDir(d, scratch)
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	// Each blob is fetched and hashed once, however many snapshots share it.
	checked := map[string]error{}
	repaired := 0
	fetch := func(h string) ([]byte, error) {
		b, err := getBlob(ctx, d, h)
		if err != nil && repair != nil {
			good, rerr := repair(h)
			if rerr == nil {
				rerr = d.Put(ctx, blobKey(h), good)
			}
			if rerr == nil {
				repaired++
				b, err = good, nil
			} else {
				err = fmt.Errorf("%w; repair failed: %v", err, rerr)
			}
		}
		checked[h] = err
		return b, err
	}
	// Manifests are read again for every snapshot that shares them, so their
	// bytes are kept; a failed blob is not tried twice.
	manifests := map[string][]byte{}
	readManifest := func(h string) ([]byte, error) {
		if b, ok := manifests[h]; ok {
			return b, nil
		}
		if err := checked[h]; err != nil {
			return nil, err
		}
		b, err := fetch(h)
		if err == nil {
			manifests[h] = b
		}
		return b, err
	}
	out := []Check{}
	for _, s := range targets {
		c := Check{Name: s.Name}
		if s.Problem != "" {
			c.Problems = []string{s.Problem}
			out = append(out, c)
			continue
		}
		before := repaired
		_, refs, err := load(ctx, d, s, tmp, false, readManifest)
		if err != nil {
			c.Problems = append(c.Problems, err.Error())
		}
		for _, h := range refs {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			e, ok := checked[h]
			if !ok {
				_, e = fetch(h)
			}
			if e != nil {
				c.Problems = append(c.Problems, e.Error())
			}
		}
		for _, f := range s.manifest.Tailscale {
			if _, err := identityFile(ctx, d, s, f); err != nil {
				c.Problems = append(c.Problems, err.Error())
			}
		}
		c.Blobs, c.Repaired, c.OK = len(refs), repaired-before, len(c.Problems) == 0
		out = append(out, c)
	}
	return out, nil
}

// scratchDir makes a temp directory for database copies, never in the system
// temp directory, which is often small or held in memory.
func scratchDir(d Dest, fallback []string) (tmp string, err error) {
	var parents []string
	if l, ok := d.(localDest); ok {
		parents = append(parents, l.root)
	}
	parents = append(append(parents, fallback...), ".")
	for _, p := range parents {
		if p == "" {
			continue
		}
		if tmp, err = os.MkdirTemp(p, ".verify-tmp-*"); err == nil {
			return tmp, nil
		}
	}
	return "", fmt.Errorf("no scratch space: %w; options: 1) run verify from a writable directory (recommended); 2) pass --data with the hub's data directory", err)
}

// Restored describes what Restore wrote.
type Restored struct {
	Snapshot  string    `json:"snapshot"`
	CreatedAt time.Time `json:"created_at"`
	Blobs     int       `json:"blobs"`
	Bytes     int64     `json:"bytes"`
	Tailscale bool      `json:"tailscale"`
}

const serveLockName = ".serve.lock"

// restoringName marks a directory a restore is filling. Left without a
// database, it says everything else there is a killed restore's debris.
const restoringName = ".restore-in-progress"

// debris reports whether name is something an unfinished restore writes.
func debris(name string) bool {
	switch name {
	case restoringName, "blobs", "tailscale", hubIDFile:
		return true
	}
	return strings.HasPrefix(name, ".tmp-") || strings.HasPrefix(name, ".backup-tmp-")
}

// requireEmpty allows only what a previous restore attempt left behind.
func requireEmpty(dataDir string) error {
	entries, err := os.ReadDir(dataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	killed := slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == restoringName })
	for _, e := range entries {
		if e.Name() != serveLockName && !(killed && debris(e.Name())) {
			return fmt.Errorf("%s is not empty; options: 1) restore into a new directory, then point the hub at it (recommended); 2) stop the hub and move the old directory aside first", dataDir)
		}
	}
	return nil
}

// Restore rebuilds a hub data directory from a snapshot. dataDir must be empty or
// absent. Everything is hash-checked; the database is written last, and a failed
// restore removes only what it wrote. The restored hub gets a new backup identity.
// Each check runs on the finished directory while the restore still owns it; a
// failed check leaves the files in place.
func Restore(ctx context.Context, d Dest, dataDir, at string, checks ...func(dir string) error) (res Restored, retErr error) {
	complete := false
	if err := requireEmpty(dataDir); err != nil {
		return res, err
	}
	release, err := readLock(ctx, d)
	if err != nil {
		return res, err
	}
	defer release()
	all, err := List(ctx, d)
	if err != nil {
		return res, err
	}
	s, err := pick(all, at)
	if err != nil {
		return res, err
	}
	res.Snapshot, res.CreatedAt = s.Name, s.CreatedAt
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return res, err
	}
	// Exclusive until done: `serve` takes this lock before opening the database.
	unlockTarget, err := lockDir(dataDir, serveLockName)
	if errors.Is(err, ErrBusy) {
		return res, fmt.Errorf("%s is in use by a hub or another restore. Options: 1) restore into another new directory (recommended); 2) stop that process first", dataDir)
	}
	if err != nil {
		return res, err
	}
	defer unlockTarget()
	if err := requireEmpty(dataDir); err != nil {
		return res, err
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return res, err
	}
	// Under the lock, what a killed restore left is safe to clear.
	leftovers, err := os.ReadDir(dataDir)
	if err != nil {
		return res, err
	}
	for _, e := range leftovers {
		if e.Name() != serveLockName {
			if err := os.RemoveAll(filepath.Join(dataDir, e.Name())); err != nil {
				return res, err
			}
		}
	}
	mark := filepath.Join(dataDir, restoringName)
	if err := writeAtomic(mark, strings.NewReader("")); err != nil {
		return res, err
	}
	defer os.Remove(mark) // deferred first, so it runs after the cleanup below
	tmp, err := os.MkdirTemp(dataDir, tmpPattern)
	if err != nil {
		return res, err
	}
	// A hub too old to honour the lock could still start here, so nothing is
	// replaced, and a failure removes only what this restore created.
	out := &created{root: dataDir}
	defer func() {
		_ = os.RemoveAll(tmp)
		if retErr != nil && !complete {
			out.remove()
		}
	}()
	manifests := map[string][]byte{}
	db, refs, err := load(ctx, d, s, tmp, true, func(h string) ([]byte, error) {
		b, err := getBlob(ctx, d, h)
		manifests[h] = b
		return b, err
	})
	if err != nil {
		return res, restoreError(s.Name, err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "blobs"), 0o700); err != nil {
		return res, err
	}
	for _, h := range refs {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		b, ok := manifests[h]
		if !ok {
			if b, err = getBlob(ctx, d, h); err != nil {
				return res, restoreError(s.Name, err)
			}
		}
		// A blob already there under its own hash is left alone and not ours.
		if err := out.add(blobKey(h), bytes.NewReader(b)); err != nil && !errors.Is(err, os.ErrExist) {
			return res, err
		}
		res.Blobs++
		res.Bytes += int64(len(b))
	}
	for _, f := range s.manifest.Tailscale {
		b, err := identityFile(ctx, d, s, f)
		if err != nil {
			return res, restoreError(s.Name, err)
		}
		if err := out.add("tailscale/"+f.Path, bytes.NewReader(b)); err != nil {
			return res, intruder(dataDir, err)
		}
		res.Tailscale = true
		res.Bytes += int64(len(b))
	}
	id, err := newHubID()
	if err != nil {
		return res, err
	}
	if err := out.add(hubIDFile, strings.NewReader(id+"\n")); err != nil {
		return res, intruder(dataDir, err)
	}
	_, size, err := shaFile(db)
	if err != nil {
		return res, err
	}
	in, err := os.Open(db)
	if err != nil {
		return res, err
	}
	defer in.Close()
	if err := out.add(dbName, in); err != nil {
		return res, intruder(dataDir, err)
	}
	res.Bytes += size
	complete = true
	for _, check := range checks {
		if err := check(dataDir); err != nil {
			return res, err
		}
	}
	return res, nil
}

// intruder explains a file that appeared in the empty target during a restore.
func intruder(dataDir string, err error) error {
	if !errors.Is(err, os.ErrExist) {
		return err
	}
	return fmt.Errorf("another process wrote into %s during the restore; its files were left alone. Options: 1) restore into another new directory (recommended); 2) stop that process first", dataDir)
}

func restoreError(name string, err error) error {
	return fmt.Errorf("snapshot %s: %w. Options: 1) pick another snapshot with --at (recommended; see `devbox-hub backup ls`); 2) if the original hub still has the data, run `devbox-hub backup verify <dest> --repair --data <dir>`", name, err)
}
