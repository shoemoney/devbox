package daemon

// A randomized model test: three boxes with different secret guards, ignore
// rules and symlink settings edit, sync and restore against one real hub.
//
//	DEVBOX_MODEL_SEED=n   first scenario seed (default 1)
//	DEVBOX_MODEL_TIME=5m  keep generating scenarios this long (default 15s)
//	DEVBOX_MODEL_TIME=0   run only the first scenario, to replay a failure
//	DEVBOX_MODEL_STRICT_RESTORE=1  fail, not just log, on restore violations
//
// Invariants, checked after every step:
//  1. a path leaves the hub head only if a box that could see it removed or
//     replaced it, or a restore asked for it;
//  2. no local bytes vanish: they stay on disk (conflict copies included) or
//     in a snapshot;
//  3. once edits stop the boxes converge;
//  4. idle boxes do not push back and forth;
//  5. a box adds or changes a hub entry only if its user wrote it.
//
// Syncs also run with injected failures (model_fault_test.go).

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math/rand"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

var modelPaths = []string{"f", "g", "d", "d/x", "d/y", "e", "l", "m", "secret1", "ig1", ".env"}

type modelBox struct {
	name     string
	extra    []string // secret patterns
	excludes []string // ignore rules
	links    bool

	c       *transport.Client
	g       *Guard
	mount   config.Mount
	base    string
	guard   *secret.Guard
	removed map[string]bool // entries this box's user destroyed
	made    map[string]bool // entries this box's user wrote, not yet on the hub
	// stuck holds hub removals this box did not apply, because it could not
	// (reported as skipped) or because the path was withheld: a deletion while
	// pending keeps the local copy, and a later push brings it back.
	stuck  map[string]bool
	bearer string
}

type model struct {
	t       *testing.T
	seed    int64
	rnd     *rand.Rand
	boxes   []*modelBox
	history map[string]bool // chunk hashes of every head seen
	heads   []string
	log     []string
	n       int
	now     int64
	restore []string // violations caused by a restore step
	fault   fault
}

func newModel(t *testing.T, seed int64) (*model, func()) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := &model{t: t, seed: seed, rnd: rand.New(rand.NewSource(seed)), history: map[string]bool{}, now: 1000}
	srv := httptest.NewServer(m.fault.wrap(hub.NewServer(db, store).Handler()))
	m.boxes = []*modelBox{
		{name: "a", links: true},
		{name: "b", links: true, extra: []string{"secret*"}, excludes: []string{"ig*"}},
		{name: "c", links: false, extra: []string{"d/y"}, excludes: []string{"/e"}},
	}
	for i, b := range m.boxes {
		bearer := join(t, db, srv.URL, b.name+strconv.FormatInt(seed, 10))
		b.c, b.bearer = transport.New(srv.URL), bearer
		b.c.SetBearer(bearer)
		if i == 0 {
			if err := b.c.Publish("s"); err != nil {
				t.Fatal(err)
			}
		}
		if b.guard, err = secret.New(b.extra); err != nil {
			t.Fatal(err)
		}
		b.g = &Guard{Dir: t.TempDir(), Host: b.name, Secret: b.guard}
		b.mount = config.Mount{Share: "s", Local: t.TempDir(), Hub: srv.URL, Exclude: b.excludes}
		b.removed, b.made, b.stuck = map[string]bool{}, map[string]bool{}, map[string]bool{}
	}
	return m, func() {
		srv.Close()
		db.Close()
		for _, b := range m.boxes {
			manifest.Forget(b.mount.Local)
		}
	}
}

func (m *model) failf(format string, args ...any) {
	m.t.Helper()
	m.t.Fatalf("seed %d: %s\nreplay: DEVBOX_MODEL_SEED=%d DEVBOX_MODEL_TIME=0 go test ./internal/daemon -run Model -v\nsteps:\n  %s",
		m.seed, fmt.Sprintf(format, args...), m.seed, strings.Join(m.log, "\n  "))
}

func (b *modelBox) disk(p string) string { return filepath.Join(b.mount.Local, filepath.FromSlash(p)) }

func (b *modelBox) ignore() *ignore.Matcher {
	ig, err := syncer.LoadIgnoreWith(b.mount.Local, b.excludes)
	if err != nil {
		panic(err)
	}
	return ig
}

