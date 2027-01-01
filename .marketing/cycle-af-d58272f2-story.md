<!-- DRAFT — cycle af-d58272f2 story proposal. Operator reviews on GitHub (issue), not in this worktree. -->
# Cycle af-d58272f2 — Story Proposal

No `flagship_hint` was passed, so this is a ranked proposal. The bead is the PR #165 URL, so every candidate
comes from #165 (resolves #164). Everything else stays in the ledger backlog.

## Ranking (NEW / story-worthy list)

| Rank | Candidate | (a) User pain killed | (b) 60-sec demo | (c) Fit to target phrases | (d) Audience reach | Notes |
|---|---|---|---|---|---|---|
| **1** | **singularity**: an agent that finds its own work and sends you only what is proven better (a probe that fails today, measured in clean clones, judged blind by three sub-agents), scored by what you do with its pull request | **HIGH**: every other agent works on what you hand it, and nobody hands out work for what nobody has noticed yet. An agent that claims a change helped, with no proof, costs you review time | **MED-HIGH**: `singularity.py prove` is real and runs in 43 s with no model calls. It ends "92 of 92 known cases judged correctly. Ruler d1d03b9ffb43." (run this cycle). A kept pull request with the ruler's evidence and the judges' words, and the scoreboard after your answer, need a real cycle. None is on record | **HIGH**: autonomous agents, Claude Code, multi-agent orchestration, agentic workflows, plus "self-improving agents" | **HIGH**: anyone running agents on a repository | Headline of #164/#165. In this repository it improves agentfactory itself, which is the carried dogfooding story |
| 2 | **Agents can no longer stop your factory**: any process descended from an agent's session is an agent, so a factory-wide stop from one is refused (exit 3); every stop acts only on its own factory; every stop is a line in `.runtime/teardown.log`; `make verify-teardown` proves it in CI | **HIGH**: your words on #164, "The GOAL is to PREVENT the agents, not to recover or inform. PREVENTION." | **HIGH**: one refused `af down` from an agent session, and real `teardown.log` lines (this factory has 4 from today, including your `af down --reset` stopping five sessions) | MED (autonomous agents; the security positioning on #125) | MED-HIGH | Strong supporting beat, or a flagship if you prefer a guardrail story |
| 3 | **Answer a review question once, on the pull request**: a reply on the review thread settles it, and the Decisions page shows "Settled on the pull request" with the reply and its link; agents sign every comment `[agent: <role>]` | MED-HIGH: your words on #164, "a single interface for making decisions" | LOW today: this factory's ledger has no settled decision (`decided: 5`, all acknowledged or withdrawn) | HIGH (continues the Decisions article) | MED | Needs a real settled decision before it can be shown. README + release notes this cycle |
| 4 | A new factory dispatches at once (`repos` filled from `origin` at install) | MED | HIGH: one install, one `af up` | LOW-MED | MED | README fix + release notes |
| 5 | Login shells and Bash calls no longer pay for a LiteLLM import | MED (it was a resource bug) | LOW | LOW | LOW-MED | Release notes only |
| 6 | Codex 0.180.0 and current gateway models (`gpt-6.2-sol` and others; `models-behind` in the advisory audit) | MED | LOW | MED (multi-provider) | LOW-MED | Release notes only |
| 7 | Test runs leave no tmux servers behind; signals you can believe; a shorter CI job; fable-secure findings out of git; formula refinements | LOW-MED | LOW | LOW | LOW | Release notes only |

## Proposed flagship: an agent that improves your repository, and only sends what it proved

**Pick: singularity.** It ranks first on pain, fit and reach, and it is the one agent in the factory that
nobody has to hand work to.

**Angle (not final copy — drafted at Phase 4 in your voice):** every agent in the factory waits for you to
hand it something. singularity does not. It looks for what is wrong or missing in the repository it lives
in, and before it builds anything it has to say what will be true afterwards and show a probe that fails
today. A ruler it does not own measures the change in clean clones, three runs of three, and checks that
everything green stays green. Three fresh sub-agents compare old and new without being told which is new.
Only then does it send you one issue and one pull request, and fable-review and fable-increment go over it
first. What you do with that pull request is its score: a merge with nothing said is a 10. That score
decides where it looks next and how far from the obvious. It never merges, comments on or closes its own
pull requests. Merging stays with you.

