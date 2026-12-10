package hub

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
)

// No-op storage isolates handler/hash/copy/accounting costs from filesystem
// latency. The disk case measures a warm, already present content-addressed blob;
// fresh-blob fsync throughput is exercised by scripts/perf-budget.sh instead.
type budgetStore struct{ body []byte }

func (s budgetStore) Has(string) (bool, error)   { return true, nil }
func (s budgetStore) Put(string, []byte) error   { return nil }
func (s budgetStore) Get(string) ([]byte, error) { return s.body, nil }
func (s budgetStore) Delete(string) error        { return nil }

type budgetResponse struct {
	header http.Header
	code   int
}

func (w *budgetResponse) Header() http.Header { return w.header }
func (w *budgetResponse) WriteHeader(n int)   { w.code = n }
func (w *budgetResponse) Write(p []byte) (int, error) {
	if w.code == 0 {
		w.code = 200
	}
	return len(p), nil
}

func BenchmarkBlobBudget(b *testing.B) {
	for _, size := range []int{4096, 16 << 10, 64 << 10, 1 << 20} {
		body := bytes.Repeat([]byte("source payload\n"), (size+14)/15)[:size]
		hash := chunk.Hash(body)
		for _, disk := range []bool{false, true} {
			for _, enabled := range []bool{false, true} {
				for _, method := range []string{"PUT", "GET"} {
					b.Run(fmt.Sprintf("%s/%d/disk=%t/dashboard=%t", method, size, disk, enabled), func(b *testing.B) {
						db, err := meta.Open(":memory:")
						if err != nil {
							b.Fatal(err)
						}
						defer db.Close()
						var store blobstore.Store = budgetStore{body}
						if disk {
							d, err := blobstore.NewDisk(b.TempDir())
							if err != nil {
								b.Fatal(err)
							}
							if err := d.Put(hash, body); err != nil {
								b.Fatal(err)
							}
							store = d
						}
						s := NewServer(db, store)
						var dash *dashboard.Dashboard
						if enabled {
							d := dashboard.New(db, "bench")
							dash = d
							defer d.Close()
							s.WithDashboard(d)
						}
						r := httptest.NewRequest(method, "/v1/blob/"+hash, nil)
						r.SetPathValue("hash", hash)
						reader := bytes.NewReader(body)
						w := &budgetResponse{header: make(http.Header)}
						b.SetBytes(int64(size))
						b.ReportAllocs()
						b.ResetTimer()
						for i := 0; i < b.N; i++ {
							w.code = 0
							if method == "PUT" {
								reader.Reset(body)
								r.Body = io.NopCloser(reader)
								s.handleBlob(w, r, "bench")
							} else {
								s.handleGetBlob(w, r, "bench")
							}
							if w.code != 200 {
								b.Fatalf("status %d", w.code)
							}
						}
						b.StopTimer()
						if dash != nil {
							dash.Close()
							r := httptest.NewRecorder()
							dash.Handler().ServeHTTP(r, httptest.NewRequest("GET", "/api/state", nil))
							var state struct {
								LogErrors int64 `json:"log_errors"`
							}
							if err := json.Unmarshal(r.Body.Bytes(), &state); err != nil {
								b.Fatal(err)
							}
							b.ReportMetric(float64(state.LogErrors)/float64(b.N), "log-errors/op")
						}
					})
				}
			}
		}
	}
}
