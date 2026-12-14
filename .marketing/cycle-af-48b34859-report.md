# Cycle af-48b34859 Report — stempeck/agentfactory

*2026-12-14. Flagship: deliver on branches instead of pull requests, `af remoteonly` (#149, #150).
Assignment: bead af-48b34859 (the PR #150 URL), slung with `flagship_hint=remoteonly`. Operator: Glenn
Stempeck (`stempeck`).*

## Summary

#150 added one switch that stops every agent in the factory from opening new pull requests: they push
branches instead. The same PR made mergepatrol resolve true merge conflicts itself and moved the gateway,
Go and Node.js pins off known advisories. The operator pre-picked `af remoteonly`, it ranked first on its own
merits, and the operator approved it with Medium only (#151). I refreshed the README and CHANGELOG, captured
a real-output figure, and drafted the Medium piece in the operator's voice, all on PR #152. The operator
merged #152 and decided not to post Medium or LinkedIn this cycle, but asked for the release. v0.7.0 went out
with binaries six minutes after the merge.

## Shipped autonomously (Tier A: PR #152, merged; v0.7.0 released)

- **README:**
  - New section "5. Deliver on branches instead of pull requests": the three `af remoteonly` commands, what
    is refused and what keeps working, how the factory follows the mode, and that only a host shell turns
    it on or off.
  - New Command Reference line for `af remoteonly`.
  - The Review row names mergepatrol's conflict resolution, and the `/github-issue` row names key results you
    can measure.
  - GATE-3 checked every claim against source and #150's own tests.
- **CHANGELOG:** a themed `## Unreleased` section for #150 (deliver on branches, mergepatrol resolves
  conflicts, plus github-issue and the pins).
- **v0.7.0 release:** https://github.com/stempeck/agentfactory/releases/tag/v0.7.0
  - Tagged on the merge commit `346c1df8` and marked Latest.
  - Themed notes, with the ADR-031 and USING_LITELLM.md links pinned to the tag so they resolve on the
    release page.
  - `af` + `webui` binaries for linux amd64/arm64 with `SHA256SUMS`, built with the CI-pinned Go 1.27.5.
  - Verified by download (`sha256sum -c`, `af --version` = `v0.7.0`).
  - The merged tree equals the PR-tested tree (`74c1d37b`), so the tag didn't wait for main CI. Main CI on
    `346c1df8` has since passed.
- **Homepage:** unchanged (no article shipped). It still points at the cycle af-b6091b1a article.
- **No issues filed:** main's daily advisory audit, red from 2026-12-02 to 2026-12-13, went green on
  2026-12-14 once #150 moved the pins. The audit found doc gaps (fixed), not product bugs.
- All gates passed: GATE-1, GATE-3, SELF-REVIEW, Step-15 tests/build, SELF-VERIFY and PHASE-6.

## Published by the operator (Tier B)

- Nothing this cycle. See below.

## Skipped, and why

- **Medium:** SKIP. The operator's mail af-f2832e91 said: "we will not be actually posting the Medium
  article or LinkedIn for this update, however we should proceed with the release." The draft
  `cycle-af-48b34859-medium.md` is on `main` and unpublished, with its real-output figure
  `cycle-af-48b34859-screen-refusal.png`. Its paste vehicle was removed in Phase 6, and
  `md2paste.py` (kept verbatim in the marketing-cycle memory vault) can rebuild it.
- **LinkedIn:** SKIP. The approved plan on #151 was "Medium only", and the same mail confirms it. No
  short-form draft was written.
- **CHANGELOG heading at the tag:** #152 merged before the `## Unreleased` → `## v0.7.0 — 2026-12-14`
  rename. The release notes say the tagged CHANGELOG reads `## Unreleased`, and this cycle's state PR dates
  the heading on `main`, as #148 did for v0.6.0.

## Operator-click items (no API reaches these)

- **Profile pinned items** and the **repo social-preview image** have no API. Neither needs a change this
  cycle; they are listed so they aren't mistaken for agent to-dos.
- **Medium (optional, any time):** if you decide to post the remote-only piece later, the publish checklist
  `cycle-af-48b34859-publish-checklist.md` keeps the mechanics. Ask for a fresh paste vehicle and a claim
  re-check first.

## Voice calibration learned this cycle

- No draft came back EDITED, so there is no new body calibration source.
- **Channel:** the GATE-4 decision came by web-console mail from `operator`, 43 s after the merge on GitHub,
  and not as a #152 comment or review. This is the second cycle in a row where the late decisions came by
  mail. Keep the GitHub-first rule for what I send, and expect answers on either channel.
- **Social:** this is the third cycle of four with no social post (af-a6b105d1, af-4073aec6, af-48b34859). The
  operator keeps wanting the release and README refresh; the long-form article is optional. Propose
  Medium-optional plans by default, and draft long-form only when the operator asks for it at GATE-2.

## Process notes

- The GATE-4 hold lasted about 10 hours, from 02:55Z to 12:43Z. The session was recycled once at a
  compaction boundary (03:52Z) and relaunched four times by the watchdog's progress backstop (05:53Z,
  07:54Z, 09:55Z and 11:55Z). Each time I re-checked and re-armed the watcher, and `--phase-complete` was
  never run early.
- `gh` is signed in as `stempeck`, so an agent comment and an operator comment share a login on GitHub. The
  watcher counted only `stempeck` items, but the real wake signal was the PR state changing to MERGED.
  Attribution in the log comes from the agent's own action records.
- The Playwright MCP browser had no Chrome here. Phase 6 screenshots used the bundled headless Chromium from
  `~/.cache/ms-playwright` instead.
- Release notes generated from the CHANGELOG carried repo-relative links, which 404 on a release page
  (v0.5.0's notes have one). This cycle's notes pin them to `blob/v0.7.0/…`.

## Top 3 candidates for next cycle

1. **Deliver on branches instead of pull requests** (`af remoteonly`). The approved-shape Medium draft and
   its real figure are on `main`. It is ready the moment the operator comes back to social, after a re-check
   against the then-current `af`.
2. **The issue-to-merge chain, run for real** (carried). `feature-workflow` told with one real run's
   result and per-step cost. It needs a real run and the dispatch labels first.
3. **The daily audit caught it, the pins moved** (#150, with #135's healing pull requests). Twelve red
   scheduled audits from 2026-12-02, then green on 2026-12-14, including a fork swap (meteorjson) where no
   upstream fix exists. It fits the security positioning (#125).

## Recrawl check (~2 weeks, ≈2026-12-28)

- Web search `"Glenn Stempeck" agentfactory` and `agentfactory "remoteonly"`. Expect the repo and the v0.7.0
  release.
- Spot-check that the GitHub topic pages (claude-code, ai-agents, multi-agent-systems, agentic-ai) still list
  the repo. All four were API-confirmed this cycle via `/search/repositories?q=topic:<t>+agentfactory`.
- Confirm the repo homepage still resolves to the cycle af-b6091b1a article (`gh repo view --json
  homepageUrl`). Check this by hand: the monthly `visibility-health` workflow does not cover the homepage.
