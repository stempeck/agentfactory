# ADR-033: A pull-request reply settles a review decision by reference; only the doors answer

**Status:** Proposed
**Date:** 2026-12-24

## Context

ADR-026 says every change keeps or strengthens every security control, and that a new control joins the
protected set when its decision record names it; from then on it can only be strengthened. This change adds a
way out of the operator's awaiting list that runs with nobody attached. It sits next to a control ADR-026 already
protects, `callerAuthority`, which the decision ledger's answer guard calls. So it gets its own record. ADR-021's amendment of 2026-12-27 adds a process-lineage signal to `callerAuthority`; a signal can only add "agent", so the guard is strengthened, never loosened.

A code-review question can be answered in two places: in the decision ledger, through one of its doors (the
Decisions page, or the operator's chat with an attached supervisor), or by a reply in the pull request's review
thread. The implementing agent obeys the latest reply on the thread. The ledger had no way to learn of that
reply, so the operator was asked again. On PR #877 three findings were answered on their threads, and the
supervisor noted each reply and left its question open, applying the rule written for mail. Two of the three
were later withdrawn with their replies unjudged.

Three facts constrain the design:

- The operator and every agent post under one GitHub login, so a reply's author cannot show that the operator
  wrote it.
- On PR #877 an agent's own work report (finding F-7) was the first reply in its thread and was unsigned. A rule
  that took the first reply as the answer would have closed the operator's question on the agent's word.
- Design 822 declined the same move for mail: an answer that arrives by mail is noted, and the decision stays
  open (`.designs/822/design-doc.md:1179`).

Numbering: this is 033, not 032. ADR-032 was added in `cfbe1a7e` and deleted in `0eae9f4f` (#883), and
`.designs/843/**` cites it for that other record. The ADR README says never delete an ADR, so its number is not
reused.

## Decision

### (a) A reply is a settlement, never an answer

A pull-request reply is recorded as a settlement: a ledger record that names the comment carrying the
question's answer and makes no claim about who wrote it. It is written by `af decision settle`, run by the
supervisor after it reads the reply. Only `decisionCallerDetail`'s doors
(`internal/cmd/decision_authority.go:56`) write an answer, and they are unchanged. A settled decision leaves the
awaiting list and is shown as "settled on the pull request", with the reply's link and no actor.

### (b) Why this is admissible where design 822 declined it for mail

A mail answer is what the ledger would deliver to the asker as the operator's word. A pull-request reply is
already where the implementing agent reads its answer. The settlement delivers nothing to anyone, and it claims
no author. It records where the answer is, not who gave it.

### (c) The controls protected from now on

Under ADR-026's rule, these join the protected set and can from now on only be strengthened:

- **The candidate rule's exclusions.** A comment the factory demonstrably wrote is never a candidate: a delivery
  ref, a comment whose last non-blank line is an agent signature `[agent: <name>]`, a comment linked to another
  decision, or a bot author. These four have one owner, `decision.FactoryWrite`
  (`internal/decision/candidate.go:137`). The candidate rule, `decision.SettlementCandidate` in the same file,
  also never offers a thread root or a reply that was set aside.
- **The refusal of `settle` outside the supervisor's session and operator context.** `settle` has no `--via`
  and no identity flag, so `decisionCallerDetail` refuses every agent but the supervisor
  (`internal/cmd/decision_settle.go`).
- **The fold order that puts an answer above a settlement.** A door answer always outranks a settlement, and a
  set-aside of the settling comment voids it (`internal/decision/fold.go`).
- **The refusal for kinds other than `review`.** `settle` refuses a decision that is not a review decision on a
  pull request (`internal/cmd/decision_settle.go`).

### (d) KR-3 holds by labelling

A settlement is never shown or delivered as the operator's answer: the page, the chat and the list all show it
as settled on the pull request. That labelling is what makes the rule "an agent's comment is never recorded as
the operator's answer" hold. Its intent, that an agent's comment does not close the operator's question, holds
only as far as R-1's mitigations go.

### (e) The accepted residual R-1

An agent's unsigned reply can be the candidate a settlement names. The mitigations:

- the agent signature, which the increment formulas now put on every comment they post on a pull request;
- the reply-signature guard (K17), which refuses an agent session's `gh` reply in a review thread whose body is
  written in the command without that signature ([ADR-007](ADR-007-hooks-never-block.md)'s 2026-12-24
  amendment);
- the supervisor's reading of each candidate, which sets aside a reply that reports work, asks something or is
  about something else.

The fenced reply and comment commands are pinned by a test. The DEFERRED and ESCALATED replies and the
delivery-time actions are prose, so no test reaches their signature; the guard refuses them at run time when their
body is written in the command. The operator deferred an alarm for a reply left unjudged.

What would narrow or close R-1:

- **OD-4**, answered yes (decision `af-e1f4aedf`, 2026-12-24): the reply-signature guard (K17) is built in this
  change, with its own ADR-007 exception. With it, R-1 is Low/Low and narrowed to the replies the guard cannot
  read: a body the command does not hold (a variable, a substitution, a file or stdin), `curl` and MCP tools, a
  session without `AF_ROLE`, and a hook still on an older `af` build. Each of these falls back to position,
  set-aside and the supervisor's reading.
- **OD-3**, a future, separate change (decision `af-51230a9b`; issue #893): a GitHub identity of the factory's
  own, which would make a comment's author evidence of who wrote it.

## Consequences

- A question answered on its review thread leaves the operator's list after the supervisor's next round, and the
  operator is not asked for it again.
- A door answer given after a settlement replaces it. The operator's `reopen` undoes one.
- Every comment an increment formula posts on a pull request ends with `[agent: <formula>]`. A factory still
  running older increment formulas has unsigned replies, which the supervisor's reading must set aside.
- Agents still post under the operator's login, so the ledger's record of a settlement is a reading of the pull
  request, never evidence of authorship.
- Changing a control in (c) other than to strengthen it is a change to this record.

## Corpus links

- [ADR-026](ADR-026-most-secure-way-to-run-an-agent.md) — the protected-control rule this record extends
- [ADR-003](ADR-003-no-identity-overrides.md) — why `settle` takes no identity flag
- [ADR-007](ADR-007-hooks-never-block.md) — amended (2026-12-24) with the reply-signature guard (K17)
- `internal/cmd/authority.go:75` — `callerAuthority`, the authority the doors and `settle` rest on (gains the process-lineage signal, ADR-021 Amendment 2026-12-27)
- `internal/cmd/decision_authority.go:56` — `decisionCallerDetail`, the doors
- `internal/cmd/decision_settle.go` — the verb
- `internal/decision/candidate.go` — the candidate rule and `FactoryWrite`
- `internal/cmd/reply_signature_guard.go` — the reply-signature guard (K17)
- `internal/decision/fold.go` — the fold order
- `.designs/889/design-doc.md` — the design this record states
