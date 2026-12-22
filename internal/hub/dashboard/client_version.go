package dashboard

import (
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/upgrade"
)

// clientBuild is the version part of a /api/clients entry. The strings are ""
// for a box that has not reported one (clients up to 2.6.3).
type clientBuild struct {
	ClientVersion string `json:"client_version"`
	ClientOS      string `json:"client_os"`
	ClientArch    string `json:"client_arch"`
	// UpdateAvailable: the box runs a release older than this hub.
	UpdateAvailable bool `json:"update_available"`
}

func (d *Dashboard) build(dv meta.DeviceRow) clientBuild {
	return clientBuild{dv.ClientVersion, dv.ClientOS, dv.ClientArch, !dv.Revoked && upgrade.Outdated(dv.ClientVersion, d.version)}
}
