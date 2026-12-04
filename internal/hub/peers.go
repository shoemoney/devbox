package hub

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func (s *Server) handlePeers(w http.ResponseWriter, r *http.Request, device string) {
	expires := time.Now().Unix() + proto.PeerRosterSeconds
	share := r.URL.Query().Get("share")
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
	writeJSON(w, 200, proto.PeerRoster{Snapshot: head, Expires: expires, Devices: peers})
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
	for _, p := range report.Peers {
		if !known[p.Peer] || p.Peer == device || p.Bytes <= 0 || p.Bytes > 1<<40 {
			writeErr(w, 400, "invalid peer byte report")
			return
		}
	}
	for _, p := range report.Peers {
		payload, _ := json.Marshal(p)
		if _, err := s.db.AddActivity(meta.Activity{TS: time.Now().UnixMilli(), Device: device, Share: report.Share, Type: "peer", Payload: payload}); err != nil {
			writeErr(w, 500, "report unavailable")
			return
		}
		s.dash.Emit(dashboard.Event{Type: "peer", Device: device, Peer: p.Peer, Share: report.Share, Bytes: p.Bytes})
	}
	w.WriteHeader(http.StatusNoContent)
}
