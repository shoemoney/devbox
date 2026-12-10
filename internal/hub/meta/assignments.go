package meta

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

// AssignShare commits desired configuration and its membership grant atomically.
// Principals can own several boxes; grant the strongest role needed by any of
// their assignments, and use the device write clamp for per-box read-only mode.
func (d *DB) AssignShare(device, share, path, mode, publish string) error {
	_, e := d.AssignShareAdopt(device, share, path, mode, publish)
	return e
}

// AssignShareAdopt is AssignShare that also reports how many boxes already
// syncing a not-yet-assigned (legacy) share were adopted as access-only
// assignments so that none of them loses access.
func (d *DB) AssignShareAdopt(device, share, path, mode, publish string) (int, error) {
	if mode != "rw" && mode != "ro" {
		return 0, UserError("mode must be rw or ro")
	}
	tx, e := d.sql.Begin()
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	return assignShare(tx, device, share, path, mode, publish)
}
func assignShare(tx *sql.Tx, device, share, path, mode, publish string) (int, error) {
	if e := CheckSharePath(path); e != nil {
		return 0, e
	}
	if e := CheckSharePath(publish); e != nil {
		return 0, e
	}
	var e error
	var principal string
	if e = tx.QueryRow(`SELECT principal_id FROM devices WHERE id=? AND revoked=0`, device).Scan(&principal); e != nil {
		return 0, UserError("active client not found")
	}
	var name string
	if e = tx.QueryRow(`SELECT name FROM shares WHERE name=?`, share).Scan(&name); e != nil {
		return 0, UserError("share not found")
	}
	adopted, principals, e := adoptSyncingBoxes(tx, share, device)
	if e != nil {
		return 0, e
	}
	_, e = tx.Exec(`INSERT INTO assignments(device,share,path,mode,desired,publish_from) VALUES(?,?,?,?,'present',?) ON CONFLICT(device,share) DO UPDATE SET path=excluded.path,mode=excluded.mode,desired='present',publish_from=excluded.publish_from,revision=assignments.revision+1,state='pending',error='',adopted=0`, device, share, path, mode, publish)
	if e != nil {
		return 0, e
	}
	principals[principal] = true
	for p := range principals {
		if e = grantMember(tx, share, p); e != nil {
			return 0, e
		}
	}
	if _, e = tx.Exec(`UPDATE shares SET acl_mode='explicit' WHERE name=?`, share); e != nil {
		return 0, e
	}
	// Assignment mode is enforced separately from the independent access clamp.
	return adopted, tx.Commit()
}

// grantMember maps a principal's strongest present assignment to a role,
// preserving administrative grants.
func grantMember(tx *sql.Tx, share, principal string) error {
	role := RoleViewer
	var writers int
	if e := tx.QueryRow(`SELECT COUNT(*) FROM assignments a JOIN devices d ON d.id=a.device WHERE a.share=? AND d.principal_id=? AND a.desired='present' AND a.mode='rw'`, share, principal).Scan(&writers); e != nil {
		return e
	}
	if writers > 0 {
		role = RoleEditor
	}
	_, e := tx.Exec(`INSERT INTO members(share,principal_id,role,can_reshare) VALUES(?,?,?,0) ON CONFLICT(share,principal_id) DO UPDATE SET role=CASE WHEN members.role>20 THEN members.role ELSE excluded.role END`, share, principal, role)
	return e
}

