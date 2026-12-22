package meta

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
