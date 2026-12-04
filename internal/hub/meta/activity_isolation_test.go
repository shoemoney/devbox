package meta

import (
	"context"
	"encoding/json"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestActivitySearchSyncIsolation(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.AddDevice("device", "test", []byte("key"), 0); err != nil {
		t.Fatal(err)
	}
	if err := d.IssueBearer("device", "bearer"); err != nil {
		t.Fatal(err)
	}
	files := make([]map[string]any, 300)
	for i := range files {
		files[i] = map[string]any{"path": "src/a-long-file-name/never-matches.go", "change": "added", "size": 123}
	}
	payload, _ := json.Marshal(map[string]any{"files": files})
	tx, err := d.sql.Begin()
	if err != nil {
		t.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO dashboard_activity(ts,device,share,type,payload) VALUES(1,'device','work','transfer',?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10000; i++ {
		if _, err := stmt.Exec(string(payload)); err != nil {
			t.Fatal(err)
		}
	}
	stmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	reader, owned, err := d.ActivityReader()
	if err != nil {
		t.Fatal(err)
	}
	if !owned {
		t.Fatal("disk reader reused sync connection")
	}
	defer reader.Close()
	for _, tc := range []struct {
		name string
		db   *DB
	}{{"before_shared_connection", d}, {"after_read_only_connection", reader}} {
		t.Run(tc.name, func(t *testing.T) {
			done := make(chan error, 1)
			started := time.Now()
			go func() {
				_, err := tc.db.ActivityLog(ActivityFilter{Path: "not-present-anywhere", Limit: 201})
				done <- err
			}()
			deadline := time.Now().Add(10 * time.Second)
			for tc.db.sql.Stats().InUse == 0 {
				select {
				case err := <-done:
					t.Fatalf("search ended before lookup: %v", err)
				default:
				}
				if time.Now().After(deadline) {
					t.Fatal("search never started")
				}
				runtime.Gosched()
			}
			lookupStart := time.Now()
			id, ok, err := d.DeviceByBearer("bearer")
			latency := time.Since(lookupStart)
			if err != nil || !ok || id != "device" {
				t.Fatalf("bearer %s %v %v", id, ok, err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			t.Logf("10,000 rows x 300 paths: search=%v bearer_lookup=%v", time.Since(started), latency)
			if tc.db == reader && latency > 500*time.Millisecond {
				t.Fatalf("read-only search delayed sync by %v", latency)
			}
		})
	}
	// Read-only protection is real, not merely an independent writer connection.
	if _, err := reader.sql.Exec(`DELETE FROM dashboard_activity`); err == nil {
		t.Fatal("reader permitted mutation")
	}
}

func TestActivityReaderURIAndCancellation(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "hub #&.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.AddActivity(Activity{Type: "connect", Payload: json.RawMessage(`{"files":[]}`)}); err != nil {
		t.Fatal(err)
	}
	reader, owned, err := d.ActivityReader()
	if err != nil {
		t.Fatal(err)
	}
	if !owned {
		t.Fatal("expected independent reader")
	}
	defer reader.Close()
	rows, err := reader.ActivityLog(ActivityFilter{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("escaped path reader: rows=%d err=%v", len(rows), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := reader.ActivityLogContext(ctx, ActivityFilter{}); err == nil {
		t.Fatal("canceled query succeeded")
	}
}
