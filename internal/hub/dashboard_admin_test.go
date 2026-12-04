package hub

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestDashboardEnrollmentJoinAndRevocation(t *testing.T) {
	db, e := meta.Open(":memory:")
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	store, e := blobstore.NewDisk(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	d := dashboard.New(db, "test")
	defer d.Close()
	hub := NewServer(db, store).WithDashboard(d)
	api := httptest.NewServer(hub.Handler())
	defer api.Close()
	d.ConfigureAdmin(dashboard.AdminOptions{HubURLs: []dashboard.HubURL{{URL: api.URL}}, Revoke: hub.RevokeDevice})
	dash := httptest.NewServer(d.Handler())
	defer dash.Close()
	mutate := func(method, path, body string) (int, []byte) {
		t.Helper()
		r, e := http.NewRequest(method, dash.URL+path, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Content-Type", "application/json")
		resp, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		b, e := io.ReadAll(resp.Body)
		if e != nil {
			t.Fatal(e)
		}
		return resp.StatusCode, b
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", dash.URL+"/api/events", nil)
	feed, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer feed.Body.Close()
	status, b := mutate("POST", "/api/enroll", `{"hub_url":"`+api.URL+`"}`)
	if status != 200 {
		t.Fatalf("mint %d %s", status, b)
	}
	var minted struct{ ID, Token string }
	json.Unmarshal(b, &minted)
	pub, priv, e := ed25519.GenerateKey(rand.Reader)
	if e != nil {
		t.Fatal(e)
	}
	status, b = do(t, "POST", api.URL+proto.PathJoin, "", mustJSON(t, proto.JoinRequest{Token: minted.Token, Name: "laptop", Pubkey: pub, Signature: ed25519.Sign(priv, proto.JoinChallenge(minted.Token, pub))}))
	if status != 200 {
		t.Fatalf("join %d %s", status, b)
	}
	var joined proto.JoinResponse
	json.Unmarshal(b, &joined)
	scanner := bufio.NewScanner(feed.Body)
	found := false
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, minted.Token) {
			t.Fatal("SSE leaked token")
		}
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var ev dashboard.Event
		json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev)
		if ev.Type == "join" {
			if ev.EnrollID != minted.ID {
				t.Fatalf("join enrollment %s", line)
			}
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("join event missing: %v", scanner.Err())
	}
	if pending, e := db.PendingEnrollments(time.Now().Unix()); e != nil || len(pending) != 0 {
		t.Fatalf("pending %v %v", pending, e)
	}
	if ok, _ := db.RedeemToken(HashToken(minted.Token), time.Now().Unix()); ok {
		t.Fatal("reused token")
	}
	req, _ = http.NewRequestWithContext(ctx, "GET", api.URL+proto.PathEvents, nil)
	req.Header.Set("Authorization", "Bearer "+joined.Bearer)
	stream, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer stream.Body.Close()
	// A second stream verifies all streams for the revoked device are closed.
	stream2, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer stream2.Body.Close()
	status, b = mutate("DELETE", "/api/clients/"+joined.DeviceID, "")
	if status != 200 || string(b) != "{\"ok\":true}\n" {
		t.Fatalf("revoke %d %s", status, b)
	}
	if _, e := io.ReadAll(stream.Body); e != nil {
		t.Fatalf("stream did not close cleanly: %v", e)
	}
	if _, e := io.ReadAll(stream2.Body); e != nil {
		t.Fatalf("second stream: %v", e)
	}
	status, _ = do(t, "GET", api.URL+proto.PathHead+"?share=x", joined.Bearer, nil)
	if status != 401 {
		t.Fatalf("revoked bearer %d", status)
	}
	status, b = mutate("DELETE", "/api/clients/missing", "")
	if status != 404 || !strings.Contains(string(b), `"error"`) {
		t.Fatalf("missing %d %s", status, b)
	}
	for _, path := range []string{"/api/enroll", "/api/clients", "/api/state", "/api/log"} {
		resp, e := http.Get(dash.URL + path)
		if e != nil {
			t.Fatal(e)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.Contains(string(b), minted.Token) {
			t.Fatalf("GET secret %s", path)
		}
	}
	// Revoked streams cannot be resurrected, including requests that authenticated
	// just before revocation (the registration path rechecks under streamMu).
	rr := httptest.NewRecorder()
	hub.handleEvents(rr, httptest.NewRequest("GET", "/v1/events", nil), joined.DeviceID)
	if rr.Code != 401 {
		t.Fatalf("late stream accepted: %d", rr.Code)
	}
}
