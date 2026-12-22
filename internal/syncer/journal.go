package syncer

// The pull journal. A pull can stop anywhere (network, disk, kill), and even a
// finished one may never have its base saved. The next pull would then read what
// was already applied as the user's own edits, and a later push would publish
// them, deletions included. So before touching the tree, Pull records what it is
// about to apply.

import (
	"encoding/json"
	"os"
	"slices"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/manifest"
)

type journal struct {
	// Base is the saved snapshot these applications started from. A caller
	// passing any other base has saved a newer state: the journal is obsolete.
	Base string `json:"base"`
	// Changed lists, per path, every version a pull from Base set out to apply,
	// oldest first; nil is a removal.
	Changed map[string][]*manifest.Entry `json:"changed"`
	// Done marks paths a restore or deploy finished applying: the last version
	// is what this box holds, so anything else there now is the user's doing.
	Done map[string]bool `json:"done,omitempty"`
	// Ours marks paths a restore or deploy recorded. A daemon may save a base
	// from before it afterwards, so these outlive a change of base, until a
	// pull has reconciled them.
	Ours map[string]bool `json:"ours,omitempty"`
}

func journalPath(root, share, subpath string) string {
	return diskPath(root, ".devbox/applying-"+chunk.Hash([]byte(share+"\x00"+subpath))+".json")
}

func loadJournal(root, share, subpath, base string) (journal, error) {
	j := journal{}
	b, err := os.ReadFile(journalPath(root, share, subpath))
	if err != nil && !os.IsNotExist(err) {
		return j, err
	}
	if err == nil {
		if err := json.Unmarshal(b, &j); err != nil {
			return j, err
		}
		if j.Base != base {
			kept := map[string][]*manifest.Entry{}
			for p := range j.Ours {
				if v, ok := j.Changed[p]; ok {
					kept[p] = v
				}
			}
			j.Changed = kept
			if len(kept) == 0 {
				if err := removeJournal(root, share, subpath); err != nil {
					return j, err
				}
			}
		}
	}
	j.Base = base
	if j.Changed == nil {
		j.Changed = map[string][]*manifest.Entry{}
	}
	if j.Done == nil {
		j.Done = map[string]bool{}
	}
	if j.Ours == nil {
		j.Ours = map[string]bool{}
	}
	return j, nil
}

func removeJournal(root, share, subpath string) error {
	if err := os.Remove(journalPath(root, share, subpath)); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func sameBytes(a, b manifest.Entry) bool {
	return a.Size == b.Size && slices.Equal(a.Chunks, b.Chunks)
}

// record adds what applying theirs over base would change, and makes it durable.
func (j journal) record(root, share, subpath string, base, theirs map[string]manifest.Entry) error {
	added := false
	for p := range unionKeys(base, theirs) {
		b, bOK := base[p]
		t, tOK := theirs[p]
		if bOK == tOK && (!tOK || sameBytes(b, t)) {
			continue
		}
		var version *manifest.Entry
		if tOK {
			version = &t
		}
		if old := j.Changed[p]; len(old) > 0 {
			last := old[len(old)-1]
			if (last == nil) == (version == nil) && (version == nil || sameBytes(*last, *version)) {
				continue
			}
		}
		j.Changed[p] = append(j.Changed[p], version)
		delete(j.Done, p)
		added = true
	}
	if !added {
		return nil
	}
	return j.save(root, share, subpath)
}

func (j journal) save(root, share, subpath string) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	return atomicWrite(journalPath(root, share, subpath), b, 0o600)
}

// rebase rewrites base to what is really applied. A path holding a recorded
// version is at that version, not edited. A path that is missing while a pull
// was changing it is treated as never applied, so the hub's entry returns
// instead of being deleted. skip names paths withheld by ignore or guard rules.
func (j journal) rebase(base, ours map[string]manifest.Entry, skip func(string) bool) {
	for p, versions := range j.Changed {
		if skip(p) {
			continue
		}
		if j.Done[p] {
			if last := versions[len(versions)-1]; last != nil {
				base[p] = *last
			} else {
				delete(base, p)
			}
			continue
		}
		have, ok := ours[p]
		if !ok {
			delete(base, p)
			continue
		}
		for i := len(versions) - 1; i >= 0; i-- {
			if versions[i] != nil && sameBytes(*versions[i], have) {
				base[p] = *versions[i]
				break
			}
		}
	}
}

// begin records that a restore or deploy is about to change current into
// target, so a killed run is not read as the user's own work. finish marks it
// complete; abandon drops it after a rollback left the tree as it was.
func beginApply(root, share, subpath, base string, current, target map[string]manifest.Entry) (finish, abandon func() error, err error) {
	previous, rerr := os.ReadFile(journalPath(root, share, subpath))
	if rerr != nil && !os.IsNotExist(rerr) {
		return nil, nil, rerr
	}
	j, err := loadJournal(root, share, subpath, base)
	if err != nil {
		return nil, nil, err
	}
	// Only what this apply changes is its own.
	var changed []string
	for p := range unionKeys(current, target) {
		c, cOK := current[p]
		t, tOK := target[p]
		if cOK != tOK || (cOK && !sameBytes(c, t)) {
			changed = append(changed, p)
			delete(j.Done, p)
		}
	}
	if err := j.record(root, share, subpath, current, target); err != nil {
		return nil, nil, err
	}
	for _, p := range changed {
		j.Ours[p] = true
	}
	if err := j.save(root, share, subpath); err != nil {
		return nil, nil, err
	}
	finish = func() error {
		for _, p := range changed {
			j.Done[p] = true
		}
		return j.save(root, share, subpath)
	}
	abandon = func() error {
		if previous == nil {
			return removeJournal(root, share, subpath)
		}
		return atomicWrite(journalPath(root, share, subpath), previous, 0o600)
	}
	return finish, abandon, nil
}

// reconciled is called after a pull applied everything: what restores recorded
// is now as ordinary as the pull's own entries.
func (j journal) reconciled(root, share, subpath string) error {
	if len(j.Ours) == 0 {
		return nil
	}
	clear(j.Ours)
	clear(j.Done)
	return j.save(root, share, subpath)
}
