package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/backup"
	"github.com/shoemoney/devbox/internal/hub"
)

func printJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func backupOptions(data, tsDir string, includeTS bool, dest backup.Dest, keep int) backup.Options {
	o := backup.Options{DataDir: data, Dest: dest, Keep: keep,
		Lock: func() (func(), error) { return dataLock(data) }}
	if includeTS {
		if tsDir == "" {
			tsDir = filepath.Join(data, "tailscale")
		}
		o.TailscaleDir = tsDir
	}
	return o
}

func backupCmd() *cobra.Command {
	var data, tsDir string
	var s3 backup.S3Options
	var keep int
	var includeTS, asJSON, adopt, adoptLegacy bool
	// Warnings go to stderr, so --json output stays parseable.
	open := func(cmd *cobra.Command, spec string) (backup.Dest, error) {
		s3.Warn = func(msg string) { fmt.Fprintln(cmd.ErrOrStderr(), msg) }
		return backup.Open(spec, s3)
	}
	cmd := &cobra.Command{
		Use:   "backup <dir|s3://bucket/prefix>",
		Short: "💾 incremental backup of the DB + blobs",
		Long: `Incremental backup of the hub database and the file contents it references.

The backup is NOT encrypted: it holds the hub database and your file contents.
S3 credentials come only from the standard AWS environment or shared config.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dest, err := open(cmd, args[0])
			if err != nil {
				return err
			}
			o := backupOptions(data, tsDir, includeTS, dest, keep)
			o.Adopt, o.AdoptLegacy = adopt, adoptLegacy
			res, err := backup.Run(cmd.Context(), o)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				return printJSON(out, res)
			}
			fmt.Fprintf(out, "✅ backup %s: db + %d new blobs (%d already there, %d bytes written) → %s\n", res.Snapshot, res.Copied, res.Blobs-res.Copied, res.Bytes, res.Destination)
			if res.Repaired > 0 {
				fmt.Fprintf(out, "🩹 replaced %d damaged blob(s) at the destination. Options: 1) run `devbox-hub backup verify %s` and check that disk (recommended); 2) move to a new destination\n", res.Repaired, args[0])
			}
			if res.PrunedSnapshots > 0 || res.PrunedBlobs > 0 {
				fmt.Fprintf(out, "🧹 retention: removed %d old snapshot(s), %d blob(s)\n", res.PrunedSnapshots, res.PrunedBlobs)
			}
			if res.PruneSkipped != "" {
				fmt.Fprintf(out, "⚠️  retention skipped: %s. The new snapshot is complete. Options: 1) run `devbox-hub backup ls %s` to see what is there (recommended); 2) start a new destination\n", res.PruneSkipped, args[0])
			}
			if res.Tailscale {
				fmt.Fprintln(out, "🔐 includes the Tailscale identity: keep this backup as secret as the hub itself")
			} else {
				fmt.Fprintln(out, "ℹ️  Tailscale identity not included: a restored hub must join the tailnet again (--include-tailscale to include it)")
			}
			fmt.Fprintf(out, "👉 next: devbox-hub backup verify %s\n", args[0])
			return nil
		},
	}
	cmd.Flags().StringVar(&data, "data", "./devbox-hub-data", "hub data directory")
	cmd.Flags().IntVar(&keep, "keep", 7, "snapshots to keep (0 = all)")
	cmd.Flags().BoolVar(&includeTS, "include-tailscale", false, "also back up the secret Tailscale identity directory")
	cmd.Flags().StringVar(&tsDir, "tailscale-state-dir", "", "Tailscale identity directory (default: <data>/tailscale)")
	cmd.Flags().BoolVar(&adopt, "adopt", false, "take over the snapshots another hub left there (after a restore), so retention applies to them")
	cmd.Flags().BoolVar(&adoptLegacy, "adopt-legacy", false, "confirm once that an old-format directory (devbox-hub.db + blobs/) is a backup, not a hub's data directory")
	cmd.PersistentFlags().StringVar(&s3.Endpoint, "s3-endpoint", "", "S3-compatible endpoint URL (R2, MinIO); default AWS")
	cmd.PersistentFlags().BoolVar(&s3.AllowHTTP, "s3-allow-http", false, "allow a plain-HTTP S3 endpoint beyond loopback (unencrypted)")
	cmd.PersistentFlags().BoolVar(&asJSON, "json", false, "output as JSON")

	ls := &cobra.Command{
		Use:   "ls <dest>",
		Short: "list snapshots",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dest, err := open(cmd, args[0])
			if err != nil {
				return err
			}
			snaps, err := backup.List(cmd.Context(), dest)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if snaps == nil {
					snaps = []backup.Snapshot{}
				}
				return printJSON(out, snaps)
			}
			if len(snaps) == 0 {
				fmt.Fprintf(out, "no snapshots. Options: 1) run `devbox-hub backup %s --data <dir>` (recommended); 2) check the destination\n", args[0])
			}
			for _, s := range snaps {
				switch {
				case s.Problem != "":
					fmt.Fprintf(out, "%-28s PROBLEM: %s\n", s.Name, s.Problem)
				case s.Name == backup.Legacy:
					fmt.Fprintf(out, "%-28s old-format database (no longer updated)\n", s.Name)
				case !s.Complete:
					fmt.Fprintf(out, "%-28s INCOMPLETE (interrupted or still running)\n", s.Name)
				default:
					fmt.Fprintf(out, "%-28s %6d blobs %12d bytes tailscale=%t\n", s.Name, s.Blobs, s.BlobBytes, s.Tailscale)
				}
			}
			if slices.ContainsFunc(snaps, func(s backup.Snapshot) bool { return s.BlocksRetention }) {
				fmt.Fprintf(out, "⚠️  retention is blocked: nothing is pruned while a PROBLEM snapshot exists. Options: 1) if a newer devbox wrote it, back up with that version (recommended); 2) delete its snapshots/<name>/ directory at %s\n", args[0])
			}
			return nil
		},
	}

	var at, repairData string
	var repair bool
	verify := &cobra.Command{
		Use:   "verify <dest>",
		Short: "hash-check snapshots and their blobs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			dest, err := open(cmd, args[0])
			if err != nil {
				return err
			}
			var source func(string) ([]byte, error)
			if repair {
				if source, err = backup.HubBlobs(repairData); err != nil {
					return err
				}
				// gc must not sweep the blobs while they are being read.
				release, err := dataLock(repairData)
				if err != nil {
					return err
				}
				defer release()
			}
			var scratch string
			if _, err := os.Stat(filepath.Join(repairData, "devbox-hub.db")); err == nil {
				scratch = repairData
			}
			checks, err := backup.Verify(cmd.Context(), dest, at, source, scratch)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			bad := 0
			for _, c := range checks {
				if !c.OK {
					bad++
				}
			}
			if asJSON {
				if err := printJSON(out, checks); err != nil {
					return err
				}
			} else {
				if len(checks) == 0 {
					fmt.Fprintf(out, "nothing to verify: no finished snapshot at %s. Options: 1) run `devbox-hub backup %s --data <dir>` (recommended); 2) check the destination\n", args[0], args[0])
				}
				for _, c := range checks {
					if c.Repaired > 0 {
						fmt.Fprintf(out, "🩹 %s: replaced %d damaged blob(s) from the hub\n", c.Name, c.Repaired)
					}
					if c.OK {
						fmt.Fprintf(out, "✅ %s: %d blobs OK\n", c.Name, c.Blobs)
						continue
					}
					fmt.Fprintf(out, "❌ %s\n", c.Name)
					for _, p := range c.Problems {
						fmt.Fprintf(out, "   %s\n", p)
					}
				}
			}
			if bad > 0 {
				return fmt.Errorf("%d snapshot(s) damaged. Options: 1) run verify with --repair --data <hub data> while the hub still has the blobs (recommended); 2) restore an intact snapshot with --at; 3) start a new destination", bad)
			}
			return nil
		},
	}
	verify.Flags().StringVar(&at, "at", "", "verify only this snapshot")
	verify.Flags().BoolVar(&repair, "repair", false, "copy damaged or missing blobs again from the hub given by --data")
	verify.Flags().StringVar(&repairData, "data", "./devbox-hub-data", "hub data directory (--repair reads it; also used for scratch space)")
	cmd.AddCommand(ls, verify)
	return cmd
}

// serveBackup is `serve`'s scheduled backup.
type serveBackup struct {
	every             time.Duration
	to                string
	s3                backup.S3Options
	keep              int
	includeTS         bool
	firstDelay        time.Duration // wait before an overdue first run
	retry             time.Duration // wait after a failed run, if shorter than every
	mu                sync.Mutex
	lastOK            time.Time
	lastDur           time.Duration
	lastBytes         int64
	lastFailed        bool
	retentionBlocked  bool
	dest              backup.Dest // set by validate
	successes, errors int64
}

func addServeBackupFlags(cmd *cobra.Command) *serveBackup {
	b := &serveBackup{firstDelay: 10 * time.Second, retry: 5 * time.Minute}
	cmd.Flags().DurationVar(&b.every, "backup-every", 0, "run a scheduled backup on this interval (0 = off; e.g. 24h)")
	cmd.Flags().StringVar(&b.to, "backup-to", "", "backup destination: directory or s3://bucket/prefix (unencrypted)")
	cmd.Flags().IntVar(&b.keep, "backup-keep", 7, "backup snapshots to keep (0 = all)")
	cmd.Flags().StringVar(&b.s3.Endpoint, "backup-s3-endpoint", "", "S3-compatible endpoint URL for --backup-to")
	cmd.Flags().BoolVar(&b.s3.AllowHTTP, "backup-s3-allow-http", false, "allow a plain-HTTP S3 endpoint beyond loopback (unencrypted)")
	cmd.Flags().BoolVar(&b.includeTS, "backup-include-tailscale", false, "also back up the secret Tailscale identity directory")
	return b
}

// validate rejects bad flags. It runs before the database is opened or the
// tailnet joined, and touches neither the network nor the destination's content.
func (b *serveBackup) validate(data, tsDir string, tailscale bool, out io.Writer) error {
	if b.every == 0 && b.to == "" {
		return nil
	}
	if b.every <= 0 || b.to == "" || b.keep < 0 {
		return errors.New("scheduled backup needs a positive --backup-every, a --backup-to and --backup-keep >= 0. Options: 1) set --backup-every 24h --backup-to <dest> (recommended); 2) remove both flags")
	}
	b.s3.Warn = func(msg string) { fmt.Fprintln(out, msg) }
	dest, err := backup.Open(b.to, b.s3)
	if err != nil {
		return fmt.Errorf("--backup-to: %w", err)
	}
	o := backupOptions(data, tsDir, b.includeTS, dest, b.keep)
	if err := backup.CheckDest(dest, data, o.TailscaleDir); err != nil {
		return fmt.Errorf("--backup-to: %w", err)
	}
	// With --tailscale the identity appears only once the node has joined.
	if b.includeTS && !tailscale {
		if err := requireIdentity(o.TailscaleDir); err != nil {
			return err
		}
	}
	b.dest = dest
	return nil
}

func requireIdentity(dir string) error {
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return fmt.Errorf("--backup-include-tailscale: no Tailscale identity at %s. Options: 1) add --tailscale, or point --tailscale-state-dir at the identity (recommended); 2) remove --backup-include-tailscale", dir)
	}
	return nil
}

// start launches the schedule. A destination or credential that does not work is
// logged, counted and retried while the hub serves. The returned stop cancels a
// running backup and waits for it.
func (b *serveBackup) start(ctx context.Context, srv *hub.Server, data, tsDir string, out io.Writer) (func(), error) {
	if b.dest == nil {
		if err := b.validate(data, tsDir, false, out); err != nil {
			return nil, err
		}
	}
	dest := b.dest
	if dest == nil {
		return func() {}, nil
	}
	o := backupOptions(data, tsDir, b.includeTS, dest, b.keep)
	if b.includeTS {
		if err := requireIdentity(o.TailscaleDir); err != nil {
			return nil, err
		}
	}
	srv.AddMetrics(b.writeMetrics)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		wait := b.firstWait(ctx, dest, data)
		fmt.Fprintf(out, "💾 scheduled backup every %s to %s (next in %s)\n", b.every, dest, wait.Round(time.Second))
		// One goroutine runs them in turn, so runs never overlap.
		timer := time.NewTimer(wait)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			next := b.every
			if !b.run(ctx, o) {
				next = min(b.every, b.retry)
			}
			timer.Reset(next)
		}
	}()
	return func() { cancel(); <-done }, nil
}

// firstWait runs soon unless the destination already holds a recent enough
// backup of this hub.
func (b *serveBackup) firstWait(ctx context.Context, dest backup.Dest, data string) time.Duration {
	owners, err := backup.HubIDs(data)
	if err != nil {
		log.Printf("backup: cannot read the hub's backup id: %v", err)
		return b.firstDelay
	}
	snaps, err := backup.List(ctx, dest)
	if err != nil {
		log.Printf("backup: cannot list destination: %v", err)
		return b.firstDelay
	}
	var last time.Time
	for _, s := range snaps {
		if s.Complete && slices.Contains(owners, s.HubID) && s.CreatedAt.After(last) {
			last = s.CreatedAt
		}
	}
	b.mu.Lock()
	b.lastOK = last
	b.mu.Unlock()
	if wait := time.Until(last.Add(b.every)); !last.IsZero() && wait > b.firstDelay {
		return min(wait, b.every)
	}
	return b.firstDelay
}

// run makes one backup and reports whether it succeeded.
func (b *serveBackup) run(ctx context.Context, o backup.Options) bool {
	start := time.Now()
	res, err := backup.Run(ctx, o)
	dur := time.Since(start)
	if err != nil && ctx.Err() != nil {
		log.Printf("backup: stopped by shutdown after %s; it resumes on the next run", dur.Round(time.Millisecond))
		return false
	}
	b.mu.Lock()
	b.lastDur, b.lastBytes, b.lastFailed = dur, res.Bytes, err != nil
	if err != nil {
		b.errors++
	} else {
		b.successes++
		b.lastOK = time.Now()
		b.retentionBlocked = res.PruneSkipped != ""
	}
	b.mu.Unlock()
	if err != nil {
		log.Printf("backup: FAILED after %s (%d bytes written): %v", dur.Round(time.Millisecond), res.Bytes, err)
		return false
	}
	log.Printf("backup: ok snapshot=%s duration=%s bytes=%d new_blobs=%d repaired=%d", res.Snapshot, dur.Round(time.Millisecond), res.Bytes, res.Copied, res.Repaired)
	if res.PruneSkipped != "" {
		log.Printf("backup: retention skipped: %s", res.PruneSkipped)
	}
	return true
}

func (b *serveBackup) writeMetrics(w io.Writer) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var last int64
	if !b.lastOK.IsZero() {
		last = b.lastOK.Unix()
	}
	failed, blocked := 0, 0
	if b.lastFailed {
		failed = 1
	}
	if b.retentionBlocked {
		blocked = 1
	}
	for _, m := range []struct {
		name, kind, help string
		val              any
	}{
		{"devbox_backup_last_success_timestamp_seconds", "gauge", "Unix time of the last successful backup (0 = none).", last},
		{"devbox_backup_last_duration_seconds", "gauge", "Duration of the last backup attempt.", b.lastDur.Seconds()},
		{"devbox_backup_last_bytes", "gauge", "Bytes written by the last backup attempt.", b.lastBytes},
		{"devbox_backup_last_failed", "gauge", "1 if the last backup attempt failed (the error is in the hub log).", failed},
		{"devbox_backup_retention_blocked", "gauge", "1 if the last successful backup pruned nothing although retention could not run (see the hub log).", blocked},
		{"devbox_backup_success_total", "counter", "Successful scheduled backups.", b.successes},
		{"devbox_backup_errors_total", "counter", "Failed scheduled backups.", b.errors},
	} {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s %s\n%s %v\n", m.name, m.help, m.name, m.kind, m.name, m.val)
	}
}
