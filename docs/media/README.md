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
