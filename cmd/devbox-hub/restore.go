package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/backup"
)

// liveHubDir reports whether dir is in use as a hub data directory. A -wal file
// covers hubs too old to take the serve lock: copying the database alone would
// drop their latest commits.
func liveHubDir(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "devbox-hub.db-wal"))
	return err == nil || hubRunning(dir)
}

func restoreCmd() *cobra.Command {
	var data, at string
	var s3 backup.S3Options
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "restore <dir|s3://bucket/prefix> --data <newdir>",
		Short: "♻️  rebuild a hub data directory from a backup",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if data == "" {
				return errors.New("--data is required. Options: 1) --data ./devbox-hub-restored (recommended); 2) any other new or empty directory")
			}
			if hubRunning(data) {
				return fmt.Errorf("a hub is running on %s. Options: 1) restore into a new directory (recommended); 2) stop that hub and move its directory aside", data)
			}
			if !strings.HasPrefix(args[0], "s3://") && liveHubDir(args[0]) {
				return fmt.Errorf("%s is the data directory of a hub that is running or did not shut down cleanly, not a backup. Options: 1) run `devbox-hub backup <dest> --data %s` and restore from <dest> (recommended); 2) stop that hub cleanly first", args[0], args[0])
			}
			s3.Warn = func(msg string) { fmt.Fprintln(cmd.ErrOrStderr(), msg) }
			dest, err := backup.Open(args[0], s3)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			checkFailed := false
			// The check runs under restore's exclusive lock, on a copy: opening a
			// database migrates it, and the restored one must stay as it was backed
			// up, so that a restore is also a way back to an older hub.
			check := func(dir string) (err error) {
				defer func() { checkFailed = err != nil }()
				scratch, err := os.MkdirTemp("", "devbox-restore-check-*")
				if err != nil {
					return err
				}
				defer os.RemoveAll(scratch)
				if err := copyFile(filepath.Join(dir, "devbox-hub.db"), filepath.Join(scratch, "devbox-hub.db"), 0o600); err != nil {
					return err
				}
				fsck := fsckCmd()
				fsck.SetArgs([]string{"--data", dir, "--db-dir", scratch})
				fsck.SetOut(out)
				if asJSON {
					fsck.SetOut(io.Discard)
				}
				fsck.SetErr(io.Discard)
				fsck.SilenceUsage, fsck.SilenceErrors = true, true
				if err := fsck.ExecuteContext(cmd.Context()); err != nil {
					return err
				}
				d, err := os.Open(dir)
				if err != nil {
					return err
				}
				defer d.Close()
				return d.Sync()
			}
			res, err := backup.Restore(cmd.Context(), dest, data, at, check)
			if checkFailed {
				return fmt.Errorf("restored into %s but %w. Options: 1) restore another snapshot with --at into a new directory (recommended); 2) run `devbox-hub fsck --data %s` for details", data, err, data)
			}
			if err != nil {
				return err
			}
			if asJSON {
				return printJSON(out, res)
			}
			fmt.Fprintf(out, "✅ restored %s: db + %d blobs (%d bytes) → %s\n", res.Snapshot, res.Blobs, res.Bytes, data)
			if res.Tailscale {
				fmt.Fprintln(out, "🔐 Tailscale identity restored: never run it while the original hub is still up")
			} else {
				fmt.Fprintln(out, "ℹ️  no Tailscale identity in this snapshot: with --tailscale the hub will ask to join the tailnet again")
			}
			fmt.Fprintf(out, "👉 next: 1) devbox-hub serve --data %s with your usual flags (recommended); 2) keep the old directory until clients sync\n", data)
			fmt.Fprintln(out, "   Keep the same hub address and existing clients reconnect with their current credentials.")
			return nil
		},
	}
	cmd.Flags().StringVar(&data, "data", "", "new or empty hub data directory to restore into")
	cmd.Flags().StringVar(&at, "at", "", "snapshot name from `backup ls` (default: newest)")
	cmd.Flags().StringVar(&s3.Endpoint, "s3-endpoint", "", "S3-compatible endpoint URL (R2, MinIO); default AWS")
	cmd.Flags().BoolVar(&s3.AllowHTTP, "s3-allow-http", false, "allow a plain-HTTP S3 endpoint beyond loopback (unencrypted)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}
