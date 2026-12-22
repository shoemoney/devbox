package dashboard

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
)

const FileLimit = 300

// File describes a changed file; deletion size is its previous size.
type File struct {
	Path   string `json:"path"`
	Change string `json:"change"`
	Size   int64  `json:"size"`
}
type Activity struct {
	Mode               string `json:"mode,omitempty"`
	Actor              string `json:"actor,omitempty"`
	EnrollID           string `json:"enroll_id,omitempty"`
	RestoredFrom       string `json:"restored_from,omitempty"`
	ID                 int64  `json:"id"`
	TS                 int64  `json:"ts"`
	Type               string `json:"type"`
	Device             string `json:"device"`
	Share              string `json:"share,omitempty"`
	Direction          string `json:"direction,omitempty"`
	Snapshot           string `json:"snapshot,omitempty"`
	Inferred           bool   `json:"inferred"`
	Bytes              int64  `json:"bytes"`
	FileCount          int    `json:"file_count"`
	Files              []File `json:"files"`
	RepresentativePath string `json:"representative_path,omitempty"`
	StreamCount        int    `json:"stream_count,omitempty"`
	RemoteAddress      string `json:"remote_address,omitempty"`
	ConnectedSince     int64  `json:"connected_since,omitempty"`
}
type Rate struct {
	TS        int64 `json:"ts"`
	BytesUp   int64 `json:"bytes_up"`
	BytesDown int64 `json:"bytes_down"`
	UpBPS     int64 `json:"up_bps"`
	DownBPS   int64 `json:"down_bps"`
}
type counters struct {
	up, down         atomic.Int64
	prevUp, prevDown int64
	rate             Rate
	history          []Rate
	streams          map[uint64]stream
	last             *Activity
}
type stream struct {
	remote string
	since  int64
}
type liveState struct {
	manifestMu    sync.RWMutex
	manifests     map[string]struct{}
	manifestOrder []string
	manifestNext  int
	devices       sync.Map
	mu            sync.Mutex
	total         counters
	jobs          chan func()
	stop          chan struct{}
	done          chan struct{}
	once          sync.Once
	errors        atomic.Int64
	sequence      atomic.Uint64
	retention     time.Duration
	maxRows       int
	filenames     bool
}

func (d *Dashboard) initLive() {
	d.live = &liveState{jobs: make(chan func(), 1024), stop: make(chan struct{}), done: make(chan struct{}), retention: 7 * 24 * time.Hour, maxRows: 10000, filenames: true}
	d.live.manifests = make(map[string]struct{})
	var hashes []string
	if d.db != nil {
		var err error
		if hashes, err = d.db.RecentManifestHashes(manifestCacheLimit); err != nil {
			d.live.errors.Add(1)
		}
	}
	for i := len(hashes) - 1; i >= 0; i-- {
		d.RememberManifest(hashes[i])
	}
	go d.runLive()
}

// Configure must be called before serving requests.
func (d *Dashboard) Configure(retention time.Duration, maxRows int, filenames bool) {
	d.live.mu.Lock()
	defer d.live.mu.Unlock()
	d.live.retention = retention
	d.live.maxRows = maxRows
	d.live.filenames = filenames
}
func (d *Dashboard) Close() {
	if d == nil {
		return
	}
	d.live.once.Do(func() { close(d.live.stop) })
	<-d.live.done
	if d.logDBOwned {
		d.logDB.Close()
	}
}
func (d *Dashboard) counter(id string) *counters {
	if v, ok := d.live.devices.Load(id); ok {
		return v.(*counters)
	}
	v, _ := d.live.devices.LoadOrStore(id, &counters{})
	return v.(*counters)
}
func (d *Dashboard) enqueue(f func()) {
	select {
	case d.live.jobs <- f:
	default:
		d.live.errors.Add(1)
	}
}
func (d *Dashboard) runLive() {
	defer close(d.live.done)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	prune := time.NewTicker(time.Minute)
	defer prune.Stop()
	for {
		select {
		case f := <-d.live.jobs:
			f()
		case <-tick.C:
			d.tick()
		case <-prune.C:
			d.prune()
		case <-d.live.stop:
			for {
				select {
				case f := <-d.live.jobs:
					f()
				default:
					return
				}
			}
		}
	}
}
func (d *Dashboard) prune() {
	d.live.mu.Lock()
	age, max := d.live.retention, d.live.maxRows
	d.live.mu.Unlock()
	if e := d.db.PruneActivity(time.Now().Add(-age).UnixMilli(), max); e != nil {
		d.live.errors.Add(1)
	}
}
func updateRate(c *counters, ts int64) {
	u, v := c.up.Load(), c.down.Load()
	c.rate = Rate{ts, u, v, u - c.prevUp, v - c.prevDown}
	c.prevUp, c.prevDown = u, v
	c.history = append(c.history, c.rate)
	if len(c.history) > 60 {
		c.history = c.history[len(c.history)-60:]
	}
}
func (d *Dashboard) tick() {
	d.live.mu.Lock()
	ts := time.Now().Unix()
	updateRate(&d.live.total, ts)
	rates := map[string]Rate{}
	d.live.devices.Range(func(k, v any) bool { c := v.(*counters); updateRate(c, ts); rates[k.(string)] = c.rate; return true })
	r := d.live.total.rate
	d.live.mu.Unlock()
	// Includes the final zero tick so a stopped transfer never leaves a stale rate.
	d.broker.publish(Event{TS: ts * 1000, Type: "rate", Rate: &r, Rates: rates})
}
func (d *Dashboard) addBytes(id string, n int, up bool) {
	if n <= 0 {
		return
	}
	c := d.counter(id)
	if up {
		c.up.Add(int64(n))
		d.live.total.up.Add(int64(n))
	} else {
		c.down.Add(int64(n))
		d.live.total.down.Add(int64(n))
	}
}

