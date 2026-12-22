// Package dashboard serves the optional live hub dashboard with listener-scoped
// access control, enrollment and revocation.
// A nil *Dashboard disables activity instrumentation. Directions are from the
// device perspective: up = blob PUT to hub, down = blob GET from hub.
//
// JSON contract (all timestamps are Unix milliseconds except Rate.ts, which is
// Unix seconds; existing state device.last_seen/share.updated_at remain seconds):
//
// GET /api/state preserves hub, totals, devices, shares, history unchanged and
// adds live: Rate, rate_history: [Rate] (60 one-second samples), log_errors: int.
// Rate = {ts,bytes_up,bytes_down,up_bps,down_bps}. Byte totals and rates count
// actual blob body reads/writes below gzip (excluding HTTP/TLS headers), including
// partial/failed transfers. Totals and rate windows reset on hub restart.
//
// GET /api/clients returns [{id,name,connected,stream_count,remote_address,
// connected_since,ts,bytes_up,bytes_down,up_bps,down_bps,history:[Rate],
// last_transfer:Activity|null}]. Connected means one or more live /v1/events
// streams; remote_address/connected_since describe the oldest remaining stream.
// Last transfer survives restart through the retained log; online in /api/state
// keeps its original activity-within-two-minutes meaning.
//
// GET /api/enroll returns enabled, admin, reason, hub_urls, pending metadata and
// shares:[{name,recommended}] (the most recently updated share is recommended).
// POST /api/enroll accepts {hub_url,share?,path?} and returns a one-time token
// plus OS commands. With a share: install, join, mount (default ~/devbox/<share>),
// and install/start a per-user background service. Without: install and join.
// Linux requires a user systemd session and permission to enable linger. macOS
// LaunchAgents and Windows tasks resume at login; continuous logged-out sync
// on those systems requires an administrator-managed system service. DELETE /api/enroll/{id} cancels it; DELETE /api/clients/{id} revokes
// a device and closes its streams. Mutation requests require application/json
// and same Origin/Host. Join events include enroll_id for dashboard enrollment.
// Clients also carry shares, principal, revoked and last_seen (Unix seconds).
// Admin activity entries add actor and optionally enroll_id; never credentials.
//
// Managed shares (same listener view/admin gate and CSRF checks as enrollment):
// GET /api/shares -> [{name,head,updated_at,files,bytes,boxes:[{device_id,
// device_name,path,mode,state,error}]}]. updated_at is Unix seconds. Counts describe
// the current head's manifest. boxes includes managed assignments (including
// pending removal/removed) and device-reported manual mounts.
// POST /api/shares {name,from_device?,from_path?} -> {ok:true,name}. Both source
// fields must be supplied together; the chosen daemon validates the directory
// before using it as initial content. Existing names return JSON 400.
// PUT /api/clients/{id}/shares/{share} {mode:"rw"|"ro",path?} -> {ok:true}.
// Omitted path preserves an existing hint; an explicit empty path chooses the
// client's managed root. DELETE on that URL -> {ok:true,message}; every file
// stays on the box and hub. Client shares entries additionally expose
// path,mode,state,error,managed (bool); actual manual mounts report state:"manual".
// States: pending (desired change not yet applied), syncing, error, removed.
// GET /api/events also carries {ts,type:"assignment",device,device_name,share,
// state,error} whenever a daemon status report is accepted. Reports are fenced
// by assignment revision, so an obsolete worker cannot overwrite current state.
// Every share_create/share_assign/share_unassign activity records actor and share.
// Errors retain {error:string}; mutations require admin access, application/json,
// and same-origin browser requests. Viewing does not grant administration.
//
// GET /api/log?cursor=ID&limit=50&device=ID&share=NAME&type=TYPE&path=TEXT
// returns {entries:[Activity],next_cursor:"ID"|""}, descending by monotonic id.
// Cursor is exclusive; limit is 1..200, default 50. Filters combine with AND;
// path is a case-insensitive literal substring of retained file paths only.
// Only one log search runs at a time; concurrent requests receive JSON 429
// with Retry-After: 1. Disk-backed log searches use a separate read-only SQLite
// connection so scanning paths cannot hold the sync API connection.
// Invalid cursors behave like the first page. Path search cannot match omitted
// paths when lists are capped or filename recording is disabled.
//
// Activity = {id,ts,type,device,share?,direction?,snapshot?,inferred,bytes,
// file_count,files:[{path,change,size}],representative_path?,stream_count?,
// remote_address?,connected_since?}. Type = transfer|connect|disconnect;
// direction = up|down; change = added|modified|deleted. Files cap at 300;
// file_count always includes all changes. Bytes is logical added/modified file
// size, not wire traffic; deleted files retain their previous size in files.
// File privacy off yields files:[], no representative_path, with counts and
// sizes intact. Transfer up is an accepted head advance against its parent.
// Transfer down is INFERRED from fetching a known snapshot manifest, compared
// with that device's last observed pushed/fetched snapshot for the share. It is
// not proof of complete download or application; repeated fetches are deduped.
// Only forward observations are inferred; without a baseline only the current
// head qualifies. Older base-manifest reads never move the baseline backwards.
// Manifest recognition retains up to 4,096 recent/accepted hashes in memory;
// evicted historical manifests produce no download inference.
// One hash shared by multiple shares yields a record per matching share. Missing
// GC'd baseline manifests cause inference to be skipped.
//
// GET /api/events retains data-only SSE envelopes (JSON type discriminator),
// including join,push,pull,conflict,gc. New envelopes:
// {ts,type:"rate",device:"",device_name:"",rate:Rate,rates:{device_id:Rate}};
// {ts,type:"transfer"|"connect"|"disconnect",device,device_name:"",share?,
// activity:Activity}. Rate ticks are coalesced once per second. Slow subscribers
// drop events and should refresh APIs. Durable activity writes use a bounded
// asynchronous queue; errors/dropped jobs increment log_errors and never fail
// a sync request. Default retention is seven days / 10,000 rows, pruned every
// minute and every 100 inserts; the temporary overshoot is at most 99 rows.
package dashboard

