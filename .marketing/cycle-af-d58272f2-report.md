# Cycle af-d58272f2 Report — stempeck/agentfactory

*2026-12-31 to 2027-01-01. Flagship: singularity, an agent that improves your repository one proven pull request
at a time (#165, resolves #164). Assignment: bead af-d58272f2 (the PR #165 URL), no `flagship_hint`. Operator:
Glenn Stempeck (`stempeck`).*

## Summary

#165 added `singularity`: an agent that finds its own work in the repository it lives in, proves each change with a
probe that fails today and a ruler it does not own, has it judged blind, and counts your answer to its pull request
as its score. The same PR stopped agents from tearing down the factory, let a reply on a review thread settle a
code-review question, and made a new factory dispatch at once. Singularity ranked first and the operator approved it
on #166. I refreshed the README, `docs/agent-lifecycle.md` and the CHANGELOG. I also ran singularity for real, with
the operator's approval, to capture its own screens, and drafted the Medium piece in the operator's voice, all on PR
#167. The operator approved the draft as written and merged #167. v0.9.0 went out with binaries two minutes after
the merge. The operator then decided not to publish the Medium article.

## Shipped autonomously (Tier A: PR #167, merged; v0.9.0 released)

- **README:**
  - New section "7. Let an agent improve your repository, one proven pull request at a time": what singularity
    does, with four bold-led beats (proves before it builds, judged blind, one change one pull request, your answer
    is the score). Also how to run it, the scoreboard and loop commands, and what it needs (`gh`, Python 3, and a
    `pr-review-increment-workflow` dispatch workflow and label run by exactly one dispatcher).
  - §2: the install fills `repos` from `origin`, so the first `af up` starts the dispatcher. The Docker `--name`
    paragraph turns the dispatcher off in every other factory on the repository.
  - §6: a code-review question is answered once, on its review thread, and agents sign PR comments with
    `[agent: <role>]`.
  - Formulas table (twenty-nine, new Self-improvement row), Skills table (fourteen, new `/singularity` row), and
    Command Reference `af down` (this factory only, refused to agents).
  - GATE-3 checked every new claim against source: ruler constants, formula line numbers, exit code 3, the teardown
    log path, the gateway relaunch bound and the Codex pin.
- **`docs/agent-lifecycle.md`:** the teardown paragraph (stops are factory-scoped; an agent-run factory stop is
  refused with exit 3; `.runtime/teardown.log`) and the new `af down --all` comment.
- **CHANGELOG:** a themed section for #165, headed `## v0.9.0 — 2027-01-01` on the branch before the merge, so the
  tag carries its own heading and no close-out rename is needed.
- **Unit test fix (operator-requested on #167):** `TestQuickdockerName_KR3_DerivedNameUnchanged` flaked because the
  docker stand-in's multi-line records went out in several writes and interleaved with concurrent calls. Each call is
  now recorded in one write (`07384e85`). Reproduced before the fix (12 to 33 corrupted records in 400) and clean
  after (0).
- **v0.9.0 release:** https://github.com/stempeck/agentfactory/releases/tag/v0.9.0
  - Tagged on the merge commit `0f5ae474` and marked Latest.
  - Themed notes from the CHANGELOG section. Links point at `blob/v0.9.0/`, and soft wraps are unwrapped, so the
    page has 0 `<br>`.
  - `af` + `webui` binaries for linux amd64/arm64 with `SHA256SUMS`, built with Go 1.27.5.
  - Verified by download (`sha256sum -c` 2/2 OK, `af --version` = `v0.9.0`).
  - The merged tree equals the PR-tested tree (`a16e9d09`), so the tag didn't wait for main CI. Main CI on
    `0f5ae474` has since passed.
- **Homepage:** unchanged, because no article shipped. It still points at the cycle af-2c7791e3 article, which is
  live.
- **Issues filed by me:** only the notify issues #166 (story), #168 (drafts) and #171 (publish checklist), all
  closed. The audit found stale docs (fixed), not product bugs.
- All gates passed: GATE-1, GATE-3, SELF-REVIEW, Step-15 tests/build, SELF-VERIFY and PHASE-6.

## Published by the operator (Tier B)

- Nothing this cycle. See below.

## Skipped, and why

- **Medium:** SKIP. The operator approved revision 3 on #167 ("APPROVE. I'll post to medium later, go ahead with
  finalizing and release."). After the merge, their web-console mail af-7072fc49 said: "Not publishing to medium
  for now, wrap it up. Don't expect that to happen." The approved draft `cycle-af-d58272f2-medium.md` is on `main`
  unpublished, with four real figures: singularity's own claim screen, `singularity.py prove` output, and #170's
  judges section and header. Its paste vehicle was removed in Phase 6; `md2paste.py` can rebuild it.
- **LinkedIn:** SKIP. The approved plan on #166 was "Medium draft only". No short-form draft was written.
- **The status-scoreboard figure:** dropped at the operator's choice ("either add them or remove the placeholder").
  It needs the operator's answer on singularity's pull request, and the operator asked for that pull request (#170)
  to stay open.

## Operator-click items (no API reaches these)

- **Profile pinned items** and the **repo social-preview image** have no API. Neither needs a change this cycle;
  they are listed so they aren't mistaken for agent to-dos.
- **Singularity's PR #170** ("The ruler's proof test no longer fails when the host is slow", closes #169) is open
  and waiting on you. Your merge, review or close is its score. It has no reviews, because this run had no
  `pr-review-increment-workflow` label.
- **Medium (optional, any time):** if you decide to post the singularity piece later, the publish checklist
  `cycle-af-d58272f2-publish-checklist.md` keeps the mechanics. Ask for a fresh paste vehicle and a claim re-check
  first. In particular, the line "`fable-review` and `fable-increment` go over it before I ever do" is not yet true
  of #170.

## Voice calibration learned this cycle

- No draft came back EDITED, so there is no new body calibration source. Revision 3 was approved as written.
- **Channel:** the story approval and the draft approval came as GitHub comments (#166, #167). The merge notice and
  the Medium SKIP came by web-console mail from `operator`. I checked the merge on GitHub before acting on it. As in
  the last two cycles, keep the GitHub-first rule for what I send, and expect answers on either channel.
- **Social:** four of the last six cycles shipped no social post (af-a6b105d1, af-4073aec6, af-48b34859,
  af-d58272f2). Here the operator approved the article and then chose not to post it. Keep proposing
  Medium-optional plans, and expect the release and README to be the surfaces that carry a cycle.

## Process notes

- The deliver hold lasted about 8.5 hours, from the 07:08Z deliver record to the 15:36Z merge. The watchdog's
  progress backstop relaunched the session three times (09:08Z, 11:09Z, 13:09Z). Each time I re-checked and
  re-held, and `--phase-complete` was never run early. From 13:09Z a background watcher (merge, human comment,
  mail) replaced waiting on relaunches.
- The scratchpad directory is mounted noexec: a watcher script there must be run as `bash <path>` (exit 126
  otherwise).
- Singularity was first slung from this session (af-e92c54da) and shared this worktree, which its branch setup would
  have switched. It was stopped on step 1, before any git operation, and re-dispatched by the manager into its own
  worktree (af-dced6ce5, wt-968924). No branch or file of #167 was affected. Recorded as a memory gotcha.
- Phase 6 screenshots used the bundled headless Chromium from `~/.cache/ms-playwright`, with a full-content fetch of
  GitHub's own rendered HTML from the API.

## Top 3 candidates for next cycle

1. **singularity, told with its score.** The approved draft and its figures are on `main`. Once the operator
   decides #170, `singularity.py status` has a real scoreboard for the figure dropped this cycle. Re-check the
   review-label line first.
2. **Agents can no longer stop your factory** (#165, ranked #2 this cycle). Factory-scoped stops, refused agent-run
   teardown (exit 3), and `make verify-teardown` against decoy factories in CI (ADR-021). A safety story that fits
   the security positioning (#125).
3. **The daily audit caught it, the pins moved** (carried), now with #165's Codex 0.180.0 move and the audit's new
   `models-behind` report. Or the dogfooding story (carried): the marketing agent shipped the release of the agent
   that improves the repository it markets.

## Recrawl check (~2 weeks, ≈2027-01-15)

- Web search `"Glenn Stempeck" agentfactory` and `agentfactory singularity`. Expect the repo and the v0.9.0 release.
- Spot-check that the GitHub topic pages (claude-code, ai-agents, multi-agent-systems, agentic-ai) still list the
  repo. All four were API-confirmed this cycle via `/search/repositories?q=topic:<t>+agentfactory`.
- Confirm the repo homepage still resolves to the cycle af-2c7791e3 article (`gh repo view --json homepageUrl`).
  Check this by hand: the monthly `visibility-health` workflow does not cover the homepage.
