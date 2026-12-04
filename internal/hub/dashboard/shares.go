package dashboard

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

// SetAssignmentNotifier wires desired-state changes to the hub event broker.
// Configure before serving requests.
func (d *Dashboard) SetAssignmentNotifier(f func(string))                  { d.assignmentNotify = f }
func (d *Dashboard) SetShareManifestReader(f func(string) ([]byte, error)) { d.shareManifest = f }
func (d *Dashboard) shareRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/shares", d.handleShares)
	m.HandleFunc("POST /api/shares", d.handleCreateShare)
	m.HandleFunc("DELETE /api/shares/{name}", d.handleDeleteShare)
	m.HandleFunc("PUT /api/clients/{id}/shares/{share}", d.handleAssignShare)
	m.HandleFunc("DELETE /api/clients/{id}/shares/{share}", d.handleUnassignShare)
}

// shareTotals caches per-manifest file counts and bytes. A manifest hash is
// immutable, so a hit never needs the file list decoded again.
type shareTotals struct {
	mu sync.Mutex
	m  map[string][2]int64
}

func (c *shareTotals) get(hash string, load func(string) ([]byte, error)) (files int, bytes int64, ok bool) {
	c.mu.Lock()
	v, hit := c.m[hash]
	c.mu.Unlock()
	if hit {
		return int(v[0]), v[1], true
	}
	b, e := load(hash)
	if e != nil {
		return 0, 0, false
	}
	m, e := manifest.Unmarshal(b)
	if e != nil {
		return 0, 0, false
	}
	for _, f := range m.Entries {
		bytes += f.Size
	}
	c.mu.Lock()
	if c.m == nil || len(c.m) >= 512 {
		c.m = map[string][2]int64{}
	}
	c.m[hash] = [2]int64{int64(len(m.Entries)), bytes}
	c.mu.Unlock()
	return len(m.Entries), bytes, true
}

// shareFailure turns an error into a plain message: meta.UserError text is
// shown as is; anything else (database errors) becomes a generic message.
func shareFailure(w http.ResponseWriter, e error, fallback string) {
	var u meta.UserError
	if errors.As(e, &u) {
		adminError(w, 400, u.Error())
		return
	}
	adminError(w, 500, fallback)
}
func shareBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	dec.DisallowUnknownFields()
	if e := dec.Decode(v); e != nil {
		adminError(w, 400, "Send a valid JSON object with the documented fields.")
		return false
	}
	if dec.Decode(new(any)) != io.EOF {
		adminError(w, 400, "Send one JSON object.")
		return false
	}
	return true
}
func (d *Dashboard) assignmentChanged(r *http.Request, typ, device, share string, mode ...string) {
	a, _ := r.Context().Value(accessKey{}).(accessInfo)
	event := Activity{TS: time.Now().UnixMilli(), Type: typ, Device: device, Share: share, Actor: a.actor, Files: []File{}}
	if len(mode) > 0 {
		event.Mode = mode[0]
	}
	d.storeActivity(event)
	if d.assignmentNotify != nil && device != "" {
		d.assignmentNotify(device)
	}
}

type managedShare struct {
	Name      string               `json:"name"`
	Head      string               `json:"head"`
	UpdatedAt int64                `json:"updated_at"`
	Files     int                  `json:"files"`
	Bytes     int64                `json:"bytes"`
	Boxes     []meta.AssignmentBox `json:"boxes"`
}

