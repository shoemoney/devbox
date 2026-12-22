package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	ownerName    = "hub"
	cursorKey    = ".scrub-cursor"
	tmpPattern   = ".backup-tmp-*"
	// Legacy names the database an old-format backup keeps at the top level.
	Legacy     = "legacy"
	nameLayout = "20060102T150405.000000000Z"
	// An unfinished snapshot younger than this may still be in progress.
	staleAfter = 24 * time.Hour
)

// A local run re-hashes 1/scrubShare of the blobs already there, and at least
// scrubMin, so every blob is re-read within about scrubShare runs.
var (
	scrubShare = 8
	scrubMin   = 64
)

// ErrBusy means another process holds a backup lock.
var ErrBusy = errors.New("a backup, verify or restore is using this destination or data directory; options: 1) wait for it to finish (recommended); 2) use a different destination")

type fileInfo struct {
	Path   string `json:"path,omitempty"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type snapshotManifest struct {
	Format    int        `json:"format"`
	HubID     string     `json:"hub_id"`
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
	// Adopt treats snapshots other hubs left at Dest as this hub's from now on.
	Adopt bool
	// AdoptLegacy confirms that an unmarked old-format directory is a backup.
	AdoptLegacy bool
}

// Result describes a finished backup.
type Result struct {
	Snapshot    string `json:"snapshot"`
	Destination string `json:"destination"`
	Blobs       int    `json:"blobs"`
	Copied      int    `json:"copied"`
	// Checked blobs were re-hashed at the destination; Repaired ones were bad.
	Checked         int   `json:"checked"`
	Repaired        int   `json:"repaired"`
	Bytes           int64 `json:"bytes"`
	PrunedSnapshots int   `json:"pruned_snapshots"`
	PrunedBlobs     int   `json:"pruned_blobs"`
	Tailscale       bool  `json:"tailscale"`
	// PruneSkipped explains why retention did nothing although it was due.
	PruneSkipped string `json:"prune_skipped,omitempty"`
}

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func shaFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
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

// HubBlobs returns a hash-verified reader of a hub data directory's blobs.
func HubBlobs(dataDir string) (func(string) ([]byte, error), error) {
	if _, err := os.Stat(filepath.Join(dataDir, dbName)); err != nil {
		return nil, fmt.Errorf("no hub database in %s; options: 1) pass --data with the hub's data directory (recommended); 2) restore from another snapshot instead", dataDir)
	}
	src, err := blobstore.NewDisk(filepath.Join(dataDir, "blobs"))
	if err != nil {
		return nil, err
	}
	return func(h string) ([]byte, error) {
		b, err := src.Get(h)
		if err == nil && chunk.Hash(b) != h {
			err = errors.New("corrupt (hash mismatch)")
		}
		if err != nil {
			return nil, fmt.Errorf("hub blob %s: %w", h, err)
		}
		return b, nil
	}, nil
}

// snapshotIDs lists the snapshot (manifest blob) ids a database file refers to.
// Opening a database may migrate it, so with keep set it works on a copy in dir
// and leaves db as it was.
func snapshotIDs(db, dir string, keep bool) ([]string, error) {
	f, err := os.Open(db)
	if err != nil {
		return nil, err
	}
	header := make([]byte, 16)
	_, err = io.ReadFull(f, header)
	f.Close()
	if err != nil || string(header) != "SQLite format 3\x00" {
		return nil, errors.New("not a SQLite database")
	}
	p := db
	if keep {
		tmp, err := os.MkdirTemp(dir, "open-*")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(tmp)
		p = filepath.Join(tmp, dbName)
		if err := copyFile(p, db); err != nil {
			return nil, err
		}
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

func overlaps(a, b string) bool { return within(a, b) || within(b, a) }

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

// CheckDest rejects a local destination that overlaps the hub it backs up:
// retention deletes blobs under it.
func CheckDest(d Dest, dataDir, tailscaleDir string) error {
	l, ok := d.(localDest)
	if !ok {
		return nil
	}
	_, lockErr := os.Stat(filepath.Join(l.root, ".lock"))
	_, serveErr := os.Stat(filepath.Join(l.root, ".serve.lock"))
	if overlaps(dataDir, l.root) || lockErr == nil || serveErr == nil {
		return fmt.Errorf("destination %s overlaps a hub data directory; options: 1) use a directory outside it, ideally on another disk (recommended); 2) use s3://bucket/prefix", l.root)
	}
	if tailscaleDir != "" && overlaps(tailscaleDir, l.root) {
		return fmt.Errorf("destination %s overlaps the Tailscale identity directory %s; options: 1) use a directory outside it (recommended); 2) use s3://bucket/prefix", l.root, tailscaleDir)
	}
	return nil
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
	if err := CheckDest(o.Dest, o.DataDir, o.TailscaleDir); err != nil {
		return res, err
	}
	// A refused directory gets no lock file or anything else.
	if _, err := admit(ctx, o.Dest, o.AdoptLegacy); err != nil {
		return res, err
	}
	if l, ok := o.Dest.(localDest); ok {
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

	// Before anything is written or deleted there.
	if err := identify(ctx, o.Dest, o.AdoptLegacy); err != nil {
		return res, err
	}
	unlock, err := writeLock(ctx, o.Dest)
	if err != nil {
		return res, err
	}
	defer unlock()
	owners, err := hubIDs(o.DataDir)
	if err != nil {
		return res, err
	}
	if o.Adopt {
		snaps, err := List(ctx, o.Dest)
		if err != nil {
			return res, err
		}
		for _, s := range snaps {
			if s.HubID != "" && !slices.Contains(owners, s.HubID) {
				owners = append(owners, s.HubID)
			}
		}
		if err := writeHubIDs(o.DataDir, owners); err != nil {
			return res, err
		}
	}
	// Temp files live beside the database, not in a possibly RAM-backed /tmp.
	if stale, err := filepath.Glob(filepath.Join(o.DataDir, tmpPattern)); err == nil {
		for _, p := range stale {
			_ = os.RemoveAll(p) // left by a crash; we hold the only run lock
		}
	}
	tmp, err := os.MkdirTemp(o.DataDir, tmpPattern)
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)

	now := time.Now().UTC()
	res.Snapshot = now.Format(nameLayout)
	sm := snapshotManifest{Format: 1, HubID: owners[0], CreatedAt: now}
	// First write: even an unfinished snapshot says whose it is.
	if err := o.Dest.Put(ctx, snapKey(res.Snapshot, ownerName), []byte(owners[0])); err != nil {
		return res, err
	}
	db, local, err := copyState(ctx, o, tmp, &res, &sm)
	if err != nil {
		return res, err
	}
	if o.TailscaleDir != "" {
		if err := copyTailscale(ctx, o, &res, &sm); err != nil {
			return res, err
		}
	}
	sum, size, err := shaFile(db)
	if err != nil {
		return res, err
	}
	if err := o.Dest.PutFile(ctx, snapKey(res.Snapshot, dbName), db); err != nil {
		return res, err
	}
	res.Bytes += size
	sm.DB = fileInfo{Size: size, SHA256: sum}
	mb, err := json.MarshalIndent(sm, "", "  ")
	if err != nil {
		return res, err
	}
	// Last write: only now does the snapshot exist.
	if err := o.Dest.Put(ctx, snapKey(res.Snapshot, manifestName), mb); err != nil {
		return res, err
	}
	if o.Keep > 0 {
		if err := prune(ctx, o.Dest, o.Keep, owners, tmp, local, &res); err != nil {
			// The backup itself is complete; say so instead of failing it.
			res.PruneSkipped = err.Error()
		}
	}
	return res, nil
}

// copyState snapshots the database into tmp and copies the blobs it references
// that the destination lacks. The data lock keeps gc from removing any of them
// meanwhile; pushes are not blocked. It also returns a verified reader for the
// hub's own blobs, which retention uses to avoid downloading manifests.
func copyState(ctx context.Context, o Options, tmp string, res *Result, sm *snapshotManifest) (string, func(string) ([]byte, error), error) {
	fail := func(err error) (string, func(string) ([]byte, error), error) { return "", nil, err }
	if o.Lock != nil {
		release, err := o.Lock()
		if err != nil {
			return fail(err)
		}
		defer release()
	}
	// Its own handle reads under WAL while the serving one keeps committing. It
	// must not migrate: a backup taken with a new release before the upgrade has
	// to leave the old hub able to start, and be a way back to it.
	db := filepath.Join(tmp, dbName)
	if err := meta.CopyDatabase(filepath.Join(o.DataDir, dbName), db); err != nil {
		return fail(fmt.Errorf("snapshot database: %w", err))
	}
	ids, err := snapshotIDs(db, tmp, true) // db is uploaded afterwards
	if err != nil {
		return fail(fmt.Errorf("read database snapshot: %w", err))
	}
	have, err := o.Dest.List(ctx, "blobs/")
	if err != nil {
		return fail(err)
	}
	source, err := HubBlobs(o.DataDir)
	if err != nil {
		return fail(err)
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
		return fail(sourceError(err))
	}
	// put copies one blob from the hub.
	put := func(h string) (int64, error) {
		b, err := source(h)
		if err != nil {
			return 0, sourceError(err)
		}
		if err := o.Dest.Put(ctx, blobKey(h), b); err != nil {
			return 0, err
		}
		res.Bytes += int64(len(b))
		return int64(len(b)), nil
	}
	var present []string // already there with the right size
	for _, h := range refs {
		if err := ctx.Err(); err != nil {
			return fail(err)
		}
		size, ok := have[blobKey(h)]
		info, statErr := os.Stat(filepath.Join(o.DataDir, "blobs", h[:2], h))
		switch {
		case statErr == nil && ok && size == info.Size():
			present = append(present, h)
		case statErr != nil && ok:
			// Gone from the hub: the destination copy stands in if it verifies.
			if _, err := getBlob(ctx, o.Dest, h); err != nil {
				return fail(sourceError(err))
			}
		default:
			if size, err = put(h); err != nil {
				return fail(err)
			}
			res.Copied++
		}
		sm.BlobBytes += size
	}
	res.Blobs, sm.Blobs = len(refs), len(refs)
	if _, ok := o.Dest.(localDest); ok {
		if err := scrub(ctx, o.Dest, present, put, res); err != nil {
			return fail(err)
		}
	}
	return db, source, nil
}

// scrub re-hashes the next share of the blobs the size check accepted, which is
// the only way to notice same-size damage, and copies bad ones again. Remote
// destinations skip it: reading blobs back would cost what incremental saves.
func scrub(ctx context.Context, d Dest, present []string, put func(string) (int64, error), res *Result) error {
	if len(present) == 0 {
		return nil
	}
	last, err := d.Get(ctx, cursorKey)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	start, found := slices.BinarySearch(present, string(last))
	if found {
		start++
	}
	n := min(len(present), max(scrubMin, (len(present)+scrubShare-1)/scrubShare))
	var h string
	for i := range n {
		if err := ctx.Err(); err != nil {
			return err
		}
		h = present[(start+i)%len(present)]
		res.Checked++
		if _, err := getBlob(ctx, d, h); err != nil {
			if _, err := put(h); err != nil {
				return err
			}
			res.Repaired++
		}
	}
	return d.Put(ctx, cursorKey, []byte(h))
}

func sourceError(err error) error {
	return fmt.Errorf("%w; no snapshot written. Options: 1) run `devbox-hub fsck` and recover that blob from an earlier backup (recommended); 2) if it belongs to an old snapshot, run `devbox-hub gc` and retry", err)
}

func copyTailscale(ctx context.Context, o Options, res *Result, sm *snapshotManifest) error {
	add := func(rel, p string) error {
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := o.Dest.Put(ctx, snapKey(res.Snapshot, "tailscale/"+rel), b); err != nil {
			return err
		}
		sm.Tailscale = append(sm.Tailscale, fileInfo{Path: rel, Size: int64(len(b)), SHA256: sha(b)})
		res.Bytes += int64(len(b))
		res.Tailscale = true
		return nil
	}
	err := walkIdentity(o.TailscaleDir, add)
	if err == nil && !res.Tailscale {
		err = fmt.Errorf("%s holds no identity files", o.TailscaleDir)
	}
	if err != nil {
		return fmt.Errorf("copy Tailscale identity: %w; options: 1) point --tailscale-state-dir at the hub's identity and run as the hub's user (recommended); 2) drop --include-tailscale and re-join after restore", err)
	}
	return nil
}

// walkIdentity visits the identity files. Only dir itself may be a link out:
// anything below that resolves elsewhere would put unrelated, possibly secret,
// files into the backup.
func walkIdentity(dir string, add func(rel, path string) error) error {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	return filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			target, err := filepath.EvalSymlinks(p)
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if !within(root, target) {
				return fmt.Errorf("%s links outside the identity directory, to %s", p, target)
			}
		}
		// A link to a directory inside is walked under its real name.
		if info, err := os.Stat(p); err != nil || !info.Mode().IsRegular() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return add(filepath.ToSlash(rel), p)
	})
}

// Snapshot describes one entry at a destination.
type Snapshot struct {
	Name      string    `json:"name"`
	HubID     string    `json:"hub_id,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	Complete  bool      `json:"complete"`
	Blobs     int       `json:"blobs"`
	BlobBytes int64     `json:"blob_bytes"`
	Tailscale bool      `json:"tailscale"`
	// Problem is set when a manifest exists but cannot be used.
	Problem string `json:"problem,omitempty"`
	// BlocksRetention marks a snapshot that stops all pruning until removed.
	BlocksRetention bool `json:"blocks_retention,omitempty"`
	manifest        snapshotManifest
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
			b, err := d.Get(ctx, snapKey(name, manifestName))
			if err != nil {
				return nil, err
			}
			var m snapshotManifest
			switch err := json.Unmarshal(b, &m); {
			case err != nil:
				s.Problem = "unreadable manifest: " + err.Error()
			case m.Format != 1:
				s.Problem = fmt.Sprintf("unknown manifest format %d (written by a newer devbox?)", m.Format)
			default:
				s.Complete, s.manifest, s.HubID = true, m, m.HubID
				s.Blobs, s.BlobBytes, s.Tailscale = m.Blobs, m.BlobBytes, len(m.Tailscale) > 0
			}
		} else if _, ok := objs[snapKey(name, ownerName)]; ok {
			b, err := d.Get(ctx, snapKey(name, ownerName))
			if err != nil {
				return nil, err
			}
			s.HubID = strings.TrimSpace(string(b))
		}
		s.BlocksRetention = s.Problem != ""
		out = append(out, s)
	}
	return out, nil
}

