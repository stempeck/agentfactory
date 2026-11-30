# Cycle af-b6091b1a Report — stempeck/agentfactory

*2026-11-29. Flagship: two new agents turn a reviewed plan into a pull request, `rapid-soldesign-engineer`
and `design-phase-impl` (#143). Assignment: bead af-b6091b1a ("new cycle, focus marketing on positively
highlighting the new agent additions"). Operator: Glenn Stempeck (`stempeck`).*

## Summary

#143 added two agents that pick up where `rapid-soldesign-plan` stops. One builds a reviewed plan phase by
phase into a pull request; the other writes one phase spec at a time. I ranked the new work and proposed
the two agents as the flagship, with per-step cost and Floor **Up** as supporting beats. The operator
approved it with Medium only (#144). I refreshed the README and CHANGELOG, drafted the Medium piece in his
voice, and he approved it **READY** as written on PR #145. He merged #145 (`47a1df5e`) and asked for the
release, and v0.6.0 went out with binaries within minutes. He published the article under his own title;
the page passed every Phase-6 check, and the repo homepage now points at it.

## Shipped autonomously (Tier A: PR #145, merged; v0.6.0 released)

- **README:** a new section "4. Hand the factory a reviewed plan, get back a pull request". It gives the
  commands (`rapid-soldesign-plan` → `rapid-soldesign-engineer`, or `design-phase-impl` + `fable-implement`
  one phase at a time), what a run does, its vars, and its prerequisites (authenticated `gh`, working
  `make build`/`make test`, CI on pull requests). Other changes:
  - Formula count 26→**28**, with both agents added to the formula table.
  - The Floor **Up** button and session scrollback.
  - Telemetry described as per-step timing, tokens and list-price dollars, which `af install --agents`
    turns on unless `--no-telemetry`.
  - A pointer to the prebuilt release binaries.

  GATE-3 checked every claim against source.
- **CHANGELOG:** a themed `## Unreleased` section for #143 (plan to PR, per-step cost, panes and restarts,
  pins).
- **v0.6.0 release:** https://github.com/stempeck/agentfactory/releases/tag/v0.6.0, tagged on the merge
  commit `47a1df5e` and marked Latest. It carries themed notes and `af` + `webui` binaries for linux
  amd64/arm64 with `SHA256SUMS`, built with the CI-pinned Go 1.27.4. I verified the published assets by
  download (`sha256sum -c`, `af --version` = `v0.6.0`). The merged tree equals the PR-head tree that
  passed CI, so the tag didn't wait for main CI.
- **Homepage:** now points at the new article. The host passed the runbook allowlist (`https://medium.com`).
- **No issues filed:** `main` was green at preflight, and the audit found doc gaps (fixed), not product bugs.
- All gates passed: GATE-1, GATE-3, SELF-REVIEW, SELF-VERIFY, Step-15, Step-16 and PHASE-6.

## Published by the operator (Tier B: staged by the agent, published by Glenn)

- **Medium:** "GitHub issues turned into autonomous solution design, plan, implementation, code review with
  fixes ready to merge" —
  https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e
  It is the approved body with two real figures: a pipeline diagram drawn from the formulas, and a live
  console Sling screen with nothing submitted. He published it before the Phase-5 checklist (#147) reached
  him, and sent the URL by web-console mail. Phase 6 found no literal markdown, no missing or duplicate
  figures, and no stray subtitle or alt text.
- **LinkedIn:** **SKIPPED** by operator decision (#144). No short-form draft was written.

## Skipped / not done, and why

- **LinkedIn:** the operator's call on #144.
- **Dispatch labels** (`feature-workflow`, `soldesign-plan`, `soldesign-engineer`): no `LABELS` reply at
  deliver, so none were created. The plan-to-PR pipeline cannot be triggered by label in this repo until
  he says so.
- **CHANGELOG heading at the tag:** #145 merged before the planned `## Unreleased` → `## v0.6.0 — 2026-11-29`
  rename. I didn't hold the release for another merge. The release notes say the tagged CHANGELOG reads
  `## Unreleased`, and this cycle's state PR dates the heading on `main`.
- **No run result claimed:** neither the article nor the README claims a finished plan-to-PR run, because
  none had been recorded.

## Operator-click items (no API reaches these)

- **Medium subtitle (optional):** none was set, so Medium uses the opening paragraph as the meta
  description. If you want the drafted line instead, set it under Story settings → preview subtitle:
  *"Two new autonomous agents for Claude Code build a reviewed plan phase by phase, into a pull request -
  multi-agent orchestration with agentfactory."*
- **Profile pinned items** and the **repo social-preview image** have no API. Neither needs a change this
  cycle; they are listed so they aren't mistaken for agent to-dos.

## Voice calibration learned this cycle

- **Title:** he replaced the drafted first-person hook ("I hand my agent factory a reviewed plan. It hands me
  back a pull request.") with a capability headline covering the whole chain: "GitHub issues turned into
  autonomous solution design, plan, implementation, code review with fixes ready to merge". Read this as a
  preference for titles that name the full outcome (issue → merge-ready PR) over a personal hook. The body
  went out as written, so the body calibration stands.
- **Topics:** he chose 4 "Agentic" topics (Agentic Workflow, Agentic Ai Architecture, Agentic Coding,
  Agentic Ai) over the runbook's 5-topic formula. Propose the topics as a suggestion next cycle, with his
  set as the default.
- **Channel:** both late decisions (merge + release, and the Medium URL) came by web-console mail from
  `operator`, not as GitHub replies. The GitHub-first rule still holds for what I send him, but expect
  answers on either channel, and act on a URL he mails as soon as it validates.
- The approved final `cycle-af-b6091b1a-medium.md` joins the calibration sources.

## Process notes

- CI on #145: two runs were cancelled when I pushed log commits over them, one failed on the 6-minute
  `internal/cmd` integration timeout (294 s of 360 s on main's own green run), and one attempt hit a tmux
  flake. The rerun passed. Since then, cycle-log commits are batched and pushed once.
- The step-fidelity gate caught a skipped Phase-5 refresh: the paste vehicle's figures still loaded from
  relative files. I repointed them to the live URLs on the `v0.6.0` tag and checked the result in a
  headless browser.

## Top 3 candidates for next cycle

1. **The issue-to-merge chain, run for real**: `feature-workflow` (plan → engineer → `fable-review` →
   `fable-increment`) told with one real run's result and its per-step cost. It matches the framing of his
   title. It needs a real run first, and the dispatch labels if it runs in this repo.
2. **Advisory findings become healing pull requests** (#135, carried). v0.6.0 adds on-demand heals, and it
   fits the security positioning (#125).
3. **Agents run on the context window they really get** (#135, carried). High pain and reach, never told
   as a story.

## Recrawl check (~2 weeks, ≈2026-12-13)

- Web search `"Glenn Stempeck" agentfactory` and `"GitHub issues turned into autonomous solution design"`.
  Expect the new article and the repo.
- `site:medium.com glennstempeck rapid-soldesign-engineer`. Expect the new article.
- Spot-check that the GitHub topic pages (claude-code, ai-agents, multi-agent-systems, agentic-ai) still list
  the repo. All four were API-confirmed this cycle via `/search/repositories?q=topic:<t>+agentfactory`.
- Confirm the repo homepage still resolves to the article (`gh repo view --json homepageUrl`). Check this by
  hand: the monthly `visibility-health` workflow covers topics, description, release and README badges,
  not the homepage. Earlier reports said it covered the homepage; that was wrong.
