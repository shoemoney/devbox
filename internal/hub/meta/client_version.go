package meta

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
)

// SetDeviceClient records a box's build, writing only when it changed.
func (d *DB) SetDeviceClient(id, version, goos, arch string) error {
	var v, o, a string
	if err := d.sql.QueryRow(`SELECT client_version, client_os, client_arch FROM devices WHERE id=?`, id).Scan(&v, &o, &a); err != nil {
		return err
	}
	if v == version && o == goos && a == arch {
		return nil
	}
	_, err := d.sql.Exec(`UPDATE devices SET client_version=?, client_os=?, client_arch=? WHERE id=?`, version, goos, arch, id)
	return err
}

// SchemaVersion is the newest database version this build can open.
func SchemaVersion() int { return len(migrations) }

// ReadSchemaVersion reads a database's version without migrating or changing it.
func ReadSchemaVersion(path string) (int, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return 0, err
	}
	if _, err := os.Stat(abs); err != nil {
		return 0, err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p // Windows drive letter
	}
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: p, RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}).String())
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var v int
	err = db.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}