What the operator types (every one is from the #165 body; Phase 3 re-verifies each against source):
- `af up singularity` (cycle after cycle), `af sling --agent singularity "<what matters now>"` (one cycle),
  or an hourly `crons` entry in `dispatch.json`.
- `python3 -B "$S" status` (the scoreboard) and `python3 -B "$S" loop` (which links of its loop are open).
- Setup: the `pr-review-increment-workflow` dispatch workflow and label.

**SHOW IT (real output only).** Your 2026-12-27 rule is "tell the entire story, with real state", and "ask
him for it, never stage it". Here is what is real today and what isn't:
- **Real now:** the ruler's self-test. `singularity.py prove` planted its known cheats in a throwaway
  repository and caught every one: 92 of 92, in 43 seconds, with no model calls. That is figure 1.
- **Needs a real cycle you start:** the pull request singularity opens (what is better, how to see it
  yourself, the ruler's evidence and the judges' own words), and its scoreboard after you answer. That is
  figures 2 and 3. It has never run on this repository: there is no `pr-review-increment-workflow` label,
  and this factory has not generated the agent yet. Starting it means `af install --agents`, adding the
  workflow (`jq '.workflows += [...]' … | af config dispatch set`), `gh label create
  pr-review-increment-workflow`, then `af sling --agent singularity "<what matters now>"`. Every cycle
  spends tokens, whether or not it keeps anything.

**Default plan:** Tier A (README, CHANGELOG) goes ahead now, and the Medium draft **waits for one real
singularity cycle you start on this repository**. Its pull request and scoreboard become figures 2 and 3,
next to the `prove` figure. In this repository its pull request improves agentfactory itself. If you'd
rather not wait, write "prove only" in Notes, and the article covers what is real today (the ruler's
self-test, the rules, the commands) and claims no kept version.

**Supporting Tier A this cycle (audit STALE 1–6 + additions):**
- README: a new usage section for singularity; formulas 28 → **29** and the formula table; skills 13 → **14**
  and a `/singularity` row.
- README Docker section: let only one factory per repository dispatch
  (`jq '.start_dispatch = false' .agentfactory/startup.json | af config startup set` in the others), because
  every install now fills `repos`. README §2: `af up` also starts the dispatcher.
- README §6 Decisions: a reply on the pull request's review thread settles a review question.
- README Agent lifecycle / docs/agent-lifecycle.md: a stop acts only on its own factory, and an agent cannot
  stop the factory.
- CHANGELOG: a section for #165.

**Release note for the deliver gate:** #165 is merged (`50565df2`) and unreleased. A new agent, the teardown
guard and PR-reply settlement is a meaningful boundary for **v0.9.0**. That is your call at the deliver gate.
It is flagged here so it isn't a surprise.

**Channels:** for the last four cycles you chose **Medium only, no LinkedIn**. The default plan this cycle is
a **Medium draft only**, for your approval at GATE 4. Say "Medium + LinkedIn" to add a short LinkedIn post,
or "GitHub-only" for README + release with no Tier B drafts.

## If nothing ranks

That isn't the case this cycle. One genuine, verified, untold flagship is available. No story is being
invented to fill a slot.

---

## Operator Decision
- Decision: APPROVE
  (APPROVE to proceed with the pick as written; REORDER: <feature> to swap the flagship;
   END-CYCLE to stop after an audit-only report. Leave blank = not yet decided.)
- Notes: No notes given and no "prove only", so the proposal's defaults hold: flagship = **singularity**;
  Tier A (README, CHANGELOG) goes ahead now; the **Medium draft waits for one real singularity cycle the
  operator starts on this repository** (its pull request and scoreboard become figures 2 and 3, beside the
  real `prove` figure); channels = **Medium draft only, no LinkedIn**; v0.9.0 is asked at the deliver gate.
- Source: GitHub issue #166 comment by `stempeck` (author_association OWNER, not via an app),
  2026-12-31T22:40:03Z — https://github.com/stempeck/agentfactory/issues/166#issuecomment-8267173498.
  Agents share the `stempeck` login. This was accepted as the operator because it carries no
  `[agent: <role>]` signature, no agent was tasked to answer #166, and the text is the operator's terse
  register. Decisions-page twin af-9c38e658 was still open with no answer, and the supervisor was asked by mail to withdraw it as answered on #166
  (`af decision withdraw` is for the supervisor or the operator).
- Operator's words (VERBATIM): "APPROVE"
