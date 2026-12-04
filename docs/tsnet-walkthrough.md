# A devbox hub with its own Tailscale identity

![Recorded local sync and MCP discovery, without tailnet enrollment](media/tsnet-walkthrough.svg)

[Replay the terminal recording](media/tsnet-walkthrough.cast). This demo uses a
loopback hub and two isolated client configurations on one computer. It shows
actual file transfer, a live edit arriving, and MCP discovery, without joining a
tailnet, so the recording shows no tailnet names. I also ran the tailnet steps
below for real: the hub enrolled on my tailnet, one client on a second machine,
and a file edit crossed between them. That output is quoted with the tailnet
name replaced.

## What I built

I built devbox as a self-hosted, Go implementation of “Dropbox for devs” that
syncs working directories through a hub. It is open source under
[AGPLv3](../LICENSE), with snapshot history, conflict copies, selective mounts,
and a built-in MCP server for coding agents.

## Why I embedded tsnet

I wanted the hub to bring its network connection with it. With tsnet, the hub
joins a tailnet inside its own process: no second daemon to install on the hub,
no root or TUN device, and no router port forwarding. The API listener belongs
to the embedded node, so this mode opens no API port on the host's LAN or public
interfaces. It still uses an API port inside the tailnet.

The tailnet supplies network identity and encrypted transport. Devbox still
requires its own enrollment tokens and bearer authentication; network membership
does not replace application authorization. The `http://` URL runs inside that
encrypted connection. Stored file contents are not encrypted by this transport.
Client machines still need the regular Tailscale app. The implementation is in
[the hub's network adapter](../cmd/devbox-hub/tailscale.go).

## Bring up the hub and two clients

Use the [installation instructions](../README.md#-install) to install
`devbox-hub` on the hub and `devbox` on both clients. For the local recording,
I built the two commands from source with the Go version required by
[go.mod](../go.mod):

```bash
go build -o /tmp/devbox-walkthrough-bin/ ./cmd/devbox ./cmd/devbox-hub
```

On the hub, start the embedded node:

```bash
devbox-hub serve --data ./hub-data --tailscale \
  --tailscale-hostname devbox-hub --listen :8080 \
  --tailscale-start-timeout 5m
```

Open the authentication URL logged on first enrollment. After `Up` succeeds,
the hub opens the listener and prints the endpoint, preferring the node's DNS
name and falling back to its Tailscale IP. On my tailnet it printed:

```text
devbox-hub 0.0.0-dev listening on http://devbox-hub.<your-tailnet>.ts.net:8080 (data: ./hub-data · dashboard: off)
built-in Tailscale: tailnet-only API · encrypted transport · devbox join tokens required
```

From another machine on the tailnet, `curl` on that URL's `/healthz` returned
200. On the hub's own host, `127.0.0.1:8080` refused the connection, which is
the point: the port exists only on the embedded node. Leave this terminal
running. Allow both clients to reach the hub under your
tailnet's access rules.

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

Publish uploads the initial snapshot; mount registers the directory for ongoing
sync. Start runs in the foreground. Keep it running in its own terminal.

Mint a fresh token on the hub for client B. Connect B's Tailscale app, set its
`HUB_URL` and new `JOIN_TOKEN`, then:

```bash
devbox join "$HUB_URL" "$JOIN_TOKEN"
devbox mount demo "$HOME/devbox-demo"
devbox start
```

From another terminal, edit A's file and inspect B's copy. In my run, B had
`hello.txt` within a few seconds of `devbox start`, and a line appended on A
showed up on B a few seconds later. Use Ctrl-C in each
daemon terminal to stop live syncing. These operations follow the
[client command implementations](../cmd/devbox/main.go); the recording executes
the same join, publish, mount, and start operations with isolated local paths.

## What a coding agent gets

Configure an MCP client to launch `devbox mcp` over stdio. By default it exposes
`devbox_status`, `devbox_doctor`, `devbox_conflicts`, `devbox_history`, and
`devbox_members`. These inspect local configuration and, where needed, the
shared hub using that client's enrollment.

`--allow-writes` adds pause, resume, publish, and mount. Also passing
`--allow-destructive` adds restore, deploy, and unmount. Mount can merge and push
local files, even though it is available in the write tier. This lets an agent
work with files shared across boxes; it is not a remote shell or a tool for
executing commands on another machine. See [MCP setup](MCP.md) and
[the tool definitions](../cmd/devbox/mcp.go).

## Three sharp edges

1. **Identity lives on disk.** The default state directory is
   `<data>/tailscale`, forced to mode 0700. Preserve it across upgrades, never
   share it between running instances, and back it up separately:
   [hub backup](../cmd/devbox-hub/main.go) excludes it.
2. **Enrollment consumes startup time.** The default deadline is two minutes,
   including interactive login. I use five above. An unattended first enrollment
   can use `TS_AUTHKEY` in a protected environment; it is a Tailscale enrollment
   credential, distinct from the one-time devbox tokens. Never put it in this
   tutorial or a recording.
3. **Listener scope matters.** Embedded mode rejects explicit host addresses
   such as loopback; use `:PORT`. The optional dashboard has a separate host
   listener and is not automatically published through tsnet. See
   [startup wiring and flags](../cmd/devbox-hub/main.go).

## What is next

I restarted the hub once during the tailnet run. It came back under the same
name with no new login, because the node identity is in the state directory. I
have not yet measured how long clients take to resume live sync after a hub
restart, so that is my next test, followed by embedding tsnet in the client so
a machine needs nothing but devbox. To try it yourself, follow the tailnet steps
above or reproduce the [local recording](media/record-tsnet-demo.py).
