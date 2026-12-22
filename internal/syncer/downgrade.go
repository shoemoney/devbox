package syncer

// Releases without symlink support see only files: a link whose stub file is
// gone looks deleted to them, and their next push removes it everywhere.
// PrepareDowngrade puts the stub files back beside the links.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/ignore"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/transport"
)

// keepStubs marks a prepared mount, so this version keeps the pairs if it runs
// again before the downgrade.
const keepStubs = ".devbox/keep-stubs"

// KeepsStubs reports a mount prepared for downgrade.
func KeepsStubs(root string) bool {
	_, err := os.Lstat(diskPath(root, keepStubs))
	return err == nil
}

// The marker records each stub devbox wrote (path -> content hash), so that
// --undo can remove it even after the link beside it was retargeted.
func keptStubs(root string) map[string]string {
	m := map[string]string{}
	if b, err := os.ReadFile(diskPath(root, keepStubs)); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

func saveKeptStubs(root string, m map[string]string) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(diskPath(root, ".devbox"), 0o700); err != nil {
		return err
	}
	return atomicWrite(diskPath(root, keepStubs), b, 0o600)
}

func writeKeptStub(root, p string, content []byte) error {
	if err := atomicWrite(diskPath(root, p), content, 0o644); err != nil {
		return err
	}
	m := keptStubs(root)
	m[p] = chunk.Hash(content)
	return saveKeptStubs(root, m)
}

// repairStubs writes any stub a prepared mount is missing beside a link: from
// the link itself when this box syncs it, else the hub's entry. Failures are
// left for MissingStubs to report.
func repairStubs(c *transport.Client, root string, entries []manifest.Entry, r linkRules) {
	for _, e := range entries {
		q, ok := manifest.LinkPath(e.Path)
		if !ok || !filepath.IsLocal(filepath.FromSlash(e.Path)) || !manifest.IsLink(root, q) || manifest.HasLinkParent(root, q) {
			continue
		}
		if _, err := os.Lstat(diskPath(root, e.Path)); !os.IsNotExist(err) {
			continue
		}
		content, why := manifest.SyncedLink(root, q, r.ig, r.guard)
		if why != "" {
			want := map[string][]byte{}
			if stubsFrom(c, root, []manifest.Entry{e}, r.guard, want) != nil {
				continue
			}
			content = want[e.Path]
		}
		if content != nil {
			_ = writeKeptStub(root, e.Path, content)
		}
	}
}

// MissingStubs names the stubs a prepared mount should have and does not: those
// of synced links, and those devbox wrote before beside a link still there.
func MissingStubs(root string, ig *ignore.Matcher, guard *secret.Guard) ([]string, error) {
	list, err := manifest.ListLinks(root, ig, guard)
	if err != nil {
		return nil, err
	}
	want := keptStubs(root)
	for _, l := range list.Synced {
		want[l.Path+manifest.LinkSuffix] = ""
	}
	var missing []string
	for p := range want {
		q, ok := manifest.LinkPath(p)
		if !ok || !filepath.IsLocal(filepath.FromSlash(p)) || !manifest.IsLink(root, q) || manifest.HasLinkParent(root, q) {
			continue
		}
		if _, ok := readStub(root, p); !ok {
			missing = append(missing, p)
		}
	}
	sort.Strings(missing)
	return missing, nil
}

// Downgrade reports one mount's preparation.
type Downgrade struct {
	Ready  []string `json:"ready"`  // stub files verified beside their links
	Failed []string `json:"failed"` // "path: reason"
}

// linksOnDisk names every symlink in the mount, without following any.
func linksOnDisk(root string) (links []string, err error) {
	if root, err = manifest.RealRoot(root); err != nil {
		return nil, err
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == ".devbox" {
			return filepath.SkipDir
		}
		if d.Type()&(fs.ModeSymlink|fs.ModeIrregular) != 0 {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			links = append(links, filepath.ToSlash(rel))
		}
		return nil
	})
	return links, err
}