import (
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

//go:embed index.html
var indexHTML []byte

const onlineWindow = 2 * time.Minute

// Event is one live activity event streamed to the dashboard UI. It is NOT wire-
// versioned (UI feed only), so it can change freely without breaking clients.
type Event struct {
	State      string          `json:"state,omitempty"`
	Error      string          `json:"error"`
	EnrollID   string          `json:"enroll_id,omitempty"`
	Actor      string          `json:"actor,omitempty"`
	Peer       string          `json:"peer,omitempty"` // LAN source device for peer byte reports
	Rate       *Rate           `json:"rate,omitempty"`
	Rates      map[string]Rate `json:"rates,omitempty"`
	Activity   *Activity       `json:"activity,omitempty"`
	TS         int64           `json:"ts"`   // unix millis
	Type       string          `json:"type"` // "join" | "push" | "pull" | "conflict" | "gc"
	Device     string          `json:"device"`
	DeviceName string          `json:"device_name"`
	Share      string          `json:"share,omitempty"`
	Bytes      int64           `json:"bytes,omitempty"`
	Chunks     int             `json:"chunks,omitempty"`
	Pruned     int             `json:"pruned,omitempty"` // gc: snapshots pruned
	Snapshot   string          `json:"snapshot,omitempty"`
	NewHead    bool            `json:"new_head,omitempty"`
}

// histWindow is how many one-minute activity buckets the dashboard retains so the
// sparkline survives a page reload (it was previously computed from the live
// stream only, so it went blank on refresh).
const histWindow = 60

// histBucket is one minute of aggregated activity for the sparkline.
type histBucket struct {
	TS        int64 `json:"ts"` // unix sec, minute-aligned
	Bytes     int64 `json:"bytes"`
	Pushes    int   `json:"pushes"`
	Pulls     int   `json:"pulls"`
	Conflicts int   `json:"conflicts"`
	GCs       int   `json:"gcs"`
}

// Dashboard holds the live state broker and the read handles into the metadata DB.
type Dashboard struct {
	shareManifest    func(string) ([]byte, error)
	past             HistoryBackend
	totals           shareTotals
	assignmentNotify func(string)
	alerts           atomic.Pointer[func() any]

	logDB      *meta.DB
	logDBOwned bool
	logMu      sync.Mutex
	live       *liveState
	db         *meta.DB
	version    string
	started    time.Time
	broker     *broker
	admin      AdminOptions
	mintMu     sync.Mutex
	mintStart  time.Time
	mintCount  int
	token      string // optional shared secret; "" = unauthenticated (loopback default)

	mu       sync.Mutex
	lastSeen map[string]int64 // deviceID -> unix seconds of its last activity
	hist     []histBucket     // rolling per-minute activity, oldest→newest (≤ histWindow)
}

// New builds a dashboard over the hub's metadata DB.
func New(db *meta.DB, version string) *Dashboard {
	d := &Dashboard{db: db, version: version, started: time.Now(), broker: newBroker(), lastSeen: map[string]int64{}}
	if db != nil { // nil db is a handler-only dashboard (tests, auth checks)
		d.logDB, d.logDBOwned, _ = db.ActivityReader()
	}
	d.initLive()
	if db != nil && d.logDB == nil {
		d.live.errors.Add(1)
	}
	return d
}

// SetToken requires callers to present the token (so a non-loopback dashboard
// isn't world-readable). Empty token leaves it open. Must be called before
// Handler.
func (d *Dashboard) SetToken(tok string) { d.token = tok }

// Emit records device activity and fans the event out to connected dashboards.
// Safe on a nil receiver (dashboard disabled) so hub handlers call it freely.
func (d *Dashboard) Emit(ev Event) {
	if d == nil {
		return
	}
	if ev.TS == 0 {
		ev.TS = time.Now().UnixMilli()
	}
	now := time.Now().Unix()
	d.mu.Lock()
	if ev.Device != "" {
		d.lastSeen[ev.Device] = now
	}
	d.recordLocked(ev, now)
	d.mu.Unlock()
	d.broker.publish(ev)
}

// recordLocked folds an event into the current minute's history bucket. Caller
// holds d.mu. Buckets older than histWindow minutes are dropped.
func (d *Dashboard) recordLocked(ev Event, now int64) {
	min := now - now%60
	if n := len(d.hist); n == 0 || d.hist[n-1].TS != min {
		d.hist = append(d.hist, histBucket{TS: min})
		if len(d.hist) > histWindow {
			d.hist = d.hist[len(d.hist)-histWindow:]
		}
	}
	b := &d.hist[len(d.hist)-1]
	switch ev.Type {
	case "push":
		b.Pushes++
		b.Bytes += ev.Bytes
	case "pull":
		b.Pulls++
	case "conflict":
		b.Conflicts++
	case "gc":
		b.GCs++
	}
}

// history returns a copy of the rolling activity window for /api/state.
func (d *Dashboard) history() []histBucket {
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make([]histBucket, len(d.hist))
	copy(out, d.hist)
	return out
}

func (d *Dashboard) online(deviceID string, now int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	ts, ok := d.lastSeen[deviceID]
	return ok && now-ts <= int64(onlineWindow/time.Second)
}

// Handler serves the UI (/), the state snapshot (/api/state) and the live flow
// stream (/api/events).
func (d *Dashboard) Handler() http.Handler { return d.HandlerFor(ListenerOptions{}) }

func (d *Dashboard) HandlerFor(opts ListenerOptions) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTML)
	})
	d.shareRoutes(mux)
	d.alertRoutes(mux)
	d.historyRoutes(mux)
	mux.HandleFunc("GET /api/state", d.handleState)
	mux.HandleFunc("GET /api/clients", d.handleClients)
	mux.HandleFunc("GET /api/log", d.handleLog)
	mux.HandleFunc("GET /api/events", d.handleEvents)
	mux.HandleFunc("GET /api/enroll", d.handleEnroll)
	mux.HandleFunc("POST /api/enroll", d.handleMint)
	mux.HandleFunc("DELETE /api/enroll/{id}", d.handleCancel)
	mux.HandleFunc("DELETE /api/clients/{id}", d.handleDelete)
	return d.access(mux, opts)
}

