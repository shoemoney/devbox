package hub

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
)

// Measures the blob handler with dashboard instrumentation enabled, including
// actual disk reads and response writes. Auth lookup is outside this handler.
func BenchmarkBlobGETDashboard(b *testing.B) {
	db, err := meta.Open(":memory:")
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	store, err := blobstore.NewDisk(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	data := bytes.Repeat([]byte("x"), 4096)
	hash := chunk.Hash(data)
	if err := store.Put(hash, data); err != nil {
		b.Fatal(err)
	}
	d := dashboard.New(db, "bench")
	defer d.Close()
	s := NewServer(db, store).WithDashboard(d)
	req := httptest.NewRequest("GET", "/v1/blobs/"+hash, nil)
	req.SetPathValue("hash", hash)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := httptest.NewRecorder()
		s.handleGetBlob(res, req, "device")
		if res.Code != 200 || res.Body.Len() != len(data) {
			b.Fatalf("GET: %d bytes=%d", res.Code, res.Body.Len())
		}
	}
}
