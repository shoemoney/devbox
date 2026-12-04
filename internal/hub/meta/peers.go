package meta

import (
	"encoding/json"
	"errors"
	"github.com/shoemoney/devbox/pkg/proto"
	"time"
)

// ReadPeers bounds the roster and returns only live device keys entitled to read
// this existing share. Legacy shares preserve their implicit-owner semantics.
func (d *DB) ReadPeers(share string) ([]proto.PeerDevice, error) {
	rows, err := d.sql.Query(`SELECT d.id,d.pubkey FROM devices d JOIN shares s ON s.name=?
 WHERE d.revoked=0 AND (s.acl_mode!='explicit' OR EXISTS
 (SELECT 1 FROM members m WHERE m.share=s.name AND m.principal_id=d.principal_id AND m.role>=?))
 AND (NOT EXISTS(SELECT 1 FROM assignments x WHERE x.share=s.name)
  OR EXISTS(SELECT 1 FROM assignments x WHERE x.share=s.name AND x.device=d.id AND x.desired='present'))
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

// Reports are bounded telemetry, not measured bandwidth. The limits allow a
// 1 GiB/minute link per tuple and 60 report requests/minute per device.
const MaxPeerMinuteBytes int64 = 1 << 30

var ErrPeerReportRate = errors.New("peer report rate exceeded")

// RecordPeerReport aggregates and prunes independently of dashboard lifetime.
// A transaction also serializes the rate check against concurrent requests.
func (d *DB) RecordPeerReport(device string, report proto.PeerReport, now time.Time) error {
	tx, err := d.sql.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS peer_report_rate (device TEXT PRIMARY KEY, minute INTEGER NOT NULL, requests INTEGER NOT NULL)`); err != nil {
		return err
	}
	minute := now.Unix() / 60
	if _, err = tx.Exec(`DELETE FROM peer_report_rate WHERE minute<?`, minute-1); err != nil {
		return err
	}
	if _, err = tx.Exec(`INSERT INTO peer_report_rate VALUES(?,?,1) ON CONFLICT(device) DO UPDATE SET minute=excluded.minute,requests=CASE WHEN minute=excluded.minute THEN requests+1 ELSE 1 END`, device, minute); err != nil {
		return err
	}
	var count int
	if err = tx.QueryRow(`SELECT requests FROM peer_report_rate WHERE device=?`, device).Scan(&count); err != nil {
		return err
	}
	if count > 60 {
		return ErrPeerReportRate
	}
	for _, p := range report.Peers {
		payload, _ := json.Marshal(p)
		// UPDATE first keeps compatibility with the dashboard activity schema.
		res, err := tx.Exec(`UPDATE dashboard_activity SET payload=json_set(payload,'$.bytes',min(?,json_extract(payload,'$.bytes')+?)) WHERE type='peer' AND device=? AND share=? AND ts=? AND json_extract(payload,'$.peer')=?`, MaxPeerMinuteBytes, p.Bytes, device, report.Share, minute*60000, p.Peer)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			if _, err = tx.Exec(`INSERT INTO dashboard_activity(ts,device,share,type,payload) VALUES(?,?,?,'peer',?)`, minute*60000, device, report.Share, string(payload)); err != nil {
				return err
			}
		}
	}
	if _, err = tx.Exec(`DELETE FROM dashboard_activity WHERE type='peer' AND (ts<? OR id IN (SELECT id FROM dashboard_activity WHERE type='peer' ORDER BY id DESC LIMIT -1 OFFSET 10000))`, now.Add(-24*time.Hour).UnixMilli()); err != nil {
		return err
	}
	return tx.Commit()
}
