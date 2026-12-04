package peer

import (
	"bytes"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/identity"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

type testHub struct {
	mu  sync.Mutex
	r   proto.PeerRoster
	err error
}

func (h *testHub) PeerRoster(string) (proto.PeerRoster, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.r, h.err
}
func (h *testHub) ReportPeers(proto.PeerReport) error { return nil }
func makeIdentity(t *testing.T) identity.Identity {
	t.Helper()
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func setup(t *testing.T) (*Manager, *Manager, *testHub) {
	t.Helper()
	a, b := makeIdentity(t), makeIdentity(t)
	h := &testHub{r: proto.PeerRoster{DiscoveryKey: bytes.Repeat([]byte{42}, 32), Snapshot: chunk.Hash([]byte("accepted manifest")), Expires: time.Now().Unix() + 30, Devices: []proto.PeerDevice{{ID: a.Fingerprint(), Pubkey: a.Pub}, {ID: b.Fingerprint(), Pubkey: b.Pub}}}}
	start := func(id identity.Identity) *Manager {
		m, err := New(h, "test-hub", id, []string{"share"}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(m.Close)
		return m
	}
	ma, mb := start(a), start(b)
	addr := ma.listener.Addr().(*net.TCPAddr)
	mb.discover(ma.announcement(), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: addr.Port})
	return ma, mb, h
}
func TestDiscovery(t *testing.T) {
	a, b, _ := setup(t)
	packet := a.announcement()
	if len(packet) != 38 || bytes.Contains(packet, []byte("share")) {
		t.Fatalf("unsafe announcement: %q", packet)
	}
	for _, input := range [][]byte{nil, packet[:37], append(packet, 0), bytes.Repeat([]byte{1}, 38)} {
		if b.discover(input, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}) {
			t.Fatal("accepted invalid announcement")
		}
	}
	// Actual multicast, not merely parsing: no injection into A's peer map.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		a.mu.Lock()
		_, ok := a.endpoints[b.id.Fingerprint()]
		a.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("real multicast discovery failed")
}
func TestAuthorizationAndExpiryOnReusedConnection(t *testing.T) {
	a, b, h := setup(t)
	data := []byte("known content")
	hash := chunk.Hash(data)
	a.Seed("share", chunk.Hash([]byte("accepted manifest")), hash, data)
	if got, err := b.GetChunk("share", hash); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("authorized transfer: %q %v", got, err)
	}
	// Expire the cached roster and make the hub unavailable. Existing TLS
	// sessions cannot extend authorization, including after hub revocation.
	a.shares["share"].mu.Lock()
	a.shares["share"].value.Expires = 0
	a.shares["share"].mu.Unlock()
	h.mu.Lock()
	h.err = fmt.Errorf("hub offline")
	h.mu.Unlock()
	if _, err := b.GetChunk("share", hash); err == nil {
		t.Fatal("served with expired roster")
	}
	// Refresh from a roster excluding B (device revocation/member removal).
	h.mu.Lock()
	h.err = nil
	h.r.Devices = h.r.Devices[:1]
	h.mu.Unlock()
	a.shares["share"].mu.Lock()
	a.shares["share"].retry = time.Time{}
	a.shares["share"].mu.Unlock()
	b.mu.Lock()
	e := b.endpoints[a.id.Fingerprint()]
	e.banned = time.Time{}
	b.endpoints[a.id.Fingerprint()] = e
	b.mu.Unlock()
	if _, err := b.GetChunk("share", hash); err == nil {
		t.Fatal("served revoked member")
	}
}
func TestNonMemberCannotReadChunkOrManifest(t *testing.T) {
	a, _, _ := setup(t)
	outsider := makeIdentity(t)
	cert, err := certificate(outsider)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}}}, Timeout: time.Second}
	defer c.CloseIdleConnections()
	data := []byte("private")
	hash := chunk.Hash(data)
	a.Seed("share", chunk.Hash([]byte("accepted manifest")), hash, data)
	addr := fmt.Sprintf("https://127.0.0.1:%d", a.listener.Addr().(*net.TCPAddr).Port)
	resp, err := c.Get(addr + "/" + hash + "?share=share")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("non-member: %d", resp.StatusCode)
	}
	// Even a valid device cannot request paths, manifests, or another share's CAS.
	for _, path := range []string{"/../../etc/passwd", "/manifest", "/" + hash + "?share=other"} {
		resp, err := c.Get(addr + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode == 200 {
			t.Fatalf("served %s", path)
		}
	}
}
func TestHashMismatchAndDeadPeerFallback(t *testing.T) {
	for _, bad := range []string{"corrupt", "dead", "slow"} {
		t.Run(bad, func(t *testing.T) {
			a, b, _ := setup(t)
			data := []byte("good content")
			hash := chunk.Hash(data)
			a.Seed("share", chunk.Hash([]byte("accepted manifest")), hash, data)
			if bad == "corrupt" {
				if err := os.WriteFile(a.cachePath("share", hash), []byte("corrupt"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if bad == "dead" {
				a.Close()
			}
			if bad == "slow" {
				// Occupied server slots reject immediately; a real delayed response is
				// tested with the same pinned certificate and a sleeping handler.
				cert, _ := certificate(a.id)
				l, err := tls.Listen("tcp4", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert})
				if err != nil {
					t.Fatal(err)
				}
				s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-r.Context().Done():
					case <-time.After(time.Second):
					}
				})}
				go s.Serve(l)
				defer s.Close()
				b.mu.Lock()
				e := b.endpoints[a.id.Fingerprint()]
				e.addr = l.Addr().String()
				b.endpoints[a.id.Fingerprint()] = e
				b.mu.Unlock()
			}
			// The hub serves the correct bytes; transport must reach it after refusal.
			hubCalls := 0
			hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hubCalls++; w.Write(data) })}
			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go hs.Serve(l)
			defer hs.Close()
			c := transport.New("http://" + l.Addr().String())
			c.SetChunkPeer(b, "share")
			start := time.Now()
			got, err := c.GetChunk(hash)
			if err != nil || !bytes.Equal(got, data) || hubCalls != 1 {
				t.Fatalf("fallback: %q %v hub=%d", got, err, hubCalls)
			}
			if time.Since(start) > 900*time.Millisecond {
				t.Fatal("peer failure delayed hub fallback")
			}
			b.mu.Lock()
			e := b.endpoints[a.id.Fingerprint()]
			b.mu.Unlock()
			if bad != "dead" && !time.Now().Before(e.banned) {
				t.Fatal("bad peer not quarantined")
			}
		})
	}
}
func TestOldHubOpensNoLANResources(t *testing.T) {
	h := &testHub{err: fmt.Errorf("404 old hub")}
	dir := t.TempDir()
	if m, err := New(h, "old-hub", makeIdentity(t), []string{"share"}, dir); err == nil || m != nil {
		t.Fatal("old hub enabled LAN")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("old hub allocated cache: %v %v", files, err)
	}
}
func TestSeedRejectsOversizeOrWrongHash(t *testing.T) {
	a, _, _ := setup(t)
	a.Seed("share", chunk.Hash([]byte("accepted manifest")), chunk.Hash([]byte("good")), []byte("wrong"))
	b := make([]byte, chunk.MaxSize+1)
	a.Seed("share", chunk.Hash([]byte("accepted manifest")), chunk.Hash(b), b)
	files, _ := os.ReadDir(a.cache)
	if len(files) != 0 {
		t.Fatal("cached invalid chunk")
	}
}

func TestCachedChunkMustBelongToHubConfirmedSnapshot(t *testing.T) {
	a, b, h := setup(t)
	data := []byte("old snapshot content")
	hash := chunk.Hash(data)
	a.Seed("share", chunk.Hash([]byte("accepted manifest")), hash, data)
	if _, err := b.GetChunk("share", hash); err != nil {
		t.Fatal(err)
	}
	// Hub advances to a snapshot that does not reference the old chunk. The
	// local CAS still has those bytes but it is no longer a serving authority.
	next := chunk.Hash([]byte("next manifest"))
	h.mu.Lock()
	h.r.Snapshot = next
	h.mu.Unlock()
	a.shares["share"].mu.Lock()
	a.shares["share"].value.Expires = 0
	a.shares["share"].mu.Unlock()
	if _, err := b.GetChunk("share", hash); err == nil {
		t.Fatal("served stale chunk without hub-confirmed snapshot binding")
	}
}
