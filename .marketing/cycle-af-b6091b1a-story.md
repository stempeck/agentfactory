<!-- DRAFT — cycle af-b6091b1a story proposal. Operator reviews on GitHub (issue), not in this worktree. -->
# Cycle af-b6091b1a — Story Proposal

`flagship_hint` was empty. The assignment bead carries the operator's focus, which works as a pre-pick of
the *subject*: "new cycle, focus marketing on positively highlighting the new agent additions". The new
agents since the last cycle are `rapid-soldesign-engineer` and `design-phase-impl` (#143, resolves #142). The
ranking below still runs the runbook's four criteria, so the choice is recorded and not assumed.

## Ranking (NEW / story-worthy list)

| Rank | Candidate | (a) User pain killed | (b) 60-sec demo | (c) Fit to target phrases | (d) Audience reach | Notes |
|---|---|---|---|---|---|---|
| **1** | **Two new agents: a reviewed plan becomes a pull request** — `rapid-soldesign-engineer` (every phase, to a PR ready for review) and `design-phase-impl` (one phase at a time, you in between) | **HIGH**: after a reviewed plan, someone dispatched, checked and tracked every phase by hand and picked up the pieces when a session died (#142 Problem) | MED-HIGH: the four-command flow, both agents installed (`af agents list --json`), the formula inputs (`start_phase`, `impl_name`), the phase loop shape | **HIGH**: autonomous agents, multi-agent orchestration, agentic workflows, Claude Code | **HIGH**: every Claude Code user who has a plan and wants the code | **Operator's focus (bead).** It completes the chain the factory already had: `rapid-soldesign-plan` writes the plan, and now the plan gets built |
| 2 | See what every step costs (`af telemetry report`: tokens + list-price dollars per step, by agent/model/run; console Telemetry) | HIGH | HIGH: real output from this very cycle's steps | MED | HIGH | The operator rejected token economics as a social lead ("played-out and old", #125). Supporting beat only: what one plan-to-PR run costs, per phase |
| 3 | Pick up stopped work from the web console (stopped card shows its open step + **Up**) and readable agent panes (scrollback, agent name on the statusline) | MED | HIGH: a Floor screenshot | MED | MED | A visual supporting beat. It pairs with #1: a long engineer run that stops can be picked up from the browser |
| 4 | Up-to-date components (LiteLLM 1.111.0, gh 2.106.0, ADR-030 pin rule, on-demand advisory healing) | MED | LOW | MED (security positioning, #125) | MED | Continues the security line. Release notes and CHANGELOG, not a story |
| 5 | Sturdier formulas and skills (fable-review sibling-PR check, mergepatrol dedupe, github-issue scoped issues, …) | LOW-MED | LOW | LOW | LOW | Release notes only |

## Proposed flagship: hand the factory a reviewed plan, get back a pull request

**Pick: `rapid-soldesign-engineer` + `design-phase-impl`.** It is the operator's stated focus. It also ranks
first on its own merits. It kills the biggest remaining manual loop in the factory: a reviewed plan used to
be where the factory stopped. It is told positively, through what an operator can now DO.

**Angle (not final copy — drafted at Phase 4 in your voice):** the factory could already take a GitHub issue
to a reviewed design and phased plan (`rapid-soldesign-plan`). Now it builds the plan. Two ways:
- **All of it:** `af sling --agent rapid-soldesign-engineer "<plan PR URL>"`. Every phase is cut into a spec
  by a fresh `design-phase-impl` agent and implemented by a fresh `fable-implement` agent. Each is a real
  factory agent with its own identity, steps, quality gate, mail and recovery. A phase has to pass
  `make build && make test` before the next one starts. Progress is committed to the PR, so an interrupted
  run resumes where it stopped. It finishes on green CI, fixing a red build itself, and mails you COMPLETE
  or BLOCKED. You review and merge.
- **One phase at a time:** `af sling --agent design-phase-impl "<plan PR URL>"` writes the next phase's
  spec. It re-reads the code so the spec matches what earlier phases left behind. Then
  `af sling --agent fable-implement "<plan PR URL>"` builds it. You look, then ask for the next.
- **Or label it:** this repo's `dispatch.json` carries a `feature-workflow` chain: plan → engineer →
  `fable-review` → `fable-increment`. New factories are seeded with it (inert until you add your repo).

**SHOW IT (real output only):** both agents listed by `af agents list --json`; the engineer's inputs from
`af formula show rapid-soldesign-engineer --json`; optionally a Floor screenshot (stopped card + Up) and this
cycle's own `af telemetry report` cost lines. **The piece claims no result from a run that has not
happened.** This repo has no public `rapid-soldesign-engineer` run yet. If you have one (a PR it delivered),
name it in the decision and it becomes the centrepiece.

**Supporting Tier A this cycle (S1–S6 in the audit):**
- README: formula count 26 → **28**, both new formulas in the table, and a short "From a reviewed plan to a
  pull request" usage block (commands checked against `af sling --help` and the formula inputs).
- README: `af telemetry report` and the console Telemetry view described as what they are now (per-step
  tokens and list-price dollars, with totals by agent, model and run). Precise telemetry-default wording
  (`af install --agents` turns recording on; `--no-telemetry` keeps it off). Drop the Roadmap bullet for
  prebuilt binaries, which have shipped since v0.4.0.
- CHANGELOG: a section for #143.

**Release note for the deliver gate:** #143 is merged (`760ee7d4`) and unreleased. Two new agents plus
exact cost and the console's stopped-agent Up is a meaningful boundary for **v0.6.0**. That is your call at
the deliver gate. It is flagged here so the decision isn't a surprise.

**Channels:** on 2026-11-01 you said "I'm not posting to social media for now, no one reads it", and last
cycle was release-only. This bead asks for marketing, so the default plan is a **Medium article + a short
LinkedIn post**, drafted for your approval at GATE 4. If you want GitHub-only again (README + release), say
so in Notes and no Tier B drafts are written.

## If nothing ranks

Not the case this cycle. One genuine, verified, untold flagship is available, and it is the one you asked
for. No story is being invented to fill a slot.

---

## Operator Decision
- Decision: APPROVE
  (APPROVE to proceed with the pick as written; REORDER: <feature> to swap the flagship;
   END-CYCLE to stop after an audit-only report. Leave blank = not yet decided.)
- Notes: Channels = **Medium only, no LinkedIn**. No real engineer PR was named, so the piece claims no run
  result. No angle change.
  (Optional: channels — Medium + LinkedIn / Medium only / GitHub-only; a real rapid-soldesign-engineer PR to
   show; angle changes.)
- Source: GitHub issue #144 comment by `stempeck` (author_association OWNER, not via an app),
  2026-11-29T20:00:20Z — https://github.com/stempeck/agentfactory/issues/144#issuecomment-7261729465.
  Agents share the `stempeck` login. This was accepted as the operator because no agent was tasked to answer
  #144, no manager relay mail exists, and the text is the operator's terse register.
- Operator's words (VERBATIM): "APPROVE + MEDIUM (no LinkedIn)"
