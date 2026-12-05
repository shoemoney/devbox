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
- `dashboard-live-1440.png` and `dashboard-shares-1440.png`: 1440x900 captures of
  the v2.6.0 green-on-black dashboard from a local hub (loopback) with four real
  boxes (`laptop`, `desktop`, `build-box`, `studio-mac`) syncing a `myapp` share
  through actual sync daemons, with files moving while the Live page was taken.
  Not `?demo=1`. Home folders are shown as `~` (a text substitution in the page
  at capture time). The renderer was **WebGL2**: the capture box has no GPU, so the
  neon sun, grid and rain are the WebGL2 version of the same look.
  The dashboard is separate from the API and is not itself published by `--tailscale`.
- `dashboard-cyber-live-1920.png` and `dashboard-cyber-live-390.png`: real WebGPU
  renders of the same dashboard, kept from the v2.6.0 release work.

The Tailscale client/server distinction remains the same in every capture:
the hub embeds tsnet, client machines use regular Tailscale, and MCP runs over
local stdin/stdout in the client binary.
