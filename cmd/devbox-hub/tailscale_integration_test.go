package main

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"
)

// Exercise real userspace networking against a private local control/DERP plane.
// This never uses the host daemon or authenticates against a production tailnet.
func TestEmbeddedTailnetIntegration(t *testing.T) {
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	t.Setenv("TS_AUTHKEY", "")
	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: "tail-scale.ts.net", Logf: t.Logf,
	}
	control.HTTPTestServer = httptest.NewServer(control)
	t.Cleanup(control.HTTPTestServer.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	peer := &tsnet.Server{Dir: t.TempDir(), Hostname: "test-client", ControlURL: control.HTTPTestServer.URL, Logf: logger.Discard, UserLogf: logger.Discard}
	t.Cleanup(func() { peer.Close() })
	peerStatus, err := peer.Up(ctx)
	if err != nil {
		t.Fatal(err)
	}
	client := peer.HTTPClient()
	client.Timeout = 20 * time.Second
	defer client.CloseIdleConnections()
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := hub.NewServer(db, store).SetVersion("test-embedded").Handler()
	// Reserve a free host port through the entire test. A real host-network
	// listener on this port would conflict, while a userspace listener succeeds.
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer reserved.Close()
	_, port, _ := net.SplitHostPort(reserved.Addr().String())
	data := t.TempDir()
	var first *ipnstate.Status
	for attempt := 0; attempt < 2; attempt++ {
		var node *tsnet.Server
		ln, closeNode, endpoint, err := listenHubWithNode(ctx, ":"+port, data,
			tailnetOptions{Enabled: true, Hostname: "test-hub", StartupTimeout: 30 * time.Second},
			func(s *tsnet.Server) tailnetServer {
				s.ControlURL = control.HTTPTestServer.URL
				s.Logf, s.UserLogf = logger.Discard, logger.Discard
				node = s
				return s
			})
		if err != nil {
			t.Fatal(err)
		}
		srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
		done := make(chan error, 1)
		go func() { done <- srv.Serve(ln) }()
		// Register cleanup immediately so failures also close the local nodes.
		stop := func() { srv.Close(); closeNode() }
		t.Cleanup(stop)
		status, err := node.Up(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if attempt == 0 {
			first = status
		} else if first.Self.ID != status.Self.ID || !reflect.DeepEqual(first.TailscaleIPs, status.TailscaleIPs) {
			t.Fatalf("persistent identity changed: %v/%v -> %v/%v", first.Self.ID, first.TailscaleIPs, status.Self.ID, status.TailscaleIPs)
		}
		for _, check := range []struct {
			path     string
			code     int
			contains string
		}{
			{"/healthz", http.StatusOK, "test-embedded"},
			{"/v1/head?share=team", http.StatusUnauthorized, ""},
		} {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+check.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("attempt %d %s: %v", attempt, check.path, err)
			}
			body, err := io.ReadAll(resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != check.code || !strings.Contains(string(body), check.contains) {
				t.Fatalf("%s: status=%d body=%q err=%v", check.path, resp.StatusCode, body, err)
			}
		}
		// This control plane cannot issue real certificates: test HTTP fallback
		// and the actual embedded LocalClient.WhoIs authorization path.
		d := dashboard.New(db, "tailnet-test")
		d.ConfigureAdmin(dashboard.AdminOptions{AdminUsers: []string{peerStatus.User[peerStatus.Self.UserID].LoginName}, HubURLs: []dashboard.HubURL{{URL: endpoint}}})
		endpointURL, _ := url.Parse(endpoint)
		tsdash, dashURL, err := startTailnetDashboard(ctx, node, endpointURL.Hostname(), d, io.Discard)
		if err != nil {
			d.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { tsdash.Close(); d.Close() })
		resp, err := client.Get(dashURL + "/api/enroll")
		if err != nil {
			t.Fatal(err)
		}
		var enrollment struct {
			Admin  bool
			Reason string
		}
		err = json.NewDecoder(resp.Body).Decode(&enrollment)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 || !enrollment.Admin {
			t.Fatalf("tailnet WhoIs: status=%d admin=%v reason=%s err=%v", resp.StatusCode, enrollment.Admin, enrollment.Reason, err)
		}
		request, _ := http.NewRequestWithContext(ctx, "POST", dashURL+"/api/enroll", strings.NewReader(`{"hub_url":"`+endpoint+`"}`))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", dashURL)
		resp, err = client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || !strings.Contains(string(body), `"token"`) {
			t.Fatalf("tailnet admin mint: status=%d", resp.StatusCode)
		}
		if !strings.HasPrefix(dashURL, "http://") {
			t.Fatalf("expected certificate fallback, got %s", dashURL)
		}
		tsdash.Close()
		d.Close()
		client.CloseIdleConnections()
		stop()
		if err := <-done; err != http.ErrServerClosed {
			t.Fatalf("Serve: %v", err)
		}
	}
}
