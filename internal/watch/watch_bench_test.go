package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// PERF_WATCH_ROOT lets the resource harness measure the exact source fixture,
// including ignored dependency directories. Standalone runs use 2,500 dirs.
// B/op measures setup allocations. retained-B measures the live Go heap delta
// after a GC with the watcher open; neither includes kernel inotify memory.
func BenchmarkWatchBudget(b *testing.B) {
	root := os.Getenv("PERF_WATCH_ROOT")
	if root == "" {
		root = b.TempDir()
		for i := 0; i < 2500; i++ {
			if err := os.Mkdir(filepath.Join(root, fmt.Sprintf("module-%04d", i)), 0755); err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		b.StartTimer()
		w, err := New(root, 300*time.Millisecond)
		if err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		runtime.GC()
		runtime.ReadMemStats(&after)
		runtime.KeepAlive(w)
		b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)), "retained-B")
		b.ReportMetric(float64(len(w.fsw.WatchList())), "watches")
		// Teardown stays outside the timed region.
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
