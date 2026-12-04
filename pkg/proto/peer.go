package proto

const (
	PathPeers         = "/v1/peers"       // GET ?share=: short-lived hub-authenticated LAN membership roster
	PathPeerReport    = "/v1/peer-report" // POST: batched, device-reported LAN download bytes
	PeerRosterSeconds = 30
)

type PeerDevice struct {
	ID     string `json:"id"`
	Pubkey []byte `json:"pubkey"`
}

// PeerRoster is obtained directly from the authenticated hub, never from a peer.
// Its absolute expiry is checked on EVERY request, including reused TLS sessions.
type PeerRoster struct {
	Snapshot     string       `json:"snapshot"`      // current hub-authoritative manifest; peers only seed this snapshot
	TTL          int64        `json:"ttl,omitempty"` // relative lifetime; clients use their own clock
	DiscoveryKey []byte       `json:"discovery_key,omitempty"`
	Expires      int64        `json:"expires"`
	Devices      []PeerDevice `json:"devices"`
}
type PeerBytes struct {
	Peer  string `json:"peer"`
	Bytes int64  `json:"bytes"`
}
type PeerReport struct {
	Share string      `json:"share"`
	Peers []PeerBytes `json:"peers"`
}
