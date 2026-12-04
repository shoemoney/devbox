package hub

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"net/http"
	"time"

	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func (s *Server) handlePeers(w http.ResponseWriter, r *http.Request, device string) {
	expires := time.Now().Unix() + proto.PeerRosterSeconds
	share := r.URL.Query().Get("share")
	if !s.mayRead(w, device, share) {
		return
	}
	role, _, _, err := s.db.EffectiveMember(device, share)
	if err != nil {
		writeErr(w, 500, "membership unavailable")
		return
	}
	if role < meta.RoleViewer {
		writeErr(w, 403, "share read access required")
		return
	}
	peers, err := s.db.ReadPeers(share)
	if err != nil {
		writeErr(w, 500, "membership unavailable")
		return
	}
	if len(peers) == 0 {
		writeErr(w, 404, "no such share")
		return
	}
	if len(peers) > 512 {
		writeErr(w, 503, "LAN roster capacity exceeded; use hub")
		return
	}
	head, _, err := s.db.ShareHead(share)
	if err != nil {
		writeErr(w, 500, "head unavailable")
		return
	}
	mac := hmac.New(sha256.New, s.peerDiscoveryKey[:])
	mac.Write([]byte(share))
	writeJSON(w, 200, proto.PeerRoster{Snapshot: head, TTL: proto.PeerRosterSeconds, DiscoveryKey: mac.Sum(nil), Expires: expires, Devices: peers})
}

func (s *Server) handlePeerReport(w http.ResponseWriter, r *http.Request, device string) {
	var report proto.PeerReport
	if !decode(w, r, &report) {
		return
	}
	if len(report.Peers) > 64 {
		writeErr(w, 400, "too many peers")
		return
	}
	if !s.mayRead(w, device, report.Share) {
		return
	}
	role, _, _, err := s.db.EffectiveMember(device, report.Share)
	if err != nil || role < meta.RoleViewer {
		writeErr(w, 403, "share read access required")
		return
	}
	allowed, err := s.db.ReadPeers(report.Share)
	if err != nil {
		writeErr(w, 500, "membership unavailable")
		return
	}
	known := map[string]bool{}
	for _, p := range allowed {
		known[p.ID] = true
	}
	if !known[device] {
		writeErr(w, 403, "share read access required")
		return
	}
	var total int64
	seen := map[string]bool{}
	for _, p := range report.Peers {
		total += p.Bytes
		if seen[p.Peer] || !known[p.Peer] || p.Peer == device || p.Bytes <= 0 || p.Bytes > meta.MaxPeerMinuteBytes || total > meta.MaxPeerMinuteBytes {
			writeErr(w, 400, "invalid peer byte report")
			return
		}
		seen[p.Peer] = true
	}
	if err := s.db.RecordPeerReport(device, report, time.Now()); err != nil {
		if errors.Is(err, meta.ErrPeerReportRate) {
			writeErr(w, 429, "peer report rate exceeded")
			return
		}
		writeErr(w, 500, "report unavailable")
		return
	}
	for _, p := range report.Peers {
		s.dash.Emit(dashboard.Event{Type: "peer", Device: device, Peer: p.Peer, Share: report.Share, Bytes: p.Bytes})
	}
	w.WriteHeader(http.StatusNoContent)
}
