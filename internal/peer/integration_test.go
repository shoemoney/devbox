package peer_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/identity"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/peer"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
	"github.com/shoemoney/devbox/pkg/proto"
)

type countedWriter struct {
	http.ResponseWriter
	bytes *atomic.Int64
}

func (w countedWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytes.Add(int64(n))
	return n, err
}

// TestLANEndToEnd uses real TCP hub and TLS peers with separate trees and
// identities. DEVBOX_LAN_BENCH=1 increases the tree and prints paired timings,
// once on loopback and once with an explicitly simulated 4ms cloud GET delay.
func TestLANEndToEnd(t *testing.T) {
	sizes := 8
	delays := []time.Duration{0}
	if os.Getenv("DEVBOX_LAN_BENCH") == "1" {
		sizes = 32
		delays = append(delays, 4*time.Millisecond)
	}
	for _, delay := range delays {
		t.Run(fmt.Sprintf("hub-delay-%s", delay), func(t *testing.T) {
			db, err := meta.Open(filepath.Join(t.TempDir(), "hub.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			store, err := blobstore.NewDisk(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			var egress atomic.Int64
			handler := hub.NewServer(db, store).Handler()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && len(r.URL.Path) > 9 && r.URL.Path[:9] == "/v1/blob/" {
					if delay > 0 {
						time.Sleep(delay)
					}
					handler.ServeHTTP(countedWriter{w, &egress}, r)
					return
				}
				handler.ServeHTTP(w, r)
			}))
			defer srv.Close()
			join := func(name string) (*transport.Client, identity.Identity, string) {
				t.Helper()
				id, err := identity.Generate()
				if err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				if err := id.Save(dir); err != nil {
					t.Fatal(err)
				}
				if err := db.CreateToken(hub.HashToken(name), time.Now().Unix()+3600); err != nil {
					t.Fatal(err)
				}
				c := transport.New(srv.URL)
				if _, err := c.Join(name, name, id.Pub, id.Priv); err != nil {
					t.Fatal(err)
				}
				return c, id, dir
			}
			ca, ia, da := join("a")
			cb, ib, dbdir := join("b")
			if err := ca.Publish("demo"); err != nil {
				t.Fatal(err)
			}
			ma, err := peer.New(ca, srv.URL, ia, []string{"demo"}, da)
			if err != nil {
				t.Fatal(err)
			}
			defer ma.Close()
			ca.SetChunkPeer(ma, "demo")
			mb, err := peer.New(cb, srv.URL, ib, []string{"demo"}, dbdir)
			if err != nil {
				t.Fatal(err)
			}
			defer mb.Close()
			cb.SetChunkPeer(mb, "demo")
			rootA := t.TempDir()
			data := make([]byte, 1<<20)
			rng := rand.New(rand.NewSource(4231))
			for i := 0; i < sizes; i++ {
				rng.Read(data)
				if err := os.WriteFile(filepath.Join(rootA, fmt.Sprintf("part-%02d.bin", i)), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(rootA, ".env"), []byte("secret must stay local"), 0600); err != nil {
				t.Fatal(err)
			}
			guard, _ := secret.New(nil)
			pushed, err := syncer.Push(ca, rootA, "demo", "", nil, guard, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(pushed.Blocked) != 1 {
				t.Fatal("secret was not blocked")
			}
			mf, _, err := manifest.Build(rootA, nil, guard)
			if err != nil {
				t.Fatal(err)
			}
			first := mf.Entries[0].Chunks[0]
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err := mb.GetChunk("demo", first); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("real multicast peers did not discover each other")
				}
				time.Sleep(10 * time.Millisecond)
			}
			mb.Flush("demo")
			totals := func() int64 {
				t.Helper()
				rows, err := db.PeerTransfers()
				if err != nil {
					t.Fatal(err)
				}
				var n int64
				for _, r := range rows {
					n += r.Bytes
				}
				return n
			}
			type measurement struct {
				duration  time.Duration
				hub, peer int64
			}
			pull := func(c *transport.Client) measurement {
				t.Helper()
				rootB := t.TempDir()
				before, peerBefore := egress.Load(), totals()
				start := time.Now()
				result, err := syncer.Pull(c, rootB, "demo", "", "", "b", time.Now().Unix(), nil, guard, nil)
				elapsed := time.Since(start)
				if err != nil {
					t.Fatal(err)
				}
				if len(result.Written) != sizes {
					t.Fatalf("written=%d", len(result.Written))
				}
				for _, e := range mf.Entries {
					a, _ := os.ReadFile(filepath.Join(rootA, e.Path))
					b, err := os.ReadFile(filepath.Join(rootB, e.Path))
					if err != nil || !bytes.Equal(a, b) {
						t.Fatalf("tree mismatch: %s %v", e.Path, err)
					}
				}
				if _, err := os.Stat(filepath.Join(rootB, ".env")); !os.IsNotExist(err) {
					t.Fatal("secret escaped")
				}
				return measurement{elapsed, egress.Load() - before, totals() - peerBefore}
			}
			oldClient := transport.New(srv.URL)
			oldClient.SetBearer(cb.Bearer())
			off := pull(oldClient)
			on := pull(cb)
			if on.peer < int64(sizes)*(1<<20)*95/100 {
				t.Fatalf("less than 95%% peer bytes: %+v", on)
			}
			ma.Close()
			gone := pull(cb)
			if gone.peer != 0 {
				t.Fatalf("dead peer served bytes: %+v", gone)
			}
			t.Logf("tree=%d bytes; delay=%s; OFF time=%s hub=%d peer=%d; ON time=%s hub=%d peer=%d; PEER-GONE time=%s hub=%d peer=%d", sizes*(1<<20), delay, off.duration, off.hub, off.peer, on.duration, on.hub, on.peer, gone.duration, gone.hub, gone.peer)
		})
	}
}

func TestNewClientWithOldHubKeepsHubTransport(t *testing.T) {
	data := []byte("old hub content")
	hash := chunk.Hash(data)
	var peerCalls atomic.Int64
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == proto.PathPeers {
			peerCalls.Add(1)
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == proto.PathBlob+hash {
			w.Write(data)
			return
		}
		http.NotFound(w, r)
	}))
	defer old.Close()
	c := transport.New(old.URL)
	id, err := identity.Generate()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if m, err := peer.New(c, old.URL, id, []string{"share"}, dir); err == nil || m != nil {
		t.Fatal("old hub enabled peer transport")
	}
	files, _ := os.ReadDir(dir)
	if len(files) != 0 {
		t.Fatal("old hub caused cache allocation")
	}
	got, err := c.GetChunk(hash)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("old hub fallback: %q %v", got, err)
	}
	if peerCalls.Load() != 1 {
		t.Fatal("feature negotiation did not stop after unsupported endpoint")
	}
}
