package meta

import "github.com/shoemoney/devbox/pkg/proto"

// ReadPeers bounds the roster and returns only live device keys entitled to read
// this existing share. Legacy shares preserve their implicit-owner semantics.
func (d *DB) ReadPeers(share string) ([]proto.PeerDevice, error) {
	rows, err := d.sql.Query(`SELECT d.id,d.pubkey FROM devices d JOIN shares s ON s.name=?
 WHERE d.revoked=0 AND (s.acl_mode!='explicit' OR EXISTS
 (SELECT 1 FROM members m WHERE m.share=s.name AND m.principal_id=d.principal_id AND m.role>=?))
 ORDER BY d.id LIMIT 513`, share, RoleViewer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.PeerDevice{}
	for rows.Next() {
		var p proto.PeerDevice
		if err := rows.Scan(&p.ID, &p.Pubkey); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// PeerTransfer is an aggregate of self-reported LAN bytes for dashboard links.
// Reports describe optimization telemetry, never authorization or billing.
type PeerTransfer struct {
	Device string `json:"device"`
	Peer   string `json:"peer"`
	Bytes  int64  `json:"bytes"`
}

func (d *DB) PeerTransfers() ([]PeerTransfer, error) {
	rows, err := d.sql.Query(`SELECT device,json_extract(payload,'$.peer'),SUM(json_extract(payload,'$.bytes'))
 FROM dashboard_activity WHERE type='peer' GROUP BY device,json_extract(payload,'$.peer') ORDER BY device,2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PeerTransfer{}
	for rows.Next() {
		var p PeerTransfer
		if err := rows.Scan(&p.Device, &p.Peer, &p.Bytes); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
