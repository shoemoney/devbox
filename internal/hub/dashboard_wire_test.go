package hub

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/shoemoney/devbox/internal/chunk"
	"github.com/shoemoney/devbox/internal/hub/blobstore"
	"github.com/shoemoney/devbox/internal/hub/dashboard"
	"github.com/shoemoney/devbox/internal/hub/meta"
	"github.com/shoemoney/devbox/internal/manifest"
	"github.com/shoemoney/devbox/pkg/proto"
)

func TestDashboardWireAccountingGzip(t *testing.T) {
	for _, compressed := range []bool{false, true} {
		t.Run(map[bool]string{false: "plain", true: "gzip"}[compressed], func(t *testing.T) {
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
			s := NewServer(db, store).WithDashboard(d)
			if e = db.AddDevice("a", "Alice", []byte("key"), 0); e != nil {
				t.Fatal(e)
			}
			body := bytes.Repeat([]byte("sample payload"), 1000)
			hash := chunk.Hash(body)
			wire := body
			if compressed {
				var b bytes.Buffer
				gz := gzip.NewWriter(&b)
				gz.Write(body)
				gz.Close()
				wire = b.Bytes()
			}
			req := httptest.NewRequest("PUT", "/v1/blob/"+hash, bytes.NewReader(wire))
			req.SetPathValue("hash", hash)
			if compressed {
				req.Header.Set("Content-Encoding", "gzip")
			}
			r := httptest.NewRecorder()
			s.handleBlob(r, req, "a")
			if r.Code != 200 {
				t.Fatalf("put %s", r.Body)
			}
			req = httptest.NewRequest("GET", "/v1/blob/"+hash, nil)
			req.SetPathValue("hash", hash)
			if compressed {
				req.Header.Set("Accept-Encoding", "gzip")
			}
			r = httptest.NewRecorder()
			s.handleGetBlob(r, req, "a")
			if r.Code != 200 {
				t.Fatal(r.Code)
			}
			download := r.Body.Len()
			var got []byte
			if compressed {
				gz, e := gzip.NewReader(r.Body)
				if e != nil {
					t.Fatal(e)
				}
				got, _ = io.ReadAll(gz)
				gz.Close()
			} else {
				got = r.Body.Bytes()
			}
			if !bytes.Equal(got, body) {
				t.Fatal("download corruption")
			}
			r = httptest.NewRecorder()
			dr := httptest.NewRequest("GET", "http://127.0.0.1/api/clients", nil)
			dr.RemoteAddr = "127.0.0.1:1000"
			d.Handler().ServeHTTP(r, dr)
			var cs []dashboard.Client
			_ = json.Unmarshal(r.Body.Bytes(), &cs)
			if len(cs) != 1 || cs[0].BytesUp != int64(len(wire)) || cs[0].BytesDown != int64(download) {
				t.Fatalf("wire %s", r.Body)
			}
		})
	}
}

func TestDashboardAcceptedPushRecordsFiles(t *testing.T) {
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
	s := NewServer(db, store).WithDashboard(d)
	if e = db.AddDevice("a", "Alice", []byte("key"), 0); e != nil {
		t.Fatal(e)
	}
	if e = db.CreateShare("work", "a", 1); e != nil {
		t.Fatal(e)
	}
	old := manifest.Manifest{Entries: []manifest.Entry{{Path: "edit.md", Size: 1}, {Path: "gone.md", Size: 2}}}
	cur := manifest.Manifest{Entries: []manifest.Entry{{Path: "edit.md", Size: 3}, {Path: "new.md", Size: 4}}}
	parent := ""
	for _, m := range []manifest.Manifest{old, cur} {
		b, _ := m.Marshal()
		id := m.ID()
		if e = store.Put(id, b); e != nil {
			t.Fatal(e)
		}
		body, _ := json.Marshal(proto.PushRequest{Share: "work", Parent: parent, ManifestHash: id})
		r := httptest.NewRecorder()
		s.handlePush(r, httptest.NewRequest("POST", "/v1/push", bytes.NewReader(body)), "a")
		if r.Code != 200 {
			t.Fatalf("push %s", r.Body)
		}
		parent = id
	}
	d.Close()
	rows, e := db.ActivityLog(meta.ActivityFilter{Type: "transfer", Limit: 10})
	if e != nil || len(rows) != 2 {
		t.Fatalf("records %v %v", rows, e)
	}
	var a dashboard.Activity
	_ = json.Unmarshal(rows[0].Payload, &a)
	if a.FileCount != 3 || a.Bytes != 7 || a.Inferred || len(a.Files) != 3 {
		t.Fatalf("push diff %+v", a)
	}
}
