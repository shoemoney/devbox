Status: done

# Cook ledger: managed shares (create shares, choose which box gets which)

- **Started:** 2026-12-03 21:41 CST
- **Cap:** 3 review rounds or Friday 2026-12-04 14:00 CST, whichever first (public demo).
- **Criteria:** C1–C6 in `rubric.md`.
- **Reviewers:** fresh Kimi + fresh OpenRouter jury per round (Codex out of quota until 2026-12-10; substituted); Opus code/security review of each round's fixes.
- **Calibration offset:** none yet.
- **Best so far:** none yet.

## Decisions
- Builders before round 1: Codex task `feat/managed-shares` (hub assignments, client reconcile, dashboard API) and Picaso (Shares page + round-2 dashboard fixes) on `release/v2.4.0`.
- Round 1 starts when both have landed on `release/v2.4.0`; harness runs on that commit.
- Run folder lives in the main checkout (`docs/notes/cook/managed-shares/`), committed at the end.

## User feedback inbox
- "create shares, select which client gets what shares etc all should be able to be done through the gui" (2026-12-03) — open.
- "setup clients just copy pasting (similar to docker swarm to the masters) and then manage it through the gui" (2026-12-03) — open.

## Rounds
### Round 0 — backend baseline (2026-12-04 07:11 CST, commit 3ece2e1)
- harness (measured): share from laptop:~/projects/myapp; desktop rw got files in 0.08 s, build-box ro in 0.09 s; `.devignore`d build/ not synced; edit on desktop reached laptop in 0.43 s; read-only edit on build-box did not reach laptop; removing desktop kept its files.
- Earlier "403 not permitted to write" was a harness bug (IDs mapped by connect order); fixed by mapping names.
- Gap found and fixed (ecd05d4): a join-only pasted line installed no service, so GUI-assigned shares never arrived; `service install` refused zero mounts. Now every pasted line installs the service.

