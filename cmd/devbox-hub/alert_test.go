package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlertTestCommand(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/gone") {
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	run := func(args ...string) (string, error) {
		c := alertCmd()
		var out bytes.Buffer
		c.SetOut(&out)
		c.SetErr(&out)
		c.SilenceUsage, c.SilenceErrors = true, true
		c.SetArgs(append([]string{"test"}, args...))
		err := c.Execute()
		text := out.String()
		if err != nil {
			text += err.Error()
		}
		if strings.Contains(text, "hush") || strings.Contains(text, srv.URL) {
			t.Fatal("URL leaked: " + text)
		}
		return text, err
	}
	t.Setenv(alertEnv, "")
	if out, err := run(); err == nil || !strings.Contains(out, "Options: 1)") {
		t.Fatal(out)
	}
	if out, err := run("--webhook", srv.URL+"/ok/hush"); err != nil || !strings.Contains(out, "test delivered") {
		t.Fatal(out, err)
	}
	if out, err := run("--webhook", srv.URL+"/gone/hush"); err == nil || !strings.Contains(out, "HTTP 404") || !strings.Contains(out, "(recommended)") {
		t.Fatal(out)
	}
	// The same destinations serve would use: flags and environment, once each.
	t.Setenv(alertEnv, srv.URL+"/gone/hush "+srv.URL+"/ok/hush")
	out, err := run("--webhook", srv.URL+"/ok/hush")
	if err == nil || !strings.Contains(out, "testing 2 webhooks") || !strings.Contains(out, "test delivered") || !strings.Contains(out, "HTTP 404") {
		t.Fatal(out, err)
	}
	t.Setenv(alertEnv, srv.URL+"/gone/hush")
	out, _ = run("--json")
	var res []struct {
		OK     bool
		Status int
		Next   []string
	}
	if json.NewDecoder(strings.NewReader(out)).Decode(&res) != nil || len(res) != 1 || res[0].OK || res[0].Status != 404 || len(res[0].Next) == 0 {
		t.Fatal(out)
	}
}

func TestAlertOptions(t *testing.T) {
	t.Setenv(alertEnv, "https://ntfy.sh/a https://example.com/b")
	o := alertOptions{offlineAfter: 1, diskMB: 1, webhooks: []string{"https://ntfy.sh/a"}}
	if err := o.parse(); err != nil || len(o.hooks) != 2 {
		t.Fatal(err, o.hooks)
	}
	o.ignoreKinds = []string{"nope"}
	if err := o.parse(); err == nil {
		t.Fatal("unknown kind accepted")
	}
	o.ignoreKinds = nil
	for _, mb := range []uint64{1<<40 + 1, 1 << 44, 1<<64 - 1} {
		o.diskMB = mb
		if err := o.parse(); err == nil {
			t.Fatalf("%d MiB accepted", mb)
		}
	}
	o.diskMB, o.webhooks = 1<<40, []string{"hush"}
	if err := o.parse(); err == nil {
		t.Fatal("bad URL accepted")
	}
	o.diskMB = 1
	if err := o.parse(); err == nil || strings.Contains(err.Error(), "hush") {
		t.Fatal(err)
	}
}
