package meta

import (
	"encoding/json"
	"strings"
)

// Activity is the durable dashboard envelope. Payload is versioned by its type.
type Activity struct {
	ID                  int64
	TS                  int64
	Device, Share, Type string
	Payload             json.RawMessage
}
type ActivityFilter struct {
	Before                    int64
	Limit                     int
	Device, Share, Type, Path string
}

func (d *DB) AddActivity(a Activity) (int64, error) {
	r, e := d.sql.Exec(`INSERT INTO dashboard_activity(ts,device,share,type,payload) VALUES(?,?,?,?,?)`, a.TS, a.Device, a.Share, a.Type, string(a.Payload))
	if e != nil {
		return 0, e
	}
	return r.LastInsertId()
}
func (d *DB) ActivityLog(f ActivityFilter) ([]Activity, error) {
	if f.Limit < 1 || f.Limit > 201 {
		f.Limit = 50
	}
	q := `SELECT id,ts,device,share,type,payload FROM dashboard_activity WHERE 1=1`
	args := []any{}
	if f.Before > 0 {
		q += ` AND id<?`
		args = append(args, f.Before)
	}
	for _, x := range []struct{ k, v string }{{"device", f.Device}, {"share", f.Share}, {"type", f.Type}} {
		if x.v != "" {
			q += " AND " + x.k + "=?"
			args = append(args, x.v)
		}
	}
	if f.Path != "" {
		q += ` AND EXISTS (SELECT 1 FROM json_each(payload,'$.files') WHERE instr(lower(json_extract(value,'$.path')),?)>0)`
		args = append(args, strings.ToLower(f.Path))
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, f.Limit)
	rows, e := d.sql.Query(q, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Activity{}
	for rows.Next() {
		var a Activity
		var p string
		if e = rows.Scan(&a.ID, &a.TS, &a.Device, &a.Share, &a.Type, &p); e != nil {
			return nil, e
		}
		a.Payload = json.RawMessage(p)
		out = append(out, a)
	}
	return out, rows.Err()
}
func (d *DB) PruneActivity(before int64, max int) error {
	_, e := d.sql.Exec(`DELETE FROM dashboard_activity WHERE ts<? OR id IN (SELECT id FROM dashboard_activity ORDER BY id DESC LIMIT -1 OFFSET ?)`, before, max)
	return e
}
func (d *DB) KnownSnapshot(device, share string) string {
	var s string
	_ = d.sql.QueryRow(`SELECT snapshot FROM dashboard_known WHERE device=? AND share=?`, device, share).Scan(&s)
	return s
}
func (d *DB) SetKnownSnapshot(device, share, snapshot string) error {
	_, e := d.sql.Exec(`INSERT INTO dashboard_known VALUES(?,?,?) ON CONFLICT(device,share) DO UPDATE SET snapshot=excluded.snapshot`, device, share, snapshot)
	return e
}
func (d *DB) ManifestSnapshots(hash string) ([]SnapshotRef, error) {
	rows, e := d.sql.Query(`SELECT share,id FROM snapshots WHERE manifest_hash=?`, hash)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []SnapshotRef{}
	for rows.Next() {
		var s SnapshotRef
		if e = rows.Scan(&s.Share, &s.ID); e != nil {
			return nil, e
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// LastTransfers reads every device's latest retained transfer in one query.
func (d *DB) LastTransfers() (map[string]Activity, error) {
	rows, err := d.sql.Query(`SELECT a.id,a.ts,a.device,a.share,a.type,a.payload FROM dashboard_activity a JOIN (SELECT device,MAX(id) AS id FROM dashboard_activity WHERE type='transfer' GROUP BY device) latest ON latest.id=a.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Activity{}
	for rows.Next() {
		var a Activity
		var p string
		if err := rows.Scan(&a.ID, &a.TS, &a.Device, &a.Share, &a.Type, &p); err != nil {
			return nil, err
		}
		a.Payload = json.RawMessage(p)
		out[a.Device] = a
	}
	return out, rows.Err()
}
