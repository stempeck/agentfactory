<!-- DRAFT — cycle af-d58272f2 flagship: singularity (#165, resolves #164).
     Long-form / Medium ONLY. LinkedIn is SKIP: you approved the default "Medium draft only" plan on #166.
     REVISION 3 (2027-01-01). Singularity finished its cycle and opened pull request #170 (closes #169). Changes
     from revision 2:
       - Pull-request placeholder REPLACED by figure cycle-af-d58272f2-screen-pr.png: #170 captured read-only from
         GitHub (headless Chromium, 2x): title, branches, "Closes #169", Objective, Problem. One new paragraph.
       - NEW figure cycle-af-d58272f2-screen-judges.png under "Judged blind": #170's "How it was tested" section
         with the three judges' words, captured the same way. One new paragraph.
       - No placeholders remain.
     REVISION 2 (2027-01-01, your #167 comments: run singularity and take the screenshots along the way; "either
     add them or remove the placeholder"). Changes from revision 1:
       - NEW figure 2, cycle-af-d58272f2-screen-claim.png: singularity's own tmux screen (cycle af-dced6ce5) while
         it registered claim s001, saved read-only at its step change and rendered verbatim (rows 351-380 of the
         saved pane; its colours kept). One new paragraph under it says what the screen shows.
       - REMOVED the status-scoreboard placeholder: it needed your answer on the pull request, and you asked for the
         pull request to stay open, so that scoreboard will not exist this cycle.
       - The pull-request figure is still marked: it is captured when singularity opens its pull request.
     REVISION 1. Figure 1 real; figures 2 and 3 marked for a real singularity cycle. Nothing is staged.
     Voice calibrated against your newest finals: cycle-af-2c7791e3-medium.md revision 3 and the live article
     under your title "A factory of agents need you to decide things ALL the time", plus the cycle-1 LinkedIn
     hook. Rules held to: lead with what you DO and the outcome; tell the entire story with real state; no
     self-congratulatory emotion; no limits, gotchas or "worth saying plainly" asides (so no token-cost line
     and no "what it cannot do" section - both stay in the README and SKILL.md); no operator-facing diagnostic
     commands; no in-feature bug fixes; security framing only where security is the story; spaced hyphens
     " - ", "=" shorthand, CAPS, Q&A rhythm, first person.
     Every claim is checked against source this cycle (log, GATE-3 and Phase 4): ruler constants
     PROBE_RUNS = 3, FOUND/SAID costs, quality() 10 for a quiet merge and 0 for a close, STEP = 5 / HIGH = 9,
     WINDOW = 10, tally() two of three and any blocker sinks it, formula:590-595 three fresh judges, the role
     template's "you do not comment on it, label it, approve it, merge it or close it", and "In agentfactory's
     own repository, you improve agentfactory: the formulas, the binary, the other agents and yourself."
     Figure 1 (cycle-af-d58272f2-screen-prove.png) is the real output of the command it shows, run this cycle
     from a throwaway git repository in the agent's git-ignored directory (the copy of the ruler inside a
     checkout refuses to judge it, by design). The full run printed 92 ok lines; the figure shows the last 25
     and the summary line, exactly as `| tail -25` printed them.
     Tier B: YOU publish by pasting into Medium. I never post. Your edits are canonical.
     The italic line under the title goes in Medium's SUBTITLE field, not the body. -->

# Every agent in my factory waits for me to hand it work. This one finds its own - and has to PROVE it.

*A self-improving Claude Code agent for multi-agent orchestration - a ruler it can't touch, blind judges, and my merge as the score.*

Every agent in my factory does what I hand it. `rapid-implement` takes an issue. `fable-review` takes a pull request. The marketing agent takes a merged pull request (yes, this article). So who hands out the work NOBODY has noticed yet? And when an agent tells you "this change is better" - better according to whom? Its own word?

So now there's `singularity`. It looks for what is wrong or missing in the repository it lives in, and it only sends me what it can prove. In agentfactory's own repo that means it improves agentfactory = the formulas, the binary, the other agents, and itself.

## Say what will be true - BEFORE you build it

Each cycle starts with a claim. Before it writes a line, singularity registers one sentence that is false today and a probe that FAILS today, for a reason it predicts. Probe already passes? Refused. Fails for some other reason? Refused. No claim, no work.

![singularity's own session registering claim s001: "s001 registered against 50565df295be: The unit test that proves the ruler no longer fails when a correct proof takes longer than three minutes: it waits for as long as go test's -timeout allows." The ruler ran the probe three times against today's version, then the step closed and the next one opened: "Build the smallest whole thing that makes it true".](cycle-af-d58272f2-screen-claim.png)

That's its first real cycle on my repo. It found that a correct proof can run past a test's fixed 3-minute deadline on a slow host, wrote a probe that makes that deadline fail, and waited for the ruler to see it fail three times against today's version before it built anything.

## A ruler it can't touch

Then it builds one commit, and a ruler script it does not own measures it in clean clones. The probe has to fail on the old version and pass on the new one = three runs of three. Every check that was green stays green. No existing test gets to ask for less. And the claims of versions I already merged still have to hold.

How do I know the ruler isn't fooling itself? Every cycle starts with `prove` - it plants known cheats in a throwaway repository and has to catch every one of them, or the agent judges nothing that cycle.

![The real output of singularity.py prove: the last 25 of 92 ok lines, ending "92 of 92 known cases judged correctly. Ruler d1d03b9ffb43."](cycle-af-d58272f2-screen-prove.png)

That's a real run = 92 of 92 known cases judged correctly, in under a minute, with no model calls. A change that made it clearly worse is taken back. A revert is counted even when GitHub never told it about the merge. An edited ledger is refused.

## Judged blind

Passing the ruler isn't enough. Three fresh sub-agents get the old version and the new one without being told which is new. Two of the three have to choose it, and none of them may find a blocker. Only then is it kept.

![The "How it was tested" section of singularity's pull request #170: the probe "failed 3 of 3 before and passed 3 of 3 after", then "3 of 3 blind judges chose it, worth 1.67 of 10", and each judge's own words, the last one: "I chose B, barely, because I could not reproduce the slow proof it is meant to fix".](cycle-af-d58272f2-screen-judges.png)

Real run: 3 of 3 judges chose it - and valued it at 1.67 of 10. One chose it "barely", because it could not reproduce the slow proof. That goes in the pull request too, in their own words.

## One change, one pull request

A kept version goes out as ONE issue and ONE pull request that closes it, cut from my default branch as it is that day. The pull request says what is better, how to see it yourself, what changes for me, and the ruler's evidence with the judges' own words. `fable-review` and `fable-increment` go over it before I ever do.

![Singularity's first pull request on this repository, #170 "The ruler's proof test no longer fails when the host is slow", open from branch singularity-s001 into main: "Closes #169", then its Objective and Problem sections.](cycle-af-d58272f2-screen-pr.png)

Its first one = #170. One test file, 9 lines in and 2 out. The probe failed 3 of 3 before and passed 3 of 3 after. It also tells me what I give up, and that it was one of two failing tests on that host - so a green `make test` there may be luck.

## My merge is the score

What I do with that pull request is how it learns. A merge with nothing said = 10. A review blocker costs 3, a should-fix costs 1, every change I ask for costs 2, every question costs 1. A close = 0. A finding I overrule costs nothing.

Keep taking what it sends (five answers averaging 9 or more)? It gets asked for a LESS OBVIOUS idea - never a bigger change. After ten decided pull requests it may change one of its own steps, and if the version of itself that comes next does clearly worse, its scoreboard tells it to go back.

And it never comments on, labels, merges or closes its own pull requests. Merging stays with me, because my merge IS the score.

## Also landed with it

- **Agents can't stop my factory anymore.** "The GOAL is to PREVENT the agents, not to recover or inform. PREVENTION." A factory-wide stop from anything that descends from an agent's session is refused, every stop stays in its own factory, and every stop is one line in `.runtime/teardown.log`.
- **Answer a review question once.** Reply on the pull request's thread and that counts - the Decisions page shows it as "Settled on the pull request", with my reply and a link to it.

## Get it

The code is on GitHub: github.com/stempeck/agentfactory. Update your checkout, run `af install --agents` from your project root, add the review workflow and its label (two commands, in the README), then `af up singularity`. Or one cycle at a time: `af sling --agent singularity "<what matters now>"`.

What would YOUR repo look like after a hundred pull requests that each had to prove themselves first? Happy to help.

Learn it, Live it, Share it!

<!-- Alt titles if this one isn't your taste:
     - "An agent that improves my repo on its own - and has to PROVE every change before I see it."
     - "92 of 92: the ruler my self-improving agent can't touch."
     - "My merge is the score." -->

<!-- QUESTION FOR YOU (not in the article): singularity's role template opens with an origin story - "a
     program that drew a circle badly, was measured by a ruler it could not touch, kept only what measured
     better, and in thirteen versions drew a circle no eye could fault." If that demonstration is yours and
     real, it's a strong hook, and I'd use YOUR words for it. I can't verify it from the repository, so it is
     not in the draft. -->

## Operator Decision
- Decision: READY
  (READY to approve for publishing; EDITED — I changed the text, re-check mechanics only;
   SKIP to drop this piece this cycle.)
- Recorded by marketing-cycle from stempeck (OWNER, unsigned, not via an app) on PR #167, 2027-01-01T05:46:56Z,
  https://github.com/stempeck/agentfactory/pull/167#issuecomment-8274237737. Verbatim: "APPROVE. I'll post to
  medium later, go ahead with finalizing and release." Approves revision 3 (bf268eb7) as is; no operator edits on
  the branch (HEAD == origin == bf268eb7), so there is nothing to reconcile and the paste vehicle stands as rendered.
