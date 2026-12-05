package dashboard

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

type HubURL struct {
	Label       string `json:"label"`
	URL         string `json:"url"`
	Recommended bool   `json:"recommended"`
}
type AdminOptions struct {
	Disabled    bool
	AllowTagged bool // Tagged nodes still require the explicit admin capability.
	AdminUsers  []string
	HubURLs     []HubURL
	Revoke      func(string) error
}

// ListenerOptions is trusted server configuration, never inferred from forwarded
// headers. WhoIs must use the embedded node that owns this listener.
type ListenerOptions struct {
	Tailnet bool
	// Disable implicit loopback trust for proxy deployments.
	UntrustedLoopback bool
	Hosts             []string // exact Host authorities, including port
	WhoIs             func(context.Context, string) (TailnetIdentity, error)
}

// AdminCapability is a Tailscale application capability granted to this hub.
const AdminCapability = "https://devbox.shoemoney.ai/cap/dashboard-admin"

type TailnetIdentity struct {
	Login                   string
	Tagged, Shared, Capable bool
}

func (d *Dashboard) ConfigureAdmin(o AdminOptions) { d.admin = o }

type accessKey struct{}
type accessInfo struct {
	admin         bool
	actor, reason string
}

func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
func (d *Dashboard) hasToken(r *http.Request) bool {
	if d.token == "" {
		return false
	}
	if tokenEqual(r.URL.Query().Get("token"), d.token) || (strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") && tokenEqual(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), d.token)) {
		return true
	}
	c, e := r.Cookie(dashCookie)
	return e == nil && tokenEqual(c.Value, d.token)
}
func validHost(r *http.Request, o ListenerOptions) bool {
	for _, h := range o.Hosts {
		if strings.EqualFold(r.Host, h) {
			return true
		}
	}
	// Without explicit hosts only literal loopback authorities are accepted. This
	// also makes a library-default dashboard safe against DNS rebinding.
	if len(o.Hosts) == 0 {
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			h = r.Host
		}
		return h == "localhost" || loopback(h)
	}
	return false
}
func (d *Dashboard) access(next http.Handler, o ListenerOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !validHost(r, o) {
			rejectHost(w, r, o)
			return
		}
		local := !o.Tailnet && !o.UntrustedLoopback && loopback(r.RemoteAddr)
		tok := d.hasToken(r)
		if !o.Tailnet && !tok && (d.token != "" || !local) {
			adminError(w, 401, "Dashboard token required. Open the dashboard URL with ?token=<dashboard token>.")
			return
		}
		if tok && r.URL.Query().Get("token") != "" {
			http.SetCookie(w, &http.Cookie{Name: dashCookie, Value: d.token, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode})
			if r.URL.Path == "/" {
				http.Redirect(w, r, "/", 303)
				return
			}
		}
		a := accessInfo{admin: true, actor: "dashboard token"}
		if local && !tok {
			a.actor = "loopback"
		}
		if o.Tailnet {
			a.admin = false
			a.reason = "Tailnet administration requires --dashboard-admin-user=<login> or the dashboard admin capability. Shared-in nodes cannot administer."
			if o.WhoIs != nil {
				who, err := o.WhoIs(r.Context(), r.RemoteAddr)
				if err == nil && !who.Shared {
					allowed := who.Capable
					for _, login := range d.admin.AdminUsers {
						if who.Login == login && !who.Tagged {
							allowed = true
						}
					}
					a.admin = allowed && ((!who.Tagged && who.Login != "") || (who.Tagged && d.admin.AllowTagged))
					a.actor = who.Login
				}
			}
			if d.token != "" && !tok {
				a.admin = false
				a.reason = "Dashboard token required for administration. Open the dashboard URL with ?token=<dashboard token>."
			}
		}
		if d.admin.Disabled {
			a.admin = false
			a.reason = "Dashboard administration is disabled. Restart with --dashboard-admin=true to enable it."
		}
		mutation := r.Method != "GET" && r.Method != "HEAD"
		if mutation {
			if !a.admin {
				adminError(w, 403, a.reason)
				return
			}
			origin := r.Header.Get("Origin")
			scheme := "http"
			if r.TLS != nil {
				scheme = "https"
			}
			// Absent Origin supports curl; browsers must use the exact same origin.
			if origin != "" && origin != scheme+"://"+r.Host {
				adminError(w, 403, "Cross-origin dashboard changes are refused. Reload the dashboard at its printed URL.")
				return
			}
			if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
				adminError(w, 403, "Cross-site dashboard changes are refused.")
				return
			}
			media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if media != "application/json" {
				adminError(w, 415, "Send Content-Type: application/json (including DELETE requests).")
				return
			}
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), accessKey{}, a)))
	})
}
func adminError(w http.ResponseWriter, code int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}
func (d *Dashboard) handleEnroll(w http.ResponseWriter, r *http.Request) {
	a, _ := r.Context().Value(accessKey{}).(accessInfo)
	pending, err := d.db.PendingEnrollments(time.Now().Unix())
	if err != nil {
		adminError(w, 500, "Could not read pending enrollments.")
		return
	}
	enabled := !d.admin.Disabled && len(d.admin.HubURLs) > 0
	reason := a.reason
	if !enabled && reason == "" {
		reason = "No hub URL is configured. Set --dashboard-public-url to a reachable hub API URL."
	}
	urls := d.admin.HubURLs
	if urls == nil {
		urls = []HubURL{}
	}
	shares, err := d.enrollmentShares()
	if err != nil {
		adminError(w, 500, "Could not read shares.")
		return
	}
	writeLiveJSON(w, map[string]any{"shares": shares, "enabled": enabled, "admin": a.admin, "reason": reason, "hub_urls": urls, "pending": pending})
}
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	_, e := rand.Read(b)
	return hex.EncodeToString(b), e
}
func (d *Dashboard) audit(r *http.Request, typ, device, id string) {
	a, _ := r.Context().Value(accessKey{}).(accessInfo)
	// Admin traffic is rare: write its audit synchronously so the bounded
	// transfer queue cannot drop it under load.
	d.storeActivity(Activity{TS: time.Now().UnixMilli(), Type: typ, Device: device, EnrollID: id, Actor: a.actor, Files: []File{}})
}
func (d *Dashboard) handleMint(w http.ResponseWriter, r *http.Request) {
	var req struct {
		HubURL string `json:"hub_url"`
		Share  string `json:"share"`
		Path   string `json:"path"`
		// AllowOutside acknowledges that the box opted in to folders outside ~/devbox.
		AllowOutside bool `json:"allow_outside"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		adminError(w, 400, "Send a hub_url from GET /api/enroll.")
		return
	}
	if dec.Decode(new(any)) != io.EOF {
		adminError(w, 400, "Send a single JSON object with hub_url.")
		return
	}
	chosen := ""
	for _, u := range d.admin.HubURLs {
		if req.HubURL == u.URL {
			chosen = u.URL
			break
		}
	}
	if chosen == "" {
		adminError(w, 400, "Choose an offered hub URL from GET /api/enroll.")
		return
	}
	if req.Share != "" {
		shares, err := d.enrollmentShares()
		if err != nil {
			adminError(w, 500, "Could not read shares.")
			return
		}
		found := false
		for _, share := range shares {
			if share.Name == req.Share {
				found = true
				break
			}
		}
		if !found || !enrollSharePattern.MatchString(req.Share) {
			adminError(w, 400, "Choose an existing share with a portable name (letters, digits, dots, underscores, hyphens).")
			return
		}
	}
	if !validEnrollPath(req.Path) || (req.Path != "" && req.Share == "") {
		adminError(w, 400, "Choose a share and a local directory: absolute or ~/ path using letters, digits, spaces, dots, underscores, hyphens and slashes only.")
		return
	}
	if e := meta.CheckSharePath(req.Path); e != nil {
		adminError(w, 400, e.Error())
		return
	}
	if !req.AllowOutside {
		if e := meta.CheckDestination(req.Path); e != nil {
			adminError(w, 400, e.Error())
			return
		}
	}
	d.mintMu.Lock()
	defer d.mintMu.Unlock()
	now := time.Now()
	if now.Sub(d.mintStart) >= time.Minute {
		d.mintStart = now
		d.mintCount = 0
	}
	if d.mintCount >= 10 {
		w.Header().Set("Retry-After", "60")
		adminError(w, 429, "Enrollment limit reached. Wait one minute, cancel unused enrollments, or use devbox-hub token on the hub.")
		return
	}
	token, e := randomHex(16)
	if e != nil {
		adminError(w, 500, "Could not create token.")
		return
	}
	id, e := randomHex(12)
	if e != nil {
		adminError(w, 500, "Could not create enrollment.")
		return
	}
	expires := now.Add(10 * time.Minute).Unix()
	hash := sha256.Sum256([]byte(token))
	if e := d.db.CreateEnrollmentShare(id, hex.EncodeToString(hash[:]), now.UnixMilli(), expires, req.Share, req.Path); e != nil {
		adminError(w, 500, "Could not store enrollment.")
		return
	}
	d.mintCount++
	d.audit(r, "enroll", "", id)
	writeLiveJSON(w, map[string]any{"id": id, "token": token, "expires_at": expires * 1000, "commands": EnrollCommands(chosen, token, req.Share, req.Path)})
}
func (d *Dashboard) handleCancel(w http.ResponseWriter, r *http.Request) {
	ok, e := d.db.CancelEnrollment(r.PathValue("id"), time.Now().Unix())
	if e != nil {
		adminError(w, 500, "Could not cancel enrollment.")
		return
	}
	if !ok {
		adminError(w, 404, "Pending enrollment not found; refresh the dashboard.")
		return
	}
	d.audit(r, "enroll_cancel", "", r.PathValue("id"))
	writeLiveJSON(w, map[string]bool{"ok": true})
}
func (d *Dashboard) handleDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	devs, e := d.db.Devices()
	if e != nil {
		adminError(w, 500, "Could not read clients.")
		return
	}
	found := false
	for _, dv := range devs {
		if dv.ID == id {
			found = true
			break
		}
	}
	if !found {
		adminError(w, 404, "Client not found; refresh the dashboard.")
		return
	}
	if d.admin.Revoke == nil {
		adminError(w, 503, "Client revocation is not configured. Use devbox-hub revoke on the hub.")
		return
	}
	if e := d.admin.Revoke(id); e != nil {
		adminError(w, 500, "Could not revoke client.")
		return
	}
	d.audit(r, "revoke", id, "")
	d.Emit(Event{Type: "revoke", Device: id})
	writeLiveJSON(w, map[string]bool{"ok": true})
}

// ValidateHubURL rejects credentials, control characters and non-HTTP URLs.
func ValidateHubURL(raw string) error {
	for _, c := range raw {
		if c < 0x21 || c > 0x7e || strings.ContainsRune("\\\"'`<>{}|^", c) {
			return &url.Error{Op: "validate", URL: "hub URL", Err: errHubURL{}}
		}
	}
	u, e := url.Parse(raw)
	if e != nil {
		return e
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "\r\n\x00") {
		return &url.Error{Op: "validate", URL: "hub URL", Err: errHubURL{}}
	}
	return nil
}

