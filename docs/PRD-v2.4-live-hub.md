# PRD: devbox v2.4 "Live Hub" (demo release)

| | |
|---|---|
| Owner | Jeremy Schoemaker |
| Status | In build |
| Written | Thursday 2026-12-03 |
| Demo-ready target | End of Friday 2026-12-04 |
| Proposed version | v2.4.0 |
| Integration branch | `feat/dashboard-live-transfers` |

Status legend: ✅ done and verified · 🔨 in progress · ⬜ not started · ⏸️ deferred after the demo.

---

## 1. Summary

devbox syncs developers' working trees through a self-hosted hub. v2.4 makes the hub something you can
show: put it in the cloud on your tailnet, open its dashboard from anywhere (a phone included) and
watch every box, byte and file move live. Adding a machine is one copy-and-paste command with its key
already inside it. Two machines on the same network swap chunks directly instead of hauling them
through the cloud. Hub and client stay extremely lightweight throughout.

## 2. Goals

1. A front-page dashboard that is mobile-first, open with no login over Tailscale, and visually
   striking (WebGPU), showing live activity, connectivity and the latest files moved.
2. A setup page listing every client and its configuration, with delete, and a large "+" to add a client.
3. Adding a client is one pasted command per operating system, key included.
4. `.devignore` works in every directory with the same rules and matching as `.gitignore`.
5. Clients on the same LAN fetch chunks from each other when that is faster (LAN sync).
6. Hub and client stay extremely lightweight, proven by measurements.
7. Every screen follows the standing product rules (section 6).

## 3. Non-goals for this release

- ⏸️ WebSockets in place of the server-sent event stream. The stream already delivers changes
  instantly; swapping it adds risk and nothing visible. Revisit if peer coordination needs two-way messages.
- ⏸️ Placeholder ("lazy") files that download only when opened. This is a filesystem-driver-sized
  feature. v2.4 syncs whole trees in the background, filtered by `.devignore`.
- ⏸️ A phone sync client. The phone manages and watches the hub; files sync between computers.
- ⏸️ Multi-tenant hosting.

## 4. Users

| User | Needs |
|---|---|
| Developer with several machines | Their trees in sync everywhere, without syncing build junk. |
| Hub operator (often the same person) | See what is happening, add and remove machines in seconds, from a phone. |
| Demo audience | Understand within seconds what is moving, where, and how fast. |

## 5. Where we are vs. what is new

### 5.1 Already in devbox before this release (v2.3.0 on `main`)

| Area | What exists |
|---|---|
| Sync engine | Content-defined chunks named by hash, snapshots, conflict copies, selective mounts, hooks, secret guard. |
| Transport | HTTP with gzip, hub pushes changes over a long-lived event stream. |
| Networking | Embedded Tailscale for the hub (`--tailscale`); clients use system Tailscale. |
| Ignore rules | One `.devignore` at the top of a share, gitignore-style matcher, never checked against git. |
| Dashboard | Optional, loopback-only by default, optional token: stat tiles, hourly sparkline, orbiting topology, in-browser activity feed (lost on reload). |
| Adding a client | Run `devbox-hub token` on the hub host, then `devbox join <hub> <token>` on the client. |
| Removing a client | `devbox-hub revoke <device>` on the hub host. |
| Agent tooling | Built-in MCP server, Mozilla mcpd plugin. |

### 5.2 New in this release

| # | Feature | Status | Branch |
|---|---|---|---|
| N1 | Real wire bytes per client (up and down, gzip-aware) with a live per-second rate | ✅ | `feat/dashboard-live-transfers` |
| N2 | True "connected" clients: live streams, address, connected since | ✅ | same |
| N3 | Files per transfer: added, modified, deleted, sizes (pushes exact, downloads inferred and labelled) | ✅ | same |
| N4 | Persistent, searchable, paginated activity log with retention limits | ✅ | same |
| N5 | One-command demo traffic generator (`scripts/dashboard-demo.sh`) | ✅ | same |
| N6 | Mobile-first front-page dashboard with WebGPU hero and fallbacks | 🔨 | same (`index.html`) |
| N7 | Setup page: clients, configuration, delete, large "+" to add | 🔨 UI / 🔨 API | same + `feat/dashboard-admin` |
| N8 | Add a client from the dashboard: one pasted line per OS, key included | 🔨 | `feat/dashboard-admin` |
| N9 | Dashboard served on the tailnet over HTTPS, open to tailnet members | 🔨 | `feat/dashboard-admin` |
| N10 | Per-directory `.devignore` with git-verified matching | 🔨 | `feat/nested-devignore` |
| N11 | LAN sync: peers swap chunks directly, hub as fallback | 🔨 | `feat/lan-peer-chunks` |
| N12 | Measured resource budget for hub and client | 🔨 | `perf/resource-budget` |
| N13 | Cloud demo hub on AWS over Tailscale | 🔨 | server-side |

## 6. Standing product rules (apply to every screen and command)

