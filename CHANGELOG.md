# Changelog

All notable changes to devbox. Newest first. Dates are release dates.

## [Unreleased] — v2.4.0 "Live Hub"

### Added
- 📊 **Live dashboard data:** real wire bytes per box (up and down, gzip-aware) with a live per-second rate, true connected boxes (live streams, address, connected since), files per transfer (added, modified, deleted; downloads inferred and labelled), and a persistent, searchable, paginated activity log with retention flags (`--dashboard-log-retention`, `--dashboard-log-max-rows`, `--dashboard-record-files`).
- 📱 **New dashboard:** mobile-first live page with a WebGPU hero (WebGL2 and canvas fallbacks), Boxes page, log with type-ahead, and guided "show me how" tours.
- ➕ **Add a box from the dashboard:** one pasted line per OS with a one-time, 10-minute join key baked in; the new box appears live when it joins.
- ❌ **Delete a box from the dashboard:** revokes it at once and closes its live streams.
- 🔐 **Dashboard on the tailnet over HTTPS** (`--dashboard-tailscale`): view open to tailnet members; admin limited to `--dashboard-admin-user` logins or an explicit Tailscale capability; `--dashboard-admin=false`, `--dashboard-trust-loopback`, `--dashboard-allow-tagged`, `--dashboard-public-url`, `--dashboard-host`.
- 🙈 **`.devignore` in every directory** with the same rules and matching as `.gitignore`, checked against real `git`; edits apply on the next sync without a restart.
- 📡 **LAN sync (opt-in, `[lan] enabled = true`):** boxes on the same network swap chunks directly over mutual TLS pinned to device keys, authorised by short-lived hub rosters, hash-verified, falling back to the hub.
- 🎬 `scripts/dashboard-demo.sh`: a throwaway hub plus three busy clients for demos.

### Fixed
- Push conflicts retry with peer edits preserved; hub push acceptance is atomic; the shell installer keeps literal bin directory paths.
- Removing an ignore rule can no longer cause a file to be deleted on other devices; a file/directory name clash no longer stops every pull.

### Security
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
