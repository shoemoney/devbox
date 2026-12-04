# Light dashboard design jury

Subject: the complete devbox dashboard as a light interface with a white background, a faint but eye-catching 3D WebGPU background, consistent styled buttons and clear meaningful icons.

Score each criterion 0–10 with a specific observed reason. Unassessed is null. A 10 is the full behavior described below; a 5 is usable but misses half of that behavior.

| Criterion | 10 | 5 |
|---|---|---|
| Readability | Dark crisp text on white/light surfaces, clear hierarchy at phone and projector widths, readable small metadata, strong text/focus contrast, background never competes. | Some text washed out, small or lost on effects. |
| Visual impact | An unmistakable, beautifully composed 3D signature with subtle depth and animation on white; coherent across routes without dominating the content. | A generic flat recolor or distracting spectacle. |
| Buttons and controls | Every button, tab, chip, action, input and icon control has a coherent light treatment, visible hover/pressed/disabled/focus states, comfortable targets and understandable intent. | Several raw or mismatched controls, unclear actions. |
| Icons and hierarchy | Consistent meaningful icons plus readable labels where needed; status and transfer direction distinguishable beyond color; restrained, coherent surface hierarchy. | Decorative/unexplained glyphs or inconsistent status/icon meaning. |
| Responsive usability | No important clipping, overlap or horizontal overflow at 390×844, 820×1180 and 1920×1080; drawers/sheets/menus usable by touch and keyboard. | Works at only one size or important controls crowd/clip. |
| End-to-end clarity | Live, Boxes, Shares, Log, create/give/read-only/remove/delete/recovery and enrollment flows work with clear feedback, safe defaults, recommended next actions and exits. | Happy paths work but recovery or next actions need guessing. |
| Motion and quality | Actual WebGPU animation advances without blank frames/flashes; subtle purposeful transitions; reduced-motion and fallback deliberate; no broken routes or console errors. | Still screenshots look good but animation, fallback or interactions unverified/problematic. |

Hard limits: no pink primary accent; white/light presentation on every route, sheet, drawer and map; preserve sync, data safety, admin access, CSRF and Host checks; no new polling or fabricated live metrics; no external runtime CDN dependency. Reduced-motion must remain usable. Never write join tokens into captures or reports.

Evidence on every round: built live local hub with real clients, browser-driven routes/flows at all three widths, empty/error/wait/confirmation states, full viewport screenshots, at least one motion clip/contact sheet, actual backend identity, reduced-motion and fallback checks, existing dashboard tests, saved temporal flicker regression including injected-flash rejection. Production-build and deployed temporal checks before completion.
