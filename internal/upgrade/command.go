package upgrade

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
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
	// happened, or how to restart by hand. Used when Begin is nil.
	Restart func(ctx context.Context, target, version string) (note string, err error)
	// Begin brackets the swap for programs that must stop their service and save
	// data first. old describes the binary being replaced.
	Begin func(ctx context.Context, target string, old Previous) (Change, error)
	// Advice is printed before the confirmation; when set, the default is No.
	Advice func(target string) string
	// Preflight refuses, before anything is downloaded, what needs no execution;
	// to is the expected version, "" when unknown.
	Preflight func(ctx context.Context, target, to string, explicit bool) error
	// AllowStaged vetoes installing a downloaded binary; explicit means the user
	// named the version.
	AllowStaged func(ctx context.Context, target string, st *Staged, explicit bool) error
	// AllowPrevious vetoes a manual rollback to the previous binary.
	AllowPrevious func(ctx context.Context, target string, st *Staged) error
	// Caution returns a warning about moving to version, or "". One makes the
	// confirmation default to No.
	Caution func(version string) string
	// Gate refuses versions outright, whatever else was answered.
	Gate *Gate

	// Test seams; zero values mean the real executable and terminal.
	Target string
	TTY    func() bool
}

// Gate refuses a move to a release that would destroy data, until the machine is
// ready for it or the user passes the flag that names the consequence.
type Gate struct {
	Flag, Usage string
	Refuse      func(ctx context.Context, target, version string) error
}

func (a App) gate(ctx context.Context, f flags, target, version string) error {
	if a.Gate == nil || f.override || version == "" {
		return nil
	}
	return a.Gate.Refuse(ctx, target, version)
}

// Change is one binary replacement in progress.
type Change interface {
	// Start runs after a swap: start the service on version and verify it.
	Start(ctx context.Context, version string) (note string, err error)
	// Revert runs after a failed Start, before the old binary goes back: stop the
	// service and restore data. The note says what was restored.
	Revert(ctx context.Context) (note string, err error)
	// Abort restarts what Begin stopped when nothing was swapped.
	Abort(ctx context.Context)
	Close()
}

type restartOnly struct {
	a      App
	target string
}

func (r restartOnly) Start(ctx context.Context, v string) (string, error) {
	return r.a.Restart(ctx, r.target, v)
}
func (restartOnly) Revert(context.Context) (string, error) { return "", nil }
func (restartOnly) Abort(context.Context)                  {}
func (restartOnly) Close()                                 {}

