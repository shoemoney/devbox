package hub_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/secret"
	"github.com/shoemoney/devbox/internal/syncer"
)

func TestRestoreOfDeletedShareIsNotAServerError(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "old\n"})
	h.push(map[string]any{"a.txt": "new\n"})
	h.during(func() {
		if _, err := h.db.DeleteManagedShare("proj", nil); err != nil {
			t.Error(err)
		}
	})
	if r, code := h.restore(v1, ""); code != 410 {
		t.Fatalf("%d %+v", code, r)
	}
}

// The restore route behind the real listener access rules, not loopback trust.
func TestRestoreRouteAccess(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "old\n"})
	v2 := h.push(map[string]any{"a.txt": "new\n"})
	h.dash.ConfigureAdmin(dashboard.AdminOptions{AdminUsers: []string{"boss@example.com"}})
	login := "viewer@example.com"
	serve := func(o dashboard.ListenerOptions) {
		s := httptest.NewUnstartedServer(nil)
		o.Hosts = []string{s.Listener.Addr().String()}
		s.Config.Handler = h.dash.HandlerFor(o)
		s.Start()
		t.Cleanup(s.Close)
		h.ui = s
	}
	tailnet := dashboard.ListenerOptions{Tailnet: true, WhoIs: func(context.Context, string) (dashboard.TailnetIdentity, error) {
		return dashboard.TailnetIdentity{Login: login}, nil
	}}
	body := `{"snapshot":"` + v1 + `"}`
	expect := func(what, method, path string, header map[string]string, want int) {
		t.Helper()
		b := ""
		if method == http.MethodPost {
			b = body
		}
		if code := h.call(method, path, b, header, nil); code != want {
			t.Fatalf("%s: %d want %d", what, code, want)
		}
	}

	serve(tailnet)
	expect("viewer reads", "GET", "/api/shares/proj/history", nil, 200)
	expect("viewer reads files", "GET", "/api/shares/proj/history/"+v2, nil, 200)
	expect("viewer restores", "POST", "/api/shares/proj/restore", nil, 403)

	h.dash.SetToken("test-token")
	bearer := map[string]string{"Authorization": "Bearer test-token"}
	login = "boss@example.com"
	expect("admin without the token", "POST", "/api/shares/proj/restore", nil, 403)
	serve(dashboard.ListenerOptions{})
	expect("no token", "GET", "/api/shares/proj/history", nil, 401)
	expect("no token restore", "POST", "/api/shares/proj/restore", nil, 401)
	expect("wrong token", "POST", "/api/shares/proj/restore", map[string]string{"Authorization": "Bearer nope"}, 401)
	if h.head() != v2 {
		t.Fatal("head moved")
	}
	expect("token restore", "POST", "/api/shares/proj/restore", bearer, 200)
	if h.head() != v1 {
		t.Fatal("not restored")
	}
}

// Old clients only know Head and Pull; a dashboard restore must reach them.
func TestDashboardRestoreArrivesThroughPlainPull(t *testing.T) {
	h := newHistHub(t)
	v1 := h.push(map[string]any{"a.txt": "old\n", "gone.txt": "g\n"})
	h.push(map[string]any{"a.txt": "new\n", "gone.txt": nil})
	bob, root := h.join("bob"), t.TempDir()
	guard, err := secret.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	ig, err := syncer.LoadIgnore(root)
	if err != nil {
		t.Fatal(err)
	}
	base := ""
	pull := func() {
		t.Helper()
		res, err := syncer.Pull(bob, root, "proj", "", base, "bob", 1, ig, guard, nil)
		if err != nil || len(res.Conflicts)+len(res.Skipped) != 0 {
			t.Fatal(res, err)
		}
		base = res.Base
	}
	pull()
	one, code := h.restore(v1, "gone.txt") // a manifest the hub builds
	if code != 200 {
		t.Fatal(code)
	}
	pull()
	if base != one.Head || !is(root, "gone.txt", "g\n")() || !is(root, "a.txt", "new\n")() {
		t.Fatal("file restore did not arrive")
	}
	if _, code := h.restore(v1, ""); code != 200 {
		t.Fatal(code)
	}
	pull()
	if base != v1 || !is(root, "a.txt", "old\n")() {
		t.Fatal("share restore did not arrive")
	}
}
