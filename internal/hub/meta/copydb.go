package meta

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// CopyDatabase writes a consistent, verified, owner-only copy of the database at src
// to dst without migrating either. dst must not exist.
func CopyDatabase(src, dst string) (err error) {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	// VACUUM INTO accepts an empty file, so the copy is private from the start.
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(dst)
		}
	}()
	db, err := sql.Open("sqlite", src)
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := db.Exec(`PRAGMA busy_timeout=30000`); err != nil {
		return err
	}
	if _, err := db.Exec(`VACUUM INTO '` + strings.ReplaceAll(dst, "'", "''") + `'`); err != nil {
		return err
	}
	copied, err := sql.Open("sqlite", dst)
	if err != nil {
		return err
	}
	var check string
	err = copied.QueryRow(`PRAGMA quick_check`).Scan(&check)
	if e := copied.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("the backup failed its integrity check: " + check)
	}
	if f, err = os.OpenFile(dst, os.O_RDWR, 0); err != nil {
		return err
	}
	defer f.Close()
	if err := f.Sync(); err != nil {
		return fmt.Errorf("flush backup: %w", err)
	}
	return nil
}

// Checkpoint folds a stopped database's write-ahead log into its main file.
func Checkpoint(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	defer db.Close()
	var busy, frames, done int
	if err := db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &done); err != nil {
		return err
	}
	if busy != 0 {
		return errors.New("the database is in use")
	}
	return nil
}
