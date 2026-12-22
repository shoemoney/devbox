package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
)

const (
	dbName       = "devbox-hub.db"
	manifestName = "manifest.json"
	// Legacy names the database an old-format backup keeps at the top level.
	Legacy     = "legacy"
	nameLayout = "20060102T150405.000000000Z"
	// An unfinished snapshot younger than this may still be in progress.
	staleAfter = 24 * time.Hour
)

// ErrBusy means another backup holds the lock.
var ErrBusy = errors.New("another backup is running; options: 1) wait for it to finish (recommended); 2) use a different destination and data directory")

type fileInfo struct {
	Path   string `json:"path,omitempty"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type snapshotManifest struct {
	Format    int        `json:"format"`
	CreatedAt time.Time  `json:"created_at"`
	DB        fileInfo   `json:"db"`
	Blobs     int        `json:"blobs"`
	BlobBytes int64      `json:"blob_bytes"`
	Tailscale []fileInfo `json:"tailscale,omitempty"`
}

// Options configure one backup run.
type Options struct {
	DataDir string
	Dest    Dest
	// Keep is how many complete snapshots survive retention; 0 keeps them all.
	Keep int
	// TailscaleDir, when set, includes that identity directory (it is secret).
	TailscaleDir string
	// Lock excludes gc while the database snapshot and its blobs are copied.
	Lock func() (func(), error)
}

// Result describes a finished backup.
type Result struct {
	Snapshot        string `json:"snapshot"`
	Destination     string `json:"destination"`
	Blobs           int    `json:"blobs"`
	Copied          int    `json:"copied"`
	Bytes           int64  `json:"bytes"`
	PrunedSnapshots int    `json:"pruned_snapshots"`
	PrunedBlobs     int    `json:"pruned_blobs"`
	Tailscale       bool   `json:"tailscale"`
	// PruneSkipped explains why retention did nothing although it was due.
	PruneSkipped string `json:"prune_skipped,omitempty"`
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func validHash(h string) bool {
	b, err := hex.DecodeString(h)
	return err == nil && len(b) == 32 && strings.ToLower(h) == h
}

func blobKey(h string) string { return "blobs/" + h[:2] + "/" + h }

func snapKey(name, file string) string {
	if name == Legacy {
		return file
	}
	return "snapshots/" + name + "/" + file
}

// getBlob reads a blob from the destination and checks its content hash.
func getBlob(ctx context.Context, d Dest, h string) ([]byte, error) {
	b, err := d.Get(ctx, blobKey(h))
	if err != nil {
		return nil, fmt.Errorf("blob %s: %w", h, err)
	}
	if chunk.Hash(b) != h {
		return nil, fmt.Errorf("blob %s: corrupt (hash mismatch)", h)
	}
	return b, nil
}

// snapshotIDs lists the snapshot (manifest blob) ids a database file refers to.
// It works on a private copy: opening a database may migrate it.
func snapshotIDs(db []byte) ([]string, error) {
	if !strings.HasPrefix(string(db), "SQLite format 3\x00") {
		return nil, errors.New("not a SQLite database")
	}
	tmp, err := os.MkdirTemp("", "devbox-backup-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	p := filepath.Join(tmp, dbName)
	if err := os.WriteFile(p, db, 0o600); err != nil {
		return nil, err
	}
	m, err := meta.Open(p)
	if err != nil {
		return nil, err
	}
	defer m.Close()
	refs, err := m.AllSnapshots()
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(refs))
	for _, r := range refs {
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// references returns every blob the snapshot ids need: each manifest blob and
// the chunks it lists. read must return verified blob bytes.
func references(ids []string, read func(string) ([]byte, error)) ([]string, error) {
	seen := map[string]bool{}
	for _, id := range ids {
		if !validHash(id) {
			return nil, fmt.Errorf("invalid snapshot id %q", id)
		}
		b, err := read(id)
		if err != nil {
			return nil, err
		}
		m, err := manifest.Unmarshal(b)
		if err != nil {
			return nil, fmt.Errorf("manifest %s: %w", id, err)
		}
		seen[id] = true
		for _, e := range m.Entries {
			for _, h := range e.Chunks {
				if !validHash(h) {
					return nil, fmt.Errorf("manifest %s: invalid chunk hash %q", id, h)
				}
				seen[h] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for h := range seen {
		out = append(out, h)
	}
	slices.Sort(out)
	return out, nil
}

// within reports whether p is dir or lives under it, following symlinks.
func within(dir, p string) bool {
	rel, err := filepath.Rel(resolve(dir), resolve(p))
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func resolve(p string) string {
	p, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// Run makes one incremental backup and then applies retention.
func Run(ctx context.Context, o Options) (Result, error) {
	res := Result{Destination: o.Dest.String()}
	if o.Keep < 0 {
		return res, errors.New("keep must be 0 (keep all) or more")
	}
	// Refuse to invent an empty hub: a mistyped --data would otherwise back up
	// nothing and let retention push the good snapshots out.
	dbPath := filepath.Join(o.DataDir, dbName)
	if _, err := os.Stat(dbPath); err != nil {
		return res, fmt.Errorf("no hub database at %s; options: 1) pass --data with the hub's data directory (recommended); 2) start the hub once to create it", dbPath)
	}
	if l, ok := o.Dest.(localDest); ok {
		// Retention deletes blobs under the destination: it must never be the hub.
		_, lockErr := os.Stat(filepath.Join(l.root, ".lock"))
		_, serveErr := os.Stat(filepath.Join(l.root, ".serve.lock"))
		if within(o.DataDir, l.root) || within(l.root, o.DataDir) || lockErr == nil || serveErr == nil {
			return res, fmt.Errorf("destination %s overlaps a hub data directory; options: 1) use a directory outside it, ideally on another disk (recommended); 2) use s3://bucket/prefix", l.root)
		}
		release, err := lockDir(l.root, ".backup.lock")
		if err != nil {
			return res, err
		}
		defer release()
	}
	// Also serializes a manual run with the scheduled one for S3 destinations.
	releaseData, err := lockDir(o.DataDir, ".backup-run.lock")
	if err != nil {
		return res, err
	}
	defer releaseData()

	now := time.Now().UTC()
	res.Snapshot = now.Format(nameLayout)
	sm := snapshotManifest{Format: 1, CreatedAt: now}
	db, local, err := copyState(ctx, o, &res, &sm)
	if err != nil {
		return res, err
	}
	if o.TailscaleDir != "" {
		if err := copyTailscale(ctx, o, &res, &sm); err != nil {
			return res, err
		}
	}
	if err := o.Dest.Put(ctx, snapKey(res.Snapshot, dbName), db); err != nil {
		return res, err
	}
	res.Bytes += int64(len(db))
	sm.DB = fileInfo{Size: int64(len(db)), SHA256: sha(db)}
	mb, err := json.MarshalIndent(sm, "", "  ")
	if err != nil {
		return res, err
	}
	// Last write: only now does the snapshot exist.
	if err := o.Dest.Put(ctx, snapKey(res.Snapshot, manifestName), mb); err != nil {
		return res, err
	}
	if o.Keep > 0 {
		if err := prune(ctx, o.Dest, o.Keep, local, &res); err != nil {
			// The backup itself is complete; say so instead of failing it.
			res.PruneSkipped = err.Error()
		}
	}
	return res, nil
}

// copyState snapshots the database and copies the blobs it references that the
// destination lacks. The data lock keeps gc from removing any of them meanwhile;
// pushes are not blocked.
// It also returns a verified reader for the hub's own blobs, which retention uses
// to avoid downloading manifests it already has.
func copyState(ctx context.Context, o Options, res *Result, sm *snapshotManifest) ([]byte, func(string) ([]byte, error), error) {
	if o.Lock != nil {
		release, err := o.Lock()
		if err != nil {
			return nil, nil, err
		}
		defer release()
	}
	tmp, err := os.MkdirTemp("", "devbox-backup-*")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(tmp)
	// A separate handle: VACUUM INTO reads under WAL while the serving handle
	// keeps committing pushes.
	live, err := meta.Open(filepath.Join(o.DataDir, dbName))
	if err != nil {
		return nil, nil, err
	}
	copyPath := filepath.Join(tmp, dbName)
	err = live.BackupTo(copyPath)
	live.Close()
	if err != nil {
		return nil, nil, fmt.Errorf("snapshot database: %w", err)
	}
	db, err := os.ReadFile(copyPath)
	if err != nil {
		return nil, nil, err
	}
	ids, err := snapshotIDs(db)
	if err != nil {
		return nil, nil, fmt.Errorf("read database snapshot: %w", err)
	}
	have, err := o.Dest.List(ctx, "blobs/")
	if err != nil {
		return nil, nil, err
	}
	src, err := blobstore.NewDisk(filepath.Join(o.DataDir, "blobs"))
	if err != nil {
		return nil, nil, err
	}
	// source reads a blob from the hub and verifies it before it is trusted.
	source := func(h string) ([]byte, error) {
		b, err := src.Get(h)
		if err == nil && chunk.Hash(b) != h {
			err = errors.New("corrupt (hash mismatch)")
		}
		if err != nil {
			return nil, fmt.Errorf("hub blob %s: %w", h, err)
		}
		return b, nil
	}
	refs, err := references(ids, func(h string) ([]byte, error) {
		b, err := source(h)
		if err != nil {
			if d, derr := getBlob(ctx, o.Dest, h); derr == nil {
				return d, nil
			}
		}
		return b, err
	})
	if err != nil {
		return nil, nil, sourceError(err)
	}
	for _, h := range refs {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		key := blobKey(h)
		size, present := have[key]
		info, statErr := os.Stat(filepath.Join(o.DataDir, "blobs", h[:2], h))
		switch {
		case statErr == nil && present && size == info.Size():
		case statErr != nil && present:
			// Gone from the hub: the destination copy stands in if it verifies.
			if _, err := getBlob(ctx, o.Dest, h); err != nil {
				return nil, nil, sourceError(err)
			}
		default:
			b, err := source(h)
			if err != nil {
				return nil, nil, sourceError(err)
			}
			if err := o.Dest.Put(ctx, key, b); err != nil {
				return nil, nil, err
			}
			size = int64(len(b))
			res.Copied++
			res.Bytes += size
		}
		sm.BlobBytes += size
	}
	res.Blobs, sm.Blobs = len(refs), len(refs)
	return db, source, nil
}

func sourceError(err error) error {
	return fmt.Errorf("%w; no snapshot written. Options: 1) run `devbox-hub fsck` and recover that blob from an earlier backup (recommended); 2) if it belongs to an old snapshot, run `devbox-hub gc` and retry", err)
}

func copyTailscale(ctx context.Context, o Options, res *Result, sm *snapshotManifest) error {
	err := filepath.WalkDir(o.TailscaleDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(o.TailscaleDir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if err := o.Dest.Put(ctx, snapKey(res.Snapshot, "tailscale/"+rel), b); err != nil {
			return err
		}
		sm.Tailscale = append(sm.Tailscale, fileInfo{Path: rel, Size: int64(len(b)), SHA256: sha(b)})
		res.Bytes += int64(len(b))
		res.Tailscale = true
		return nil
	})
	if err != nil {
		return fmt.Errorf("copy Tailscale identity: %w; options: 1) run backup as the hub's user (recommended); 2) drop --include-tailscale and re-join after restore", err)
	}
	return nil
}

// Snapshot describes one entry at a destination.
type Snapshot struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Complete  bool      `json:"complete"`
	Blobs     int       `json:"blobs"`
	BlobBytes int64     `json:"blob_bytes"`
	Tailscale bool      `json:"tailscale"`
	manifest  snapshotManifest
	problem   error
}

// List returns the destination's snapshots, oldest first; an old-format
// database appears first as "legacy".
func List(ctx context.Context, d Dest) ([]Snapshot, error) {
	objs, err := d.List(ctx, "snapshots/")
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for key := range objs {
		name, _, ok := strings.Cut(strings.TrimPrefix(key, "snapshots/"), "/")
		if _, err := time.Parse(nameLayout, name); ok && err == nil {
			names[name] = true
		}
	}
	var out []Snapshot
	root, err := d.List(ctx, dbName)
	if err != nil {
		return nil, err
	}
	if _, ok := root[dbName]; ok {
		out = append(out, Snapshot{Name: Legacy, Complete: true})
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	slices.Sort(sorted)
	for _, name := range sorted {
		s := Snapshot{Name: name}
		s.CreatedAt, _ = time.Parse(nameLayout, name)
		if _, ok := objs[snapKey(name, manifestName)]; ok {
			s.Complete = true
			b, err := d.Get(ctx, snapKey(name, manifestName))
			if err != nil {
				return nil, err
			}
			if err := json.Unmarshal(b, &s.manifest); err != nil || s.manifest.Format != 1 {
				s.problem = fmt.Errorf("unreadable manifest (%v, format %d)", err, s.manifest.Format)
			}
			s.Blobs, s.BlobBytes, s.Tailscale = s.manifest.Blobs, s.manifest.BlobBytes, len(s.manifest.Tailscale) > 0
		}
		out = append(out, s)
	}
	return out, nil
}

// load reads a snapshot's database, checked against its manifest, and its blob
// references.
func load(ctx context.Context, d Dest, s Snapshot, read func(string) ([]byte, error)) (db []byte, refs []string, err error) {
	if s.problem != nil {
		return nil, nil, s.problem
	}
	db, err = d.Get(ctx, snapKey(s.Name, dbName))
	if err != nil {
		return nil, nil, fmt.Errorf("database: %w", err)
	}
	if s.Name != Legacy && sha(db) != s.manifest.DB.SHA256 {
		return nil, nil, errors.New("database: corrupt (checksum mismatch)")
	}
	ids, err := snapshotIDs(db)
	if err != nil {
		return nil, nil, fmt.Errorf("database: %w", err)
	}
	refs, err = references(ids, read)
	return db, refs, err
}

// prune drops snapshots beyond keep, then blobs no remaining snapshot needs.
// It deletes nothing unless every kept database could be read.
func prune(ctx context.Context, d Dest, keep int, local func(string) ([]byte, error), res *Result) error {
	all, err := List(ctx, d)
	if err != nil {
		return err
	}
	var complete, drop, kept []Snapshot
	for _, s := range all {
		switch {
		case s.Name == Legacy:
			kept = append(kept, s) // never deleted automatically
		case s.Complete:
			complete = append(complete, s)
		case time.Since(s.CreatedAt) > staleAfter:
			drop = append(drop, s)
		}
	}
	if n := len(complete) - keep; n > 0 {
		drop = append(drop, complete[:n]...)
		complete = complete[n:]
	}
	if len(drop) == 0 {
		return nil
	}
	kept = append(kept, complete...)
	// Blobs are content-addressed, so a verified hub copy equals the stored one.
	read := func(h string) ([]byte, error) {
		if b, err := local(h); err == nil {
			return b, nil
		}
		return getBlob(ctx, d, h)
	}
	cache := map[string][]byte{}
	live := map[string]bool{}
	for _, s := range kept {
		_, refs, err := load(ctx, d, s, func(h string) ([]byte, error) {
			if b, ok := cache[h]; ok {
				return b, nil
			}
			b, err := read(h)
			if err == nil {
				cache[h] = b
			}
			return b, err
		})
		if err != nil {
			return fmt.Errorf("nothing pruned: kept snapshot %s is unreadable: %w", s.Name, err)
		}
		for _, h := range refs {
			live[blobKey(h)] = true
		}
	}
	for _, s := range drop {
		files, err := d.List(ctx, "snapshots/"+s.Name+"/")
		if err != nil {
			return err
		}
		// The manifest goes first so a half-pruned snapshot never looks complete.
		m := snapKey(s.Name, manifestName)
		if _, ok := files[m]; ok {
			if err := d.Delete(ctx, m); err != nil {
				return err
			}
			delete(files, m)
		}
		for key := range files {
			if err := d.Delete(ctx, key); err != nil {
				return err
			}
		}
		res.PrunedSnapshots++
	}
	blobs, err := d.List(ctx, "blobs/")
	if err != nil {
		return err
	}
	for key := range blobs {
		if live[key] || !validHash(path.Base(key)) || blobKey(path.Base(key)) != key {
			continue
		}
		if err := d.Delete(ctx, key); err != nil {
			return err
		}
		res.PrunedBlobs++
	}
	return nil
}

// pick resolves --at: empty means the newest complete snapshot; otherwise a full
// name or an unambiguous prefix.
func pick(all []Snapshot, at string) (Snapshot, error) {
	var matches []Snapshot
	for _, s := range all {
		if !s.Complete {
			continue
		}
		if s.Name == at {
			return s, nil
		}
		if strings.HasPrefix(s.Name, at) { // empty at matches all
			matches = append(matches, s)
		}
	}
	switch {
	case len(matches) == 0:
		return Snapshot{}, errors.New("no matching complete snapshot; options: 1) run `devbox-hub backup ls <dest>` and pass one of those names to --at (recommended); 2) check the destination path")
	case at != "" && len(matches) > 1:
		return Snapshot{}, fmt.Errorf("--at %q matches %d snapshots; options: 1) give the full name from `backup ls` (recommended); 2) omit --at for the newest", at, len(matches))
	}
	return matches[len(matches)-1], nil
}