// entriesAt names the manifest entries the thing at p on disk stands for.
func (b *modelBox) entriesAt(p string) []string {
	var out []string
	_ = filepath.WalkDir(b.disk(p), func(q string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(b.mount.Local, q)
		rel = filepath.ToSlash(rel)
		if d.Type()&fs.ModeSymlink != 0 {
			out = append(out, rel+manifest.LinkSuffix)
		}
		out = append(out, rel)
		return nil
	})
	return out
}

// destroy is the user removing whatever is at p.
func (b *modelBox) destroy(p string) {
	for _, e := range b.entriesAt(p) {
		b.removed[e] = true
	}
	_ = os.RemoveAll(b.disk(p))
}

// clear makes room for something new at p, swapping files, links and dirs.
func (b *modelBox) clear(p string) {
	parts := strings.Split(p, "/")
	for i := 1; i < len(parts); i++ {
		dir := strings.Join(parts[:i], "/")
		if info, err := os.Lstat(b.disk(dir)); err == nil && !info.IsDir() {
			b.destroy(dir)
		}
	}
	b.destroy(p)
	_ = os.MkdirAll(filepath.Dir(b.disk(p)), 0o755)
}

func (m *model) pick(list []string) string { return list[m.rnd.Intn(len(list))] }

func (m *model) edit(b *modelBox) {
	p := m.pick(modelPaths)
	switch k := m.rnd.Intn(10); {
	case k < 5:
		b.clear(p)
		m.n++
		content := fmt.Sprintf("%s-%d", b.name, m.n)
		if err := os.WriteFile(b.disk(p), []byte(content), 0o644); err != nil {
			m.failf("write: %v", err)
		}
		b.made[p] = true
		m.log = append(m.log, fmt.Sprintf("%s writes %s = %s", b.name, p, content))
	case k < 7:
		b.destroy(p)
		m.log = append(m.log, fmt.Sprintf("%s deletes %s", b.name, p))
	default:
		target := m.pick([]string{"f", "g", "d", "d/x", "l", "nowhere", ".env"})
		if rel, err := filepath.Rel(path.Dir(p), target); err == nil {
			target = filepath.ToSlash(rel)
		}
		if m.rnd.Intn(12) == 0 {
			target = "/etc/hostname"
		}
		b.clear(p)
		if err := os.Symlink(target, b.disk(p)); err != nil {
			m.failf("link: %v", err)
		}
		b.made[p+manifest.LinkSuffix] = true
		m.log = append(m.log, fmt.Sprintf("%s links %s -> %s", b.name, p, target))
	}
}

// local collects what a box holds: file contents and link stubs.
func (b *modelBox) local() map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(b.mount.Local, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(b.mount.Local, p)
		rel = filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			if rel == ".devbox" {
				return filepath.SkipDir
			}
		case d.Type()&fs.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			out[rel] = string(manifest.EncodeLink(filepath.ToSlash(target)))
		default:
			data, err := os.ReadFile(p)
			if err == nil {
				out[rel] = string(data)
			}
		}
		return nil
	})
	return out
}

func (m *model) head() map[string]manifest.Entry {
	b := m.boxes[0]
	id, err := b.c.Head("s")
	if err != nil {
		m.failf("head: %v", err)
	}
	out := map[string]manifest.Entry{}
	if id == "" {
		return out
	}
	blob, err := b.c.GetBlob(id)
	if err != nil {
		m.failf("head blob: %v", err)
	}
	man, err := manifest.Unmarshal(blob)
	if err != nil {
		m.failf("manifest: %v", err)
	}
	for _, e := range man.Entries {
		out[e.Path] = e
		for _, h := range e.Chunks {
			m.history[h] = true
		}
	}
	if len(m.heads) == 0 || m.heads[len(m.heads)-1] != id {
		m.heads = append(m.heads, id)
	}
	return out
}

// sees reports whether b takes any part in the entry p.
func (b *modelBox) sees(ig *ignore.Matcher, p string) bool {
	q, stub := manifest.LinkPath(p)
	if b.guard.Blocked(p) || ig.Match(p, false) {
		return false
	}
	return !stub || (!b.guard.Blocked(q) && !ig.Match(q, false))
}

