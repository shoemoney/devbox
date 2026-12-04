package meta

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

// AssignShare commits desired configuration and its membership grant atomically.
// Principals can own several boxes; grant the strongest role needed by any of
// their assignments, and use the device write clamp for per-box read-only mode.
func (d *DB) AssignShare(device, share, path, mode, publish string) error {
	if mode != "rw" && mode != "ro" {
		return fmt.Errorf("mode must be rw or ro")
	}
	tx, e := d.sql.Begin()
	if e != nil {
		return e
	}
	defer tx.Rollback()
	return assignShare(tx, device, share, path, mode, publish)
}
func assignShare(tx *sql.Tx, device, share, path, mode, publish string) error {
	var e error
	var principal string
	if e = tx.QueryRow(`SELECT principal_id FROM devices WHERE id=? AND revoked=0`, device).Scan(&principal); e != nil {
		return fmt.Errorf("active client not found")
	}
	var name string
	if e = tx.QueryRow(`SELECT name FROM shares WHERE name=?`, share).Scan(&name); e != nil {
		return fmt.Errorf("share not found")
	}
	_, e = tx.Exec(`INSERT INTO assignments(device,share,path,mode,desired,publish_from) VALUES(?,?,?,?,'present',?) ON CONFLICT(device,share) DO UPDATE SET path=excluded.path,mode=excluded.mode,desired='present',publish_from=excluded.publish_from,revision=assignments.revision+1,state='pending',error=''`, device, share, path, mode, publish)
	if e != nil {
		return e
	}
	role := RoleViewer
	var writers int
	if e = tx.QueryRow(`SELECT COUNT(*) FROM assignments a JOIN devices d ON d.id=a.device WHERE a.share=? AND d.principal_id=? AND a.desired='present' AND a.mode='rw'`, share, principal).Scan(&writers); e != nil {
		return e
	}
	if writers > 0 {
		role = RoleEditor
	}
	// Preserve administrative grants; map ordinary membership to the strongest assigned mode.
	_, e = tx.Exec(`INSERT INTO members(share,principal_id,role,can_reshare) VALUES(?,?,?,0) ON CONFLICT(share,principal_id) DO UPDATE SET role=CASE WHEN members.role>20 THEN members.role ELSE excluded.role END`, share, principal, role)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(`UPDATE shares SET acl_mode='explicit' WHERE name=?`, share); e != nil {
		return e
	}
	// Assignment mode is enforced separately from the independent access clamp.
	return tx.Commit()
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
	rows, e := d.sql.Query(`SELECT share,path,mode,desired,publish_from,revision,state,error FROM assignments WHERE device=? ORDER BY share`, device)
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

// AssignmentWritable is an extra per-device clamp, independent of principal roles.
func (d *DB) AssignmentWritable(device, share string) (bool, error) {
	// Until the selected source publishes its first head, other boxes must not
	// win the race by pushing an empty snapshot. This also handles an offline
	// source while already-connected receivers are assigned immediately.
	var writable bool
	e := d.sql.QueryRow(`SELECT
 COALESCE((SELECT mode='rw' AND desired='present' FROM assignments WHERE device=? AND share=?),1)
 AND NOT EXISTS(SELECT 1 FROM assignments a JOIN shares s ON s.name=a.share
 WHERE a.share=? AND a.device<>? AND a.desired='present' AND a.publish_from<>'' AND COALESCE(s.head_snapshot,'')='')`, device, share, share, device).Scan(&writable)
	return writable, e
}
func (d *DB) ReportAssignment(device string, s proto.AssignmentStatus) (bool, error) {
	if s.Managed {
		r, e := d.sql.Exec(`UPDATE assignments SET state=?,error=?,actual_path=CASE WHEN ?='' THEN actual_path ELSE ? END WHERE device=? AND share=? AND revision=? AND ((desired='removed' AND ? IN ('removed','error')) OR (desired='present' AND ? IN ('syncing','error')))`, s.State, s.Error, s.Path, s.Path, device, s.Share, s.Revision, s.State, s.State)
		if e != nil {
			return false, e
		}
		n, e := r.RowsAffected()
		return n > 0, e
	}
	if s.State != "manual" {
		return false, fmt.Errorf("manual mount state must be manual")
	}
	_, e := d.sql.Exec(`INSERT INTO manual_mounts VALUES(?,?,?,?,?,?) ON CONFLICT(device,share) DO UPDATE SET path=excluded.path,mode=excluded.mode,state=excluded.state,error=excluded.error`, device, s.Share, s.Path, s.Mode, s.State, s.Error)
	return e == nil, e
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
	rows, e := d.sql.Query(`SELECT a.device,d.name,a.share,CASE WHEN a.actual_path!='' THEN a.actual_path ELSE a.path END,a.mode,a.state,a.error,1 FROM assignments a JOIN devices d ON d.id=a.device UNION ALL SELECT m.device,d.name,m.share,m.path,m.mode,m.state,m.error,0 FROM manual_mounts m JOIN devices d ON d.id=m.device WHERE NOT EXISTS(SELECT 1 FROM assignments a WHERE a.device=m.device AND a.share=m.share)`)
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
		return e
	}
	if exists {
		return fmt.Errorf("share already exists")
	}
	if _, e = tx.Exec(`INSERT INTO shares(name,created_by,created_at,acl_mode) VALUES(?,?,?,'explicit')`, name, "dashboard", time.Now().Unix()); e != nil {
		return e
	}
	if device != "" {
		return assignShare(tx, device, name, path, "rw", path)
	}
	return tx.Commit()
}
