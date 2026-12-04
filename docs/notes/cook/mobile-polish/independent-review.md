# Mobile review — empty-state/GitHub-star fix

Reviewed the running local hub at http://127.0.0.1:18399 on 2026-12-04 using own T3 tab. No blocking or material regressions found in the requested scope. Product files unchanged.

- Empty Live at 320, 390, 430 and 820 CSS px: page scrollWidth equals viewport width. Header Live badge, 48×48 GitHub star and help controls do not overlap. Empty onboarding heading, Add a box/Recommended and Show me how fit; hero footer renderer control stays separate.
- Star is next to Live, links to https://github.com/shoemoney/devbox, uses target=_blank and rel=noopener noreferrer, and has a descriptive accessible label. Keyboard Tab reaches it with visible solid blue 3px focus outline. External navigation was not activated.
- Live, Boxes, Shares and Log inspected at 320/390/430/820; no horizontal page overflow. Empty routes offer recommended actions and exits.
- Onboarding address/system at 390 and system layout at all four widths: modal stays within viewport with vertical scrolling on narrow screens. Entered a non-loopback test address, continued to system; heading receives focus. Back returns to address, preserves value and resets modal body scroll to top. Close cancels to #/setup and restores prior focus. No token generated, installation or service changes.
- Show me how menu opens and Escape closes; Add a new box tour opens on Boxes. Its 320px tip, Next/Recommended and Skip tour fit the viewport. Escape exits the tour.
- Minor existing cosmetic issue outside the changed controls: at 320px the hero transfer heading Downloading clips at the right edge (Uploading nearly consumes its column). The empty-state actions and star are unaffected; no blocker.

Limitations: CSS viewport emulation in preview Chromium, not physical mobile/Safari. Browser has no WebGPU adapter and successfully uses WebGL2. Latest parent source polish 94de9e8 was not in the running hub and is outside this original review.

verified
