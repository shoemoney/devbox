package meta

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Idle folds a stopped database's write-ahead log into its main file and fails
// if anything else has it open. SQLite removes the log only when the last
// connection closes, so a log that survives belongs to someone.
func Idle(path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	var busy, frames, done int
	_, err = db.Exec(`PRAGMA busy_timeout=2000`)
	if err == nil {
		err = db.QueryRow(`PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &frames, &done)
	}
	if e := db.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if _, err := os.Stat(path + "-wal"); busy != 0 || err == nil {
		return errors.New("another process has the database open")
	}
	return nil
}

// acknowledged lists what a hub tells a caller it has done: pushes, joins,
// invites, members, revocations and the like. The named columns are only
// reports from boxes, or bookkeeping, and may be lost.
var acknowledged = map[string][]string{
	"devices":          {"last_seen", "client_version", "client_os", "client_arch"},
	"tokens":           nil,
	"shares":           nil,
	"deleted_shares":   nil,
	"snapshots":        nil,
	"access":           nil,
	"principals":       nil,
	"members":          nil,
	"invites":          nil,
	"assignments":      {"state", "error", "actual_path"},
	"dashboard_enroll": nil,
}

// AcceptedChanges names the tables in current that hold acknowledged work the
// backup lacks. It compares only columns the backup has, so a migration's new
// columns do not count.
func AcceptedChanges(backup, current string) ([]string, error) {
	db, err := sql.Open("sqlite", current)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA busy_timeout=10000`); err != nil {
		return nil, err
	}
	if _, err := db.Exec(`ATTACH DATABASE '` + strings.ReplaceAll(backup, "'", "''") + `' AS old`); err != nil {
		return nil, err
	}
	columns := func(schema, table string) ([]string, error) {
		rows, err := db.Query(`SELECT name FROM pragma_table_info(?, ?)`, table, schema)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				return nil, err
			}
			if !slices.Contains(acknowledged[table], c) {
				out = append(out, `"`+c+`"`)
			}
		}
		return out, rows.Err()
	}
	var changed []string
	for table := range acknowledged {
		had, err := columns("old", table)
		if err != nil {
			return nil, err
		}
		query := ""
		if len(had) > 0 {
			list := strings.Join(had, ",")
			diff := func(a, b string) string {
				return fmt.Sprintf(`EXISTS(SELECT %s FROM %s.%s EXCEPT SELECT %s FROM %s.%s)`, list, a, table, list, b, table)
			}
			query = "SELECT " + diff("main", "old") + " OR " + diff("old", "main")
		} else {
			now, err := columns("main", table)
			if err != nil {
				return nil, err
			}
			if len(now) == 0 {
				continue
			}
			query = `SELECT EXISTS(SELECT 1 FROM main.` + table + `)`
			if table == "principals" { // the migration that adds it seeds "owner"
				query = `SELECT EXISTS(SELECT 1 FROM main.principals WHERE id<>'owner')`
			}
		}
		var differs bool
		if err := db.QueryRow(query).Scan(&differs); err != nil {
			return nil, err
		}
		if differs {
			changed = append(changed, table)
		}
	}
	slices.Sort(changed)
	return changed, nil
}
