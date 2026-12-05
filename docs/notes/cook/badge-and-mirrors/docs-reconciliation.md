# GitHub / Forgejo documentation reconciliation

Read-only review of Forgejo main `a873cdb` and GitHub main `b455250`, common base `f513e1d`, on 2026-12-04. Reviewed the unique GitHub commit against its parent and the three final document versions, plus current source references and wiki release evidence. No tracked files, refs or commits changed.

## Recommended merge

1. **README.md:** use the Forgejo version as the base. Keep its new phone/dashboard hero and 1-2-3 guide; managed shares; nested `.devignore`; complete tailnet/host dashboard authorization table and fallback behavior; opt-in LAN sync; current screenshots; modern read-side ACL caveat. The GitHub version predates these features.
2. Selectively restore useful unique GitHub presentation: installer-options and platform tables; Tailscale security-layer table; MCP permission-tier table and state diagram; hub/client sync flow and sequence diagrams; upgrade-gate flow diagram. Keep current prose where the corresponding text is newer. A separate local terminal-recording block can sit beneath the existing tsnet walkthrough link, without replacing the dashboard hero. Core-concept mindmap/comparison table are optional visual polish, not required to preserve useful facts.
3. **docs/tsnet-walkthrough.md:** take GitHub version (the unique changes are presentation and useful tables/diagrams, not a new implementation). Preserve explicit disclosure that the recording is loopback, while the separately described real-tailnet run is unrecorded. In listener sharp edge, replace the dashboard sentence with: “The optional dashboard has a separate host listener; `--tailscale` alone does not publish it. Add `--dashboard --dashboard-tailscale` to serve it through the embedded node too; see the README for HTTPS prerequisites, fallback and administration rules.”
4. **CHANGELOG.md:** retain all Forgejo release entries. The GitHub unique addition is the four-line Unreleased docs-redesign entry. Add a fresh `## Unreleased` ahead of 2.5.2 with an accurate entry such as “Reconcile the tsnet walkthrough and reference diagrams/tables across the public source mirrors while retaining the current dashboard instructions.” Do not say the old README redesign shipped wholesale if selectively adopted.

## Stale claims to fix during reconciliation

- README lines 28-31: remove the “source-only reliability fixes / published v2.3.0” warning. CHANGELOG 2.4.0 Fixed explicitly includes push-conflict retries, atomic acceptance and literal installer paths. The current release is v2.5.2 per the retained changelog and deployment evidence. The matching obsolete installer warning at README around lines 208-218 should also be removed or made historical.
- `docs/reliability-fixes.md` title and opening warning still say unreleased/v2.3.0, so the README should not link it as current unreleased status. Best small companion fix: mark it historical verification of fixes included in v2.4.0; preserve dated test evidence below.
- GitHub 129-tests badge, TLDR claim and Proof in numbers row describe `f513e1d` only. Do not present them as current test results. Omit them unless retained explicitly as historical baseline; no new aggregate test count was run by this review.
- README build example `VERSION=v2.3.0` is stale. Use `VERSION=v2.5.2` if demonstrating this release or use a generic clearly marked example.
- README final roadmap currently still names read-side ACLs and peer chunk exchange as future work. Update to say remaining work includes embedded client networking, client-side encryption and extending read-side enforcement for legacy shares. Current managed shares enforce read ACLs and opt-in LAN exchange already exists; describe legacy-share limits precisely.
- GitHub README dashboard section is obsolete: do not replace current dashboard authorization/security docs with its four-row endpoint table. Likewise do not restore its claim that dashboard cannot be published through tsnet.
- Current dashboard enrollment paragraph says “Without a share, the command only installs and joins”, contradicting the managed-shares flow and CHANGELOG 2.4.0: enrollment installs the background service even without choosing a share. Replace with “Without a share, the command joins and starts the background service so dashboard assignments can arrive later.”

## Checks and limits

Verified current FastCDC constants at `internal/chunk/chunk.go` are 4/16/64 KiB; release script has six platform targets and three binaries; current MCP registration still has 12 tools in 5/4/3 tiers. These source-derived counts can safely appear in a reference table. No builds, tests, rendering checks, remote writes, merge or branch operations performed. Parent should include this work in its normal wiki record after final integration, since this worker was authorized only to write this scratch report.

Next action: parent performs an ancestry-preserving merge and resolves the three files using the above choices, then checks relative links and duplicate headings/anchors. verified