func (d *Dashboard) handleShares(w http.ResponseWriter, r *http.Request) {
	stats, e := d.db.ShareStats()
	if e != nil {
		adminError(w, 500, "Could not read shares.")
		return
	}
	boxes, e := d.db.AssignmentBoxes()
	if e != nil {
		adminError(w, 500, "Could not read assignments.")
		return
	}
	out := []managedShare{}
	for _, s := range stats {
		x := managedShare{Name: s.Name, Head: s.Head, UpdatedAt: s.UpdatedAt, Boxes: []meta.AssignmentBox{}}
		if s.Head != "" && d.shareManifest != nil {
			// An unreadable list is skipped (zero totals), never a 500 for every share.
			if files, bytes, ok := d.totals.get(s.Head, d.shareManifest); ok {
				x.Files, x.Bytes = files, bytes
			}
		}
		for _, b := range boxes {
			if b.Share == s.Name {
				x.Boxes = append(x.Boxes, b)
			}
		}
		out = append(out, x)
	}
	writeLiveJSON(w, out)
}
func (d *Dashboard) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Name       string `json:"name"`
		FromDevice string `json:"from_device"`
		FromPath   string `json:"from_path"`
	}
	if !shareBody(w, r, &q) {
		return
	}
	if (q.FromDevice == "") != (q.FromPath == "") {
		adminError(w, 400, "Provide both from_device and from_path, or neither.")
		return
	}
	if len(q.FromPath) > 4096 {
		adminError(w, 400, "Path is too long.")
		return
	}
	if e := d.db.CreateManagedShare(q.Name, q.FromDevice, q.FromPath); e != nil {
		shareFailure(w, e, "Could not create the share. Try again; if it keeps failing check the hub log.")
		return
	}
	d.assignmentChanged(r, "share_create", q.FromDevice, q.Name)
	writeLiveJSON(w, map[string]any{"ok": true, "name": q.Name})
}
func (d *Dashboard) handleAssignShare(w http.ResponseWriter, r *http.Request) {
	var q struct {
		Mode         string  `json:"mode"`
		Path         *string `json:"path"`
		AllowOutside bool    `json:"allow_outside"`
	}
	if !shareBody(w, r, &q) {
		return
	}
	id, share := r.PathValue("id"), r.PathValue("share")
	assignments, e := d.db.Assignments(id)
	if e != nil {
		adminError(w, 500, "Could not read assignments.")
		return
	}
	var cur *proto.Assignment
	for i := range assignments {
		if assignments[i].Share == share && assignments[i].Desired == "present" {
			cur = &assignments[i]
		}
	}
	path, publish := "", ""
	if cur != nil {
		// Changing only the mode keeps the folder and source the box already has.
		// The dashboard shows the box's resolved folder, so treat that as "unchanged" too.
		publish = cur.PublishFrom
		actual, _ := d.db.AssignmentActualPath(id, share)
		if q.Path == nil || *q.Path == cur.Path || (actual != "" && *q.Path == actual) {
			path = cur.Path
			q.AllowOutside = true // already accepted when it was assigned
		}
	}
	if q.Path != nil && (cur == nil || path != cur.Path) {
		path = *q.Path
	}
	if len(path) > 4096 {
		adminError(w, 400, "Path is too long.")
		return
	}
	if !q.AllowOutside {
		if e := meta.CheckDestination(path); e != nil {
			adminError(w, 400, e.Error())
			return
		}
	}
	adopted, e := d.db.AssignShareAdopt(id, share, path, q.Mode, publish)
	if e != nil {
		shareFailure(w, e, "Could not assign the share. Try again; if it keeps failing check the hub log.")
		return
	}
	typ := "share_assign"
	if cur != nil {
		typ = "share_update"
		if cur.Mode != q.Mode {
			typ = "share_access"
		}
	}
	d.assignmentChanged(r, typ, id, share, q.Mode)
	out := map[string]any{"ok": true, "adopted": adopted}
	if adopted > 0 {
		out["message"] = fmt.Sprintf("%d box(es) already syncing this share were kept with their current access (adopted).", adopted)
	}
	writeLiveJSON(w, out)
}
func (d *Dashboard) handleUnassignShare(w http.ResponseWriter, r *http.Request) {
	id, share := r.PathValue("id"), r.PathValue("share")
	ok, e := d.db.RemoveAssignment(id, share)
	if e != nil {
		adminError(w, 500, "Could not remove assignment.")
		return
	}
	if !ok {
		adminError(w, 404, "Assignment not found; refresh shares.")
		return
	}
	d.assignmentChanged(r, "share_unassign", id, share)
	writeLiveJSON(w, map[string]any{"ok": true, "message": "Assignment removed. Every file stays on the box and hub."})
}

// handleDeleteShare removes a share from the hub. Boxes assigned to it stop
// syncing and keep every file; the name is tombstoned until created again.
func (d *Dashboard) handleDeleteShare(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var q struct {
		Confirm string `json:"confirm"`
	}
	if !shareBody(w, r, &q) {
		return
	}
	if q.Confirm != name {
		adminError(w, 400, "Type the share name exactly to confirm deleting it.")
		return
	}
	var chunksOf func(string) []string
	if d.shareManifest != nil {
		chunksOf = func(h string) []string {
			b, e := d.shareManifest(h)
			if e != nil {
				return nil
			}
			m, e := manifest.Unmarshal(b)
			if e != nil {
				return nil
			}
			var out []string
			for _, f := range m.Entries {
				out = append(out, f.Chunks...)
			}
			return out
		}
	}
	devices, e := d.db.DeleteManagedShare(name, chunksOf)
	if errors.Is(e, meta.ErrShareNotFound) {
		adminError(w, 404, "Share not found; refresh shares.")
		return
	}
	if e != nil {
		adminError(w, 500, "Could not delete the share. Try again; if it keeps failing check the hub log.")
		return
	}
	// Audit entry and live dashboard event (type share_delete), then one
	// assignment event per box so open dashboards and the boxes update at once.
	d.assignmentChanged(r, "share_delete", "", name)
	for _, id := range devices {
		d.Emit(Event{Type: "assignment", Device: id, Share: name, State: "removed"})
		if d.assignmentNotify != nil {
			d.assignmentNotify(id)
		}
	}
	writeLiveJSON(w, map[string]any{"ok": true, "removed_from": len(devices),
		"message": fmt.Sprintf("Deleted %s. %d box(es) stopped syncing it and kept every file.", name, len(devices))})
}
