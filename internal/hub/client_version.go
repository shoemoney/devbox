package hub

import (
	"net/http"
	"regexp"

	"github.com/shoemoney/devbox/pkg/proto"
)

// The header is device-controlled and reaches terminals and the dashboard.
var clientHeaderRE = regexp.MustCompile(`^([0-9A-Za-z][0-9A-Za-z.+_-]{0,39}) ([a-z0-9]{1,16})/([a-z0-9]{1,16})$`)

func parseClientHeader(h string) (version, os, arch string) {
	m := clientHeaderRE.FindStringSubmatch(h)
	if m == nil {
		return "", "", ""
	}
	return m[1], m[2], m[3]
}

// recordClient stores what a box says it runs. A missing header clears the
// record, so a box rolled back to an older client is not shown as current.
// Best effort: it never fails the request.
func (s *Server) recordClient(device string, r *http.Request) {
	version, os, arch := parseClientHeader(r.Header.Get(proto.ClientHeader))
	_ = s.db.SetDeviceClient(device, version, os, arch)
}
