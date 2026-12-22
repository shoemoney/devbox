package backup

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// markerKey marks a destination as written by devbox backup. Retention deletes
// files, so it only ever runs on a destination carrying it.
const markerKey = ".devbox-backup"

// hubOnly names things a hub data directory holds and a backup never does.
var hubOnly = []string{dbName + "-wal", dbName + "-shm", hubIDFile, "tailscale/", ".lock", ".serve.lock", ".backup-run.lock"}

func refuseHubDir(ctx context.Context, d Dest) error {
	for _, name := range hubOnly {
		found := false
		if l, ok := d.(localDest); ok {
			_, err := os.Lstat(filepath.Join(l.root, name))
			found = err == nil
			if err != nil && !os.IsNotExist(err) {
				return err
			}
		} else {
			objs, err := d.List(ctx, name)
			if err != nil {
				return err
			}
			found = len(objs) > 0
		}
		if found {
			return fmt.Errorf("%s holds %s, so it is a hub's data directory and not a backup destination. Options: 1) choose a new, empty directory (recommended); 2) use s3://bucket/prefix", d, name)
		}
	}
	return nil
}

// holdsBackup reports whether d has anything a restore could read.
func holdsBackup(ctx context.Context, d Dest) (bool, error) {
	for _, key := range []string{markerKey, dbName, "snapshots/"} {
		objs, err := d.List(ctx, key)
		if err != nil {
			return false, err
		}
		if _, ok := objs[key]; ok || (key == "snapshots/" && len(objs) > 0) {
			return true, nil
		}
	}
	return false, nil
}

// identify makes sure d may be written to and pruned, marking it on first use.
func identify(ctx context.Context, d Dest, adoptLegacy bool) error {
	marked, err := admit(ctx, d, adoptLegacy)
	if err != nil || marked {
		return err
	}
	return d.Put(ctx, markerKey, []byte("devbox hub backup destination\n"))
}

// admit decides, without writing anything, whether d may be backed up into, and
// whether it is marked already. An old-format backup looks exactly like a
// stopped hub's data directory, so it needs adoptLegacy.
func admit(ctx context.Context, d Dest, adoptLegacy bool) (marked bool, err error) {
	if err := refuseHubDir(ctx, d); err != nil {
		return false, err
	}
	objs, err := d.List(ctx, markerKey)
	if err != nil {
		return false, err
	}
	if _, ok := objs[markerKey]; ok {
		return true, nil
	}
	legacy, err := d.List(ctx, dbName)
	if err != nil {
		return false, err
	}
	if _, ok := legacy[dbName]; ok {
		if !adoptLegacy {
			return false, fmt.Errorf("%s holds %s and no backup marker: it is either a backup made by an older devbox or ANOTHER HUB'S DATA DIRECTORY. Nothing was changed. Options: 1) choose a new, empty destination (recommended); 2) if you are sure it is a backup, run `devbox-hub backup %s --data <dir> --adopt-legacy` once", d, dbName, d)
		}
	} else {
		for _, prefix := range []string{"blobs/", "snapshots/"} {
			objs, err := d.List(ctx, prefix)
			if err != nil {
				return false, err
			}
			if len(objs) > 0 {
				return false, fmt.Errorf("%s already holds %s that devbox backup did not mark. Options: 1) choose a new, empty destination (recommended); 2) move that data elsewhere first", d, prefix)
			}
		}
	}
	return false, nil
}
