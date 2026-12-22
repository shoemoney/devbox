// Package backup writes incremental hub backups to a directory or an
// S3-compatible bucket, and restores from them.
//
// Destination layout:
//
//	blobs/<xx>/<hash>                  content-addressed, shared by all snapshots
//	snapshots/<name>/hub               id of the hub writing it, written first
//	snapshots/<name>/devbox-hub.db     the hub database at that moment
//	snapshots/<name>/tailscale/...     only with the Tailscale identity opted in
//	snapshots/<name>/manifest.json     written last: no manifest, no snapshot
//
// A directory written by the old `devbox-hub backup` (devbox-hub.db next to
// blobs/) is the same blob layout, and its database stays usable as "legacy".
package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// ErrNotFound is returned by Dest.Get for a missing object.
var ErrNotFound = errors.New("backup: object not found")

// Dest is a backup destination. Keys are slash-separated and relative.
type Dest interface {
	// List returns every object whose key starts with prefix, with its size.
	List(ctx context.Context, prefix string) (map[string]int64, error)
	// ListTimes is List with each object's last modification instead of its size.
	ListTimes(ctx context.Context, prefix string) (map[string]time.Time, error)
	Get(ctx context.Context, key string) ([]byte, error)
	// GetFile and PutFile stream objects too large to hold in memory.
	GetFile(ctx context.Context, key, dst string) error
	// Put stores data atomically: readers see the old object or the new one.
	Put(ctx context.Context, key string, data []byte) error
	PutFile(ctx context.Context, key, src string) error
	Delete(ctx context.Context, key string) error
	String() string
}

// S3Options configure an s3:// destination.
type S3Options struct {
	Endpoint string
	// AllowHTTP permits a plain-HTTP endpoint beyond loopback.
	AllowHTTP bool
	// Warn receives a notice when backups will travel unencrypted.
	Warn func(string)
}

// Open parses a destination: "s3://bucket/prefix" or a local directory. It does
// not touch the network or the disk; credential and reachability problems show on
// first use.
func Open(spec string, s3 S3Options) (Dest, error) {
	if strings.HasPrefix(spec, "s3://") {
		return openS3(spec, s3)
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

// validRel reports whether p is a clean relative slash path that names
// something below its base. Every key and stored file name must pass it.
func validRel(p string) bool {
	return p != "" && p != "." && !strings.Contains(p, `\`) && path.Clean(p) == p && filepath.IsLocal(filepath.FromSlash(p))
}

type localDest struct{ root string }

func (l localDest) String() string { return l.root }

func (l localDest) file(key string) (string, error) {
	if !validRel(key) {
		return "", fmt.Errorf("unsafe backup object key %q", key)
	}
	return filepath.Join(l.root, filepath.FromSlash(key)), nil
}

// walkFiles visits every regular file under dir, following symlinks: a
// destination or its blobs/ may be a link to another disk, and skipping one
// would make its contents look absent.
func walkFiles(dir, rel string, depth int, fn func(rel string, info fs.FileInfo) error) error {
	if depth > 32 {
		return fmt.Errorf("%s: too deep (symlink loop?)", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		p, r := filepath.Join(dir, e.Name()), path.Join(rel, e.Name())
		info, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // removed meanwhile, or a dangling link
		}
		if err != nil {
			return err
		}
		switch {
		case info.IsDir():
			err = walkFiles(p, r, depth+1, fn)
		case info.Mode().IsRegular():
			err = fn(r, info)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (l localDest) List(ctx context.Context, prefix string) (map[string]int64, error) {
	out := map[string]int64{}
	err := l.each(ctx, prefix, func(key string, info fs.FileInfo) { out[key] = info.Size() })
	return out, err
}

func (l localDest) ListTimes(ctx context.Context, prefix string) (map[string]time.Time, error) {
	out := map[string]time.Time{}
	err := l.each(ctx, prefix, func(key string, info fs.FileInfo) { out[key] = info.ModTime() })
	return out, err
}

func (l localDest) each(ctx context.Context, prefix string, fn func(string, fs.FileInfo)) error {
	add := func(key string, info fs.FileInfo) {
		if strings.HasPrefix(key, prefix) && !strings.HasPrefix(path.Base(key), ".tmp-") {
			fn(key, info)
		}
	}
	// Walk only the directory the prefix names, so an unrelated neighbour of the
	// backup files is never read. A bare name is a single file at the top.
	i := strings.LastIndexByte(prefix, '/')
	if i < 0 {
		p, err := l.file(prefix)
		if err != nil {
			return err
		}
		info, err := os.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return err
		case info.Mode().IsRegular():
			add(prefix, info)
		}
		return nil
	}
	dir, err := l.file(prefix[:i])
	if err != nil {
		return err
	}
	err = walkFiles(dir, prefix[:i], 0, func(key string, info fs.FileInfo) error {
		add(key, info)
		return ctx.Err()
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return err
}

func (l localDest) Get(_ context.Context, key string) ([]byte, error) {
	p, err := l.file(key)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

func (l localDest) GetFile(_ context.Context, key, dst string) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	err = copyFile(dst, p)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

func (l localDest) Put(_ context.Context, key string, data []byte) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	return writeAtomic(p, bytes.NewReader(data))
}

func (l localDest) PutFile(_ context.Context, key, src string) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	return copyFile(p, src)
}

func (l localDest) Delete(_ context.Context, key string) error {
	p, err := l.file(key)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Tidy the directories a pruned snapshot leaves behind.
	for dir := filepath.Dir(p); strings.HasPrefix(dir, filepath.Join(l.root, "snapshots")+string(filepath.Separator)); dir = filepath.Dir(dir) {
		// Never unlink a symlinked directory: its target may not be empty.
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() || os.Remove(dir) != nil {
			break
		}
	}
	return nil
}

func copyFile(dst, src string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	return writeAtomic(dst, f)
}

// writeAtomic writes via temp file, fsync and rename, so a crash never leaves a
// torn file under the final name.
func writeAtomic(p string, r io.Reader) error {
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once renamed
	_, err = io.Copy(tmp, r)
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