type wireReader struct {
	io.Reader
	d  *Dashboard
	id string
}

func (r wireReader) Read(b []byte) (int, error) {
	n, e := r.Reader.Read(b)
	r.d.addBytes(r.id, n, true)
	return n, e
}

type wireWriter struct {
	io.Writer
	d  *Dashboard
	id string
}

func (w wireWriter) Write(b []byte) (int, error) {
	n, e := w.Writer.Write(b)
	w.d.addBytes(w.id, n, false)
	return n, e
}
func (d *Dashboard) Reader(id string, r io.Reader) io.Reader { return wireReader{r, d, id} }
func (d *Dashboard) Writer(id string, w io.Writer) io.Writer { return wireWriter{w, d, id} }
func (d *Dashboard) Connection(id, remote string) func() {
	if d == nil {
		return func() {}
	}
	key := d.live.sequence.Add(1)
	now := time.Now().UnixMilli()
	c := d.counter(id)
	d.live.mu.Lock()
	if c.streams == nil {
		c.streams = map[uint64]stream{}
	}
	c.streams[key] = stream{remote, now}
	n := len(c.streams)
	d.live.mu.Unlock()
	d.activity(Activity{TS: now, Type: "connect", Device: id, StreamCount: n, RemoteAddress: remote, ConnectedSince: now})
	var once sync.Once
	return func() {
		once.Do(func() {
			d.live.mu.Lock()
			delete(c.streams, key)
			n := len(c.streams)
			d.live.mu.Unlock()
			d.activity(Activity{Type: "disconnect", Device: id, StreamCount: n, RemoteAddress: remote})
		})
	}
}
func (d *Dashboard) activity(a Activity) {
	if a.TS == 0 {
		a.TS = time.Now().UnixMilli()
	}
	if a.Files == nil {
		a.Files = []File{}
	}
	d.enqueue(func() { d.storeActivity(a) })
}
func (d *Dashboard) storeActivity(a Activity) {
	b, e := json.Marshal(a)
	if e != nil {
		d.live.errors.Add(1)
		return
	}
	id, e := d.db.AddActivity(meta.Activity{TS: a.TS, Device: a.Device, Share: a.Share, Type: a.Type, Payload: b})
	if e != nil {
		d.live.errors.Add(1)
	}
	a.ID = id
	if a.Type == "transfer" {
		d.live.mu.Lock()
		d.counter(a.Device).last = &a
		d.live.mu.Unlock()
	}
	d.broker.publish(Event{TS: a.TS, Type: a.Type, Device: a.Device, Share: a.Share, Activity: &a})
	// Bound rows even during sustained activity, without touching the request path.
	if id%100 == 0 {
		d.prune()
	}
}

