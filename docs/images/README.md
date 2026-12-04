# Documentation screenshots

These images show released CLI output and a running isolated demo. They do not
show production data, credentials, or production-tailnet enrollment.

- `tailscale-help.png`: screenshot of an HTML terminal-style presentation of the
  actual `devbox-hub serve --help | grep -- --tailscale` output. The presentation
  adds a title/caption; the flag descriptions are captured from the binary.
- `mcp-tools.png`: screenshot of a terminal-style presentation of actual MCP
  tool discovery and a `devbox_status` result from the built-in stdio server.
  The server uses an isolated enrolled demo config.
- `dashboard.png`: the older v2.2.0 capture, kept only because
  [docs/releases/v2.2.0.md](../releases/v2.2.0.md) links it; the README uses the newer captures below.
- `dashboard-live-1440.png` and `dashboard-shares-1440.png`: browser captures of
  the live dashboard from a local hub with four real boxes syncing a share through
  actual sync daemons. Home folders are shown as `~`. The renderer was WebGL2.
  The dashboard is separate from the API and is not itself published by `--tailscale`.

The Tailscale client/server distinction remains the same in every capture:
the hub embeds tsnet, client machines use regular Tailscale, and MCP runs over
local stdin/stdout in the client binary.
