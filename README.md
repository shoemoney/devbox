<div align="center">

# 📦 devbox

### Your working tree, everywhere. Built-in Tailscale. Built-in MCP. 🔒

| | |
|---|---|
| 😖 **Pain** | You edit on one computer and the other three are stale. Setting up sync means config files, SSH keys and port forwarding, per machine. |
| ✨ **Potential** | What if you pasted one line per computer, then chose from your phone which computer gets which folder, and watched every file move? |
| ✅ **Proof** | Copy one line on your phone and paste it on another machine. In the recording, devbox installs, joins over Tailscale and starts its background service: **0.43 s** from Enter to joined, **1.59 s** to the first synced file. The Live map shows the new box and real transfers between six machines. `curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh \| sh` |

<img src="docs/media/tailscale-add-a-box.gif" alt="Split-screen recording of the one-time command copied on a phone, pasted in a terminal, and the new box appearing on the Live map" width="480">

<sub>Timing starts at Enter and ends when the terminal reports the join. Slower download links take longer.</sub>

Continuous file sync for developers: private networking, selective mounts,
conflict copies, snapshot history, and structured tools for your AI coding agent.

**Linux · macOS · Windows · Raspberry Pi**

[Install](#-install) · [Tailscale quick start](#-tailscale-quick-start) · [Agent MCP](#-built-in-mcp-for-agents) · [Commands](#-commands) · [Configuration](#-configuration) · [Build](#-build-and-release)

</div>

---

## 🔒 Built-in Tailscale, one hub binary

[Walkthrough: a tsnet hub, two clients, and a recorded local sync and MCP demo](docs/tsnet-walkthrough.md).

Run your own sync hub on a NAS, Pi, server, or spare computer. **The hub can join
its tailnet directly** using embedded [Tailscale (`tsnet`)](https://tailscale.com/docs/features/tsnet).
No separate Tailscale installation on the hub, root privileges, TUN device,
router port forwarding, or reverse proxy is required for this mode.

```bash
devbox-hub serve --data ./hub-data --tailscale --tailscale-hostname devbox-hub
```

![Built-in Tailscale flags captured from the devbox-hub CLI](docs/images/tailscale-help.png)

*Actual CLI help, rendered for readability. The hub joins the tailnet itself.*

On first launch, open the authentication URL printed in the terminal. Once
connected, the hub prints its private endpoint:

```text
http://devbox-hub.<your-tailnet>.ts.net:8080
```

**The `http://` endpoint travels inside Tailscale's encrypted network.** Embedded
mode exposes the hub API only through its Tailscale node; it does not also open
the API port on your machine's LAN or public interfaces. Tailnet access rules
still apply, and devbox's own join tokens and bearer authentication remain required.

**This release embeds Tailscale in the hub.** Client machines need the regular
Tailscale app, connected to a tailnet that can reach the hub. The `devbox` client
uses the private URL through that connection. Embedded client networking is not
included in this release. The embedded hub is a separate Tailscale device, even
if its host machine already runs Tailscale.

![Terminal recording: the measured hub memory, a live health check over Tailscale, a ps snapshot of a client, binary sizes and every box’s measured resource use](docs/media/tailscale-stats.gif)

## 🪶 How little it uses

The whole hub, including its own Tailscale node, used about **61 MiB RAM** on an AWS t4g.small while six machines synced. Client processes used about **16 to 28 MiB**.

![Measured hub and client resource use](docs/images/tailscale-resource-card.png)

| Measured on v2.6.2 | Result |
|---|---|
| Hub RSS | 60.6 MiB median · 62.7 MiB max · 62.4 MiB idle |
| Hub CPU | 26.6% average · 38.3% p95 · 0.38% idle |
| Instance available memory | At least 1363 MiB |
| Client RSS | 15.6–28.3 MiB median |
| Client CPU | 1.3–5.0% average · ≤0.05% idle |
| Sync traffic | 235 transfers · 110.2 MB moved |
| Release binaries | Hub Linux arm64 26.0 MB · Client Linux amd64 11.4 MB · Client macOS arm64 10.8 MB |

Sampled every 2 s: a 60 s idle window, then a 120 s busy window from 19:26 UTC on December 5, 2026. The hub had been restarted for the v2.6.2 deploy shortly before, which is why idle memory sits slightly above the busy median. CPU percentages are of one core. [Raw samples and measurement method](docs/media/tailscale-resource-samples.json).

## ⚡ Watch six machines sync

<img src="docs/media/tailscale-live-phone.gif" alt="Phone dashboard showing real transfers between six machines" width="360">

[Watch the desktop recording (MP4)](docs/media/tailscale-live-desktop-1440.mp4).

## 🤖 Built-in MCP for agents

Connect your coding agent directly to devbox with the built-in
Model Context Protocol server. It ships in the same client binary:

```bash
codex mcp add devbox -- /absolute/path/to/devbox mcp
```

Or configure any agent that accepts `mcpServers` JSON:

```json
{
  "mcpServers": {
    "devbox": {
      "command": "/absolute/path/to/devbox",
      "args": ["mcp"]
    }
  }
}
```

![Actual MCP tool discovery and selected status fields from a live demo](docs/images/mcp-tools.png)

*Captured from the built-in stdio server using an isolated enrolled device.*

Fourteen tools in three permission tiers. You opt into each tier explicitly:

| Tier | Flag | Tools |
|---|---|---|
| 🔍 Inspect (default) | none | `devbox_status`, `devbox_doctor`, `devbox_conflicts`, `devbox_history`, `devbox_members`, `devbox_diff`, `devbox_path_history` |
| ✏️ Write | `--allow-writes` | adds `devbox_pause`, `devbox_resume`, `devbox_publish`, `devbox_mount` |
| 💥 Destructive | `--allow-writes --allow-destructive` | adds `devbox_restore`, `devbox_deploy`, `devbox_unmount` |

`devbox_diff` lists names and sizes; `--allow-content` also lets it return file contents.

```mermaid
stateDiagram-v2
    direction LR
    Inspect: 🔍 inspect, 5 tools
    Write: ✏️ write, +4 tools
    Destructive: 💥 destructive, +3 tools
    [*] --> Inspect: devbox mcp
    Inspect --> Write: --allow-writes
    Write --> Destructive: --allow-destructive
```

Ask your agent to check sync status, diagnose a failing mount, inspect history,
or list conflicts. Tools use the CLI's authentication and conflict behavior.
`--allow-destructive` requires `--allow-writes`.

**Tailscale connects your machines; MCP connects your agent.** The hub embeds
Tailscale, client machines use their regular Tailscale connection, and the MCP
server talks locally over stdio. No extra MCP service or Node runtime is needed.

```mermaid
flowchart LR
    Agent["AI coding agent"] -->|"local stdio"| MCP["devbox mcp"]
    MCP --> Client["Enrolled devbox client"]
    Client -->|"regular Tailscale app"| Hub["Hub with embedded Tailscale"]
```

The optional native Go `devbox-mcpd-plugin` uses Mozilla's official Go plugin SDK.
It records tool-request metadata without logging arguments or file contents. Use the
[tested mcpd setup](examples/mcpd/README.md) to enable it alongside devbox's
built-in MCP server; Go and PHP plugins share mcpd's middleware protocol.

Read the [MCP setup guide](docs/MCP.md) for tool names, configuration, execution
limits, and errors, or the [implementation plan](docs/MCP-PLAN.md) for scope.

## ✨ Why devbox?

Git records the work you choose to commit. devbox continuously mirrors the
working files you are editing across your machines, including uncommitted work.

- **Live, bidirectional sync.** A filesystem watcher sends changes; peers receive
  them through a persistent event stream. Periodic rescans catch missed events.
- **Developer-friendly filtering.** `.devignore` uses gitignore syntax. Optional
  default ignores skip caches, dependencies, and build output.
- **Secret guard.** Default deny patterns block `.env` files, private keys, and
  credential paths independently of `.devignore`; add your own patterns too.
- **Conflict copies.** Concurrent edits preserve losing file versions as
  `.conflict-*` copies instead of silently discarding them.
- **Efficient transfers.** FastCDC chunking, BLAKE3 content addressing, deduplication,
  optional gzip, and bandwidth caps reduce repeated uploads.
- **Selective mounts.** Mount a whole share or one subdirectory, read-write or
  read-only. Per-device exclusions keep local choices local.
- **Snapshots and deployment.** Browse history, restore a file or tree, or pin a
  mount to a snapshot for a deployment.
- **Hooks and visibility.** Run lifecycle hooks, inspect JSON status, diagnose
  problems with `doctor`, and enable the hub's built-in live dashboard.

## 🎬 1 · 2 · 3

Start a hub, paste one line on each computer, then share folders from your phone.
The whole walkthrough, plus a filming script, is in **[docs/demo.md](docs/demo.md)**.

| Step | What you do | Recording |
|---|---|---|
| 1️⃣ **Start the hub** | One command on any always-on machine ([how](docs/demo.md)). Open the printed address on your phone. | <img src="docs/media/hero-live.gif" alt="Live dashboard on a phone" width="220"> |
| 2️⃣ **Add a box** | Tap **＋ Add a box**, copy the one line (it holds a one-time join key, blurred in this recording), paste it on the computer. It joins and installs the background service. | <img src="docs/media/add-a-box.gif" alt="Adding a box: tap Add a box, copy the line with the join key blurred, the new box appears live" width="220"> |
| 3️⃣ **Share a folder** | **Shares → ＋ New share**, pick the box and folder, **Give to boxes**. The files land in `~/devbox/<share>` with no command on the other box. | <img src="docs/media/new-share.gif" alt="Creating a share from a folder on a box, giving it to another box, and watching it sync" width="220"> |

## 🗂️ Managed shares (manage everything from the dashboard)

Paste once, then manage shares in the GUI, like joining nodes to a swarm. A share is a
folder; each box can get it **read & write** or **read only**, and you can change or
remove that at any time.

<img src="docs/media/read-only-remove.gif" alt="Switching a box to read only, then removing the share from it; the box keeps its files" width="300">

- **Create** a share from a folder on a box (type-ahead for the box and folder) or empty.
- **Give to boxes** with a checklist and a read & write or read only switch per box. Nothing is preselected unless exactly one other box exists.
- **Live state** per box: pending, then syncing, or an error with the message and a recommended fix.
- **Remove** says plainly that the box stops syncing and **keeps every file**; *Keep it* is preselected.
- Assigned folders live in `~/devbox/<share>` by default. Details, rules and the API are in [docs/managed-shares.md](docs/managed-shares.md).

### 🙈 Nested `.devignore`

Every folder can have its own `.devignore`. This is a real recording of the `devbox`
binary: `*.log` and `cache/` are ignored at the root, and `src/.devignore` re-includes
`keep.log`. Only the wanted files reach the second box.

<img src="docs/media/devignore.gif" alt="Terminal recording: publish a folder with nested .devignore files, mount it on another box, and list the files that arrived" width="760">

The tape is [docs/media/devignore.tape](docs/media/devignore.tape) (re-record with VHS).

## ⚙️ How it works


```mermaid
flowchart LR
    subgraph A["💻 Machine A"]
        WA["👀 watcher"] --> CA["devbox client"]
    end
    subgraph H["🖥️ Hub: NAS, Pi or server"]
        API["devbox-hub API"] --> DB[("🗄️ manifests + snapshots")]
        API --> BL[("🧩 chunk blobs")]
    end
    subgraph B["💻 Machine B"]
        CB["devbox client"] --> FB["📁 working tree"]
    end
    CA -->|"push chunks"| API
    API -->|"/v1/events stream"| CB
    AG["🤖 coding agent"] -->|"stdio"| MCP["devbox mcp"]
    MCP --> CB
```

```mermaid
sequenceDiagram
    autonumber
    participant ED as ✍️ You, on A
    participant CA as 💻 Client A
    participant HUB as 🖥️ Hub
    participant CB as 💻 Client B
    ED->>CA: save hello.txt
    CA->>CA: secret guard + .devignore
    CA->>CA: FastCDC chunk, BLAKE3 hash
    CA->>HUB: upload new chunks, push manifest
    HUB-->>CB: event: share advanced
    CB->>HUB: fetch manifest + missing chunks
    CB->>CB: verify hashes, atomic replace
    Note over CB: concurrent edit? the losing version<br/>is kept as .conflict-*
```

## ⚡ Install

**Linux / macOS client:**

```bash
curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh | sh
```

**Install the hub as well:**

```bash
curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh -o install.sh
sh install.sh --hub --no-service
```

For the optional native Mozilla mcpd plugin (v2.3.0+), run
`sh install.sh --mcpd-plugin --no-service`; see the
[mcpd guide](examples/mcpd/README.md) for registration.

`--service` installs a keep-alive service for the **client sync daemon**. Run the
hub separately, or configure its own service with the `serve` arguments below.

**Windows (PowerShell):**

```powershell
irm https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.ps1 | iex
```

Download from [GitHub Releases](https://github.com/shoemoney/devbox/releases) or
the [Forgejo distribution mirror](https://git.shoemoney.ai/shoemoney/devbox-dist/releases).
Both are public. Release downloads include `devbox` and `devbox-hub` for Linux amd64/arm64/arm,
macOS amd64/arm64, and Windows amd64, plus `SHA256SUMS`. The shell installer
supports amd64 and arm64; download the Linux arm binaries directly for 32-bit Pi OS.
The optional `devbox-mcpd-plugin` has matching platform binaries.
Use `--release-url` / `DEVBOX_RELEASE_URL` to select a versioned release.
Both installers verify each downloaded binary against the release's `SHA256SUMS` and refuse to install on a mismatch or when `SHA256SUMS` has no entry for the binary (a release without any `SHA256SUMS` only warns).

🛠️ **Installer destination paths:** `--bin-dir DIR`
or `DEVBOX_BIN_DIR` treats the destination literally, expanding only a leading
`~/` to the home directory. Quote the value so your calling shell preserves spaces,
`$` signs, and backticks; the installer does not evaluate them. For example:
`sh ./install.sh --bin-dir '~/tools with spaces/bin' --no-service`.
This behavior is included in releases from v2.4.0.

### Installer options and targets

| Installer option | What it does |
|---|---|
| `--hub` | Also install `devbox-hub` |
| `--mcpd-plugin` | Install the optional native Mozilla mcpd plugin (v2.3.0+); see the [mcpd guide](examples/mcpd/README.md) |
| `--service` | Install a keep-alive service for the **client sync daemon** (run the hub separately) |
| `--no-service` | Skip the service |
| `--release-url` / `DEVBOX_RELEASE_URL` | Select a versioned release |

| Platform | amd64 | arm64 | arm (32-bit Pi OS) |
|---|:---:|:---:|:---:|
| 🐧 Linux | ✅ | ✅ | ✅ direct download |
| 🍎 macOS | ✅ | ✅ | |
| 🪟 Windows | ✅ | | |

The shell installer supports amd64 and arm64. The optional `devbox-mcpd-plugin`
has matching platform binaries.

| 🔐 Layer | Who provides it |
|---|---|
| Network identity + encrypted transport | 🛰️ Tailscale (embedded in the hub, regular app on clients) |
| Device enrollment | 🎟️ one-time devbox join tokens |
| Request authorization | 🔑 devbox bearer authentication |
| Stored file encryption | ⬜ not provided by the transport |

## 🚀 Tailscale quick start

### 1. Start your private hub

```bash
devbox-hub serve --data ./hub-data --tailscale --tailscale-hostname devbox-hub
```

Authenticate using the terminal's login URL. The default startup deadline is two
minutes; allow longer with `--tailscale-start-timeout 5m` if needed. Keep the hub
running and use another terminal for administrative commands.

For unattended first enrollment, set **`TS_AUTHKEY`** in the service environment
or a protected environment file. Do not commit it or put it in command-line
arguments. Once enrolled, the persisted state reconnects without the auth key.

The embedded node stores its identity under **`<data>/tailscale`**, with a private
state directory. Keep this directory across upgrades and include it in protected
filesystem backups. Do not share one state directory between running hub processes
or clone the same node identity onto multiple hosts. `devbox-hub backup` leaves this
directory out unless you pass `--include-tailscale`
(see [Backups and restore](#-backups-and-restore)).

### 2. Enroll the first client

On the hub machine, mint a one-time token:

```bash
devbox-hub token --data ./hub-data
```

Add `--hub <url>` to print the same one-line install, join and background-service command the dashboard shows, ready to paste on the new box.

On your client, connect the Tailscale app, then use the endpoint printed by the hub:

```bash
devbox join http://devbox-hub.<your-tailnet>.ts.net:8080 <join-token>
devbox publish ~/Projects projects
devbox start
```

The hostname is an example: Tailscale may assign a different name when a device
with that name already exists. Use the actual printed endpoint. MagicDNS must be
available on clients to use its hostname; the hub's Tailscale IP works too.

### 3. Mount it on another machine

Mint a **new** token on the hub, connect that machine's Tailscale app, then:

```bash
devbox join http://devbox-hub.<your-tailnet>.ts.net:8080 <another-join-token>
devbox mount projects ~/Projects
devbox start
```

For a subdirectory or read-only checkout:

```bash
devbox mount projects/my-app ~/work/my-app
devbox mount projects ~/mirror --ro
```

Run `devbox doctor` if the connection fails. Check that the hub is running, the
client is connected to Tailscale, and tailnet policy allows its connection to
port 8080. A Tailscale login does not replace a devbox join token.

### Tailscale options

| Hub flag | Default | Purpose |
|---|---|---|
| `--tailscale` | off | Enable the embedded, tailnet-only API listener |
| `--tailscale-hostname` | `devbox-hub` | Requested name for this Tailscale node |
| `--tailscale-state-dir` | `<data>/tailscale` | Persistent Tailscale identity directory |
| `--tailscale-start-timeout` | `2m` | Maximum time to connect and authenticate |
| `--listen` | `:8080` | API port; in embedded mode use `:PORT` |

Tailscale mode accepts a wildcard listen address and serves that port on its own
node only. An explicit host such as `127.0.0.1:8080` is rejected instead of being
silently overridden. The optional dashboard has a separate host listener
(default `127.0.0.1:8099`); add `--dashboard --dashboard-tailscale` to publish it
inside the embedded node too.

## 🌐 Regular networking

Tailscale is opt-in. Existing LAN and reverse-proxy deployments keep working:

```bash
devbox-hub serve --data ./hub-data --listen 127.0.0.1:8088
# Configure your TLS proxy to reach 127.0.0.1:8088, then:
devbox join https://hub.example.com <join-token>
```

The ordinary listener speaks plain HTTP. Use a TLS reverse proxy when traffic
crosses an untrusted network. Allow large uploads, disable proxy buffering, and
allow long-lived responses for `/v1/events` (SSE).

The repository's `docker-compose.yml` runs the ordinary LAN listener. For an
embedded Tailscale container, use the built image with a persistent `/data`
volume and command `serve --data /data --tailscale --listen :8088`; no published
API port or `/dev/net/tun` is needed. Supply `TS_AUTHKEY` securely on first run
or authenticate through the container logs. The ordinary Compose healthcheck
probes the host-network API, so it must be replaced for tailnet-only mode.

## 🧰 Commands

| Client command | Purpose |
|---|---|
| `devbox mcp` | Serve structured agent tools over local stdio |
| `devbox setup` | Interactive first-run setup |
| `devbox join <hub> <token> [--name laptop]` | Enroll this device (or set `DEVBOX_DEVICE_NAME`; defaults to hostname) |
| `devbox service install` / `uninstall` | Start sync in the background at login; remove the current config’s service |
| `devbox publish <localdir> <share>` | Create a share and push its files |
| `devbox mount <share[/subpath]> <localdir>` | Mount and pull a share |
| `devbox unmount <share>` | Remove a local mount |
| `devbox start` / `stop` | Run or stop the sync daemon |
| `devbox pause` / `resume` | Pause or resume daemon sync |
| `devbox status --json` | Inspect device and mount status |
| `devbox links` | List synced and skipped symlinks and stub files |
| `devbox links prepare-downgrade` | Keep synced links safe before installing an older release |
| `devbox doctor --json` | Diagnose config, connection, and filesystem issues |
| `devbox upgrade [--check] [--version vX.Y.Z] [--rollback]` | Install a checksum-verified release, or go back ([details](#upgrading)) |
| `devbox log <share>` | List snapshots |
| `devbox log <share> --files` | Count the files each snapshot added, changed or deleted |
| `devbox log <share> --path <file>` | Find when a file changed or was deleted, with the command to restore it |
| `devbox diff <share> <snapshot> [<snapshot>]` | Show what changed; `--content <path>` prints a text diff |
| `devbox show <share> <snapshot> [path]` | List a snapshot's files, or print one |
| `devbox restore <share> <snapshot> [path]` | Restore a file or share |
| `devbox deploy <share> <snapshot>` | Pin a mount to a snapshot |
| `devbox conflicts` | List conflict copies |
| `devbox ignore <pattern>` | Add an ignore pattern |
| `devbox hook list <share>` | Inspect lifecycle hooks |
| `devbox hook edit <share> <event>` | Create or edit a hook script for a lifecycle event |
| `devbox invite <share> <principal> <role>` | Invite a member with a per-share role |
| `devbox invite revoke <token>` | Revoke a pending invite before it is redeemed |
| `devbox members <share>` | List memberships |

`devbox restore` puts the old snapshot's files on top of the current one as a new
snapshot, so it can be undone and is safe on a box that is behind. With a path,
only that path changes. Without one, the mounted tree matches the snapshot,
except for what this box cannot see: paths it ignores, holds as secrets, has not
applied yet, or that sit behind a link it does not sync are carried forward on
the hub and left alone on disk. The restore never overwrites or deletes
ignored or secret files. If it brings back an older `.devignore` that no longer
ignores one of them, the next sync treats that file like any other: it uploads,
and where the hub has the same path yours is kept as a `.conflict-*` copy.
Bytes that exist nowhere in history are kept as `.conflict-*`
copies. Read-only mounts cannot restore: use `devbox deploy`. If a share is
mounted more than once, run the command inside the folder you mean or pass
`--mount <dir>`. The mount's `pre-push` hook runs first and can veto. The CLI and
the daemon take turns on a mount, so a restore may wait for a sync to finish.
A restore or deploy that fails puts the folder back as it was; one that is killed
is cleaned up by the next sync, which does not publish the half-applied files as
your edits.

`devbox deploy` also keeps local bytes that exist nowhere in history as
`.conflict-*` copies; an unsynced conflict copy is left where it is.

The hub may not send a box anywhere it must not write. A path that is absolute,
contains `..`, or names `.devbox` in any letter case is skipped and reported, the
rest of the share syncs, and the hub refuses new pushes that add one.

Hub administration includes `token`, `readonly`, `revoke`, `member`, `principal`,
`share ls`, `device ls`, `backup`, `restore`, `fsck`, and `gc`. Run `<command> --help` for
arguments. Memberships support viewer, editor, admin, and owner roles; this
release's membership layer enforces writes. Shares managed from the dashboard are
per box and deny-by-default for reads and writes; older shares without assignments
keep the earlier write-only enforcement, so use a hub for a trusted group.

### 🕓 Get a deleted file back

```bash
devbox log notes --path ideas.md    # when it changed, and the restore command (recommended first)
devbox restore notes <snapshot> ideas.md
```

`diff`, `show` and `restore` accept a unique snapshot id prefix of 8 or more
characters. `restore` takes a prefix only when the share has fewer than 100
snapshots; beyond that it needs the full id. On a box that mounts `share/subpath`, file paths are relative to the
sub-path. The client commands read the newest 100 snapshots and say when older
history may exist. Garbage collection (`devbox-hub gc`) removes old versions for
good.

The dashboard shows the same history: open **History** on a share. It is a
timeline of snapshots with the current one marked, the files each one changed,
and a search by path. Restoring a file or a whole share needs admin access,
says what changes on every box before you confirm, and offers an undo.

<p align="center"><img src="docs/images/dashboard-history-390.png" alt="History of a share on a phone: a search by path and a timeline of snapshots with the current one glowing" width="300"> <img src="docs/images/dashboard-restore-390.png" alt="Restore confirmation naming the target, what changes on every box and how many newer snapshots are superseded" width="300"></p>

Behind it is a JSON API:

| Request | Result |
|---|---|
| `GET /api/shares/{share}/history` | Snapshots with change counts, paginated |
| `GET /api/shares/{share}/history/{snapshot}` | Files changed against the previous snapshot |
| `GET /api/shares/{share}/history?path=<file>` | Snapshots that changed one file |
| `POST /api/shares/{share}/restore` | Restore `{"snapshot":"…","path":"optional"}` (admin only) |

A dashboard restore moves the share to a new head; it never removes history.
Boxes receive it like any other change. A box holding an unsynced edit keeps it:
as a conflict copy, or in place if the restore removed that file. With `--dashboard-record-files=false` these routes do not
return file names.

## 📊 Built-in dashboard

<p align="center"><img src="docs/images/dashboard-cyber-live-1920.png" alt="Cyberpunk dashboard on a projector: neon green on black, live map of boxes around the hub, upload and download rates, latest files" width="1000"></p>

<p align="center"><img src="docs/images/dashboard-cyber-live-390.png" alt="The same dashboard on a 390 pixel phone with the bottom navigation" width="300"></p>

The v2.6.0 dashboard uses a green-on-black cyberpunk theme. On Live, a neon sun,
grid horizon and digital rain react to transfers in a band between the transfer
rates and the map. The scene tries WebGPU, then WebGL2, then Canvas 2D. Opaque
nameplates keep box names legible. Upload and download rates use green-white
numerals, with cyan marking the download direction.

On phones, connected boxes sit in a two-column grid above the bottom navigation.
Present mode fits rates, the map, latest files and connected boxes on a single
1920×1080 screen. Sheets keep keyboard focus inside, close on Escape and return
focus to the button that opened them. Reduced motion shows a still frame, and
the scene pauses when hidden or scrolled out of view. The two screenshots above
show WebGPU renders. Choose a renderer with `?atmos=webgpu|webgl2|canvas|off` or
adjust the intensity with `?atmosIntensity=`.

<p align="center"><img src="docs/images/dashboard-live-1440.png" alt="Live dashboard on desktop with a neon horizon band, box names on the transfer map, and the Latest files panel" width="1000"></p>

<p align="center"><img src="docs/images/dashboard-shares-1440.png" alt="Shares page with the New share button and per-box sync status" width="1000"></p>

<p align="center"><img src="docs/media/log-search.gif" alt="Log page: type-ahead suggestions, filter by a box, then by file name, narrowing to the matching rows" width="300"></p>

*The desktop captures show Live and Shares. The phone recording shows how to
use type-ahead in Log to filter by a box, then by file name, down to the matching rows.*

Open **Live**, **Boxes**, **Shares** or **Log** from the navigation. Tap
**Show me how** for guided walkthroughs. LAN sync between boxes is opt-in
(`[lan] enabled = true`).

Sync problems show on the Live page and open a list of current and recently
ended ones (see Alerts below). Box cards show each box's version and platform,
with the `devbox upgrade` command when it is behind, on hubs that report them;
on other hubs those rows are left out. `?demo=1` shows these screens with
invented data.

<p align="center"><img src="docs/images/dashboard-alerts-390.png" alt="Sync alerts on a phone: an offline box, a folder that cannot sync and a muted disk warning" width="300"> <img src="docs/images/dashboard-versions-390.png" alt="A box card with its version, platform and an Update available note with the upgrade command" width="300"></p>

```bash
devbox-hub serve --data ./hub-data --tailscale --dashboard --dashboard-tailscale
# Open the printed https://<hub-tailnet-name> URL from any tailnet device.
# Local dashboard also remains at http://127.0.0.1:8099
```

The dashboard shows devices, shares, transfers, and conflicts. It is optional,
separate from the API, and local by default. `--dashboard-tailscale` requires both
`--tailscale` and `--dashboard`. Enable MagicDNS and HTTPS in your
[Tailscale DNS settings](https://tailscale.com/admin/dns) for a real certificate.
If certificate issuance fails, only the dashboard falls back to tailnet HTTP on
port 8099; startup prints the final URL and recovery options. WebGPU and browser
clipboard access may be unavailable over that HTTP URL. Hub startup continues.

**Managed shares.** Once a share has an assignment, access is per box and
deny-by-default: a box needs an active assignment to read it and an active `rw`
assignment to push, and removing the assignment revokes access at once. Shares
without assignments behave as before. Assigning a share that boxes already sync
adopts those boxes so none loses access, and picking a share in an enrollment line
creates a managed assignment when the box joins. The dashboard refuses
dot-folders under a home directory and system folders as share paths.

| Dashboard connection | View | Add / delete clients |
|---|---|---|
| Trusted loopback, no dashboard token | Allowed | Allowed |
| Host listener with configured token (including loopback/proxy) | Token required | Same token required |
| Loopback with `--dashboard-host` or `--dashboard-public-url`, no token | Refused by default | Refused by default |
| Tailnet user with `--dashboard-admin-user=<login>` or explicit admin capability | Allowed without token | Allowed; configured dashboard token also required |
| Other tailnet users (including owner/admin without a grant) | Allowed without token | Refused |
| Shared-in tailnet node | Allowed by tailnet policy | Always refused |
| Tagged tailnet node | Allowed without token | Requires admin capability **and** `--dashboard-allow-tagged` |
| Unidentified tailnet caller | Allowed by tailnet policy | Refused |
| Other host connection | Requires `--dashboard-token` | Requires the same token |
| Any connection with `--dashboard-admin=false` | As above | Disabled |

Use **Add a box** to choose a hub URL and copy a Linux, macOS, or Windows command.
Choose an existing share (the most recently updated share is recommended) and an
optional local directory. The command installs the client if missing, joins the
hub, mounts the share into `~/devbox/<share>` by default, and installs and starts
a background service. The new client is connected only once its daemon opens the
hub event stream. Without a share, the command joins and starts the background
service so later dashboard assignments can arrive. Enrollment
tokens expire after ten minutes, work once, and can be cancelled while pending.
Only the mint response contains the token; viewers, logs and events never receive
it. Tailnet hub addresses are recommended first. `--dashboard-public-url` adds a
public **hub API** URL for reverse-proxy deployments. Loopback hub URLs are labelled
“This machine only”; they cannot enroll a different machine.

The background service runs as the current user, without root. Linux uses a
config-specific systemd user unit and enables linger, so it can sync after logout
and reboot. A working user session bus and permission to enable linger are
required; failures stop the command and show recovery options. macOS uses a
LaunchAgent; Windows uses a Scheduled Task with no execution time limit. These
resume at login after a reboot; continuous sync while logged out on macOS/Windows
requires an administrator-managed system service. Those OS service paths need
runtime validation on their respective platforms. Publish a client release that
includes `devbox service` before deploying this dashboard; an older installed
client is upgraded through the release installer. Remove a service with
`devbox service uninstall` using the same config environment. Linux uninstall
leaves linger enabled because other user services may depend on it.

To distinguish machines, use `devbox join --name laptop <hub> <token>` or set
`DEVBOX_DEVICE_NAME=laptop`. Names allow 1–63 ASCII letters, digits, spaces, dots,
underscores and hyphens, starting with a letter or digit. The flag overrides the
environment; otherwise the hostname is used.

Use a client's **Delete** action to revoke its bearer immediately and close all of
its live event streams. This keeps its history and share configuration for audit;
it does not delete files on the client. To drop a revoked client's record for good, run
`devbox-hub device rm <id> --data DIR`; it refuses an active or unknown device and
clears the device's assignments, mounts, uploader claims and access rows, while
snapshot and activity history keep the bare id. Administration is on by default; pass
`--dashboard-admin=false` for a view-only dashboard. Every mutation requires
`Content-Type: application/json`, even DELETE; browser requests must have the same
Origin as the dashboard. Host authorities are allowlisted against the listener;
`--dashboard-host=name:port` adds an explicit dashboard authority when needed.
For tailnet administration, repeat `--dashboard-admin-user=you@example.com` for
approved login names (recommended), or grant the Tailscale application capability
`https://devbox.shoemoney.ai/cap/dashboard-admin` to this hub through tailnet policy.
WhoIs does not infer owner/admin roles. Shared-in nodes are always denied, even
with an allowlist match or capability. `--dashboard-allow-tagged` only permits
tagged nodes that also hold that capability; it never permits unidentified callers.

Host listeners trust loopback without a token only when neither `--dashboard-host`
nor `--dashboard-public-url` is configured. `--dashboard-trust-loopback=true|false`
explicitly overrides that default; a configured token always takes precedence.
Set a token for any reverse proxy, including proxies connecting through loopback.
Loopback binds accept `localhost`, `127.0.0.1`, and `[::1]` at the bound port.
Plain host HTTP transmits dashboard tokens without TLS; prefer tailnet HTTPS.

`/healthz`, `/readyz`, and Prometheus `/metrics` remain on the API listener;
`--metrics-token` can restrict metrics access.

The dashboard APIs expose live wire bytes and rates (including gzip), connected
client streams, per-client transfer history and a persistent activity log.
`/api/clients` lists clients; `/api/log` supports cursor pagination and device,
share, type and path filters. Snapshot-manifest downloads are labelled inferred:
they indicate a requested snapshot, not proof that all files were applied.
Wire totals restart with the hub; the SQLite activity log survives restarts and
is included in hub backups. File lists cap at 300 while counts cover every change.

File paths are visible by default. Pass `--dashboard-record-files=false` to omit
names from new records while retaining counts and sizes. Existing log rows keep
their names until pruned. Retention defaults to seven days and 10,000 rows; change
it with `--dashboard-log-retention=168h` and `--dashboard-log-max-rows=10000`.
All dashboard APIs and the SSE feed enforce the connection access rules above.

Run `scripts/dashboard-demo.sh` for a disposable local hub and three syncing
clients generating mixed-size file edits and deletions. It prints its dashboard
URL; Ctrl-C stops every demo process and removes its data. Set `PORT=8288` for the
hub and `DASH=8299` (or pass the dashboard port as the first argument).

## 🔔 Alerts

The hub can tell you when sync breaks, and again when it recovers.

```bash
export DEVBOX_ALERT_WEBHOOK=https://ntfy.sh/your-private-topic   # or --alert-webhook <url>, repeatable
devbox-hub alert test                                            # sample to every webhook (--webhook adds more)
devbox-hub serve --data ./hub-data
```

| Alert | Starts when |
|---|---|
| Box offline (`offline`) | a box that was connected has been gone longer than `--alert-offline-after` (10m) |
| Mount failing (`mount`) | a mount's error is in more than 2 reports in a row (about 2 minutes) |
| Low disk (`disk`, `hub-disk`) | a box or the hub's data disk has less than `--alert-disk-free-mb` (1024) free |

- **Formats:** JSON, Slack, ntfy and Uptime Kuma, guessed from the URL; `--alert-format` overrides.
- **Which mounts:** only shares the box may read are considered.
- **Muting:** `--alert-ignore-device <id or name>` (laptops sleep) and `--alert-ignore-kind <kind>`, both repeatable. A paused box's mounts do not count as failing (low disk on it is still reported), and revoked boxes never alert.
- **Quiet boxes:** when a box goes offline or stops reporting, its mount and disk incidents end without a recovery message; the offline alert covers it. The same goes for a mount you remove.
- **No storms:** one message per incident, changes within 30 seconds share a message, and nothing is sent for 3 minutes after a hub restart. Incidents are held in memory: an incident still true after a restart is sent once more, one that ended while the hub was down sends no recovery, and a box that has not connected since the restart is not reported offline.
- **Delivery:** an alert counts as sent once at least one webhook accepts it. Until then it is tried again while the problem lasts (after 1, 2, 4 and up to 30 minutes), and no recovery is sent for an alert that never arrived. A recovery that fails is retried the same way.
- **Uptime Kuma:** use a Push monitor URL. The hub reports `up` or `down` every minute, so set the monitor's heartbeat interval to 300 seconds to ride out hub restarts.
- **What an alert says:** no absolute local paths, but a failing file's name inside the share can appear. With `--dashboard-record-files=false` the hub replaces a mount's error with a general reason such as "permission denied (file names hidden)", and leaves out mount subpaths, in alerts and `/api/alerts` alike. Share names are still shown. Credentials and token-like text are removed from errors before they leave the box.
- **Secrets:** the URL is never logged or served. Prefer the environment variable (space-separated for several), which keeps it out of the process list. Redirects are not followed.

The dashboard serves current and recent incidents at `GET /api/alerts`, and `/metrics` has `devbox_alerts_active` and `devbox_devices_connected`. Mount and box-disk alerts need clients of this version; older ones still get offline alerts.

## ⚙️ Configuration

Machine configuration lives at `$XDG_CONFIG_HOME/devbox`, otherwise
`~/.config/devbox` on Linux/macOS or `%AppData%\devbox` on Windows.
`daemon.toml` holds enrollment and mounts; `config.toml` holds tunables:

```toml
[transfer]
max_kbps = 0
compress = true

[sync]
rescan_seconds = 60
ignore_defaults = true
symlinks = true   # default; false keeps links local

[secrets]
extra_patterns = ["*.secret", "vault-*"]
```

Each directory can have its own `.devignore`, with the same pattern matching and
precedence as `.gitignore`: copy your `.gitignore` files to `.devignore` at any
level. Patterns are relative to their file's directory; deeper files override
parent rules. An excluded directory is not traversed, so a nested negation
cannot re-include its contents unless the parent directory is also included.
For example:

```gitignore
# .devignore at the mount root
*.log
cache/
```

```gitignore
# src/.devignore: sync src/keep.log, still exclude other logs
!keep.log
```

Rule files sync like other regular files, and adding, editing or removing one
takes effect on the next sync without restarting. `devbox ignore '<pattern>'`
appends to the `.devignore` in the current directory and prints its full path.
`.devbox/` at the mount root is always excluded. Matching is case-sensitive;
Git's index, global excludes, `.git/info/exclude`, and `core.ignoreCase` are not
used. Symlinked ignore files are not followed, matching Git.

Device-local `--exclude` patterns apply relative to the mount root, after all
shared rules; optional `settings.sync.ignore_defaults` patterns apply last,
just as for root-only shares. Neither can reopen an excluded parent directory.
Secret filtering stays independent and case-insensitive. A guarded file that
already exists here is never overwritten, moved aside or uploaded, even if the
hub holds another version of it. A guarded file that only the hub holds is not
downloaded, and stays on the hub for the boxes that sync it. Newly ignored local
files are left untouched, including during pull; existing ignored entries in
the hub head are retained (exclusion is not deletion). Files never uploaded
remain absent from the hub. Unchanged rule files reuse cached compiled patterns;
nested loading uses the existing scan, without a second tree walk.
Hooks support pre/post push and pull plus conflict events; a pre-hook can veto
an operation. The hook runner requires bash (or PowerShell for `.ps1` hooks).

### Symlinks

Relative symlinks that stay inside the mount sync as links: to files, to
directories, or dangling. devbox never follows one, and never reads, writes or
deletes through a symlinked directory. If you replace a directory with a link,
the files the hub holds under it are not deleted: they come back when the link is
removed. To delete them for every box, delete the directory, let it sync, then
create the link.

Not synced: absolute targets, targets outside the mount or into `.devbox`, a
`..` after a name (`a/../b`), and links the secret guard blocks. `devbox status`
counts them, `devbox doctor` lists them with the reason (the first 20 per mount),
and `devbox links` lists every synced link, skipped link and stub file (`--json`
too).

On the hub, and on clients older than this feature or with `symlinks = false`, a
link is a small `name.devboxlink` text file, so those boxes keep it intact. The
`.devboxlink` suffix is reserved for this. **Existing links start syncing when
you upgrade**; set `symlinks = false` first if you do not want that.

What happens when a link cannot take its place:

| At the link's path | Result |
|---|---|
| a file, or a directory with files in it | both kept: the link arrives as `name.devboxlink` beside it |
| an empty directory (or empty subfolders) | kept; the link stays pending until you remove it |
| a directory the same sync just emptied | replaced by the link |
| a local link devbox does not sync | kept; the hub's entry stays pending |
| Windows without Developer Mode | the link arrives as `name.devboxlink` |

#### ⚠️ Before downgrading to v2.6.3 or older

Releases without symlink sync see only files, so a synced link looks deleted to
them and their next sync **deletes it on every box**. On each box you downgrade:

```bash
devbox stop
devbox links prepare-downgrade   # writes name.devboxlink beside every synced link
# now install the old release, without starting this version again
```

Between preparing and the old release's first start, **do not add files under a
folder that is a link on a prepared box** (from any box): the old release writes
them through the link into its target. `devbox upgrade` checks the hub's current
head again before it installs an old release, but not after that.

A sync on a prepared box restores a missing stub file; until then `devbox links`
and `devbox doctor` say it is not fully prepared.

Staying on this version after all? `devbox links prepare-downgrade --undo`.
Until then the box keeps those files, and a link you retarget there does not
sync. Old releases also write through symlinked directories: the command fails
and names any link that stands where the hub holds files, so you can remove it
(keeping its `.devboxlink` file) and run the command again.

A file of your own named `*.devboxlink` is left alone unless its whole content is
exactly a stub (the line `devbox-symlink v1`, then one safe relative target and a
newline). Such a file is treated as a stub and **becomes a symlink**, including
one that existed before you upgraded.

A link is also not synced when the secret guard blocks it or its target, when
`.devignore` matches the link or its `.devboxlink` name, or while a different
file of that name sits beside it.

On macOS, grant the `devbox` binary Full Disk Access when syncing protected
folders such as Desktop, Documents, Downloads, or iCloud. `devbox doctor` checks
mount access and reports failures.

## 🤝 LAN sync

On trusted LANs, enable encrypted chunk exchange on each client by adding this
block to its `config.toml`, then restart `devbox start`:

```toml
[lan]
enabled = true
```

LAN sync is off by default. Enabled clients discover one another with a 38-byte
IPv4 multicast announcement every 20 seconds (UDP `239.255.42.99:21037`) and serve
chunks on an ephemeral TCP port. Allow those through your LAN firewall. Use the
same hub on both clients. Only `devbox start` opens LAN sockets; one-shot
`mount`, `restore` and `deploy` commands download through the hub. Keep the
source daemon running to serve chunks to other daemons.

The hub still controls snapshots and access. Peers fetch a membership roster
through your configured hub connection and pin HTTPS device keys against it;
keep that hub connection trusted (TLS or Tailscale). Each chunk request checks
read access to its share, including on reused TLS connections. Rosters expire
within 30 seconds; expired authorization fails closed if the hub cannot refresh
it. An already-started transfer has a two-second write deadline. Discovery
uses minute-rotating keyed tokens from hub-issued share keys and a port, never
stable device identifiers, hub URLs, share names or file names. Relative roster
lifetimes tolerate hub clock skew; failed shares are retried while running.

Only chunks from successful, secret-filtered pushes enter a private, temporary
256 MiB / 32,768-chunk cache. Peers serve only chunks indexed by the snapshot
confirmed in their current hub roster; manifests always come from the hub. Downloads verify BLAKE3 and
fall back to the hub after corruption, refusal, or a 400 ms peer deadline.
Parallel transfers and connections are bounded, with an eight-connection cap per
identity and a one-second idle timeout.
Hash failures and timeouts after pinned TLS skip a peer for one minute. Missing
chunks never quarantine an honest peer that is still preparing a push. Old
snapshot cache files are reclaimed and crash caches are removed at startup. Read-only sources do not seed the cache, and caches refill after a
daemon restart. Missing/unsupported peers or older hubs use ordinary hub sync.

Clients report batched peer byte counts to the hub for dashboard peer links.
The hub checks both memberships, limits reports to 60 per device per minute,
aggregates each device/peer/share/minute to at most 1 GiB, and retains at most
10,000 peer rows for 24 hours even with the dashboard disabled.
These are self-reported telemetry, not security or billing records. LAN sync
protects against LAN snooping and unauthorized peers; it cannot erase bytes a
revoked member already downloaded, hide traffic timing, or protect a compromised
authorized device. Set `enabled = false` and restart to return to hub-only sync.

## 🛡️ Data and upgrades

Devices have Ed25519 identities and prove possession during enrollment. The hub
stores bearer-token hashes; downloaded chunks and manifests are checked against
their content hashes. Incoming paths are checked for mount containment, and
atomic file replacement uses fsync for durability.

```mermaid
flowchart LR
    M["🧪 migration check<br/>on a copy"] --> AS["🔐 isolated<br/>auth smoke"]
    AS --> BK["💾 backup"]
    BK --> RP["🔁 replace binary"]
    RP --> LV{"✅ live<br/>verification"}
    LV -->|pass| OK["🎉 done"]
    LV -->|fail| RB["⏪ rollback"]
```

Keep backups of the hub's data and identity. `deploy/redeploy-hub.sh` provides a
gated upgrade flow: migration check on a copy, isolated auth smoke, backup,
binary replacement, live verification, and rollback on failure. Review its host
settings before running it. For embedded mode, preserve the Tailscale directory
and the hub service's `--tailscale` arguments during upgrades.

### Upgrading

```sh
devbox upgrade --check                 # is there a newer release?
devbox upgrade                         # verify, confirm, swap, restart the service
devbox upgrade --rollback              # back to the binary it replaced
devbox-hub upgrade --data ./hub-data   # same for the hub; prints the backup command first
```

The download must match the release's `SHA256SUMS` (a release without that file
is refused). `SHA256SUMS` comes from the same host as the binary, so it protects
against a corrupted or truncated download, not against a compromised release
host: releases are not signed. Nothing downloaded runs until you confirm.
**Confirming also runs the downloaded binary** (to read its version and, for the
hub, which databases it opens) before it replaces anything. Downloads use HTTPS,
except from loopback. The old binary stays beside the new one as `.previous`, and
a `.lock` file there keeps two upgrades apart. Older releases are installed only
with `--version`. `--release-url` or `DEVBOX_RELEASE_URL` points at a mirror, and
`--yes` skips the question. Nothing upgrades on its own; `devbox doctor` only
tells you, and `[update] disable_check = true` in `config.toml` stops that.

The installed background service is restarted and checked, and the old binary is
restored if it does not come back; a failed `--rollback` likewise puts back the
binary you were running. The client is reported as verified only when the daemon
says it runs the new version (never on Windows, which has no control socket). For the hub that means the service stops,
keeps restarting, or its own endpoint answers wrongly. A hub that runs steadily
but cannot be asked (tailnet only, or a dashboard that does not trust loopback)
stays in place and is reported as unverified. Without a service, restart it
yourself (`devbox stop`, then `devbox start`). A system-level hub unit needs root
to restart, and under `sudo` the command prints how to restart your own user
service. A hub with no installed service needs `--data`, so that the right
database is checked and backed up. The hub upgrade takes the data directory's
serve lock: if a hub it cannot stop (run by hand, another user's, or a system
unit without root) is using it, the upgrade refuses and tells you to stop it.

**Containers:** do not run `upgrade` inside one. Rebuild the image with the new
release; a recreated container would otherwise bring the old binary back.

On Windows the running `.exe` is renamed aside before the new one takes its
name. If the machine dies exactly in between, restore it from the install
directory (`%LOCALAPPDATA%\Programs\devbox` unless you chose `-BinDir`):

```powershell
copy "$env:LOCALAPPDATA\Programs\devbox\devbox.exe.previous" "$env:LOCALAPPDATA\Programs\devbox\devbox.exe"
```

or rerun `install.ps1`.

Releases up to v2.6.3 have no `upgrade` command. To come back after going to
one, run the kept copy of the newer binary, which puts itself back:

```sh
/usr/local/bin/devbox.previous upgrade --rollback     # your install directory
```

On Windows a `.previous` file cannot be run directly: copy it over
`devbox.exe` as above. Or rerun the installer (`install.sh`, `install.ps1`),
which is also how a box that is on v2.6.3 today gets its first `upgrade`.

Going below v2.7.0 (`--version` or `--rollback`) is refused, even with `--yes`,
until every mount is prepared: `devbox stop`, then
`devbox links prepare-downgrade`. `--discard-links-everywhere` installs anyway,
and the old release then deletes your synced links from every box. Every
configuration the binary serves (each installed service, whatever its
`XDG_CONFIG_HOME`) has to be prepared.

Hub databases only migrate forward. Before each swap `devbox-hub upgrade` stops
the service it manages and saves `devbox-hub.db.pre-upgrade-*` beside the
database. If the new hub migrated the database, fails its health check and has
accepted nothing, the binary and that copy are restored together and the
migrated database is kept as `devbox-hub.db.newer-*`. If it accepted anything
(a push, device, invite, member or revocation), nothing is reverted: the new
binary and database stay and the command lists your choices. Remove old copies
when you no longer need them.

**Take a full backup first** (`devbox-hub backup`). The `.pre-upgrade-*` copy is
the database alone: it cannot bring back file contents that `gc` removed later.

A later `devbox-hub upgrade --rollback` does not restore data: it refuses when
the database is newer than the previous binary can open. To go back anyway, stop
the hub and use [`devbox-hub restore`](#-backups-and-restore) with a backup taken
before the upgrade, into a new directory; a restore keeps the backup's database
version. Point the hub's `--data` there and roll back. Changes made since that
backup are lost. Only if you have no such backup, put the
`devbox-hub.db.pre-upgrade-*` copy in place of `devbox-hub.db` and delete its
`-wal` and `-shm` files; snapshots whose contents `gc` has since removed will be
incomplete (`devbox-hub fsck` shows them).

`devbox-hub device ls` shows the version and platform each box reports for
itself, updated at most once a minute.

## 💾 Backups and restore

> **Backups are not encrypted.** They hold the hub database and your file
> contents. Protect the destination like the hub itself.

```bash
# Incremental: only blobs the destination does not have yet are written.
devbox-hub backup /mnt/backups/devbox --data ./hub-data --keep 7
devbox-hub backup s3://my-bucket/devbox --data ./hub-data          # AWS S3
devbox-hub backup s3://my-bucket/devbox --data ./hub-data \
  --s3-endpoint https://<account>.r2.cloudflarestorage.com         # R2, MinIO, ...

devbox-hub backup ls /mnt/backups/devbox
devbox-hub backup verify /mnt/backups/devbox     # re-hashes everything
devbox-hub backup verify /mnt/backups/devbox --repair --data ./hub-data   # re-copy bad blobs from the hub

# Restore into a new or empty directory, then serve it.
devbox-hub restore /mnt/backups/devbox --data ./hub-restored       # --at <snapshot> for an older one
devbox-hub serve --data ./hub-restored
```

Scheduled backups run inside the hub and are off by default:

```bash
devbox-hub serve --data ./hub-data \
  --backup-every 24h --backup-to /mnt/backups/devbox --backup-keep 7
```

The first run starts shortly after the hub does if the newest backup is older
than the interval. Runs never overlap, pushes continue while one runs, and `gc`
waits for the blob copy to finish. Each run is logged, and `/metrics` has
`devbox_backup_last_success_timestamp_seconds`, `..._last_duration_seconds`,
`..._last_bytes`, `..._last_failed`, `..._retention_blocked`, `devbox_backup_success_total` and
`devbox_backup_errors_total`. For S3, use `--backup-s3-endpoint`.

- **What a normal run checks:** every blob is checked for presence and size, so
  missing or truncated files are copied again. Damage that keeps the size is
  only found by re-reading: a run to a local directory re-hashes a rotating
  eighth of the blobs (at least 64) and replaces bad ones, so each is re-read
  within about eight runs. **S3 runs never read blobs back.** Run
  `backup verify` regularly, with `--repair` to fix what it finds while the hub
  still has the data.
- **Destination:** a directory outside the hub's data directory, or
  `s3://bucket/prefix`. S3 credentials come only from the standard AWS
  environment variables or shared config, never from flags. A database upload is
  a single request, which S3 limits to 5 GiB.
- **Plain HTTP:** an `http://` endpoint is refused unless it is on loopback or you
  pass `--s3-allow-http` (`--backup-s3-allow-http` on `serve`).
- **One hub per destination.** Each snapshot records the writing hub's id (kept in
  `<data>/.backup-hub-id`). If another hub's snapshots are present, backups still
  run but retention deletes nothing. A restored hub gets a new id: point it at a
  new destination, or, if it replaces the old hub, run
  `devbox-hub backup <dest> --data <dir> --adopt` once. Copying a data directory
  by hand copies the id, so do not run two such copies against one destination.
- **Locking:** `verify` and `restore` hold off retention while they read: with a
  file lock on a local directory, and with a short-lived lease object under
  `leases/` on S3 (it expires after ten minutes if its owner dies, so keep clocks
  in sync). With read-only S3 credentials they warn and continue unprotected.
  `serve` refuses to start on a directory that is being restored.
- **Writers on S3:** a backup holds a write lease for the whole run, so a second
  one to the same prefix is refused (a killed run's lease expires after ten
  minutes). Retention stops if a snapshot appears while it runs, and never
  deletes a blob newer than ten minutes.
- **Unfinished snapshots** younger than a day keep the blobs their database
  refers to.
- **Blocked retention:** a snapshot with an unreadable manifest, or one written
  by a newer devbox, stops all pruning. `backup ls` and
  `devbox_backup_retention_blocked` show it.
- **A broken destination** or missing credentials does not stop `serve`: the run
  is logged, counted in the metrics and retried after five minutes (or the
  interval, if shorter). Invalid flags stop it at startup.
- **Snapshots:** the manifest is written last, so an interrupted run never looks
  complete. `--keep N` (default 7, `0` = all) drops older snapshots and the blobs
  nothing kept refers to. Nothing is deleted if a kept snapshot cannot be read.
- **Existing backup directories** from earlier releases keep working: `backup`
  adds snapshots next to the old `devbox-hub.db`, which stays restorable as
  `--at legacy` but is no longer updated. Restore with `devbox-hub restore`
  rather than by copying files. Such a directory looks exactly like a stopped
  hub's data directory, so confirm it once with
  `devbox-hub backup <dir> --data <data> --adopt-legacy`; scheduled runs fail
  until you do.
- **Retiring the legacy database:** it is never pruned and does not count toward
  `--keep`, so it and the blobs only it needs stay forever. Once a newer snapshot
  has passed `backup verify` and a trial `restore`, delete the top-level
  `devbox-hub.db` at the destination; the next run that drops an old snapshot
  also removes those blobs.
- **What retention may delete:** `backup` marks its destination
  (`.devbox-backup`) on first use and only deletes at a marked one. It refuses a
  directory holding anything only a hub has (`devbox-hub.db-wal`, lock files,
  `tailscale/`), or `blobs/` it did not write.
- **Tailscale identity:** secret, so left out by default; a restored `--tailscale`
  hub then asks to join again. `--include-tailscale` (or
  `--backup-include-tailscale`) stores it; links inside the identity directory
  that point out of it are refused. Never run a restored identity while the
  original hub is up.
- **Clients** reconnect with their current credentials when the restored hub
  answers at the same address. Changes made after the snapshot are not in it.

## 🏗️ Build and release

Building the current embedded hub requires **Go 1.27.4 or newer**, matching the
pinned Tailscale dependency. Downloading prebuilt binaries needs no Go toolchain.

```bash
go build ./cmd/devbox ./cmd/devbox-hub
go vet ./...
go test -race ./...
VERSION=v2.7.1 ./scripts/build-release.sh
```

The release script cross-compiles the client, hub, and optional mcpd plugin for six platform/architecture
combinations and generates checksums. Public binaries are available through
[GitHub Releases](https://github.com/shoemoney/devbox/releases) and the Forgejo
[`devbox-dist`](https://git.shoemoney.ai/shoemoney/devbox-dist) mirror. The default
installer uses Forgejo; `--release-url` can select either host.

Maintainers publish the versioned and moving releases with `scripts/release.sh`,
then run `python3 scripts/sync-github-releases.py` with authenticated `gh`.
Push `main` and version tags to both source hosts first. The sync command verifies
payload hashes, fills missing GitHub releases and atomically replaces moving
`latest`; versioned tags and published version payloads stay unchanged. Confirm
`git remote get-url --push --all origin` lists both source hosts before publishing.

Design documents: [original sync design](docs/superpowers/specs/2026-06-22-devbox-design.md)
and [v2 roadmap](docs/V2-SPEC.md). Future work includes embedded client networking,
client-side encryption and extending read-side enforcement for legacy shares.
Managed-share read ACLs and opt-in LAN chunk exchange are already available. Tailscale
transport encryption protects the connection; it does not encrypt stored hub
files or replace end-to-end file encryption.

## ⚖️ License

The hub and client are licensed under [AGPLv3](LICENSE). Self-host the core for
free. See dependency licenses for third-party components, including Tailscale.

## Manage shares from the dashboard

Join each box once and keep `devbox start` running (or use the installed background
service). The hub then controls managed shares without further commands on boxes.
In the dashboard, create a share from an existing project folder on a connected
box, then assign it to other boxes as read/write or read-only. Changes arrive over
the existing event stream. Removing an assignment stops syncing and **keeps every
file on the box and hub**.

Without a path hint, a managed share goes into `~/devbox/<share>`. Set
`managed_root = "/your/projects"` in `daemon.toml` to choose another root. Explicit
paths may be absolute or begin with `~/`. Unrelated non-empty folders are refused;
select an empty folder or use the create-from-folder flow for the initial source.
The filesystem root, home directory, and overlapping mounts are refused. Existing
manual mounts continue to work and are identified as manual in dashboard status.

Administration uses the dashboard's existing loopback, token, or explicit tailnet
admin policy. The API contract is documented in
[`internal/hub/dashboard/dashboard.go`](internal/hub/dashboard/dashboard.go); the
[API and real two-box proof](docs/managed-shares.md) include curl responses and SSE.
