package main

import (
	"encoding/json"
	"encoding/xml"
	"github.com/shoemoney/devbox/internal/config"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeviceNameValidation(t *testing.T) {
	for _, n := range []string{"laptop", "Jeremy's laptop", "", "-host", "a\nb", "host ", "‘calc’", strings.Repeat("a", 64)} {
		valid := n == "laptop"
		if (validateDeviceName(n) == nil) != valid {
			t.Errorf("name %q valid=%v", n, valid)
		}
	}
}
func TestJoinNamePrecedence(t *testing.T) {
	for _, tc := range []struct{ env, flag, want string }{{"desktop", "laptop", "laptop"}, {"desktop", "", "desktop"}, {"", "", ""}} {
		t.Run(tc.env+tc.flag, func(t *testing.T) {
			var name string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Name string `json:"name"`
				}
				if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
					t.Error(e)
				}
				name = body.Name
				w.Header().Set("Content-Type", "application/json")
				w.Write([]byte(`{"device_id":"test","bearer":"secret"}`))
			}))
			defer srv.Close()
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("DEVBOX_DEVICE_NAME", tc.env)
			c := joinCmd()
			args := []string{srv.URL, "token"}
			if tc.flag != "" {
				args = append(args, "--name", tc.flag)
			}
			c.SetArgs(args)
			if e := c.Execute(); e != nil {
				t.Fatal(e)
			}
			if tc.want != "" && name != tc.want {
				t.Fatalf("name %q want %q", name, tc.want)
			}
			if name == "" {
				t.Fatal("missing hostname fallback")
			}
		})
	}
}
func TestServicePlans(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, "settings", "devbox")
	exe := filepath.Join(home, `a &b'%$`, "devbox")
	linux, e := planService("linux", home, dir, exe, "test", "1000", true)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(linux.content, "%%$$") || !strings.Contains(linux.content, "Restart=always") || !strings.Contains(linux.content, "service run") || linux.commands[0][0] != "loginctl" {
		t.Fatalf("unsafe/incomplete systemd: %+v", linux)
	}
	mac, e := planService("darwin", home, dir, exe, "test", "1000", true)
	if e != nil {
		t.Fatal(e)
	}
	decoder := xml.NewDecoder(strings.NewReader(mac.content))
	for {
		_, e := decoder.Token()
		if e != nil {
			if e.Error() != "EOF" {
				t.Fatal(e)
			}
			break
		}
	}
	if !strings.Contains(mac.content, "&amp;") {
		t.Fatal(mac.content)
	}
	win, e := planService("windows", home, dir, exe+"‘", "test", "1000", true)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(win.commands[0][4], "‘‘") || !strings.Contains(win.commands[0][4], "ExecutionTimeLimit ([TimeSpan]::Zero)") {
		t.Fatal(win.commands)
	}
	for _, platform := range []string{"linux", "darwin", "windows"} {
		p, e := planService(platform, home, dir, exe, "test", "1000", false)
		if e != nil || len(p.commands) == 0 {
			t.Fatalf("uninstall %s %v", platform, e)
		}
	}
	if serviceName(dir) == serviceName(dir+"2") {
		t.Fatal("config collision")
	}
}
// Install needs a joined box; mounts are optional (dashboard assigns shares later).
// The check must fail before anything is written, so the test never installs a unit.
func TestServiceRequiresJoin(t *testing.T) {
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	dir := filepath.Join(xdg, "devbox")
	if e := config.SaveDaemon(dir, config.Daemon{Hub: "hub"}); e != nil {
		t.Fatal(e)
	}
	c := serviceCmd()
	c.SetArgs([]string{"install"})
	if e := c.Execute(); e == nil || !strings.Contains(e.Error(), "join first") {
		t.Fatalf("install %v", e)
	}
}

func TestServiceWindowsArgument(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`C:\`, `"C:\\"`},
		{`C:\Dev Box`, `"C:\Dev Box"`},
		{`a"b`, `"a\"b"`},
	} {
		if got := serviceWindowsArg(tc.input); got != tc.want {
			t.Fatalf("%q got %q want %q", tc.input, got, tc.want)
		}
	}
}