type errHubURL struct{}

func (errHubURL) Error() string {
	return "use an http(s) hub API URL without credentials, query or fragment"
}
func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }
func psQuote(s string) string {
	return "'" + strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛").Replace(s) + "'"
}

const releaseURL = "https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest"

// JoinCommands uses the documented installers in an explicit user directory.
// Each command runs in its own scope and joins only after a successful install.
func JoinCommands(hubURL, token string) map[string]string {
	posix := `(set -e; if command -v devbox >/dev/null 2>&1; then dbx=$(command -v devbox); else dbx="$HOME/.local/bin/devbox"; tmp=$(mktemp); trap 'rm -f "$tmp"' EXIT; curl -fsSL ` + shQuote(releaseURL+"/install.sh") + ` -o "$tmp"; DEVBOX_INSTALL_THEN=join sh "$tmp" --bin-dir "$HOME/.local/bin" --no-service; fi; "$dbx" join ` + shQuote(hubURL) + ` ` + shQuote(token) + `)`
	windows := `& { $ErrorActionPreference='Stop'; $dbx=Get-Command devbox -ErrorAction SilentlyContinue; if ($dbx) { $exe=$dbx.Source } else { $dir=Join-Path $env:LOCALAPPDATA 'Programs\devbox'; $tmp=Join-Path $env:TEMP (([IO.Path]::GetRandomFileName())+'.ps1'); try { Invoke-WebRequest -UseBasicParsing ` + psQuote(releaseURL+"/install.ps1") + ` -OutFile $tmp; $env:DEVBOX_INSTALL_THEN='join'; & ([scriptblock]::Create((Get-Content -Raw $tmp))) -BinDir $dir -NoService; $exe=Join-Path $dir 'devbox.exe' } finally { Remove-Item $tmp -ErrorAction SilentlyContinue; Remove-Item Env:DEVBOX_INSTALL_THEN -ErrorAction SilentlyContinue } }; & $exe join ` + psQuote(hubURL) + ` ` + psQuote(token) + ` }`
	return map[string]string{"linux": posix, "macos": posix, "windows": windows}
}

