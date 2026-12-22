package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/alert"
	"github.com/shoemoney/devbox/internal/hub"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
)

// alertEnv holds webhook URLs separated by spaces or newlines. It keeps the
// secret out of the process list.
const alertEnv = "DEVBOX_ALERT_WEBHOOK"

// maxDiskMB (1 EiB) keeps the threshold in bytes, and its margin, in range.
const maxDiskMB = 1 << 40

type alertOptions struct {
	webhooks, ignoreDevices, ignoreKinds []string
	format                               string
	offlineAfter                         time.Duration
	diskMB                               uint64
	hooks                                []alert.Webhook
}

func (o *alertOptions) flags(cmd *cobra.Command) {
	f := cmd.Flags()
	f.StringArrayVar(&o.webhooks, "alert-webhook", nil, "send alerts to this URL (repeatable; secret, or set "+alertEnv+")")
	f.StringVar(&o.format, "alert-format", "", "webhook format: json, slack, ntfy or kuma (default: guessed from each URL)")
	f.DurationVar(&o.offlineAfter, "alert-offline-after", 10*time.Minute, "alert when a box has been disconnected this long")
	f.Uint64Var(&o.diskMB, "alert-disk-free-mb", 1024, "alert when a box or the hub data disk has less free space than this (MiB)")
	f.StringArrayVar(&o.ignoreDevices, "alert-ignore-device", nil, "never send alerts about this box, by id or name (repeatable)")
	f.StringArrayVar(&o.ignoreKinds, "alert-ignore-kind", nil, "never send this kind of alert: "+strings.Join(alert.Kinds, ", ")+" (repeatable)")
}

// webhookURLs is every destination: the flags and the environment, once each.
func webhookURLs(flags []string) []string {
	var out []string
	for _, u := range append(append([]string{}, flags...), strings.Fields(os.Getenv(alertEnv))...) {
		if u != "" && !slices.Contains(out, u) {
			out = append(out, u)
		}
	}
	return out
}

func (o *alertOptions) parse() error {
	if o.offlineAfter <= 0 || o.diskMB == 0 || o.diskMB > maxDiskMB {
		return fmt.Errorf("--alert-offline-after must be positive and --alert-disk-free-mb between 1 and %d. Options: 1) omit them to use 10m and 1024 (recommended); 2) give values in range", uint64(maxDiskMB))
	}
	for _, k := range o.ignoreKinds {
		if !slices.Contains(alert.Kinds, k) {
			return fmt.Errorf("--alert-ignore-kind %q is not a kind. Options: 1) use one of %s (recommended); 2) remove the flag", k, strings.Join(alert.Kinds, ", "))
		}
	}
	o.hooks = nil
	for i, u := range webhookURLs(o.webhooks) {
		w, err := alert.ParseWebhook(u, o.format)
		if err != nil {
			return fmt.Errorf("alert webhook %d: %w. Options: 1) copy the full URL from the receiving service (recommended); 2) check --alert-format; 3) remove it", i+1, err)
		}
		o.hooks = append(o.hooks, w)
	}
	return nil
}

// start wires the alerter into the hub and runs it until ctx ends. It runs
// without webhooks too, for /api/alerts and /metrics.
func (o *alertOptions) start(ctx context.Context, srv *hub.Server, d *dashboard.Dashboard, db *meta.DB, data string, logw io.Writer, hideFileNames bool) {
	logf := func(f string, a ...any) { fmt.Fprintf(logw, f+"\n", a...) }
	cfg := alert.Config{
		OfflineAfter: o.offlineAfter, DiskMin: o.diskMB << 20, Webhooks: len(o.hooks),
		IgnoreDevices: o.ignoreDevices, IgnoreKinds: o.ignoreKinds, HideFileNames: hideFileNames,
		Connected: srv.StreamingDevices,
		Subpath:   srv.AlertSubpath,
		HubFree:   func() (uint64, bool) { return alert.FreeBytes(data) },
		Devices: func() ([]alert.Device, error) {
			rows, err := db.Devices()
			out := make([]alert.Device, 0, len(rows))
			for _, r := range rows {
				out = append(out, alert.Device{ID: r.ID, Name: r.Name, Revoked: r.Revoked})
			}
			return out, err
		},
	}
	if len(o.hooks) > 0 {
		cfg.Notify = alert.NewNotifier(ctx, o.hooks, nil, nil, logf).Notify
		logf("🔔 alerts on: %d webhook(s), box offline after %s", len(o.hooks), o.offlineAfter)
	}
	a := alert.New(cfg)
	srv.SetHealthSink(a)
	d.SetAlerts(func() any { return a.Snapshot() })
	go a.Run(ctx)
}

func alertCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "alert", Short: "🔔 check alert delivery"}
	var flags []string
	var format string
	var asJSON bool
	test := &cobra.Command{
		Use:   "test",
		Short: "send a sample alert to a webhook",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			urls := webhookURLs(flags)
			if len(urls) == 0 {
				return errors.New("no webhook given. Options: 1) set " + alertEnv + " and run devbox-hub alert test (recommended); 2) add --webhook <url>")
			}
			type result struct {
				Webhook int      `json:"webhook"`
				Format  string   `json:"format"`
				OK      bool     `json:"ok"`
				Status  int      `json:"status,omitempty"`
				Error   string   `json:"error,omitempty"`
				Next    []string `json:"next,omitempty"`
			}
			if !asJSON {
				plural := "s"
				if len(urls) == 1 {
					plural = ""
				}
				fmt.Fprintf(cmd.OutOrStdout(), "testing %d webhook%s (--webhook and %s, as serve would use them)\n", len(urls), plural, alertEnv)
			}
			var results []result
			failed := false
			for i, u := range urls {
				r := result{Webhook: i + 1}
				w, err := alert.ParseWebhook(u, format)
				if err == nil {
					r.Format = w.Format
					err = alert.Send(cmd.Context(), alert.NewHTTPClient(), w, alert.Message{Event: alert.EventTest})
				}
				if r.OK = err == nil; !r.OK {
					failed = true
					r.Error = err.Error()
					var se *alert.SendError
					if errors.As(err, &se) {
						r.Status = se.Status
					}
					r.Next = alertNext(r.Status)
				}
				results = append(results, r)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if err := json.NewEncoder(out).Encode(results); err != nil {
					return err
				}
			} else {
				for _, r := range results {
					if r.OK {
						fmt.Fprintf(out, "✅ webhook %d (%s): test delivered. Next: start the hub with devbox-hub serve and the same URL.\n", r.Webhook, r.Format)
						continue
					}
					fmt.Fprintf(out, "❌ webhook %d: %s.\n", r.Webhook, r.Error)
					for n, step := range r.Next {
						fmt.Fprintf(out, "  %d) %s\n", n+1, step)
					}
				}
			}
			if failed {
				return errors.New("test alert not delivered")
			}
			return nil
		},
	}
	test.Flags().StringArrayVar(&flags, "webhook", nil, "webhook URL (repeatable; "+alertEnv+" is tested too)")
	test.Flags().StringVar(&format, "alert-format", "", "json, slack, ntfy or kuma (default: guessed from the URL)")
	test.Flags().BoolVar(&asJSON, "json", false, "machine-readable output")
	cmd.AddCommand(test)
	return cmd
}

func alertNext(status int) []string {
	switch {
	case status == 0:
		return []string{"Check that this machine can reach the webhook's host (recommended)", "Check the URL for typos", "Try another destination"}
	case status >= 300 && status < 400:
		return []string{"Use the final URL instead of the one that redirects (recommended)", "Check for http:// where https:// is needed"}
	case status == 401 || status == 403 || status == 404 || status == 410:
		return []string{"Create a new webhook URL in the receiving service and copy it whole (recommended)", "Check the topic, channel or monitor still exists"}
	case status == 429 || status >= 500:
		return []string{"Wait a minute and run the test again (recommended)", "Check the receiving service's status"}
	}
	return []string{"Set --alert-format to match the service: json, slack, ntfy or kuma (recommended)", "Check the URL is the incoming-webhook address"}
}
