Status: running

# Light-theme run

Start: 2026-12-04. No user time floor or cap. Calibration offset: 0.
Subject and fixed criteria: rubric.md. Best: none yet.

## User feedback inbox
- "lets make a light mode white background with a 3d webgpu background that is faint but definatly eye catching theme. Buttons should all be styled use picaso to do the design then run a design jury on the site e2e for readability wow factor icons effects etc"

## Decisions
- Picaso builds directly on the current integrated v2.4.6 source; preserve the native Go-embedded HTML architecture.
- White/light is the default throughout, including the map, onboarding and recovery surfaces. Blue/cyan identity, no pink accent.
- Real WebGPU plus deliberate WebGL2/Canvas fallback; separate ambient decoration from measured transfer animation.
- Fresh independent jury after the working build; fix real findings and repeat. No builder self-scoring.
- Preserve a matching-pair rollback for the existing own-machine deployment. No new infrastructure spending.

## Evidence
Pending implementation and harness.
- Shared preview exposes navigator.gpu but both high-performance and low-power requestAdapter checks returned null (2026-12-04); reported missing adapter to T3. Use shared preview for UI/fallback and authorized hueb Chrome/Apple Metal for actual WebGPU and temporal capture. Capture script source moves through git.
- Older iPhone WebKit install/check was stopped at its background timeout. Its processes are gone and /tmp/devbox-iphone was removed from hueb; no Safari/WebKit verification is claimed. The new hardware check uses an isolated Chrome/Metal runner and does not depend on that installer.