// Transfer derives file changes asynchronously. get must remain safe after the request returns.
func (d *Dashboard) Transfer(device, share, snapshot, parent string, inferred bool, get func(string) ([]byte, error)) {
	if d == nil {
		return
	}
	d.RememberManifest(snapshot)
	ts := time.Now().UnixMilli()
	d.enqueue(func() { d.transfer(device, share, snapshot, parent, inferred, ts, get) })
}
func (d *Dashboard) transfer(device, share, snapshot, parent string, inferred bool, ts int64, get func(string) ([]byte, error)) {
	if inferred {
		parent = d.db.KnownSnapshot(device, share)
		if parent == snapshot {
			return
		}
		forward, err := d.db.CanObserveSnapshot(share, snapshot, parent)
		if err != nil {
			d.live.errors.Add(1)
			return
		}
		if !forward {
			return
		}
	}
	read := func(id string) (manifest.Manifest, error) {
		if id == "" {
			return manifest.Manifest{}, nil
		}
		b, e := get(id)
		if e != nil {
			return manifest.Manifest{}, e
		}
		return manifest.Unmarshal(b)
	}
	cur, e := read(snapshot)
	if e != nil {
		d.live.errors.Add(1)
		return
	}
	old, e := read(parent)
	if e != nil {
		d.live.errors.Add(1)
		return
	}
	d.live.mu.Lock()
	names := d.live.filenames
	d.live.mu.Unlock()
	a := DiffActivity(old, cur, names)
	a.TS = ts
	a.Type = "transfer"
	a.Device = device
	a.Share = share
	a.Snapshot = snapshot
	a.Inferred = inferred
	a.Direction = "up"
	if inferred {
		a.Direction = "down"
	}
	if e = d.db.SetKnownSnapshot(device, share, snapshot); e != nil {
		d.live.errors.Add(1)
	}
	d.storeActivity(a)
}

// DiffActivity caps names while retaining full logical counts and sizes.
func DiffActivity(old, cur manifest.Manifest, names bool) Activity {
	ch := manifest.Diff(old, cur)
	a := Activity{Files: []File{}, FileCount: len(ch.Added) + len(ch.Modified) + len(ch.Deleted)}
	om, cm := map[string]int64{}, map[string]int64{}
	for _, e := range old.Entries {
		om[e.Path] = e.Size
	}
	for _, e := range cur.Entries {
		cm[e.Path] = e.Size
	}
	for _, group := range []struct {
		kind  string
		paths []string
		sizes map[string]int64
	}{{"added", ch.Added, cm}, {"modified", ch.Modified, cm}, {"deleted", ch.Deleted, om}} {
		for _, p := range group.paths {
			size := group.sizes[p]
			if group.kind != "deleted" {
				a.Bytes += size
			}
			if names && len(a.Files) < FileLimit {
				a.Files = append(a.Files, File{p, group.kind, size})
			}
		}
	}
	if len(a.Files) > 0 {
		a.RepresentativePath = a.Files[0].Path
	}
	return a
}

const manifestCacheLimit = 4096

// RememberManifest registers accepted manifests before a downloader can fetch
// them. The FIFO is bounded; evicted history simply has no download inference.
func (d *Dashboard) RememberManifest(hash string) {
	if d == nil {
		return
	}
	d.live.manifestMu.Lock()
	defer d.live.manifestMu.Unlock()
	if _, ok := d.live.manifests[hash]; ok {
		return
	}
	if len(d.live.manifestOrder) == manifestCacheLimit {
		delete(d.live.manifests, d.live.manifestOrder[d.live.manifestNext])
		d.live.manifestOrder[d.live.manifestNext] = hash
		d.live.manifestNext = (d.live.manifestNext + 1) % manifestCacheLimit
	} else {
		d.live.manifestOrder = append(d.live.manifestOrder, hash)
	}
	d.live.manifests[hash] = struct{}{}
}

// FetchedManifest rejects ordinary chunks without allocation, DB access or a job.
func (d *Dashboard) FetchedManifest(device, hash string, get func(string) ([]byte, error)) {
	if d == nil {
		return
	}
	d.live.manifestMu.RLock()
	_, known := d.live.manifests[hash]
	d.live.manifestMu.RUnlock()
	if !known {
		return
	}
	ts := time.Now().UnixMilli()
	d.enqueue(func() {
		refs, e := d.db.ManifestSnapshots(hash)
		if e != nil {
			d.live.errors.Add(1)
			return
		}
		for _, r := range refs {
			d.transfer(device, r.Share, r.ID, "", true, ts, get)
		}
	})
}