1. **Nobody guesses.** Every decision point, empty state, error, wait and end state shows the
   available options as a short labelled list, one preselected and marked as recommended, plus a way out.
2. **Type-ahead** on every input that picks from known values: devices, shares, event types, file paths.
3. **Guided walkthroughs** that point at the real controls in order: add a box; see what a client
   transferred; find a file in the log.
4. **Lightweight.** The hub and client do no extra work because the dashboard exists; all visual cost
   stays in the viewer's browser and stays bounded.
5. **Destructive actions confirm**, name the target, say exactly what happens, and preselect the safe choice.

## 7. Requirements

### 7.1 Front page: live dashboard (N6)

| ID | Requirement |
|---|---|
| D1 | Designed for a phone first; desktop and projector layouts scale up from it. |
| D2 | Hero: WebGPU scene of transfers flowing between boxes and the hub, showing direction, volume, client and share. Falls back to WebGL2, then 2D canvas, with the same information. |
| D3 | Shows hub-wide and per-client live up/down rates, connected clients, the latest files moved, and recent activity. |
| D4 | Read-only. Never shows tokens or join commands. Makes sense to a stranger looking over a shoulder. |
| D5 | Open with no login when reached over Tailscale. |
| D6 | Pauses rendering when hidden, honours reduced motion, caps GPU work for a mid-range phone, survives losing the GPU device. |
| D7 | Reconnects its live stream with a visible state and refetches on reconnect. Tolerates an older hub. Never shows `undefined` or `NaN`. |
| D8 | Clear route to the setup page. |

### 7.2 Setup page: clients (N7)

| ID | Requirement |
|---|---|
| S1 | One row per client: name, id, connected, address, connected since, last seen, shares and role, read-only flags, revoked state, byte totals. |
| S2 | A large "+" that the eye lands on first, on a phone and on a projector. It opens the add-a-client wizard. |
| S3 | Delete per client: confirmation names it and says access is revoked immediately and its local files are untouched; the safe choice is preselected. |
| S4 | When the viewer is not an admin, "+" and delete show as locked with how to get access. They are never hidden. |

### 7.3 Adding a client (N8)

| ID | Requirement |
|---|---|
| A1 | Wizard: pick the hub address (recommended preselected), pick the OS (detected and preselected), copy one line, wait live for the box to connect. |
| A2 | The line installs the client if missing and joins the hub, with a one-time key already inside it. |
| A3 | The key expires quickly, is shown once, can be cancelled, and never appears in any view, event or log. |
| A4 | When the new box joins, every open dashboard shows it arriving. |
| A5 | If the box does not arrive, the wizard offers what to do next, recommended choice first. |
| A6 | CLI parity: `devbox-hub token` prints the same one-line command, so the hub host needs no browser. |

### 7.4 Access (N9)

| Where the viewer is | View | Add / delete |
|---|---|---|
| On the hub machine (loopback) | Yes | Yes |
| Tailnet member, over the tailnet | Yes, no login | Yes, recorded with their tailnet identity |
| Tagged or unidentified tailnet node | Yes | No, unless allowed by a flag |
| Any other network, with dashboard token | Yes | Yes |
| Any other network, without token | No | No |

Admin requests are protected against cross-site forgery and DNS rebinding, and key minting is rate-limited.
A flag turns admin off entirely. Over the tailnet the dashboard uses HTTPS with a real certificate (needed for
WebGPU and copy-to-clipboard); without one it falls back to HTTP and says what is lost.

### 7.5 Per-directory `.devignore` (N10)

| ID | Requirement |
|---|---|
| I1 | A `.devignore` in any directory applies to that directory and below, with git's precedence rules. |
| I2 | Matching agrees with real `git check-ignore`, proven by differential tests across the whole pattern syntax. |
| I3 | Edits take effect on the next sync without a restart; `.devignore` files sync to other devices. |
| I4 | Newly ignored files are never deleted from any device. |
| I5 | Shares with only a root `.devignore` behave exactly as before. |
| I6 | No extra tree walk; unchanged ignore files are not re-read. Benchmarked on a large tree. |

### 7.6 LAN sync (N11)

| ID | Requirement |
|---|---|
| L1 | Opt-in per client; off means no peer traffic at all. |
| L2 | Discovery reveals no share or file names on the LAN. |
| L3 | A peer serves a chunk only to a device the hub allows to read it; revocation takes effect within a stated bound. |
| L4 | Every chunk is verified by hash; a bad or slow peer falls back to the hub. |
| L5 | Encrypted in transit. Works with older hubs and clients. |
| L6 | The dashboard shows bytes that came from a peer and draws the peer-to-peer link. |
| L7 | **Gate:** ships in the demo only if it passes code and security review by midday Friday. |

### 7.7 Lightweight (N12)

