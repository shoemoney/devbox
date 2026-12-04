package transport

import (
	"context"
	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/pkg/proto"
	"net/http"
	"net/url"
	"time"
)

// ChunkPeer is optional. Manifests always use GetBlob, never this transport.
type ChunkPeer interface {
	GetChunk(share, hash string) ([]byte, error)
	Seed(share, snapshot, hash string, data []byte)
	Flush(share string)
}

// SetChunkPeer is called before a mount's sync worker starts.
func (c *Client) SetChunkPeer(p ChunkPeer, share string) { c.peer = p; c.peerShare = share }
func (c *Client) GetChunk(hash string) ([]byte, error) {
	if c.peer != nil {
		if b, err := c.peer.GetChunk(c.peerShare, hash); err == nil && len(b) <= chunk.MaxSize && chunk.Hash(b) == hash {
			return b, nil
		}
	}
	return c.GetBlob(hash)
}
func (c *Client) SeedChunk(share, snapshot, hash string, data []byte) {
	if c.peer != nil {
		c.peer.Seed(share, snapshot, hash, data)
	}
}
func (c *Client) FlushPeerBytes(share string) {
	if c.peer != nil {
		c.peer.Flush(share)
	}
}

// PeerRoster and ReportPeers use a short, cancellable control request deadline.
func (c *Client) PeerRoster(share string) (proto.PeerRoster, error) {
	var out proto.PeerRoster
	err := c.peerControl(http.MethodGet, proto.PathPeers+"?share="+url.QueryEscape(share), nil, &out)
	return out, err
}
func (c *Client) ReportPeers(report proto.PeerReport) error {
	return c.peerControl(http.MethodPost, proto.PathPeerReport, report, nil)
}
func (c *Client) peerControl(method, path string, body, out any) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return c.doContext(ctx, method, path, true, body, out)
}
