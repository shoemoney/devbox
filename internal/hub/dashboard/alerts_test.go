package dashboard

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAlertsRoute(t *testing.T) {
	d := New(nil, "test")
	defer d.Close()
	get := func(remote string) (int, string) {
		r := httptest.NewRequest("GET", "http://127.0.0.1/api/alerts", nil)
		r.RemoteAddr = remote
		w := httptest.NewRecorder()
		d.Handler().ServeHTTP(w, r)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, body := get("127.0.0.1:1"); code != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Fatal(code, body)
	}
	d.SetAlerts(func() any { return map[string]any{"enabled": true} })
	if code, body := get("127.0.0.1:1"); code != 200 || body != `{"enabled":true}` {
		t.Fatal(code, body)
	}
	if code, _ := get("203.0.113.9:1"); code != 401 {
		t.Fatal("must be gated like the other views:", code)
	}
	var none *Dashboard
	none.SetAlerts(nil)
}