// adoptSyncingBoxes runs on a share's first assignment. Until then access is
// open (legacy) or principal-based, and from then on it is per device and
// deny-by-default, so every box that could read the share under the old rules
// (every enrolled box for a legacy share, the members' boxes for an explicit one;
// pull-only boxes leave no durable trace, so history is not used) is recorded as
// an access-only ("adopted") assignment: rw if it could write, ro otherwise.
// Adopted rows are never sent to the box as desired state; its own mount keeps
// running. A manual mount report supplies the path and a ro mode when known.
func adoptSyncingBoxes(tx *sql.Tx, share, except string) (int, map[string]bool, error) {
	principals := map[string]bool{}
	var existing int
	if e := tx.QueryRow(`SELECT COUNT(*) FROM assignments WHERE share=?`, share).Scan(&existing); e != nil || existing > 0 {
		return 0, principals, e
	}
	var legacy bool
	if e := tx.QueryRow(`SELECT acl_mode='legacy' FROM shares WHERE name=?`, share).Scan(&legacy); e != nil {
		return 0, principals, e
	}
	rows, e := tx.Query(`SELECT d.id,d.principal_id,COALESCE(m.role,0),COALESCE(a.writable,1),COALESCE(mm.path,''),COALESCE(mm.mode,'rw')
FROM devices d
LEFT JOIN members m ON m.share=? AND m.principal_id=d.principal_id
LEFT JOIN access a ON a.device_id=d.id AND a.share=?
LEFT JOIN manual_mounts mm ON mm.device=d.id AND mm.share=?
WHERE d.revoked=0 AND d.id<>?`, share, share, share, except)
	if e != nil {
		return 0, principals, e
	}
	type box struct{ id, principal, path, mode string }
	var boxes []box
	for rows.Next() {
		var id, principal, path, mmode string
		var role, writable int
		if e = rows.Scan(&id, &principal, &role, &writable, &path, &mmode); e != nil {
			rows.Close()
			return 0, principals, e
		}
		if legacy {
			role = RoleOwner
		}
		if role < RoleViewer {
			continue
		}
		mode := "rw"
		if role < RoleEditor || writable == 0 || mmode == "ro" {
			mode = "ro"
		}
		boxes = append(boxes, box{id, principal, path, mode})
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return 0, principals, e
	}
	for _, b := range boxes {
		if _, e = tx.Exec(`INSERT INTO assignments(device,share,path,mode,desired,state,adopted) VALUES(?,?,?,?,'present','manual',1)`, b.id, share, b.path, b.mode); e != nil {
			return 0, principals, e
		}
		principals[b.principal] = true
	}
	return len(boxes), principals, nil
}

// RecordUpload notes that a box proved it holds a blob by uploading its bytes.
func (d *DB) RecordUpload(device, hash string) error {
	_, e := d.sql.Exec(`INSERT OR IGNORE INTO blob_uploaders(device,hash) SELECT ?,? WHERE EXISTS(SELECT 1 FROM devices WHERE id=? AND revoked=0)`, device, hash, device)
	return e
}

// Uploaded reports whether the box uploaded this blob itself.
func (d *DB) Uploaded(device, hash string) (bool, error) {
	var n int
	e := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM blob_uploaders WHERE device=? AND hash=?)`, device, hash).Scan(&n)
	return n == 1, e
}

// RecordAssignFailure keeps a failed join-time assignment visible: the dashboard
// lists it as a box in state "error" next to the share.
func (d *DB) RecordAssignFailure(device, share, path, msg string) error {
	_, e := d.sql.Exec(`INSERT INTO manual_mounts VALUES(?,?,?,?,?,?) ON CONFLICT(device,share) DO UPDATE SET path=excluded.path,mode=excluded.mode,state=excluded.state,error=excluded.error`, device, share, path, "rw", "error", msg)
	return e
}

// ShareProtected reports whether a share has ever had an assignment. From then
// on its access is per device and deny-by-default; a share without assignments
// keeps the legacy behaviour.
func (d *DB) ShareProtected(share string) (bool, error) {
	var n int
	e := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments WHERE share=?)`, share).Scan(&n)
	return n == 1, e
}

