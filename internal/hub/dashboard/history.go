// History and restore API. Times are Unix SECONDS (as in GET /api/shares),
// except the activity log's ts. Errors are {"error": "..."}.
//
//	GET  /api/shares/{name}/history?cursor=&limit=30          snapshots with change counts
//	GET  /api/shares/{name}/history/{snapshot}                files changed vs the parent
//	GET  /api/shares/{name}/history?path=P&cursor=&limit=100  snapshots that changed P (100 at most)
//	POST /api/shares/{name}/restore {"snapshot":"…","path":"…"} (admin, application/json)
//
// Reads need the same access as the rest of the dashboard. Restore is a
// mutation, so it has the admin, Host and cross-origin checks of the others.
package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/history"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
)

// HistoryBackend is what the hub provides: verified manifest reads and the
// head-moving restore.
type HistoryBackend struct {
	Reader  *history.Reader
	Restore func(share, snapshot, path string, audit RestoreAudit) (Restored, error)
}

// RestoreAudit builds the activity entry the hub stores with the head move.
type RestoreAudit func(Restored) Activity

// Restored describes the outcome of a restore. Changed is false when the head
// already had the requested content.
type Restored struct {
	Changed        bool
	Head, Previous string
	Changes        []history.Change
	ActivityID     int64 // the stored audit entry, when Changed
}

// Restore failures the hub reports.
var (
	ErrShareGone     = errors.New("this share was deleted")
	ErrNotInSnapshot = errors.New("that file is not in the chosen snapshot; pick one from the file's history")
	ErrHeadBusy      = errors.New("boxes kept changing this share; nothing was restored, try again")
)

// ClashError means the file cannot be put back beside what is there now.
type ClashError struct{ With string }

func (e *ClashError) Error() string {
	return "the current share has a file or folder that collides with it; restore the whole snapshot instead, or rename the other one first"
}

// SetHistory connects the hub. Call it before serving.
func (d *Dashboard) SetHistory(h HistoryBackend) { d.past = h }

func (d *Dashboard) historyRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/shares/{name}/history", d.handleHistory)
	m.HandleFunc("GET /api/shares/{name}/history/{snapshot}", d.handleHistorySnapshot)
	m.HandleFunc("POST /api/shares/{name}/restore", d.handleRestore)
}

type historySnapshot struct {
	ID         string `json:"id"`
	Parent     string `json:"parent"`
	Device     string `json:"device"`
	DeviceName string `json:"device_name"`
	CreatedAt  int64  `json:"created_at"`
	Current    bool   `json:"current"`
}

type historyEntry struct {
	historySnapshot
	history.Counts
	Pruned bool `json:"pruned"`
}

type restoreTarget struct {
	Snapshot string `json:"snapshot"`
	Path     string `json:"path"`
}

type pathEvent struct {
	historySnapshot
	Change  string        `json:"change"`
	Size    int64         `json:"size"`
	Restore restoreTarget `json:"restore"`
}

type historyContext struct {
	share, head string
	names       map[string]string
}

// openShare checks the backend and share; it has answered when ok is false.
func (d *Dashboard) openShare(w http.ResponseWriter, r *http.Request) (c historyContext, ok bool) {
	if d.past.Reader == nil {
		adminError(w, 503, "History is not available on this hub.")
		return c, false
	}
	c.share = r.PathValue("name")
	shares, err := d.db.ShareNames()
	if err == nil {
		var gone bool
		if gone, err = d.db.ShareDeleted(c.share); err == nil {
			found := false
			for _, s := range shares {
				found = found || s == c.share
			}
			if !found || gone {
				adminError(w, 404, "Share not found; refresh the dashboard.")
				return c, false
			}
			c.head, _, err = d.db.ShareHead(c.share)
		}
	}
	devs, derr := d.db.Devices()
	if err != nil || derr != nil {
		adminError(w, 500, "Could not read the share.")
		return c, false
	}
	c.names = map[string]string{"dashboard": "dashboard"}
	for _, dv := range devs {
		c.names[dv.ID] = dv.Name
	}
	return c, true
}

func (c historyContext) snapshot(s meta.SnapInfo) historySnapshot {
	return historySnapshot{ID: s.ID, Parent: s.Parent, Device: s.Device, DeviceName: c.names[s.Device], CreatedAt: s.CreatedAt, Current: s.ID == c.head}
}

func (d *Dashboard) filenames() bool {
	d.live.mu.Lock()
	defer d.live.mu.Unlock()
	return d.live.filenames
}

