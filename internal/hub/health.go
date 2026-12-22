package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/shoemoney/devbox/internal/alert"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

// HealthSink receives daemon health reports; alert.Alerter is the implementation.
type HealthSink interface {
	// Report is false when the report came too soon after the last one and was
	// held, to be applied shortly.
	Report(device string, r proto.HealthReport) bool
	ActiveCount() int
}

// SetHealthSink must be called before serving requests.
func (s *Server) SetHealthSink(h HealthSink) *Server { s.health = h; return s }

// StreamingDevices lists the devices with at least one live event stream.
func (s *Server) StreamingDevices() []string {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	out := []string{}
	for id, streams := range s.streams {
		if len(streams) > 0 {
			out = append(out, id)
		}
	}
	return out
}

func (s *Server) healthRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+proto.PathHealth, s.auth(s.handleHealth))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request, deviceID string) {
	if revoked, err := s.db.Revoked(deviceID); err != nil || revoked {
		writeErr(w, http.StatusUnauthorized, "device revoked")
		return
	}
	var rep proto.HealthReport
	r.Body = http.MaxBytesReader(w, r.Body, proto.MaxHealthBytes) // also bounds the drain below
	if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "health report too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "invalid health report")
		return
	}
	_, _ = io.Copy(io.Discard, r.Body)
	if len(rep.Mounts) > proto.MaxHealthMounts {
		writeErr(w, http.StatusBadRequest, "too many mounts")
		return
	}
	for i := range rep.Mounts {
		m := &rep.Mounts[i]
		m.Share, m.Subpath = alert.Clean(m.Share, 128), alert.Clean(m.Subpath, 256)
		m.Error = alert.Clean(alert.Scrub(m.Error), proto.MaxHealthError)
	}
	if err := s.dropUnreadableMounts(deviceID, &rep); err != nil {
		writeErr(w, http.StatusInternalServerError, "could not check access")
		return
	}
	if s.health != nil && !s.health.Report(deviceID, rep) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// dropUnreadableMounts keeps a box from raising alerts about a share that does
// not exist, was deleted or is not its to read: the same rules as reading one.
func (s *Server) dropUnreadableMounts(deviceID string, rep *proto.HealthReport) error {
	names, err := s.db.ShareNames()
	if err != nil {
		return err
	}
	kept := rep.Mounts[:0]
	for _, m := range rep.Mounts {
		if !slices.Contains(names, m.Share) {
			continue
		}
		deleted, err := s.db.ShareDeleted(m.Share)
		if err != nil {
			return err
		}
		ok, err := s.db.DeviceMayRead(deviceID, m.Share)
		if err != nil {
			return err
		}
		if ok && !deleted {
			kept = append(kept, m)
		}
	}
	rep.Mounts = kept
	return nil
}

// AlertSubpath returns sub if it is a clean relative path found in the share's
// current head, scrubbed, and "" otherwise.
func (s *Server) AlertSubpath(share, sub string) string {
	sub = strings.TrimSuffix(sub, "/")
	if sub == "" || sub == "." || path.IsAbs(sub) || path.Clean(sub) != sub || sub == ".." || strings.HasPrefix(sub, "../") {
		return ""
	}
	head, ok, err := s.db.ShareHead(share)
	if err != nil || !ok {
		return ""
	}
	s.headMu.Lock()
	defer s.headMu.Unlock()
	if s.headID != head { // one head is kept: incidents tend to open together
		b, err := s.store.Get(head)
		if err != nil {
			return ""
		}
		m, err := manifest.Unmarshal(b)
		if err != nil {
			return ""
		}
		s.headID, s.headFiles = head, m.Entries
	}
	for _, e := range s.headFiles {
		if e.Path == sub || strings.HasPrefix(e.Path, sub+"/") {
			return alert.Scrub(sub)
		}
	}
	return ""
}

func (s *Server) writeAlertMetrics(w io.Writer) {
	active := 0
	if s.health != nil {
		active = s.health.ActiveCount()
	}
	for _, g := range []struct {
		name, help string
		val        int
	}{
		{"devbox_alerts_active", "Current unmuted alert incidents.", active},
		{"devbox_devices_connected", "Devices with a live event stream.", len(s.StreamingDevices())},
	} {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n%s %d\n", g.name, g.help, g.name, g.name, g.val)
	}
}
