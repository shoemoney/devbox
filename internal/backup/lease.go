package backup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Destinations without flock (S3) coordinate readers and retention with lease
// objects. Each side writes its own lease first and then looks for the other's,
// so, with S3's read-after-write consistency, at least one of the two sees the
// other. A lease expires on its own if its owner dies.

// ErrDenied means the credentials may not perform the operation.
var ErrDenied = errors.New("backup: access denied")

var leaseTTL = 10 * time.Minute

const (
	readLease  = "read"
	pruneLease = "prune"
	writeLease = "write"
)

// takeLease writes a lease and keeps it fresh until released.
func takeLease(ctx context.Context, d Dest, kind string) (func(), error) {
	id, err := newHubID()
	if err != nil {
		return nil, err
	}
	key := "leases/" + kind + "-" + id
	put := func(ctx context.Context) error {
		return d.Put(ctx, key, []byte(time.Now().Add(leaseTTL).UTC().Format(time.RFC3339Nano)))
	}
	if err := put(ctx); err != nil {
		return nil, err
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		t := time.NewTicker(leaseTTL / 3)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				if err := put(ctx); err != nil {
					warn(d, "⚠️  could not renew the destination lease: "+err.Error())
				}
			}
		}
	}()
	return func() {
		close(stop)
		wg.Wait()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		_ = d.Delete(ctx, key) // it expires anyway
	}, nil
}

// writeLock keeps a second backup, from this hub or another, away from a
// destination for a whole run. Local destinations are already locked by Run.
func writeLock(ctx context.Context, d Dest) (func(), error) {
	if _, ok := d.(localDest); ok {
		return func() {}, nil
	}
	release, err := takeLease(ctx, d, writeLease)
	if err != nil {
		return nil, err
	}
	n, err := leased(ctx, d, writeLease)
	if err == nil && n > 1 { // ours is one
		err = fmt.Errorf("another backup is writing to this destination (a killed run's lease expires after %s): %w", leaseTTL, ErrBusy)
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// leased counts the unexpired leases of kind, clearing stale ones.
func leased(ctx context.Context, d Dest, kind string) (int, error) {
	objs, err := d.List(ctx, "leases/"+kind+"-")
	if err != nil {
		return 0, err
	}
	found := 0
	for key := range objs {
		b, err := d.Get(ctx, key)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if until, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(string(b))); err == nil && time.Now().Before(until) {
			found++
			continue
		}
		_ = d.Delete(ctx, key)
	}
	return found, nil
}

func warn(d Dest, msg string) {
	if w, ok := d.(interface{ warn(string) }); ok {
		w.warn(msg)
	}
}

// readLock keeps retention away from a destination while it is read.
func readLock(ctx context.Context, d Dest) (func(), error) {
	// A directory with no backup in it has nothing to protect, and gets no file.
	if ok, err := holdsBackup(ctx, d); err != nil || !ok {
		return func() {}, err
	}
	if l, ok := d.(localDest); ok {
		return lockRead(l.root, ".backup.lock")
	}
	release, err := takeLease(ctx, d, readLease)
	if errors.Is(err, ErrDenied) {
		warn(d, "⚠️  read-only credentials: retention cannot be held off while reading. Options: 1) make sure no backup to this prefix runs meanwhile (recommended); 2) use credentials that may write leases/")
		release, err = func() {}, nil
	}
	if err != nil {
		return nil, err
	}
	busy, err := leased(ctx, d, pruneLease)
	if err == nil && busy > 0 {
		err = fmt.Errorf("retention is deleting old snapshots at this destination right now: %w", ErrBusy)
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// pruneLock announces retention on a destination without flock, and refuses if
// someone is reading. Local destinations are already locked by Run.
func pruneLock(ctx context.Context, d Dest) (func(), error) {
	if _, ok := d.(localDest); ok {
		return func() {}, nil
	}
	release, err := takeLease(ctx, d, pruneLease)
	if err != nil {
		return nil, err
	}
	busy, err := leased(ctx, d, readLease)
	if err == nil && busy > 0 {
		err = errors.New("nothing pruned: a restore or verify is reading this destination; retention runs again with the next backup")
	}
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}