// changes diffs a snapshot against its parent.
func (d *Dashboard) changes(s meta.SnapInfo) ([]history.Change, error) {
	cur, err := d.past.Reader.Manifest(s.ID)
	if err != nil {
		return nil, err
	}
	old, err := d.past.Reader.Manifest(s.Parent)
	if err != nil {
		return nil, err
	}
	return history.Diff(old, cur), nil
}

// page reads one page of snapshots plus the cursor for the next.
func (d *Dashboard) page(w http.ResponseWriter, r *http.Request, share string, def, most int) (rows []meta.HistoryRow, next string, ok bool) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > most {
		limit = def
	}
	var ts, row int64
	if cur := q.Get("cursor"); cur != "" {
		a, b, found := strings.Cut(cur, ".")
		var e1, e2 error
		ts, e1 = strconv.ParseInt(a, 10, 64)
		row, e2 = strconv.ParseInt(b, 10, 64)
		if !found || e1 != nil || e2 != nil || row < 1 {
			adminError(w, 400, "Bad cursor; reload from the first page.")
			return nil, "", false
		}
	}
	rows, err := d.db.SnapshotPage(share, ts, row, limit+1)
	if err != nil {
		adminError(w, 500, "Could not read history.")
		return nil, "", false
	}
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		next = fmt.Sprintf("%d.%d", last.CreatedAt, last.Row)
	}
	return rows, next, true
}

