#!/usr/bin/env bash
# Cook harness for managed shares. Usage: harness.sh <repo-worktree> <out-dir> [keep]
# Builds hub+client from the worktree, starts a hub with the dashboard on loopback,
# three joined clients running daemons (names laptop/desktop/build-box when the
# client supports DEVBOX_DEVICE_NAME), then drives the managed-shares API flow and
# measures how long each box takes to follow. With "keep", leaves everything running
# and prints the dashboard URL for reviewers; Ctrl-C cleans up.
set -euo pipefail
SRC="$(cd "$1" && pwd)"; OUT="$(mkdir -p "$2" && cd "$2" && pwd)"; KEEP="${3:-}"
export PATH=/var/tmp/devbox-todo-20261128-evidence/toolchain/go/bin:$PATH GOFLAGS=-p=4 GOMAXPROCS=4
PORT="${PORT:-18388}"; DASH="${DASH:-18399}"
TMP="$(mktemp -d /var/tmp/cook-shares.XXXX)"; pids=()
cleanup() { for p in "${pids[@]}"; do kill -TERM "$p" 2>/dev/null || true; done; wait 2>/dev/null || true; rm -rf "$TMP"; }
trap cleanup EXIT; trap 'exit 0' INT TERM
log() { printf '%s %s\n' "$(date +%T.%3N)" "$*" | tee -a "$OUT/transcript.txt"; }
: >"$OUT/transcript.txt"
log "commit $(git -C "$SRC" rev-parse --short HEAD)"
printf '%s\n' "$TMP" >"$OUT/fixture-root.txt"
if [ -n "${DEVBOX_TEST_CLIENT:-}" ] && [ -n "${DEVBOX_TEST_HUB:-}" ]; then
  cp "$DEVBOX_TEST_CLIENT" "$TMP/devbox"; cp "$DEVBOX_TEST_HUB" "$TMP/devbox-hub"
else
  (cd "$SRC" && go build -o "$TMP/devbox" ./cmd/devbox && go build -o "$TMP/devbox-hub" ./cmd/devbox-hub)
fi
"$TMP/devbox-hub" serve --data "$TMP/hub" --listen "127.0.0.1:$PORT" --dashboard --dashboard-addr "127.0.0.1:$DASH" >"$TMP/hub.log" 2>&1 &
pids+=("$!")
for _ in $(seq 100); do curl -fsS "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1 && break; sleep .1; done
D="http://127.0.0.1:$DASH"
api() { # method path [json]
  curl -sS -X "$1" "$D$2" -H "Origin: $D" -H 'Sec-Fetch-Site: same-origin' -H 'Content-Type: application/json' --data "${3:-{\}}" -w '\n[%{http_code}]'; }
names=(laptop desktop build-box)
for i in 0 1 2; do
  mkdir -p "$TMP/c$i" "$TMP/home$i"
  tok="$("$TMP/devbox-hub" token --data "$TMP/hub")"
  HOME="$TMP/home$i" XDG_CONFIG_HOME="$TMP/c$i" DEVBOX_DEVICE_NAME="${names[$i]}" "$TMP/devbox" join "http://127.0.0.1:$PORT" "$tok" >>"$TMP/join.log" 2>&1
done
# box A has a real project folder to share
mkdir -p "$TMP/home0/projects/myapp/src" "$TMP/home0/projects/myapp/build"
echo 'print("hello")' >"$TMP/home0/projects/myapp/src/app.py"
echo '# My app' >"$TMP/home0/projects/myapp/README.md"
printf 'build/\n' >"$TMP/home0/projects/myapp/.devignore"
echo 'artifact' >"$TMP/home0/projects/myapp/build/out.bin"
for i in 0 1 2; do
  HOME="$TMP/home$i" XDG_CONFIG_HOME="$TMP/c$i" "$TMP/devbox" start >"$TMP/daemon$i.log" 2>&1 &
  pids+=("$!")
