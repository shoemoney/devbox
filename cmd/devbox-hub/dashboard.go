package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tsnet"
)

func dashboardHosts(addr string, extra []string) []string {
	host, port, e := net.SplitHostPort(addr)
	if e != nil {
		return extra
	}
	out := append([]string{}, extra...)
	if host != "localhost" && !net.ParseIP(host).IsLoopback() && host != "" && host != "0.0.0.0" && host != "::" {
		return append(out, addr)
	}
	out = append(out, net.JoinHostPort("localhost", port), net.JoinHostPort("127.0.0.1", port), net.JoinHostPort("::1", port))
	if host == "localhost" || net.ParseIP(host).IsLoopback() {
		return out
	}
	if h, e := os.Hostname(); e == nil {
		out = append(out, net.JoinHostPort(h, port))
	}
	if addrs, e := net.InterfaceAddrs(); e == nil {
		for _, a := range addrs {
			ip, _, e := net.ParseCIDR(a.String())
			if e == nil {
				out = append(out, net.JoinHostPort(ip.String(), port))
			}
		}
	}
	return out
}
func hubURLs(endpoint, listen, public string, tailnet bool) []dashboard.HubURL {
	out := []dashboard.HubURL{}
	add := func(label, u string, recommended bool) {
		for _, v := range out {
			if v.URL == u {
				return
			}
		}
		out = append(out, dashboard.HubURL{Label: label, URL: u, Recommended: recommended})
	}
	if tailnet {
		add("Tailnet", endpoint, true)
	} else {
		host, port, e := net.SplitHostPort(listen)
		if e == nil {
			if host == "" || host == "0.0.0.0" || host == "::" {
				if addrs, e := net.InterfaceAddrs(); e == nil {
					for _, a := range addrs {
						ip, _, e := net.ParseCIDR(a.String())
						if e == nil && !ip.IsLoopback() && ip.IsGlobalUnicast() {
							add("LAN", "http://"+net.JoinHostPort(ip.String(), port), false)
						}
					}
				}
				add("This machine only", "http://"+net.JoinHostPort("127.0.0.1", port), false)
			} else {
				label := "Listen address"
				if isLoopback(listen) {
					label = "This machine only"
				}
				add(label, "http://"+listen, false)
			}
		}
	}
	if public != "" {
		add("Public / reverse proxy", public, !tailnet)
	}
	if len(out) > 0 && !tailnet && public == "" {
		out[0].Recommended = true
	}
	return out
}

// startTailnetDashboard probes certificate issuance before advertising HTTPS.
// HTTPS failure affects only the dashboard; the API remains available.
func startTailnetDashboard(ctx context.Context, node *tsnet.Server, host string, d *dashboard.Dashboard, out io.Writer) (*http.Server, string, error) {
	lc, e := node.LocalClient()
	if e != nil {
		return nil, "", e
	}
	certCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	_, _, certErr := lc.CertPair(certCtx, host)
	cancel()
	port, scheme := "443", "https"
	if certErr != nil {
		port, scheme = "8099", "http"
		fmt.Fprintln(out, "⚠️  dashboard HTTPS certificate unavailable; falling back to tailnet HTTP. WebGPU and clipboard may be unavailable. Options: 1) Enable MagicDNS and HTTPS at https://tailscale.com/admin/dns and restart (recommended); 2) view over tailnet HTTP; 3) use the loopback dashboard through an SSH tunnel.")
	}
	ln, e := node.Listen("tcp", ":"+port)
	if e != nil {
		return nil, "", e
	}
	if certErr == nil {
		ln = tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
			if !strings.EqualFold(hello.ServerName, host) {
				return nil, fmt.Errorf("unexpected dashboard TLS name")
			}
			return lc.GetCertificate(hello)
		}})
	}
	authority := host
	if port != "443" {
		authority = net.JoinHostPort(host, port)
	}
	opts := dashboard.ListenerOptions{Tailnet: true, Hosts: []string{authority, net.JoinHostPort(host, port)}, WhoIs: func(ctx context.Context, remote string) (dashboard.TailnetIdentity, error) {
		who, err := lc.WhoIs(ctx, remote)
		if err != nil {
			return dashboard.TailnetIdentity{}, err
		}
		return dashboardIdentity(who)
	}}
	srv := &http.Server{Handler: d.HandlerFor(opts), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if e := srv.Serve(ln); e != nil && e != http.ErrServerClosed {
			fmt.Fprintf(out, "⚠️  tailnet dashboard stopped: %v. Options: 1) restart hub (recommended); 2) use the local dashboard; 3) disable --dashboard-tailscale.\n", e)
		}
	}()
	return srv, scheme + "://" + authority, nil
}

func dashboardIdentity(who *apitype.WhoIsResponse) (dashboard.TailnetIdentity, error) {
	if who == nil || who.Node == nil {
		return dashboard.TailnetIdentity{}, fmt.Errorf("missing tailnet node")
	}
	identity := dashboard.TailnetIdentity{Tagged: len(who.Node.Tags) > 0, Shared: who.Node.Sharer != 0}
	_, identity.Capable = who.CapMap[dashboard.AdminCapability]
	if identity.Tagged {
		identity.Login = strings.Join(who.Node.Tags, ",")
	} else if who.UserProfile != nil {
		identity.Login = who.UserProfile.LoginName
	}
	return identity, nil
}

func dashboardLoopbackTrusted(hosts []string, public string, explicit, value bool) bool {
	if explicit {
		return value
	}
	return len(hosts) == 0 && public == ""
}
