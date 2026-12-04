# Temporal recording check

Run `python3 motion_check.py --help`. Requires `ffmpeg`, `ffprobe`, Python `numpy`
and `Pillow`. Exit codes: 0 gate passes, 1 observed gate failure, 2 input/tool error.

Example (replace the sample coordinates with measured recording coordinates):

```sh
python3 docs/notes/cook/light-theme/motion_check.py capture.mp4 \
  --output /var/tmp/light-motion-desktop \
  --viewport 0,0,1280,800 \
  --stable-roi 20,12,220,60 \
  --animated-roi 950,320,200,200 \
  --animation-window 0.5:2.5 --self-test \
  --backend-note 'external harness reports WebGPU; see capture-ledger.json'
```

Record at least one stationary interval of 1–2 seconds with a visible renderer
patch. Keep pointer, text, scrolling and menus still during that interval; the
animated ROI must contain renderer content rather than UI updates. Coordinates
for ROIs are relative to the cropped viewport, in original recording pixels.
Use repeated `--animation-window` and `--stable-roi` arguments as needed. Default
stable region is the top 9% of the viewport; an explicit logo patch is better.
Also exercise scrolling in both directions, pointer movement and menus elsewhere
in the recording. Capture desktop/mobile, reduced motion and fallback separately.
For intentionally static reduced-motion footage, pass `--reduced-motion-static`;
that result makes no active-animation claim. An animated fallback should use the
ordinary active gate. Set `--max-width` to source width for subtle effects.

The tool decodes every video frame, keeps bounded frame buffers, compares
consecutive viewport/stable/animated pixels, and detects transient discontinuities
returning within 1–3 frames. A separate structure-loss check detects near-white or
black blank flashes even on a white theme. Sustained modal transitions are not
classified as transient flashes. `metrics.json` includes the source SHA-256,
coordinates, differences, detections and animation activity; `contact-sheet.jpg`
includes regular samples and suspect frames. Inspect both before accepting a pass.

`--self-test` uses a decoded real frame (downscaled to 256 px), injects 1/2/3-frame
white and black flashes, and asserts rejection. It also checks white structure
loss on a constructed light variant derived from that real frame, frozen
animation rejection, positive animation activity, and acceptance of explicit
reduced-motion static footage and sustained transitions. Mutations stay in memory.
This proves the implemented detector can fail; it does not prove complete capture
coverage. A same-color injection into a fully blank source cannot establish that
proof and is rejected as invalid input.

Pixels cannot identify WebGPU, WebGL, GPU acceleration or device loss; retain
external backend/engine observations in the capture ledger and `--backend-note`.
Longer blanks, slow fades, persistent corruption, flashes smaller than thresholds,
subframe glitches and variable-frame-rate timestamp gaps need additional review.
Compression can mimic weak pixel activity; scrolling can falsely prove animation
unless the ROI/window contract above is honored. Frame times use average FPS.
This is a screening gate, not a substitute for watching the complete recording.

Next steps: **1 (recommended)** inspect the JSON and contact sheet, **2** fix
flagged motion and recapture, or **3** exit without accepting this gate.
