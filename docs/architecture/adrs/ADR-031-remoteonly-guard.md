# ADR-031: The remote-only guard refuses a tool call that would open a new pull request, and nothing else

**Status:** Accepted (operator decision, 2026-12-02)
**Date:** 2026-12-01

## Context

`af remoteonly on` turns off the opening of new pull requests for a whole factory: agents deliver on a branch
pushed to origin instead, and every other pull-request action still works. A formula step that opens a pull
request keeps running in every session launched before the switch, and an agent told by mail learns too late,
because the pull request already exists. The refusal therefore has to happen before the tool call runs, which
ADR-007 forbids a hook to do except under an enumerated exception. ADR-007's 2026-12-01 amendment grants that
exception; this record says where the decision lives, what it refuses, what it lets through, how it fails, and
what it does not cover.

## Decision

### Where the decision lives

One decision function, called from two hook commands:

- `af containment-check`, the PreToolUse hook every Bash, Write and Edit call already passes through, runs it
  as its first statement. This carries the Bash route. Because the hook resolves `af` on every call, a running
  session is guarded as soon as the new binary is installed.
- `af remoteonly guard`, a hidden command registered as a third PreToolUse entry whose matcher is
  `mcp__.*__create_pull_request`, runs the same function for MCP tools. A session picks this entry up when it
  is launched with the new settings.

The function resolves the factory root from the call's working directory, reads the mode at the moment of the
call (never a cached copy), classifies the call, records a refusal, and only then writes the PreToolUse `deny`
decision. There is exactly one place that writes that deny. When the mode does not read `on` the function
returns before classifying anything.

`af remoteonly on` refuses unless the `af` that the hook's `PATH` finds first is byte-identical to the binary
running `on`. That is the first regular file named `af` the current user may execute, searching `$HOME/go/bin`,
`$HOME/.local/bin`, `$HOME/bin`, then `PATH`. A stale earlier `af`
would otherwise run the hook without the guard while the mode reads `on`. `af remoteonly status` prints the same
check as a warning.

### What it refuses

| Route | Refused when |
|---|---|
| `pr-create` | A `gh` invocation at a command position whose first two positionals are `pr` and `create` or `new`, skipping the global `-R`/`--repo` flag and its value. `--help` and `--dry-run` make it pass |
| `pr-revert` | The same position test with `revert`; it opens a new pull request |
| `agent-task` | `gh agent-task create` (aliases `agent-tasks`, `agent`, `agents`), whose result is a pull request |
| `api-pulls` | `gh api` with method POST (explicit, or implied by a field flag or `--input`) on `repos/<owner>/<repo>/pulls` with nothing after it, relative or as an absolute `http(s)://<host>/` URL with an optional `api/v3/` |
| `graphql-create` | `gh api graphql` with an inline field value containing `createPullRequest` or `revertPullRequest` |
| `mcp-create` | A tool that is not Bash whose name starts `mcp__` and ends `__create_pull_request` |

`mcp-create` is a heuristic resting on a third-party tool name: an MCP server that names its create tool
differently is not refused.

### What passes

Everything else passes by construction: `gh pr comment|review|edit|ready|merge|close|reopen|checkout|view|list|diff|checks|lock`,
every `gh api repos/<o>/<r>/pulls/<n>/…` call, every read, every command that is not `gh`, every Write and Edit,
and every `git push`. A command that only mentions `gh pr create` (in a string, a comment, a mail body or a
`grep`) passes.

### Fallbacks, as built

| Case | What the guard does |
|---|---|
| The mode is off, absent or unrecognised | Admits, records nothing |
| The mode setting cannot be read | Admits, records `guard-error <agent> state` |
| Stdin is not a JSON payload (an empty pipe included) | Admits, records `guard-error <agent> payload` while the mode is on |
| A Bash payload without a string `command` | Admits, records `guard-error <agent> payload` |
| The lexer cannot finish, or the classifier panics | Admits, records `guard-error <agent> lex` |
| The root cannot be resolved from the call's directory | Uses `AF_ROOT` when it is set and holds an `.agentfactory` directory; otherwise admits and records nothing |
| No agent name resolves for the call | Admits; nothing can be recorded without a name |
| The `refused` line cannot be appended | Admits: a refusal which cannot be recorded becomes an admit, so `af remoteonly status` never misses one |
| The deny document cannot be written after the `refused` line was appended | The call runs, and the `refused` line describes a call that was admitted: the refusal is recorded before it is written, so that no deny ever goes out unrecorded. A write that panics also records `guard-error <agent> panic` |
| Any other panic in the decision | Admits. Once the mode has read `on`, it records `guard-error <agent> panic`; before that it records nothing, because the guard stays inert until the mode reads `on` |
| The hook command itself cannot run or exits non-zero | The harness runs the tool call; nothing af can record |

