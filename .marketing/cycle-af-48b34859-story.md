<!-- DRAFT — cycle af-48b34859 story proposal. Operator reviews on GitHub (issue), not in this worktree. -->
# Cycle af-48b34859 — Story Proposal

**Override noted:** `flagship_hint` = `remoteonly`. The formula instance was slung with that hint, so it is
the operator's pre-pick and this proposal is written around it. The hint is read as data naming a feature:
`af remoteonly` from PR #150. The bead itself is the PR #150 URL, which points at the same work. The ranking
below still runs the runbook's four criteria, so the choice is recorded and not assumed. Remote-only
delivery ranks first on its own merits too.

## Ranking (NEW / story-worthy list)

| Rank | Candidate | (a) User pain killed | (b) 60-sec demo | (c) Fit to target phrases | (d) Audience reach | Notes |
|---|---|---|---|---|---|---|
| **1** | **Remote-only delivery** — `af remoteonly on\|off\|status`: every agent pushes its work to a branch instead of opening a new pull request; refused before the call runs; everything else on pull requests keeps working | **HIGH**: during a code freeze agents still open pull requests, and the workaround was a `remoteonly` input added to every formula and cascaded by hand, in every factory (#149 Problem). Now it's one switch, and it reaches sessions already running | **HIGH**: `af remoteonly on`, one refused `gh pr create` with the reason the agent sees, the branch push going through, `af remoteonly status` counting it | **HIGH**: Claude Code (PreToolUse hooks), autonomous agents, multi-agent orchestration | **HIGH**: anyone running agents on a repo they share, review in batches, or can't open PRs on | **Operator's pre-pick (`flagship_hint`).** The headline of #150 |
| 2 | The daily audit caught it, the pins moved — from 2026-12-02 main's daily audit flagged new advisories in semver, then filelock, orjson and the Go stdlib (first draft said 2026-12-09; corrected in Phase 4); #150 moved every pin, and where no orjson release fixes it, the gateway loads meteorjson (Trail of Bits' fork) | HIGH | MED: real red → green CI runs | MED-HIGH (security positioning, #125) | MED | Supporting beat. Your security framing from #129: agents holding your credentials are not running on packages subject to CVEs |
| 3 | mergepatrol resolves true merge conflicts itself — reads both sides, keeps both changes, runs your tests, comments what it combined, lands with `--merge` | HIGH | LOW: no real conflict run on record to show | MED | MED | Supporting beat. Tell it when a real resolution exists to show |
| 4 | github-issue key results you can measure | MED | LOW | LOW | LOW | Release notes and CHANGELOG only |

## Proposed flagship: one switch, no new pull requests

**Pick: `af remoteonly`.** It is your pre-pick and it ranks first on its own merits. It is told through what an
operator can now DO.

**Angle (not final copy — drafted at Phase 4 in your voice):** your words in #149 are the hook: the switch
"should turn-on across ALL agents the requirement that they don't work on PR's and instead work on Remote
Branches". Some days you want every agent to open a pull request. Some days you don't (a code freeze is the
case #149 names). Before #150 the workaround was a `remoteonly=Yes|No` input added to every formula and
cascaded by hand through its children, in every factory (#149 Problem). Now:
- `af remoteonly on` — every agent pushes its work to a branch on origin instead of opening a new pull
  request. No formula, role or run changes. Sessions already running are covered too.
- An agent that tries anyway is refused before the call runs, told nothing ran, and told to push its branch.
  That covers `gh pr create` on the command line and MCP tools that create pull requests.
- Everything else keeps working: comments, reviews, edits, marking ready, merging, closing, and pushes to a
  branch that already has a pull request.
- The factory follows the mode: the quality gate accepts a branch delivery, a dispatched workflow finishes at
  its last phase that doesn't need a pull request, and `af done` won't close a delivering step until its
  commits are on origin.
- `af remoteonly status` — who turned it on and when, and what is waiting for you. `af remoteonly off` puts
  pull requests back.

**SHOW IT (real output only):** the three commands; `af remoteonly status` from a live factory; one real
refusal captured from the guard (in a scratch factory, so your factory's mode is never flipped by an agent;
`on` and `off` are yours, and agents are refused if they try). **The piece claims no result it can't show.**

**Supporting Tier A this cycle (S1–S3 in the audit):**
- README: `af remoteonly on|off|status` in the Command Reference, plus a short "Deliver on branches instead
  of pull requests" usage block (every line checked against ADR-031 and the binary).
- README: the `mergepatrol` row says what it does now (resolves merge conflicts itself).
- CHANGELOG: a section for #150.

**Release note for the deliver gate:** #150 is merged (`3a3cbe48`) and unreleased. A new factory-wide mode,
mergepatrol's conflict resolution and the advisory pin moves make a meaningful boundary for **v0.7.0**. That
is your call at the deliver gate. It is flagged here so the decision isn't a surprise.

**Channels:** last cycle you chose Medium only, no LinkedIn (#144). The default plan is the same: a **Medium
article**, drafted for your approval at GATE 4. Say "Medium + LinkedIn" in Notes to add a short LinkedIn
post, or "GitHub-only" for README + release with no Tier B drafts.

## If nothing ranks

Not the case this cycle. One genuine, verified, untold flagship is available, and it is the one you
pre-picked. No story is being invented to fill a slot.

---

## Operator Decision
- Decision: APPROVE
  (APPROVE to proceed with the pick as written; REORDER: <feature> to swap the flagship;
   END-CYCLE to stop after an audit-only report. Leave blank = not yet decided.)
- Notes: No notes given, so the default plan in this proposal stands: channels = **Medium only** (no
  LinkedIn), angle as written.
- Source: GitHub issue #151 comment by `stempeck` (author_association OWNER, not via an app),
  2026-12-14T02:45:45Z, body "APPROVE" —
  https://github.com/stempeck/agentfactory/issues/151#issuecomment-7685862579. Agents share the `stempeck`
  login. It was accepted as the operator because no agent was asked to answer (no relay mail was sent, and
  the inbox was empty).