| ID | Requirement |
|---|---|
| P1 | Measured per process (memory, CPU, goroutines, file handles, wakeups) idle, in bursts, in bulk, and on restart, with small and large trees. |
| P2 | Dashboard accounting adds no measurable cost to sync with the dashboard off, and a bounded cost with it on. |
| P3 | Nothing grows without bound over time. |
| P4 | A repeatable one-command check (`scripts/perf-budget.sh`). |

## 8. Milestones, phases and line items

### M0: Clean slate — ✅ Thursday

- ✅ Fast-forward `main`, delete merged branches locally and on Forgejo.

### M1: Live data backend — ✅ Thursday

- ✅ Per-client wire bytes and live rates (N1).
- ✅ Connection tracking (N2).
- ✅ Files per transfer, inferred downloads (N3).
- ✅ Persistent activity log, retention flags, file-name recording flag (N4).
- ✅ Demo traffic script (N5).
- ✅ Tests incl. race detector; README section. Branch pushed.

### M2: Admin and tailnet — 🔨 Thursday

- 🔨 Dashboard on the tailnet over HTTPS (N9).
- 🔨 Access model enforced server-side (7.4).
- 🔨 Add-a-client API with one-line commands (N8, A1–A5).
- 🔨 Client list with shares and roles; delete (N7 API).
- ✅ CLI parity: `devbox-hub token --hub <url>` prints the one-line command (A6).

### M3: Dashboard UI v1 — 🔨 Thursday

- 🔨 Mobile-first front page with WebGPU hero and fallbacks (7.1).
- 🔨 Setup page with "+" and delete (7.2).
- 🔨 Add-a-client wizard, type-ahead, guided walkthroughs, every state handled (section 6).

### M4: Sync core — 🔨 Thursday into Friday

- 🔨 Per-directory `.devignore` with git parity (7.5).
- 🔨 LAN sync (7.6), behind the midday-Friday gate.

### M5: Hardening — ⬜ Friday morning

- 🔨 Resource measurements and ranked fixes (7.7).
- ⬜ One code and security review across all branches.
- ⬜ Design grading on the real rendered page, rounds 2 and 3 (phone, desktop, projector).
- ⬜ Never-guess walk over every state and failure.
- ⬜ Fix findings.

### M6: Integrate and release — ⬜ Friday afternoon

- ⬜ Merge order: admin → UI → nested `.devignore` → LAN sync (if gated in) → perf tooling.
- ⬜ Full test suite on a worker machine (not dev1).
- ⬜ Create `CHANGELOG.md`; update README with fresh screenshots.
- ⬜ Merge to `main`, tag v2.4.0, build and publish release assets.

### M7: Deploy and rehearse — ⬜ Friday evening

- 🔨 AWS demo hub: hardened, embedded Tailscale, systemd, redeploy script (N13).
- ⬜ Jeremy approves the hub's Tailscale login (one click).
- ⬜ Redeploy the AWS hub with the release; dashboard on the tailnet.
- ⬜ Restart the home hub with the release and `--dashboard`.
- ⬜ Enrol three real boxes with the one-line command; two on the same LAN for LAN sync.
- ⬜ Check on a real phone over the tailnet.
- ⬜ Rehearse the demo script (section 9) twice.

### M8: After the demo

- ⏸️ Tear down the AWS demo hub (steps in the devbox wiki page).
- ⏸️ WebSockets, placeholder files, phone client (section 3).

## 9. Demo script (draft)

1. Phone in hand: open the dashboard over Tailscale. No login. The hub in the cloud, boxes around it.
2. Save a file on laptop A. Watch it fly to the hub and down to laptop B; file name and speed on screen.
3. Drop a large file. The rate meters climb live.
4. Laptop A and B are on the same Wi-Fi: show the chunks going directly between them, not via the cloud.
5. Tap "+", pick the OS, copy the line, paste it on a fresh machine. It appears on the dashboard live.
6. Add a `.devignore` in a subfolder; show the build output staying put.
7. Delete a client from the setup page; it disconnects on every screen at once.

## 10. Risks

| Risk | Mitigation |
|---|---|
| Two days is tight for LAN sync. | Gated at midday Friday; the demo works without it. |
| WebGPU missing on a browser or plain-HTTP URL. | Tailnet HTTPS plus WebGL2 and canvas fallbacks with the same information. |
| Tailnet HTTPS certificates not enabled on the tailnet. | Plain-HTTP fallback with a clear message; enable HTTPS in the Tailscale admin before the demo. |
| Merge conflicts between parallel branches. | Each branch owns its files; fixed merge order; shared hub files kept to minimal hooks. |
| Admin actions open over the tailnet. | Tailnet identity required, recorded in the log, admin-off flag, forgery and rebinding checks. |
| Go toolchain not on PATH on dev3. | Cached toolchain path given to every worker; fix PATH after the demo. |

## 11. Open questions

1. Demo venue network: will the two LAN-sync laptops be on the same Wi-Fi, and does it allow device-to-device traffic?
2. Which three machines appear on stage?
3. Should the AWS hub stay up after the demo as a public showcase, or be torn down?