// shellQuote makes a name safe in a command someone pastes.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// planDowngrade finds the stubs a mount needs, writing nothing. A nil want
// means the mount is refused, for the reasons in Failed.
func planDowngrade(c *transport.Client, root, share, subpath string, ig *ignore.Matcher, guard *secret.Guard) (Downgrade, map[string][]byte, error) {
	out := Downgrade{Ready: []string{}, Failed: []string{}}
	list, err := manifest.ListLinks(root, ig, guard)
	if err != nil {
		return out, nil, err
	}
	want := map[string][]byte{}
	for _, l := range list.Synced {
		content, why := manifest.SyncedLink(root, l.Path, ig, guard)
		if why != "" {
			out.Failed = append(out.Failed, l.Path+": "+why)
			continue
		}
		want[l.Path+manifest.LinkSuffix] = content
	}
	// The hub and shadowed links are checked first: a refusal writes nothing.
	if c != nil {
		var links []string
		for _, l := range list.Synced {
			links = append(links, l.Path)
		}
		// Every link on disk, ignored and guarded ones too: the old release
		// writes through any of them.
		all, err := linksOnDisk(root)
		if err != nil {
			return out, nil, err
		}
		links = append(links, all...)
		for _, l := range list.Skipped {
			links = append(links, l.Path)
		}
		slices.Sort(links)
		links = slices.Compact(links)
		over, err := hubStubs(c, root, share, subpath, guard, want, links)
		if err != nil {
			return out, nil, err
		}
		for _, q := range over {
			fix := "rm -- " + shellQuote(q)
			if content := want[q+manifest.LinkSuffix]; content != nil {
				// Keep the link as its stub file, or removing it would delete it everywhere.
				target, _ := manifest.DecodeLink(content)
				fix = "printf 'devbox-symlink v1\\n%s\\n' " + shellQuote(target) + " > " + shellQuote(q+manifest.LinkSuffix) + " && rm -- " + shellQuote(q)
			}
			// The command names paths inside the mount: go there first.
			out.Failed = append(out.Failed, q+": the hub holds files under this link, and the old release would write them into its target. "+
				"next (recommended, removes only the link):\n       cd "+shellQuote(root)+" && "+fix+"\n     then run this again")
		}
		if len(over) > 0 {
			sort.Strings(out.Failed)
			return out, nil, nil
		}
	}
	return out, want, nil
}

// CheckDowngrade reports why a mount is not safe for a release without symlink
// sync, as the hub stands now. It only reads.
func CheckDowngrade(c *transport.Client, root, share, subpath string, ig *ignore.Matcher, guard *secret.Guard) ([]string, error) {
	out, want, err := planDowngrade(c, root, share, subpath, ig, guard)
	if err != nil {
		return nil, err
	}
	problems := out.Failed
	for p, content := range want {
		if got, err := os.ReadFile(diskPath(root, p)); err != nil || !bytes.Equal(got, content) {
			problems = append(problems, p+": the stub file is missing or differs")
		}
	}
	sort.Strings(problems)
	return problems, nil
}

// PrepareDowngrade writes the identical stub file beside every synced link of a
// mount, then verifies each. With a client it also covers links that only the hub
// still lists as links here (ignored, unsyncable or opted out). It is idempotent.
func PrepareDowngrade(c *transport.Client, root, share, subpath string, ig *ignore.Matcher, guard *secret.Guard) (Downgrade, error) {
	out, want, err := planDowngrade(c, root, share, subpath, ig, guard)
	if err != nil || want == nil {
		return out, err
	}
	kept := keptStubs(root)
	if err := saveKeptStubs(root, kept); err != nil {
		return out, err
	}
	for p, content := range want {
		if err := ensureStub(root, p, content); err != nil {
			out.Failed = append(out.Failed, p+": "+err.Error())
		} else {
			out.Ready = append(out.Ready, p)
			kept[p] = chunk.Hash(content)
		}
	}
	if err := saveKeptStubs(root, kept); err != nil {
		return out, err
	}
	sort.Strings(out.Ready)
	sort.Strings(out.Failed)
	return out, nil
}

// hubStubs adds the head's link entries whose path here is a link without a
// synced stub (a link the user removed has no link on disk and stays removed),
// and returns the local links that stand where the hub has files.
func hubStubs(c *transport.Client, root, share, subpath string, guard *secret.Guard, want map[string][]byte, links []string) ([]string, error) {
	head, err := c.Head(share)
	if err != nil || head == "" {
		return nil, err
	}
	full, err := fetchManifest(c, head)
	if err != nil {
		return nil, err
	}
	entries := filterStrip(full, subpath).Entries
	var over []string
	for _, q := range links {
		for _, e := range entries {
			if strings.HasPrefix(e.Path, q+"/") {
				over = append(over, q)
				break
			}
		}
	}
	return over, stubsFrom(c, root, entries, guard, want)
}

