package main

import (
	"errors"
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/backup"
)

func restoreCmd() *cobra.Command {
	var data, at, endpoint string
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
			dest, err := backup.Open(cmd.Context(), args[0], endpoint)
			if err != nil {
				return err
			}
			res, err := backup.Restore(cmd.Context(), dest, data, at)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			fsck := fsckCmd()
			fsck.SetArgs([]string{"--data", data})
			fsck.SetOut(out)
			if asJSON {
				fsck.SetOut(io.Discard)
			}
			fsck.SetErr(io.Discard)
			fsck.SilenceUsage, fsck.SilenceErrors = true, true
			if err := fsck.ExecuteContext(cmd.Context()); err != nil {
				return fmt.Errorf("restored into %s but %w. Options: 1) restore another snapshot with --at into a new directory (recommended); 2) run `devbox-hub fsck --data %s` for details", data, err, data)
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
	cmd.Flags().StringVar(&endpoint, "s3-endpoint", "", "S3-compatible endpoint URL (R2, MinIO); default AWS")
	cmd.Flags().BoolVar(&asJSON, "json", false, "output as JSON")
	return cmd
}