func (a App) begin(ctx context.Context, target string) (Change, error) {
	if a.Begin == nil {
		return restartOnly{a, target}, nil
	}
	return a.Begin(ctx, target, Previous{Version: a.Current, Schema: a.Schema})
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
	override                     bool // passes the Gate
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
	if a.Gate != nil {
		cmd.Flags().BoolVar(&f.override, a.Gate.Flag, false, a.Gate.Usage)
	}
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
	// Run as the kept copy (after a cut-off swap, or a downgrade to a release
	// without this command), act on the real path.
	target, fromKept := strings.CutSuffix(target, ".previous")
	if !f.check {
		release, err := Lock(target)
		if err != nil {
			return r, err
		}
		defer release()
	}
	if f.rollback {
		// From the kept copy, what is being replaced is the installed binary, not
		// this one. If it cannot say, record nothing rather than our own version.
		if _, err := os.Stat(target); fromKept && err == nil {
			a.Current, _ = BinaryVersion(ctx, target, a.Program)
			r.Current = a.Current
		}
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
			return done("checked", fmt.Sprintf("%s %s: this release does not state its version and differs from the installed binary.\nOptions: [1 recommended] %s upgrade (downloads, verifies the checksum and asks before running it); [2] keep the current version", a.Program, a.Current, a.Program))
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

	if f.version != "" && known && !same {
		if c, ok := Compare(latest, f.version); !ok || c != 0 {
			return r, fmt.Errorf("asked for %s but the release says it is %s, refusing to install", f.version, latest)
		}
	}
	if a.Preflight != nil {
		to := f.version
		if to == "" && known {
			to = latest
		}
		if err := a.Preflight(ctx, target, to, f.version != ""); err != nil {
			return r, err
		}
	}
	say("⬇️  downloading %s from %s", src.Asset(), redact(src.Base))
	st, err := src.Stage(ctx, target)
	if err != nil {
		return r, err
	}
	defer st.Remove()
	say("🔐 checksum verified: %s", src.Asset())
	// Nothing downloaded runs before this answer.
	to := f.version
	if to == "" && known {
		to = latest
	}
	if to == "" {
		to = "this download (the release does not state its version)"
	}
	expected := f.version
	if expected == "" && known {
		expected = latest
	}
	if err := a.gate(ctx, f, target, expected); err != nil {
		return r, err
	}
	warned := a.caution(expected)
	if ok, err := a.confirm(cmd, f, out, target, warned, fmt.Sprintf("replace %s %s with %s (this runs the downloaded binary to check it)", a.Program, a.Current, to)); err != nil {
		return r, err
	} else if !ok {
		return done("cancelled", "Nothing changed.")
	}
	if err := st.Probe(ctx, a.Program); err != nil {
		return r, err
	}
	r.Latest = st.Version
	if _, ok := parseVersion(st.Version); !ok {
		return r, fmt.Errorf("the new binary reports %q, which is not a version that can be compared, refusing to install", st.Version)
	}
	if f.version != "" {
		if c, _ := Compare(st.Version, f.version); c != 0 {
			return r, fmt.Errorf("asked for %s but the release holds %s, refusing to install", f.version, st.Version)
		}
	} else if c, ok := Compare(st.Version, a.Current); st.Version == a.Current || ok && c <= 0 {
		r.UpdateAvailable = false
		return done("up-to-date", newerNote(a.Program, a.Current, st.Version, c))
	}
	if c, ok := Compare(st.Version, a.Current); ok && c > 0 {
		r.UpdateAvailable = true // the release did not say before
	}
	if c, ok := Compare(st.Version, latest); known && st.Version != latest && (!ok || c != 0) {
		return r, fmt.Errorf("the release says it is %s but the binary reports %s, refusing to install", latest, st.Version)
	}
	if err := a.gate(ctx, f, target, st.Version); err != nil {
		return r, err
	}
	if warned == "" {
		if w := a.caution(st.Version); w != "" {
			if ok, err := a.confirm(cmd, f, out, target, w, "install "+st.Version); err != nil {
				return r, err
			} else if !ok {
				return done("cancelled", "Nothing changed.")
			}
		}
	}
	if a.AllowStaged != nil {
		if err := a.AllowStaged(ctx, target, &st, f.version != ""); err != nil {
			return r, err
		}
	}

	defer holdSignals()()
	ch, err := a.begin(ctx, target)
	if err != nil {
		return r, err
	}
	defer ch.Close()
	if runtime.GOOS == "windows" {
		fmt.Fprintln(out, "Note: "+RecoveryHint(target))
	}
	if err := Install(runtime.GOOS, target, st.Path, Previous{Version: a.Current, Schema: a.Schema}); err != nil {
		ch.Abort(ctx)
		return r, err
	}
	say("✅ installed %s (previous kept at %s)", st.Version, PreviousPath(target))
	note, err := ch.Start(ctx, st.Version)
	if err != nil {
		return r, a.undo(ctx, ch, target, st, err)
	}
	return done("upgraded", note)
}

// holdSignals keeps an interrupt from leaving a service stopped half way.
func holdSignals() func() {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
	signal.Ignore(signals...)
	return func() { signal.Reset(signals...) }
}

func newerNote(program, current, latest string, c int) string {
	if c < 0 {
		return fmt.Sprintf("%s %s is newer than the release (%s); not downgrading.\nOptions: [1 recommended] keep the current version; [2] %s upgrade --version %s", program, current, latest, program, latest)
	}
	return fmt.Sprintf("%s %s is up to date.", program, current)
}

// undo restores the previous binary after the service failed to come back.
func (a App) undo(ctx context.Context, ch Change, target string, failed Staged, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	manual := fmt.Sprintf("the service did not come back on %s: %v", failed.Version, cause)
	restored, err := ch.Revert(ctx)
	if err != nil {
		return fmt.Errorf("%s\nNot rolled back automatically: %w", manual, err)
	}
	st, err := StagePrevious(runtime.GOOS, target)
	if err == nil {
		defer st.Remove()
		err = swap(runtime.GOOS, target, st.Path)
	}
	if err != nil {
		return fmt.Errorf("%s\n%s\nROLLBACK FAILED: %w\nOptions: [1 recommended] copy %s over %s and restart the service; [2] reinstall with install.sh", manual, restored, err, PreviousPath(target), target)
	}
	// .previous now holds the failed build; keep its record truthful.
	writePrevious(target, Previous{Version: failed.Version, Schema: failed.Schema})
	note, rerr := ch.Start(ctx, a.Current)
	if rerr != nil {
		return fmt.Errorf("%s\nrolled back to %s, but the service still does not answer: %w\n%s\nOptions: [1 recommended] check the service logs; [2] run %s in the foreground to see the error", manual, a.Current, rerr, restored, a.Program)
	}
	return fmt.Errorf("%s\nrolled back to %s automatically. %s %s\nOptions: [1 recommended] check the service logs before retrying; [2] keep %s", manual, a.Current, restored, note, a.Current)
}

func (a App) rollback(ctx context.Context, cmd *cobra.Command, f flags, target string, out io.Writer) (result, error) {
	r := result{Program: a.Program, Current: a.Current}
	if recovered, err := Recover(runtime.GOOS, target); err != nil {
		return r, err
	} else if recovered {
		r.Action, r.Note = "rolled-back", "Nothing was at "+target+"; the previous binary is back in place. Restart the service."
		fmt.Fprintln(out, r.Note)
		return r, nil
	}
	p, err := ReadPrevious(target)
	if err != nil {
		return r, err
	}
	if a.Preflight != nil {
		if err := a.Preflight(ctx, target, p.Version, true); err != nil {
			return r, err
		}
	}
	st, err := StagePrevious(runtime.GOOS, target)
	if err != nil {
		return r, err
	}
	defer st.Remove()
	to := p.Version
	if to == "" {
		to = "the previous binary"
	}
	if err := a.gate(ctx, f, target, p.Version); err != nil {
		return r, err
	}
	warned := a.caution(p.Version)
	if ok, err := a.confirm(cmd, f, out, target, warned, fmt.Sprintf("roll %s back from %s to %s (this runs the kept binary to check it)", a.Program, a.Current, to)); err != nil {
		return r, err
	} else if !ok {
		r.Action, r.Note = "cancelled", "Nothing changed."
		fmt.Fprintln(out, r.Note)
		return r, nil
	}
	if err := st.Probe(ctx, a.Program); err != nil {
		return r, err
	}
	r.Latest = st.Version
	if err := a.gate(ctx, f, target, st.Version); err != nil {
		return r, err
	}
	if warned == "" {
		if w := a.caution(st.Version); w != "" {
			if ok, err := a.confirm(cmd, f, out, target, w, "roll back to "+st.Version); err != nil {
				return r, err
			} else if !ok {
				r.Action, r.Note = "cancelled", "Nothing changed."
				fmt.Fprintln(out, r.Note)
				return r, nil
			}
		}
	}
	if a.AllowPrevious != nil {
		if err := a.AllowPrevious(ctx, target, &st); err != nil {
			return r, err
		}
	}
	defer holdSignals()()
	ch, err := a.begin(ctx, target)
	if err != nil {
		return r, err
	}
	defer ch.Close()
	if runtime.GOOS == "windows" {
		fmt.Fprintln(out, "Note: "+RecoveryHint(target))
	}
	if err := Install(runtime.GOOS, target, st.Path, Previous{Version: a.Current, Schema: a.Schema}); err != nil {
		ch.Abort(ctx)
		return r, err
	}
	fmt.Fprintf(out, "↩️  restored %s\n", st.Version)
	note, err := ch.Start(ctx, st.Version)
	if err != nil {
		// Put back what was working: the older binary may not even have this command.
		return r, a.undo(ctx, ch, target, st, err)
	}
	r.Action, r.Note = "rolled-back", note
	fmt.Fprintln(out, note)
	return r, nil
}

func (a App) caution(version string) string {
	if a.Caution == nil || version == "" {
		return ""
	}
	return a.Caution(version)
}

func (a App) confirm(cmd *cobra.Command, f flags, out io.Writer, target, warning, what string) (bool, error) {
	advice := warning
	if a.Advice != nil {
		advice = strings.TrimSpace(a.Advice(target) + "\n" + warning)
	}
	if advice != "" {
		fmt.Fprintln(out, advice)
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
		if advice != "" {
			extra = "\n" + advice
		}
		return fmt.Errorf("confirmation needed to %s, and there is no prompt here%s\nOptions: [1 recommended] rerun in a terminal; [2] add --yes; [3] keep the current version", what, extra)
	}
	if f.asJSON || !tty() {
		return false, noPrompt()
	}
	if advice != "" {
		fmt.Fprintf(out, "About to %s.\n  [1] cancel and prepare first (recommended, press Enter)\n  [2] type yes: I have read the note above, continue\n> ", what)
	} else {
		fmt.Fprintf(out, "About to %s.\n  [1] continue (recommended, press Enter)\n  [2] type n to cancel\n> ", what)
	}
	line, err := bufio.NewReader(cmd.InOrStdin()).ReadString('\n')
	if err != nil && line == "" { // /dev/null looks like a terminal but is not
		return false, noPrompt()
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	if advice != "" {
		return answer == "yes" || answer == "2", nil
	}
	return answer == "" || answer == "y" || answer == "yes" || answer == "1", nil
}
