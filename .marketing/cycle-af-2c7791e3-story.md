<!-- DRAFT — cycle af-2c7791e3 story proposal. Operator reviews on GitHub (issue), not in this worktree. -->
# Cycle af-2c7791e3 — Story Proposal

No `flagship_hint` was passed, so this is a ranked proposal. The bead is the PR #157 URL, so every candidate
comes from #157 (resolves #156). Everything else stays in the ledger backlog.

## Ranking (NEW / story-worthy list)

| Rank | Candidate | (a) User pain killed | (b) 60-sec demo | (c) Fit to target phrases | (d) Audience reach | Notes |
|---|---|---|---|---|---|---|
| **1** | **The Decisions tab**: every question your agents are waiting on, on one page in the web console, answered with one click; the supervisor becomes the decision facilitator that finds the questions and carries your answers back | **HIGH**: before #157 a decision lived only as free-text mail, an open question in a design doc on an unmerged branch, a review thread, or a session's context that a respawn wipes. The operator hunted for them or told agents to "just make a reasonable decision" (#156 Problem) | **HIGH**: open the console → Decisions (count in the nav) → pick an option → Send → under Decided the answer shows where it landed (mail id or commit), and a stopped agent that was waiting starts again | **HIGH**: multi-agent orchestration, autonomous agents, Claude Code (`af attach supervisor` answers from the same ledger) | **HIGH**: every operator running more than one agent | Headline of #157. Supervisor role change also fixes 7 of the 9 stale claims in the audit |
| 2 | The daily audit caught it, the pins moved (again): eight red scheduled runs 2026-12-17 → 12-24 on litellm 1.112.2, gh 2.106.0 and OpenObserve v1.1.2 advisories (litellm added in Phase 4; #158 corrected by comment), green at the #157 merge; litellm 1.114.1; ADR-030 now says a pin never moves below the version it already holds | HIGH | MED: real red → green CI runs | MED-HIGH (your security positioning, #125) | MED | Supporting beat, and carried #3 from last cycle. Now there are two real instances (#150, #157) |
| 3 | Run the sub-agent steps you choose on Haiku (`haiku_subagent_steps` in `models.json`, under token economics) | MED-HIGH (cost) | MED: `af tokenomics status` lists 24 opted-in steps, but no routed launch or saving is on record yet (`route_model=0`) | MED | MED | You set token economics aside as a social story on #125 ("played-out and old"). README + release notes only |
| 4 | More than one factory per repository (`quickdocker.sh owner/repo --name review`) | MED | HIGH: two commands | LOW-MED | LOW-MED | Supporting beat: README Docker section + release notes |
| 5 | Every console write works at the first click (no session token on loopback) | MED (it was a bug) | LOW | LOW | MED | Release notes only |
| 6 | Faster fable-review (mutation-check phase gone), portable improve-agent lessons, formulas that pass prompts as files | MED | LOW: no measured before/after | MED | LOW | Release notes only. Claims no speed-up number |

## Proposed flagship: answer everything your agents ask, from one page

**Pick: the Decisions tab and the decision ledger.** It ranks first on all four criteria. It is told through
what an operator can now DO.

**Angle (not final copy — drafted at Phase 4 in your voice):** agents need you to decide things all the time.
Until #157 those questions were scattered: mail to the supervisor or the manager, an open question in a design
doc on a branch that hasn't merged, a review thread, or a session's context that a respawn wipes. You hunted
for them, or told the agents to "just make a reasonable decision". Now:
- Open the web console and click **Decisions**. The count in the nav says how many are open. Each one shows
  the question, the options and what each option implies, the pull request or branch it belongs to, and a
  meter that fills the longer an agent has been halted waiting on you.
- Pick an option and press **Send**. No token, terminal or command. Confusing question? **Rephrase**: say
  what's unclear and the supervisor rewrites it and puts it back on the page.
- Under **Decided**, each answer shows where it landed: delivered to the waiting agent with its mail id, or
  written into the document with its commit. An agent that had stopped waiting on you is started again.
- "Nothing needs you" appears only after the supervisor's last sweep found no open question. If the page
  can't read the ledger, it says so.
- The supervisor is the agent that does this. It finds the questions (halt mail, open questions in design
  docs and plans on unmerged branches and pull requests, feedback gates, review threads) and carries your
  answers back. It takes no formula work, and a fresh factory starts it.
- Only you answer. An answer that shows up by mail is recorded as a note and the question stays open.
- Rather talk it through? `af attach supervisor` answers from the same ledger, and what you decide there
  shows up on the page under Decided.

Every bullet above is from the #157 body and was checked in this cycle's audit against
`internal/templates/roles/supervisor.md.tmpl`, `internal/cmd/seed_configs.go:34`,
`.agentfactory/startup.json` and `web/internal/web/static/index.html`. Phase 3 re-verifies each one before it
enters public copy.

**SHOW IT (real output only):** a Playwright screenshot of the real Decisions page (`webui` built from
`6bebcd73`) holding real decisions raised with `af decision raise` and answered with Send, in a scratch
factory, the same way last cycle's refusal figure was captured. This factory's own ledger is empty right now
(`af decision list --json` → `open: []`, `decided: []`), so **the piece claims no decision from a real run**.
If you'd rather the figure show one of your real decisions (for example one `fable-implement` raises on your
next run), say so in Notes and the figure waits for it.

