package backup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Check is the verification outcome for one snapshot.
type Check struct {
	Name     string   `json:"name"`
	OK       bool     `json:"ok"`
	Blobs    int      `json:"blobs"`
	Problems []string `json:"problems,omitempty"`
}

// Verify hashes the database, every referenced blob and any identity file of the
// snapshot named at, or of every complete snapshot when at is empty.
func Verify(ctx context.Context, d Dest, at string) ([]Check, error) {
	all, err := List(ctx, d)
	if err != nil {
		return nil, err
	}
	one, err := pick(all, at)
	if err != nil {
		return nil, err
	}
	targets := all
	if at != "" {
		targets = []Snapshot{one}
	}
	// Each blob is fetched and hashed once, however many snapshots share it.
	// Manifests are kept; chunk bytes are dropped after hashing.
	checked := map[string]error{}
	var out []Check
	for _, s := range targets {
		if !s.Complete {
			continue
		}
		c := Check{Name: s.Name}
		_, refs, err := load(ctx, d, s, func(h string) ([]byte, error) {
			b, err := getBlob(ctx, d, h)
			checked[h] = err
			return b, err
		})
		if err != nil {
			c.Problems = append(c.Problems, err.Error())
		}
		for _, h := range refs {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			e, ok := checked[h]
			if !ok {
				_, e = getBlob(ctx, d, h)
				checked[h] = e
			}
			if e != nil {
				c.Problems = append(c.Problems, e.Error())
			}
		}
		for _, f := range s.manifest.Tailscale {
			b, err := d.Get(ctx, snapKey(s.Name, "tailscale/"+f.Path))
			if err != nil || sha(b) != f.SHA256 {
				c.Problems = append(c.Problems, "tailscale/"+f.Path+": missing or corrupt")
			}
		}
		c.Blobs, c.OK = len(refs), len(c.Problems) == 0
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
// restore removes what it wrote.
func Restore(ctx context.Context, d Dest, dataDir, at string) (res Restored, retErr error) {
	entries, err := os.ReadDir(dataDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return res, err
	}
	if len(entries) > 0 {
		return res, fmt.Errorf("%s is not empty; options: 1) restore into a new directory, then point the hub at it (recommended); 2) stop the hub and move the old directory aside first", dataDir)
	}
	all, err := List(ctx, d)
	if err != nil {
		return res, err
	}
	s, err := pick(all, at)
	if err != nil {
		return res, err
	}
	res.Snapshot, res.CreatedAt = s.Name, s.CreatedAt
	manifests := map[string][]byte{}
	db, refs, err := load(ctx, d, s, func(h string) ([]byte, error) {
		b, err := getBlob(ctx, d, h)
		manifests[h] = b
		return b, err
	})
	if err != nil {
		return res, restoreError(s.Name, err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return res, err
	}
	if err := os.Chmod(dataDir, 0o700); err != nil {
		return res, err
	}
	defer func() {
		if retErr != nil { // the directory was empty, so everything in it is ours
			for _, name := range []string{"blobs", "tailscale", dbName} {
				_ = os.RemoveAll(filepath.Join(dataDir, name))
			}
		}
	}()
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
		if err := writeAtomic(filepath.Join(dataDir, filepath.FromSlash(blobKey(h))), b); err != nil {
			return res, err
		}
		res.Blobs++
		res.Bytes += int64(len(b))
	}
	for _, f := range s.manifest.Tailscale {
		rel := filepath.FromSlash(f.Path)
		if !filepath.IsLocal(rel) {
			return res, restoreError(s.Name, fmt.Errorf("unsafe identity path %q", f.Path))
		}
		b, err := d.Get(ctx, snapKey(s.Name, "tailscale/"+f.Path))
		if err != nil || sha(b) != f.SHA256 {
			return res, restoreError(s.Name, fmt.Errorf("tailscale/%s: missing or corrupt", f.Path))
		}
		if err := writeAtomic(filepath.Join(dataDir, "tailscale", rel), b); err != nil {
			return res, err
		}
		res.Tailscale = true
		res.Bytes += int64(len(b))
	}
	if err := writeAtomic(filepath.Join(dataDir, dbName), db); err != nil {
		return res, err
	}
	res.Bytes += int64(len(db))
	return res, nil
}

func restoreError(name string, err error) error {
	return fmt.Errorf("snapshot %s: %w. Options: 1) pick another snapshot with --at (recommended; see `devbox-hub backup ls`); 2) run `devbox-hub backup verify` to see which snapshots are intact", name, err)
}