// stubsFrom adds the stubs of those entries whose link here has none.
func stubsFrom(c *transport.Client, root string, entries []manifest.Entry, guard *secret.Guard, want map[string][]byte) error {
	for _, e := range entries {
		q, ok := manifest.LinkPath(e.Path)
		if !ok || want[e.Path] != nil || e.Size > manifest.MaxStubSize || ignore.CheckPath(e.Path) != nil {
			continue
		}
		if !manifest.IsLink(root, q) || manifest.HasLinkParent(root, q) || (guard != nil && guard.Blocked(e.Path)) {
			continue
		}
		if _, err := os.Lstat(diskPath(root, e.Path)); !os.IsNotExist(err) {
			continue // a file is already there
		}
		var content []byte
		for _, h := range e.Chunks {
			b, err := c.GetChunk(h)
			if err != nil {
				return err
			}
			if chunk.Hash(b) != h {
				return fmt.Errorf("hub entry %s: invalid chunk %s", e.Path, h)
			}
			if int64(len(content)+len(b)) > e.Size {
				return fmt.Errorf("hub entry %s is larger than it claims", e.Path)
			}
			content = append(content, b...)
		}
		if int64(len(content)) != e.Size {
			return fmt.Errorf("hub entry %s differs in size from what it claims", e.Path)
		}
		if _, ok := manifest.DecodeLink(content); ok {
			want[e.Path] = content
		}
	}
	return nil
}

func ensureStub(root, p string, content []byte) error {
	dst := diskPath(root, p)
	info, err := os.Lstat(dst)
	switch {
	case os.IsNotExist(err):
		if err := atomicWrite(dst, content, 0o644); err != nil {
			return err
		}
	case err != nil:
		return err
	case !info.Mode().IsRegular() || info.Size() > manifest.MaxStubSize:
		return fmt.Errorf("something else is there")
	}
	got, err := os.ReadFile(dst)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, content) {
		return fmt.Errorf("a different file is there")
	}
	return nil
}

// UndoDowngrade removes the marker, the stub files identical to their link, and
// those devbox recorded writing beside a link that has changed since. A recorded
// stub whose own content changed is left, and named in kept. A stub with no link
// beside it is the link's only copy and stays.
func UndoDowngrade(root string, ig *ignore.Matcher, guard *secret.Guard) (removed, kept []string, err error) {
	list, err := manifest.ListLinks(root, ig, guard)
	if err != nil {
		return nil, nil, err
	}
	drop := map[string]bool{}
	for _, l := range list.Synced {
		content, why := manifest.SyncedLink(root, l.Path, ig, guard)
		p := l.Path + manifest.LinkSuffix
		if got, ok := readStub(root, p); why == "" && ok && bytes.Equal(got, content) {
			drop[p] = true
		}
	}
	for p, hash := range keptStubs(root) {
		q, ok := manifest.LinkPath(p)
		if !ok || !filepath.IsLocal(filepath.FromSlash(p)) || manifest.HasLinkParent(root, p) || !manifest.IsLink(root, q) {
			continue
		}
		if got, ok := readStub(root, p); ok && chunk.Hash(got) == hash {
			drop[p] = true
		} else if _, err := os.Lstat(diskPath(root, p)); err == nil && !drop[p] {
			kept = append(kept, p)
		}
	}
	removed = []string{}
	for p := range drop {
		if err := os.Remove(diskPath(root, p)); err != nil {
			return removed, kept, err
		}
		removed = append(removed, p)
	}
	sort.Strings(removed)
	sort.Strings(kept)
	if err := os.Remove(diskPath(root, keepStubs)); err != nil && !os.IsNotExist(err) {
		return removed, kept, err
	}
	return removed, kept, nil
}

// readStub reads a stub-sized regular file, never following a link.
func readStub(root, p string) ([]byte, bool) {
	info, err := os.Lstat(diskPath(root, p))
	if err != nil || !info.Mode().IsRegular() || info.Size() > manifest.MaxStubSize {
		return nil, false
	}
	b, err := os.ReadFile(diskPath(root, p))
	return b, err == nil
}
