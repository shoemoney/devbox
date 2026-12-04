<div align="center">

# 📦 devbox

### Your working tree, everywhere. 🔒 Built-in Tailscale. 🤖 Built-in MCP.

[![release](https://img.shields.io/badge/release-v2.3.0-8A2BE2?style=for-the-badge&logo=github)](https://github.com/shoemoney/devbox/releases) [![Go](https://img.shields.io/badge/Go-1.27.4%2B-00ADD8?style=for-the-badge&logo=go&logoColor=white)](go.mod) [![license](https://img.shields.io/badge/license-AGPLv3-blue?style=for-the-badge)](LICENSE) [![tests](https://img.shields.io/badge/internal%20tests-129%20passing-2ea44f?style=for-the-badge&logo=checkmarx&logoColor=white)](#-proof-in-numbers)<br>[![Tailscale](https://img.shields.io/badge/tsnet-embedded-242424?style=for-the-badge&logo=tailscale&logoColor=white)](docs/tsnet-walkthrough.md) [![MCP](https://img.shields.io/badge/MCP-12%20tools-FF6F00?style=for-the-badge)](docs/MCP.md) [![platforms](https://img.shields.io/badge/Linux%20%C2%B7%20macOS%20%C2%B7%20Windows%20%C2%B7%20Pi-6%20targets-555?style=for-the-badge)](#-install)

</div>

> 😖 **Pain:** you wrote half a feature on the desktop, walked to the laptop, and your uncommitted work is stuck on the other machine. Again.
>
> ✨ **Potential:** what if every working tree you touch just *was* on every box you own, uncommitted edits included, over your own private network, with your coding agent able to check on it?
>
> ✅ **Proof:** here it is, a real recording of a hub plus two clients syncing a live edit and serving MCP tools. 129 internal tests passing across 16 packages. One line to install:
>
> ```bash
> curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh | sh
> ```

<p align="center">
  <img src="docs/media/tsnet-walkthrough.svg" alt="Terminal recording: a devbox hub and two isolated clients sync a file, a live edit arrives on the second client, and MCP tool discovery lists the devbox tools" width="1000">
  <br>
  <sub>🎬 Real recording of the built binaries (<a href="docs/media/tsnet-walkthrough.cast">replay the .cast</a>, <a href="docs/media/record-tsnet-demo.py">re-record it</a>). Loopback hub on one computer, so no tailnet is shown.</sub>
</p>

---

<div align="center">

| 🧭 Start here | 🔒 Network | 🤖 Agents | 🧰 Operate |
|:---:|:---:|:---:|:---:|
| [Why devbox](#-why-devbox) | [Tailscale quick start](#-tailscale-quick-start) | [Built-in MCP](#-built-in-mcp-for-agents) | [Commands](#-commands) |
| [How it works](#%EF%B8%8F-how-it-works) | [Regular networking](#-regular-networking) | [mcpd plugin](#-mozilla-ai-mcpd-plugin) | [Configuration](#%EF%B8%8F-configuration) |
| [Install](#-install) | [tsnet walkthrough](docs/tsnet-walkthrough.md) | [MCP guide](docs/MCP.md) | [Build and release](#%EF%B8%8F-build-and-release) |

</div>

> 🛠️ **Source-only reliability fixes (unreleased):** push-conflict retries preserve
> peer edits, hub push acceptance is atomic, and the shell installer preserves literal
> destination paths. Published binaries remain **v2.3.0**. See the
> [fixes and verification scope](docs/reliability-fixes.md).

## ✨ Why devbox?

Git records the work you choose to commit. devbox continuously mirrors the
working files you are *editing* across your machines, uncommitted work included. 🪄

| | 🐙 Git alone | ☁️ Generic cloud sync | 📦 devbox |
|---|:---:|:---:|:---:|
| Uncommitted edits follow you | ❌ | ✅ | ✅ |
| Self-hosted hub you own | ✅ | ❌ | ✅ |
| `.gitignore`-style filtering (`.devignore`) | ✅ | ❌ | ✅ |
| Secret guard blocks `.env`, keys, credentials | ❌ | ❌ | ✅ |
| Conflict copies instead of silent overwrites | n/a | varies | ✅ |
| Snapshot history, restore, deploy pin | ✅ | varies | ✅ |
| Private tailnet hub with no port forwarding | ❌ | ❌ | ✅ |
| Structured tools for your AI coding agent | ❌ | ❌ | ✅ |

<details>
<summary>🔍 <b>The full feature list</b></summary>

- ⚡ **Live, bidirectional sync.** A filesystem watcher sends changes; peers receive
  them through a persistent event stream. Periodic rescans catch missed events.
- 🧹 **Developer-friendly filtering.** `.devignore` uses gitignore syntax. Optional
  default ignores skip caches, dependencies, and build output.
- 🛡️ **Secret guard.** Default deny patterns block `.env` files, private keys, and
  credential paths independently of `.devignore`; add your own patterns too.
- ⚔️ **Conflict copies.** Concurrent edits preserve losing file versions as
  `.conflict-*` copies instead of silently discarding them.
- 🧩 **Efficient transfers.** FastCDC chunking, BLAKE3 content addressing, deduplication,
  optional gzip, and bandwidth caps reduce repeated uploads.
- 🎯 **Selective mounts.** Mount a whole share or one subdirectory, read-write or
  read-only. Per-device exclusions keep local choices local.
- 🕰️ **Snapshots and deployment.** Browse history, restore a file or tree, or pin a
  mount to a snapshot for a deployment.
- 🪝 **Hooks and visibility.** Run lifecycle hooks, inspect JSON status, diagnose
  problems with `doctor`, and enable the hub's built-in live dashboard.

</details>

## 🗺️ Core concepts

```mermaid
mindmap
  root((📦 devbox))
    🖥️ Hub
      shares
      snapshots
      join tokens
      dashboard
      🔒 tsnet
    💻 Client
      join
      publish
      mount
      start
    🛡️ Safety
      secret guard
      conflict copies
      .devignore
    🤖 Agents
      devbox mcp
      read tools
      write tier
      destructive tier
```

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

**🐧 Linux / 🍎 macOS client:**

```bash
curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh | sh
```

**🪟 Windows (PowerShell):**

```powershell
irm https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.ps1 | iex
```

**🖥️ Install the hub as well:**

```bash
curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh -o install.sh
sh install.sh --hub --no-service
```

| Installer option | What it does |
|---|---|
| `--hub` | Also install `devbox-hub` |
| `--mcpd-plugin` | Install the optional native Mozilla mcpd plugin (v2.3.0+); see the [mcpd guide](examples/mcpd/README.md) |
| `--service` | Install a keep-alive service for the **client sync daemon** (run the hub separately) |
| `--no-service` | Skip the service |
| `--release-url` / `DEVBOX_RELEASE_URL` | Select a versioned release |

📥 Download from [GitHub Releases](https://github.com/shoemoney/devbox/releases) or
the [Forgejo distribution mirror](https://git.shoemoney.ai/shoemoney/devbox-dist/releases).
Both are public and include `devbox`, `devbox-hub` and `SHA256SUMS`:

| Platform | amd64 | arm64 | arm (32-bit Pi OS) |
|---|:---:|:---:|:---:|
| 🐧 Linux | ✅ | ✅ | ✅ direct download |
| 🍎 macOS | ✅ | ✅ | |
| 🪟 Windows | ✅ | | |

The shell installer supports amd64 and arm64. The optional `devbox-mcpd-plugin`
has matching platform binaries.

<details>
<summary>🛠️ <b>Unreleased shell installer behavior</b></summary>

In the source checkout, `--bin-dir DIR` or `DEVBOX_BIN_DIR` treats the destination
literally, expanding only a leading `~/` to the home directory. Quote the value so
your calling shell preserves spaces, `$` signs, and backticks; the installer does
not evaluate them. For example:
`sh ./install.sh --bin-dir '~/tools with spaces/bin' --no-service`.
This fix is not yet in the release-hosted installer linked above.

</details>

## 🔒 Built-in Tailscale, one hub binary

Run your own sync hub on a NAS, Pi, server, or spare computer. **The hub can join
its tailnet directly** using embedded [Tailscale (`tsnet`)](https://tailscale.com/docs/features/tsnet).
No separate Tailscale installation on the hub, root privileges, TUN device,
router port forwarding, or reverse proxy is required for this mode. 🎉

📖 **[Walkthrough: a tsnet hub, two clients, and a recorded local sync and MCP demo](docs/tsnet-walkthrough.md)**

![Built-in Tailscale flags captured from the devbox-hub CLI](docs/images/tailscale-help.png)

*Actual CLI help, rendered for readability. The hub joins the tailnet itself.*

| 🔐 Layer | Who provides it |
|---|---|
| Network identity + encrypted transport | 🛰️ Tailscale (embedded in the hub, regular app on clients) |
| Device enrollment | 🎟️ one-time devbox join tokens |
| Request authorization | 🔑 devbox bearer authentication |
| Stored file encryption | ⬜ not provided by the transport |

**The `http://` endpoint travels inside Tailscale's encrypted network.** Embedded
mode exposes the hub API only through its Tailscale node; it does not also open
the API port on your machine's LAN or public interfaces. Tailnet access rules
still apply, and devbox's own join tokens and bearer authentication remain required.

**This release embeds Tailscale in the hub.** Client machines need the regular
Tailscale app, connected to a tailnet that can reach the hub. Embedded client
networking is not included in this release. The embedded hub is a separate
Tailscale device, even if its host machine already runs Tailscale.

## 🚀 Tailscale quick start

```mermaid
flowchart LR
    S1["1️⃣ devbox-hub serve<br/>--tailscale"] --> S2["🔗 open login URL"]
    S2 --> S3["2️⃣ devbox-hub token"]
    S3 --> S4["💻 devbox join<br/>publish, start"]
    S4 --> S5["3️⃣ new token,<br/>second machine"]
    S5 --> S6["💻 devbox join<br/>mount, start"]
```

### 1️⃣ Start your private hub

```bash
devbox-hub serve --data ./hub-data --tailscale --tailscale-hostname devbox-hub
```

Authenticate using the terminal's login URL. Once connected, the hub prints its
private endpoint:

```text
http://devbox-hub.<your-tailnet>.ts.net:8080
```

The default startup deadline is two minutes; allow longer with
`--tailscale-start-timeout 5m` if needed. Keep the hub running and use another
terminal for administrative commands.

<details>
<summary>🗝️ <b>Unattended enrollment and state directory</b></summary>

For unattended first enrollment, set **`TS_AUTHKEY`** in the service environment
or a protected environment file. Do not commit it or put it in command-line
arguments. Once enrolled, the persisted state reconnects without the auth key.

The embedded node stores its identity under **`<data>/tailscale`**, with a private
state directory. Keep this directory across upgrades and include it in protected
filesystem backups. Do not share one state directory between running hub processes
or clone the same node identity onto multiple hosts. `devbox-hub backup` backs up
the hub database and blobs; separately preserve the Tailscale state directory.

</details>

### 2️⃣ Enroll the first client

On the hub machine, mint a one-time token:

```bash
devbox-hub token --data ./hub-data
```

On your client, connect the Tailscale app, then use the endpoint printed by the hub:

```bash
devbox join http://devbox-hub.<your-tailnet>.ts.net:8080 <join-token>
devbox publish ~/Projects projects
devbox start
```

The hostname is an example: Tailscale may assign a different name when a device
with that name already exists. Use the actual printed endpoint. MagicDNS must be
available on clients to use its hostname; the hub's Tailscale IP works too.

### 3️⃣ Mount it on another machine

Mint a **new** token on the hub, connect that machine's Tailscale app, then:

```bash
devbox join http://devbox-hub.<your-tailnet>.ts.net:8080 <another-join-token>
devbox mount projects ~/Projects
devbox start
```

🎯 For a subdirectory or read-only checkout:

```bash
devbox mount projects/my-app ~/work/my-app
devbox mount projects ~/mirror --ro
```

🩺 Run `devbox doctor` if the connection fails. Check that the hub is running, the
client is connected to Tailscale, and tailnet policy allows its connection to
port 8080. A Tailscale login does not replace a devbox join token.

### 🎛️ Tailscale options

| Hub flag | Default | Purpose |
|---|---|---|
| `--tailscale` | off | Enable the embedded, tailnet-only API listener |
| `--tailscale-hostname` | `devbox-hub` | Requested name for this Tailscale node |
| `--tailscale-state-dir` | `<data>/tailscale` | Persistent Tailscale identity directory |
| `--tailscale-start-timeout` | `2m` | Maximum time to connect and authenticate |
| `--listen` | `:8080` | API port; in embedded mode use `:PORT` |

Tailscale mode accepts a wildcard listen address and serves that port on its own
node only. An explicit host such as `127.0.0.1:8080` is rejected instead of being
silently overridden. The optional dashboard remains a separate host listener
(default `127.0.0.1:8099`); `--tailscale` does not publish it to the tailnet.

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

<details>
<summary>🐳 <b>Docker and Compose</b></summary>

The repository's `docker-compose.yml` runs the ordinary LAN listener. For an
embedded Tailscale container, use the built image with a persistent `/data`
volume and command `serve --data /data --tailscale --listen :8088`; no published
API port or `/dev/net/tun` is needed. Supply `TS_AUTHKEY` securely on first run
or authenticate through the container logs. The ordinary Compose healthcheck
probes the host-network API, so it must be replaced for tailnet-only mode.

</details>

## 🤖 Built-in MCP for agents

**New in v2.2.0:** connect your coding agent directly to devbox with the built-in
Model Context Protocol server. It ships in the same client binary, talks over local
stdio, and needs no extra MCP service or Node runtime. 🚀

```bash
codex mcp add devbox -- /absolute/path/to/devbox mcp
```

<details>
<summary>🧾 <b>Any agent that accepts <code>mcpServers</code> JSON</b></summary>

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

</details>

![Actual MCP tool discovery and selected status fields from a live demo](docs/images/mcp-tools.png)

*Captured from the built-in stdio server using an isolated enrolled device.*

Twelve tools in three permission tiers. You opt into each tier explicitly:

| Tier | Flag | Tools |
|---|---|---|
| 🔍 Inspect (default) | none | `devbox_status`, `devbox_doctor`, `devbox_conflicts`, `devbox_history`, `devbox_members` |
| ✏️ Write | `--allow-writes` | adds `devbox_pause`, `devbox_resume`, `devbox_publish`, `devbox_mount` |
| 💥 Destructive | `--allow-writes --allow-destructive` | adds `devbox_restore`, `devbox_deploy`, `devbox_unmount` |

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

```mermaid
flowchart LR
    Agent["🤖 AI coding agent"] -->|"local stdio"| MCP["devbox mcp"]
    MCP --> Client["💻 Enrolled devbox client"]
    Client -->|"regular Tailscale app"| Hub["🖥️ Hub with embedded Tailscale"]
```

**Tailscale connects your machines; MCP connects your agent.** 🔌 Read the
[MCP setup guide](docs/MCP.md) for tool names, configuration, execution limits,
and errors, or the [implementation plan](docs/MCP-PLAN.md) for scope.

### 🦊 Mozilla AI mcpd plugin

v2.3.0 ships an optional `devbox-mcpd-plugin` built in native Go with Mozilla's
official Go plugin SDK. It records tool-request metadata without logging arguments
or file contents. Use the [tested mcpd setup](examples/mcpd/README.md) to enable it
alongside devbox's built-in MCP server; Go and PHP plugins share mcpd's middleware
protocol.

## 🧰 Commands

| Client command | Purpose |
|---|---|
| 🤖 `devbox mcp` | Serve structured agent tools over local stdio |
| 🧙 `devbox setup` | Interactive first-run setup |
| 🎟️ `devbox join <hub> <token>` | Enroll this device |
| 📤 `devbox publish <localdir> <share>` | Create a share and push its files |
| 📥 `devbox mount <share[/subpath]> <localdir>` | Mount and pull a share |
| ⏏️ `devbox unmount <share>` | Remove a local mount |
| ▶️ `devbox start` / `stop` | Run or stop the sync daemon |
| ⏸️ `devbox pause` / `resume` | Pause or resume daemon sync |
| 📋 `devbox status --json` | Inspect device and mount status |
| 🩺 `devbox doctor --json` | Diagnose config, connection, and filesystem issues |
| 🕰️ `devbox log <share>` | List snapshots |
| ♻️ `devbox restore <share> <snapshot> [path]` | Restore a file or share |
| 📌 `devbox deploy <share> <snapshot>` | Pin a mount to a snapshot |
| ⚔️ `devbox conflicts` | List conflict copies |
| 🙈 `devbox ignore <pattern>` | Add an ignore pattern |
| 🪝 `devbox hook list <share>` | Inspect lifecycle hooks |
| ✉️ `devbox invite <share> <principal> <role>` | Invite a member with a per-share role |
| 👥 `devbox members <share>` | List memberships |

<details>
<summary>🖥️ <b>Hub administration</b></summary>

Hub administration includes `token`, `readonly`, `revoke`, `member`, `principal`,
`share ls`, `device ls`, `backup`, `fsck`, and `gc`. Run `<command> --help` for
arguments. Memberships support viewer, editor, admin, and owner roles; this
release's membership layer enforces writes. Read-side ACL enforcement remains
planned, so use a hub for a trusted group rather than mutually untrusted tenants.

</details>

## 📊 Built-in dashboard

<p align="center"><img src="docs/images/dashboard.png" alt="Live devbox dashboard showing three devices and three demo shares" width="1000"></p>

*Live hub dashboard with isolated demo data. The capture uses a local hub; it is
not evidence of production Tailscale enrollment.*

```bash
devbox-hub serve --data ./hub-data --tailscale --dashboard
# Dashboard: http://127.0.0.1:8099 on the hub host
```

| Endpoint / flag | What you get |
|---|---|
| `--dashboard` | 📺 devices, shares, transfers, and conflicts, local by default |
| `--dashboard-token` | 🔑 require a token when exposing it beyond loopback |
| `/healthz`, `/readyz` | 💓 health and readiness on the API listener |
| `/metrics` + `--metrics-token` | 📈 Prometheus metrics, optionally token-restricted |

## ⚙️ Configuration

Machine configuration lives at `$XDG_CONFIG_HOME/devbox`, otherwise
`~/.config/devbox` on Linux/macOS or `%AppData%\devbox` on Windows.

| File | Holds |
|---|---|
| 📄 `daemon.toml` | enrollment and mounts |
| 🎛️ `config.toml` | tunables |
| 🙈 `.devignore` | per-share filters (gitignore syntax) |

```toml
[transfer]
max_kbps = 0
compress = true

[sync]
rescan_seconds = 60
ignore_defaults = true

[secrets]
extra_patterns = ["*.secret", "vault-*"]
```

Device-local mount exclusions avoid syncing a path on one machine without changing
peers. Secret filtering is independent of both. Hooks support pre/post push and
pull plus conflict events; a pre-hook can veto an operation. The hook runner
requires bash (or PowerShell for `.ps1` hooks).

🍎 On macOS, grant the `devbox` binary Full Disk Access when syncing protected
folders such as Desktop, Documents, Downloads, or iCloud. `devbox doctor` checks
mount access and reports failures.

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

Keep backups of the hub's data and identity. `deploy/redeploy-hub.sh` provides the
gated upgrade flow above. Review its host settings before running it. For embedded
mode, preserve the Tailscale directory and the hub service's `--tailscale`
arguments during upgrades.

## 🏗️ Build and release

Building the current embedded hub requires **Go 1.27.4 or newer**, matching the
pinned Tailscale dependency. Downloading prebuilt binaries needs no Go toolchain.

```bash
go build ./cmd/devbox ./cmd/devbox-hub
go vet ./...
go test -race ./...
VERSION=v2.3.0 ./scripts/build-release.sh
```

The release script cross-compiles the client, hub, and optional mcpd plugin for six
platform/architecture combinations and generates checksums. The default installer
uses Forgejo; `--release-url` can select either host.

### 📏 Proof in numbers

| Number | What it is | Source |
|---|---|---|
| **129** | top-level tests passing, 0 failing, across **16** `internal/` packages | `go test -count=1 ./internal/...` at commit `f513e1d`, 2026-12-04 |
| **12** | MCP tools (5 inspect, 4 write, 3 destructive) | [`cmd/devbox/mcp.go`](cmd/devbox/mcp.go) |
| **6** | release platform/architecture targets | [`scripts/build-release.sh`](scripts/build-release.sh) |
| **4 / 16 / 64 KiB** | FastCDC min / average / max chunk size | [`internal/chunk/chunk.go`](internal/chunk/chunk.go) |

## 🛣️ Roadmap

| Status | Item |
|:---:|---|
| ✅ | Live sync, conflict copies, snapshots, deploy pins (released) |
| ✅ | Embedded Tailscale hub (v2.1.0) |
| ✅ | Built-in MCP server (v2.2.0) |
| ✅ | Native Mozilla mcpd plugin (v2.3.0) |
| 🔨 | Source-only [reliability fixes](docs/reliability-fixes.md), not yet released |
| ⬜ | Embedded client networking |
| ⬜ | Read-side ACLs |
| ⬜ | Client-side encryption |
| ⬜ | Peer chunk exchange |

Tailscale transport encryption protects the connection; it does not encrypt stored
hub files or replace end-to-end file encryption. Design documents:
[original sync design](docs/superpowers/specs/2026-06-22-devbox-design.md) and
[v2 roadmap](docs/V2-SPEC.md).

## ⚖️ License

The hub and client are licensed under [AGPLv3](LICENSE). Self-host the core for
free. See dependency licenses for third-party components, including Tailscale.

---

<div align="center">

📦 **devbox:** because "it's on my other laptop" is not a valid excuse anymore. 💻 ↔️ 🖥️ ↔️ 🍓

*Sync early, sync often, and may your conflict copies be few.* ⚔️✨

</div>
