package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
	"time"

	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

func TestTailnetPort(t *testing.T) {
	for _, address := range []string{":8080", "0.0.0.0:8080", "[::]:8080"} {
		if port, err := tailnetPort(address); err != nil || port != "8080" {
			t.Fatalf("%q: %q, %v", address, port, err)
		}
	}
	for _, address := range []string{"127.0.0.1:8080", "100.64.0.1:8080", "host:8080", ":0", ":65536", ":http", "8080"} {
		if _, err := tailnetPort(address); err == nil {
			t.Errorf("accepted %q", address)
		}
	}
}

type fakeTailnet struct {
	status           *ipnstate.Status
	upErr, listenErr error
	closed           bool
	address          string
}

func (f *fakeTailnet) Up(ctx context.Context) (*ipnstate.Status, error) {
	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("missing startup deadline")
	}
	return f.status, f.upErr
}
func (f *fakeTailnet) Listen(network, address string) (net.Listener, error) {
	f.address = address
	if f.listenErr != nil {
		return nil, f.listenErr
	}
	return net.Listen(network, "127.0.0.1:0")
}
func (f *fakeTailnet) Close() error { f.closed = true; return nil }

func TestEmbeddedListener(t *testing.T) {
	data := t.TempDir()
	fake := &fakeTailnet{status: &ipnstate.Status{Self: &ipnstate.PeerStatus{DNSName: "devbox-hub.example.ts.net."}}}
	ln, closeNode, endpoint, err := listenHubWithNode(context.Background(), ":8080", data,
		tailnetOptions{Enabled: true, Hostname: "devbox-hub", StartupTimeout: time.Second},
		func(s *tsnet.Server) tailnetServer {
			if s.Dir != filepath.Join(data, "tailscale") || s.Hostname != "devbox-hub" || s.Ephemeral {
				t.Fatalf("bad persistent node config: %+v", s)
			}
			return fake
		})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	closeNode()
	if endpoint != "http://devbox-hub.example.ts.net:8080" || fake.address != ":8080" || !fake.closed {
		t.Fatalf("endpoint=%s node=%+v", endpoint, fake)
	}
	st, err := os.Stat(filepath.Join(data, "tailscale"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Fatalf("state directory permissions: %v", st.Mode())
	}
}

func TestEmbeddedListenerFailureClosesNode(t *testing.T) {
	for _, stage := range []string{"up", "listen", "address"} {
		t.Run(stage, func(t *testing.T) {
			fake := &fakeTailnet{status: &ipnstate.Status{TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.1")}}}
			if stage == "up" {
				fake.upErr = errors.New("auth failed")
			}
			if stage == "listen" {
				fake.listenErr = errors.New("listen failed")
			}
			if stage == "address" {
				fake.status.TailscaleIPs = nil
			}
			ln, _, _, err := listenHubWithNode(context.Background(), ":8080", t.TempDir(), tailnetOptions{Enabled: true, StartupTimeout: time.Second}, func(*tsnet.Server) tailnetServer { return fake })
			if err == nil || ln != nil || !fake.closed {
				t.Fatalf("err=%v node=%+v", err, fake)
			}
		})
	}
}

func TestPlainListenerDoesNotStartTailnet(t *testing.T) {
	ln, cleanup, _, err := listenHubWithNode(context.Background(), "127.0.0.1:0", t.TempDir(), tailnetOptions{}, func(*tsnet.Server) tailnetServer { t.Fatal("started Tailscale in plain mode"); return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cleanup()
}
