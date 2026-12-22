// Package watch reports debounced "something changed" signals for a directory
// tree, using fsnotify with recursive (re-)subscription as subdirectories appear.
package watch

import (
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/shoemoney/devbox/internal/ignore"
)

// Watcher emits a coalesced signal on Events() after the tree has been quiet for
// the debounce interval following one or more filesystem changes.
type Watcher struct {
	root     string
	ig       *ignore.Matcher
	fsw      *fsnotify.Watcher
	events   chan struct{}
	done     chan struct{}
	debounce time.Duration
}

// New starts watching root (recursively) with the given debounce interval.
func New(root string, debounce time.Duration) (*Watcher, error) {
	return NewWithIgnore(root, debounce, nil)
}

// NewWithIgnore skips excluded directories and events using the same shared
// rules and device-local layering as sync. Rule edits rebuild subscriptions,
// so newly included existing directories start being watched without restart.
func NewWithIgnore(root string, debounce time.Duration, extra []string) (*Watcher, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	// A mount folder may be a symlink, which a walk does not enter. The rescan
	// covers one that cannot be followed yet, such as an unmounted drive.
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	ig, err := ignore.Load(root, extra)
	if err != nil {
		return nil, err
	}
	fsw, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	w := &Watcher{
		root: root, ig: ig,
		fsw:      fsw,
		events:   make(chan struct{}, 1),
		done:     make(chan struct{}),
		debounce: debounce,
	}
	if err := w.addTree(root); err != nil {
		fsw.Close()
		return nil, err
	}
	go w.loop()
	return w, nil
}

// Events delivers a signal each time a debounced batch of changes settles.
func (w *Watcher) Events() <-chan struct{} { return w.events }

// Close stops the watcher.
func (w *Watcher) Close() error {
	close(w.done)
	return w.fsw.Close()
}

// addTree adds a watch on root and every directory beneath it. fsnotify watches
// a single directory level, so we subscribe each dir (and re-add new ones live).
func (w *Watcher) addTree(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // ponytail: skip unreadable dirs rather than abort the whole add
		}
		if d.IsDir() {
			rel, _ := filepath.Rel(w.root, p)
			if rel != "." && w.ig.Match(filepath.ToSlash(rel), true) {
				return filepath.SkipDir
			}
			_ = w.fsw.Add(p)
		}
		return nil
	})
}

func (w *Watcher) loop() {
	var timer *time.Timer
	var timerC <-chan time.Time
	rulesDirty := false
	for {
		select {
		case <-w.done:
			return
		case ev, ok := <-w.fsw.Events:
			if !ok {
				return
			}
			rel, err := filepath.Rel(w.root, ev.Name)
			if err != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			if ignore.IsFile(rel) {
				w.ig.Refresh()
				rulesDirty = true
			} else {
				info, _ := os.Lstat(ev.Name) // a link is a file here; never follow it
				if w.ig.Match(rel, info != nil && info.IsDir()) {
					continue
				}
			}
			if ev.Op&fsnotify.Create != 0 {
				if info, err := os.Lstat(ev.Name); err == nil && info.IsDir() {
					_ = w.addTree(ev.Name) // watch newly-created subdirs
				}
			}
			if timer == nil {
				timer = time.NewTimer(w.debounce)
			} else {
				// Stop and drain any already-buffered tick before Reset, so a
				// tick that fired concurrently with this event can't leak through
				// and trigger a premature (pre-debounce) signal.
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				timer.Reset(w.debounce)
			}
			timerC = timer.C
		case <-timerC:
			timerC = nil
			// A pull can write hundreds of rule files. Rebuild subscriptions
			// once per settled batch, never once per fsnotify event.
			if rulesDirty {
				rulesDirty = false
				w.ig.Refresh()
				for _, dir := range w.fsw.WatchList() {
					r, _ := filepath.Rel(w.root, dir)
					if r != "." && w.ig.Match(filepath.ToSlash(r), true) {
						_ = w.fsw.Remove(dir)
					}
				}
				_ = w.addTree(w.root)
			}
			select {
			case w.events <- struct{}{}:
			default: // a pending signal is already queued; coalesce
			}
		case _, ok := <-w.fsw.Errors:
			if !ok {
				return
			}
		}
	}
}
