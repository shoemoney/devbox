# Mobile real-share E2E, 2026-12-04

Fixture: http://127.0.0.1:18599, /var/tmp/cook-shares.Mzo6, production v2.5.1 at 025250d. Owned preview tab a, CSS viewports 390x844 and 320x844 (browser is not a physical phone).

Tested through actual UI:
- Created mobile-review from laptop ~/projects/mobile-review. Automatic Pending→Syncing and ready copy appeared.
- Gave to desktop with default folder; actual README arrived containing `Mobile real sync proof`.
- Changed desktop to Read only; UI pressed state and persistent assignment showed read only/Syncing. No explicit read-only publication-attempt test.
- Gave to build-box default folder; then Remove→Keep it preserved assignment; reopened Remove→Stop syncing removed it, with files retained.
- Gave build-box /etc/mobile-review: refused with friendly allowed-sync-location explanation and explicit default-folder recovery. No raw JSON or developer-only detail in displayed error. Selected recommended default-folder recovery and saw Syncing; actual README existed.
- Removed build-box again, opened Give sheet to inspect sole recommended row, then Cancel returned to detail.
- Delete→Keep the share canceled. Reopened Delete, verified destructive button disabled until typed mobile-review, then confirmed deletion.
- Final API GET /api/shares contains only original myapp (three assignments still syncing, original rw/rw/ro). Original myapp was untouched.
- Final README sha256 matches on source, desktop, build-box: 40c4e388471db5f1841a81a0e5c837417b7302ff4054da2109561a6b7ef7f489. All files retained after removal/deletion.

Found one material UI bug: at320 the sole recommended build-box checkbox row had name truncated and Recommended badge overlapped by connected pill (17px vertical intersection). Reported immediately to parent. Screenshot02 captures original. Parent supplied CSS grid fix, injected only into this tab: full name/recommendation/status then fit without overlap at320 and390; name/recommendation to status has8px gap. Screenshots04/05 capture injected candidate, not rebuilt production artifact. Parent owns source fix and required rebuilt check.

Observed dialog controls reachable through scrolling; important action controls >=48px tall, fields56px, close52x52; no horizontal overflow (document width exactly320/390). No other material overlap observed in exercised sheets. Browser automation occasionally had stale refs after SSE rerenders; refreshed refs resolved these. No claim of physical touch/OS keyboard verification, Safari/native browser compatibility, onboarding, enrollment, service install, or exhaustive accessibility coverage. No source edits. Fixture left running; own share cleaned; own preview tab closed.

verified
