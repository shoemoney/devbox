# Managed shares: API and live proof

The hub owns managed mount configuration. A device joins once and runs
`devbox start`; assignments arrive on its existing event stream. This branch
contains the daemon/API support. Background service installation and the visual
share controls are supplied by their separate branches.

## Dashboard contract

All routes reuse the existing listener access gate, admin check, Host/Origin
checks, JSON content type requirement, and `{"error":"message"}` error shape.

- `GET /api/shares` returns `[{name,head,updated_at,files,bytes,boxes:[{device_id,device_name,path,mode,state,error}]}]`.
- `POST /api/shares` accepts `{name,from_device?,from_path?}` and returns `{ok:true,name}`. Both source fields must be supplied together. Creation and the first assignment commit atomically.
- `PUT /api/clients/{id}/shares/{share}` accepts `{mode:"rw"|"ro",path?}` and returns `{ok:true}`. Omitted path retains an existing hint; explicit empty path selects the managed root.
- `DELETE /api/clients/{id}/shares/{share}` returns `{ok:true,message:"Assignment removed. Every file stays on the box and hub."}`.
- Each `/api/clients` share entry adds `path`, `mode`, `state`, `error`, `managed`.
- Dashboard SSE adds `{ts,type:"assignment",device,device_name,share,state,error}` on each accepted report. All timestamps are milliseconds except share `updated_at`, which remains seconds.
- Activity types `share_create`, `share_assign`, and `share_unassign` record the actor and share synchronously.

## Additive device protocol

Device bearer authentication applies to both new routes:

```json
GET /v1/assignments
[{"share":"project","path":"","mode":"rw","desired":"present","publish_from":"/existing/project","revision":1,"state":"pending","error":""}]

POST /v1/assignments/status
{"share":"project","path":"/actual/project","mode":"rw","state":"syncing","error":"","managed":true,"revision":1}
```

`publish_from` is omitted when unused. Desired state is `present` or `removed`.
Reported states are `syncing`, `error`, `removed`; manual mounts report `manual`
and `managed:false`. The status response is `{ok:true}` or `{ok:false}` for a
stale/irrelevant report. Revisions fence late results from stopped workers.

A daemon opts into notifications with `GET /v1/events?assignments=1`. In addition
to ordinary `{share,snapshot}` events it receives
`{kind:"assignments",device:"id",share:"",snapshot:""}`. The daemon refetches
after subscription on every connection and reconnect. Legacy subscriptions receive
only their existing head events. A full head-event queue cannot drop a desired-state
notification. One shared stream handles assignment and head changes for all mounts
on the enrolled hub; no assignment polling or new hub timer is used.

Assignments grant viewer/editor membership for ro/rw, preserving administrative
roles. Principals shared by several boxes retain the strongest assigned role;
a separate device assignment clamp enforces ro/removal even with that shared role.
The first publication is reserved for the chosen source box, so an offline source
cannot lose its initial content slot to an empty receiver snapshot. Unchanged
status reports are deduplicated, and reconnects refresh status.
Removal retains membership, snapshots, and every local file; it stops managed sync.

Client settings: `managed_root` in `daemon.toml`, default `~/devbox`. Managed
mount entries persist `managed=true` and `revision`. A private `.devbox/managed.json`
marker identifies directories belonging to the same hub/share across removal and
reassignment. The normal secret guard and ignore rules still govern publication.
Unrelated non-empty directories, root/home, mount overlap, and invalid source
folders produce errors without replacing local content.

## Verification

On dev3 with Go 1.27.4, `GOFLAGS=-p=4 GOMAXPROCS=4`: build, vet, full race suite,
and Windows/Darwin `./cmd/...` compilation pass. Tests cover migration of the
previous schema, atomic creation, grants/modes, stale reports, legacy event
compatibility, full queues, reconnect refetch, path safety, live two-way sync,
read-only changes, removal, manual mounts, access/CSRF and activity records.
Native macOS/Windows service runtime and production tailnet operation were not
exercised here. UI and service installation changes belong to sibling branches.

## Actual isolated binary run

The following is captured from real `devbox-hub`, two `devbox start` processes,
and curl. Credentials are never logged. Client names are both the host's actual
name (`dev3`); device IDs distinguish A and B. All processes and temporary files
were removed after the run.

