package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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

// readLock keeps retention away from a local destination while it is read. S3
// has no lock: there, do not read old snapshots while a backup prunes.
func readLock(d Dest) (func(), error) {
	if l, ok := d.(localDest); ok {
		return lockRead(l.root, ".backup.lock")
	}
	return func() {}, nil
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
// blobs), bad or missing blobs are copied again.
func Verify(ctx context.Context, d Dest, at string, repair func(string) ([]byte, error)) ([]Check, error) {
	lock := readLock
	if l, ok := d.(localDest); ok && repair != nil {
		lock = func(Dest) (func(), error) { return lockDir(l.root, ".backup.lock") }
	}
	release, err := lock(d)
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
	if at != "" && len(targets) != 1 {
		if _, err := pick(all, at); err != nil {
			return nil, err
		}
	}
	tmp, err := os.MkdirTemp("", "devbox-verify-*")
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
	out := []Check{}
	for _, s := range targets {
		c := Check{Name: s.Name}
		if s.Problem != "" {
			c.Problems = []string{s.Problem}
			out = append(out, c)
			continue
		}
		before := repaired
		_, refs, err := load(ctx, d, s, tmp, fetch)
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

// Restored describes what Restore wrote.
type Restored struct {
	Snapshot  string    `json:"snapshot"`
	CreatedAt time.Time `json:"created_at"`
	Blobs     int       `json:"blobs"`
	Bytes     int64     `json:"bytes"`
	Tailscale bool      `json:"tailscale"`
}

// Restore rebuilds a hub data directory from a snapshot. dataDir must be empty or
// absent. Everything is hash-checked; the database is written last, and a failed
// restore removes what it wrote. The restored hub gets a new backup identity.
func Restore(ctx context.Context, d Dest, dataDir, at string) (res Restored, retErr error) {
	entries, err := os.ReadDir(dataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	if len(entries) > 0 {
		return res, fmt.Errorf("%s is not empty; options: 1) restore into a new directory, then point the hub at it (recommended); 2) stop the hub and move the old directory aside first", dataDir)
	}
	release, err := readLock(d)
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
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return res, err
	}
	tmp, err := os.MkdirTemp(dataDir, tmpPattern)
	if err != nil {
		return res, err
	}
	defer func() {
		_ = os.RemoveAll(tmp)
		if retErr != nil { // the directory was empty, so everything in it is ours
			for _, name := range []string{"blobs", "tailscale", hubIDFile, dbName} {
				_ = os.RemoveAll(filepath.Join(dataDir, name))
			}
		}
	}()
	manifests := map[string][]byte{}
	db, refs, err := load(ctx, d, s, tmp, func(h string) ([]byte, error) {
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
		if err := writeAtomic(filepath.Join(dataDir, filepath.FromSlash(blobKey(h))), bytes.NewReader(b)); err != nil {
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
		if err := writeAtomic(filepath.Join(dataDir, "tailscale", filepath.FromSlash(f.Path)), bytes.NewReader(b)); err != nil {
			return res, err
		}
		res.Tailscale = true
		res.Bytes += int64(len(b))
	}
	id, err := newHubID()
	if err != nil {
		return res, err
	}
	if err := writeHubIDs(dataDir, []string{id}); err != nil {
		return res, err
	}
	_, size, err := shaFile(db)
	if err != nil {
		return res, err
	}
	if err := copyFile(filepath.Join(dataDir, dbName), db); err != nil {
		return res, err
	}
	res.Bytes += size
	return res, nil
}

func restoreError(name string, err error) error {
	return fmt.Errorf("snapshot %s: %w. Options: 1) pick another snapshot with --at (recommended; see `devbox-hub backup ls`); 2) if the original hub still has the data, run `devbox-hub backup verify <dest> --repair --data <dir>`", name, err)
}
