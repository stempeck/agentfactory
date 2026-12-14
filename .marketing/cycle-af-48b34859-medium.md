<!-- DRAFT — cycle af-48b34859 flagship: remote-only delivery, `af remoteonly` (#150, resolves #149).
     Long-form / Medium ONLY. LinkedIn is SKIP: you approved the default "Medium only" plan on #151.
     Voice calibrated against your newest finals: the live cycle af-b6091b1a article (your title), your
     reconciled PR #129 text (cycle-af-a6b105d1-medium.md), and the cycle-1 LinkedIn hook.
     Rules held to:
     - lead with the commands you type and the outcome you get
     - your own words from #149 are the hook, lifted verbatim (one mechanics fix, listed at the bottom)
     - no self-congratulatory emotion
     - no limits, gotchas or "worth saying plainly" asides
     - no operator-facing diagnostic commands
     - spaced hyphens " - ", CAPS for emphasis, Q&A rhythm, first person
     Every command and behaviour below was verified against source at GATE 3 or in this phase. The one figure
     is real output from af built at 3a3cbe48, captured in a scratch factory so your factory's mode was never
     touched.
     Tier B: YOU publish by pasting into Medium. I never post. Your edits are canonical: if you change the
     text, I re-check mechanics only and enumerate every change.
     The italic line under the title goes in Medium's SUBTITLE field, not the body. -->

# Code freeze? One command and every agent in my factory pushes branches instead of pull requests.

*A factory-wide remote-only switch for autonomous Claude Code agents - multi-agent orchestration that delivers on branches, with no formula edits.*

Some weeks I want every agent in my factory opening pull requests. Some weeks I don't - a code freeze is the obvious one. And for a long time the only way to tell a whole factory of agents "push your branch, DON'T open a PR" was to add a `remoteonly=Yes|No` input to every formula, then cascade it by hand into every child agent that formula dispatches. In every factory. Miss one and the pull request is already open by the time you notice.

What I asked for, in my own issue, was one switch that "should turn-on across ALL agents the requirement that they don't work on PRs and instead work on Remote Branches."

So that's what shipped.

```
af remoteonly on        # stop new pull requests; agents push branches instead
af remoteonly off       # agents open pull requests again
af remoteonly status    # current state, who set it and when, and what is waiting for you
```

`on` = every agent in the factory pushes its work to a branch on origin instead of opening a new pull request. No formula edits, no role edits, nothing to re-sling - and it reaches the sessions that are ALREADY running, not just the next ones you launch. `off` = pull requests are back.

## What happens when an agent tries anyway?

It gets refused BEFORE the call runs. Not a mail telling it to stop after the PR already exists - the tool call never happens. A hook sits in front of every Bash call (and in front of MCP tools that create pull requests), reads the mode at that moment, and if the command would open a new pull request the agent gets this back instead:

[FIGURE: cycle-af-48b34859-screen-refusal.png — CAPTURED. Real output from af built at 3a3cbe48 in a scratch factory with remote-only delivery on: the hook's verdict on four calls (gh pr create --fill = deny, mcp__github__create_pull_request = deny, git push -u origin HEAD = allowed, gh pr comment = allowed), the exact reason the agent is told, and `af remoteonly status` counting both refusals. Embedded in cycle-af-48b34859-paste.html.]

Nothing in that command ran, the agent is told to push its branch, and `af remoteonly status` counts the refusal so you can see it happened. It covers `gh pr create` and the other ways to open a NEW pull request (`gh pr revert`, `gh agent-task create`, a `gh api` call that creates one) plus MCP create-pull-request tools.

Everything else on a pull request keeps working = comments, reviews, edits, marking ready, merging, closing, and pushes to a branch that already HAS a pull request.

## The rest of the factory follows the mode

Turning off pull requests doesn't help much if every step that expected one then stalls. So the factory knows the mode:

- the fidelity gate grading each step is told about it, so a pushed branch counts as the delivery
- a dispatched workflow finishes at its last phase that doesn't need a pull request, instead of stalling
- `af done` won't close a delivering step until its commits are actually on origin
- an improvement edit that would change a formula's pull-request text while the mode is on gets held for you, so `off` really means off

And `on`/`off` are yours. Agents can read the mode, but one that tries to flip it is refused - remote-only decides for the whole factory whether work ends in a pull request or a pushed branch, so switching it is an operator action.

## Two more things that landed with it

**mergepatrol resolves merge conflicts itself.** A `merge_ready` PR with a TRUE conflict (one that survives the rebase AND a plain merge) used to get skipped, with a task filed that nobody worked. Now mergepatrol reads the PR and the upstream commits, keeps both sides' changes, regenerates generated files with your repo's own command, runs your tests on the merged tree, comments on the PR with what it combined, waits for CI and lands it with `--merge` so the resolution is kept.

**The daily audit caught it, the pins moved.** Starting December 2, the daily advisory audit on main flagged new advisories as they were published - semver first, then filelock, orjson and the Go standard library - in packages my agents run on while they hold my credentials. This change moves filelock to 4.4.2, semver to 3.1.3 and Go to 1.27.5 (litellm and Node.js move up too). orjson had no fixed release at all, so the gateway now loads meteorjson, Trail of Bits' fork of orjson that fixes them. Main went green on the merge.

## Get it

The code is on GitHub: github.com/stempeck/agentfactory. Update your checkout, run `af install --agents` then `af up` from your project root, and `af remoteonly on` is there whenever you want branches instead of pull requests.

When does YOUR agent workflow need to stop at a branch instead of a pull request - code freeze, release week, or something else? Happy to help.

Learn it, Live it, Share it!

<!-- Alt titles if this one isn't your taste:
     - "One switch stops my whole agent factory from opening pull requests."
     - "My agents push branches now. Pull requests are a switch." -->

<!-- Changes the agent made to YOUR text (voice law - mechanics only):
     1. Your #149 sentence, quoted verbatim in paragraph 2: "should turn-on across ALL agents the requirement
        that they don't work on PR's and instead work on Remote Branches".
        Mechanics: "PR's" -> "PRs" (plural, not possessive - same fix as "CVE's" -> "CVEs" on #129).
        Nothing else in it changed: "turn-on", "ALL" and "Remote Branches" are yours as written. -->

## Operator Decision
- Decision: SKIP
  (READY to approve for publishing; EDITED — you changed the text, I re-check mechanics only;
   SKIP to drop this piece this cycle.)
- Notes: Transcribed by the agent from the operator's af mail af-f2832e91 (web console, 2026-12-14T12:44:09Z),
  sent 43 s after stempeck merged PR #152 (2026-12-14T12:43:26Z, merge 346c1df8). Verbatim: "APPROVED - merged,
  please proceed to release stage, we will not be actually posting the Medium article or LinkedIn for this
  update, however we should proceed with the release." Not posting this cycle = SKIP. The text was not edited,
  so there is no new voice calibration source.
