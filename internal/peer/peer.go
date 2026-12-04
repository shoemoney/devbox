// Package peer implements an optional, bounded LAN chunk transport. The hub is
// authoritative for membership; discovery supplies untrusted connection hints.
package peer

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/identity"
	"github.com/shoemoney/devbox/pkg/proto"
)

const (
	maxPeers    = 64
	cacheLimit  = 256 << 20
	peerTimeout = 400 * time.Millisecond
)

var errUnavailable = errors.New("LAN chunk unavailable; use hub")

type Hub interface {
	PeerRoster(string) (proto.PeerRoster, error)
	ReportPeers(proto.PeerReport) error
}
type roster struct {
	mu    sync.Mutex
	value proto.PeerRoster
	retry time.Time
}
type seededSnapshot struct {
	snapshot string
	hashes   map[string]int64
}

type endpoint struct {
	addr         string
	seen, banned time.Time
}

// Manager owns one listener, one discovery socket and a temporary bounded CAS.
// It is created only for enabled clients with a supporting hub. No file watchers
// or per-file goroutines are added. Each mount gets an immutable share binding.
type Manager struct {
	hub        Hub
	id         identity.Identity
	shares     map[string]*roster
	cache      string
	cacheMu    sync.Mutex
	cacheBytes int64
	cacheFiles int
	seeds      map[string]*seededSnapshot
	mu         sync.Mutex
	endpoints  map[string]endpoint
	clients    map[string]*http.Client
	stats      map[string]map[string]int64
	fetchSlots chan struct{}
	server     *http.Server
	listener   net.Listener
	udp        *net.UDPConn
	sender     *net.UDPConn
	done       chan struct{}
	wg         sync.WaitGroup
	once       sync.Once
	slots      chan struct{}
}

// New negotiates the additive endpoint before opening any LAN sockets. A 404
// from an older hub leaves the caller using its existing hub-only transport.
func New(hub Hub, _ string, id identity.Identity, shares []string, dir string) (*Manager, error) {
	m := &Manager{hub: hub, id: id, shares: map[string]*roster{}, endpoints: map[string]endpoint{}, clients: map[string]*http.Client{}, stats: map[string]map[string]int64{}, done: make(chan struct{}), slots: make(chan struct{}, 8)}
	m.fetchSlots = make(chan struct{}, 8)
	supported := false
	for _, share := range shares {
		if _, ok := m.shares[share]; ok {
			continue
		}
		r, err := hub.PeerRoster(share)
		// Unsupported old hubs allocate no LAN resources. Other failures remain
		// retryable, including every share in a partially successful startup.
		if err == nil || !strings.Contains(err.Error(), "404") {
			supported = true
		}
		pending := &roster{}
		if err == nil && validRoster(r) && contains(r, id.Pub) {
			pending.value = localRoster(r)
		}
		m.shares[share] = pending
	}
	if len(m.shares) == 0 || !supported {
		return nil, errUnavailable
	}
	var err error
	// Only daemon managers use this directory. Remove caches left by crashes.
	stale, _ := filepath.Glob(filepath.Join(dir, "lan-chunks-*"))
	for _, path := range stale {
		_ = os.RemoveAll(path)
	}
	m.cache, err = os.MkdirTemp(dir, "lan-chunks-")
	if err != nil {
		return nil, err
	}
	cert, err := certificate(id)
	if err != nil {
		os.RemoveAll(m.cache)
		return nil, err
	}
	l, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		os.RemoveAll(m.cache)
		return nil, err
	}
	// Bound accepted connections as well as active chunk handlers. Idle clients
	// cannot accumulate unbounded HTTP goroutines or TLS handshake allocations.
	m.listener = &limitedListener{Listener: l, slots: make(chan struct{}, 32), done: m.done}
	m.server = &http.Server{Handler: http.HandlerFunc(m.serve), ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: time.Second, MaxHeaderBytes: 4096, TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequireAnyClientCert}}
	// One identity cannot occupy every connection slot, including keep-alives.
	var connMu sync.Mutex
	active := map[net.Conn]string{}
	counts := map[string]int{}
	m.server.ConnState = func(c net.Conn, state http.ConnState) {
		connMu.Lock()
		defer connMu.Unlock()
		if state == http.StateActive {
			if _, exists := active[c]; exists {
				return
			}
			tc, ok := c.(*tls.Conn)
			if !ok {
				return
			}
			certs := tc.ConnectionState().PeerCertificates
			if len(certs) != 1 {
				return
			}
			key, ok := certs[0].PublicKey.(ed25519.PublicKey)
			if !ok {
				return
			}
			id := identity.FingerprintOf(key)
			if counts[id] >= 8 {
				_ = c.Close()
				return
			}
			counts[id]++
			active[c] = id
		} else if id, ok := active[c]; ok && (state == http.StateClosed || state == http.StateHijacked) {
			counts[id]--
			if counts[id] == 0 {
				delete(counts, id)
			}
			delete(active, c)
		}
	}
	m.wg.Add(1)
	go func() { defer m.wg.Done(); _ = m.server.ServeTLS(m.listener, "", "") }()
	if err = m.startDiscovery(); err != nil {
		m.Close()
		return nil, err
	}
	return m, nil
}

