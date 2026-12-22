// Package upgrade replaces a devbox binary with a checksum-verified release
// asset, keeping the previous one for rollback.
package upgrade

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

// DefaultReleaseURL is the moving "latest" release, the same one install.sh uses.
const DefaultReleaseURL = "https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest"

const (
	maxSums    = 1 << 20
	maxVersion = 128
)

// maxBinary caps a downloaded binary (a var so tests can lower it).
var maxBinary int64 = 256 << 20

// ReleaseURL picks the release base: the flag, then DEVBOX_RELEASE_URL (as the
// installers honor it), then the public latest release.
func ReleaseURL(flag string) string {
	for _, s := range []string{flag, os.Getenv("DEVBOX_RELEASE_URL")} {
		if s != "" {
			return strings.TrimRight(s, "/")
		}
	}
	return DefaultReleaseURL
}

// VersionURL turns a "latest" release base into the base of one tagged release.
// A base that is not ".../latest" is used as given.
func VersionURL(base, version string) string {
	if p, ok := strings.CutSuffix(base, "/latest"); ok && version != "" {
		return p + "/" + version
	}
	return base
}

// Source is one release directory holding binaries, SHA256SUMS and VERSION.
type Source struct {
	Base, Program, GOOS, GOARCH string
}

// NewSource is the Source for this platform.
func NewSource(base, program string) Source {
	return Source{Base: base, Program: program, GOOS: runtime.GOOS, GOARCH: runtime.GOARCH}
}

// Asset is the release file name install.sh expects.
func (s Source) Asset() string {
	name := s.Program + "_" + s.GOOS + "_" + s.GOARCH
	if s.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func secureURL(u *url.URL) error {
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		h := u.Hostname()
		if ip := net.ParseIP(h); h == "localhost" || ip != nil && ip.IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("refusing %s://%s: releases must be fetched over https (http is allowed only on loopback)", u.Scheme, u.Host)
}

var errNotPublished = errors.New("not published")

func (s Source) get(ctx context.Context, name string) (io.ReadCloser, error) {
	u, err := url.Parse(s.Base + "/" + name)
	if err != nil {
		return nil, err
	}
	if err := secureURL(u); err != nil {
		return nil, err
	}
	hc := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return secureURL(r.URL)
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", name, err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("fetch %s: %w (status 404)", name, errNotPublished)
		}
		return nil, fmt.Errorf("fetch %s: status %d", name, resp.StatusCode)
	}
	return resp.Body, nil
}

func (s Source) small(ctx context.Context, name string, limit int64) ([]byte, error) {
	rc, err := s.get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = fmt.Errorf("%s is larger than %d bytes", name, limit)
	}
	return b, err
}

// Version reads the release's VERSION asset. ok is false for a release that
// does not publish one.
func (s Source) Version(ctx context.Context) (string, bool, error) {
	b, err := s.small(ctx, "VERSION", maxVersion)
	if errors.Is(err, errNotPublished) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	v := strings.TrimSpace(string(b))
	if v == "" || strings.ContainsAny(v, " \t\r\n") {
		return "", false, nil
	}
	return v, true, nil
}

