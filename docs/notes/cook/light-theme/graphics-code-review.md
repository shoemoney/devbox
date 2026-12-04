# Light-theme graphics code review

Reviewed 2026-12-04: `3f74423..8f23fc9`, limited to the new light-theme renderer changes in `internal/hub/dashboard/index.html`. The working source matches `8f23fc9` (SHA-256 `37e2206d373c89de3e18606a8399266dad5fc4503aeb5b07e255ef3a9925e12a`). No UI source edits, commits, delegation, design scoring or jury replacement.

## Finding: P2 — atmosphere never resumes when reduced motion is disabled live

Location: `internal/hub/dashboard/index.html:1983`, with the shared preference update at line 2181.

The atmosphere registers its `mqRM` change handler before the hero registers the handler that assigns `REDUCED=e.matches`. The atmosphere reads the previous shared value instead of the event's current value. When a loaded page changes from `reduce` to `no-preference`, its handler takes the reduced-motion branch, cancels any RAF and draws a still frame. The later hero handler sets `REDUCED=false` and kicks only the hero. Nothing schedules the atmosphere again. Terrain, floating boxes and pointer/scroll response stay frozen until a visibility round trip or reload. This affects all three atmosphere backends.

Reproduction:

1. Load the dashboard with the system/browser reduced-motion preference set to `reduce`, and wait for atmosphere initialization.
2. Change that preference to `no-preference` without navigating or hiding the page.
3. Inspect `window.__dbxAtmos`: `reduced` becomes `false`, but `running` remains `false`, and `frames` stops advancing. Hiding and showing the tab makes `running` become `true`.

Verification: ran `node /var/tmp/light-review-repro.cjs`. This scratch harness evaluates the actual atmosphere controller and actual later hero preference assignment in registration order, with DOM/RAF/backend stubs. Assertions passed with:

```json
{"test":"initial reduce -> no-preference","reduced":false,"running":false,"frames":2,"pendingRAF":0}
{"test":"hide/show workaround","running":true,"pendingRAF":1}
```

This establishes a controller/event-order defect; it does not claim a new hardware browser reproduction. Recommended repair after the source freeze: update the shared preference from the change event before either controller reacts, then explicitly stop or restart each controller using that current value. Verify both live transition directions as well as initial reduced-motion load.

## Capture evidence and review limits

Read the available `/var/tmp/devbox-light-hardware/*/manifest.json` and capture-check results. Desktop/phone WebGPU streams, Canvas stream and reduced-motion stream report no page errors; their stream checks pass. The reduced stream records atmosphere frames remaining at one throughout, which supports initial reduced-motion behavior but does not exercise the live preference transition above.

The earlier `desktop/check/metrics.json` fails with five transient-region detections. Its contact sheet shows scroll-associated displaced page/header captures. The subsequent `desktop-stream` compositor capture passes. Those earlier detections do not establish renderer flashes or a header regression; do not promote capture/scroll artifacts to product findings. No hardware frame-rate or adapter-identity conclusion is inferred from pixel checks or the empty serialized adapter info.

Inspected backend initialization and fallback, async loss callbacks, RAF scheduling, disposal paths, visibility/intersection pauses, pointer/scroll/resize handling, buffer allocation sites, and presentation/header changes. No additional specific material defect was established. The new GPU uniform buffer is allocated during backend creation, and its depth texture during resize; frame rendering does allocate small CPU arrays and command objects, but the source does not allocate a new GPU buffer each animation frame. No performance defect is claimed from allocation counts alone. This review does not exhaustively inject every hardware-loss timing or certify performance. Existing dashboard/full race/vet results were supplied by the parent and were not rerun here.

Next action: parent can retain this finding for the post-jury correction pass; the UI source remains frozen.

Outcome: controller reproduction assertions passed; source hash matched the requested revision — verified