```text
Isolated live hub http://127.0.0.1:46999; dashboard http://127.0.0.1:44911
Clients joined and devbox start running: {"A": "84728eccbae83530", "B": "43ec8f4e160e93dc"}
POST /api/shares {"name": "project", "from_device": "84728eccbae83530", "from_path": "/tmp/dbms-djq30aw6/A/project"}
{"name":"project","ok":true}
PUT /api/clients/43ec8f4e160e93dc/shares/project {"mode": "rw"}
{"ok":true}
B received hello.txt without a command on B in 0.055 seconds: 'from A\n'
A hello.txt after B edit: 'edited on B\n'
PUT /api/clients/43ec8f4e160e93dc/shares/project {"mode": "ro"}
{"ok":true}
B ro: received readonly.txt; B local-only.txt absent on A
DELETE /api/clients/43ec8f4e160e93dc/shares/project
{"message":"Assignment removed. Every file stays on the box and hub.","ok":true}
B files retained: ["hello.txt", "local-only.txt", "readonly.txt"]
B no longer receives new files
GET /api/shares
[{"name":"project","head":"39ea4dc58ce89d4cb5da4d7e13fd24ec9e83d317f003443cd3c49cecf82a2e49","updated_at":1796356778,"files":3,"bytes":39,"boxes":[{"device_id":"84728eccbae83530","device_name":"dev3","path":"/tmp/dbms-djq30aw6/A/project","mode":"rw","state":"syncing","error":""},{"device_id":"43ec8f4e160e93dc","device_name":"dev3","path":"/tmp/dbms-djq30aw6/B/devbox/project","mode":"ro","state":"removed","error":""}]}]
GET /api/clients
[{"shares":[{"path":"/tmp/dbms-djq30aw6/A/project","mode":"rw","state":"syncing","error":"","managed":true,"name":"project","role":"editor","writable":true}],"revoked":false,"principal":"owner","last_seen":1796356776,"id":"84728eccbae83530","name":"dev3","connected":true,"stream_count":1,"remote_address":"127.0.0.1:54814","connected_since":1796356776963,"ts":1796356778,"bytes_up":806,"bytes_down":1571,"up_bps":394,"down_bps":640,"history":[{"ts":1796356777,"bytes_up":412,"bytes_down":931,"up_bps":412,"down_bps":931},{"ts":1796356778,"bytes_up":806,"bytes_down":1571,"up_bps":394,"down_bps":640}],"last_transfer":{"id":13,"ts":1796356778663,"type":"transfer","device":"84728eccbae83530","share":"project","direction":"up","snapshot":"39ea4dc58ce89d4cb5da4d7e13fd24ec9e83d317f003443cd3c49cecf82a2e49","inferred":false,"bytes":10,"file_count":1,"files":[{"path":"after-removal.txt","change":"added","size":10}],"representative_path":"after-removal.txt"}},{"shares":[{"path":"/tmp/dbms-djq30aw6/B/devbox/project","mode":"ro","state":"removed","error":"","managed":true,"name":"project","role":"editor","writable":false}],"revoked":false,"principal":"owner","last_seen":1796356776,"id":"43ec8f4e160e93dc","name":"dev3","connected":true,"stream_count":1,"remote_address":"127.0.0.1:54846","connected_since":1796356776970,"ts":1796356778,"bytes_up":145,"bytes_down":1075,"up_bps":0,"down_bps":0,"history":[{"ts":1796356777,"bytes_up":145,"bytes_down":1075,"up_bps":145,"down_bps":1075},{"ts":1796356778,"bytes_up":145,"bytes_down":1075,"up_bps":0,"down_bps":0}],"last_transfer":{"id":11,"ts":1796356777700,"type":"transfer","device":"43ec8f4e160e93dc","share":"project","direction":"down","snapshot":"8cb32f83c7b10687b7c8144d658fb6d22df4dd290f073a183b4d9d8f0c374dfb","inferred":true,"bytes":17,"file_count":1,"files":[{"path":"readonly.txt","change":"added","size":17}],"representative_path":"readonly.txt"}}]
GET /api/log?share=project&limit=20
{"entries":[{"id":13,"ts":1796356778663,"type":"transfer","device":"84728eccbae83530","share":"project","direction":"up","snapshot":"39ea4dc58ce89d4cb5da4d7e13fd24ec9e83d317f003443cd3c49cecf82a2e49","inferred":false,"bytes":10,"file_count":1,"files":[{"path":"after-removal.txt","change":"added","size":10}],"representative_path":"after-removal.txt"},{"actor":"loopback","id":12,"ts":1796356778352,"type":"share_unassign","device":"43ec8f4e160e93dc","share":"project","inferred":false,"bytes":0,"file_count":0,"files":[]},{"id":11,"ts":1796356777700,"type":"transfer","device":"43ec8f4e160e93dc","share":"project","direction":"down","snapshot":"8cb32f83c7b10687b7c8144d658fb6d22df4dd290f073a183b4d9d8f0c374dfb","inferred":true,"bytes":17,"file_count":1,"files":[{"path":"readonly.txt","change":"added","size":17}],"representative_path":"readonly.txt"},{"id":10,"ts":1796356777700,"type":"transfer","device":"84728eccbae83530","share":"project","direction":"up","snapshot":"8cb32f83c7b10687b7c8144d658fb6d22df4dd290f073a183b4d9d8f0c374dfb","inferred":false,"bytes":17,"file_count":1,"files":[{"path":"readonly.txt","change":"added","size":17}],"representative_path":"readonly.txt"},{"actor":"loopback","id":9,"ts":1796356777391,"type":"share_assign","device":"43ec8f4e160e93dc","share":"project","inferred":false,"bytes":0,"file_count":0,"files":[]},{"id":8,"ts":1796356777336,"type":"transfer","device":"84728eccbae83530","share":"project","direction":"down","snapshot":"3c81198db9ce3ade19b23b58b3528f82488fac20ae003cb5e2636242446bfbe9","inferred":true,"bytes":12,"file_count":1,"files":[{"path":"hello.txt","change":"modified","size":12}],"representative_path":"hello.txt"},{"id":7,"ts":1796356777336,"type":"transfer","device":"43ec8f4e160e93dc","share":"project","direction":"up","snapshot":"3c81198db9ce3ade19b23b58b3528f82488fac20ae003cb5e2636242446bfbe9","inferred":false,"bytes":12,"file_count":1,"files":[{"path":"hello.txt","change":"modified","size":12}],"representative_path":"hello.txt"},{"id":6,"ts":1796356776983,"type":"transfer","device":"43ec8f4e160e93dc","share":"project","direction":"down","snapshot":"282544c30d7d006d6b1a552f03553747811db19986cf502fbc92c7dc520c4978","inferred":true,"bytes":7,"file_count":1,"files":[{"path":"hello.txt","change":"added","size":7}],"representative_path":"hello.txt"},{"actor":"loopback","id":5,"ts":1796356776982,"type":"share_assign","device":"43ec8f4e160e93dc","share":"project","inferred":false,"bytes":0,"file_count":0,"files":[]},{"id":4,"ts":1796356776975,"type":"transfer","device":"84728eccbae83530","share":"project","direction":"up","snapshot":"282544c30d7d006d6b1a552f03553747811db19986cf502fbc92c7dc520c4978","inferred":false,"bytes":7,"file_count":1,"files":[{"path":"hello.txt","change":"added","size":7}],"representative_path":"hello.txt"},{"actor":"loopback","id":3,"ts":1796356776972,"type":"share_create","device":"84728eccbae83530","share":"project","inferred":false,"bytes":0,"file_count":0,"files":[]}],"next_cursor":""}
Actual assignment SSE events:
data: {"state":"syncing","error":"","ts":1796356776975,"type":"assignment","device":"84728eccbae83530","device_name":"dev3","share":"project"}
data: {"state":"syncing","error":"","ts":1796356776984,"type":"assignment","device":"43ec8f4e160e93dc","device_name":"dev3","share":"project"}
data: {"state":"syncing","error":"","ts":1796356777393,"type":"assignment","device":"43ec8f4e160e93dc","device_name":"dev3","share":"project"}
data: {"state":"removed","error":"","ts":1796356778353,"type":"assignment","device":"43ec8f4e160e93dc","device_name":"dev3","share":"project"}
Cleanup: every process exited; temporary HOME/XDG/hub/files removed.
```