**Supporting Tier A this cycle (audit STALE 1–9 + additions):**
- README §2/§3: `af up` starts the manager and the supervisor; dispatch examples go to a specialist
  (`af sling --agent rapid-implement "<issue URL>"`), not to the supervisor. README:287 and
  docs/formulas.md:103 say the generic **autonomous** template. docs/agent-lifecycle.md gets the same
  supervisor fixes and its SessionStart description corrected (three separate hooks, stale since #104).
- README: a new usage section for the Decisions tab, Decisions in the Web Console screen list, and
  `af decision list` in the Command Reference.
- README: one paragraph in Observability for `haiku_subagent_steps`; `--name` in the Docker install section.
- CHANGELOG: a section for #157.

**Release note for the deliver gate:** #157 is merged (`6bebcd73`) and unreleased. A new operator surface (the
Decisions tab), a changed supervisor role and pins off known advisories (gh, OpenObserve, litellm) is a
meaningful boundary for **v0.8.0**. That is your call at the deliver gate. It is flagged here so it isn't a
surprise.

**Channels:** on #144 and #151 you chose **Medium only, no LinkedIn**, and last cycle you skipped posting
Medium and kept the release. The default plan this cycle is a **Medium draft only**, for your approval at
GATE 4. Say "Medium + LinkedIn" to add a short LinkedIn post, or "GitHub-only" for README + release with no
Tier B drafts.

## If nothing ranks

Not the case this cycle. One genuine, verified, untold flagship is available. No story is being invented to
fill a slot.

---

## Operator Decision
- Decision: APPROVE
  (APPROVE to proceed with the pick as written; REORDER: <feature> to swap the flagship;
   END-CYCLE to stop after an audit-only report. Leave blank = not yet decided.)
- Notes: No notes given, so the proposal's defaults hold: channels = **Medium draft only, no LinkedIn**; the
  figure is a scratch-factory capture of the real Decisions page, and the piece claims no decision from a
  real run; no angle change.
- Source: GitHub issue #158 comment by `stempeck` (author_association OWNER, not via an app),
  2026-12-27T15:10:35Z — https://github.com/stempeck/agentfactory/issues/158#issuecomment-8123454331.
  Agents share the `stempeck` login. This was accepted as the operator because no agent was tasked to answer
  #158, no manager relay mail exists, and the text is the operator's terse register.
- Operator's words (VERBATIM): "APPROVE"
