// Package history answers questions about a share's past snapshots: what a
// snapshot changed, where one file was changed or deleted, and what a file
// looked like. It reads manifests through a caller-supplied blob getter, so the
// CLI (authenticated blob reads) and the hub (local blob store) share it.
package history

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/manifest"
)

// ErrPruned means a snapshot's file list is no longer stored (garbage collected).
var ErrPruned = errors.New("not found on the hub: it may have been garbage collected, or the id is wrong")

// MinPrefix is the shortest accepted snapshot id prefix.
const MinPrefix = 8

const (
	cacheBytes   = 64 << 20
	cacheEntries = 128
)

// Reader loads and verifies manifests with a bounded in-process cache.
type Reader struct {
	get   func(hash string) ([]byte, error)
	mu    sync.Mutex
	items map[string]cached
	order []string // oldest first
	size  int
	limit int // cache bytes
}

type cached struct {
	m manifest.Manifest
	n int
}

// NewReader wraps get, which must return an error wrapping ErrPruned for a
// blob that does not exist.
func NewReader(get func(hash string) ([]byte, error)) *Reader {
	return &Reader{get: get, items: map[string]cached{}, limit: cacheBytes}
}

// Manifest returns the file list of snapshot id; "" is the empty tree. The
// returned value is shared with the cache and must not be modified.
func (r *Reader) Manifest(id string) (manifest.Manifest, error) {
	if id == "" {
		return manifest.Manifest{}, nil
	}
	r.mu.Lock()
	c, ok := r.items[id]
	r.mu.Unlock()
	if ok {
		return c.m, nil
	}
	b, err := r.get(id)
	if err != nil {
		return manifest.Manifest{}, err
	}
	if chunk.Hash(b) != id {
		return manifest.Manifest{}, fmt.Errorf("snapshot %s failed its integrity check", Short(id))
	}
	m, err := manifest.Unmarshal(b)
	if err != nil {
		return manifest.Manifest{}, fmt.Errorf("snapshot %s has an unreadable file list: %w", Short(id), err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.items[id]; !ok && len(b) <= r.limit/2 {
		for len(r.order) > 0 && (r.size+len(b) > r.limit || len(r.order) >= cacheEntries) {
			r.size -= r.items[r.order[0]].n
			delete(r.items, r.order[0])
			r.order = r.order[1:]
		}
		r.items[id] = cached{m, len(b)}
		r.order = append(r.order, id)
		r.size += len(b)
	}
	return m, nil
}

// Short abbreviates a snapshot id for display.
func Short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// AmbiguousError lists the snapshots a prefix could mean.
type AmbiguousError struct {
	Prefix     string
	Candidates []string
	More       int // matches beyond the listed candidates
}

func (e *AmbiguousError) Error() string {
	msg := fmt.Sprintf("snapshot prefix %q matches %d snapshots:\n  %s", e.Prefix, len(e.Candidates)+e.More, strings.Join(e.Candidates, "\n  "))
	if e.More > 0 {
		msg += fmt.Sprintf("\n  …and %d more; type more characters", e.More)
	}
	return msg
}

// ErrBadID and ErrNoMatch are Resolve's other failures.
var (
	ErrBadID   = fmt.Errorf("a snapshot id is %d to 64 lowercase hex characters", MinPrefix)
	ErrNoMatch = errors.New("no snapshot matches that id")
)

// ValidPrefix reports whether s can be a snapshot id or an accepted prefix.
func ValidPrefix(s string) bool {
	return len(s) >= MinPrefix && len(s) <= 64 && strings.Trim(s, "0123456789abcdef") == ""
}

// Resolve expands prefix to the one id in ids it names.
func Resolve(ids []string, prefix string) (string, error) {
	if !ValidPrefix(prefix) {
		return "", ErrBadID
	}
	var found []string
	for _, id := range ids {
		if strings.HasPrefix(id, prefix) && !slices.Contains(found, id) {
			found = append(found, id)
		}
	}
	switch len(found) {
	case 0:
		return "", ErrNoMatch
	case 1:
		return found[0], nil
	}
	return "", &AmbiguousError{Prefix: prefix, Candidates: found}
}

// Kinds of change.
const (
	Added    = "added"
	Modified = "modified"
	Deleted  = "deleted"
)

// Change is one file that differs between two snapshots. Size is the new size,
// or the previous size for a deletion.
type Change struct {
	Path    string `json:"path"`
	Change  string `json:"change"`
	Size    int64  `json:"size"`
	OldSize int64  `json:"old_size,omitempty"`
}

// Diff lists what changed from old to cur, sorted by path.
func Diff(old, cur manifest.Manifest) []Change {
	d := manifest.Diff(old, cur)
	om, cm := Index(old), Index(cur)
	out := []Change{}
	for _, p := range d.Added {
		out = append(out, Change{Path: p, Change: Added, Size: cm[p].Size})
	}
	for _, p := range d.Modified {
		out = append(out, Change{Path: p, Change: Modified, Size: cm[p].Size, OldSize: om[p].Size})
	}
	for _, p := range d.Deleted {
		out = append(out, Change{Path: p, Change: Deleted, Size: om[p].Size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Counts totals a change list.
type Counts struct {
	Added    int   `json:"added"`
	Modified int   `json:"modified"`
	Deleted  int   `json:"deleted"`
	Bytes    int64 `json:"bytes"` // logical size of added and modified files
}

// Count summarizes changes.
func Count(changes []Change) (c Counts) {
	for _, x := range changes {
		switch x.Change {
		case Added:
			c.Added++
		case Modified:
			c.Modified++
		case Deleted:
			c.Deleted++
			continue
		}
		c.Bytes += x.Size
	}
	return c
}

// Index maps a manifest's entries by path.
func Index(m manifest.Manifest) map[string]manifest.Entry {
	out := make(map[string]manifest.Entry, len(m.Entries))
	for _, e := range m.Entries {
		out[e.Path] = e
	}
	return out
}

// Scope keeps the files below sub and makes their paths relative to it, matching
// what a sub-path mount sees. An empty sub returns m unchanged.
func Scope(m manifest.Manifest, sub string) manifest.Manifest {
	sub = strings.Trim(sub, "/")
	if sub == "" {
		return m
	}
	var out manifest.Manifest
	for _, e := range m.Entries {
		if rel, ok := strings.CutPrefix(e.Path, sub+"/"); ok {
			e.Path = rel
			out.Entries = append(out.Entries, e)
		}
	}
	return out
}

// Find returns one entry of a manifest.
func Find(m manifest.Manifest, path string) (manifest.Entry, bool) {
	i, ok := slices.BinarySearchFunc(m.Entries, path, func(e manifest.Entry, p string) int { return strings.Compare(e.Path, p) })
	if ok {
		return m.Entries[i], true
	}
	// Manifests come from clients, so do not rely on them being sorted.
	for _, e := range m.Entries {
		if e.Path == path {
			return e, true
		}
	}
	return manifest.Entry{}, false
}

// Present is the event kind used when a snapshot's parent is gone, so whether it
// added or changed the file cannot be known.
const Present = "present"

// Snapshot is one row of a share's history.
type Snapshot struct {
	ID, Parent, Device string
	CreatedAt          int64
}

// Event is one snapshot that added, changed or deleted a file. Restore is the
// snapshot that holds the version this event refers to: for a deletion, the
// last one that still had the file.
type Event struct {
	Snapshot Snapshot
	Change   string
	Size     int64
	Restore  string
	Entry    manifest.Entry // the file as it is in Restore
}

// PathLog walks snapshots (newest first) and returns the events for path. holds
// is the newest listed snapshot that contains it ("" if none). pruned counts the
// snapshots whose file lists were unavailable. sub scopes paths like a mount.
func (r *Reader) PathLog(snaps []Snapshot, sub, path string) (events []Event, holds string, pruned int, err error) {
	// A snapshot's parent is usually the next one listed, so keep it.
	var keptID string
	var kept manifest.Manifest
	load := func(id string) (manifest.Manifest, error) {
		if id != "" && id == keptID {
			return kept, nil
		}
		return r.Manifest(id)
	}
	for _, s := range snaps {
		cur, err := load(s.ID)
		if errors.Is(err, ErrPruned) {
			pruned++
			continue
		}
		if err != nil {
			return nil, "", 0, err
		}
		now, has := Find(Scope(cur, sub), path)
		if has && holds == "" {
			holds = s.ID
		}
		old, err := load(s.Parent)
		if errors.Is(err, ErrPruned) {
			if has {
				events = append(events, Event{s, Present, now.Size, s.ID, now})
			}
			continue
		}
		if err != nil {
			return nil, "", 0, err
		}
		keptID, kept = s.Parent, old
		before, had := Find(Scope(old, sub), path)
		switch {
		case has && !had:
			events = append(events, Event{s, Added, now.Size, s.ID, now})
		case has && had && !manifest.SameContent(before, now):
			events = append(events, Event{s, Modified, now.Size, s.ID, now})
		case !has && had:
			events = append(events, Event{s, Deleted, before.Size, s.Parent, before})
		}
	}
	return events, holds, pruned, nil
}