const dashCookie = "devbox_dash"

// tokenEqual compares in constant time so a wrong guess leaks no length/prefix timing.
func tokenEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

type stateResp struct {
	Live        Rate         `json:"live"`
	RateHistory []Rate       `json:"rate_history"`
	LogErrors   int64        `json:"log_errors"`
	Hub         hubInfo      `json:"hub"`
	Totals      totalsInfo   `json:"totals"`
	Devices     []deviceJSON `json:"devices"`
	Shares      []shareJSON  `json:"shares"`
	History     []histBucket `json:"history"` // rolling per-minute activity for the sparkline
}
type hubInfo struct {
	Version string `json:"version"`
	UptimeS int64  `json:"uptime_s"`
}
type totalsInfo struct {
	Devices   int64 `json:"devices"`
	Online    int64 `json:"online"`
	Shares    int64 `json:"shares"`
	Snapshots int64 `json:"snapshots"`
	Chunks    int64 `json:"chunks"`
	Bytes     int64 `json:"bytes"`
}

type deviceJSON struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	LastSeen  int64  `json:"last_seen"`
	Online    bool   `json:"online"`
	Principal string `json:"principal"`
	Revoked   bool   `json:"revoked"`
}
type shareJSON struct {
	Name      string `json:"name"`
	Head      string `json:"head"`
	Snapshots int    `json:"snapshots"`
	Members   int    `json:"members"`
	ACLMode   string `json:"acl_mode"`
	UpdatedAt int64  `json:"updated_at"`
}

