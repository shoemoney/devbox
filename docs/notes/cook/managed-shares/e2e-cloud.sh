#!/usr/bin/env bash
# Real 1·2·3 against the cloud hub: two fresh Ubuntu containers (host network, so they reach
# the tailnet through this machine) each paste the exact line the dashboard gives, then a share
# is made from box A's folder and given to box B through the dashboard API, like the GUI does.
# Usage: e2e-cloud.sh <out-dir>     (needs tailnet admin on the dashboard from this machine)
set -euo pipefail
OUT="$(mkdir -p "$1" && cd "$1" && pwd)"
D="${DASH_URL:-https://devbox-demo.wombat-shaula.ts.net}"
HUB="${HUB_URL:-http://devbox-demo.wombat-shaula.ts.net:8080}"
TAG="e2e$(date +%H%M%S)"
EXPECTED_VERSION="${EXPECTED_VERSION:-}"
log() { printf '%s %s\n' "$(date +%T)" "$*" | tee -a "$OUT/transcript.txt"; }
api() { curl -sS -X "$1" "$D$2" -H "Origin: $D" -H 'Sec-Fetch-Site: same-origin' -H 'Content-Type: application/json' --data "${3:-{\}}"; }
cleanup() { docker rm -f "$TAG-a" "$TAG-b" >/dev/null 2>&1 || true; }
trap cleanup EXIT
: >"$OUT/transcript.txt"
log "hub $(curl -fsS "$HUB/healthz")"
for box in a b; do
  docker run -d --name "$TAG-$box" --network host -e DEVBOX_DEVICE_NAME="$TAG-$box" ubuntu:24.04 sleep infinity >/dev/null
  docker exec "$TAG-$box" bash -c 'apt-get -qq update >/dev/null && apt-get -qq install -y curl ca-certificates >/dev/null'
  line="$(api POST /api/enroll "{\"hub_url\":\"$HUB\"}" | python3 -c 'import json,sys;print(json.load(sys.stdin)["commands"]["linux"])')"
  t0=$(date +%s.%N)
  # Paste the line exactly as a user would. No user systemd in a container, so the line ends by
  # recommending `devbox start`; run that as the user would.
  docker exec "$TAG-$box" bash -c "$line" >"$OUT/paste-$box.log" 2>&1 || true
  docker exec -d "$TAG-$box" bash -c '"$HOME/.local/bin/devbox" start >/tmp/daemon.log 2>&1'
  log "box $box pasted the line in $(python3 -c "import time;print(round(time.time()-$t0,1))")s; $(grep -c -i 'joined' "$OUT/paste-$box.log") joined line(s); version $(docker exec "$TAG-$box" bash -c '$HOME/.local/bin/devbox version')"
  installed_version="$(docker exec "$TAG-$box" bash -c '$HOME/.local/bin/devbox version')"
  [ -z "$EXPECTED_VERSION" ] || [ "$installed_version" = "devbox $EXPECTED_VERSION" ]
done
sleep 3
ids="$(api GET /api/clients | python3 -c "import json,sys;r={c['name']:c['id'] for c in json.load(sys.stdin)};print(r['$TAG-a'],r['$TAG-b'])")"
A=${ids% *}; B=${ids#* }
log "both boxes on the dashboard: $A $B"
docker exec "$TAG-a" bash -c 'mkdir -p ~/projects/myapp/src ~/projects/myapp/build && echo "print(\"hello from the cloud demo\")" > ~/projects/myapp/src/app.py && echo "# myapp" > ~/projects/myapp/README.md && echo "build/" > ~/projects/myapp/.devignore && echo junk > ~/projects/myapp/build/out.bin'
t0=$(date +%s.%N)
log "New share: $(api POST /api/shares "{\"name\":\"$TAG\",\"from_device\":\"$A\",\"from_path\":\"~/projects/myapp\"}")"
log "Give to box B: $(api PUT "/api/clients/$B/shares/$TAG" '{"mode":"rw"}')"
for _ in $(seq 120); do docker exec "$TAG-b" test -f "/root/devbox/$TAG/src/app.py" && break; sleep .5; done
log "box B has src/app.py after $(python3 -c "import time;print(round(time.time()-$t0,1))")s: $(docker exec "$TAG-b" cat "/root/devbox/$TAG/src/app.py" 2>/dev/null || echo MISSING)"
docker exec "$TAG-b" test -f "/root/devbox/$TAG/src/app.py"
log "build/ ignored on B: $(docker exec "$TAG-b" test -e "/root/devbox/$TAG/build" && echo NO-BAD || echo yes-good)"
if docker exec "$TAG-b" test -e "/root/devbox/$TAG/build"; then
  log 'FAIL: ignored build directory reached B; inspect daemon logs or exit.'; exit 1
fi
docker exec "$TAG-b" bash -c "echo 'edited on B' >> /root/devbox/$TAG/README.md"; t0=$(date +%s.%N)
for _ in $(seq 120); do docker exec "$TAG-a" grep -q 'edited on B' /root/projects/myapp/README.md && break; sleep .5; done
log "edit on B reached A after $(python3 -c "import time;print(round(time.time()-$t0,1))")s: $(docker exec "$TAG-a" grep -c 'edited on B' /root/projects/myapp/README.md)"
api GET /api/shares | python3 -c "import json,sys;[print(s['name'],[(b['device_name'],b['mode'],b['state']) for b in s['boxes']]) for s in json.load(sys.stdin) if s['name']=='$TAG']" | tee -a "$OUT/transcript.txt"
api GET /api/shares | python3 -c "import json,sys;[print(b['device_name'],b['state'],b['error'],b['path']) for s in json.load(sys.stdin) if s['name']=='$TAG' for b in s['boxes']]" | tee -a "$OUT/transcript.txt"
for box in a b; do docker exec "$TAG-$box" cat /tmp/daemon.log >"$OUT/daemon-$box.log" 2>&1 || true; done
# Clean the demo hub: remove the assignments and delete both test boxes from the dashboard.
log "remove B: $(api DELETE "/api/clients/$B/shares/$TAG")"
docker exec "$TAG-b" test -f "/root/devbox/$TAG/README.md"
log "B files retained after removal: verified"
log "delete share: $(api DELETE "/api/shares/$TAG" "{\"confirm\":\"$TAG\"}")"
docker exec "$TAG-a" test -f /root/projects/myapp/README.md
docker exec "$TAG-b" test -f "/root/devbox/$TAG/src/app.py"
api GET /api/shares | python3 -c "import json,sys; assert all(r['name']!='$TAG' for r in json.load(sys.stdin)), 'test share still present'"
log "Both source and recipient files retained after share deletion: verified"
for id in "$A" "$B"; do log "delete box $id: $(api DELETE "/api/clients/$id")"; done

api GET /api/clients | python3 -c "import json,sys;r={r['id']:r for r in json.load(sys.stdin)}; assert all(r[x]['revoked'] for x in ('$A','$B')), 'test client not revoked'"
log "Cloud E2E passed; test share removed and both test boxes revoked. Next: keep this build (default), inspect evidence, or exit."
