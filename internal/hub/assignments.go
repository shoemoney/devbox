package hub

import (
	"net/http"

	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func (s *Server) handleAssignments(w http.ResponseWriter, r *http.Request, device string) {
	a, e := s.db.Assignments(device)
	if e != nil {
		writeErr(w, 500, "Could not read assignments")
		return
	}
	writeJSON(w, 200, a)
}
func (s *Server) handleAssignmentStatus(w http.ResponseWriter, r *http.Request, device string) {
	var a proto.AssignmentStatus
	if !decode(w, r, &a) {
		return
	}
	if len(a.Error) > 2048 || len(a.Path) > 4096 || (a.Mode != "rw" && a.Mode != "ro") || (a.State != "syncing" && a.State != "error" && a.State != "removed" && a.State != "manual") {
		writeErr(w, 400, "Invalid assignment status")
		return
	}
	if e := ValidateShareName(a.Share, nil); e != nil {
		writeErr(w, 400, "Invalid share")
		return
	}
	if !a.Managed {
		// A manual mount report is only stored for a box that can reach the share.
		role, _, _, e := s.db.EffectiveMember(device, a.Share)
		may, e2 := s.db.DeviceMayRead(device, a.Share)
		heads, e3 := s.db.ShareNames()
		known := false
		for _, n := range heads {
			known = known || n == a.Share
		}
		if e != nil || e2 != nil || e3 != nil {
			writeErr(w, 500, "Could not save status")
			return
		}
		if !known || !may || role < meta.RoleViewer {
			writeErr(w, 403, errNotAssigned)
			return
		}
	}
	ok, changed, e := s.db.ReportAssignmentChanged(device, a)
	if e != nil {
		writeErr(w, 500, "Could not save status")
		return
	}
	if changed && s.dash != nil {
		name := ""
		devs, _ := s.db.Devices()
		for _, d := range devs {
			if d.ID == device {
				name = d.Name
				break
			}
		}
		s.dash.Emit(dashboard.Event{Type: "assignment", Device: device, DeviceName: name, Share: a.Share, State: a.State, Error: a.Error})
	}
	writeJSON(w, 200, map[string]bool{"ok": ok})
}