// AnyProtected reports whether any share is protected (a cheap fast path).
func (d *DB) AnyProtected() (bool, error) {
	var n int
	e := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM assignments)`).Scan(&n)
	return n == 1, e
}

// DeviceMayRead reports whether a device may read a share's head, log, manifests
// and chunks: always for a share without assignments, otherwise only with an
// active assignment (ro or rw). Removing the assignment revokes it at once.
func (d *DB) DeviceMayRead(device, share string) (bool, error) {
	var ok int
	e := d.sql.QueryRow(`SELECT CASE WHEN NOT EXISTS(SELECT 1 FROM assignments WHERE share=?) THEN 1
 ELSE EXISTS(SELECT 1 FROM assignments WHERE share=? AND device=? AND desired='present') END`, share, share, device).Scan(&ok)
	return ok == 1, e
}

// ManifestShares lists the shares that have a snapshot with this manifest hash.
func (d *DB) ManifestShares(hash string) ([]string, error) {
	rows, e := d.sql.Query(`SELECT DISTINCT share FROM snapshots WHERE manifest_hash=?`, hash)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if e = rows.Scan(&n); e != nil {
			return nil, e
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ShareHeads returns the head snapshot of every share that has one.
func (d *DB) ShareHeads() (map[string]string, error) {
	rows, e := d.sql.Query(`SELECT name,head_snapshot FROM shares WHERE COALESCE(head_snapshot,'')<>''`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var n, h string
		if e = rows.Scan(&n, &h); e != nil {
			return nil, e
		}
		out[n] = h
	}
	return out, rows.Err()
}
func (d *DB) RemoveAssignment(device, share string) (bool, error) {
	r, e := d.sql.Exec(`UPDATE assignments SET desired='removed',revision=revision+1,state='pending',error='',publish_from='' WHERE device=? AND share=?`, device, share)
	if e != nil {
		return false, e
	}
	n, e := r.RowsAffected()
	return n > 0, e
}
func (d *DB) Assignments(device string) ([]proto.Assignment, error) {
	rows, e := d.sql.Query(`SELECT share,path,mode,desired,publish_from,revision,state,error FROM assignments WHERE device=? AND adopted=0 ORDER BY share`, device)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []proto.Assignment{}
	for rows.Next() {
		var a proto.Assignment
		if e = rows.Scan(&a.Share, &a.Path, &a.Mode, &a.Desired, &a.PublishFrom, &a.Revision, &a.State, &a.Error); e != nil {
			return nil, e
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// AssignmentActualPath is the folder the box reported for an assignment, if any.
func (d *DB) AssignmentActualPath(device, share string) (string, error) {
	var p string
	e := d.sql.QueryRow(`SELECT actual_path FROM assignments WHERE device=? AND share=?`, device, share).Scan(&p)
	if e == sql.ErrNoRows {
		return "", nil
	}
	return p, e
}

// AssignmentWritable is an extra per-device clamp, independent of principal roles.
func (d *DB) AssignmentWritable(device, share string) (bool, error) {
	// Until the selected source publishes its first head, other boxes must not
	// win the race by pushing an empty snapshot. This also handles an offline
	// source while already-connected receivers are assigned immediately.
	var writable bool
	e := d.sql.QueryRow(`SELECT
 COALESCE((SELECT mode='rw' AND desired='present' FROM assignments WHERE device=? AND share=?),NOT EXISTS(SELECT 1 FROM assignments WHERE share=?))
 AND NOT EXISTS(SELECT 1 FROM assignments a JOIN shares s ON s.name=a.share
 WHERE a.share=? AND a.device<>? AND a.desired='present' AND a.publish_from<>'' AND COALESCE(s.head_snapshot,'')='')`, device, share, share, share, device).Scan(&writable)
	return writable, e
}

// ReportAssignment reports whether a status was accepted, including unchanged reports.
func (d *DB) ReportAssignment(device string, s proto.AssignmentStatus) (bool, error) {
	ok, _, err := d.ReportAssignmentChanged(device, s)
	return ok, err
}

// ReportAssignmentChanged atomically compares and stores status, so simultaneous
// retries cannot emit duplicate activity. Path/mode updates are still persisted.
func (d *DB) ReportAssignmentChanged(device string, s proto.AssignmentStatus) (accepted, changedStatus bool, err error) {
	tx, e := d.sql.Begin()
	if e != nil {
		return false, false, e
	}
	defer tx.Rollback()
	defer func() {
		if err == nil {
			err = tx.Commit()
		}
		if err != nil {
			accepted, changedStatus = false, false
		}
	}()
	// Acquire the write lock before reading the previous state.
	if _, e = tx.Exec(`UPDATE assignments SET state=state WHERE 0`); e != nil {
		return false, false, e
	}
	table := "manual_mounts"
	if s.Managed {
		table = "assignments"
	}
	var state, message string
	e = tx.QueryRow(`SELECT state,error FROM `+table+` WHERE device=? AND share=?`, device, s.Share).Scan(&state, &message)
	if e != nil && e != sql.ErrNoRows {
		return false, false, e
	}
	changed := e == sql.ErrNoRows || state != s.State || message != s.Error
	if s.Managed {
		r, e := tx.Exec(`UPDATE assignments SET state=?,error=?,actual_path=CASE WHEN ?='' THEN actual_path ELSE ? END WHERE device=? AND share=? AND revision=? AND ((desired='removed' AND ? IN ('removed','error')) OR (desired='present' AND ? IN ('syncing','error')))`, s.State, s.Error, s.Path, s.Path, device, s.Share, s.Revision, s.State, s.State)
		if e != nil {
			return false, false, e
		}
		n, e := r.RowsAffected()
		return n > 0, n > 0 && changed, e
	}
	if s.State != "manual" {
		return false, false, fmt.Errorf("manual mount state must be manual")
	}
	_, e = tx.Exec(`INSERT INTO manual_mounts VALUES(?,?,?,?,?,?) ON CONFLICT(device,share) DO UPDATE SET path=excluded.path,mode=excluded.mode,state=excluded.state,error=excluded.error`, device, s.Share, s.Path, s.Mode, s.State, s.Error)
	return e == nil, e == nil && changed, e
}

type AssignmentBox struct {
	DeviceID   string `json:"device_id"`
	DeviceName string `json:"device_name"`
	Share      string `json:"-"`
	Path       string `json:"path"`
	Mode       string `json:"mode"`
	State      string `json:"state"`
	Error      string `json:"error"`
	Managed    bool   `json:"-"`
}

func (d *DB) AssignmentBoxes() ([]AssignmentBox, error) {
	rows, e := d.sql.Query(`SELECT a.device,d.name,a.share,CASE WHEN a.actual_path!='' THEN a.actual_path ELSE a.path END,a.mode,a.state,a.error,1 FROM assignments a JOIN devices d ON d.id=a.device WHERE a.adopted=0
 UNION ALL SELECT m.device,d.name,m.share,m.path,m.mode,m.state,m.error,0 FROM manual_mounts m JOIN devices d ON d.id=m.device WHERE NOT EXISTS(SELECT 1 FROM assignments a WHERE a.device=m.device AND a.share=m.share AND a.adopted=0)
 UNION ALL SELECT a.device,d.name,a.share,a.path,a.mode,'manual','',0 FROM assignments a JOIN devices d ON d.id=a.device WHERE a.adopted=1 AND a.desired='present' AND NOT EXISTS(SELECT 1 FROM manual_mounts m WHERE m.device=a.device AND m.share=a.share)`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []AssignmentBox{}
	for rows.Next() {
		var b AssignmentBox
		if e = rows.Scan(&b.DeviceID, &b.DeviceName, &b.Share, &b.Path, &b.Mode, &b.State, &b.Error, &b.Managed); e != nil {
			return nil, e
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// CreateManagedShare creates the share and optional first publisher atomically.
func (d *DB) CreateManagedShare(name, device, path string) error {
	tx, e := d.sql.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	// Acquire the SQLite write lock before checking case collisions.
	if _, e = tx.Exec(`UPDATE shares SET name=name WHERE 0`); e != nil {
		return e
	}
	rows, e := tx.Query(`SELECT name FROM shares`)
	if e != nil {
		return e
	}
	names := []string{}
	exists := false
	for rows.Next() {
		var n string
		if e = rows.Scan(&n); e != nil {
			rows.Close()
			return e
		}
		names = append(names, n)
		exists = exists || n == name
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	if e = ValidateShareName(name, names); e != nil {
		return UserError(e.Error())
	}
	if exists {
		return UserError("share already exists")
	}
	// An explicit create clears the tombstone of a previously deleted name.
	if _, e = tx.Exec(`DELETE FROM deleted_shares WHERE name=?`, name); e != nil {
		return e
	}
	if _, e = tx.Exec(`INSERT INTO shares(name,created_by,created_at,acl_mode) VALUES(?,?,?,'explicit')`, name, "dashboard", time.Now().Unix()); e != nil {
		return e
	}
	if device != "" {
		_, e = assignShare(tx, device, name, path, "rw", path)
		return e
	}
	return tx.Commit()
}

// ErrShareDeleted is returned when a name was deleted from the dashboard and has
// not been created again. Boxes must pick another name or ask for a re-create.
var ErrShareDeleted = errors.New("this share was deleted from the dashboard; pick another name (recommended), or ask an admin to create it again")

// ShareDeleted reports whether the name is tombstoned.
func (d *DB) ShareDeleted(name string) (bool, error) {
	var n int
	e := d.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM deleted_shares WHERE name=?)`, name).Scan(&n)
	return n == 1, e
}

