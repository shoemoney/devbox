package main

import (
	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/identity"
	"github.com/shoemoney/devbox/internal/peer"
	"github.com/shoemoney/devbox/internal/transport"
)

// enableLANChunks also covers the initial mount, so an opted-in clone can use
// an already-running LAN daemon. Negotiation failures keep normal hub syncing.
func enableLANChunks(dir string, cfg config.Daemon, c *transport.Client, share string) func() {
	noop := func() {}
	settings, err := config.LoadSettings(dir)
	if err != nil || !settings.LAN.Enabled {
		return noop
	}
	id, err := identity.Load(dir)
	if err != nil {
		return noop
	}
	m, err := peer.New(c, cfg.Hub, id, []string{share}, dir)
	if err != nil {
		return noop
	}
	c.SetChunkPeer(m, share)
	return func() { m.Flush(share); m.Close() }
}
