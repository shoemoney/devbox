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
- The **join key is blurred** in `add-a-box.gif`; no token appears in any frame.
- The recording harness runs boxes under temporary home folders. Paths such as `/tmp/.../home2/devbox/myapp` are shown as `~/devbox/myapp` in the page captures (a text substitution done at capture time); the terminal GIF shows real output.
- The renderer was **WebGL2** (headless Chromium has no WebGPU adapter). The dashboard tries WebGPU first, then WebGL2, then a 2D canvas.
- The "Pending flips to Syncing in about 0.2 s" caption is a measurement: on loopback the transition is too fast to show a separate Pending frame.
- Captions and the phone frame are added in post; the dashboard frames are untouched.