type Client struct {
	Shares         []meta.DeviceShare `json:"shares"`
	Revoked        bool               `json:"revoked"`
	Principal      string             `json:"principal"`
	LastSeen       int64              `json:"last_seen"`
	ID             string             `json:"id"`
	Name           string             `json:"name"`
	Connected      bool               `json:"connected"`
	StreamCount    int                `json:"stream_count"`
	RemoteAddress  string             `json:"remote_address"`
	ConnectedSince int64              `json:"connected_since"`
	Rate
	History      []Rate    `json:"history"`
	LastTransfer *Activity `json:"last_transfer"`
	clientBuild
}

func (d *Dashboard) handleClients(w http.ResponseWriter, r *http.Request) {
	devs, e := d.db.Devices()
	if e != nil {
		http.Error(w, e.Error(), 500)
		return
	}
	shares, e := d.db.DeviceShares()
	if e != nil {
		http.Error(w, e.Error(), 500)
		return
	}
	boxes, e := d.db.AssignmentBoxes()
	if e != nil {
		adminError(w, 500, "Could not read assignments.")
		return
	}
	for _, b := range boxes {
		ss := shares[b.DeviceID]
		found := false
		for i := range ss {
			if ss[i].Name == b.Share {
				ss[i].Path = b.Path
				ss[i].Mode = b.Mode
				ss[i].State = b.State
				ss[i].Error = b.Error
				ss[i].Managed = b.Managed
				ss[i].Writable = b.Mode == "rw"
				found = true
			}
		}
		if !found {
			ss = append(ss, meta.DeviceShare{Name: b.Share, Path: b.Path, Mode: b.Mode, State: b.State, Error: b.Error, Managed: b.Managed, Writable: b.Mode == "rw"})
		}
		shares[b.DeviceID] = ss
	}
	transfers, e := d.db.LastTransfers()
	if e != nil {
		http.Error(w, e.Error(), 500)
		return
	}
	out := []Client{}
	for _, dv := range devs {
		c := d.counter(dv.ID)
		d.live.mu.Lock()
		ss := shares[dv.ID]
		if ss == nil {
			ss = []meta.DeviceShare{}
		}
		x := Client{Shares: ss, Revoked: dv.Revoked, Principal: dv.Principal, LastSeen: dv.LastSeen, ID: dv.ID, Name: dv.Name, Rate: c.rate, History: append([]Rate{}, c.history...), LastTransfer: c.last}
		x.clientBuild = d.build(dv)
		x.BytesUp = c.up.Load()
		x.BytesDown = c.down.Load()
		x.StreamCount = len(c.streams)
		x.Connected = x.StreamCount > 0
		for _, s := range c.streams {
			if x.ConnectedSince == 0 || s.since < x.ConnectedSince {
				x.ConnectedSince = s.since
				x.RemoteAddress = s.remote
			}
		}
		d.live.mu.Unlock()
		if x.LastTransfer == nil {
			if row, ok := transfers[dv.ID]; ok {
				var a Activity
				if json.Unmarshal(row.Payload, &a) == nil {
					a.ID = row.ID
					x.LastTransfer = &a
				}
			}
		}

		if dv.Revoked {
			x.Connected = false
			x.StreamCount = 0
			x.RemoteAddress = ""
			x.ConnectedSince = 0
		}
		out = append(out, x)
	}
	writeLiveJSON(w, out)
}
func (d *Dashboard) handleLog(w http.ResponseWriter, r *http.Request) {
	if !d.logMu.TryLock() {
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "activity search busy; retry shortly"})
		return
	}
	defer d.logMu.Unlock()
	if d.logDB == nil {
		http.Error(w, "activity reader unavailable", http.StatusServiceUnavailable)
		return
	}
	q := r.URL.Query()
	before, _ := strconv.ParseInt(q.Get("cursor"), 10, 64)
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, e := d.logDB.ActivityLogContext(r.Context(), meta.ActivityFilter{Before: before, Limit: limit + 1, Device: q.Get("device"), Share: q.Get("share"), Type: q.Get("type"), Path: q.Get("path")})
	if e != nil {
		http.Error(w, e.Error(), 500)
		return
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = strconv.FormatInt(rows[len(rows)-1].ID, 10)
	}
	entries := []Activity{}
	for _, row := range rows {
		var a Activity
		if json.Unmarshal(row.Payload, &a) == nil {
			a.ID = row.ID
			entries = append(entries, a)
		}
	}
	writeLiveJSON(w, map[string]any{"entries": entries, "next_cursor": next})
}
func writeLiveJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
