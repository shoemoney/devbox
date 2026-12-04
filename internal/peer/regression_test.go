package peer

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestMissingChunkDoesNotBanPreparingPeer(t *testing.T) {
	a, b, _ := setup(t)
	data := []byte("prepared after the pull starts")
	hash := chunk.Hash(data)
	if _, err := b.GetChunk("share", hash); err == nil {
		t.Fatal("missing chunk served")
	}
	b.mu.Lock()
	banned := b.endpoints[a.id.Fingerprint()].banned
	b.mu.Unlock()
	if time.Now().Before(banned) {
		t.Fatal("honest preparing peer was quarantined")
	}
	a.Seed("share", chunk.Hash([]byte("accepted manifest")), hash, data)
	if got, err := b.GetChunk("share", hash); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("peer could not recover immediately: %v", err)
	}
}

func TestRelativeRosterTTLAndStartupRetry(t *testing.T) {
	for _, skew := range []int64{-5, 5} {
		t.Run(fmt.Sprint(skew), func(t *testing.T) {
			id := makeIdentity(t)
			// JSON also proves an older client ignores TTL and rejects positive skew.
			raw := fmt.Sprintf(`{"ttl":30,"expires":%d,"devices":[]}`, time.Now().Unix()+30+skew)
			var r proto.PeerRoster
			if err := json.Unmarshal([]byte(raw), &r); err != nil {
				t.Fatal(err)
			}
			r.Devices = []proto.PeerDevice{{ID: id.Fingerprint(), Pubkey: id.Pub}}
			h := &testHub{r: r}
			m, err := New(h, "hub", id, []string{"share"}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer m.Close()
			got, err := m.roster("share")
			if err != nil || got.Expires < time.Now().Unix()+28 || got.Expires > time.Now().Unix()+30 {
				t.Fatalf("local expiry: %+v %v", got, err)
			}
		})
	}
	id := makeIdentity(t)
	h := &testHub{err: fmt.Errorf("temporary hub outage")}
	m, err := New(h, "hub", id, []string{"retry"}, t.TempDir())
	if err != nil {
		t.Fatal("startup failure was permanent:", err)
	}
	defer m.Close()
	h.mu.Lock()
	h.err = nil
	h.r = proto.PeerRoster{Expires: time.Now().Unix() + 30, Devices: []proto.PeerDevice{{ID: id.Fingerprint(), Pubkey: id.Pub}}}
	h.mu.Unlock()
	m.shares["retry"].mu.Lock()
	m.shares["retry"].retry = time.Time{}
	m.shares["retry"].mu.Unlock()
	if _, err := m.roster("retry"); err != nil {
		t.Fatal("share not retried:", err)
	}
}

func TestSnapshotCacheReclaimsBytesAndFiles(t *testing.T) {
	a, _, _ := setup(t)
	data := make([]byte, chunk.MaxSize)
	// More than the lifetime 256 MiB limit, but only one current 32 MiB snapshot.
	for snapshot := 0; snapshot < 9; snapshot++ {
		head := chunk.Hash([]byte(fmt.Sprint(snapshot)))
		for i := 0; i < 512; i++ {
			copy(data, fmt.Sprintf("snapshot=%d chunk=%d ", snapshot, i))
			a.Seed("share", head, chunk.Hash(data), data)
		}
		files, err := os.ReadDir(a.cache)
		if err != nil {
			t.Fatal(err)
		}
		a.cacheMu.Lock()
		n, size := a.cacheFiles, a.cacheBytes
		a.cacheMu.Unlock()
		if len(files) != 512 || n != 512 || size != 32<<20 {
			t.Fatalf("snapshot %d files=%d counters=%d/%d", snapshot, len(files), n, size)
		}
	}
}

func TestCrashCacheRemovedAtStartup(t *testing.T) {
	id := makeIdentity(t)
	dir := t.TempDir()
	stale := filepath.Join(dir, "lan-chunks-crashed")
	if err := os.Mkdir(stale, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "old"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &testHub{r: proto.PeerRoster{Expires: time.Now().Unix() + 30, Devices: []proto.PeerDevice{{ID: id.Fingerprint(), Pubkey: id.Pub}}}}
	m, err := New(h, "hub", id, []string{"share"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("crash cache retained: %v", err)
	}
}

func TestUnknownCallerCannotProbeShareMembership(t *testing.T) {
	a, _, _ := setup(t)
	cert, _ := certificate(makeIdentity(t))
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}}}}
	defer client.CloseIdleConnections()
	base := fmt.Sprintf("https://127.0.0.1:%d/%s?share=", a.listener.Addr().(*net.TCPAddr).Port, chunk.Hash([]byte("x")))
	var previous []byte
	for _, share := range []string{"share", "unknown"} {
		resp, err := client.Get(base + share)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 403 {
			t.Fatal(resp.StatusCode)
		}
		if previous != nil && !bytes.Equal(previous, body) {
			t.Fatalf("membership probe: %q != %q", previous, body)
		}
		previous = body
	}
}

func TestDiscoveryTokensRotateAndHideIdentifiers(t *testing.T) {
	a, b, _ := setup(t)
	packet := a.announcement()
	if bytes.Contains(packet, []byte(a.id.Fingerprint())) {
		t.Fatal("stable identifier exposed")
	}
	key := bytes.Repeat([]byte{42}, 32)
	if bytes.Equal(discoveryToken(key, 1, a.id.Fingerprint()), discoveryToken(key, 2, a.id.Fingerprint())) {
		t.Fatal("tokens did not rotate")
	}
	// Spoofing a known identity's connection hint cannot quarantine that identity.
	b.mu.Lock()
	e := b.endpoints[a.id.Fingerprint()]
	e.addr = "127.0.0.1:1"
	b.endpoints[a.id.Fingerprint()] = e
	b.mu.Unlock()
	_, _ = b.GetChunk("share", chunk.Hash([]byte("x")))
	b.mu.Lock()
	banned := b.endpoints[a.id.Fingerprint()].banned
	b.mu.Unlock()
	if time.Now().Before(banned) {
		t.Fatal("spoofed hint quarantined honest device")
	}
}

func TestPerIdentityConnectionCap(t *testing.T) {
	a, b, _ := setup(t)
	cert, _ := certificate(b.id)
	base := fmt.Sprintf("https://127.0.0.1:%d/%s?share=share", a.listener.Addr().(*net.TCPAddr).Port, chunk.Hash([]byte("missing")))
	clients := []*http.Client{}
	defer func() {
		for _, c := range clients {
			c.CloseIdleConnections()
		}
	}()
	for i := 0; i < 9; i++ {
		c := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true, Certificates: []tls.Certificate{cert}}}}
		clients = append(clients, c)
		resp, err := c.Get(base)
		if resp != nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
		}
		if i < 8 && err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		if i == 8 && err == nil {
			t.Fatal("ninth connection for identity accepted")
		}
	}
}
