package meta

import (
	"database/sql"
	"errors"
)

// ErrSourceGone means the snapshot being restored left the share: it was pruned,
// or the share was deleted and created again.
var ErrSourceGone = errors.New("that snapshot is no longer part of this share")

// AcceptRestore is AcceptSnapshot for a restore of source. In one transaction it
// also requires that source still belongs to the share and writes the audit
// entry, so the head never moves without one. A head that already is s.ID is a
// replay: nothing is written and Advanced is false.
func (d *DB) AcceptRestore(s Snapshot, chunks []ChunkRef, source string, audit Activity) (result SnapshotAcceptance, activity int64, err error) {
	tx, err := d.sql.Begin()
	if err != nil {
		return result, 0, err
	}
	defer tx.Rollback()
	// Take the write lock before reading, as AcceptSnapshot does.
	if _, err := tx.Exec(`UPDATE shares SET head_snapshot=head_snapshot WHERE name=?`, s.Share); err != nil {
		return result, 0, err
	}
	err = tx.QueryRow(`SELECT COALESCE(head_snapshot,'') FROM shares WHERE name=?`, s.Share).Scan(&result.Head)
	if errors.Is(err, sql.ErrNoRows) { // the share was deleted meanwhile
		return result, 0, ErrSourceGone
	}
	if err != nil {
		return result, 0, err
	}
	if result.Head == s.ID {
		return result, 0, nil
	}
	if result.Head != s.ParentID {
		result.Conflict = true
		return result, 0, nil
	}
	var has bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM snapshots WHERE share=? AND id=?)`, s.Share, source).Scan(&has); err != nil {
		return result, 0, err
	}
	if !has {
		return result, 0, ErrSourceGone
	}
	if err := recordSnapshot(tx, s, chunks); err != nil {
		return result, 0, err
	}
	res, err := tx.Exec(`INSERT INTO dashboard_activity(ts,device,share,type,payload) VALUES(?,?,?,?,?)`, audit.TS, audit.Device, audit.Share, audit.Type, string(audit.Payload))
	if err != nil {
		return result, 0, err
	}
	if activity, err = res.LastInsertId(); err != nil {
		return result, 0, err
	}
	if err := tx.Commit(); err != nil {
		return result, 0, err
	}
	result.Head, result.Advanced = s.ID, true
	return result, activity, nil
}

// HistoryRow is one snapshot with its position in history order.
type HistoryRow struct {
	SnapInfo
	Row int64
}

// SnapshotPage lists a share's snapshots newest first, starting below
// (beforeTS, beforeRow) when beforeRow > 0. The cursor is positional, so it
// stays valid when garbage collection removes the snapshot it came from.
func (d *DB) SnapshotPage(share string, beforeTS, beforeRow int64, limit int) ([]HistoryRow, error) {
	q := `SELECT id, COALESCE(parent_id,''), device_id, created_at, rowid FROM snapshots WHERE share=?`
	args := []any{share}
	if beforeRow > 0 {
		q += ` AND (created_at<? OR (created_at=? AND rowid<?))`
		args = append(args, beforeTS, beforeTS, beforeRow)
	}
	return d.historyRows(q+` ORDER BY created_at DESC, rowid DESC LIMIT ?`, append(args, limit)...)
}

// SnapshotMatches returns up to limit snapshots of share whose id starts with
// prefix, which the caller has checked is lowercase hex.
func (d *DB) SnapshotMatches(share, prefix string, limit int) ([]HistoryRow, error) {
	return d.historyRows(`SELECT id, COALESCE(parent_id,''), device_id, created_at, rowid FROM snapshots
		WHERE share=? AND id>=? AND id<? ORDER BY id LIMIT ?`, share, prefix, prefix+"g", limit)
}

// CountSnapshotMatches counts what SnapshotMatches would return without a limit.
func (d *DB) CountSnapshotMatches(share, prefix string) (n int, err error) {
	err = d.sql.QueryRow(`SELECT COUNT(*) FROM snapshots WHERE share=? AND id>=? AND id<?`, share, prefix, prefix+"g").Scan(&n)
	return n, err
}

func (d *DB) historyRows(q string, args ...any) ([]HistoryRow, error) {
	rows, err := d.sql.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HistoryRow{}
	for rows.Next() {
		var r HistoryRow
		if err := rows.Scan(&r.ID, &r.Parent, &r.Device, &r.CreatedAt, &r.Row); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