func validRoster(r proto.PeerRoster) bool {
	now := time.Now().Unix()
	if (r.TTL != 0 && (r.TTL < 1 || r.TTL > proto.PeerRosterSeconds)) || (r.TTL == 0 && (r.Expires <= now || r.Expires > now+proto.PeerRosterSeconds)) || len(r.Devices) > 512 {
		return false
	}
	for _, d := range r.Devices {
		if len(d.Pubkey) != ed25519.PublicKeySize || identity.FingerprintOf(d.Pubkey) != d.ID {
			return false
		}
	}
	return true
}
func localRoster(r proto.PeerRoster) proto.PeerRoster {
	if r.TTL > 0 {
		r.Expires = time.Now().Unix() + r.TTL
	}
	return r
}
func contains(r proto.PeerRoster, key []byte) bool {
	for _, p := range r.Devices {
		if bytes.Equal(p.Pubkey, key) {
			return true
		}
	}
	return false
}
func (m *Manager) roster(share string) (proto.PeerRoster, error) {
	r, ok := m.shares[share]
	if !ok {
		return proto.PeerRoster{}, errUnavailable
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if time.Now().Unix() < r.value.Expires {
		return r.value, nil
	}
	if time.Now().Before(r.retry) {
		return proto.PeerRoster{}, errUnavailable
	}
	r.retry = time.Now().Add(5 * time.Second)
	next, err := m.hub.PeerRoster(share)
	if err != nil || !validRoster(next) || !contains(next, m.id.Pub) {
		return proto.PeerRoster{}, errUnavailable
	}
	r.value = localRoster(next)
	// A remotely advanced or empty snapshot may never call Seed locally.
	// Retire its predecessor as soon as the roster learns the new head.
	m.cacheMu.Lock()
	if seed := m.seeds[share]; seed != nil && seed.snapshot != next.Snapshot {
		for hash, size := range seed.hashes {
			if err := os.Remove(m.cachePath(share, hash)); err == nil || os.IsNotExist(err) {
				delete(seed.hashes, hash)
				m.cacheBytes -= size
				m.cacheFiles--
			}
		}
		if len(seed.hashes) == 0 {
			delete(m.seeds, share)
		}
	}
	m.cacheMu.Unlock()
	return r.value, nil
}

func certificate(id identity.Identity) (tls.Certificate, error) {
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}
	tpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "devbox LAN device"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, id.Pub, id.Priv)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: id.Priv}, err
}

