package upgrade

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// App is what a program plugs into the shared "upgrade" command.
type App struct {
	Program string // "devbox" or "devbox-hub"
	Current string // this build's version
	Schema  int    // newest hub database version this build opens; 0 for the client

	// Restart restarts the installed background service on the given version and
	// verifies it. An error means it did not come back. The note says what
	// happened, or how to restart by hand.
	Restart func(ctx context.Context, target, version string) (note string, err error)
	// Advice is printed before the confirmation; when set, the default is No.
	Advice func() string
	// AllowStaged vetoes installing a downloaded binary.
	AllowStaged func(ctx context.Context, st Staged) error
	// AllowPrevious vetoes restoring the previous binary.
	AllowPrevious func(p Previous) error

	// Test seams; zero values mean the real executable and terminal.
	Target string
	TTY    func() bool
}

type result struct {
	Program         string `json:"program"`
	Current         string `json:"current"`
	Latest          string `json:"latest,omitempty"`
	UpdateAvailable bool   `json:"update_available"`
	Action          string `json:"action"` // checked | up-to-date | upgraded | rolled-back | cancelled
	Note            string `json:"note,omitempty"`
}

type flags struct {
	check, rollback, yes, asJSON bool
	version, releaseURL          string
}

// Command builds "<program> upgrade".
func Command(a App) *cobra.Command {
	var f flags
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "⬆️  upgrade " + a.Program + " to a checksum-verified release (with rollback)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			r, err := a.run(cmd, f)
			if err != nil {
				if !strings.Contains(err.Error(), "Options:") {
					err = fmt.Errorf("%w\nOptions: [1 recommended] fix the cause and rerun %s upgrade; [2] pick a release with --version vX.Y.Z or --release-url URL; [3] keep the current version", err, a.Program)
				}
				return err
			}
			if f.asJSON {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				return enc.Encode(r)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&f.check, "check", false, "only report whether a newer release exists")
	cmd.Flags().StringVar(&f.version, "version", "", "install this release (vX.Y.Z), including an older one")
	cmd.Flags().StringVar(&f.releaseURL, "release-url", "", "release download base (or DEVBOX_RELEASE_URL)")
	cmd.Flags().BoolVar(&f.rollback, "rollback", false, "restore the binary replaced by the last upgrade")
	cmd.Flags().BoolVarP(&f.yes, "yes", "y", false, "do not ask for confirmation")
	cmd.Flags().BoolVar(&f.asJSON, "json", false, "emit machine-readable JSON")
	return cmd
}

