// Package backup writes incremental hub backups to a directory or an
// S3-compatible bucket, and restores from them.
//
// Destination layout:
//
//	blobs/<xx>/<hash>                  content-addressed, shared by all snapshots
//	snapshots/<name>/devbox-hub.db     the hub database at that moment
//	snapshots/<name>/tailscale/...     only with the Tailscale identity opted in
//	snapshots/<name>/manifest.json     written last: no manifest, no snapshot
//
// A directory written by the old `devbox-hub backup` (devbox-hub.db next to
// blobs/) is the same blob layout, and its database stays usable as "legacy".
package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ErrNotFound is returned by Dest.Get for a missing object.
var ErrNotFound = errors.New("backup: object not found")

// Dest is a backup destination. Keys are slash-separated and relative.
type Dest interface {
	// List returns every object whose key starts with prefix, with its size.
	List(ctx context.Context, prefix string) (map[string]int64, error)
	Get(ctx context.Context, key string) ([]byte, error)
	// Put stores data atomically: readers see the old object or the new one.
	Put(ctx context.Context, key string, data []byte) error
	Delete(ctx context.Context, key string) error
	String() string
}

// Open parses a destination: "s3://bucket/prefix" or a local directory.
func Open(ctx context.Context, spec, s3Endpoint string) (Dest, error) {
	if strings.HasPrefix(spec, "s3://") {
		return openS3(ctx, spec, s3Endpoint)
	}
	if spec == "" {
		return nil, fmt.Errorf("empty backup destination; options: 1) give a directory (recommended); 2) give s3://bucket/prefix")
	}
	abs, err := filepath.Abs(spec)
	if err != nil {
		return nil, err
	}
	return localDest{abs}, nil
}

type localDest struct{ root string }

func (l localDest) String() string { return l.root }

func (l localDest) file(key string) string { return filepath.Join(l.root, filepath.FromSlash(key)) }

func (l localDest) List(ctx context.Context, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	// Walk only the directory the prefix names, so an unrelated neighbour of the
	// backup files is never read.
	start := l.root
	if i := strings.LastIndexByte(prefix, '/'); i >= 0 {
		start = l.file(prefix[:i])
	}
	err := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(l.root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if d.IsDir() {
			if start == l.root && key != "." && !strings.HasPrefix(prefix, key+"/") && !strings.HasPrefix(key+"/", prefix) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || strings.HasPrefix(path.Base(key), ".tmp-") || !strings.HasPrefix(key, prefix) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[key] = info.Size()
		return nil
	})
	return out, err
}

func (l localDest) Get(_ context.Context, key string) ([]byte, error) {
	b, err := os.ReadFile(l.file(key))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

func (l localDest) Put(_ context.Context, key string, data []byte) error {
	return writeAtomic(l.file(key), data)
}

func (l localDest) Delete(_ context.Context, key string) error {
	p := l.file(key)
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Tidy the directories a pruned snapshot leaves behind.
	for dir := filepath.Dir(p); strings.HasPrefix(dir, filepath.Join(l.root, "snapshots")+string(filepath.Separator)); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

// writeAtomic writes via temp file, fsync and rename, so a crash never leaves a
// torn file under the final name.
func writeAtomic(p string, data []byte) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return err
	}
	if d, derr := os.Open(dir); derr == nil {
		_ = d.Sync() // best-effort; unsupported on Windows
		d.Close()
	}
	return nil
}