func (m *Manager) serve(w http.ResponseWriter, r *http.Request) {
	select {
	case m.slots <- struct{}{}:
		defer func() { <-m.slots }()
	default:
		http.Error(w, "busy; use hub", 503)
		return
	}
	hash := r.URL.Path
	if r.Method != "GET" || len(hash) != 65 || hash[0] != '/' || !validHash(hash[1:]) {
		http.NotFound(w, r)
		return
	}
	// Authenticate against the union first, without consulting the requested
	// share. All membership failures have the same status and body.
	deny := func() { http.Error(w, "share read access required", 403) }
	if r.TLS == nil || len(r.TLS.PeerCertificates) != 1 {
		deny()
		return
	}
	key, ok := r.TLS.PeerCertificates[0].PublicKey.(ed25519.PublicKey)
	known := false
	if ok {
		for share := range m.shares {
			roster, err := m.roster(share)
			if err == nil && contains(roster, key) {
				known = true
				break
			}
		}
	}
	if !known {
		deny()
		return
	}
	share := r.URL.Query().Get("share")
	roster, err := m.roster(share)
	if err != nil || !contains(roster, key) {
		deny()
		return
	}
	m.cacheMu.Lock()
	seed := m.seeds[share]
	authorized := seed != nil && seed.snapshot == roster.Snapshot && seed.hashes[hash[1:]] > 0
	m.cacheMu.Unlock()
	if !authorized {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(m.cachePath(share, hash[1:]))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil || stat.Size() > chunk.MaxSize {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", fmt.Sprint(stat.Size()))
	// CAS chunks stream directly from disk with io.Copy's bounded buffer.
	_, _ = io.Copy(w, f)
}
func validHash(h string) bool {
	if len(h) != 64 {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil && h == string(bytes.ToLower([]byte(h)))
}
func (m *Manager) cachePath(share, hash string) string {
	sum := sha256.Sum256([]byte(share))
	return filepath.Join(m.cache, hex.EncodeToString(sum[:16])+"-"+hash)
}

// Seed only accepts real chunks. The syncer calls it AFTER an accepted push,
// from the local manifest built with the secret guard, never for manifests.
func (m *Manager) Seed(share, snapshot, hash string, data []byte) {
	if _, ok := m.shares[share]; !ok || !validHash(snapshot) || len(data) > chunk.MaxSize || chunk.Hash(data) != hash {
		return
	}
	m.cacheMu.Lock()
	if m.seeds == nil {
		m.seeds = map[string]*seededSnapshot{}
	}
	seed := m.seeds[share]
	changed := seed == nil || seed.snapshot != snapshot
	if changed {
		if seed != nil {
			for oldHash, size := range seed.hashes {
				if err := os.Remove(m.cachePath(share, oldHash)); err == nil || os.IsNotExist(err) {
					m.cacheBytes -= size
					m.cacheFiles--
					delete(seed.hashes, oldHash)
				} else {
					m.cacheMu.Unlock()
					return
				}
			}
		}
		seed = &seededSnapshot{snapshot: snapshot, hashes: map[string]int64{}}
		m.seeds[share] = seed
	}
	// Bound both cached bytes and directory/index entries, including tiny files.
	if len(seed.hashes) < 32768 {
		p := m.cachePath(share, hash)
		if _, exists := seed.hashes[hash]; exists {
			// The in-memory index owns the files; avoid a stat per tree chunk.
		} else if m.cacheBytes+int64(len(data)) <= cacheLimit && m.cacheFiles < 32768 {
			f, err := os.CreateTemp(m.cache, "chunk-")
			if err == nil {
				tmp := f.Name()
				_, err = f.Write(data)
				cerr := f.Close()
				if err == nil && cerr == nil && os.Rename(tmp, p) == nil {
					m.cacheBytes += int64(len(data))
					m.cacheFiles++
					seed.hashes[hash] = int64(len(data))
				}
				os.Remove(tmp)
			}
		}
	}
	m.cacheMu.Unlock()
	if changed {
		// Recheck the new head once, then reuse the roster for every chunk. Serving
		// requires a chunk indexed by this exact hub-confirmed accepted snapshot.
		r := m.shares[share]
		r.mu.Lock()
		if r.value.Snapshot != snapshot {
			r.value.Expires = 0
			r.retry = time.Time{}
		}
		r.mu.Unlock()
	}
}

// GetChunk uses a 400ms deadline. Missing/busy chunks immediately fall back
// without quarantining a healthy peer that is still seeding its snapshot.
func (m *Manager) GetChunk(share, hash string) ([]byte, error) {
	select {
	case m.fetchSlots <- struct{}{}:
		defer func() { <-m.fetchSlots }()
	default:
		return nil, errUnavailable
	}
	r, err := m.roster(share)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	var device proto.PeerDevice
	var addr string
	for _, d := range r.Devices {
		e, ok := m.endpoints[d.ID]
		if ok && time.Since(e.seen) < time.Minute && time.Now().After(e.banned) {
			device, addr = d, e.addr
			break
		}
	}
	if addr == "" {
		m.mu.Unlock()
		return nil, errUnavailable
	}
	client := m.clients[device.ID]
	if client == nil {
		cert, cerr := certificate(m.id)
		if cerr != nil {
			m.mu.Unlock()
			return nil, cerr
		}
		expected := append([]byte(nil), device.Pubkey...)
		tr := &http.Transport{Proxy: nil, MaxConnsPerHost: 8, MaxIdleConnsPerHost: 8, MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second, DisableCompression: true, TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, InsecureSkipVerify: true, // key pin below replaces DNS/CA validation
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) != 1 {
					return errUnavailable
				}
				cert, err := x509.ParseCertificate(raw[0])
				if err != nil {
					return err
				}
				key, ok := cert.PublicKey.(ed25519.PublicKey)
				if !ok || !bytes.Equal(key, expected) {
					return errUnavailable
				}
				return nil
			}}}
		client = &http.Client{Transport: tr, Timeout: peerTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		if len(m.clients) >= maxPeers {
			for id, c := range m.clients {
				c.CloseIdleConnections()
				delete(m.clients, id)
				break
			}
		}
		m.clients[device.ID] = client
	}
	m.mu.Unlock()
	authenticated := false
	req, err := http.NewRequest("GET", "https://"+addr+"/"+hash+"?share="+url.QueryEscape(share), nil)
	if err != nil {
		return nil, err
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if conn, ok := info.Conn.(*tls.Conn); ok {
			authenticated = conn.ConnectionState().HandshakeComplete
		}
	}}))
	resp, err := client.Do(req)
	var data []byte
	ban := false
	if err == nil {
		if resp.StatusCode != 200 {
			err = errUnavailable
		} else {
			data, err = io.ReadAll(io.LimitReader(resp.Body, chunk.MaxSize+1))
			if err == nil && (len(data) > chunk.MaxSize || chunk.Hash(data) != hash) {
				err = errUnavailable
				ban = true
			}
		}
		resp.Body.Close()
	}
	// Connection hints are unauthenticated: a spoofed address must not ban
	// the device. Quarantine requires a hash failure or timeout after pinned TLS.
	var timeout net.Error
	if authenticated && errors.As(err, &timeout) && timeout.Timeout() {
		ban = true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		if ban {
			e := m.endpoints[device.ID]
			e.banned = time.Now().Add(time.Minute)
			m.endpoints[device.ID] = e
		}
		return nil, err
	}
	if m.stats[share] == nil {
		m.stats[share] = map[string]int64{}
	}
	m.stats[share][device.ID] += int64(len(data))
	return data, nil
}