func (d *Dashboard) handleState(w http.ResponseWriter, _ *http.Request) {
	now := time.Now().Unix()
	devs, err := d.db.Devices()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var online int64
	devices := make([]deviceJSON, 0, len(devs))
	for _, dv := range devs {
		on := d.online(dv.ID, now)
		if on {
			online++
		}
		devices = append(devices, deviceJSON{dv.ID, dv.Name, dv.LastSeen, on, dv.Principal, dv.Revoked})
	}
	stats, err := d.db.ShareStats()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	shares := make([]shareJSON, 0, len(stats))
	for _, s := range stats {
		shares = append(shares, shareJSON{s.Name, s.Head, s.Snapshots, s.Members, s.ACLMode, s.UpdatedAt})
	}
	bytes, _ := d.db.SumChunkBytes()
	count := func(t string) int64 { n, _ := d.db.Count(t); return n }
	d.live.mu.Lock()
	live := d.live.total.rate
	live.BytesUp = d.live.total.up.Load()
	live.BytesDown = d.live.total.down.Load()
	history := append([]Rate{}, d.live.total.history...)
	d.live.mu.Unlock()
	resp := stateResp{
		Live: live, RateHistory: history, LogErrors: d.live.errors.Load(),
		Hub:     hubInfo{Version: d.version, UptimeS: int64(time.Since(d.started).Seconds())},
		Totals:  totalsInfo{count("devices"), online, count("shares"), count("snapshots"), count("chunks"), bytes},
		Devices: devices, Shares: shares, History: d.history(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// handleEvents streams live flow events as SSE (mirrors the hub's client event
// stream; copied not shared since the payload type differs).
func (d *Dashboard) handleEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	ch := d.broker.sub()
	defer d.broker.unsub(ch)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-d.live.stop:
			return
		case <-r.Context().Done():
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}

// broker fans dashboard events out to connected SSE subscribers; a slow one is
// dropped rather than blocking a hub handler. ponytail: same shape as the hub's
// proto.Event broker — kept separate (different payload) over a generic seam.
type broker struct {
	mu   sync.Mutex
	subs map[chan Event]struct{}
}

func newBroker() *broker { return &broker{subs: map[chan Event]struct{}{}} }

func (b *broker) sub() chan Event {
	ch := make(chan Event, 32)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch
}

func (b *broker) unsub(ch chan Event) {
	b.mu.Lock()
	if _, ok := b.subs[ch]; ok {
		delete(b.subs, ch)
		close(ch)
	}
	b.mu.Unlock()
}

func (b *broker) publish(ev Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default: // slow subscriber; drop (the dashboard re-fetches /api/state)
		}
	}
}

// Only trusted listener configuration supplies links; the rejected Host is never reflected.
func rejectHost(w http.ResponseWriter, r *http.Request, o ListenerOptions) {
	if !strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/html") {
		adminError(w, 403, "Unrecognized dashboard Host. Open the printed dashboard URL.")
		return
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	authority := "127.0.0.1"
	if len(o.Hosts) > 0 {
		authority = o.Hosts[0]
	}
	target := scheme + "://" + authority + "/"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	w.WriteHeader(403)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Open your dashboard URL</title><body><h1>Dashboard address not recognized</h1><p>This address does not match the configured dashboard. The request was refused to protect your hub.</p><ol><li><a href="%s" autofocus>Open the configured dashboard URL (recommended)</a></li><li><a href="/">Retry</a> after checking the address.</li><li>Close this tab or window to exit (Ctrl+W, or Command+W on Mac).</li></ol></body></html>`, html.EscapeString(target))
}