func (a App) run(cmd *cobra.Command, f flags) (result, error) {
	ctx, cancel := context.WithTimeout(cmd.Context(), 15*time.Minute)
	defer cancel()
	r := result{Program: a.Program, Current: a.Current}
	out := cmd.OutOrStdout()
	if f.asJSON {
		out = io.Discard
	}
	say := func(format string, args ...any) { fmt.Fprintf(out, format+"\n", args...) }
	done := func(action, note string) (result, error) {
		r.Action, r.Note = action, note
		say("%s", note)
		return r, nil
	}

	if f.rollback && (f.check || f.version != "") {
		return r, errors.New("--rollback cannot be combined with --check or --version")
	}
	if f.version != "" {
		if !IsRelease(f.version) {
			return r, fmt.Errorf("--version must look like v1.2.3, got %q", f.version)
		}
		f.version = "v" + strings.TrimPrefix(f.version, "v")
	}
	target := a.Target
	if target == "" {
		var err error
		if target, err = Executable(); err != nil {
			return r, err
		}
	}
	if f.rollback {
		return a.rollback(ctx, cmd, f, target, out)
	}

	src := NewSource(VersionURL(ReleaseURL(f.releaseURL), f.version), a.Program)
	latest, known, err := src.Version(ctx)
	if err != nil {
		return r, err
	}
	// Without a VERSION asset, the only safe thing to learn before downloading
	// is whether the release holds the very bytes already installed.
	same := false
	if !known {
		want, err := src.Checksum(ctx)
		if err != nil {
			return r, err
		}
		got, err := FileSHA256(target)
		if err != nil {
			return r, err
		}
		if same = got == want; same {
			latest, known = a.Current, true
		}
	}
	if known {
		r.Latest = latest
		c, ok := Compare(latest, a.Current)
		r.UpdateAvailable = !same && (ok && c > 0 || !ok && latest != a.Current)
	}

	if f.check {
		switch {
		case !known:
			return done("checked", fmt.Sprintf("%s %s: this release does not state its version and differs from the installed binary.\nOptions: [1 recommended] %s upgrade (downloads, verifies and shows the version before asking); [2] keep the current version", a.Program, a.Current, a.Program))
		case r.UpdateAvailable:
			return done("checked", fmt.Sprintf("%s %s is available (installed: %s).\nOptions: [1 recommended] %s upgrade; [2] keep the current version", a.Program, latest, a.Current, a.Program))
		}
		return done("checked", fmt.Sprintf("%s %s is up to date (release: %s).", a.Program, a.Current, latest))
	}
	if same {
		return done("up-to-date", fmt.Sprintf("%s %s is already installed.", a.Program, a.Current))
	}
	if known && f.version == "" {
		if c, ok := Compare(latest, a.Current); latest == a.Current || ok && c <= 0 {
			return done("up-to-date", newerNote(a.Program, a.Current, latest, c))
		}
	}

	say("⬇️  downloading %s from %s", src.Asset(), src.Base)
	st, err := src.Stage(ctx, target)
	if err != nil {
		return r, err
	}
	defer st.Remove()
	r.Latest = st.Version
	if f.version != "" {
		if c, ok := Compare(st.Version, f.version); !ok || c != 0 {
			return r, fmt.Errorf("asked for %s but the release holds %s, refusing to install", f.version, st.Version)
		}
	} else if c, ok := Compare(st.Version, a.Current); st.Version == a.Current || ok && c <= 0 {
		r.UpdateAvailable = false
		return done("up-to-date", newerNote(a.Program, a.Current, st.Version, c))
	}
	say("🔐 checksum verified: %s %s", a.Program, st.Version)
	if a.AllowStaged != nil {
		if err := a.AllowStaged(ctx, st); err != nil {
			return r, err
		}
	}
	if ok, err := a.confirm(cmd, f, out, fmt.Sprintf("replace %s %s with %s", a.Program, a.Current, st.Version)); err != nil {
		return r, err
	} else if !ok {
		return done("cancelled", "Nothing changed.")
	}
	if err := Install(runtime.GOOS, target, st.Path, Previous{Version: a.Current, Schema: a.Schema}); err != nil {
		return r, err
	}
	say("✅ installed %s (previous kept at %s)", st.Version, PreviousPath(target))
	note, err := a.Restart(ctx, target, st.Version)
	if err != nil {
		return r, a.undo(ctx, target, st.Version, err)
	}
	return done("upgraded", note)
}

func newerNote(program, current, latest string, c int) string {
	if c < 0 {
		return fmt.Sprintf("%s %s is newer than the release (%s); not downgrading.\nOptions: [1 recommended] keep the current version; [2] %s upgrade --version %s", program, current, latest, program, latest)
	}
	return fmt.Sprintf("%s %s is up to date.", program, current)
}

