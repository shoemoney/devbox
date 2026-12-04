package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// PERF_WATCH_ROOT lets the resource harness measure the exact source fixture,
// including ignored dependency directories. Standalone runs use 2,500 dirs.
// B/op measures setup allocations, not retained heap or kernel inotify memory.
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
		w, err := New(root, 300*time.Millisecond)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(w.fsw.WatchList())), "watches")
		if err := w.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
