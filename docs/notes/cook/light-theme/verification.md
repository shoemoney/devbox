# White dashboard release verification

Released 2026-12-04 as v2.5.0 and moving latest. Immutable source/tag:
3e0b10a07be1466037fc9b1bd41903444c82f039. Subsequent main commits retain test
and review evidence. Served UI SHA256:
c0c43f8488568822f5ede65d6408881bd31dc7b0788d258dc615fce6166aedf3.

- Picaso delivered the white theme, dimensional contour background, styled controls
  and local SVG icons. Existing embed architecture remains self-contained.
- Fresh Codex reviews: 8.4,9.71,9.57. Fresh independent Sonnet: 9.0, with no major or
  blocker. These subjective scores apply to the reviewed candidate. The last
  minor caption issue was fixed and browser-verified at 390/820/1920, not re-scored.
- Existing dashboard tests: 56 passed. Full vet/race passed after backend changes;
  all 18 final release target builds/checksums pass after the final CSS correction.
- Real three-client production-build recordings pass desktop/phone Apple Metal
  WebGPU, reduced motion and explicit Canvas gates. Both render layers have
  external backend provenance. All 11 injected flash/freeze/legitimate-transition
  self-tests pass. Background-only captures independently show atmosphere motion.
- Independent 820px route-only hardware recording passes with no detected transient
  flashes. The shared-preview recorder's two dark-band frames remain unattributed;
  they were not reproduced in this independent capture. Rejected wrong-ROI metrics
  are retained, with corrected measured source-pixel ROI and unchanged thresholds.
- Both public distribution releases have 21 assets. Matching checksum-verified
  ARM64 binaries deployed through existing rollback; exact dashboard body required
  for readiness. Health returns ok v2.5.0. Previous pair retained at
  /opt/devbox/releases/deploy-sox3FlAa.
- Two fresh Ubuntu containers used the exact generated enrollment command and
  installed v2.5.0. First file 0.9s; reverse edit 1.1s. build/ stayed ignored; removal
  and share deletion preserved source/recipient files. Both test boxes revoked,
  test share deleted, containers removed. Existing Shared share preserved.
- Real deployed phone page shows useful empty-state choices and no horizontal
  overflow. Populated deployed graphics recordings use explicit demo=1, distinct
  from actual enrollment/sync E2E and the real-client production graphics runs.
- Owned Mac tools/source/bundles/captures/logs, reverse-forward children and local
  test data are removed. Test ports checked clear. No model servers, launch agents
  or user Chrome sessions were stopped or changed. Own preview tabs closed.

Deployed temporal results: see deployed-proof/summary.json. Hardware limits:
Chrome/Apple Metal with phone viewport; no Safari/WebKit or physical-iPhone claim.
Temporal checks sample composited frames and cannot prove absence of every
subframe glitch; backend claims come from manifests, not pixels alone.

Evidence: caption-proof/, production-proof-caption/, production-route-proof/,
deployed-proof/, deployment/, and independent jury JSON/screenshots in this folder.

Next: open the live dashboard (recommended), inspect release/evidence, or stop here.