done
sleep 2
api GET /api/clients '' >"$OUT/clients-before.json" || true
sed '$d' "$OUT/clients-before.json" >"$OUT/clients-before.raw.json"
ID=($(python3 - "$OUT/clients-before.raw.json" <<'PY'
import json,sys
rows={r["name"]:r["id"] for r in json.load(open(sys.argv[1]))}
print(" ".join(rows[n] for n in ("laptop","desktop","build-box")))
PY
))
log "clients: ${ID[*]}"
t0=$(date +%s.%N)
log "POST /api/shares myapp from box A ~/projects/myapp: $(api POST /api/shares "{\"name\":\"myapp\",\"from_device\":\"${ID[0]}\",\"from_path\":\"~/projects/myapp\"}" | tr '\n' ' ')"
log "PUT box B rw: $(api PUT "/api/clients/${ID[1]}/shares/myapp" '{"mode":"rw"}' | tr '\n' ' ')"
log "PUT box C ro: $(api PUT "/api/clients/${ID[2]}/shares/myapp" '{"mode":"ro"}' | tr '\n' ' ')"
wait_file() { # file timeout -> seconds or FAIL
  for _ in $(seq 300); do [ -f "$1" ] && { python3 -c "import time;print(round(time.time()-$t0,2))"; return; }; sleep .1; done; echo FAIL; }
log "box B got src/app.py after: $(wait_file "$TMP/home1/devbox/myapp/src/app.py")s"
log "box C got src/app.py after: $(wait_file "$TMP/home2/devbox/myapp/src/app.py")s"
sleep 3
for i in 1 2; do
  f="$(find "$TMP/home$i" -path '*/src/app.py' | head -1)"
  log "box $i app.py: ${f:-MISSING}; build/out.bin present: $([ -n "$f" ] && [ -f "$(dirname "$(dirname "$f")")/build/out.bin" ] && echo yes-BAD || echo no-good)"
done
fB="$(find "$TMP/home1" -path '*/src/app.py' | head -1)"
if [ -n "$fB" ]; then
  echo 'print("edited on B")' >"$fB"; t0=$(date +%s.%N)
  for _ in $(seq 300); do grep -q 'edited on B' "$TMP/home0/projects/myapp/src/app.py" && break; sleep .1; done
  log "edit on B seen on A: $(grep -q 'edited on B' "$TMP/home0/projects/myapp/src/app.py" && python3 -c "import time;print(round(time.time()-$t0,2))" || echo FAIL)s"
fi
fC="$(find "$TMP/home2" -path '*/src/app.py' | head -1)"
if [ -n "$fC" ]; then
  echo 'print("edited on read-only C")' >"$fC"; sleep 6
  log "read-only C edit reached A: $(grep -q 'read-only C' "$TMP/home0/projects/myapp/src/app.py" && echo YES-BAD || echo no-good)"
fi
log "DELETE box B: $(api DELETE "/api/clients/${ID[1]}/shares/myapp" | tr '\n' ' ')"
sleep 4
log "box B files kept after removal: $([ -n "$fB" ] && [ -f "$fB" ] && echo yes-good || echo NO-BAD)"
# Regression for review finding 1: remove, wipe the folder, give it back; nothing may be lost anywhere.
rm -rf "$TMP/home1/devbox/myapp"
log "PUT box B rw again after wiping its folder: $(api PUT "/api/clients/${ID[1]}/shares/myapp" '{"mode":"rw"}' | tr '\n' ' ')"
t0=$(date +%s.%N)
log "box B got files back after: $(wait_file "$TMP/home1/devbox/myapp/README.md")s"
sleep 4
log "box A still has README.md and src/app.py: $([ -f "$TMP/home0/projects/myapp/README.md" ] && [ -f "$TMP/home0/projects/myapp/src/app.py" ] && echo yes-good || echo NO-BAD-DATA-LOSS)"
api GET /api/shares '' | sed '$d' >"$OUT/shares-after.json" || true
api GET /api/clients '' | sed '$d' >"$OUT/clients-after.json" || true
cp "$TMP"/hub.log "$TMP"/daemon*.log "$OUT/" 2>/dev/null || true
if [ "$KEEP" = keep ]; then
  log "Dashboard for review: $D  (loopback = admin). Ctrl-C to stop and clean up."
  while true; do sleep 30; done
fi
