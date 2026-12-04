# Reproducing the resource budget

Run on Linux from a development checkout with Go 1.27.4, Python 3.11+ and curl:

```sh
scripts/perf-budget.sh --quick
scripts/perf-budget.sh --output /var/tmp/devbox-perf-full
```

The script prints one row per scenario and daemon. `results.json` contains the
same data plus allocation totals, watch counts and retained Go heap. When bpftrace
and passwordless sudo are available, it also counts scheduler wakeup events across
all threads of each daemon. No host settings are changed. Raw
one-second `/proc` samples, process logs, benchmark output and pprof files stay
in the output directory. Temporary binaries, hub storage, client configurations,
working trees, viewers and ports are removed on normal exit, failure, SIGINT or
SIGTERM. Only owned child PIDs are signalled; installed services are untouched.

Full mode measures 300 seconds of small-tree idle and large-tree idle with the
dashboard off and with one connected SSE viewer. The large fixture adds 50,000
64 KiB TypeScript-shaped files in 2,500 source modules (3.052 GiB logical source
content), plus ignored nested dependency directories and a `.devignore`. Three
independently enrolled local daemons mount the same share. One client makes
2,000 small edits over 60 seconds; the others receive them. Bursts run with the
dashboard off, on without viewers, and with one and five SSE viewers. The bulk
scenario adds a 2 GiB random file to the large tree and verifies SHA-256 on all
three copies. Warm-cache hub restart runs after clients stop, preserving the
large hub store. No cache eviction or machine-wide settings are changed.

Quick mode uses 1,000 x 4 KiB files, 100 edits over five seconds, eight-second
idle windows, a 16 MiB bulk file, and five-second CPU profiles. It restarts
clients between dashboard modes to avoid repeated reconnect backoff dominating
the smoke run. Full mode retains clients and their heaps. Quick numbers are
smoke evidence, not estimates of full-size behavior. A warm quick run takes
about two minutes; builds can extend that.

Production CLI binaries enrol and inspect the clients. Measured daemons are
built with `go test -c`: the only additions are environment-gated launchers in
`cmd/devbox/perf_probe_test.go` and `cmd/devbox-hub/perf_probe_test.go`. They invoke
the unchanged main function before the test runner starts and serve a loopback
runtime/pprof listener. Production builds contain none of the probe. The probe
adds a listener goroutine, transient HTTP handlers/connections, a file descriptor
and a small amount of observer CPU/heap; reported counts include these. Runtime
counts are taken every five seconds and at phase endpoints. RSS, CPU time and
FD counts come from `/proc` every second. CPU time is user+system seconds,
not wall seconds. RSS excludes filesystem page cache and kernel inotify memory.
Sampled peak RSS/goroutine counts can miss shorter peaks. Restart evidence also
records the kernel VmHWM at readiness and two seconds later.

`context_switches_s` sums voluntary and involuntary context-switch deltas across
live threads. It is a scheduler activity proxy, **not exact wakeups per second**.
The kernel does not expose a process wakeup counter through these `/proc` files.
The optional BPF raw sched_wakeup tracepoint supplies `wakeups_s` separately. It
filters tasks by the parent harness process and aggregates by thread-group ID,
including new threads and restarted daemons. One-second buckets can straddle phase
boundaries by up to one bucket; tracing and runtime observers contribute wakeups.
Without BPF privileges the field is null, never a fabricated zero. `--no-wakeups`
explicitly disables tracing.
New/departed threads can make this proxy an underestimate. Observer requests and
CPU profiling contribute to it. Inotify watch counts come from `fdinfo`.

`GOMAXPROCS=4` and `GOFLAGS=-p=4` are the defaults; override them explicitly to
study another CPU budget. No GOMEMLIMIT tuning is applied. The script aborts if
measured daemons exceed 16,000 MiB combined RSS; `--max-rss-mib` changes this
safety cutoff. Do not exceed your development session's memory cap.

The paired blob benchmarks run directly over `handleBlob` and `handleGetBlob`,
with identical request/response scaffolding and dashboard nil versus enabled.
They cover 4 KiB, 16 KiB, 64 KiB and 1 MiB payloads, an in-memory no-copy store to isolate
handler/accounting costs, and a real disk store with already-present blobs.
They do not simulate a network or new-blob fsync; live sync supplies that part.
GET includes the asynchronous manifest-identification job as well as byte
counting. Saturated queues can drop jobs; `log-errors/op` makes this visible.
Memory-backend GET throughput is not memory-copy or network throughput.
Full mode repeats each case five times. `watch-bench.txt` separately measures
watcher setup over the exact source fixture, including ignored directories;
B/op is setup allocation; retained-B is a GC-separated live Go heap delta with
the watcher held open. Neither includes kernel inotify memory. GC and runtime
heap inspection are excluded from the timed watcher operation.

Profiles cover the first 30 seconds of large-fixture creation/sync and of bulk
transfer for the hub, sender and one receiver. These are sampled windows, not
whole-scenario CPU traces. Endpoint heap profiles use the runtime's normal heap
sampling and GC visibility; they are not guaranteed to capture the instantaneous
peak heap. `*-allocs.pprof` records cumulative allocation sites since process
startup, including previous scenarios for retained client processes. Compare
phase allocation totals in `results.json` when assessing one scenario.

Options after a run:

1. **Default:** inspect `results.json`, benchmark text and the pprof top reports.
2. Rerun with a new `--output` directory to compare another commit or CPU budget.
3. Stop with Ctrl-C; inspect retained evidence after automatic cleanup.
