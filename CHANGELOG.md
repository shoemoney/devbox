# Changelog

All notable changes to devbox. Newest first. Dates are release dates.

## [Unreleased]

## [2.7.2] — 2026-12-22
### Fixed
- **A mount whose own folder is a symlink no longer deletes its files from the hub.** Such a mount looked empty: a read-write box deleted the share's files for everyone, and on a read-only box deletions never arrived. In 2.6.3 and earlier too. A mount folder that points nowhere (for example an unmounted drive) is now an error instead of an empty mount. Pointing the symlink elsewhere during a sync is safe too: each sync stays with the folder it started in.

## [2.7.1] — 2026-12-22
### Fixed
- A mount on a network drive without file locks (for example NFS mounted with `nolocks`) syncs again. 2.7.0 stopped there with "operation not supported"; it now keeps that mount's lock on the box's own disk.

## [2.7.0] — 2026-12-22
### Added
- Symlink sync. Relative links that stay inside the mount now sync (to files, to directories, dangling ones too). On the hub and on older clients a link is a small `name.devboxlink` file, so v2.6.3 boxes keep working and keep it byte-exact. **Links you already have start syncing after upgrade**, and an existing `*.devboxlink` file whose content is exactly a stub becomes a link; `symlinks = false` under `[sync]` in `config.toml` turns it off.
- **Before downgrading to v2.6.3 or older, run `devbox stop && devbox links prepare-downgrade` on that box**: older releases delete synced links from every box otherwise. `devbox links` lists synced and skipped links and stub files.
- `devbox upgrade --version`/`--rollback` to a release below v2.7.0 is refused, also with `--yes` and `--json`, until every mount is prepared with `devbox links prepare-downgrade`; `--discard-links-everywhere` overrides it and deletes synced links from every box. If a newer daemon ran and the upgrade is undone to an older one, it is stopped and prepared first, or left stopped with instructions.
- `publish`, `mount`, `restore` and `deploy` now stop on an unreadable `config.toml`, as the daemon does, instead of running without your settings.
- `devbox status` counts the links that are not synced (`skipped_links` in `--json`) and `devbox doctor` lists them with the reason and what to do (the first 20 per mount; `devbox links` lists all).
- `devbox upgrade` and `devbox-hub upgrade` replace the running binary with a release asset after checking its SHA-256 (a release without `SHA256SUMS` is refused), keep the old one as `.previous`, restart the installed background service and roll back by themselves if it does not come back. Nothing downloaded runs before you confirm, and the hub saves its database before each swap so a failed upgrade restores both. `--check`, `--version vX.Y.Z`, `--release-url`, `--rollback`, `--yes` and `--json`. Nothing upgrades on its own.
- The hub shows what each box runs: `devbox-hub device ls` (and `--json`) and `GET /api/clients` carry `client_version`, `client_os`, `client_arch` and `update_available`. Boxes on 2.6.3 or older show as unknown. The hub database moves to schema version 10.
- `devbox doctor` warns when a newer release exists; turn it off with `[update] disable_check = true` in `config.toml`.
- `devbox-hub version --schema` prints the newest database version that build opens.
- Releases publish a `VERSION` asset.
- Alerts when sync breaks: the hub sends a webhook (`--alert-webhook`, JSON, Slack, ntfy or Uptime Kuma) when a box goes offline, a mount keeps failing, or a box or the hub's data disk runs low, and another when it recovers. One message per incident, simultaneous ones grouped, mutable per box and per kind. `devbox-hub alert test` checks a webhook. The dashboard serves `GET /api/alerts`, and `/metrics` adds `devbox_alerts_active` and `devbox_devices_connected`.
- Clients report health to the hub about once a minute (paused flag, per-mount error and last sync, free disk space; no absolute local paths, though a failing file's name inside the share can appear). With `--dashboard-record-files=false`, alerts and `/api/alerts` show only a general reason and no mount subpaths. An alert or recovery no webhook accepted is retried with backoff. Clients against an older hub ask again only once an hour; after any other 404 (a proxy, say) or a "too large" answer, in 5 minutes.
- `devbox-hub device rm <id> --data DIR` deletes a revoked box's record for good. It accepts the short ID `device ls` prints (or any unambiguous prefix of 8 characters or more), refuses active or unknown boxes, keeps a private share private even when the removed box was its last assignee, and leaves snapshot and activity history with the bare id.
- Incremental hub backups to a directory or S3-compatible storage (`devbox-hub backup <dest>`, `--keep`, `--s3-endpoint`), with `backup ls`, `backup verify [--repair]` and `devbox-hub restore <dest> --data <newdir>`. Backups are not encrypted. Existing backup directories remain restorable (`--at legacy`), but their top-level `devbox-hub.db` is **no longer updated**: restore with `devbox-hub restore`, not by copying files. Run `backup <dir> --adopt-legacy` once to keep backing up into one.
- Scheduled backups: `devbox-hub serve --backup-every 24h --backup-to <dest> --backup-keep N`, with status in `/metrics` and the log.
- See inside history: `devbox diff` (files changed, or `--content` for a text diff), `devbox show` (list or print a snapshot's files), and `devbox log --path` / `--files` (find when a file changed or was deleted, with the exact restore command). `restore` accepts a unique snapshot id prefix.
- MCP inspection tools `devbox_diff` and `devbox_path_history`.
- Dashboard JSON API for history and admin-only restore. A restore is a new head, never a history rewrite, and is recorded in the activity log.
- `devbox-hub token --hub <url>` prints the same one-line install, join and background-service command the dashboard shows. Without `--hub` it still prints the bare token.
- Resource budget harness (`scripts/perf-budget.sh`, method in `docs/resource-budget-method.md`) with blob and watcher benchmarks.
- Dashboard screens for history and alerts: a snapshot timeline per share (current one marked, changed files, search by path, admin-only restore with a Cancel-first confirmation and an undo), and sync alerts on the front page with a sheet of current and recently ended ones. Box cards show version, platform and a copyable `devbox upgrade` when the hub reports them. Older hubs get an explanation instead of errors, and `?demo=1` shows all of it.
### Fixed
- `devbox-hub backup` no longer migrates the database it backs up. Run with a newer release before upgrading, it used to move the live database to the new version, so the installed hub could not start again and the backup was no way back. The other `devbox-hub` commands still open, and so migrate, the data directory they are given.
- After a restore of content this box already held, a later change on the hub is followed instead of the box republishing its old copy.
- The downgrade check before an upgrade only reads; it refuses when the installed services cannot be listed. `unmount` reads every deploy mark before removing any.
- A restore whose push answer is lost no longer reports "nothing was changed": devbox asks the hub and finishes the restore, or says it does not know.
- A deploy whose rollback fails stays pinned, so nothing half applied is synced. A clean rollback also removes folders the deploy made, and works across filesystems.
- An unreadable or unremovable deploy mark is an error instead of being ignored, and `publish` of a deployed folder fails instead of printing success.
- `restore` checks that it can write here before the hub changes. The `pre-push` hook runs again if the head moves before the restore is pushed.
- A download from a hub that stops sending is abandoned after a minute of silence instead of holding the mount lock for ever.
- A mount path containing `[ ] * ?` no longer makes recovery look at another folder.
- `links prepare-downgrade` also checks links this box ignores, and prints commands with every name quoted.
- Going below v2.7.0 re-checks the hub's current head and every configuration the binary serves; a failed upgrade whose mounts cannot be prepared keeps the new binary.
- With `[sync] ignore_defaults = true`, `restore` and `deploy` no longer delete `.git`, `node_modules` and the other default exclusions: every command and the daemon now use the same rules. This bug is in 2.6.3. `mount` honours the setting too.
- A file and a folder of one name already on the hub are no longer turned into a deletion by the next push.
- `devbox conflicts` (and `--rm`) lists only names devbox generates, not every file with `.conflict-` in its name; `deploy` leaves in place only its own unsynced copies.
- `devbox deploy` reports unchanged files apart from written ones.
- `links prepare-downgrade` checks the hub for pinned mounts too, and fails when it cannot be reached instead of printing "verified".
- A deploy or restore that fails partway restores a replaced folder too, never writes through a link while doing so, leaves no conflict copies after a clean rollback, and if the rollback itself fails keeps the old files in `.devbox/unrestored-*`.
- After a restore, an edit that returns a file to its earlier content is kept as a conflict copy instead of being overwritten.
- `devbox restore` on a box that is behind no longer undoes other boxes' work. It used to push the box's whole tree on top of the current head, which reverted or deleted their newer changes. A single-path restore now changes only that path; a whole-share restore is built from the current head. Your other unsynced edits are no longer pushed by the restore; the next sync sends them.
- A restore that raced another push used to be silently dropped. It is now recomputed on the new head.
- A restore no longer overwrites or deletes this box's ignored or secret files, including when the snapshot brings back an older `.devignore`. A restore that cannot be applied here (a file where a folder is needed, unreadable ignore rules) is refused before the hub changes.
- A whole-share restore removes links the snapshot lacks instead of leaving them on the hub. Links this box ignores, does not sync, or cannot see (behind a symlinked folder) are carried forward.
- The CLI and the daemon now take turns on a mount (an OS lock on `.devbox/lock`), so one cannot overwrite the other's pending-file list or publish a half-restored tree. A waiting command says so and gives up after 5 minutes with next steps.
- Restore and deploy fetch everything before removing anything, and leave unchanged files alone. If one still cannot finish, the tree is put back as it was.
- A restore or deploy that is killed midway no longer loses staged uncommitted bytes or publishes the half-applied tree as your edits; the next sync cleans up after it.
- A file that a restore removed and another box then brought back is no longer deleted again by the next sync.
- A running daemon can no longer push a `deploy` to the hub before the pin takes effect. Re-mounting resumes from the deployed snapshot.
- `devbox restore` runs the mount's `pre-push` and `post-push` hooks; a veto stops it.
- A restore that would put a link over an empty folder or over a link this box does not sync, or whose snapshot holds one path as both file and folder, is refused before the hub changes.
- On a mount prepared with `devbox links prepare-downgrade`, restore keeps a stub file beside each link.
- `devbox deploy` keeps bytes that exist nowhere in history as conflict copies, and a deploy that fails partway no longer deletes files first: only what stands in the way of a write is removed early.
- MCP `devbox_restore` takes an optional `local_dir` to name the mount. A restore vetoed by a pre-push hook is an error, not a success.
- A read-only mount refuses restore. With several mounts of one share, restore uses the one containing the current directory or asks for `--mount <dir>`, and always prints the folder it restored.
- A directory replaced by a symlink no longer stalls its mount (every push was refused as a mass delete), and hub files are no longer written through it to wherever it points. Files behind a link stay on the hub and return when the link is removed; to delete them everywhere, delete the directory, let it sync, then create the link.
- A pull, restore or deploy no longer overwrites a local file the secret guard protects when another box holds a file of that name. It is left alone, the hub keeps its version, and no conflict copy of a guarded path is made or uploaded.
- A box no longer downloads a file its secret guard blocks. It used to write it and then, on its next push, delete it from the hub and so from every other box.
- A pull that stops partway (network error, disk error, kill, or a lost saved state) no longer leaves deletions or files that a later sync publishes as your own edits. A pull now records in `.devbox` what it is about to apply before it changes anything.
- A pull that could not record what it skipped (for example under a read-only mount folder) no longer applies deletions first, which a later sync could push as your own.
- A box whose own symlink is not synced no longer deletes the hub's file at that path when the hub also holds a link there.
- A symlink pointing at a looping or unreadable directory no longer aborts the sync.
- `devbox restore` keeps your uncommitted edits as conflict copies even when the restore itself fails partway.
- Several boxes adding different files to one share at the same moment no longer fail with "sync: too many conflict retries": a push conflict now retries up to 20 times with a jittered backoff (at most about 10 s), outside any lock.
- The installers check each downloaded binary against the release's `SHA256SUMS` and refuse a mismatch or a missing entry; a release without the file only warns.
- `install.sh --service` with a `--bin-dir` containing spaces now writes a working systemd service.
- `curl … | sh -s -- --help` prints the usage instead of a sed error.
- The docker-compose healthcheck probes `/healthz`, so a hub run with `--metrics-token` stays healthy instead of restarting.
- On phones, the status ring in the box chips no longer touches the box name.
- A file the hub added that a pull could not write (for example, a disk error mid-pull) is no longer treated as deleted on the next push. The box keeps it pending and retries it on the next pull.
- The client now stops reading an uncompressed blob download at the per-blob size cap, like compressed downloads already did, and reads at most 64 KiB of an error response and 16 MiB of any other control response. An oversized or endless response from a hub or proxy can no longer fill memory, and an oversized blob is no longer downloaded again on retry.
### Security
- Paths from the hub can no longer reach `.devbox` (which holds hooks that run on your machine). One check now covers every command: empty, absolute and `..` paths, `.devbox` in any letter case or with trailing dots or spaces at any depth, and Windows spellings (`DEVBOX~1`, backslash separators), devbox's temporary names. This hole is in 2.6.3. Such an entry is skipped, reported and left on the hub; everything else syncs.
- The hub refuses new pushes that add such a path, list a path twice, make one name both a file and a folder, carry set-id or sticky mode bits, or have a path over 4096 bytes or 255 folders. Entries a share already holds unchanged are accepted. Clients write permission bits only. **A 2.6.3 box whose share contains a nested `.devbox` folder gets an error when a file in it changes: remove that folder from the mount, or upgrade the box.**
- A new hub data directory and its blob directories are created with mode 0700, so other local users can no longer read `devbox-hub.db`. Existing directories keep their mode; on an upgraded hub, run `chmod 700` on the data directory, which closes off everything inside it.
### Changed
- CI checks `gofmt`; three files were reformatted and an unused test helper removed.
- CI on GitHub and Forgejo also runs the installer and release script tests (`scripts/test-install.py`, `scripts/test-release.py`).
- Code cleanup: removed an unused slice in `devbox unmount` and an unchecked `Sync` error in a test.
### Documentation
- `plan.md` status updated: the reliability fixes shipped in v2.4.0, and LAN chunk exchange is shipped as an opt-in feature.
- README command table lists `devbox invite revoke <token>` and `devbox hook edit <share> <event>`.

## [2.6.3] — 2026-12-05
### Fixed
- The dashboard no longer shows the same notice twice when a new box joins and then its background service reconnects ("dev4 is syncing" appeared twice in Add a box).

### Documentation
- Tailscale showcase: a split-screen recording of copying the one-time line on a phone and pasting it on another machine (installs, joins over Tailscale and syncs in under 2 s), six real machines syncing on the Live map, and measured hub and client resource use (hub about 61 MiB RAM on an AWS t4g.small while six machines sync).

## [2.6.2] — 2026-12-05
### Fixed
- The installer no longer tells you to run `devbox setup` when the dashboard's one-time line is already joining; it says "installed. Joining the hub now…" instead (Linux, macOS and Windows lines).

## [2.6.1] — 2026-12-05
### Fixed
- Keep dashboard type-ahead names readable on narrow screens by wrapping status text and Recommended badges when space runs out.
### Documentation
- Blog post on how the v2.6.0 neon-sun dashboard was chosen and fixed (blog/2026-12-05-cyberpunk-hub-sun.md).
- README, demo, managed-shares, Tailscale walkthrough and MCP guides refreshed for v2.6, with every recording and screenshot re-captured in the green-on-black dashboard from a real hub.

## [2.6.0] — 2026-12-05
### Changed
- Cyberpunk theme: the dashboard is now pure black with neon green phosphor ink, 1px glowing borders, corner brackets, JetBrains Mono (subset and inlined, so the page stays self-contained) for numbers and labels, and a low-opacity CRT scanline skin that sits behind all text. Cyan marks the download lane and magenta marks alarms; nothing else is coloured. theme-color, color-scheme and the favicon match.
- The page background is a new WebGPU scene (WebGL2 and Canvas 2D mirror it): a neon wireframe grid horizon with digital rain, a hub-sun on the horizon and drifting wireframe boxes. It reacts to live traffic: upload pulses run along the grid toward the hub, download pulses run back, the rain speeds up and the sun swells. Reduced motion draws one static frame; hidden tabs pause; DPR is capped.
- The hero map, labels, rate charts and box colours are re-inked for black (box dots are distinguishable neon greens).
- Live gives the neon sun and grid horizon their own band between the rates and the map, so the scene stays vivid while every label sits on a solid dark plate.
- Box names on the map get fixed, collision-free nameplates with leader lines; the active transfer lights its whole route and both endpoint plates, and idle links dim.
- Upload and download rates share a green-white numeral; cyan only marks the download direction.
- Phone: connected boxes sit in a two-column grid above the bottom navigation (five plus a Boxes shortcut when more are connected); the log's count and page size share one row.
- Present mode fits one 1920×1080 screen: rates, map, three latest files with ages, and every connected box. Its file list also shows share errors, rejected pushes and removed boxes.
- A brief glitch on the DEVBOX wordmark and a view-switch flicker; both are disabled under reduced motion and never touch body text.
### Fixed
- Sheets (Add a box, New share, confirmations) trap keyboard focus, make the page behind inert, close on Escape and return focus to the button that opened them; live countdowns no longer steal focus.
- Add a box on a phone shows the address choices and Continue in the first view; restart notes sit behind a disclosure.
- Reduced motion freezes the map completely; the background also pauses when scrolled off-screen.
- Log search shows the file that matched in grouped transfers.
- A failed WebGPU start releases its GPU device before falling back; `?atmosDensity` is capped at 4; the map is bounded for very large fleets.
- Long share paths in the delete confirmation wrap instead of running off the sheet.
- Compact phone header: the Live pill no longer overlaps the wordmark at 390px.
### Documentation
- Reconcile useful reference tables and diagrams across the source mirrors while retaining current dashboard and managed-share instructions.

## [2.5.3] — 2026-12-04
### Fixed
- Recommended badges stay within mobile action buttons, including narrow 280px and 308px layouts.

## [2.5.2] — 2026-12-04
### Fixed
- Keep the DEVBOX wordmark visible on narrow phones; compact header spacing preserves the Live, GitHub star and help controls.

## [2.5.1] — 2026-12-04
### Fixed
- Empty mobile dashboard onboarding now flows between the transfer header and renderer footer, preventing overlap with Show me how.
### Added
- A compact accessible GitHub star link beside Live.

## [2.5.0] — 2026-12-04
### Added
- A white dashboard theme with crisp dark typography and a faint, dimensional WebGPU landscape: lit contour terrain, drifting translucent boxes, and gentle pointer/scroll response. WebGL2 and Canvas fallbacks keep the same visual identity.
- Consistent styled buttons, inputs, tabs and meaningful local Font Awesome icons throughout Live, Boxes, Shares, Log, drawers and setup. Large labels, keyboard focus and touch targets remain readable on phones and projectors.

### Fixed
- Skip to content keeps the current page and focuses its main landmark. Phone maps frame nodes immediately on resize and give idle summaries room to wrap.
- Share audit entries distinguish initial grants, access changes and folder updates; hub-level share events identify the Hub.
- Atmosphere animation resumes when reduced motion is turned off live. Graphics details name the actual rendering APIs without assuming hardware acceleration.

## [2.4.6] — 2026-12-04
### Changed
- Replaced the dashboard’s pink accent with electric blue, paired with cyan for uploads. Updated gradients, logos, download charts and all three map renderers, including their accessible descriptions.

## [2.4.5] — 2026-12-04
### Fixed
- Map labels never clip on phones; the quiet Live screen offers one recommended next step (Add a box, Make a share or Open Shares).
- Relative times on the Boxes page keep ticking; the delete-share sheet focuses the safe "Keep the share"; file transfers lead Latest files with admin events capped; "boxes" plural fixed.

## [2.4.4] — 2026-12-04
### Fixed
- The Live map keeps every box and share inside the frame on phones, tablets and projectors, including after leaving Present mode by resizing.
- The New share failure sheet is no longer covered by a duplicate toast; Add a box marks **Copy the command** as recommended and explains how to make a loopback-only hub reachable.
- The quiet Live screen says what is connected and syncing; admin events in Latest files carry an "admin" tag.

## [2.4.3] — 2026-12-04
### Fixed
- A new share whose source folder fails shows "couldn't start", keeps files, and recommends **Change folder** (editable, type-ahead) instead of offering to give a broken share away.
- Present mode no longer traps phones: it only applies on wide screens and always shows **Exit presentation**.
- The Live share count follows the Shares page; "last activity" times keep ticking; the map caption has its own band; repeated feed events collapse; raw daemon errors show as one short line with Details.
- Add a box never recommends a loopback hub address for another machine.
- Share names wrap on phones instead of being cut off.
- A deleted share's publish folder can be reused for a new share; stale ownership markers are retired while every local file is kept. Active assignments still prevent conflicting reuse.
- Repeated identical assignment status reports no longer emit duplicate dashboard activity events.

## [2.4.2] — 2026-12-04
### Changed
- The Boxes page folds revoked boxes into one "N revoked boxes · Show" row (tap the revoked tile to open it); log search no longer suggests revoked boxes.
- 📝 Managed-shares review log (rubric, harness, cloud end-to-end script, scores, real-GPU WebGPU check) in `docs/notes/cook/managed-shares/`.

## [2.4.1] — 2026-12-04
### Fixed
- Boxes running as root (containers, servers, Raspberry Pis) can share folders from their home again: `/root/projects/x` was refused as a system directory. Found by the real two-machine cloud test of the pasted add-a-box line.
- The Boxes page lists only the shares each box really has (it used to show every share the box's sign-in could reach), with each share's folder and live state.
- New share no longer recommends an arbitrary source box; the Give picker shows what is ticked; the Live page's box chips wrap on phones; the Boxes page reads cleanly on a projector.

## [2.4.0] — 2026-12-04 "Live Hub"

### Added
- 📊 **Live dashboard data:** real wire bytes per box (up and down, gzip-aware) with a live per-second rate, true connected boxes (live streams, address, connected since), files per transfer (added, modified, deleted; downloads inferred and labelled), and a persistent, searchable, paginated activity log with retention flags (`--dashboard-log-retention`, `--dashboard-log-max-rows`, `--dashboard-record-files`).
- 📱 **New dashboard:** mobile-first live page with a WebGPU hero (WebGL2 and canvas fallbacks), Boxes page, log with type-ahead, and guided "show me how" tours.
- ➕ **Add a box from the dashboard:** one pasted line per OS with a one-time, 10-minute join key baked in; the new box appears live when it joins.
- ❌ **Delete a box from the dashboard:** revokes it at once and closes its live streams.
- 🔐 **Dashboard on the tailnet over HTTPS** (`--dashboard-tailscale`): view open to tailnet members; admin limited to `--dashboard-admin-user` logins or an explicit Tailscale capability; `--dashboard-admin=false`, `--dashboard-trust-loopback`, `--dashboard-allow-tagged`, `--dashboard-public-url`, `--dashboard-host`.
- 🙈 **`.devignore` in every directory** with the same rules and matching as `.gitignore`, checked against real `git`; edits apply on the next sync without a restart.
- 📡 **LAN sync (opt-in, `[lan] enabled = true`):** boxes on the same network swap chunks directly over mutual TLS pinned to device keys, authorised by short-lived hub rosters, hash-verified, falling back to the hub.
- 🪄 **One pasted line, then manage it from the GUI:** the dashboard's add-a-box line joins the box and always installs a per-user background service, so shares assigned later from the dashboard just arrive; it can also mount a chosen share straight away (systemd user unit on Linux; launchd and a logon task on macOS and Windows, which resume at login).
- 🗂️ **Shares from the dashboard:** create a share (empty, or from a folder on any box), choose which boxes get it read-write or read-only, change or remove it — boxes follow on their own into `~/devbox/<share>` with no command on the box; removal keeps every file. Live per-box state (pending, syncing, error).
- 🗑️ **Delete a share from the dashboard** (`DELETE /api/shares/{name}` with `{"confirm":"<name>"}`, admin only): every box stops syncing it and keeps every file, the share leaves the hub (blobs go to the normal GC), and the name is refused for push and publish until created again from the dashboard.
- 🗑️ **Delete a share from the dashboard:** *Delete share…* in a share's Details (danger zone) names the boxes that will stop syncing, says every box keeps its files while the hub's copy and history are removed, and asks you to type the share name; *Keep the share* is preselected. Open dashboards drop the share live; non-admins see it locked.
- 📖 [tsnet walkthrough](docs/tsnet-walkthrough.md) with two-client setup and a recorded local sync and MCP demo.
- 🏷️ `devbox join --name` and `DEVBOX_DEVICE_NAME` set a box's display name.
- 🎬 `scripts/dashboard-demo.sh`: a throwaway hub plus three busy clients for demos.
- 🎞️ **Docs with real recordings:** animated GIFs in `docs/media/` (live dashboard, add a box, share a folder, read-only and remove, log search, nested `.devignore` as a re-recordable VHS tape), recorded from a real hub with real boxes (join key blurred, home folders shown as `~`, WebGL2 renderer), used in the README and `docs/demo.md`; the README now uses fresh `docs/images/dashboard-*-1440.png` captures.

### Changed
- 🪶 **Much lighter on big trees:** push reads only the chunks the hub is missing, unchanged files are not re-read on rescans (cached hashes with racy-timestamp protection), and pulls write up to 8 files at a time with durable fsyncs. Measured on one machine with 50,000 files (3 GiB): sender peak memory 174 MiB (was 5.3 GiB) and a full first sync in 227 s (the previous build had about 750 files across after 17 minutes).

### Fixed
- Hub: assigned folders outside `~/devbox` are refused unless the request sets `allow_outside` (publish sources are exempt); a join-time assignment that fails is recorded and shown on the dashboard as an error for that box.
- Hub: assigning a legacy share adopts every box that could read it under the old rules (including pull-only boxes) as an access-only assignment, so no box loses access; the dashboard response reports how many were adopted.
- Hub: `GET /api/shares` caches file and byte totals per manifest hash and skips an unreadable file list instead of returning 500.
- Hub: share create/assign errors are plain messages; database errors are never returned to the dashboard.
- Hub: an enrollment line that picks a share now creates a managed assignment when the box joins (the line no longer runs `devbox mount`), so the dashboard can manage it.
- Push conflicts retry with peer edits preserved; hub push acceptance is atomic; the shell installer keeps literal bin directory paths.
- 🛟 **Managed shares no longer wipe the source box:** removing an assignment clears its sync base, a re-assigned folder starts with a pull, and the daemon refuses to push deletes from a mount with no base or a push that deletes over 25% (and over 20 files) of a share unless confirmed (`DEVBOX_ALLOW_MASS_DELETE=1` or `devbox/allow-mass-delete` file). Dashboard assignments no longer overwrite `devbox mount/unmount/deploy` edits in `daemon.toml` (re-read under a lock). `devbox service install` retires the old single `devbox` unit/agent/task so two services do not fight over the pidfile, and on boxes with no user service manager it prints options with `devbox start` recommended and exits non-zero. Removed assignments and unsupported status endpoints are no longer re-reported on every sync.
- 🔁 **Round 2 daemon fixes:** a daemon restart keeps every sync base, so an offline delete stays deleted and an offline edit is pushed without a conflict copy. On a fresh base the push adds and changes files but never deletes, so nothing stalls on files that cannot be written locally. The mass-delete guard now only trips on real mass loss (over 50 files and over half the share, moves by content hash do not count) and also covers `devbox sync` and `devbox push`. `daemon.toml` updates use a real OS file lock (flock, LockFileEx). Legacy service retirement only touches the default config dir, runs after the new service is up and restarts it; launchd no longer restarts an already-running exit. Status 404 caching needs the router's own 404 and expires after 10 minutes.
- Removing an ignore rule can no longer cause a file to be deleted on other devices; a file/directory name clash no longer stops every pull.

- Switching a box between read-write and read-only from the dashboard keeps its folder and the share's source instead of being refused as a new folder.

- A box can always push files it pulled from its own share, even when the same content also lives in another share it cannot read.

### Security
- 🔒 Publish sources may live outside `~/devbox`, but never a folder that contains the home directory, `/home`, `/Users`, `C:\Users`, `~/Library`, `~/bin`, `AppData`, dot-folders or system directories, and hub content is never written into dot-folders inside a publish source.
- Hub: closed the share-laundering route. `/v1/peers`, `/v1/peer-report` and `/v1/members` need share access, LAN rosters list only assigned boxes, a push may not claim a manifest or chunks of a protected share the box cannot read (unless it uploads the bytes itself), `/v1/have` answers "missing" for such content, and downloads never use the uploader exemption. A chunk-to-share index keeps the checks cheap.
- 🔒 The daemon only accepts assignment destinations inside the managed folder (`~/devbox`) unless `allow_any_path = true` is set locally, and refuses to publish from or into dot-folders under home (`~/.ssh`, `~/.config/autostart`) and system directories.
- Hub: shares with assignments are per-device and deny-by-default. Push needs an active rw assignment, and head, log, manifest, chunk and event reads need an active assignment; removing it revokes access at once. Shares without assignments keep the old behaviour.
- Hub: `from_path` and `path` that point at dot-folders under a home directory, whole home folders, filesystem roots or system folders (`/etc`, `/usr`, `/var`, `C:\Windows` ...) are refused with a message listing options.
- Hub: `manual` assignment status reports are stored only for boxes that can reach the share.
- Dashboard admin requests check Origin, Host, fetch-site and JSON content type; join-key minting is rate-limited; keys never appear in views, events or logs.
- A reverse proxy on the hub machine no longer inherits admin without the dashboard token.
- `/v1/peer-report` is rate-limited, membership-checked and pruned; LAN discovery broadcasts rotating keyed tokens instead of stable IDs.

### Upgrade notes
- ⚠️ The hub database migrates on first start. The v2.3 hub cannot read the migrated database; to roll back, restore the `<db>.pre-v2.bak` backup the upgrade writes.
- File paths now appear on the dashboard. Turn recording off with `--dashboard-record-files=false`.

## [2.3.0] — 2026-11-27
- Native Mozilla AI mcpd middleware plugin built with `mcpd-plugins-sdk-go`. See [release notes](docs/releases/v2.3.0.md).

## [2.2.0] — 2026-11-27
- Built-in stdio MCP server with explicit write permissions; embedded Tailscale guide. See [release notes](docs/releases/v2.2.0.md).

## [2.1.0] — 2026-11-27
- Embedded Tailscale (`tsnet`) in the hub with persistent identity.