func (d *Dashboard) handleHistory(w http.ResponseWriter, r *http.Request) {
	c, ok := d.openShare(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Has("path") {
		d.handlePathHistory(w, r, c)
		return
	}
	rows, next, ok := d.page(w, r, c.share, 30, 100)
	if !ok {
		return
	}
	entries := []historyEntry{}
	for _, row := range rows {
		e := historyEntry{historySnapshot: c.snapshot(row.SnapInfo)}
		changes, err := d.changes(row.SnapInfo)
		switch {
		case errors.Is(err, history.ErrPruned):
			e.Pruned = true
		case err != nil:
			adminError(w, 500, "Could not read a snapshot.")
			return
		default:
			e.Counts = history.Count(changes)
		}
		entries = append(entries, e)
	}
	writeLiveJSON(w, map[string]any{"share": c.share, "head": c.head, "entries": entries, "next_cursor": next})
}

func (d *Dashboard) handlePathHistory(w http.ResponseWriter, r *http.Request, c historyContext) {
	if !d.filenames() {
		adminError(w, 403, "File names are hidden on this hub (--dashboard-record-files=false). Use devbox log <share> --path <file> on a box instead.")
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		adminError(w, 400, "Give a file path relative to the share.")
		return
	}
	rows, next, ok := d.page(w, r, c.share, 100, 100)
	if !ok {
		return
	}
	snaps := make([]history.Snapshot, len(rows))
	info := map[string]meta.SnapInfo{}
	for i, row := range rows {
		snaps[i] = history.Snapshot{ID: row.ID, Parent: row.Parent, Device: row.Device, CreatedAt: row.CreatedAt}
		info[row.ID] = row.SnapInfo
	}
	found, holds, pruned, err := d.past.Reader.PathLog(snaps, "", path)
	var current manifest.Manifest
	if err == nil {
		current, err = d.past.Reader.Manifest(c.head)
	}
	if err != nil {
		adminError(w, 500, "Could not read a snapshot.")
		return
	}
	now, exists := history.Find(current, path)
	events := []pathEvent{}
	var recommended *restoreTarget
	if !exists && holds != "" {
		recommended = &restoreTarget{holds, path}
	}
	for _, e := range found {
		events = append(events, pathEvent{c.snapshot(info[e.Snapshot.ID]), e.Change, e.Size, restoreTarget{e.Restore, path}})
		if recommended == nil && (!exists || !manifest.SameContent(e.Entry, now)) {
			recommended = &restoreTarget{e.Restore, path}
		}
	}
	writeLiveJSON(w, map[string]any{"share": c.share, "head": c.head, "path": path, "exists": exists, "events": events,
		"restore": recommended, "searched": len(rows), "pruned": pruned, "next_cursor": next})
}

// find resolves a snapshot id or prefix within a share, answering on failure.
func (d *Dashboard) find(w http.ResponseWriter, share, id string) (meta.HistoryRow, bool) {
	var none meta.HistoryRow
	if !history.ValidPrefix(id) {
		adminError(w, 400, history.ErrBadID.Error())
		return none, false
	}
	rows, err := d.db.SnapshotMatches(share, id, 6)
	switch {
	case err != nil:
		adminError(w, 500, "Could not read history.")
	case len(rows) == 0:
		adminError(w, 404, "Snapshot not found; it may have been garbage collected. Reload the history.")
	case len(rows) > 1:
		ids := make([]string, len(rows))
		for i, r := range rows {
			ids[i] = r.ID
		}
		total, err := d.db.CountSnapshotMatches(share, id)
		if err != nil {
			adminError(w, 500, "Could not read history.")
			break
		}
		adminError(w, 409, (&history.AmbiguousError{Prefix: id, Candidates: ids, More: total - len(ids)}).Error())
	default:
		return rows[0], true
	}
	return none, false
}

func (d *Dashboard) handleHistorySnapshot(w http.ResponseWriter, r *http.Request) {
	c, ok := d.openShare(w, r)
	if !ok {
		return
	}
	row, ok := d.find(w, c.share, r.PathValue("snapshot"))
	if !ok {
		return
	}
	changes, err := d.changes(row.SnapInfo)
	if errors.Is(err, history.ErrPruned) {
		adminError(w, 410, "The file list needed for this comparison was removed by garbage collection. Pick a newer snapshot.")
		return
	}
	if err != nil {
		adminError(w, 500, "Could not read a snapshot.")
		return
	}
	files, hidden := changes, !d.filenames()
	if hidden {
		files = []history.Change{}
	}
	truncated := len(files) > FileLimit
	if truncated {
		files = files[:FileLimit]
	}
	writeLiveJSON(w, map[string]any{"share": c.share, "head": c.head, "snapshot": c.snapshot(row.SnapInfo), "counts": history.Count(changes),
		"file_count": len(changes), "files": files, "truncated": truncated, "names_hidden": hidden})
}

func (d *Dashboard) handleRestore(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Snapshot string `json:"snapshot"`
		Path     string `json:"path"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF {
		adminError(w, 400, `Send one JSON object: {"snapshot":"<id>","path":"<optional file>"}.`)
		return
	}
	c, ok := d.openShare(w, r)
	if !ok {
		return
	}
	row, ok := d.find(w, c.share, req.Snapshot)
	if !ok {
		return
	}
	audit := d.restoreAudit(r, c.share, row.ID)
	res, err := d.past.Restore(c.share, row.ID, req.Path, audit)
	var clash *ClashError
	switch {
	case err == nil:
	case errors.Is(err, ErrShareGone), errors.Is(err, ErrNotInSnapshot):
		adminError(w, 404, err.Error())
		return
	case errors.Is(err, meta.ErrSourceGone):
		adminError(w, 410, "That snapshot is no longer part of this share. Reload the history.")
		return
	case errors.Is(err, history.ErrPruned):
		adminError(w, 410, "Content needed for this restore was removed by garbage collection. Pick a newer snapshot.")
		return
	case errors.Is(err, ErrHeadBusy), errors.As(err, &clash):
		adminError(w, 409, err.Error())
		return
	default:
		adminError(w, 500, "Could not restore; nothing was changed.")
		return
	}
	if res.Changed {
		entry := audit(res)
		entry.ID = res.ActivityID
		d.broker.publish(Event{TS: entry.TS, Type: entry.Type, Share: c.share, Activity: &entry})
	}
	writeLiveJSON(w, map[string]any{"ok": true, "changed": res.Changed, "share": c.share, "snapshot": row.ID,
		"head": res.Head, "previous_head": res.Previous, "file_count": len(res.Changes), "counts": history.Count(res.Changes)})
}

// restoreAudit describes a restore for the activity log.
func (d *Dashboard) restoreAudit(r *http.Request, share, from string) RestoreAudit {
	who, _ := r.Context().Value(accessKey{}).(accessInfo)
	names, ts := d.filenames(), time.Now().UnixMilli()
	return func(res Restored) Activity {
		a := Activity{TS: ts, Type: "restore", Actor: who.actor, Share: share, Snapshot: res.Head,
			RestoredFrom: from, FileCount: len(res.Changes), Bytes: history.Count(res.Changes).Bytes, Files: []File{}}
		if names {
			for _, c := range res.Changes {
				if len(a.Files) == FileLimit {
					break
				}
				a.Files = append(a.Files, File{c.Path, c.Change, c.Size})
			}
			if len(a.Files) > 0 {
				a.RepresentativePath = a.Files[0].Path
			}
		}
		return a
	}
}