// check runs op on b and holds invariants 1 and 2 across it.
func (m *model) check(b *modelBox, restored bool, op func()) {
	manifest.SetSymlinks(b.links)
	before, had := m.head(), b.local()
	pending := b.withheld()
	m.noteStuck(b, pending, before)
	op()
	after, has := m.head(), b.local()
	m.noteStuck(b, pending, after)
	report := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		if restored && os.Getenv("DEVBOX_MODEL_STRICT_RESTORE") == "" {
			m.restore = append(m.restore, fmt.Sprintf("seed %d: %s", m.seed, msg))
			return
		}
		m.failf("%s", msg)
	}
	if restored {
		// What a restore takes off this disk, the restore asked for.
		for p := range had {
			if _, ok := has[p]; !ok {
				b.removed[p], b.removed[p+manifest.LinkSuffix] = true, true
			}
		}
	}
	ig := b.ignore()
	for p := range before {
		if _, ok := after[p]; ok || restored && b.sees(ig, p) {
			continue
		}
		// removed is only set for what was on the box's disk, so it did see
		// it (a stub file can be held even where the link would not be made).
		if !b.removed[p] || b.guard.Blocked(p) || ig.Match(p, false) {
			report("invariant 1: %q left the hub head through box %s, which did not remove it (sees it: %v)", p, b.name, b.sees(ig, p))
		}
	}
	for p, e := range after {
		if old, ok := before[p]; ok && slices.Equal(old.Chunks, e.Chunks) {
			continue
		}
		if !restored && !b.made[p] && !b.stuck[p] && !strings.Contains(p, ".conflict-") {
			report("invariant 5: box %s put %q on the hub without its user writing it", b.name, p)
		}
	}
	kept := map[string]bool{}
	for _, content := range has {
		kept[content] = true
	}
	for p, content := range had {
		if !kept[content] && !m.history[chunk.Hash([]byte(content))] {
			report("invariant 2: %s lost %q = %q: not on disk and in no snapshot", b.name, p, content)
		}
	}
}

func (m *model) sync(b *modelBox, readOnlyDir string) (syncer.PullResult, error) {
	var pr syncer.PullResult
	var err error
	m.check(b, false, func() {
		if readOnlyDir != "" {
			dir := b.disk(readOnlyDir)
			if info, serr := os.Lstat(dir); serr == nil && info.IsDir() {
				_ = os.Chmod(dir, 0o555)
				defer os.Chmod(dir, 0o755)
			}
		}
		m.now++
		var base string
		base, pr, err = b.g.Sync(b.c, b.mount, b.base, m.now, b.excludes, nil)
		m.noteSkipped(b, pr)
		if err == nil {
			b.base = base
		}
	})
	if err == nil {
		m.published(b)
	}
	return pr, err
}

// noteStuck remembers paths the box was told to skip, or had withheld, that
// the hub no longer has.
func (m *model) noteStuck(b *modelBox, paths map[string]bool, head map[string]manifest.Entry) {
	for p := range paths {
		if _, ok := head[p]; !ok {
			b.stuck[p] = true
		}
	}
}

func (m *model) noteSkipped(b *modelBox, pr syncer.PullResult) {
	skipped := map[string]bool{}
	for _, p := range pr.Skipped {
		skipped[p] = true
	}
	m.noteStuck(b, skipped, m.head())
}

// published forgets the user's intents the hub now reflects.
func (m *model) published(b *modelBox) {
	head, has := m.head(), b.local()
	for p := range b.made {
		q, stub := manifest.LinkPath(p)
		content, here := has[p]
		if stub {
			content, here = has[q]
		}
		if e, ok := head[p]; ok && here && len(e.Chunks) == 1 && e.Chunks[0] == chunk.Hash([]byte(content)) {
			delete(b.made, p)
		}
	}
	for p := range b.removed {
		if _, ok := head[p]; !ok {
			delete(b.removed, p)
		}
	}
}

func (m *model) step() {
	b := m.boxes[m.rnd.Intn(len(m.boxes))]
	switch k := m.rnd.Intn(100); {
	case k < 45:
		m.edit(b)
	case k < 73:
		m.faultySync(b)
	case k < 85:
		m.log = append(m.log, b.name+" syncs")
		if _, err := m.sync(b, ""); err != nil {
			m.failf("sync of %s: %v", b.name, err)
		}
	case k < 93:
		dir := m.pick([]string{".", "d"})
		m.log = append(m.log, fmt.Sprintf("%s syncs while %s is not writable", b.name, dir))
		_, _ = m.sync(b, dir) // may fail; the invariants still hold
	default:
		if len(m.heads) == 0 {
			return
		}
		snap := m.heads[m.rnd.Intn(len(m.heads))]
		m.log = append(m.log, fmt.Sprintf("%s restores head #%d", b.name, slices.Index(m.heads, snap)))
		m.check(b, true, func() {
			m.now++
			// An error is a refusal; the invariants are what matter.
			if _, err := syncer.Restore(b.c, b.mount.Local, "s", "", snap, "", b.name, m.now, b.ignore(), b.guard, nil); err == nil {
				if head, err := b.c.Head("s"); err == nil {
					b.base = head
				}
			}
		})
	}
}

