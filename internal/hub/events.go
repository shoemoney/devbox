package hub

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/shoemoney/devbox/pkg/proto"
)

// broker fans hub change events out to connected SSE subscribers. A slow
// subscriber's events are dropped rather than blocking the push path — the
// device re-syncs via Head() regardless, so a missed nudge is harmless.
type broker struct {
	mu      sync.Mutex
	subs    map[chan proto.Event]string
	devices map[chan proto.Event]string // channel -> share filter ("" = all shares)

	done      chan struct{} // closed once to tell every SSE handler to return
	closeOnce sync.Once
}

func newBroker() *broker {
	return &broker{subs: map[chan proto.Event]string{}, devices: map[chan proto.Event]string{}, done: make(chan struct{})}
}

// shutdown signals every active SSE handler to return. Without it, graceful
// shutdown waits the full drain timeout because long-lived /v1/events streams
// never go idle on their own (every connected client daemon holds one).
func (b *broker) shutdown() { b.closeOnce.Do(func() { close(b.done) }) }

func (b *broker) sub(share string, device ...string) chan proto.Event {
	ch := make(chan proto.Event, 16)
	b.mu.Lock()
	b.subs[ch] = share
	if len(device) > 0 {
		b.devices[ch] = device[0]
	}
	b.mu.Unlock()
	return ch
}

func (b *broker) unsub(ch chan proto.Event) {
	b.mu.Lock()
	if _, ok := b.subs[ch]; ok {
		delete(b.subs, ch)
		delete(b.devices, ch)
		close(ch)
	}
	b.mu.Unlock()
}

// publish delivers ev to every subscriber whose filter matches. Held under the
// same lock as unsub, so a channel is never sent-to after it is closed.
func (b *broker) publish(ev proto.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for ch, filter := range b.subs {
		if ev.Kind == "assignments" && b.devices[ch] != ev.Device {
			continue
		}
		if filter != "" && filter != ev.Share {
			continue
		}
		select {
		case ch <- ev:
		default: // Head events have the existing rescan backstop. Desired state cannot be dropped.
			if ev.Kind == "assignments" {
				select {
				case <-ch:
				default:
				}
				ch <- ev
			}
		}
	}
}

// handleEvents streams change events to a device as Server-Sent Events.
// CloseEventStreams makes every active /v1/events handler return promptly, so a
// graceful Shutdown isn't held hostage by long-lived SSE streams (every connected
// client daemon holds one). Wire it via http.Server.RegisterOnShutdown.
func (s *Server) CloseEventStreams() { s.broker.shutdown() }

// RevokeDevice serializes revocation with stream registration so an already
// authenticated request cannot register a stream after revocation closes it.
func (s *Server) RevokeDevice(id string) error {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if err := s.db.Revoke(id); err != nil {
		return err
	}
	s.clients.Delete(id)
	for done := range s.streams[id] {
		close(done)
	}
	delete(s.streams, id)
	return nil
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request, deviceID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	if share := r.URL.Query().Get("share"); share != "" && !s.mayRead(w, deviceID, share) {
		return
	}
	s.streamMu.Lock()
	revoked, err := s.db.Revoked(deviceID)
	if err != nil || revoked {
		s.streamMu.Unlock()
		writeErr(w, http.StatusUnauthorized, "device revoked")
		return
	}
	done := make(chan struct{})
	if s.streams[deviceID] == nil {
		s.streams[deviceID] = map[chan struct{}]struct{}{}
	}
	s.streams[deviceID][done] = struct{}{}
	s.streamMu.Unlock()
	defer func() { s.streamMu.Lock(); delete(s.streams[deviceID], done); s.streamMu.Unlock() }()
	disconnect := s.dash.Connection(deviceID, r.RemoteAddr)
	defer disconnect()
	deviceFilter := ""
	if r.URL.Query().Get("assignments") == "1" {
		deviceFilter = deviceID
	}
	ch := s.broker.sub(r.URL.Query().Get("share"), deviceFilter)
	defer s.broker.unsub(ch)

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
		case <-r.Context().Done():
			return
		case <-done:
			return
		case <-s.broker.done: // server shutting down — return so the conn goes idle and Shutdown completes fast
			return
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n") // comment line keeps idle proxies from closing us
			flusher.Flush()
		case ev := <-ch:
			if ev.Kind == "assignments" && (ev.Device != deviceID || r.URL.Query().Get("assignments") != "1") {
				continue
			}
			if ev.Kind != "assignments" && ev.Share != "" {
				// Per-device gate: a removed assignment stops head events at once.
				if ok, err := s.db.DeviceMayRead(deviceID, ev.Share); err != nil || !ok {
					continue
				}
			}
			b, _ := json.Marshal(ev)
			fmt.Fprintf(w, "data: %s\n\n", b)
			flusher.Flush()
		}
	}
}