// undo restores the previous binary after the service failed to come back.
func (a App) undo(ctx context.Context, target, failed string, cause error) error {
	manual := fmt.Sprintf("the service did not come back on %s: %v", failed, cause)
	if a.AllowPrevious != nil {
		p, err := ReadPrevious(target)
		if err == nil {
			err = a.AllowPrevious(p)
		}
		if err != nil {
			return fmt.Errorf("%s\nNot rolled back automatically: %w", manual, err)
		}
	}
	st, err := StagePrevious(ctx, runtime.GOOS, target, a.Program)
	if err == nil {
		defer st.Remove()
		err = swap(runtime.GOOS, target, st.Path)
	}
	if err != nil {
		return fmt.Errorf("%s\nROLLBACK FAILED: %w\nOptions: [1 recommended] copy %s over %s and restart the service; [2] reinstall with install.sh", manual, err, PreviousPath(target), target)
	}
	// .previous now holds the failed build; keep its record truthful.
	b, _ := json.Marshal(Previous{Version: failed})
	_ = os.WriteFile(previousMeta(target), b, 0o644)
	note, rerr := a.Restart(ctx, target, st.Version)
	if rerr != nil {
		return fmt.Errorf("%s\nrolled back to %s, but the service still does not answer: %w\nOptions: [1 recommended] check the service logs; [2] run %s in the foreground to see the error", manual, st.Version, rerr, a.Program)
	}
	return fmt.Errorf("%s\nrolled back to %s automatically. %s\nOptions: [1 recommended] check the service logs before retrying; [2] keep %s", manual, st.Version, note, st.Version)
}

func (a App) rollback(ctx context.Context, cmd *cobra.Command, f flags, target string, out io.Writer) (result, error) {
	r := result{Program: a.Program, Current: a.Current}
	p, err := ReadPrevious(target)
	if err != nil {
		return r, err
	}
	if a.AllowPrevious != nil {
		if err := a.AllowPrevious(p); err != nil {
			return r, err
		}
	}
	st, err := StagePrevious(ctx, runtime.GOOS, target, a.Program)
	if err != nil {
		return r, err
	}
	defer st.Remove()
	r.Latest = st.Version
	if ok, err := a.confirm(cmd, f, out, fmt.Sprintf("roll %s back from %s to %s", a.Program, a.Current, st.Version)); err != nil {
		return r, err
	} else if !ok {
		r.Action, r.Note = "cancelled", "Nothing changed."
		fmt.Fprintln(out, r.Note)
		return r, nil
	}
	if err := Install(runtime.GOOS, target, st.Path, Previous{Version: a.Current, Schema: a.Schema}); err != nil {
		return r, err
	}
	fmt.Fprintf(out, "↩️  restored %s\n", st.Version)
	note, err := a.Restart(ctx, target, st.Version)
	if err != nil {
		return r, fmt.Errorf("restored %s, but the service did not come back: %w\nOptions: [1 recommended] check the service logs; [2] %s upgrade --rollback to return to %s", st.Version, err, a.Program, a.Current)
	}
	r.Action, r.Note = "rolled-back", note
	fmt.Fprintln(out, note)
	return r, nil
}

func (a App) confirm(cmd *cobra.Command, f flags, out io.Writer, what string) (bool, error) {
	if a.Advice != nil {
		fmt.Fprintln(out, a.Advice())
	}
	if f.yes {
		return true, nil
	}
	tty := a.TTY
	if tty == nil {
		tty = func() bool {
			st, err := os.Stdin.Stat()
			return err == nil && st.Mode()&os.ModeCharDevice != 0
		}
	}
	noPrompt := func() error {
		extra := ""
		if a.Advice != nil {
			extra = "\n" + a.Advice()
		}
		return fmt.Errorf("confirmation needed to %s, and there is no prompt here%s\nOptions: [1 recommended] rerun in a terminal; [2] add --yes; [3] keep the current version", what, extra)
	}
	if f.asJSON || !tty() {
		return false, noPrompt()
	}
	if a.Advice != nil {
		fmt.Fprintf(out, "About to %s.\n  [1] cancel and back up first (recommended, press Enter)\n  [2] type yes: I have a backup, continue\n> ", what)
	} else {
		fmt.Fprintf(out, "About to %s.\n  [1] continue (recommended, press Enter)\n  [2] type n to cancel\n> ", what)
	}
	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && line == "" { // /dev/null looks like a terminal but is not
		return false, noPrompt()
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if a.Advice != nil {
		return answer == "yes" || answer == "2", nil
	}
	return answer == "" || answer == "y" || answer == "yes" || answer == "1", nil
}
