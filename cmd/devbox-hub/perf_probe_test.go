// Test-only runtime probe used by scripts/perf-budget.sh. Production builds
// contain none of this. PERF_RUNTIME_ADDR must be loopback and is set only on
// the measured daemon, never ordinary test runs.
package main

import (
	"encoding/json"
	"net"
	"net/http"
	_ "net/http/pprof"
	"os"
	"runtime"
)

func init() {
	addr := os.Getenv("PERF_RUNTIME_ADDR")
	if addr == "" {
		return
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		panic("PERF_RUNTIME_ADDR must be IPv4 loopback")
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		panic(err)
	}
	http.HandleFunc("/perf/runtime", func(w http.ResponseWriter, r *http.Request) {
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		json.NewEncoder(w).Encode(map[string]any{"goroutines": runtime.NumGoroutine(), "heap_alloc": m.HeapAlloc, "heap_sys": m.HeapSys, "total_alloc": m.TotalAlloc, "num_gc": m.NumGC})
	})
	go http.Serve(listener, nil)
	main()
	os.Exit(0)
}
