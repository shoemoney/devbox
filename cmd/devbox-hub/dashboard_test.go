package main

import (
	"context"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"io"
	"net/http/httptest"
	"strings"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"
	"testing"
)

func TestDashboardFlagValidation(t *testing.T) {
	for _, args := range [][]string{{"--dashboard-tailscale"}, {"--dashboard-tailscale", "--dashboard"}, {"--dashboard-public-url", "file:///etc/passwd"}} {
		cmd := serveCmd()
		cmd.SetArgs(args)
		cmd.SetOut(io.Discard)
		cmd.SetErr(io.Discard)
		cmd.SetContext(context.Background())
		e := cmd.Execute()
		if e == nil || !strings.Contains(e.Error(), "1)") || !strings.Contains(e.Error(), "2)") || !strings.Contains(e.Error(), "3)") {
			t.Fatalf("%v: %v", args, e)
		}
	}
}
func TestEnrollmentURLsAndHosts(t *testing.T) {
	urls := hubURLs("http://hub.tail.ts.net:8080", ":8080", "https://public.test/devbox", true)
	if len(urls) != 2 || urls[0].Label != "Tailnet" || !urls[0].Recommended || urls[0].URL != "http://hub.tail.ts.net:8080" || urls[1].URL != "https://public.test/devbox" || urls[1].Recommended {
		t.Fatalf("tailnet URLs %+v", urls)
	}
	urls = hubURLs("", "127.0.0.1:8080", "", false)
	if len(urls) != 1 || urls[0].Label != "This machine only" || urls[0].URL != "http://127.0.0.1:8080" {
		t.Fatalf("local URLs %+v", urls)
	}
	urls = hubURLs("", "192.0.2.10:8080", "https://public.test", false)
	if len(urls) != 2 || urls[0].URL != "http://192.0.2.10:8080" || !urls[1].Recommended {
		t.Fatalf("plain URLs %+v", urls)
	}
	hosts := dashboardHosts("127.0.0.1:8099", []string{"dashboard.test:8099"})
	if len(hosts) != 4 || hosts[0] != "dashboard.test:8099" || hosts[1] != "localhost:8099" {
		t.Fatalf("hosts %v", hosts)
	}
}

func TestDashboardLoopbackTrustDefaults(t *testing.T) {
	for _, tc := range []struct {
		name, public          string
		hosts                 []string
		explicit, value, want bool
	}{
		{name: "default", want: true},
		{name: "dashboard-host", hosts: []string{"dash.example.com"}},
		{name: "dashboard-public-url", public: "https://hub.example.com"},
		{name: "explicit trust", hosts: []string{"dash.example.com"}, explicit: true, value: true, want: true},
		{name: "explicit deny", explicit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := dashboardLoopbackTrusted(tc.hosts, tc.public, tc.explicit, tc.value); got != tc.want {
				t.Fatalf("got %t", got)
			}
		})
	}
}

func TestLoopbackHostAuthorities(t *testing.T) {
	for _, bind := range []string{"localhost:8099", "127.0.0.1:8099", "[::1]:8099"} {
		d := dashboard.New(nil, "test")
		o := dashboard.ListenerOptions{Hosts: dashboardHosts(bind, nil)}
		for _, host := range []string{"localhost:8099", "127.0.0.1:8099", "[::1]:8099", "evil.test:8099", "localhost:8100", "192.0.2.1:8099"} {
			req := httptest.NewRequest("GET", "http://"+host+"/", nil)
			req.RemoteAddr = "127.0.0.1:123"
			w := httptest.NewRecorder()
			d.HandlerFor(o).ServeHTTP(w, req)
			want := 200
			if host == "evil.test:8099" || host == "localhost:8100" || host == "192.0.2.1:8099" {
				want = 403
			}
			if w.Code != want {
				t.Fatalf("bind %s host %s: %d", bind, host, w.Code)
			}
		}
		d.Close()
	}
}

func TestDashboardWhoIsIdentity(t *testing.T) {
	for _, tc := range []struct {
		name string
		who  *apitype.WhoIsResponse
		want dashboard.TailnetIdentity
		fail bool
	}{
		{name: "missing", fail: true},
		{name: "user", who: &apitype.WhoIsResponse{Node: &tailcfg.Node{}, UserProfile: &tailcfg.UserProfile{LoginName: "alice"}}, want: dashboard.TailnetIdentity{Login: "alice"}},
		{name: "shared", who: &apitype.WhoIsResponse{Node: &tailcfg.Node{Sharer: 1}, UserProfile: &tailcfg.UserProfile{LoginName: "alice"}, CapMap: tailcfg.PeerCapMap{dashboard.AdminCapability: nil}}, want: dashboard.TailnetIdentity{Login: "alice", Shared: true, Capable: true}},
		{name: "tagged", who: &apitype.WhoIsResponse{Node: &tailcfg.Node{Tags: []string{"tag:server"}}, CapMap: tailcfg.PeerCapMap{dashboard.AdminCapability: nil}}, want: dashboard.TailnetIdentity{Login: "tag:server", Tagged: true, Capable: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := dashboardIdentity(tc.who)
			if (err != nil) != tc.fail || got != tc.want {
				t.Fatalf("got %+v %v", got, err)
			}
		})
	}
}

func TestProxyAdminRequiresToken(t *testing.T) {
	for _, tc := range []struct {
		name, public string
		hosts        []string
	}{
		{name: "dashboard-host", hosts: []string{"dash.example.com"}},
		{name: "dashboard-public-url", public: "https://hub.example.com"},
	} {
		for _, configured := range []bool{false, true} {
			for _, host := range []string{"dash.example.com", "127.0.0.1:8099"} {
				d := dashboard.New(nil, "test")
				if configured {
					d.SetToken("secret")
				}
				opts := dashboard.ListenerOptions{Hosts: dashboardHosts("127.0.0.1:8099", []string{"dash.example.com"}), UntrustedLoopback: !dashboardLoopbackTrusted(tc.hosts, tc.public, false, true)}
				req := httptest.NewRequest("POST", "http://"+host+"/api/enroll", strings.NewReader(`{}`))
				req.RemoteAddr = "127.0.0.1:123"
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Forwarded-For", "100.64.0.1")
				w := httptest.NewRecorder()
				d.HandlerFor(opts).ServeHTTP(w, req)
				if w.Code != 401 {
					t.Fatalf("%s token=%t host=%s got %d", tc.name, configured, host, w.Code)
				}
				d.Close()
			}
		}
	}
}
