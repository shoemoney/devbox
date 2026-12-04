package meta

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestActivityMigrationExistingDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	raw, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = raw.Exec(baselineSchema); e != nil {
		t.Fatal(e)
	}
	for _, m := range migrations[:3] {
		if _, e = raw.Exec(m); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = raw.Exec(`PRAGMA user_version=3; INSERT INTO devices(id,name,pubkey) VALUES('existing','laptop',X'00')`); e != nil {
		t.Fatal(e)
	}
	raw.Close()
	db, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	ds, e := db.Devices()
	if e != nil || len(ds) != 1 || ds[0].ID != "existing" {
		t.Fatalf("old data %v %v", ds, e)
	}
	if _, e = db.AddActivity(Activity{TS: 1, Device: "existing", Type: "connect", Payload: []byte(`{"files":[]}`)}); e != nil {
		t.Fatal(e)
	}
	rows, e := db.ActivityLog(ActivityFilter{})
	if e != nil || len(rows) != 1 {
		t.Fatalf("activity %v %v", rows, e)
	}
}
