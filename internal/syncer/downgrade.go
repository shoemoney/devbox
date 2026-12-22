package syncer

// Releases without symlink support see only files: a link whose stub file is
// gone looks deleted to them, and their next push removes it everywhere.
// PrepareDowngrade puts the stub files back beside the links.

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"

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

// Downgrade reports one mount's preparation.
type Downgrade struct {
	Ready  []string `json:"ready"`  // stub files verified beside their links
	Failed []string `json:"failed"` // "path: reason"
}

// PrepareDowngrade writes the identical stub file beside every synced link of a
// mount, then verifies each. With a client it also covers links that only the hub
// still lists as links here (ignored, unsyncable or opted out). It is idempotent.
func PrepareDowngrade(c *transport.Client, root, share, subpath string, ig *ignore.Matcher, guard *secret.Guard) (Downgrade, error) {
	out := Downgrade{Ready: []string{}, Failed: []string{}}
	list, err := manifest.ListLinks(root, ig, guard)
	if err != nil {
		return out, err
	}
	if err := os.MkdirAll(diskPath(root, ".devbox"), 0o700); err != nil {
		return out, err
	}
	if err := atomicWrite(diskPath(root, keepStubs), []byte("stub files are kept beside links; devbox links prepare-downgrade --undo\n"), 0o600); err != nil {
		return out, err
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
	var hubErr error
	if c != nil {
		hubErr = hubStubs(c, root, share, subpath, guard, want)
	}
	for p, content := range want {
		if err := ensureStub(root, p, content); err != nil {
			out.Failed = append(out.Failed, p+": "+err.Error())
		} else {
			out.Ready = append(out.Ready, p)
		}
	}
	sort.Strings(out.Ready)
	sort.Strings(out.Failed)
	return out, hubErr
}

// hubStubs adds the head's link entries whose path here is a link without a
// synced stub. A link the user removed has no link on disk and stays removed.
func hubStubs(c *transport.Client, root, share, subpath string, guard *secret.Guard, want map[string][]byte) error {
	head, err := c.Head(share)
	if err != nil || head == "" {
		return err
	}
	full, err := fetchManifest(c, head)
	if err != nil {
		return err
	}
	for _, e := range filterStrip(full, subpath).Entries {
		q, ok := manifest.LinkPath(e.Path)
		if !ok || want[e.Path] != nil || e.Size > manifest.MaxStubSize || !filepath.IsLocal(filepath.FromSlash(e.Path)) {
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
			content = append(content, b...)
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

// UndoDowngrade removes the marker and the stub files identical to their link.
func UndoDowngrade(root string, ig *ignore.Matcher, guard *secret.Guard) (removed []string, err error) {
	list, err := manifest.ListLinks(root, ig, guard)
	if err != nil {
		return nil, err
	}
	removed = []string{}
	for _, l := range list.Synced {
		content, why := manifest.SyncedLink(root, l.Path, ig, guard)
		stub := diskPath(root, l.Path+manifest.LinkSuffix)
		if got, rerr := os.ReadFile(stub); why == "" && rerr == nil && bytes.Equal(got, content) {
			if err := os.Remove(stub); err != nil {
				return removed, err
			}
			removed = append(removed, l.Path+manifest.LinkSuffix)
		}
	}
	if err := os.Remove(diskPath(root, keepStubs)); err != nil && !os.IsNotExist(err) {
		return removed, err
	}
	return removed, nil
}
