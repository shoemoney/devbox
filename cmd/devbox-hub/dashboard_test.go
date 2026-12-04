package main

import (
	"context"
	"io"
	"strings"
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
	if len(hosts) != 2 || hosts[0] != "dashboard.test:8099" || hosts[1] != "127.0.0.1:8099" {
		t.Fatalf("hosts %v", hosts)
	}
}
