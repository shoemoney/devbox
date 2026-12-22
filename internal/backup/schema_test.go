package backup

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/shoemoney/devbox/internal/hub/meta"
)

// A backup taken with a new release while a 2.6.3 hub is still installed must
// not migrate that hub's database, and must restore to one it can open.
func TestBackupNeverMigratesTheHub(t *testing.T) {
	f := newFixture(t)
	f.push("one")
	f.db.Close()
	db := filepath.Join(f.data, dbName)
	raw, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`ALTER TABLE devices DROP COLUMN client_version`,
		`ALTER TABLE devices DROP COLUMN client_os`,
		`ALTER TABLE devices DROP COLUMN client_arch`,
		`PRAGMA user_version=9`,
	} {
		if _, err := raw.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	raw.Close()

	d := open(t, t.TempDir(), "")
	f.run(d, 7)
	restored := filepath.Join(t.TempDir(), "restored")
	if _, err := Restore(bg, d, restored, ""); err != nil {
		t.Fatal(err)
	}
	for what, p := range map[string]string{"live": db, "restored": filepath.Join(restored, dbName)} {
		if v, err := meta.ReadSchemaVersion(p); err != nil || v != 9 {
			t.Errorf("%s database is at schema %d (%v), want 9", what, v, err)
		}
	}
}