// DeleteManagedShare removes a share from the hub in one transaction. Every
// active assignment becomes desired='removed' (revision bumped, so each box
// stops syncing and keeps its files); snapshots, members, access, manual mounts
// and enrollment references go; the share row is replaced by a tombstone. The
// assignment rows stay so boxes that have not caught up read desired=removed and
// the share stays protected with no readers. chunksOf (optional) maps a manifest
// hash to its chunk hashes so refcounts drop and the existing GC can collect the
// blobs. It returns the devices with a managed assignment that was removed.
func (d *DB) DeleteManagedShare(name string, chunksOf func(manifest string) []string) ([]string, error) {
	tx, e := d.sql.Begin()
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	// Take the write lock first, as every other mutation does.
	if _, e = tx.Exec(`UPDATE shares SET name=name WHERE 0`); e != nil {
		return nil, e
	}
	var one int
	if e = tx.QueryRow(`SELECT 1 FROM shares WHERE name=?`, name).Scan(&one); e != nil {
		if errors.Is(e, sql.ErrNoRows) {
			return nil, ErrShareNotFound
		}
		return nil, e
	}
	rows, e := tx.Query(`SELECT device FROM assignments WHERE share=? AND desired='present' AND adopted=0 ORDER BY device`, name)
	if e != nil {
		return nil, e
	}
	var devices []string
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return nil, e
		}
		devices = append(devices, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	// Adopted (access-only) rows are never sent to boxes; they just stop granting access.
	if _, e = tx.Exec(`UPDATE assignments SET desired='removed',revision=revision+1,state='pending',error='',publish_from='' WHERE share=? AND desired='present'`, name); e != nil {
		return nil, e
	}
	if chunksOf != nil {
		srows, e := tx.Query(`SELECT manifest_hash FROM snapshots WHERE share=?`, name)
		if e != nil {
			return nil, e
		}
		var manifests []string
		for srows.Next() {
			var h string
			if e = srows.Scan(&h); e != nil {
				srows.Close()
				return nil, e
			}
			manifests = append(manifests, h)
		}
		e = srows.Err()
		srows.Close()
		if e != nil {
			return nil, e
		}
		for _, m := range manifests {
			seen := map[string]bool{}
			for _, h := range chunksOf(m) {
				if seen[h] {
					continue
				}
				seen[h] = true
				if _, e = tx.Exec(`UPDATE chunks SET refcount=max(0, refcount-1) WHERE hash=?`, h); e != nil {
					return nil, e
				}
			}
		}
	}
	for _, q := range []string{
		`DELETE FROM snapshots WHERE share=?`,
		`DELETE FROM members WHERE share=?`,
		`DELETE FROM access WHERE share=?`,
		`DELETE FROM manual_mounts WHERE share=?`,
		`DELETE FROM invites WHERE share=?`,
		`DELETE FROM dashboard_known WHERE share=?`,
		`UPDATE dashboard_enroll SET share='',path='' WHERE share=?`,
		`DELETE FROM shares WHERE name=?`,
	} {
		if _, e = tx.Exec(q, name); e != nil {
			return nil, e
		}
	}
	if _, e = tx.Exec(`INSERT INTO deleted_shares(name,deleted_at) VALUES(?,?) ON CONFLICT(name) DO UPDATE SET deleted_at=excluded.deleted_at`, name, time.Now().Unix()); e != nil {
		return nil, e
	}
	return devices, tx.Commit()
}

// ErrShareNotFound is returned when a share does not exist.
var ErrShareNotFound = errors.New("share not found")
