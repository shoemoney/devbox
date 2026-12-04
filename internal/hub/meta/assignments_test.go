package meta

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/pkg/proto"
)

func TestAssignmentMigrationAndRoles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, e := sql.Open("sqlite", path)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = raw.Exec(baselineSchema); e != nil {
		t.Fatal(e)
	}
	for i, m := range migrations[:len(migrations)-1] {
		if _, e = raw.Exec(m + fmt.Sprintf(";PRAGMA user_version=%d", i+1)); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = raw.Exec(`INSERT INTO devices(id,name,pubkey) VALUES('a','box',X'01');INSERT INTO shares(name,created_by,created_at) VALUES('old','a',1)`); e != nil {
		t.Fatal(e)
	}
	raw.Close()
	db, e := Open(path)
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if e = db.AssignShare("a", "old", "/project", "ro", ""); e != nil {
		t.Fatal(e)
	}
	role, _, _, e := db.EffectiveMember("a", "old")
	if e != nil || role != RoleViewer {
		t.Fatalf("viewer: %d %v", role, e)
	}
	if w, _ := db.AssignmentWritable("a", "old"); w {
		t.Fatal("ro writable")
	}
	if e = db.AssignShare("a", "old", "/project", "rw", ""); e != nil {
		t.Fatal(e)
	}
	role, _, _, _ = db.EffectiveMember("a", "old")
	if role != RoleEditor {
		t.Fatalf("editor: %d", role)
	}
	a, _ := db.Assignments("a")
	if len(a) != 1 || a[0].Revision != 2 {
		t.Fatalf("%+v", a)
	}
	if ok, e := db.ReportAssignment("a", proto.AssignmentStatus{Share: "old", Revision: 1, Managed: true, State: "syncing"}); e != nil || ok {
		t.Fatal("stale report accepted", e)
	}
	if ok, e := db.RemoveAssignment("a", "old"); e != nil || !ok {
		t.Fatal(e)
	}
	if w, _ := db.AssignmentWritable("a", "old"); w {
		t.Fatal("removed writable")
	}
	names, _ := db.ShareNames()
	if len(names) != 1 {
		t.Fatal("share removed")
	}
	if e = db.CreateManagedShare("bad", "missing", "/tmp"); e == nil {
		t.Fatal("unknown client accepted")
	}
	names, _ = db.ShareNames()
	if len(names) != 1 {
		t.Fatal("failed creation was not atomic")
	}
	if e = db.CreateManagedShare("OLD", "", ""); e == nil {
		t.Fatal("case collision")
	}
}

func TestAssignmentReservesFirstPublicationForSource(t *testing.T) {
	db := open(t)
	for _, id := range []string{"source", "receiver"} {
		if e := db.AddDevice(id, id, []byte(id), 1); e != nil {
			t.Fatal(e)
		}
	}
	if e := db.CreateManagedShare("project", "source", "/project"); e != nil {
		t.Fatal(e)
	}
	if e := db.AssignShare("receiver", "project", "", "rw", ""); e != nil {
		t.Fatal(e)
	}
	if w, e := db.AssignmentWritable("source", "project"); e != nil || !w {
		t.Fatal("source denied", e)
	}
	if w, e := db.AssignmentWritable("receiver", "project"); e != nil || w {
		t.Fatal("receiver can replace offline source with empty head", e)
	}
	if _, e := db.sql.Exec(`UPDATE shares SET head_snapshot='seed' WHERE name='project'`); e != nil {
		t.Fatal(e)
	}
	if w, e := db.AssignmentWritable("receiver", "project"); e != nil || !w {
		t.Fatal("seeded receiver denied", e)
	}
}
