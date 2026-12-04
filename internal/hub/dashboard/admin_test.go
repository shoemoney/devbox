package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

func adminRequest(d *Dashboard, o ListenerOptions, method, path, remote, token, origin, content, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://hub.test"+path, strings.NewReader(body))
	r.RemoteAddr = remote
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if content != "" {
		r.Header.Set("Content-Type", content)
	}
	w := httptest.NewRecorder()
	d.HandlerFor(o).ServeHTTP(w, r)
	return w
}
func TestAccessMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, remote, token, identity    string
		tailnet, tagged, allow, disabled bool
		view, admin                      int
	}{
		{name: "loopback", remote: "127.0.0.1:123", view: 200, admin: 200},
		{name: "ipv6 loopback", remote: "[::1]:123", view: 200, admin: 200},
		{name: "identified tailnet", remote: "100.64.0.1:123", tailnet: true, identity: "alice@example.com", view: 200, admin: 200},
		{name: "tagged tailnet", remote: "100.64.0.1:123", tailnet: true, identity: "tag:server", tagged: true, view: 200, admin: 403},
		{name: "tagged override", remote: "100.64.0.1:123", tailnet: true, identity: "tag:server", tagged: true, allow: true, view: 200, admin: 200},
		{name: "unknown tailnet", remote: "100.64.0.1:123", tailnet: true, view: 200, admin: 403},
		{name: "unknown override", remote: "100.64.0.1:123", tailnet: true, allow: true, view: 200, admin: 200},
		{name: "plain unauthenticated", remote: "192.0.2.1:123", view: 401, admin: 401},
		{name: "plain token", remote: "192.0.2.1:123", token: "secret", view: 200, admin: 200},
		{name: "plain wrong token", remote: "192.0.2.1:123", token: "bad", view: 401, admin: 401},
		{name: "disabled local", remote: "127.0.0.1:123", disabled: true, view: 200, admin: 403},
		{name: "disabled tailnet", remote: "100.64.0.1:123", tailnet: true, identity: "alice", disabled: true, view: 200, admin: 403},
		{name: "disabled token", remote: "192.0.2.1:123", token: "secret", disabled: true, view: 200, admin: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := liveTest(t)
			d.SetToken("secret")
			d.ConfigureAdmin(AdminOptions{Disabled: tc.disabled, AllowTagged: tc.allow, HubURLs: []HubURL{{URL: "http://hub:8080"}}})
			o := ListenerOptions{Tailnet: tc.tailnet, Hosts: []string{"hub.test"}, WhoIs: func(context.Context, string) (string, bool, error) {
				if tc.identity == "" {
					return "", false, errors.New("unknown")
				}
				return tc.identity, tc.tagged, nil
			}}
			w := adminRequest(d, o, "GET", "/api/enroll", tc.remote, tc.token, "", "", "")
			if w.Code != tc.view {
				t.Fatalf("view %d %s", w.Code, w.Body)
			}
			if w.Code == 200 {
				var v struct {
					Admin  bool
					Reason string
				}
				json.Unmarshal(w.Body.Bytes(), &v)
				if v.Admin != (tc.admin == 200) || (!v.Admin && v.Reason == "") {
					t.Fatalf("capability %s", w.Body)
				}
			}
			w = adminRequest(d, o, "POST", "/api/enroll", tc.remote, tc.token, "http://hub.test", "application/json", `{"hub_url":"http://hub:8080"}`)
			if w.Code != tc.admin {
				t.Fatalf("admin %d %s", w.Code, w.Body)
			}
			if w.Code == 200 {
				drain(d)
				rows, _ := d.db.ActivityLog(meta.ActivityFilter{Limit: 10})
				expectedActor := tc.identity
				if !tc.tailnet {
					expectedActor = "dashboard token"
					if strings.Contains(tc.remote, "127.0.0.1") || strings.Contains(tc.remote, "::1") {
						expectedActor = "loopback"
					}
				}
				if expectedActor == "" {
					expectedActor = "unidentified tailnet caller"
				}
				var activity Activity
				if len(rows) == 1 {
					json.Unmarshal(rows[0].Payload, &activity)
				}
				if len(rows) != 1 || activity.Actor != expectedActor {
					t.Fatalf("audit %v", rows)
				}
			}
		})
	}
}
func TestCSRFRebindingAndRateLimit(t *testing.T) {
	d := liveTest(t)
	d.ConfigureAdmin(AdminOptions{HubURLs: []HubURL{{URL: "http://hub:8080"}}})
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	for _, tc := range []struct {
		origin, content string
		code            int
	}{{"https://evil.test", "application/json", 403}, {"null", "application/json", 403}, {"https://hub.test", "application/json", 403}, {"http://hub.test", "text/plain", 415}, {"http://hub.test", "application/x-www-form-urlencoded", 415}, {"http://hub.test", "", 415}} {
		w := adminRequest(d, o, "POST", "/api/enroll", "127.0.0.1:12", "", tc.origin, tc.content, `{"hub_url":"http://hub:8080"}`)
		if w.Code != tc.code {
			t.Fatalf("%+v: %d", tc, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "http://hub.test/api/enroll", nil)
	r.RemoteAddr = "127.0.0.1:12"
	r.Host = "evil.test"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	d.HandlerFor(o).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("rebind allowed")
	}
	r.Host = "hub.test"
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	w = httptest.NewRecorder()
	d.HandlerFor(o).ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("fetch-site allowed")
	}
	for i := 0; i < 11; i++ {
		w := adminRequest(d, o, "POST", "/api/enroll", "127.0.0.1:12", "", "", "application/json", `{"hub_url":"http://hub:8080"}`)
		want := 200
		if i == 10 {
			want = 429
		}
		if w.Code != want {
			t.Fatalf("mint %d: %d %s", i, w.Code, w.Body)
		}
	}
}
func TestEnrollmentCancelExpiryAndNoLeaks(t *testing.T) {
	d := liveTest(t)
	d.ConfigureAdmin(AdminOptions{HubURLs: []HubURL{{URL: "http://hub:8080"}}})
	o := ListenerOptions{Hosts: []string{"hub.test"}}
	w := adminRequest(d, o, "POST", "/api/enroll", "127.0.0.1:12", "", "", "application/json", `{"hub_url":"http://evil.test/$(touch /tmp/pwn)"}`)
	if w.Code != 400 {
		t.Fatal("unoffered URL accepted")
	}
	ch := d.broker.sub()
	defer d.broker.unsub(ch)
	w = adminRequest(d, o, "POST", "/api/enroll", "127.0.0.1:12", "", "", "application/json", `{"hub_url":"http://hub:8080"}`)
	var minted struct {
		ID, Token string
		ExpiresAt int64 `json:"expires_at"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &minted); e != nil || minted.ID == "" || minted.Token == "" || minted.ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("mint %s", w.Body)
	}
	drain(d)
	for _, path := range []string{"/api/enroll", "/api/state", "/api/clients", "/api/log"} {
		w := adminRequest(d, o, "GET", path, "127.0.0.1:12", "", "", "", "")
		if w.Code != 200 || strings.Contains(w.Body.String(), minted.Token) {
			t.Fatalf("GET leak %s", path)
		}
	}
	for len(ch) > 0 {
		ev := <-ch
		b, _ := json.Marshal(ev)
		if strings.Contains(string(b), minted.Token) {
			t.Fatal("event leaked token")
		}
	}
	w = adminRequest(d, o, "DELETE", "/api/enroll/"+minted.ID, "127.0.0.1:12", "", "", "application/json", "")
	if w.Code != 200 {
		t.Fatal(w.Body)
	}
	sum := sha256String(minted.Token)
	if ok, _ := d.db.RedeemToken(sum, time.Now().Unix()); ok {
		t.Fatal("cancelled token redeemed")
	}
	if e := d.db.CreateEnrollment("expired", "expiredhash", 1, time.Now().Unix()-1); e != nil {
		t.Fatal(e)
	}
	pending, e := d.db.PendingEnrollments(time.Now().Unix())
	if e != nil || len(pending) != 0 {
		t.Fatalf("pending %v %v", pending, e)
	}
	if ok, _ := d.db.RedeemToken("expiredhash", time.Now().Unix()); ok {
		t.Fatal("expired token redeemed")
	}
}
func sha256String(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
func TestClientShares(t *testing.T) {
	d := liveTest(t)
	for _, id := range []string{"alice", "bob"} {
		if e := d.db.AddDevice(id, id, []byte(id), 123); e != nil {
			t.Fatal(e)
		}
	}
	d.db.EnsurePrincipal("bob", "Bob", 0)
	d.db.SetDevicePrincipal("bob", "bob")
	d.db.CreateShare("legacy", "alice", 0)
	d.db.CreateShare("explicit", "alice", 0)
	d.db.SetMember("explicit", "owner", meta.RoleEditor, false)
	d.db.SetWritable("alice", "explicit", false)
	d.db.Revoke("bob")
	d.db.AddActivity(meta.Activity{TS: 1, Device: "alice", Type: "transfer", Payload: []byte(`{"type":"transfer","device":"alice","bytes":42}`)})
	d.db.AddActivity(meta.Activity{TS: 2, Device: "alice", Type: "connect", Payload: []byte(`{"type":"connect","device":"alice"}`)})
	w := httptest.NewRecorder()
	d.handleClients(w, httptest.NewRequest("GET", "/api/clients", nil))
	var clients []Client
	json.Unmarshal(w.Body.Bytes(), &clients)
	if len(clients) != 2 || len(clients[0].Shares) != 2 || clients[0].Shares[0].Role != "editor" || clients[0].Shares[0].Writable || clients[0].Principal != "owner" || clients[0].LastSeen != 123 || clients[0].LastTransfer == nil || clients[0].LastTransfer.Bytes != 42 || !clients[1].Revoked || len(clients[1].Shares) != 1 {
		t.Fatalf("clients %s", w.Body)
	}
}
func TestJoinCommandsShellSafety(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "devbox")
	argsFile := filepath.Join(dir, "args")
	marker := filepath.Join(dir, "pwn")
	// The shell never interprets any part of the offered URL or token.
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$ARGS_FILE\"\n"
	if e := os.WriteFile(bin, []byte(script), 0700); e != nil {
		t.Fatal(e)
	}
	evil := "https://hub.test/a'$(touch " + marker + ")`touch " + marker + "`; &x"
	commands := JoinCommands(evil, "abc' $HOME; ")
	for _, platform := range []string{"linux", "macos"} {
		cmd := exec.Command("sh", "-c", commands[platform])
		cmd.Env = append(os.Environ(), "PATH="+dir+":/usr/bin:/bin", "ARGS_FILE="+argsFile)
		if b, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("shell %v %s", e, b)
		}
		b, e := os.ReadFile(argsFile)
		if e != nil || string(b) != "join\n"+evil+"\nabc' $HOME; \n" {
			t.Fatalf("args %q %v", b, e)
		}
	}
	if _, e := os.Stat(marker); !os.IsNotExist(e) {
		t.Fatal("shell injection")
	}
	windows := commands["windows"]
	if !strings.Contains(windows, "-BinDir $dir -NoService") || !strings.Contains(windows, "a''$(touch") || !strings.Contains(windows, releaseURL+"/install.ps1") {
		t.Fatal("invalid PowerShell command")
	}
	for _, u := range []string{"file:///etc/passwd", "https://user:pass@hub", "http://hub?x=1", "http://hub/#x", "http://hub/\n"} {
		if ValidateHubURL(u) == nil {
			t.Fatalf("unsafe URL %q", u)
		}
	}
	for _, u := range []string{"http://127.0.0.1:8080", "https://hub.test/api"} {
		if ValidateHubURL(u) != nil {
			t.Fatalf("valid URL %q", u)
		}
	}
}
