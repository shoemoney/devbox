# Mobile polish v2.5.1 verification

Code/tag c1483c4; UI SHA256 c9f025b42c8a45ad5dece9ef60ab244dc96feddd7e754fa8ea045a5720ce9fcd.
Published versioned/latest with 21 assets each; matching ARM64 hub/client deployed with exact dashboard hash readiness. Health: ok v2.5.1. Previous pair retained for rollback.

Fixed the empty onboarding/footer overlap with natural layout and one action group. Added a 48px accessible GitHub star link beside Live. Narrow-phone transfer headings fit without reducing text size. Mobile share picker now stacks name/recommendation/status. Share-heading links have44px minimum targets; create recommendation only appears when valid; outside-folder recovery uses plain language without duplicate raw server/config text.

- Existing dashboard tests pass, including inline JS parse. All18 final target checksums pass.
- Independent mobile review covered all routes, keyboard focus, address/system/back/cancel and help at320/390/430/820; no token generated.
- Final built empty state:320/390/430/820/1280/1920 widths, no horizontal overflow, no onboarding/footer overlap, complete transfer headings and reachable star.
- Independent real three-client mobile share UI: create/give/read-only state, invalid path and default recovery, remove cancel/confirm, delete cancel/typed confirmation. Files retained with matching hashes. That review found a badge overlap; parent fixed it and verified the actual rebuilt picker at320/390 with non-overlapping rectangles and full box name.
- Deployed page repeated all six layout checks and correct GitHub destination. Exact served asset hash matches final source.
- Two fresh Ubuntu containers pasted generated commands, installedv2.5.1, received file in0.9s and synced reverse edit, respected ignores and retained files on removal/deletion. Test share/clients/containers cleaned. Existing Shared preserved; no active clients remain.
- Test listeners/fixtures stopped; own browser tabs closed. No hueb/model/service changes in this patch. Earlier v2.5.0 hardware WebGPU/reduced/Canvas temporal evidence applies to unchanged graphics code; this patch rechecks rendered fallback/layout and real workflows, not a new hardware timing claim.

No known bugs remain in the exercised scope. CSS viewport emulation is not a physical-device/Safari claim. Evidence is the adjacent geometry, screenshots, independent reports, rebuilt-picker proof, deployment result and cloud transcript.
