package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/shoemoney/devbox/internal/config"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/internal/syncer"
	"github.com/shoemoney/devbox/internal/transport"
)

type mountLinks struct {
	Share    string   `json:"share"`
	Subpath  string   `json:"subpath,omitempty"`
	Local    string   `json:"local"`
	Prepared bool     `json:"prepared_for_downgrade"` // marker present and no stub missing
	Pinned   bool     `json:"pinned,omitempty"`
	Missing  []string `json:"missing_stubs,omitempty"`
	manifest.LinkList
	Error string `json:"error,omitempty"`
}

func linksCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "links",
		Short: "🔗 list synced and skipped symlinks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := config.Dir()
			if err != nil {
				return err
			}
			d, err := config.LoadDaemon(dir)
			if err != nil {
				return err
			}
			scan, err := newLinkScan(dir)
			if err != nil {
				return err
			}
			all := []mountLinks{}
			failed := 0
			for _, m := range d.Mounts {
				ml := mountLinks{Share: m.Share, Subpath: m.Subpath, Local: m.Local, Pinned: m.Pinned}
				ml.LinkList, err = scan.list(m)
				if err == nil && syncer.KeepsStubs(m.Local) {
					ml.Missing, err = scan.missingStubs(m)
					ml.Prepared = err == nil && len(ml.Missing) == 0
				}
				if err != nil {
					ml.Error = err.Error()
					failed++
				}
				all = append(all, ml)
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if err := writeJSON(out, all); err != nil {
					return err
				}
			} else {
				printLinks(out, all)
			}
			if failed > 0 {
				return fmt.Errorf("could not scan %d mount(s); recommended: run devbox doctor", failed)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit machine-readable JSON")
	cmd.AddCommand(prepareDowngradeCmd())
	return cmd
}

func printLinks(out io.Writer, all []mountLinks) {
	if len(all) == 0 {
		fmt.Fprintln(out, "no mounts — recommended: devbox mount <share> <dir>")
		return
	}
	for _, m := range all {
		fmt.Fprintf(out, "%s -> %s\n", m.Share, m.Local)
		if m.Error != "" {
			fmt.Fprintf(out, "  ❌ could not scan: %s\n", m.Error)
			continue
		}
		for _, l := range m.Synced {
			fmt.Fprintf(out, "  ✅ synced      %s -> %s\n", l.Path, l.Target)
		}
		for _, l := range m.Skipped {
			fmt.Fprintf(out, "  ⚠️  not synced  %s -> %s (%s)\n", l.Path, l.Target, l.Reason)
		}
		for _, s := range m.Stubs {
			if s.BecomesLink {
				fmt.Fprintf(out, "  🔁 %s will be treated as a link -> %s\n", s.Path, s.Target)
			} else {
				fmt.Fprintf(out, "  📄 %s is a link kept as a file (%s)\n", s.Path, s.Reason)
			}
		}
		if len(m.Synced)+len(m.Skipped)+len(m.Stubs) == 0 {
			fmt.Fprintln(out, "  no symlinks")
		}
		if len(m.Missing) > 0 {
			fmt.Fprintf(out, "  ⚠️  %s\n", notFullyPrepared(m.Missing, m.Pinned))
		}
		if m.Prepared {
			fmt.Fprintln(out, "  📦 stub files are in place. next (recommended): install the old release, if prepare-downgrade ended with ✅\n"+
				"     or, staying on this version: devbox links prepare-downgrade --undo")
		}
	}
}

type mountDowngrade struct {
	Share string `json:"share"`
	Local string `json:"local"`
	syncer.Downgrade
	Removed []string `json:"removed,omitempty"`
	Error   string   `json:"error,omitempty"`
}