### Round 1 — commit 72f0e03 (2026-12-04 ~07:15 CST)
- harness (measured): B 0.17 s, C 0.19 s; edit B→A 0.43 s; ro enforced; removal keeps files. Picaso Shares UI landed (screens under /var/tmp/picaso-harness/shots).
- Opus code/security review: 9 findings (`round-1/opus-code-review.md`). Blockers: reassign can wipe a share on every box (reproduced); assignment does not restrict access per box (reproduced); legacy-share assignment demotes other boxes (reproduced).
- Kimi design review: running on dev1 via SSH tunnel (dev3 has no Kimi config).
- Fix lanes (Sonnet, Codex out of quota): fix/shares-daemon (#1,4,5,6c,8c,9c), fix/shares-hub (#2,3,6h,7,8h,9h).
- Kimi design review (blind, real Chrome at 390×844 and 1920×1080): C1 0, C2 0, C3 0, C4 null, C5 0, C6 0. Root cause: a doubled comma in index.html (from the final Picaso commit, after its screenshots) stopped the whole inline script, so the page stuck on "connecting". Fixed in f59edec with a node parse test (fails on the old page). Scores are not representative of the design; round 2 rescoring is needed.
- Fixes merged: fix/shares-daemon fb5c2f8 (d2c01fa) and fix/shares-hub 9085e28 (cce23f3). Full `go test -race ./...` green after each merge.
- Harness on cce23f3 (measured): B 0.16 s, C 0.18 s, edit B→A 0.43 s, ro enforced, removal keeps files, **remove → wipe B's folder → reassign: A keeps every file** (new regression step for finding 1).
- Next: Picaso round 2b (copy for adopted/refused paths/enroll-assign) → Opus re-review of 72f0e03..cce23f3 (running) → Kimi round 2.

### Round 2 — commit 180b97b (Picaso 2b UI) + cce23f3 fixes (2026-12-04 ~07:45 CST)
- Harness (measured): B 0.17 s, C 0.19 s; remove → wipe → reassign keeps A's files.
- Opus re-review (`round-2/opus-re-review.md`): original #4, #5, #7, #8, #9 fixed; #1, #2, #3, #6 partly. New: CRITICAL manifest-hash laundering lets an unassigned box read a protected share (reproduced); HIGH restart clears managed bases (offline edits become conflict copies, reproduced); HIGH parent-folder source (/home) exposes ~/.ssh; guard false positives on moves.
- Fix lanes resumed (Sonnet). Kimi round 2 design review running against 180b97b.
- Docs: `docs/demo.md` (1·2·3 + filming script) on docs/demo-123.
- Round 2 fixes merged: fix/shares-daemon f689d86, fix/shares-hub 1e4ac14 → release 6000ffe (full `go test -race ./...` green; one daemon test updated to send `allow_outside`).
- Harness on 6000ffe (measured): B 0.17 s, C 0.19 s, B→A 0.43 s, ro enforced, removal keeps files, wipe+reassign keeps A's files.
- Running: Opus re-review of 180b97b..6000ffe; Picaso 2c copy (allow_outside retry, join-assignment error, adopted wording); Kimi round 2 still driving the UI.
- Kimi round 2 (blind, real Chrome) ran ~20 min before its harness hub was killed by another agent's cleanup; no scores. Real findings from its notes: rw→ro switch refused (UI sent resolved absolute path; fixed hub-side 4ef7af2 with regression test, also keeps publish_from), error result still titled "on its way" with same-path retry recommended, Give picker preselects first box alphabetically, 0-files stat lag. Sent to Picaso round 3.
- Opus round-3 re-review (180b97b..6000ffe): all round-2 findings fixed or mostly fixed; one blocker introduced (pulled shared content locks a box out of pushing). Fixed 0f01af3 with regression test (fails before, passes after); also index retries failed loads, hub refuses /home, /Users, C:\Users, ~/Library, ~/bin sources. Residual low: chunks only in old snapshots readable by hash; ≤50-file shares unguarded against mass delete; blob_uploaders never pruned.
- Harness on 0f01af3 (measured): B 0.16 s, C 0.17 s, B→A 0.43 s, ro enforced, removal keeps files, wipe+reassign keeps A's files.
- AWS demo hub redeployed via SSM to v2.4.0-rc1-0f01af3 with --dashboard-tailscale --dashboard-admin-user; tailnet health `ok v2.4.0-rc1-0f01af3`. Tailnet HTTPS certs not enabled → dashboard on tailnet HTTP :8099 (clipboard/WebGPU limited) — needs Jeremy's admin-console toggle.
- Gap found (user ask "etc. all through the GUI"): no way to delete a share. Added `DELETE /api/shares/{name}` with typed confirm, tombstone, boxes keep files (feat/delete-share 5e39017, tests incl. daemon keep-files); refcount decrement mirrors AddSnapshot per snapshot/distinct chunk and GC rechecks live snapshots. Merged; full race suite green. UI queued to Picaso after the docs/GIF job.
- Round 3: Kimi blind review running on 59a4643 (ports 18688/18699); Picaso recording README GIFs.

### Round 3 — commit 59a4643 (2026-12-04 08:13–08:50 CST)
- Kimi (fresh, blind, real Chrome 390×844 + 1920×1080, drove every flow itself): **C1 10 · C2 9 · C3 6 · C4 10 · C5 8 · C6 10** (`round-3/kimi/scores.json`, 80+ screenshots). High: Boxes page showed build-box holding a share it never had (false membership). Med: box cards lack path/state; laptop chip off-screen at 390; projector wrapping on #/setup. Low: source picker recommends an arbitrary box; stale "Nothing is ticked" text.
- Meanwhile shipped: delete-share (API + UI), README/docs with six real GIFs, v2.4.0 released (devbox-dist v2.4.0 + latest) and deployed to the AWS hub (`ok v2.4.0`, HTTPS dashboard live).
- Real cloud 1·2·3 (two fresh Ubuntu containers pasting the dashboard's line against the AWS hub): install+join 0.4 s each on v2.4.0, both live on the dashboard; share failed: daemon refused `/root/projects/myapp` as a system dir (root's home). Fixed 3df4fb9 with a test that fails before/passes after → v2.4.1.
- Cap reached (3 rounds). Round-3 findings go to Picaso as the final fix pass, verified by me on the rendered page and by the cloud E2E, not re-scored.

## Final (2026-12-04 ~08:52 CST)
- Picaso final pass f0325c9 (box cards show only the box's own shares with path/state, no preselected source, live pick line, wrapping chips, projector-friendly Boxes page); checked on rendered screenshots at 390 and 1920.
- **v2.4.1 released** (devbox-dist v2.4.1 + latest) and deployed to the AWS hub (`ok v2.4.1`, HTTPS dashboard).
- **Real cloud 1·2·3 on v2.4.1** (`e2e-cloud/transcript.txt`): two fresh Ubuntu containers each pasted the dashboard's line: install + join 0.4 s, version v2.4.1; New share from box A `~/projects/myapp`, Give to B: files on B in 0.9 s, `build/` ignored, edit on B back on A in 1.1 s; remove and delete-share clean up with files kept.
- Best scores (Kimi round 3, blind): C1 10 · C2 9 · C3 6 · C4 10 · C5 8 · C6 10; all round-3 findings fixed afterwards (not re-scored: cap reached).
- Residual (low, from Opus round 3): chunks only in old snapshots readable by hash; mass-delete guard only above 50 files/50%; blob_uploaders never pruned; revoked test boxes count on the demo hub.

## Verification after the cap (2026-12-04 ~09:30 CST)
- **Re-score** of the final build 0ce585e by a fresh blind Kimi (real Chrome, 390×844 + 1920×1080, drove every flow incl. delete share): **C1 10 · C2 9 · C3 10 · C4 10 · C5 9 · C6 10** (`round-4/kimi-scores.json`). Low leftovers: folder picker suggests only known roots, not the box's real subfolders (needs a box-side folder listing; future); a very long invalid share name wraps through the Recommended badge on the Create button. XSS attempt in a name rendered as text and was rejected.
- **WebGPU on real hardware:** Chrome on hueb (Apple Metal-3 adapter) loaded the AWS hub's HTTPS dashboard at phone size: secure context, clipboard available, renderer WebGPU (`final-check/hueb-webgpu-phone.png`).
- **GUI rehearsal of docs/demo.md** on the AWS hub (v2.4.1, real Chrome at 390×844 via Playwright, two fresh Ubuntu containers as "laptop" and "desktop"): ＋ Add a box → Tailnet (recommended) → Linux → Make my one-time command → pasted on laptop: joined in 0.4 s, page showed "laptop is syncing"; Add another box → desktop joined; Shares → ＋ New share → typed `lap` → laptop → `~/projects/myapp` → Create myapp → "myapp is ready" → Give it to other boxes (desktop pre-ticked as the only other box) → files on desktop by the first check, `build/` ignored, desktop edit on laptop in 0.9 s; live per-box bytes on the Boxes page; Delete share via Details with typed confirm → gone, both boxes kept files. Found: revoked test boxes cluttered the Boxes page → folded behind one row (f23d5bb), shipped as **v2.4.2** and deployed (`ok v2.4.2`, 15 GB free). Spent one-time keys scrubbed from browser snapshots.
- Cloud E2E regression on v2.4.2: join 0.4 s, files 0.9 s, edit back 1.1 s, share delete clean.
- **Codex design review** (gpt-6.1-sol, fresh, real Chrome, after the quota reset): first pass C1 8 · C2 9 · C3 9 · C4 10 · C5 7 · C6 8 · C7 8 (retired-marker reuse failed; Present mode trapped phones). Fixed by a Codex backend lane (0cfd4e8, fail-before/pass-after test) and Picaso (b655a0a). **Re-grade: C1 10 · C2 8 · C3 10 · C4 10 · C5 9 · C6 8 · C7 9**; its four remaining findings (loopback address guard, Change folder recovery, wrapping titles, short feed errors) fixed in 8380757. Scores in `codex-review-scores.json`, `codex-regrade-scores.json`.
- **v2.4.3 released and deployed** (`ok v2.4.3`, 14 GB free). Cloud E2E on v2.4.3: join 0.4 s, files 0.9 s, edit back 0.6 s, share delete clean; stage left with no shares and no active boxes.
- **Codex final re-score on v2.4.3**: C1 10 · C2 9 · C3 10 · C4 10 · C5 7 · C6 9 · C7 9 (`codex-final-scores.json`). Stage blocker: the phone map clipped laptop/desktop. Fixed by Picaso dc2dde3 (safe frame with reserved overlay bands, re-layout on resize) plus the toast, recommended-copy, loopback-reachable, idle-summary and admin-tag items.
- **v2.4.4 released and deployed** (`ok v2.4.4`). Cloud E2E: join 0.4 s, files 0.9 s, edit back 1.1 s, share delete clean. **Real WebGPU** (hueb, Apple Metal) on the live hub at 390×844 and 1920×1080: renderer WebGPU, every node inside the frame with 6 boxes and 6 shares (`final-check/hueb-webgpu-v244-*.png`).
- **Filmed**: `docs/media/demo-123-cloud.mp4`, 96 s, phone size, real run against the cloud hub (two fresh machines paste the line, share made and given in the GUI, files land, edit flows back); join key blurred in every frame (checked frame sheets). Linked from `docs/demo.md`.
- **Codex re-score on v2.4.4** (fresh, real Chrome): **C1 10 · C2 10 · C3 9 · C4 9 · C5 8 · C6 9 · C7 8 = 63/70**; every map node inside the frame at 390, 820 and 1920. Remaining polish (not blocking the demo): phone map footer clips some labels; one stale relative time on a box card; delete confirm focuses the textbox instead of "Keep the share"; idle screen has no recommended next action; admin events crowd "Latest files" on the projector.

- **v2.4.5**: all five polish items from the 63/70 re-score fixed (4d9326a: unclipped map labels, ticking box times, safe focus on delete, idle next-step button, transfers before admin events); released, deployed (`ok v2.4.5`), cloud E2E green (join 0.4 s, files 0.9 s, edit back 1.1 s); stage clean.

Status: done
