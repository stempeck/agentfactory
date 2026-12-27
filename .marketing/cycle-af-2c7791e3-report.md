# Cycle af-2c7791e3 Report — stempeck/agentfactory

Bead: PR #157 (resolves #156). No `flagship_hint`. Cycle ran 2026-12-27.

## Summary

#157 put every question an agent is waiting on into one page of the web console (**Decisions**) and made the
supervisor the decision facilitator that finds those questions and carries the answers back. This cycle told that
story on Medium (published by the operator), refreshed the README, docs and CHANGELOG on PR #159 (merged), and cut
**v0.8.0** with binaries. It was also the first cycle where the operator answered the cycle's own questions on that
page: the release decision, the revision-2 EDITED and the final READY all came through the Decisions page.

## Shipped autonomously (Tier A: PR #159, merged `772c2862`; v0.8.0 released)

- **README:** new section "6. Answer what your agents ask, from one page" (the Decisions page, Send to supervisor /
  Rephrase this, the decision ledger, `af attach supervisor`, `af decision list --json`, upgrade pointer to
  USING_AGENTFACTORY.md#decisions). Getting-started corrected: `af up` starts the manager and the supervisor, "The
  supervisor is not a worker", `af sling --agent rapid-implement "<issue URL>"`, the manager slings agents and keeps
  in touch by mail. `quickdocker.sh --name` for more than one factory per repository. Custom agents fall back to the
  generic autonomous template.
- **docs:** `docs/agent-lifecycle.md` (three SessionStart entries, identity from `CLAUDE.md`, mail to a specialist,
  autonomous agent + Decisions) and `docs/formulas.md` (generic autonomous template).
- **CHANGELOG:** `## v0.8.0 — 2026-12-27` (Decisions, Haiku sub-agent routing, Also). Renamed from `## Unreleased`
  on #159 before the merge, as the release decision asked, so the tag carries its own heading and no close-out
  rename PR is needed this cycle.
- **v0.8.0 release:** https://github.com/stempeck/agentfactory/releases/tag/v0.8.0, Latest, tag → `772c2862`.
  The merged tree was identical to the PR-tested head (`40e272bd`), so it was tagged at once. Assets:
  `agentfactory_v0.8.0_linux_{amd64,arm64}.tar.gz` + `SHA256SUMS` (Go 1.27.5, `CGO_ENABLED=0`, `-trimpath`),
  verified from the published copy with `sha256sum -c`; arm64 `af --version` → `af version v0.8.0`.
- **Repo homepage:** now the new Medium article (host checked against `### homepage-allowlist`). It was the
  cycle af-b6091b1a article.
- **Issues:** #158 (GATE-2 story proposal), #160 (GATE-4 notify), #161 (bug found while capturing figure 3), #162
  (publish checklist, closed on creation because everything was already recorded).

## Published by the operator (Tier B)

- **Medium:** https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee
  — "A factory of agents need you to decide things ALL the time" (the operator's title). Published from revision 3
  before the publish step; the URL came in the READY answer. Phase 6: the body matches the approved copy paragraph
  for paragraph (24 of 24), all three real figures survived in order, no literal markdown, no stray subtitle.

## Skipped, and why

- **LinkedIn:** SKIP. The operator approved the default "Medium draft only" plan on #158 and restated it with the
  READY: "We will not post LinkedIn this round, only Medium (as published)." No short-form draft was written.
- **#161 fix before v0.8.0:** recommended on #159, not taken. The operator approved revision 3 as written and said
  "Proceed with release". The README/CHANGELOG/article line "Under Decided, each answer shows where it landed" holds
  only while at least one decision is open; #161 stays open as the fix.

## Operator-click items (no API reaches these)

- **Medium subtitle (optional):** none is set, so Medium's meta description falls back to the title and first
  paragraph. If you want one: Story settings → preview subtitle. The draft's was "A decision ledger for autonomous
  Claude Code agents - multi-agent orchestration where agents ask, a supervisor collects, and you answer once."
- **Profile pinned items** and the **repo social-preview image** have no API. Neither needs a change this cycle.
- **#161:** dispatch it when convenient (for example `af sling --agent rapid-implement` on the issue URL). Once it
  merges, the Decided claim above holds with nothing open.

## Voice calibration learned this cycle

- Recorded in the runbook at self-verify (§1 "Voice calibration — 2026-12-27"): tell the entire story with real
  screenshots of real state at each step, no in-feature bug fixes in articles, security framing only when security
  is the story.
- **Title:** the operator retitled at publish, the second published article in a row (after af-b6091b1a) whose
  drafted title they replaced.
  This one is a plain statement lifted from the opening line, CAPS kept ("decide things ALL the time"), not the
  drafted before/after hook. Propose a title drawn from the opening line next time.
- **Topics:** the operator chose 5 of their own (AI Agent, Agentic Ai, Agents, Decision Making, Ai Agents In Action),
  the second published article in a row off the runbook's 5-topic formula. Offer topics as a suggestion, not a checklist item.
- **Channel:** the decisions that mattered arrived through the Decisions page (via web) and were confirmed in
  `af decision list --json`, not only from the delivery mail. GitHub stays the place I send to; the ledger is now
  where answers come from.

## Process notes

- The release decision was a typed Decisions-page answer (`af-dbd3b326` → "Release v0.8.0 when #159 merges"), so
  Step 17 renamed the CHANGELOG heading on the PR before the merge rather than in a later state PR.
- **Release-page line breaks:** GitHub release bodies render every source newline as `<br>`, so notes copied from
  the hard-wrapped CHANGELOG came out ragged (51 breaks). Phase 6 caught it from the screenshot, not the text scan.
  The notes were re-published with soft wraps joined (word sequence proven identical; 0 `<br>`). v0.7.0's notes
  have the same issue (36 breaks) and are unchanged; say so if you want them reflowed too.
- Medium blocks plain `curl` (403). Phase 6 used the cached headless Chromium with a DOM dump of the article and a
  paragraph-level comparison against the draft; Medium's privacy modal has to be dismissed before screenshots.
- Reading the memory vault's files directly from the shared factory path tripped the worktree-containment guard
  (mail af-be8be2fc). Read it through `af memory show` instead.
- `gh` is signed in as `stempeck`, so agent and operator comments share a login; attribution in the log comes from
  the agent's own action records and the ledger's `via` field.

## Top 3 candidates for next cycle

1. **The dogfooding story, told head-on** (carried for many cycles, now with real material): the marketing agent
   raised its own release question on the Decisions page, the supervisor found the article's READY/EDITED/SKIP form
   on its pull request, the operator answered both there, and the agent cut v0.8.0. It needs an angle beyond this
   cycle's Decisions article, not a repeat.
2. **The daily audit caught it, the pins moved** (carried; now two real instances): red 2026-12-02 → 12-14 (#150,
   incl. the meteorjson fork swap) and 2026-12-17 → 12-24 (#157), each green at the merge, plus ADR-030's amended
   rule. Fits the security positioning (#125).
3. **Deliver on branches instead of pull requests** (`af remoteonly`, #150). The approved-shape draft
   `cycle-af-48b34859-medium.md` and its figure are on `main`, unpublished; re-verify its claims against the
   then-current `af` first.

## Recrawl check (~2 weeks, ≈2027-01-10)

- Web search `"Glenn Stempeck" agentfactory` and `agentfactory "decision ledger"`. Expect the repo, the v0.8.0
  release and the new Medium article.
- Spot-check that the GitHub topic pages (claude-code, ai-agents, multi-agent-systems, agentic-ai) still list the
  repo. All four were API-confirmed this cycle via `/search/repositories?q=topic:<t>+agentfactory`.
- Confirm the repo homepage still resolves to the new article (`gh repo view --json homepageUrl`); the monthly
  `visibility-health` workflow does not cover the homepage.
