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
			if err := removeJournal(root, share, subpath); err != nil {
				return j, err
			}
			j.Changed = nil
		}
	}
	j.Base = base
	if j.Changed == nil {
		j.Changed = map[string][]*manifest.Entry{}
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
		added = true
	}
	if !added {
		return nil
	}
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
