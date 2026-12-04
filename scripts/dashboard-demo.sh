#!/usr/bin/env bash
# One-command, isolated local dashboard demo. PORT selects hub API; DASH or the
# first argument selects dashboard port. Requires Go, curl, python3.
set -euo pipefail
cd "$(dirname "$0")/.."
PORT="${PORT:-8288}"
DASH="${1:-${DASH:-8299}}"
TMP="$(mktemp -d)"
pids=()
cleanup() {
  trap - EXIT INT TERM
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null || true; done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null || true; done
  rm -rf "$TMP"
}
trap cleanup EXIT
trap 'exit 0' INT TERM
if ! command -v go >/dev/null; then
  echo 'Go is required. Options: [1 default] add Go to PATH and rerun; [2] use a Go development host; [Ctrl-C] exit.' >&2
  exit 1
fi
echo 'Building local demo binaries…'
go build -o "$TMP/devbox" ./cmd/devbox
go build -o "$TMP/devbox-hub" ./cmd/devbox-hub
"$TMP/devbox-hub" serve --data "$TMP/hub" --listen "127.0.0.1:$PORT" --dashboard --dashboard-addr "127.0.0.1:$DASH" >"$TMP/hub.log" 2>&1 &
pids+=("$!")
for attempt in {1..100}; do
  if curl -fsS "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; then break; fi
  sleep .1
done
if ! curl -fsS "http://127.0.0.1:$DASH/api/state" >/dev/null; then
  cat "$TMP/hub.log"
  echo 'Options: [1 default] choose free PORT and DASH ports and rerun; [2] inspect the startup error above; [Ctrl-C] exit.' >&2
  exit 1
fi
names=(laptop desktop build-box)
for client in 1 2 3; do
  mkdir -p "$TMP/client$client" "$TMP/tree$client"
  token="$("$TMP/devbox-hub" token --data "$TMP/hub")"
  XDG_CONFIG_HOME="$TMP/client$client" "$TMP/devbox" join --name "${names[$((client-1))]}" "http://127.0.0.1:$PORT" "$token" >/dev/null
  if [ "$client" = 1 ]; then
    mkdir -p "$TMP/tree1/docs"
    echo '# Product roadmap' >"$TMP/tree1/docs/roadmap.md"
    XDG_CONFIG_HOME="$TMP/client1" "$TMP/devbox" publish "$TMP/tree1" studio >/dev/null
  fi
  XDG_CONFIG_HOME="$TMP/client$client" "$TMP/devbox" mount studio "$TMP/tree$client" >/dev/null
  XDG_CONFIG_HOME="$TMP/client$client" "$TMP/devbox" service run "$TMP/client$client" >"$TMP/client$client.log" 2>&1 &
  pids+=("$!")
done
# The demo supervises the same service entrypoint in its own process group,
# avoiding persistent OS registrations for temporary demo data.
echo "Dashboard: http://127.0.0.1:$DASH"
echo 'Options: [1 default] leave running to watch live transfers; [open URL] view dashboard; [Ctrl-C] stop and remove all demo data.'
round=0
while true; do
  round=$((round+1))
  for client in 1 2 3; do
    python3 - "$TMP/tree$client" "$client" "$round" <<'PY'
import os, pathlib, sys
root, client, turn = pathlib.Path(sys.argv[1]), sys.argv[2], int(sys.argv[3])
p = root / ('workstation-' + client)
p.mkdir(exist_ok=True)
(p / 'meeting-notes.md').write_text('# Weekly planning\nRevision %s\n' % turn)
(p / ('design-review-%03d.txt' % turn)).write_text('Review action items\n' * (100 + turn))
(p / 'product-preview.bin').write_bytes(os.urandom(4 * 1024 * 1024))
old = p / ('design-review-%03d.txt' % (turn - 2))
old.unlink(missing_ok=True)
PY
    sleep 2
  done
  sleep 3
done
