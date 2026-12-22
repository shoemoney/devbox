package dashboard

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

func TestClientsReportsBuild(t *testing.T) {
	db, err := meta.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, v := range map[string]string{"old": "v2.6.3", "new": "v2.7.0", "dev": "0.0.0-dev", "silent": ""} {
		if err := db.AddDevice(id, id, []byte("pub"), 1); err != nil {
			t.Fatal(err)
		}
		if v != "" {
			if err := db.SetDeviceClient(id, v, "linux", "arm"); err != nil {
				t.Fatal(err)
			}
		}
	}
	d := New(db, "v2.7.0")
	defer d.Close()
	w := httptest.NewRecorder()
	d.handleClients(w, httptest.NewRequest("GET", "/api/clients", nil))
	var got []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err, w.Body.String())
	}
	for _, c := range got {
		id := c["id"].(string)
		if c["update_available"] != (id == "old") {
			t.Errorf("%s update_available = %v", id, c["update_available"])
		}
		os := "linux"
		if id == "silent" {
			os = ""
		}
		if c["client_os"] != os {
			t.Errorf("%s client_os = %v", id, c["client_os"])
		}
	}
}
