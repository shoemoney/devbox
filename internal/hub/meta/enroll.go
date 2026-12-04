package meta

// Enrollment is public pending-token metadata; the credential is never returned.
type Enrollment struct {
	ID        string `json:"id"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at"`
}

// CreateEnrollment atomically creates a normal token and its dashboard metadata.
func (d *DB) CreateEnrollment(id, hash string, createdMS, expiresSec int64) error {
	return d.CreateEnrollmentShare(id, hash, createdMS, expiresSec, "", "")
}

// CreateEnrollmentShare also records the share and local path the enrollment line
// carries, so the joining box gets a managed assignment when it redeems the token.
func (d *DB) CreateEnrollmentShare(id, hash string, createdMS, expiresSec int64, share, path string) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`INSERT INTO tokens(hash,expires_at) VALUES(?,?)`, hash, expiresSec); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO dashboard_enroll(id,token_hash,created_at,share,path) VALUES(?,?,?,?,?)`, id, hash, createdMS, share, path); err != nil {
		return err
	}
	return tx.Commit()
}
func (d *DB) PendingEnrollments(now int64) ([]Enrollment, error) {
	rows, err := d.sql.Query(`SELECT e.id,e.created_at,t.expires_at*1000 FROM dashboard_enroll e JOIN tokens t ON t.hash=e.token_hash WHERE t.used=0 AND t.expires_at>? ORDER BY e.created_at`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Enrollment{}
	for rows.Next() {
		var e Enrollment
		if err := rows.Scan(&e.ID, &e.CreatedAt, &e.ExpiresAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
func (d *DB) EnrollmentID(hash string) string {
	var id string
	_ = d.sql.QueryRow(`SELECT id FROM dashboard_enroll WHERE token_hash=?`, hash).Scan(&id)
	return id
}
func (d *DB) CancelEnrollment(id string, now int64) (bool, error) {
	res, err := d.sql.Exec(`UPDATE tokens SET used=1 WHERE used=0 AND expires_at>? AND hash=(SELECT token_hash FROM dashboard_enroll WHERE id=?)`, now, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

type DeviceShare struct {
	Path    string `json:"path"`
	Mode    string `json:"mode"`
	State   string `json:"state"`
	Error   string `json:"error"`
	Managed bool   `json:"managed"`

	Name     string `json:"name"`
	Role     string `json:"role"`
	Writable bool   `json:"writable"`
}

// DeviceShares uses one query for all devices and shares, applying both ACLs and
// the legacy per-device write clamp. Revoked devices retain setup information.
func (d *DB) DeviceShares() (map[string][]DeviceShare, error) {
	rows, err := d.sql.Query(`SELECT d.id,s.name,CASE WHEN s.acl_mode='legacy' THEN 40 ELSE COALESCE(m.role,0) END,COALESCE(a.writable,1) FROM devices d CROSS JOIN shares s LEFT JOIN members m ON m.share=s.name AND m.principal_id=d.principal_id LEFT JOIN access a ON a.device_id=d.id AND a.share=s.name WHERE s.acl_mode='legacy' OR m.role>=10 ORDER BY d.id,s.name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]DeviceShare{}
	for rows.Next() {
		var id, name string
		var role, w int
		if err := rows.Scan(&id, &name, &role, &w); err != nil {
			return nil, err
		}
		out[id] = append(out[id], DeviceShare{Name: name, Role: RoleName(role), Writable: w != 0 && role >= RoleEditor})
	}
	return out, rows.Err()
}

// EnrollmentShare returns the share and path an enrollment token was minted for
// (share is empty for a plain enrollment or any other token).
func (d *DB) EnrollmentShare(hash string) (share, path string) {
	_ = d.sql.QueryRow(`SELECT share,path FROM dashboard_enroll WHERE token_hash=?`, hash).Scan(&share, &path)
	return share, path
}
