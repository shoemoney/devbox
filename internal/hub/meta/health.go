package meta

// ReadableShares is every share the device may read, in one query: the share
// exists, is not deleted, and passes the DeviceMayRead rule.
func (d *DB) ReadableShares(device string) (map[string]bool, error) {
	rows, err := d.sql.Query(`SELECT s.name FROM shares s
 WHERE NOT EXISTS(SELECT 1 FROM deleted_shares x WHERE x.name=s.name)
   AND (NOT EXISTS(SELECT 1 FROM assignments a WHERE a.share=s.name)
     OR EXISTS(SELECT 1 FROM assignments a WHERE a.share=s.name AND a.device=? AND a.desired='present'))`, device)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out[name] = true
	}
	return out, rows.Err()
}