// The first name wins timestamp ties, giving a stable single recommendation.
type EnrollmentShare struct {
	Name        string `json:"name"`
	Recommended bool   `json:"recommended"`
}

func (d *Dashboard) enrollmentShares() ([]EnrollmentShare, error) {
	stats, err := d.db.ShareStats()
	if err != nil {
		return nil, err
	}
	shares := make([]EnrollmentShare, 0, len(stats))
	best := 0
	for i, s := range stats {
		shares = append(shares, EnrollmentShare{Name: s.Name})
		if s.UpdatedAt > stats[best].UpdatedAt {
			best = i
		}
	}
	if len(shares) > 0 {
		shares[best].Recommended = true
	}
	return shares, nil
}

var enrollSharePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
var enrollPathPattern = regexp.MustCompile(`^(~/|/|[A-Za-z]:[\\/])[A-Za-z0-9 ._\\/-]+$`)

func validEnrollPath(path string) bool {
	if path == "" {
		return true
	}
	if len(path) > 1024 || !enrollPathPattern.MatchString(path) {
		return false
	}
	for _, part := range strings.FieldsFunc(path, func(r rune) bool { return r == '/' || r == '\\' }) {
		if part == ".." || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}

// EnrollCommands joins and always installs the
// per-user background service so the box keeps running and follows shares assigned
// later from the dashboard. A chosen share and path are not part of the line: the
// hub records them with the token and gives the joining box a managed assignment,
// so the dashboard can manage the mount. share and path are kept for the caller.
func EnrollCommands(hubURL, token, share, path string) map[string]string {
	commands := JoinCommands(hubURL, token)
	// An older installed client may not have the service command yet. Upgrade it
	// with the same installer before enrolling.
	for _, platform := range []string{"linux", "macos"} {
		commands[platform] = strings.Replace(commands[platform], "if command -v devbox >/dev/null 2>&1;", "if command -v devbox >/dev/null 2>&1 && devbox service --help >/dev/null 2>&1;", 1)
	}
	commands["windows"] = strings.Replace(commands["windows"], "if ($dbx) { $exe=", "if ($dbx) { & $dbx.Source service --help *> $null; if ($LASTEXITCODE -ne 0) { $dbx=$null } }; if ($dbx) { $exe=", 1)

	for _, os := range []string{"linux", "macos"} {
		commands[os] = strings.TrimSuffix(commands[os], ")") + `; "$dbx" service install)`
	}
	commands["windows"] = strings.TrimSuffix(commands["windows"], " }") + `; if ($LASTEXITCODE -ne 0) { throw 'devbox join failed' }` + `; & $exe service install; if ($LASTEXITCODE -ne 0) { throw 'devbox service install failed' } }`
	return commands
}
