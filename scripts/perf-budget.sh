#!/usr/bin/env bash
# Local Linux resource measurements; no installed services or configuration used.
# Full: 5-minute idles, 50,000 x 64KiB files, 2GiB bulk, 2,000 edits/60s.
# Quick: reduced fixture/idles/bulk, all modes; approximately two minutes warm.
# Results survive cleanup under --output; all daemons/data are removed on exit.
set -euo pipefail
cd "$(dirname "$0")/.."
command -v go >/dev/null || { echo "perf-budget: go not found in PATH" >&2; exit 1; }
export GOFLAGS="${GOFLAGS:--p=4}" GOMAXPROCS="${GOMAXPROCS:-4}"
exec python3 scripts/perf-budget.py "$@"
