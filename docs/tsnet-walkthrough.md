<div align="center">

# 🛰️ A devbox hub with its own Tailscale identity

[![tsnet](https://img.shields.io/badge/tsnet-embedded%20in%20the%20hub-242424?style=for-the-badge&logo=tailscale&logoColor=white)](../cmd/devbox-hub/tailscale.go) [![clients](https://img.shields.io/badge/clients-regular%20Tailscale%20app-4c6ef5?style=for-the-badge)](#-bring-up-the-hub-and-two-clients) [![MCP](https://img.shields.io/badge/MCP-stdio-FF6F00?style=for-the-badge)](MCP.md) [![license](https://img.shields.io/badge/license-AGPLv3-blue?style=for-the-badge)](../LICENSE)

</div>

> 😖 **Pain:** a sync hub at home means a second daemon, root, a TUN device, or a router port forward you will regret.
>
> ✨ **Potential:** what if the hub brought its own private network with it, inside one process?
>
> ✅ **Proof:** the recording below, plus a real two-machine tailnet run quoted further down. Start the hub with one flag: `devbox-hub serve --data ./hub-data --tailscale`

<p align="center">
  <img src="media/tsnet-walkthrough.svg" alt="Recorded local sync and MCP discovery, without tailnet enrollment" width="1000">
</p>

🎬 [Replay the terminal recording](media/tsnet-walkthrough.cast). This demo uses a
loopback hub and two isolated client configurations on one computer. It shows
actual file transfer, a live edit arriving, and MCP discovery, without joining a
tailnet, so the recording shows no tailnet names. I also ran the tailnet steps
below for real: the hub enrolled on my tailnet, one client on a second machine,
and a file edit crossed between them. That output is quoted with the tailnet
name replaced.

| 🎥 What the recording shows | 🛰️ What the real tailnet run showed |
|---|---|
| ✅ loopback hub + two isolated clients on one computer | ✅ hub enrolled on a real tailnet |
| ✅ file transfer and a live edit arriving | ✅ a client on a second machine received a file edit |
| ✅ MCP tool discovery | ✅ `/healthz` returned 200 from another tailnet machine |
| ⬜ tailnet enrollment (not recorded on purpose) | ✅ `127.0.0.1:8080` refused on the hub's own host |

## 📊 A live hub with six machines

A separate v2.6.2 recording shows a real hub on an AWS t4g.small with its own embedded Tailscale node. Six machines synced through it, including Linux boxes on the home LAN, a Mac Studio, and an Ubuntu container using its host's Tailscale connection.

![Terminal recording: the measured hub memory, a live health check of the AWS hub over Tailscale, a ps snapshot of a client, binary sizes and every box’s measured resource use](media/tailscale-stats.gif)

The health check over Tailscale and the `ps` snapshot are live. The other numbers are the saved measurements from the busy sync window.

![Measured resource use for the embedded Tailscale hub and six clients](images/tailscale-resource-card.png)

[Raw samples and measurement method](media/tailscale-resource-samples.json).

## 📦 What I built

I built devbox as a self-hosted, Go implementation of "Dropbox for devs" that
syncs working directories through a hub. It is open source under
[AGPLv3](../LICENSE), with snapshot history, conflict copies, selective mounts,
and a built-in MCP server for coding agents.

## 🔒 Why I embedded tsnet

I wanted the hub to bring its network connection with it. With tsnet, the hub
joins a tailnet inside its own process: no second daemon to install on the hub,
no root or TUN device, and no router port forwarding. The API listener belongs
to the embedded node, so this mode opens no API port on the host's LAN or public
interfaces. It still uses an API port inside the tailnet.

```mermaid
flowchart LR
    subgraph HOST["🖥️ hub host"]
        subgraph PROC["devbox-hub process"]
            TS["🛰️ tsnet node"] --> API["API listener :8080"]
        end
        LAN["🚫 LAN / public interfaces:<br/>no API port"]
    end
    A["💻 client A<br/>Tailscale app"] -->|"encrypted tailnet"| TS
    B["💻 client B<br/>Tailscale app"] -->|"encrypted tailnet"| TS
```

The tailnet supplies network identity and encrypted transport. Devbox still
requires its own enrollment tokens and bearer authentication; network membership
does not replace application authorization. The `http://` URL runs inside that
encrypted connection. Stored file contents are not encrypted by this transport.
Client machines still need the regular Tailscale app. The implementation is in
[the hub's network adapter](../cmd/devbox-hub/tailscale.go).

| 🔐 Concern | Handled by |
|---|---|
| Network identity, encrypted transport | 🛰️ tailnet |
| Enrollment | 🎟️ one-time devbox tokens |
| Authorization | 🔑 devbox bearer authentication |
| Stored file contents | ⬜ not encrypted by this transport |

## 🚀 Bring up the hub and two clients

Use the [installation instructions](../README.md#-install) to install
`devbox-hub` on the hub and `devbox` on both clients. For the local recording,
I built the two commands from source with the Go version required by
[go.mod](../go.mod):

```bash
go build -o /tmp/devbox-walkthrough-bin/ ./cmd/devbox ./cmd/devbox-hub
```

```mermaid
sequenceDiagram
    autonumber
    participant HUB as 🖥️ Hub
    participant CA as 💻 Client A
    participant CB as 💻 Client B
    HUB->>HUB: serve --tailscale, open login URL
    HUB->>HUB: token --ttl 1h
    CA->>HUB: join, publish demo, mount, start
    HUB->>HUB: token for B
    CB->>HUB: join, mount demo
    HUB-->>CB: initial hello.txt arrives during mount
    CB->>HUB: start
    CA->>HUB: append a line
    HUB-->>CB: edit arrives a few seconds later
```

### 1️⃣ Start the embedded node

```bash
devbox-hub serve --data ./hub-data --tailscale \
  --tailscale-hostname devbox-hub --listen :8080 \
  --tailscale-start-timeout 5m
```

Open the authentication URL logged on first enrollment. After `Up` succeeds,
the hub opens the listener and prints the endpoint, preferring the node's DNS
name and falling back to its Tailscale IP. A source build reports
`0.0.0-dev` by default. The v2.6.0 release binary reports `v2.6.0`. Here is
the output from my source build with the tailnet name replaced.

```text
🛰️  devbox-hub 0.0.0-dev listening on http://devbox-hub.<your-tailnet>.ts.net:8080 (data: ./hub-data · dashboard: off)
🔒 built-in Tailscale: tailnet-only API · encrypted transport · devbox join tokens required
```

From another machine on the tailnet, `curl` on that URL's `/healthz` returned
200. On the hub's own host, `127.0.0.1:8080` refused the connection, which is
the point: the port exists only on the embedded node. Leave this terminal
running. Allow both clients to reach the hub under your tailnet's access rules.

### 2️⃣ Mint a token and enroll client A

In a second terminal on the hub, mint a one-time devbox enrollment token:

```bash
devbox-hub token --data ./hub-data --ttl 1h
```

On client A, connect the regular Tailscale app. Set `HUB_URL` to the printed
endpoint and `JOIN_TOKEN` to that token in your local shell, then run:

```bash
devbox join "$HUB_URL" "$JOIN_TOKEN"
mkdir -p "$HOME/devbox-demo"
printf 'hello from client A\n' > "$HOME/devbox-demo/hello.txt"
devbox publish "$HOME/devbox-demo" demo
devbox mount demo "$HOME/devbox-demo"
devbox start
```

Publish uploads the initial snapshot. Mount registers the directory and syncs it
once. Start runs live sync in the foreground. Keep it running in its own terminal.

### 3️⃣ Enroll client B and watch the edit land

Mint a fresh token on the hub for client B. Connect B's Tailscale app, set its
`HUB_URL` and new `JOIN_TOKEN`, then:

```bash
devbox join "$HUB_URL" "$JOIN_TOKEN"
devbox mount demo "$HOME/devbox-demo"
devbox start
```

Client B gets the initial `hello.txt` during `devbox mount`. With both daemons
running, edit A's file from another terminal and inspect B's copy. In my run,
a line appended on A showed up on B a few seconds later. Use Ctrl-C in each
daemon terminal to stop live syncing. The recording runs the same join, publish,
mount, and start commands with isolated local paths. See the
[client command implementations](../cmd/devbox/main.go).

## 🤖 What a coding agent gets

Configure an MCP client to launch `devbox mcp` over stdio. These tools inspect
local configuration and, where needed, the shared hub using that client's
enrollment.

| Tier | Flag | Tools |
|---|---|---|
| 🔍 Inspect (default) | none | `devbox_status`, `devbox_doctor`, `devbox_conflicts`, `devbox_history`, `devbox_members` |
| ✏️ Write | `--allow-writes` | adds pause, resume, publish, and mount |
| 💥 Destructive | `--allow-writes --allow-destructive` | adds restore, deploy, and unmount |

Mount can merge and push local files, even though it is available in the write
tier. This lets an agent work with files shared across boxes; it is not a remote
shell or a tool for executing commands on another machine. See
[MCP setup](MCP.md) and [the tool definitions](../cmd/devbox/mcp.go).

## 🔪 Three sharp edges

<details open>
<summary>🗝️ <b>1. Identity lives on disk</b></summary>

The default state directory is `<data>/tailscale`, forced to mode 0700. Preserve
it across upgrades, never share it between running instances, and back it up
separately: [hub backup](../cmd/devbox-hub/main.go) excludes it.

</details>

<details open>
<summary>⏱️ <b>2. Enrollment consumes startup time</b></summary>

The default deadline is two minutes, including interactive login. I use five
above. An unattended first enrollment can use `TS_AUTHKEY` in a protected
environment; it is a Tailscale enrollment credential, distinct from the one-time
devbox tokens. Never put it in this tutorial or a recording.

</details>

<details open>
<summary>🎧 <b>3. Listener scope matters</b></summary>

Embedded mode rejects explicit host addresses such as loopback; use `:PORT`. The
green-on-black dashboard is optional. Add `--dashboard` for the separate host
listener at `127.0.0.1:8099` by default. Add `--dashboard-tailscale` as well to
serve it through the embedded node. See the [README dashboard guide](../README.md#-built-in-dashboard)
for HTTPS prerequisites, fallback and administration rules.

</details>

## 🛣️ What is next

I restarted the hub once during the tailnet run. It came back under the same
name with no new login, because the node identity is in the state directory.

| Status | Next step |
|:---:|---|
| ✅ | Hub restart keeps its tailnet identity, no new login |
| 🔨 | Measure how long clients take to resume live sync after a hub restart |
| ⬜ | Embed tsnet in the client, so a machine needs nothing but devbox |

To try it yourself, follow the tailnet steps above or reproduce the
[local recording](media/record-tsnet-demo.py).

---

<div align="center">

🛰️ *One process, one flag, zero port forwards. Your router can finally relax.* 📦✨

[⬅️ Back to the README](../README.md)

</div>