func (b *modelBox) withheld() map[string]bool {
	out := map[string]bool{}
	files, _ := filepath.Glob(filepath.Join(b.mount.Local, ".devbox", "withheld-*.json"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err == nil {
			_ = json.Unmarshal(data, &out)
		}
	}
	return out
}

// related reports p equal to, above or below a path in set.
func related(set map[string]bool, p string) bool {
	for q := range set {
		if p == q || strings.HasPrefix(p, q+"/") || strings.HasPrefix(q, p+"/") {
			return true
		}
	}
	return false
}

// settle stops the edits and checks invariants 3 and 4.
func (m *model) settle() {
	round := func(quiet bool) {
		for _, b := range m.boxes {
			before := ""
			if quiet {
				before, _ = b.c.Head("s")
			}
			m.log = append(m.log, b.name+" syncs (settling)")
			pr, err := m.sync(b, "")
			if err != nil {
				m.failf("invariant 3: %s cannot sync: %v", b.name, err)
			}
			if !quiet {
				continue
			}
			if after, _ := b.c.Head("s"); after != before {
				m.failf("invariant 4: idle box %s moved the head", b.name)
			}
			if len(pr.Written)+len(pr.Deleted)+len(pr.Conflicts) > 0 {
				m.failf("invariant 4: idle box %s still changes files: %+v", b.name, pr)
			}
		}
	}
	for range 4 {
		round(false)
	}
	round(true)
	round(true)

	head := m.head()
	for _, b := range m.boxes {
		manifest.SetSymlinks(b.links)
		ig, pending := b.ignore(), b.withheld()
		local, _, err := manifest.Build(b.mount.Local, ig, b.guard)
		if err != nil {
			m.failf("build: %v", err)
		}
		mine := map[string]manifest.Entry{}
		for _, e := range local.Entries {
			mine[e.Path] = e
		}
		for p, e := range head {
			if !b.sees(ig, p) || pending[p] {
				continue
			}
			if q, stub := manifest.LinkPath(p); stub && manifest.IsLink(b.mount.Local, q) && mine[p].Path == "" {
				continue // a link this box does not sync sits there
			}
			if manifest.IsLink(b.mount.Local, p) && mine[p].Path == "" {
				continue
			}
			if got, ok := mine[p]; !ok || !slices.Equal(got.Chunks, e.Chunks) {
				m.failf("invariant 3: %s differs from the head at %q (present: %v) and it is not pending", b.name, p, ok)
			}
		}
		for p := range mine {
			if _, ok := head[p]; !ok && !related(pending, p) {
				m.failf("invariant 3: %s holds %q, which never reaches the hub", b.name, p)
			}
		}
	}
}

func TestModel(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("failed writes need a non-root user")
	}
	if err := os.Symlink("x", filepath.Join(t.TempDir(), "probe")); err != nil {
		t.Skip(err)
	}
	defer manifest.SetSymlinks(true)
	seed, budget := int64(1), 15*time.Second
	if s := os.Getenv("DEVBOX_MODEL_SEED"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seed = n
	}
	if s := os.Getenv("DEVBOX_MODEL_TIME"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		budget = d
	}
	start, count := time.Now(), 0
	var restore []string
	for i := int64(0); i == 0 || time.Since(start) < budget; i++ {
		// A subtest releases each scenario's temp dirs as it ends.
		t.Run(strconv.FormatInt(seed+i, 10), func(t *testing.T) {
			m, done := newModel(t, seed+i)
			defer done()
			for range 30 {
				m.step()
			}
			m.settle()
			restore = append(restore, m.restore...)
		})
		count++
		if t.Failed() {
			break
		}
	}
	t.Logf("model: first seed %d, %d scenarios, %d restore violations", seed, count, len(restore))
	for _, v := range restore[:min(len(restore), 10)] {
		t.Log("restore: " + v)
	}
}
