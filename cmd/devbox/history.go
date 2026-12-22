package main

import (
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/history"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

// hubLogCap is how many snapshots GET /v1/log returns.
const hubLogCap = 100

const olderNote = "note: the hub lists only the newest 100 snapshots, so older history may exist (the hub dashboard pages through all of it)"

// historyView is one share as this device sees it: paths are relative to sub,
// which is the sub-path given on the command line or else the mount's.
type historyView struct {
	c        *transport.Client
	r        *history.Reader
	share    string
	sub      string
	mountSub string
	mounted  bool
	snaps    []proto.SnapshotInfo
}

func openHistory(arg string) (*historyView, error) {
	dir, err := config.Dir()
	if err != nil {
		return nil, err
	}
	d, err := config.LoadDaemon(dir)
	if err != nil {
		return nil, err
	}
	if d.Hub == "" || d.Bearer == "" {
		return nil, fmt.Errorf("not joined — run: devbox join <hub> <token>")
	}
	share, sub := splitShare(arg)
	v := &historyView{c: transport.New(d.Hub), share: share, sub: strings.Trim(sub, "/")}
	v.c.SetBearer(d.Bearer)
	if m, ok := findMount(d.Mounts, share); ok {
		v.mounted, v.mountSub = true, strings.Trim(m.Subpath, "/")
		if v.sub == "" {
			v.sub = v.mountSub
		}
	}
	v.r = history.NewReader(func(hash string) ([]byte, error) {
		b, err := v.c.GetBlob(hash)
		if err != nil && strings.Contains(err.Error(), "(status 404)") {
			return nil, fmt.Errorf("snapshot %s: %w", history.Short(hash), history.ErrPruned)
		}
		return b, err
	})
	if v.snaps, err = v.c.Log(share); err != nil {
		return nil, err
	}
	if len(v.snaps) == 0 {
		return nil, fmt.Errorf("share %q has no history.\n  1. check the share name with: devbox status (recommended)\n  2. push something to it, then retry", share)
	}
	return v, nil
}

func (v *historyView) ids() []string {
	out := make([]string, len(v.snaps))
	for i, s := range v.snaps {
		out[i] = s.ID
	}
	return out
}

func (v *historyView) find(id string) (proto.SnapshotInfo, bool) {
	for _, s := range v.snaps {
		if s.ID == id {
			return s, true
		}
	}
	return proto.SnapshotInfo{}, false
}

// resolveSnapshot expands an id or prefix against the listed window. A full id
// outside a complete window is not this share's; outside a truncated one it
// cannot be checked, so it passes with a warning.
func resolveSnapshot(warn io.Writer, ids []string, share, arg string) (string, error) {
	id, err := history.Resolve(ids, arg)
	var amb *history.AmbiguousError
	switch {
	case err == nil:
		return id, nil
	case errors.As(err, &amb):
		return "", fmt.Errorf("%w\n  1. repeat the command with more characters of the one you mean (recommended)\n  2. compare them first: devbox log %s", err, share)
	case errors.Is(err, history.ErrNoMatch) && len(arg) == 64 && len(ids) >= hubLogCap:
		fmt.Fprintf(warn, "note: %s is older than the newest %d snapshots, so it could not be checked that it belongs to %s\n", history.Short(arg), hubLogCap, share)
		return arg, nil
	case errors.Is(err, history.ErrNoMatch) && len(arg) == 64:
		return "", fmt.Errorf("snapshot %s is not in the history of %s: %w\n  1. copy an id from: devbox log %s (recommended)\n  2. check which share it came from", history.Short(arg), share, history.ErrPruned, share)
	case errors.Is(err, history.ErrNoMatch) && len(ids) >= hubLogCap:
		return "", fmt.Errorf("%q: %w among the newest %d, which are all that can be searched.\n  1. use the full 64 character id (recommended)\n  2. copy a newer id from: devbox log %s", arg, err, hubLogCap, share)
	default:
		return "", fmt.Errorf("%q: %w.\n  1. copy an id from: devbox log %s (recommended)\n  2. find a file's versions: devbox log %s --path <file>", arg, err, share, share)
	}
}

func (v *historyView) manifest(id string) (manifest.Manifest, error) {
	m, err := v.r.Manifest(id)
	if errors.Is(err, history.ErrPruned) {
		return m, fmt.Errorf("%w\n  1. pick a newer snapshot from: devbox log %s (recommended)\n  2. keep more history on the hub: devbox-hub gc --keep <n>", err, v.share)
	}
	return history.Scope(m, v.sub), err
}

func cleanPath(p string) string {
	return strings.TrimPrefix(path.Clean("/"+filepath.ToSlash(p)), "/")
}

// shown keeps a hostile filename from driving the terminal.
func shown(p string) string {
	if strings.IndexFunc(p, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.Quote(p)
	}
	return p
}

func shellArg(s string) string {
	safe := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-/", r)
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !safe(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

// restoreCommand is the exact command that brings file (relative to v.sub) back
// from snapshot. restore takes paths relative to the mount.
func (v *historyView) restoreCommand(snapshot, file string) string {
	full := path.Join(v.sub, file)
	if rel, ok := strings.CutPrefix(full, v.mountSub+"/"); ok && v.mountSub != "" {
		full = rel
	}
	dash := ""
	if strings.HasPrefix(full, "-") {
		dash = "-- "
	}
	return fmt.Sprintf("devbox restore %s%s %s %s", dash, v.share, snapshot, shellArg(full))
}

func (v *historyView) mountNote() string {
	switch {
	case !v.mounted:
		return fmt.Sprintf("restore needs a mount on this device; first run: devbox mount %s <dir>", v.share)
	case v.mountSub != "" && !strings.HasPrefix(v.sub+"/", v.mountSub+"/"):
		return fmt.Sprintf("this device mounts only %s/%s, and restore uses that mount; to restore outside it, replace it first: devbox unmount %s && devbox mount %s <dir>", v.share, v.mountSub, v.share, v.share)
	}
	return ""
}

func stamp(ts int64) string { return time.Unix(ts, 0).Format("2006-01-02 15:04:05") }

// errWriter remembers the first failed write, so a full disk or closed pipe is
// not reported as success.
type errWriter struct {
	w   io.Writer
	err error
}

func (e *errWriter) Write(p []byte) (int, error) {
	if e.err != nil {
		return 0, e.err
	}
	n, err := e.w.Write(p)
	e.err = err
	return n, err
}

func checkWrites(cmd *cobra.Command) *cobra.Command {
	run := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		out := &errWriter{w: cmd.OutOrStdout()}
		cmd.SetOut(out)
		defer cmd.SetOut(out.w)
		if err := run(cmd, args); err != nil {
			return err
		}
		return out.err
	}
	return cmd
}

func diffCmd() *cobra.Command {
	var asJSON bool
	var content string
	cmd := &cobra.Command{
		Use:   "diff <share> <snapshot> [<snapshot>]",
		Short: "🔍 show what a snapshot changed, or compare two snapshots",
		Long: "With one snapshot, compare it against the one before it. With two, compare the first\n" +
			"against the second. Ids may be shortened to 8 or more characters.",
		Args: cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			v, err := openHistory(args[0])
			if err != nil {
				return err
			}
			to, err := resolveSnapshot(cmd.ErrOrStderr(), v.ids(), v.share, args[len(args)-1])
			if err != nil {
				return err
			}
			var from string
			if len(args) == 3 {
				if from, err = resolveSnapshot(cmd.ErrOrStderr(), v.ids(), v.share, args[1]); err != nil {
					return err
				}
			} else {
				s, ok := v.find(to)
				if !ok {
					return fmt.Errorf("snapshot %s is older than the newest %d, so its parent is unknown.\n  1. name both snapshots: devbox diff %s <older> %s (recommended)\n  2. pick a newer one from: devbox log %s", history.Short(to), hubLogCap, v.share, to, v.share)
				}
				from = s.Parent
			}
			cur, err := v.manifest(to)
			if err != nil {
				return err
			}
			old, err := v.manifest(from)
			if err != nil {
				return err
			}
			if content != "" {
				return v.contentDiff(cmd.OutOrStdout(), asJSON, old, cur, from, to, cleanPath(content))
			}
			changes := history.Diff(old, cur)
			if asJSON {
				return writeJSON(cmd.OutOrStdout(), map[string]any{"share": v.share, "from": from, "to": to, "counts": history.Count(changes), "files": changes})
			}
			out := cmd.OutOrStdout()
			for _, c := range changes {
				switch c.Change {
				case history.Added:
					fmt.Fprintf(out, "added     %s  (%d B)\n", shown(c.Path), c.Size)
				case history.Modified:
					fmt.Fprintf(out, "modified  %s  (%d B -> %d B)\n", shown(c.Path), c.OldSize, c.Size)
				default:
					fmt.Fprintf(out, "deleted   %s  (was %d B)\n", shown(c.Path), c.Size)
				}
			}
			n := history.Count(changes)
			fmt.Fprintf(out, "%d added, %d modified, %d deleted\n", n.Added, n.Modified, n.Deleted)
			if len(changes) == 0 {
				fmt.Fprintf(out, "next:\n  1. pick other snapshots from: devbox log %s --files (recommended)\n  2. nothing to do\n", v.share)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit machine-readable JSON")
	cmd.Flags().StringVar(&content, "content", "", "show a unified text diff of this file")
	return checkWrites(cmd)
}

// read returns a file's bytes, or tooBig once it passes limit.
func (v *historyView) read(e manifest.Entry, limit int) (b []byte, tooBig bool, err error) {
	if e.Size > int64(limit) {
		return nil, true, nil
	}
	for _, h := range e.Chunks {
		part, err := v.c.GetBlob(h)
		if err != nil {
			return nil, false, v.chunkError(e.Path, err)
		}
		if len(b)+len(part) > limit {
			return nil, true, nil
		}
		b = append(b, part...)
	}
	return b, false, nil
}

func (v *historyView) chunkError(file string, err error) error {
	return fmt.Errorf("could not read %s: %w\n  1. pick a newer version from: devbox log %s --path %s (recommended)\n  2. retry when the hub is reachable", shown(file), err, v.share, shellArg(file))
}

func (v *historyView) contentDiff(out io.Writer, asJSON bool, old, cur manifest.Manifest, from, to, file string) error {
	a, had := history.Find(old, file)
	b, has := history.Find(cur, file)
	if had && has && a.Size == b.Size && slices.Equal(a.Chunks, b.Chunks) {
		same := a.Mode == b.Mode
		if asJSON {
			return writeJSON(out, map[string]any{"path": file, "from": from, "to": to, "old_size": a.Size, "new_size": b.Size, "old_mode": a.Mode, "new_mode": b.Mode, "unchanged": same, "diff": ""})
		}
		what := "is unchanged between these snapshots"
		if !same {
			what = fmt.Sprintf("has the same content, but its permissions went from %04o to %04o", a.Mode, b.Mode)
		}
		_, err := fmt.Fprintf(out, "%s %s\nnext:\n  1. list what else changed: devbox diff %s %s %s (recommended)\n  2. nothing to do\n", shown(file), what, v.share, from, to)
		return err
	}
	if !had && !has {
		return fmt.Errorf("%s is in neither snapshot.\n  1. list the changed files: devbox diff %s %s (recommended)\n  2. find its history: devbox log %s --path %s", shown(file), v.share, to, v.share, shellArg(file))
	}
	res := struct {
		Path    string `json:"path"`
		From    string `json:"from"`
		To      string `json:"to"`
		OldSize int64  `json:"old_size"`
		NewSize int64  `json:"new_size"`
		OldMode uint32 `json:"old_mode"` // 0 when the file is absent
		NewMode uint32 `json:"new_mode"`
		Binary  bool   `json:"binary"`
		TooBig  bool   `json:"too_big"`
		// TooComplex: both files are small enough, but too much differs.
		TooComplex bool   `json:"too_complex"`
		Diff       string `json:"diff"`
	}{Path: file, From: from, To: to, OldSize: a.Size, NewSize: b.Size, OldMode: a.Mode, NewMode: b.Mode}
	left, big1, err := v.read(a, history.MaxTextBytes)
	if err != nil {
		return err
	}
	right, big2, err := v.read(b, history.MaxTextBytes)
	if err != nil {
		return err
	}
	res.TooBig = big1 || big2
	if !res.TooBig {
		res.Binary = history.IsBinary(left) || history.IsBinary(right)
	}
	if !res.TooBig && !res.Binary {
		oldName, newName := "a/"+shown(file), "b/"+shown(file)
		if !had {
			oldName = "/dev/null"
		}
		if !has {
			newName = "/dev/null"
		}
		diff, ok := history.Unified(oldName, newName, left, right)
		res.Diff, res.TooComplex = diff, !ok
	}
	if asJSON {
		return writeJSON(out, res)
	}
	at := to // the snapshot the suggested commands read the file from
	if !has {
		at = from
	}
	switch {
	case res.TooBig:
		fmt.Fprintf(out, "%s is too large for a text diff (limit %d bytes; old %d B, new %d B)\nnext:\n  1. print a version: devbox show %s %s %s > file (recommended)\n  2. restore it: %s\n",
			shown(file), history.MaxTextBytes, a.Size, b.Size, v.share, at, shellArg(file), v.restoreCommand(at, file))
	case res.TooComplex:
		fmt.Fprintf(out, "%s: the changed region is too large to compare line by line (old %d B, new %d B)\nnext:\n  1. save both versions and compare them locally: devbox show %s %s %s > file (recommended)\n  2. restore this version: %s\n",
			shown(file), a.Size, b.Size, v.share, at, shellArg(file), v.restoreCommand(at, file))
	case res.Binary:
		fmt.Fprintf(out, "binary file %s differs (old %d B, new %d B); no text diff\nnext:\n  1. save a version: devbox show %s %s %s > file (recommended)\n  2. restore it: %s\n",
			shown(file), a.Size, b.Size, v.share, at, shellArg(file), v.restoreCommand(at, file))
	default:
		_, err = io.WriteString(out, res.Diff)
		return err
	}
	return nil
}

func showCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "show <share> <snapshot> [path]",
		Short: "📄 list a snapshot's files, or print one of them",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(cmd *cobra.Command, args []string) error {
			if asJSON && len(args) == 3 {
				return fmt.Errorf("--json lists files; printing a file is raw bytes.\n  1. drop --json to print the file (recommended)\n  2. drop the path to list files as JSON")
			}
			v, err := openHistory(args[0])
			if err != nil {
				return err
			}
			id, err := resolveSnapshot(cmd.ErrOrStderr(), v.ids(), v.share, args[1])
			if err != nil {
				return err
			}
			m, err := v.manifest(id)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(args) == 3 {
				e, ok := history.Find(m, cleanPath(args[2]))
				if !ok {
					return fmt.Errorf("%s is not in snapshot %s.\n  1. find the versions that have it: devbox log %s --path %s (recommended)\n  2. list this snapshot: devbox show %s %s", shown(args[2]), history.Short(id), v.share, shellArg(args[2]), v.share, id)
				}
				for _, h := range e.Chunks { // one chunk in memory at a time
					b, err := v.c.GetBlob(h)
					if err != nil {
						return v.chunkError(e.Path, err)
					}
					if _, err := out.Write(b); err != nil {
						return err
					}
				}
				return nil
			}
			type file struct {
				Path string `json:"path"`
				Size int64  `json:"size"`
				Mode uint32 `json:"mode"`
			}
			files := []file{}
			for _, e := range m.Entries {
				files = append(files, file{e.Path, e.Size, e.Mode})
			}
			if asJSON {
				return writeJSON(out, map[string]any{"share": v.share, "snapshot": id, "files": files})
			}
			for _, f := range files {
				fmt.Fprintf(out, "%04o  %10d  %s\n", f.Mode, f.Size, shown(f.Path))
			}
			fmt.Fprintf(out, "%d file(s) in %s\n", len(files), history.Short(id))
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit the file list as JSON")
	return checkWrites(cmd)
}

// historyLogCmd adds --path and --files to `devbox log`.
func historyLogCmd(cmd *cobra.Command) *cobra.Command {
	var file string
	var files bool
	plain := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		if file == "" && !files {
			return plain(cmd, args)
		}
		if file != "" && files {
			return fmt.Errorf("--path and --files answer different questions.\n  1. keep --path to follow one file (recommended)\n  2. keep --files to count changes per snapshot")
		}
		limit, _ := cmd.Flags().GetInt("limit")
		if limit < 1 || limit > hubLogCap {
			return fmt.Errorf("limit must be between 1 and 100")
		}
		asJSON, _ := cmd.Flags().GetBool("json")
		v, err := openHistory(args[0])
		if err != nil {
			return err
		}
		capped := len(v.snaps) >= hubLogCap
		if len(v.snaps) > limit {
			v.snaps, capped = v.snaps[:limit], true
		}
		if files {
			err = v.logFiles(cmd.OutOrStdout(), asJSON)
		} else {
			err = v.logPath(cmd.OutOrStdout(), asJSON, cleanPath(file), capped)
		}
		if err == nil && capped {
			note := olderNote
			if limit < hubLogCap {
				note = "note: only the newest " + strconv.Itoa(limit) + " snapshots were searched; raise --limit"
			}
			fmt.Fprintln(cmd.ErrOrStderr(), note)
		}
		return err
	}
	cmd.Flags().StringVar(&file, "path", "", "show only the snapshots that added, changed or deleted this file")
	cmd.Flags().BoolVar(&files, "files", false, "count the files each snapshot changed")
	return checkWrites(cmd)
}

func (v *historyView) logFiles(out io.Writer, asJSON bool) error {
	head, err := v.c.Head(v.share)
	if err != nil {
		return err
	}
	type row struct {
		proto.SnapshotInfo
		history.Counts
		Current bool `json:"current"`
		Pruned  bool `json:"pruned"`
	}
	rows := []row{}
	for _, s := range v.snaps {
		x := row{SnapshotInfo: s, Current: s.ID == head}
		cur, err := v.r.Manifest(s.ID)
		var old manifest.Manifest
		if err == nil {
			old, err = v.r.Manifest(s.Parent)
		}
		if errors.Is(err, history.ErrPruned) {
			x.Pruned = true
		} else if err != nil {
			return err
		} else {
			x.Counts = history.Count(history.Diff(history.Scope(old, v.sub), history.Scope(cur, v.sub)))
		}
		rows = append(rows, x)
	}
	if asJSON {
		return writeJSON(out, rows)
	}
	for _, x := range rows {
		change := fmt.Sprintf("+%d ~%d -%d", x.Added, x.Modified, x.Deleted)
		if x.Pruned {
			change = "file list pruned"
		}
		if x.Current {
			change += "  (current)"
		}
		fmt.Fprintf(out, "%s  %s  %s  %s\n", x.ID, stamp(x.CreatedAt), x.Device, change)
	}
	fmt.Fprintf(out, "next:\n  1. see one snapshot's files: devbox diff %s <id> (recommended)\n  2. follow one file: devbox log %s --path <file>\n", v.share, v.share)
	return nil
}

func (v *historyView) logPath(out io.Writer, asJSON bool, file string, capped bool) error {
	snaps := make([]history.Snapshot, len(v.snaps))
	for i, s := range v.snaps {
		snaps[i] = history.Snapshot{ID: s.ID, Parent: s.Parent, Device: s.Device, CreatedAt: s.CreatedAt}
	}
	events, holds, pruned, err := v.r.PathLog(snaps, v.sub, file)
	if err != nil {
		return err
	}
	head, err := v.c.Head(v.share)
	if err != nil {
		return err
	}
	current, err := v.manifest(head)
	if err != nil {
		return err
	}
	now, exists := history.Find(current, file)
	type event struct {
		ID        string `json:"id"`
		Change    string `json:"change"`
		Size      int64  `json:"size"`
		Device    string `json:"device"`
		CreatedAt int64  `json:"created_at"`
		Restore   string `json:"restore"`
	}
	res := struct {
		Share       string  `json:"share"`
		Path        string  `json:"path"`
		Exists      bool    `json:"exists"`
		Events      []event `json:"events"`
		Recommended string  `json:"recommended,omitempty"`
		Note        string  `json:"note,omitempty"`
		Truncated   bool    `json:"truncated"`
		Pruned      int     `json:"pruned"`
	}{Share: v.share, Path: file, Exists: exists, Events: []event{}, Note: v.mountNote(), Truncated: capped, Pruned: pruned}
	for _, e := range events {
		res.Events = append(res.Events, event{e.Snapshot.ID, e.Change, e.Size, e.Snapshot.Device, e.Snapshot.CreatedAt, v.restoreCommand(e.Restore, file)})
	}
	// Recommended: a deleted file's last version; else the newest version that
	// differs from what is there now.
	var options []string
	add := func(cmd string) {
		if !slices.Contains(options, cmd) && len(options) < 3 {
			options = append(options, cmd)
		}
	}
	if !exists && holds != "" {
		add(v.restoreCommand(holds, file))
	}
	for _, e := range events {
		if !exists || !manifest.SameContent(e.Entry, now) {
			add(v.restoreCommand(e.Restore, file))
		}
	}
	if len(options) > 0 {
		res.Recommended = options[0]
	}
	if asJSON {
		return writeJSON(out, res)
	}
	if len(events) == 0 && holds == "" {
		if pruned > 0 {
			fmt.Fprintf(out, "%d snapshot(s) could not be searched: their file lists were removed by garbage collection, so the file may have existed in them\n", pruned)
		}
		fmt.Fprintf(out, "%s is not in the searched history of %s\nnext:\n  1. check the spelling against: devbox show %s %s (recommended)\n  2. find the snapshot that removed things: devbox log %s --files\n", shown(file), v.share, v.share, head, v.share)
		return nil
	}
	state := "present now"
	if !exists {
		state = "not in the current head (deleted)"
	}
	fmt.Fprintf(out, "🕓 %s in %s: %s\n", shown(file), v.share, state)
	for _, e := range res.Events {
		fmt.Fprintf(out, "%-8s  %s  %s  %s  %d B\n            %s\n", e.Change, history.Short(e.ID), stamp(e.CreatedAt), e.Device, e.Size, e.Restore)
	}
	if pruned > 0 {
		fmt.Fprintf(out, "%d snapshot(s) skipped: their file lists were removed by garbage collection\n", pruned)
	}
	if res.Note != "" { // applies to every restore command above and below
		fmt.Fprintln(out, res.Note)
	}
	if len(options) == 0 {
		fmt.Fprintln(out, "no earlier version differs from the current file; nothing to restore")
		return nil
	}
	fmt.Fprintln(out, "to get it back:")
	for i, o := range options {
		if i == 0 {
			o += "  (recommended)"
		}
		fmt.Fprintf(out, "  %d. %s\n", i+1, o)
	}
	fmt.Fprintf(out, "  %d. do nothing\n", len(options)+1)
	return nil
}

// historyRestoreCmd lets `devbox restore` take an id prefix and explains its
// pruned and missing-path failures.
func historyRestoreCmd(cmd *cobra.Command) *cobra.Command {
	restore := cmd.RunE
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		share, snapshot := args[0], args[1]
		v, err := openHistory(share)
		if err != nil {
			return err
		}
		// The hub lists a window of history, so a prefix that looks unique in
		// it may also name an older snapshot. Never guess what to restore.
		if len(snapshot) < 64 && len(v.snaps) >= hubLogCap {
			return fmt.Errorf("this share has more history than the newest %d snapshots that can be checked, so restore will not guess from a prefix.\n  1. repeat with the full 64 character id, from: devbox log %s (recommended)\n  2. see the restore commands for one file: devbox log %s --path <file>", hubLogCap, share, share)
		}
		id, err := resolveSnapshot(cmd.ErrOrStderr(), v.ids(), share, snapshot)
		if err != nil {
			return err
		}
		args = append([]string{share, id}, args[2:]...)
		err = restore(cmd, args)
		switch {
		case err == nil:
		case strings.Contains(err.Error(), "not in snapshot"):
			return fmt.Errorf("%w\n  1. find the versions that have it: devbox log %s --path <file> (recommended)\n  2. list the snapshot: devbox show %s %s", err, share, share, args[1])
		case strings.Contains(err.Error(), "no such blob"):
			return fmt.Errorf("%w: %w\n  1. pick a newer snapshot from: devbox log %s (recommended)\n  2. keep more history on the hub: devbox-hub gc --keep <n>", history.ErrPruned, err, share)
		}
		return err
	}
	return cmd
}
