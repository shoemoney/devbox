package meta

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
)

func TestClientVersionMigrationFromV9(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub db#1.db") // URI metacharacters
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(baselineSchema); err != nil {
		t.Fatal(err)
	}
	for i, m := range migrations[:9] {
		if _, err = raw.Exec(m + fmt.Sprintf(";PRAGMA user_version=%d", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = raw.Exec(`INSERT INTO devices(id,name,pubkey) VALUES('a','box',X'01')`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	if v, err := ReadSchemaVersion(path); err != nil || v != 9 {
		t.Fatal(v, err)
	}
	if v, _ := ReadSchemaVersion(path); v != 9 {
		t.Fatal("reading the version migrated the database")
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	devs, err := db.Devices()
	if err != nil || len(devs) != 1 || devs[0].ClientVersion != "" {
		t.Fatal(devs, err)
	}
	if err := db.SetDeviceClient("a", "v2.7.0", "linux", "arm64"); err != nil {
		t.Fatal(err)
	}
	devs, _ = db.Devices()
	if d := devs[0]; d.ClientVersion != "v2.7.0" || d.ClientOS != "linux" || d.ClientArch != "arm64" {
		t.Fatal(d)
	}
	if v, err := ReadSchemaVersion(path); err != nil || v != SchemaVersion() || v < 10 {
		t.Fatal(v, err)
	}
}