// load downloads a snapshot's database into dir, checks it against the manifest
// if it has one, and returns its path and blob references. keep leaves the
// downloaded file unmodified.
func load(ctx context.Context, d Dest, s Snapshot, dir string, keep bool, read func(string) ([]byte, error)) (db string, refs []string, err error) {
	db = filepath.Join(dir, "load-"+dbName)
	for _, side := range []string{"-wal", "-shm"} {
		_ = os.Remove(db + side) // of the previous snapshot read here
	}
	if err := d.GetFile(ctx, snapKey(s.Name, dbName), db); err != nil {
		return "", nil, fmt.Errorf("database: %w", err)
	}
	if s.Complete && s.Name != Legacy {
		sum, _, err := shaFile(db)
		if err != nil {
			return "", nil, err
		}
		if sum != s.manifest.DB.SHA256 {
			return "", nil, errors.New("database: corrupt (checksum mismatch)")
		}
	}
	ids, err := snapshotIDs(db, dir, keep)
	if err != nil {
		return "", nil, fmt.Errorf("database: %w", err)
	}
	refs, err = references(ids, read)
	return db, refs, err
}

// prune drops snapshots beyond keep, then blobs no remaining snapshot needs.
// It deletes nothing unless every kept database could be read and every snapshot
// belongs to this hub.
func prune(ctx context.Context, d Dest, keep int, owners []string, tmp string, local func(string) ([]byte, error), res *Result) error {
	all, err := List(ctx, d)
	if err != nil {
		return err
	}
	var complete, drop, kept, unfinished []Snapshot
	for _, s := range all {
		if s.Problem != "" {
			return fmt.Errorf("nothing pruned: snapshot %s has an %s", s.Name, s.Problem)
		}
		// An unfinished snapshot with no id wrote nothing but that file's temp.
		if s.Name != Legacy && (s.Complete || s.HubID != "") && !slices.Contains(owners, s.HubID) {
			return fmt.Errorf("nothing pruned: snapshot %s was written by a different hub, and retention would delete its backups. If this hub replaced that one (restored from it), run `devbox-hub backup %s --data <dir> --adopt` once; otherwise give each hub its own destination", s.Name, d)
		}
		switch {
		case s.Name == Legacy:
			kept = append(kept, s) // never deleted automatically
		case s.Complete:
			complete = append(complete, s)
		case time.Since(s.CreatedAt) > staleAfter:
			drop = append(drop, s)
		default:
			unfinished = append(unfinished, s)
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
	release, err := pruneLock(ctx, d)
	if err != nil {
		return err
	}
	defer release()
	// A hub may have been started on the destination since the run began.
	if err := refuseHubDir(ctx, d); err != nil {
		return fmt.Errorf("nothing pruned: %w", err)
	}
	cache := map[string][]byte{}
	// Blobs are content-addressed, so a verified hub copy equals the stored one.
	read := func(h string) ([]byte, error) {
		if b, ok := cache[h]; ok {
			return b, nil
		}
		b, err := local(h)
		if err != nil {
			b, err = getBlob(ctx, d, h)
		}
		if err == nil {
			cache[h] = b
		}
		return b, err
	}
	// A recent unfinished snapshot may still be completed, so once its database
	// is there, what it refers to is live too.
	for _, s := range unfinished {
		key := snapKey(s.Name, dbName)
		objs, err := d.List(ctx, key)
		if err != nil {
			return err
		}
		if _, ok := objs[key]; ok {
			kept = append(kept, s)
		}
	}
	live := map[string]bool{}
	for _, s := range kept {
		_, refs, err := load(ctx, d, s, tmp, false, read)
		if err != nil {
			return fmt.Errorf("nothing pruned: kept snapshot %s is unreadable: %w", s.Name, err)
		}
		for _, h := range refs {
			live[blobKey(h)] = true
		}
	}
	// Blobs first, then snapshots again: a writer records its snapshot before
	// its first blob, so whoever put a listed blob there shows up now.
	blobs, err := d.ListTimes(ctx, "blobs/")
	if err != nil {
		return err
	}
	again, err := List(ctx, d)
	if err != nil {
		return err
	}
	seen := map[string]Snapshot{}
	for _, s := range all {
		seen[s.Name] = s
	}
	for _, s := range again {
		if was, ok := seen[s.Name]; !ok || was.HubID != s.HubID || was.Complete != s.Complete {
			return fmt.Errorf("nothing pruned: snapshot %s appeared or changed while retention ran, so another backup is writing here; retention runs again with the next backup", s.Name)
		}
	}
	_, locked := d.(localDest)
	for _, s := range drop {
		files, err := d.List(ctx, "snapshots/"+s.Name+"/")
		if err != nil {
			return err
		}
		// The manifest goes first so a half-pruned snapshot never looks complete;
		// the owner file goes last so it never looks ownerless.
		m, o := snapKey(s.Name, manifestName), snapKey(s.Name, ownerName)
		rank := func(k string) int {
			switch k {
			case m:
				return 0
			case o:
				return 2
			}
			return 1
		}
		keys := make([]string, 0, len(files))
		for k := range files {
			keys = append(keys, k)
		}
		slices.SortFunc(keys, func(a, b string) int { return rank(a) - rank(b) })
		for _, key := range keys {
			if err := d.Delete(ctx, key); err != nil {
				return err
			}
		}
		res.PrunedSnapshots++
	}
	for key, written := range blobs {
		// Without a file lock, a blob newer than a lease may belong to a writer
		// whose lease this run has not seen.
		if !locked && time.Since(written) < leaseTTL {
			continue
		}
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