// Checksum returns the asset's SHA-256 from SHA256SUMS. It is required.
func (s Source) Checksum(ctx context.Context) (string, error) {
	b, err := s.small(ctx, "SHA256SUMS", maxSums)
	if err != nil {
		return "", fmt.Errorf("no usable SHA256SUMS, refusing to install: %w", err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && strings.TrimPrefix(f[1], "*") == s.Asset() {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("%s is not listed in SHA256SUMS, refusing to install", s.Asset())
}

// FileSHA256 hashes a local file.
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Staged is a verified binary waiting beside its target.
type Staged struct{ Path, Version string }

// Remove discards the staged file (a no-op once installed).
func (s Staged) Remove() { _ = os.Remove(s.Path) }

func tempBinary(target, goos string) (*os.File, error) {
	pattern := ".devbox-upgrade-*"
	if goos == "windows" {
		pattern += ".exe"
	}
	f, err := os.CreateTemp(filepath.Dir(target), pattern)
	if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
		return nil, fmt.Errorf("cannot write to %s: %w\nOptions: [1 recommended] rerun this command with sudo (Windows: an elevated terminal); [2] reinstall into a directory you own (install.sh --bin-dir ~/.local/bin); [3] keep the current version", filepath.Dir(target), err)
	}
	return f, err
}

// fill writes r into a new temp file beside target, giving it target's mode.
func fill(target, goos string, r io.Reader) (path, sum string, err error) {
	st, err := os.Stat(target)
	if err != nil {
		return "", "", err
	}
	f, err := tempBinary(target, goos)
	if err != nil {
		return "", "", err
	}
	defer func() {
		if e := f.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = os.Remove(f.Name())
			path = ""
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(r, maxBinary+1))
	if err != nil {
		return "", "", fmt.Errorf("download interrupted: %w", err)
	}
	if n > maxBinary {
		return "", "", fmt.Errorf("download is larger than %d bytes, refusing to install", maxBinary)
	}
	if err = f.Chmod(st.Mode() & (fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid)); err != nil && goos != "windows" {
		return "", "", err
	}
	if err = f.Sync(); err != nil {
		return "", "", err
	}
	return f.Name(), hex.EncodeToString(h.Sum(nil)), nil
}

// BinaryVersion runs "<path> version" and returns what it reports.
func BinaryVersion(ctx context.Context, path, program string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var out []byte
	var err error
	for range 20 {
		out, err = exec.CommandContext(ctx, path, "version").Output()
		// A concurrent fork can hold the just-written file open for a moment.
		if !errors.Is(err, syscall.ETXTBSY) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		return "", fmt.Errorf("the new binary does not run on this machine: %w", err)
	}
	f := strings.Fields(string(out))
	if len(f) != 2 || f[0] != program {
		return "", fmt.Errorf("the new binary is not %s (version printed %q)", program, strings.TrimSpace(string(out)))
	}
	return f[1], nil
}

// Stage downloads the asset beside target, verifies its checksum and only then
// runs it to learn its version.
func (s Source) Stage(ctx context.Context, target string) (Staged, error) {
	want, err := s.Checksum(ctx)
	if err != nil {
		return Staged{}, err
	}
	rc, err := s.get(ctx, s.Asset())
	if err != nil {
		return Staged{}, err
	}
	defer rc.Close()
	path, got, err := fill(target, s.GOOS, rc)
	if err != nil {
		return Staged{}, err
	}
	st := Staged{Path: path}
	if got != want {
		st.Remove()
		return Staged{}, fmt.Errorf("checksum mismatch for %s (expected %s, got %s), refusing to install", s.Asset(), want, got)
	}
	if st.Version, err = BinaryVersion(ctx, path, s.Program); err != nil {
		st.Remove()
		return Staged{}, err
	}
	return st, nil
}

// Previous describes the binary kept beside the target for rollback. Schema is
// the newest hub database version it can open (0 for the client).
type Previous struct {
	Version string `json:"version"`
	Schema  int    `json:"schema,omitempty"`
}

// PreviousPath is where the replaced binary is kept.
func PreviousPath(target string) string { return target + ".previous" }

func previousMeta(target string) string { return PreviousPath(target) + ".json" }

// ReadPrevious reports what --rollback would restore.
func ReadPrevious(target string) (Previous, error) {
	var p Previous
	if _, err := os.Stat(PreviousPath(target)); err != nil {
		return p, fmt.Errorf("no previous version to roll back to (%w)\nOptions: [1 recommended] install a chosen release with upgrade --version vX.Y.Z; [2] keep the current version", err)
	}
	b, err := os.ReadFile(previousMeta(target))
	if errors.Is(err, fs.ErrNotExist) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(b, &p)
}

// Install moves staged over target, keeping the old binary as .previous.
func Install(goos, target, staged string, old Previous) error {
	if err := swap(goos, target, staged); err != nil {
		return err
	}
	b, _ := json.Marshal(old)
	if err := os.WriteFile(previousMeta(target), b, 0o644); err != nil {
		return fmt.Errorf("installed, but could not record the previous version: %w", err)
	}
	return nil
}

func swap(goos, target, staged string) error {
	prev := PreviousPath(target)
	if goos == "windows" {
		// A running .exe cannot be overwritten or deleted, only renamed aside.
		if stale, err := filepath.Glob(prev + ".old-*"); err == nil {
			for _, p := range stale {
				_ = os.Remove(p) // one still running stays for next time
			}
		}
		if err := os.Remove(prev); err != nil && !errors.Is(err, fs.ErrNotExist) {
			if err := os.Rename(prev, fmt.Sprintf("%s.old-%d", prev, time.Now().UnixNano())); err != nil {
				return err
			}
		}
		if err := os.Rename(target, prev); err != nil {
			return err
		}
		if err := os.Rename(staged, target); err != nil {
			if back := os.Rename(prev, target); back != nil {
				return fmt.Errorf("%w; restoring also failed: %v; rename %s back to %s by hand", err, back, prev, target)
			}
			return err
		}
		return nil
	}
	// Elsewhere copy the old binary out, so target never disappears.
	tmp := prev + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Link(target, tmp); err != nil {
		f, err := os.Open(target)
		if err != nil {
			return err
		}
		path, _, err := fill(target, goos, f)
		f.Close()
		if err != nil {
			return err
		}
		tmp = path
	}
	if err := os.Rename(tmp, prev); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(staged, target)
}

// StagePrevious copies .previous to a temp file and checks that it still runs.
func StagePrevious(ctx context.Context, goos, target, program string) (Staged, error) {
	f, err := os.Open(PreviousPath(target))
	if err != nil {
		return Staged{}, err
	}
	defer f.Close()
	path, _, err := fill(target, goos, f)
	if err != nil {
		return Staged{}, err
	}
	st := Staged{Path: path}
	if st.Version, err = BinaryVersion(ctx, path, program); err != nil {
		st.Remove()
		return Staged{}, err
	}
	return st, nil
}

// Executable is the running binary with symlinks resolved.
func Executable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(exe)
}
