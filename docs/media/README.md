# Recordings

Every GIF here was recorded from the shipped dashboard (or the real `devbox` binary) against a real local hub with real boxes (`laptop`, `desktop`, `build-box`, `studio-mac`), not mock data.

| File | Shows |
|---|---|
| `hero-live.gif` | Live page on a phone: transfers moving between four boxes |
| `add-a-box.gif` | Add a box: copy the one-time line, the box joins live |
| `new-share.gif` | New share from `laptop:~/projects/myapp`, give it to `desktop`, it syncs |
| `read-only-remove.gif` | Switch a box to read only, remove it, files stay |
| `log-search.gif` | Log search with type-ahead |
| `devignore.gif` / `devignore.tape` | Nested `.devignore`, terminal recording (VHS tape included) |

Honest notes:
- The recordings show the v2.6.0 green-on-black cyberpunk dashboard, captured at 390x844 (phone) and re-framed into a phone bezel with a caption underneath.
- Real data: a real local hub (`devbox-hub serve --dashboard`) on loopback, four real boxes (`laptop`, `desktop`, `build-box`, `studio-mac`) running real sync daemons, and a real `myapp` share. No `?demo=1`. Transfers in `hero-live.gif` are real files (1 to 4 MB, random bytes) written on `laptop`, `desktop` and `studio-mac` and synced through the hub to the others, with `build-box` read only.
- The **join key is blurred** in `add-a-box.gif`, and no token appears in any frame. The dashboard itself hides the one-time line until it is copied, and the capture adds a blur to any element that shows a token. The line is copied to the clipboard in the recording; its token was used on a local hub that has since been deleted. Every frame was also run through OCR and searched for `set -e`, `curl`, `devbox join` and any 22+ character token; nothing matched.
- In `add-a-box.gif`, the caption reads "Copied. Demo box joins from this host" because the join step is run from a shell on the recording host, not by pasting into a second machine. The copied line is read from the clipboard and its token is passed to the locally built `devbox join` (name `studio-mac`), then `devbox start` runs. The installer half of the copied line (a download of the release installer) is skipped on purpose.
- The recording harness runs boxes under temporary home folders. Paths such as `/var/tmp/devbox-media-run/home0/projects/myapp` are shown as `~/projects/myapp` (a text substitution done in the page at capture time). The Add a box flow is shown against the "This machine only" address (`http://127.0.0.1:19888`).
- The renderer was **WebGL2**. This recording box (dev3) has no GPU, so headless Chrome has no WebGPU adapter. The dashboard tries WebGPU first, then WebGL2, then a 2D canvas, and the WebGL2 badge is visible on the Live page. Real WebGPU captures of the same look are [dashboard-cyber-live-1920.png](../images/dashboard-cyber-live-1920.png) and [dashboard-cyber-live-390.png](../images/dashboard-cyber-live-390.png).
- Frames are captured by Playwright video at 25 fps and reduced to 7 to 8 fps with a limited palette to keep each file near 2 MB, so motion is choppier than the live page.
- The "Pending" to "Syncing" step in `new-share.gif` is the real state: it is shown while `laptop` uploads, then the dashboard flips to "ready". The `devignore` files are untouched.
- Captions and the phone bezel are added in post; the dashboard frames are untouched.

### Tailscale recordings (v2.6.2, 2026-12-05)

| File | Shows |
|---|---|
| `tailscale-add-a-box.gif` / `.mp4` | Split screen: copy the one-time line on the phone, paste it on another machine, it installs, joins over Tailscale, starts its background service and syncs |
| `tailscale-live-phone.gif` | Live page on a phone: real transfers between 6 boxes |
| `tailscale-live-desktop-1440.mp4` | The same at 1440×940 |
| `tailscale-stats.gif` / `.mp4` / `.tape` | Measured hub and client resource use, hub health over the tailnet, binary sizes |
| `../images/tailscale-resource-card.png` | Measured resource use (raw samples and method: `tailscale-resource-samples.json`) |

Honest notes:
- Real hub: devbox-hub v2.6.2 on an AWS t4g.small (2 vCPU Graviton2, 1.8 GiB) with embedded Tailscale (`serve --tailscale`). Every box runs the v2.6.2 release binaries (SHA256SUMS checked). No `?demo=1`.
- Boxes: `dev1`, `dev2`, `dev3` (home LAN Linux PCs), `mac` (Apple Silicon Mac Studio), `container` (Ubuntu 24.04 Docker container, host networking) and `dev4` (the box added in the hero). Each ran under a temporary home folder or account that was removed afterwards.
- Hero: the "different machine" is a brand-new user account on a Linux PC with a real systemd user session (ssh login, linger on), so the copied line's `devbox service install` works and sync starts with no extra command. The installer half really runs (the `latest` release, v2.6.2).
- The terminal runs a small recording shim that shows a normal prompt and reads the pasted line with echo off, because it holds a one-time token. It prints "pasted the copied line (hidden…)" and runs the line exactly as pasted. The `device:` ID line is masked in post.
- The copied line comes from the dashboard's own Copy button. It is read from the browser clipboard, pasted into the terminal with tmux, and Enter is pressed.
- The setup clicks before the Copy step play at 5× speed, as the caption says. From Copy onward everything is real time. Measured on the new machine's clock: Enter to "joined" 0.43 s; Enter to the first synced file 1.59 s. The installer download comes from a fast server.
- Capture overlays: the phone tap marker, the "hub · AWS" label pointing at the centre node (the page does not label it), the desktop opening band, captions and the phone bezel. The dashboard frames are otherwise untouched.
- Text substitutions at capture time: the tailnet name in the hub address is shown as `tailnet` (page text and terminal output), and temporary home paths as `~`. The join command is masked until copied, and any element showing it is blurred.
- Traffic is real: one box at a time writes one random-byte file (96 to 795 KiB) about every 3 s, which uploads once and downloads to every other box. Several boxes writing to one share at the same moment produced "too many conflict retries" in an earlier test.
- Renderer: WebGL2. The recording box has no GPU, so headless Chrome has no WebGPU adapter.
- Resource numbers: `tailscale-resource-samples.json` holds the method and raw samples (2 s interval; CPU = process CPU time / wall time, percent of one core; hub sampled through AWS SSM). The hub had been restarted for the v2.6.2 deploy shortly before these windows. The first v2.6.1 run is kept under `history`.
- In `tailscale-stats`, the health check and the `ps` line are live; `ps` is a single snapshot. `measured` prints the saved samples.
- OCR: all 2,698 final frames checked for the tailnet name, `set -e`, `devbox join`, token-like strings and the hero box's device ID; nothing matched.
