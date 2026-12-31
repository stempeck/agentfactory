---
name: singularity
description: The ruler, ledger and aim behind the singularity agent, as one deterministic script that decides whether a change to a repository is really an improvement. Registers a claim with a probe that must fail today, measures the committed change in clean clones against the current version, deals both versions to judges who are not told which is which, keeps or drops it, and scores it by what became of its pull request. Use when running the singularity agent, or by hand when the user asks to "prove this change is better", "judge this blind", "keep only what is better", or wants a before/after claim held to evidence.
---

# Singularity

One script, `scripts/singularity.py`, for any git repository. Judging a change needs Python 3 and
git, nothing else. `hear` reads pull requests with `gh`, `loop` asks `gh` and `af`, and `status` asks
`af` what a merge cost. The `singularity` agent runs it every cycle. A person can run it by hand on
any change.

```bash
S="$AF_ROOT/.claude/skills/singularity/scripts/singularity.py"
python3 -B "$S" --help
```

Use the copy at the factory root, never one inside the checkout being judged; the script refuses
that. Outside a factory, say where the ledger lives with `--state <directory>`.

## One change, by hand

| Step | Command | It refuses when |
|---|---|---|
| Trust the ruler | `prove` | any known cheat gets through |
| Say what must stay green | `charter --base <branch> --check "<command>"` | there is no check |
| Start from the operator's branch | `sync` | its own branch is checked out somewhere |
| Measure today | `floor` | exits 1 when a check is red |
| Where to look, how far from the obvious | `aim` | the floor has not been measured |
| Say what will be true | `claim --text … --matters … --probe … --expect …` | the probe already passes, or fails for another reason |
| Commit on `singularity`, then | `measure` | the work is not committed, or was measured before |
| Ask people who cannot know | `blind`, then `vote` three times | nothing passed, or this commit was judged before |
| Decide | `settle` | votes are missing |
| Say what it went out as | `deliver <id> --pr … --issue …` | it was not kept |
| Find out what became of it | `hear`, then `read` for each comment | a comment was read before |

`settle --note` carries what is known to be imperfect into the report. `report <id>` writes the
evidence for the pull request, `status` is the scoreboard, and `loop` shows which links of the
self-improvement loop are closed and who closes the rest.

## What makes a version count

- The probe fails on the old version three times of three, for the predicted reason, and passes on
  the new one three times of three.
- An amount counts only when every new run beats every old run, five against five. If nothing had
  changed, that would happen by luck once in 252 tries.
- Every check that was green is green. The probes of merged versions still pass, run as they were
  registered. If other work has since broken such a promise, `floor` says so and it blocks nobody.
- It touches no file that an earlier version, still waiting for the operator, already changes.
- No existing test, earlier promise, script or build recipe behind a check asks for less, unless
  the reason is stated, and then every judge must agree. The operator ends a check by deleting the
  file it runs from the default branch.
- A check may run the product itself. `charter --check "python3 app.py --help" --subject app.py` says
  so, and only when the check is added; otherwise that file is guarded as if it were a test.
- Two of three judges choose it without knowing which one it is, and none finds a blocker.

A version that touches what judges it is a different matter: it is neither measured nor judged, and
goes to the operator marked as such. That always covers this skill, the agent's formula and role, the
review and increment formulas, `dispatch.json`, Claude's settings files and GitHub's workflows. A
build file is covered only when the charter names it with `--ruler`. Without that, a Makefile or
package.json behind a check is guarded the way a test is, and any other build file is not guarded.

## The scoreboard

Two numbers, kept apart. **Worth** is what the blind judges said: did it matter? **Quality** is
read from the operator's answer: was it right?

| What happened to the pull request | Quality |
|---|---|
| Merged, and nobody had to say anything | 10 |
| A review found a blocker, or a should-fix | 3 less, or 1 less, for each |
| The operator wanted something changed | 2 less for each comment |
| The operator had to ask, or to settle something | 1 less for each comment |
| A judge preferred the version before | 1 less for each judge |
| The operator overruled a review's finding | that finding costs nothing |
| Closed only because of timing | not counted |
| Closed, or reverted later | 0 |

Then:

- **Where to look** is learned from merges against closes and reverts. Nothing else wins or loses.
- **Ambition** goes up a step when the last five answers average 9 or more, and down below 7. It
  asks for a less obvious idea and never for a larger change.
- **A change to itself** is due after ten decided pull requests. If the next ten are worse by more
  than luck explains (one chance in twenty), it is told to go back. It keeps the earlier versions of
  its instructions for that.

Everybody may post from one GitHub account, so what no agent signed (`[agent: <name>]`) and no
review posted is taken for the operator's. A fresh reader says what each comment asks for. A
comment lowers a score, or gives back what a review finding cost when it overrules that finding.
Until it is read it counts as a change they asked for.

## Running the agent

Once per factory, register it: `af formula agent-gen singularity`. Then either:

- `af up singularity`: cycle after cycle in one session, until `af down singularity`.
- A schedule, which also survives crashes and restarts. Add to `crons` in `dispatch.json`, with the
  dispatcher running: `{"name": "singularity", "agent": "singularity", "every": "1h"}`. A wake that
  is due while a cycle is still running waits for it.

The agent may also rewrite how it works after each scheduled cycle, once the operator allows it:
`af improvement on` and `af improvement on --agent singularity`.

Each kept version becomes one issue and one pull request that closes it, from the default branch as
it is that day. The issue is labelled `agentic` and `pr-review-increment-workflow`: a dispatcher
whose `dispatch.json` has that workflow sends the pull request through review and increment, and the
next cycle waits for them to finish. It never waits for the operator, and there is no limit on open
pull requests. Merging stays with the operator, because their merge is the score: never let a merge
agent take these. Every cycle spends tokens whether or not it keeps anything.

## What it cannot do

- It is a guardrail, not a boundary. The agent runs as the same user and could edit the script or
  the ledger. The ledger is hash-chained, so an edit to a past line shows; a deleted ledger does not.
- It cannot tell a probe that tests behaviour from one that tests wording, or a claim that says more
  than its probe shows. The report prints both, side by side, for the operator.
- It protects the files that a check names, and Makefiles or package.json behind `make` or `npm`.
  It does not follow what those files call in turn. Name such files as ruler paths.
- Whoever runs it records the judges' votes. Invented votes would look real in the ledger; the
  session transcript is where to check.
- Blind means not told. When a change only adds something, a judge can often guess which version is
  newer. The question asks which one is worth owning, so that a guess does not answer it.
- The judges are AI models of one family and can share a blind spot.
- Earlier claims that were amounts are not re-measured, only claims that pass or fail.
- Only findings that a review posts in a thread, under its severity, are counted.
- Whoever runs it also passes on what the reader said about each comment. `status` prints the
  operator's words beside the points, so that a wrong reading shows.
- The cost is the agent's own. What the review and increment agents spend is theirs, in
  `af telemetry report`.
- Checks run in fresh clones: submodules and ignored files are absent unless the check fetches them.
