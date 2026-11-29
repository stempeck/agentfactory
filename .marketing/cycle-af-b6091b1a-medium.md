<!-- DRAFT — cycle af-b6091b1a flagship: the two new agents (#143), rapid-soldesign-engineer and
     design-phase-impl. Long-form / Medium ONLY. LinkedIn is SKIP by your decision on #144
     ("APPROVE + MEDIUM (no LinkedIn)").
     Voice calibrated against your newest finals: cycle-af-a6b105d1-medium.md (your reconciled PR #129 text),
     cycle-af-91fe0795-medium.md (live), and the cycle-1 LinkedIn hook.
     Rules held to:
     - lead with the commands you type and the outcome you get
     - no self-congratulatory emotion
     - no limits, gotchas or "worth saying plainly" asides
     - no operator-facing diagnostic commands
     - spaced hyphens " - ", CAPS for emphasis, Q&A rhythm, first person
     Every command, flag and agent behaviour below was verified against source at GATE 3 or in this phase,
     and nothing claims a run result. Two figures are real: the pipeline diagram is built from the formulas,
     and the Sling form is a live console screenshot, with nothing submitted.
     Tier B: YOU publish by pasting into Medium. I never post. Your edits are canonical: if you change the
     text, I re-check mechanics only and enumerate every change.
     The italic line under the title goes in Medium's SUBTITLE field, not the body. -->

# I hand my agent factory a reviewed plan. It hands me back a pull request.

*Two new autonomous agents for Claude Code build a reviewed plan phase by phase, into a pull request - multi-agent orchestration with agentfactory.*

My factory could already take a GitHub issue all the way to a reviewed design and a phased implementation plan. An analyst and a designer work the problem in parallel, the analyst reviews the design and the designer folds that in, and a planner turns the design into phases on a pull request. And then it stopped. The plan was reviewed, the phases were laid out, and the rest was ME - dispatching each phase, checking it, remembering which ones were done, and picking up the pieces when a session died halfway through phase 3.

That's the loop I wanted gone. So the factory has two new agents, and they build the plan.

```
af sling --agent rapid-soldesign-plan "<issue URL>"         # design + phased plan on a pull request
# review the plan, then build every phase:
af sling --agent rapid-soldesign-engineer "<plan PR URL>"
```

## rapid-soldesign-engineer - hand it the plan, come back to a pull request

Give it the pull request that carries the plan (or the issue that PR closes, or the plan file itself) and it runs the phases in order. Each phase gets TWO fresh factory agents - `design-phase-impl` cuts that phase into a spec, and `fable-implement` builds it. They are real agents with their own identity, their own steps, their own quality gate, mail and crash recovery - not a sub-prompt inside one long session that slowly fills up.

[FIGURE: cycle-af-b6091b1a-diagram.png — CAPTURED. The plan-to-PR pipeline drawn from the formulas: issue → rapid-soldesign-plan → design + phased plan on a PR → you review → rapid-soldesign-engineer's loop (design-phase-impl → fable-implement → make build && make test, per phase) → green CI → COMPLETE/BLOCKED mail → you review and merge; plus the one-phase-at-a-time lane. Embedded in cycle-af-b6091b1a-paste.html.]

Between phases there's no judgment call. A script drives the loop, and a phase has to pass `make build && make test` before the next one starts. Progress gets committed to the pull request (`engineering-progress.md`), so an interrupted run picks up at the first phase that isn't done - not phase 1, and not "where was I?".

At the end it merges in the default branch and waits for CI. CI red? It fixes the build itself, within a limit. Then it mails you COMPLETE or BLOCKED. You review and merge.

Want a different implementer, or to start at a later phase? Two vars:

```
af sling --agent rapid-soldesign-engineer "<plan PR URL>" --var impl_name=rapid-implement
af sling --agent rapid-soldesign-engineer "<plan PR URL>" --var start_phase=3
```

## design-phase-impl - one phase at a time, with you in between

Sometimes I want to look at every phase before it gets built. `design-phase-impl` is the second half of the planner = one dispatch, one phase. It finds the next pending phase itself, re-reads every file that phase touches (so the spec matches the code as the EARLIER phases left it, not as it was when the plan was written), and writes it up as a spec an implementer can follow. It doesn't invent requirements - it extracts.

```
af sling --agent design-phase-impl "<plan PR URL>"    # the next phase, as a spec
af sling --agent fable-implement "<plan PR URL>"      # build it, on the same pull request
# look at the result, then ask for the next one
```

## Or don't type anything at all

Both agents show up in the web console like every other agent. Pick `rapid-soldesign-engineer` on the Sling screen and the form already has `design-phase-impl` and `fable-implement` filled in - paste the plan's pull request URL and sling it.

[FIGURE: cycle-af-b6091b1a-screen-sling.png — CAPTURED. Live web console, Sling screen, rapid-soldesign-engineer selected: the outline_path task box, extract_name = design-phase-impl, impl_name = fable-implement, captured 2026-11-29 from a running console. Nothing was submitted. Embedded in cycle-af-b6091b1a-paste.html.]

And if you'd rather label an issue than dispatch anything, the factory's dispatch config now carries a `feature-workflow` chain = plan, then engineer, then `fable-review`, then `fable-increment` on the review comments. New factories are seeded with it, ready to point at your repo.

A long run like this is exactly where two more things in this release pay off. Every formula step now reports what it cost - tokens and list-price dollars, including its sub-agents, nested sessions and the graders that judged it - in `af telemetry report` and the console's Telemetry view, so each phase has its own line. And if the container restarts mid-run, the Floor shows the stopped agent's open step with an Up button - one click and it continues from that step.

## Get it

The code is on GitHub: github.com/stempeck/agentfactory. Update your checkout, run `af install --agents` then `af up` from your project root, and both agents are on your factory floor.

What's the step in YOUR agent workflow that still needs you to babysit it - plan to code, code to review, review to merge? Happy to help.

Learn it, Live it, Share it!

<!-- Alt titles if this one isn't your taste:
     - "A reviewed plan used to be where my agent factory stopped."
     - "Two new agents: hand the factory a plan, get a pull request" -->

## Operator Decision
- Decision: READY
  (READY to approve for publishing; EDITED — you changed the text, I re-check mechanics only;
   SKIP to drop this piece this cycle.)
- Notes: Approved as written. No edits, so `cycle-af-b6091b1a-paste.html` already matches the approved copy.
- Source: PR #145 review 6104650394 by `stempeck` (author_association OWNER, state COMMENTED, body "READY"),
  2026-11-29T20:28:20Z, on head `32f3ae37`. Agents share the `stempeck` login. This was accepted as the
  operator because no agent was tasked to review #145, `manager` was idle with no relay, and the body is a
  lone keyword in the operator's register.
