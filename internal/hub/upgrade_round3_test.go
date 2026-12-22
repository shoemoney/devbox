package hub

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/pkg/proto"
)

// Item 5: one window, one write, however many requests arrive at once; revoking
// a box forgets it.
func TestClientWindowIsAtomic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	db, err := meta.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TABLE writes(n);
		CREATE TRIGGER t AFTER UPDATE OF client_version ON devices BEGIN INSERT INTO writes VALUES(1); END`); err != nil {
		t.Fatal(err)
	}
	s := NewServer(db, store)
	for round := range 20 {
		id := string(rune('a' + round))
		db.AddDevice(id, id, []byte("pub"), 1)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range 16 {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.Header.Set(proto.ClientHeader, "v1.0."+string(rune('0'+i%10))+" linux/amd64")
			wg.Go(func() { <-start; s.recordClient(id, req) })
		}
		close(start)
		wg.Wait()
	}
	var n int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM writes`).Scan(&n); err != nil || n != 20 {
		t.Fatal("writes:", n, err)
	}
	if err := s.RevokeDevice("a"); err != nil {
		t.Fatal(err)
	}
	if _, cached := s.clients.Load("a"); cached {
		t.Fatal("revoked box still cached")
	}
}