The first `guard-error` after each `on` mails the manager once (`REMOTEONLY_GUARD_DEGRADED`). The agent recorded
is the one the call's working directory resolves to, so a Bash call whose directory has drifted into another
agent's directory is recorded under that agent. A refusal stops the whole tool call: the reason tells the agent
that nothing in the command ran, to run it again without the pull-request command, and to push its branch.

### The five conditions (ADR-007, amendment of 2026-12-01)

1. No evaluator in the decision path: a string classification of the tool call and one read of the mode.
2. Fail-open on any input-resolution error, with a record where one can be written.
3. Structurally inert when the mode does not read `on`.
4. Every refusal is recorded and shown by `af remoteonly status`.
5. Scope is the opening of a new pull request only.

The guard is a guardrail against an agent following its formula, never a security boundary.
It stops an agent from opening a pull request by the routes its formulas use; it does not stop anyone who
holds the token and wants to.

### Routes the guard does not cover

- `curl`, or any other client with the token.
- A second `gh` binary called by a name the lexer does not recognise.
- A script file that contains the call.
- A command another program runs for it, such as `xargs … gh pr create` or `find -exec gh pr create`.
- A variable, a substitution, an alias, a function or a non-literal `eval` as the command word.
- A `gh api graphql -F query=@file` value: the query is in a file, not in the payload.
- An MCP or connector tool with another name.
- An MCP create tool in a session launched before the upgrade: a running session keeps the hooks it started
  with until it is restarted with `af down <agent>`, then `af up <agent>`.
- A user-scope `disableAllHooks` setting, which af never reads.
- An operator's own shell.
- A stale `af` that lands earlier on the hook's `PATH` after `af remoteonly on` succeeded: the check runs only at
  `on`, so the hook then runs that binary without the guard. `af remoteonly status` warns about it.
- A session launched before `af containment-check` was registered (2026-06-15) and never relaunched since.
- A nested `claude -p` started from a directory whose settings do not carry the guard. One started by a Bash call from an agent directory is measured by the live probe's leg (d), whose verdict the integration job log prints.

### Evidence

- **Live deny probe** (`internal/cmd/remoteonly_guard_live_probe_integration_test.go`, integration lane only). It
  runs the pinned Claude Code against a loopback stub with a fake `gh`, on a throwaway factory with the mode on,
  in four legs: (a) a Bash call made directly; (b) the same call made by a sub-agent; (c) an interactive session
  in a tmux pane; (d) a nested `claude -p` started by a Bash call. Legs (a) to (c) must each show exactly one
  refusal: the hook ran once, the deny reason reached the model, one `refused` line was written, and the fake
  `gh` never saw `pr create`. Leg (d) never fails: it logs `nested claude -p: covered` or `uncovered`, and
  `make test-integration` runs this test on its own with `-v`, so that line is in the integration job log.
- **Start-up cost** (the guard-startup proof record): `af containment-check` on a throwaway factory, N = 50 per
  mode, interleaved, on Linux aarch64 with 18 CPUs: mode off median 1.2 ms, p90 1.3 ms; mode on median 1.2 ms,
  p90 1.4 ms.
- **R-11** (a second process on every Bash call) is not applicable: the guard runs inside the hook process that
  already exists.

## Consequences

- An agent that tries to open a pull request while the mode is on is told why, in the tool result, before
  anything in the command runs.
- `af containment-check` is no longer inform-only while the mode is on. With the mode off it refuses only under
  ADR-007's later reply-signature exception, and it exits 0 on every path.
- Upgrading needs `make install` (so the hook's `af` is the new build; `af remoteonly on` refuses otherwise).
  The Bash route then covers running sessions at once; the MCP route covers a session only once it is restarted
  with `af down <agent>`, then `af up <agent>`, because `af up` rewrites a live session's settings without
  restarting it.
- The route table is the classifier's; changing it is a change to this record.

## Corpus links

- [ADR-007](ADR-007-hooks-never-block.md) — the broad rule and its enumerated exceptions
- [ADR-021](ADR-021-teardown-authority-guardrail.md) — "not a security boundary" (its 2026-12-27 amendment states what is and is not prevented), and why uncovered routes are listed
- `internal/cmd/remoteonly_guard.go` — the decision
- `internal/cmd/remoteonly_classify.go` — the route table
- `internal/cmd/containment.go` — the Bash carrier
- `internal/cmd/remoteonly.go` — the mode, its events log, and the check in `on` and `status`