func prepareDowngradeCmd() *cobra.Command {
	var asJSON, undo bool
	cmd := &cobra.Command{
		Use:   "prepare-downgrade",
		Short: "📦 keep synced links safe before installing a release without symlink sync",
		Long: "Writes the identical .devboxlink file beside every synced link. Releases up to v2.6.3\n" +
			"see only files: without this step their next sync deletes your links on every box.\n" +
			"Run it with the daemon stopped, on every box you downgrade.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := config.Dir()
			if err != nil {
				return err
			}
			if pid, running := runningPid(dir); running {
				return fmt.Errorf("the daemon is running (pid %d); nothing was changed\nnext (recommended): devbox stop, then run this again\nor leave this version installed", pid)
			}
			all, err := prepareMounts(cmd.Context(), dir, undo)
			if err != nil {
				return err
			}
			failed := false
			for _, m := range all {
				failed = failed || m.Error != "" || len(m.Failed) > 0
			}
			out := cmd.OutOrStdout()
			if asJSON {
				if err := writeJSON(out, all); err != nil {
					return err
				}
			} else {
				for _, m := range all {
					if undo {
						fmt.Fprintf(out, "%s -> %s: %d stub file(s) removed\n", m.Share, m.Local, len(m.Removed))
					} else {
						fmt.Fprintf(out, "%s -> %s: %d link(s) ready\n", m.Share, m.Local, len(m.Ready))
					}
					for _, f := range m.Failed {
						fmt.Fprintf(out, "  ❌ %s\n", f)
					}
					if m.Error != "" {
						fmt.Fprintf(out, "  ❌ %s\n", m.Error)
					}
				}
			}
			if failed && undo {
				return fmt.Errorf("some stub files were kept; see above")
			}
			if failed {
				return fmt.Errorf("not safe to downgrade yet\nnext (recommended): fix what is listed above (is the hub reachable?) and run this again\nor stay on this version, and run devbox links prepare-downgrade --undo to remove any stub files already written")
			}
			if !asJSON && !undo {
				fmt.Fprintln(out, "\n✅ verified. Do this on every box before installing the old release there.\n"+
					"next (recommended): install the old release now, without starting this version again\n"+
					"or, staying on this version: devbox links prepare-downgrade --undo\n"+
					"note: releases without symlink sync also write through symlinked directories")
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit machine-readable JSON")
	cmd.Flags().BoolVar(&undo, "undo", false, "remove the stub files again (staying on this version)")
	return cmd
}

// prepareMounts writes (or with undo removes) the stub files of every mount.
func prepareMounts(ctx context.Context, dir string, undo bool) ([]mountDowngrade, error) {
	d, err := config.LoadDaemon(dir)
	if err != nil {
		return nil, err
	}
	scan, err := newLinkScan(dir)
	if err != nil {
		return nil, err
	}
	all := []mountDowngrade{}
	for _, m := range d.Mounts {
		all = append(all, prepareMount(ctx, d, scan, m, undo))
	}
	return all, nil
}

func prepareMount(ctx context.Context, d config.Daemon, scan linkScan, m config.Mount, undo bool) mountDowngrade {
	md := mountDowngrade{Share: m.Share, Local: m.Local}
	ig, err := scan.ignore(m)
	if err == nil && undo {
		var kept []string
		md.Removed, kept, err = syncer.UndoDowngrade(m.Local, ig, scan.guard)
		for _, p := range kept {
			md.Failed = append(md.Failed, p+": changed since it was written, so it was kept. next (recommended): compare it with the link, then delete the one you do not want")
		}
	} else if err == nil {
		// Pinned mounts too: the old release ignores the pin and syncs the
		// head. An unreachable hub fails the preparation.
		c := transport.New(m.Hub)
		c.SetBearer(d.Bearer)
		md.Downgrade, err = syncer.PrepareDowngrade(c.WithContext(ctx), m.Local, m.Share, m.Subpath, ig, scan.guard)
	}
	if err != nil {
		md.Error = err.Error()
	}
	return md
}

// problem is why the mount is not ready, or "".
func (m mountDowngrade) problem() string {
	if m.Error != "" {
		return m.Error
	}
	return strings.Join(m.Failed, "; ")
}

// checkMount is why a prepared mount is not safe any more, or "". It writes
// nothing: it runs before the user has agreed to anything.
func checkMount(ctx context.Context, d config.Daemon, scan linkScan, m config.Mount) string {
	ig, err := scan.ignore(m)
	if err != nil {
		return err.Error()
	}
	c := transport.New(m.Hub)
	c.SetBearer(d.Bearer)
	problems, err := syncer.CheckDowngrade(c.WithContext(ctx), m.Local, m.Share, m.Subpath, ig, scan.guard)
	if err != nil {
		return err.Error()
	}
	if len(problems) > 0 {
		return strings.Join(problems, "; ")
	}
	if missing, err := scan.missingStubs(m); err != nil {
		return err.Error()
	} else if len(missing) > 0 {
		return "stub files are missing: " + strings.Join(missing, ", ")
	}
	return ""
}

// unpreparedMounts names the mounts of the configuration in dir whose links an
// old daemon would delete or write through. The marker alone is not proof: the
// hub may have gained files under a link since, so prepared mounts are checked
// again against its head.
func unpreparedMounts(ctx context.Context, dir string) (left []string, _ error) {
	d, err := config.LoadDaemon(dir)
	if err != nil || len(d.Mounts) == 0 {
		return nil, err
	}
	scan, err := newLinkScan(dir)
	if err != nil {
		return nil, err
	}
	for _, m := range d.Mounts {
		if !syncer.KeepsStubs(m.Local) {
			left = append(left, m.Local)
		} else if why := checkMount(ctx, d, scan, m); why != "" {
			left = append(left, m.Local+": "+why)
		}
	}
	return left, nil
}