// Flush sends one small best-effort report per completed pull, never per chunk.
func (m *Manager) Flush(share string) {
	m.mu.Lock()
	stats := m.stats[share]
	delete(m.stats, share)
	m.mu.Unlock()
	if len(stats) == 0 {
		return
	}
	report := proto.PeerReport{Share: share}
	for id, n := range stats {
		report.Peers = append(report.Peers, proto.PeerBytes{Peer: id, Bytes: n})
	}
	_ = m.hub.ReportPeers(report) // telemetry failure must never stall successful sync
}
func (m *Manager) Close() {
	m.once.Do(func() {
		close(m.done)
		if m.udp != nil {
			m.udp.Close()
		}
		if m.sender != nil {
			m.sender.Close()
		}
		if m.server != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if m.server.Shutdown(ctx) != nil {
				m.server.Close()
			}
			cancel()
		}
		m.mu.Lock()
		for _, c := range m.clients {
			c.CloseIdleConnections()
		}
		m.mu.Unlock()
		m.wg.Wait()
		os.RemoveAll(m.cache)
	})
}

type limitedListener struct {
	net.Listener
	slots chan struct{}
	done  <-chan struct{}
}

func (l *limitedListener) Accept() (net.Conn, error) {
	select {
	case l.slots <- struct{}{}:
	case <-l.done:
		return nil, net.ErrClosed
	}
	c, err := l.Listener.Accept()
	if err != nil {
		<-l.slots
		return nil, err
	}
	return &limitedConn{Conn: c, release: func() { <-l.slots }}, nil
}

type limitedConn struct {
	net.Conn
	once    sync.Once
	release func()
}

func (c *limitedConn) Close() error { err := c.Conn.Close(); c.once.Do(c.release); return err }
