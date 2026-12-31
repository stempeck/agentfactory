# Using Agentfactory
**Vision: **
You have SKILLs, now turn your SKILL.md's into your autonomous workforce that can reliably execute your instruction set with context handoffs.

**Mission:**
Create an instruction set workflow (formula) with `/formula-create /path/to/your/SKILL.md` and generate an autonomous agentfactory agent from it with `af formula agent-gen name-of-your-formula` with simple steps or multi-agent coordination.

**Audience:**
This guide is the human operator's manual: the `af` commands and configuration needed to set
up and USE agentfactory. Agents and formulas are one system, so both live here. Deep guides
for the measurement, model, and token-economics subsystems, plugin repositories and integrations are split out — see [Feature Guides](#feature-guides).

## Prerequisites

- **Go 1.24+** — `go version`
- **jq** — used by quality gate hook
- **claude CLI** — optional, for quality gate evaluation (haiku)
- **tmux** — required for agent session management (`af up`, `af down`, `af attach`, `af sling`)
- **Python 3.12** — required by the in-tree MCP issue-store server that `af install --init` spawns (`python3.12 --version`)
- **af** — `make install` from the agentfactory repo (installs to `~/.local/bin/af`)
- **Formula TOML files** — for formula-driven workflows, place `.formula.toml` files in `.agentfactory/store/formulas/` (local to the project) or `~/.agentfactory/store/formulas/` (global)

## Setup container and install agentfactory alongside repo (the easy way)
1. IFF you haven't setup AgentFactory, run: `./quickdocker.sh <github-repo-path>` (the container is named `af_<owner>_<repo>`; add `--name <name>` to create another container for the same repo, named `af_<name>` (or `<name>` itself if it already starts with `af_`), and pass the same `--name` with `--web` or `--shell` to reach it later)
1a. IFF you haven't setup AgentFactory, when the above completes, run: `claude` and make sure to authenticate.
1b. The install prints the web console's loopback URL `http://127.0.0.1:<HOSTPORT>/` (and opens your browser on macOS) before dropping you into the shell. To re-open the console later, run `./quickdocker.sh <github-repo-path> --web` (add `--name <name>` for a container you named). See [`web/README.md`](web/README.md) for the web-console runbook.
2. IFF you have AgentFactory setup, run: `docker exec -it -u dev "af_ghusername_repo" bash` (`af_<name>` if you created it with `--name <name>`), then: `./quickstart.sh`
2a. To redeploy agents after that initial setup (regenerate every specialist template and re-bootstrap the factory), run `af install --agents` from your project root (e.g. `~/af/myproject`), then `af up`. Details under [Batch regeneration with `af install --agents`](#batch-regeneration-with-af-install---agents) below.
3. (optionally) enable the quality gate: `af quality on` (the `fidelity` gate is on by default and only fires when an agent is running a formula to keep it honest)

### iOS Projects

For iOS projects that need remote Mac builds:

    ./quickdocker.sh user/myiosapp --platform ios

You'll be prompted for the SSH build host (user@host). The script generates a dedicated SSH keypair, authorizes it on the build host, and copies it into the container. No pre-loaded keys or agent configuration required.
After setup, every launch path (`af up`, `af sling`, dispatch, every recycle) configures build delegation — no additional commands needed.
Note: an iOS container created without `--platform ios` must be recreated with it to use key-based auth.
For CI/automation, set `AF_BUILD_HOST_USER` and `AF_BUILD_HOST_HOST` environment variables or use `--build-host user@host` flag to skip the interactive prompt.

## The Flow (per repository)

Every repository you want agents on gets its own factory. Repeat these steps for each repo.

### 1. Initialize the factory at your project root (if not using quickstart.sh, the hard way)

```bash
cd ~/src/myproject
af install --init
```

### 2. Provision agents

```bash
af install manager
af install supervisor
```

### 3. Factory dirs are already excluded from git

No manual `.gitignore` editing is needed. `af install --init` (step 1) automatically
adds the factory-managed paths to `.git/info/exclude` under a
`# agentfactory managed paths` sentinel:

```
.agentfactory/*
.runtime/
AGENTS.md
.claude/
```

### 4. Start the factory and attach to the manager

```bash
af up                   # Start the agents in .agentfactory/startup.json (the manager and the supervisor), the dispatcher and the watchdog
af attach manager       # Attach to the manager
```

`af up` creates a worktree owned by that agent. Children dispatched from that
agent via `af sling --agent` inherit the same worktree — the parent and its
children all share a single tree.

### 5. The supervisor keeps your decisions

The supervisor is not a worker. It collects every question an agent needs you to answer into one decision ledger and delivers your answers back. There is no need to attach to it unless you want to ask it what needs you (see [Decisions](#decisions)).

### 6. Give the manager work

From the manager's Claude session, just talk to it. The manager can:
- Read and modify any file in the project (the role template injects the factory root as an absolute path)
- Broadcast to all agents: `af mail send @all -s "Status" -m "..."`
- Check for replies: `af mail inbox`
- Sling agents to do work: `af sling --agent rapid-implement "<my-github-issue-link>"`

Mail delivery is automatic — the `UserPromptSubmit` hook injects new mail on every prompt.

## Example: Setting Up myproject

```bash
cd ~/src/myproject
af install --init
af install manager
af install supervisor
af up
af attach manager
```

You're now the manager agent working on myproject.

## Quick Reference

### Agent Commands

```bash
af mail send <to> -s <subject> -m <message>   # Send mail
af mail send @all -s <subject> -m <message>    # Broadcast
af mail send <to> -s <subject> -m <message> --report-delivery  # Report whether a live session was notified
af mail inbox                                   # List unread
af mail read <id>                               # Read message
af mail reply <id> -m <message>                 # Reply
af mail delete <id>                             # Delete/acknowledge
af mail check                                   # Check for mail (exit 0/1)
af prime                                        # Re-inject identity + formula context (the SessionStart hook injects formula context only)
af root                                         # Print factory root
```

### Gate Commands

```bash
af fidelity status                                        # Toggle state, per-agent record, overrides, provenance
af fidelity off --agent <name>                            # Record an operator-scoped override for one agent
af fidelity on --agent <name>                             # Clear that agent's override
af turn evidence --transcript <path> [--format text|json] # This turn's tool-call evidence
af turn interventions --since <ts> --agent <name>         # Harness actions this turn, plus the session's standing effort reduction
af subagent-observe                                       # PostToolUse Task|Agent hook: relay the gate's recorded refusal
```

`af fidelity off` is an operator action — it is refused inside an af-managed agent session, so run it
from a host shell. The other four are hooks, not commands to run by hand. Claude Code invokes
`af turn evidence` and `af turn interventions` from the Stop hooks to build the evidence the judge
grades; `af dispatch-admit` before every `Task` launch, one of the hooks that may refuse — it returns a
`deny` telling the agent to launch sub-agents one at a time when the shared backend pool would be
oversubscribed, and otherwise, while token economics is on, may set an `Agent` launch from a step `models.json` opts in to the Haiku-class model; and `af subagent-observe` after every `Task` or `Agent` completion, where it mails a
`TOKENOMICS_DISPATCH` reminder only when the `af dispatch-admit` gate has recorded a refusal. What each
mechanism is permitted to do to a run is written down in [Token economics](USING_TOKENOMICS.md#token-economics).

### Formula Commands

```bash
af sling --formula <name> --var key=val --agent <agent>    # Instantiate a formula on an agent
af sling --formula <name> --input-digest <64 hex>          # Attest the run's on-disk inputs — see USING_TOKENOMICS.md
af sling --agent <name> "task description"                 # Dispatch a task to a specialist agent
af done                                                    # Close current formula step and advance
af done --phase-complete --gate <id>                       # Complete a gate step (session ends)
af formula agent-gen <name>                                # Generate specialist agent (template + workspace)
af formula agent-gen <name> -o                             # Dry run — print rendered CLAUDE.md to stdout
af formula agent-gen <name> --delete 
```

### Remote-only delivery

`af remoteonly on` makes every agent deliver its work on a branch on origin instead of opening a
new pull request. Everything else on pull requests keeps working: comments, reviews, edits, marking
ready, merging, closing, and pushes to a branch that already has a pull request.
`af remoteonly off` returns agents to opening pull requests.

```bash
af remoteonly on        # stop new pull requests; agents push branches instead
af remoteonly off       # agents open pull requests again
af remoteonly status    # current state, who set it and when, and what is waiting for you
```

Run `on` and `off` from a host shell, not inside an agent session. They take effect at once, for
sessions already running too, and neither edits a formula. While the mode is on, a dispatch workflow
finishes at its last phase that does not need a pull request, checks that run only on pull requests
do not run, and an improvement edit that changes pull-request text is held for you. A formula with
its own `remoteonly` input keeps working as written. This is a guardrail against accidental pull
requests, never a security boundary.

After upgrading af, re-provision with `af install --init`, which also refreshes the hook scripts and store
formulas, before the first `on`. `on` refuses until the `af` that agent hooks run is the upgraded build: put it
where the hook's `PATH` finds it first (`$HOME/go/bin`, `$HOME/.local/bin`, `$HOME/bin`, then `PATH`).
In a session started before the upgrade, an MCP tool that would open a pull request is refused only after you
stop and start that session (`af down <agent>`, then `af up <agent>`).

### Dispatch Commands & Configuration

```bash
af dispatch                          # Run one dispatch cycle (check GitHub issues, dispatch to agents)
af dispatch start [--interval 300]   # Start background dispatch polling loop
af dispatch stop                     # Stop background dispatch polling loop
af dispatch status                   # Show dispatch state and agent availability
af dispatch --dry-run                # Show what would be dispatched without acting
```

Configuration lives in `.agentfactory/dispatch.json` (created by `af install --init`). `repos` is filled in at creation with the GitHub repository your project's `origin` remote names, so `af up` starts the dispatcher with nothing to edit in the factory. Its first cycle runs at once: open issues and pull requests that already carry the trigger label are dispatched straight away. Labels are not created for you: the trigger label, and for a workflow its own label and every phase label, must already exist on the repository. If the project has no `origin` on GitHub, `repos` is left empty, the install output says so, and `af up` skips the dispatcher until you set it with `af config dispatch set`. Edit the file to change the trigger label and the label-to-agent mappings.

```json
{
  "repos": ["myorg/myrepo"],
  "trigger_label": "agentic",
  "notify_on_complete": "manager",
  "interval_seconds": 300,
  "retry_after_seconds": 1800,
  "remove_trigger_after_dispatch": true,
  "mappings": [
    {
      "labels": ["bug"],
      "source": "issue",
      "agent": "rapid-implement"
    },
    {
      "labels": ["reviewer"],
      "source": "pr",
      "agent": "ultra-review"
    },
    {
      "labels": ["incremental-fix"],
      "source": "pr",
      "agent": "rapid-increment"
    }
  ]
}
```

| Field | Required | Default | Description |
|-------|:--------:|---------|-------------|
| `repos` | Yes | your project's GitHub repository, set at install | GitHub repos to poll (e.g. `["owner/repo"]`) |
| `trigger_label` | Yes | — | Label used to query GitHub; only items with this label are fetched |
| `notify_on_complete` | No | `"manager"` | Agent to notify (via `--caller`) when dispatched work finishes; a workflow also mails it `WORKFLOW_COMPLETE: <workflow label>` when its final phase completes |
| `interval_seconds` | No | `300` | Polling interval (seconds) when running `af dispatch start` |
| `retry_after_seconds` | No | `1800` | Time (seconds) before re-dispatching the same issue if the agent has gone idle |
| `remove_trigger_after_dispatch` | No | `false` | Remove the `trigger_label` from the issue/PR after dispatching |
| `mappings[].labels` | Yes | — | Labels the item must have (AND semantics — all must match) |
| `mappings[].source` | No | `"issue"` | Resource type: `"issue"` or `"pr"` |
| `mappings[].agent` | Yes | — | Agent to dispatch when labels match |

#### Workflows (multi-phase pipelines)

A **workflow** turns a single operator-applied label into an ordered, multi-phase
pipeline: the dispatcher walks the item through each phase, slings the phase's agent,
waits for that formula instance to complete, then swaps the label to the next phase —
all autonomously, with no formula edits. Add a `workflows` array alongside `mappings`.
Each phase is just an existing **mapping label**, so `mappings[]` remains the single
source of truth for which agent runs each phase.

```json
{
  "repos": ["myorg/myrepo"],
  "trigger_label": "agentic",
  "notify_on_complete": "manager",
  "interval_seconds": 300,
  "retry_after_seconds": 1800,
  "remove_trigger_after_dispatch": true,
  "mappings": [
    {
      "labels": ["design"],
      "source": "issue",
      "agent": "design-v3"
    },
    {
      "labels": ["build"],
      "source": "issue",
      "agent": "rapid-implement"
    }
  ],
  "workflows": [
    {
      "label": "feature-workflow",
      "phases": ["design", "build"]
    }
  ]
}
```

With this config, label an issue `agentic` + `feature-workflow`: the dispatcher adds the
`design` label and slings `design-v3`; when that instance completes it swaps `design`→
`build` and slings `rapid-implement`; when the final phase completes it mails `notify_on_complete` a
`WORKFLOW_COMPLETE: feature-workflow` message, then removes the last phase label and `agentic`. The
dispatcher files that mail in-process as sender `af`. Earlier releases shelled out to `af mail send`,
which an operator-started dispatcher, having no agent identity, could not run, so the mail was never
sent. A send that fails stalls the item, and the next dispatch cycle sends it again.

| Field | Required | Default | Description |
|-------|:--------:|---------|-------------|
| `workflows[].label` | Yes | — | The operator-applied GitHub label that starts the pipeline. Must NOT equal `trigger_label` or any `mappings[].label` |
| `workflows[].phases` | Yes | — | Ordered list of existing mapping labels, one per phase. Each must resolve to an agent on the phase label **alone** (a single-label mapping), and all phases must share the same `source` |

Validation rules (enforced when the config loads): every phase must back a single-label
mapping whose agent has a formula; phases run top-to-bottom; a phase label may not equal
the `trigger_label` or the workflow's own label; and in v1 all phases of one workflow
must be the same `source` (all `issue` or all `pr`).

**A final phase that consumes a pull request.** When any mapping of the last phase's label has
`"source": "pr"`, the pipeline completes once that phase's formula is done and the item has exactly
one linked pull request that is open or merged. Approval, checks and mergeability are not read: one
GitHub account cannot approve its own pull request, and the operator's merge comes after
completion. A linked pull request closed without merging before the pipeline completes stalls the
item, mailed once like any stall; one closed after `WORKFLOW_COMPLETE` is not seen again, because
the completed item is no longer watched. An item that leaves the open set before its pipeline ends
(merged early, or closed by hand) has its workflow record dropped on a later cycle, but only when
GitHub reports closed or merged for that item when asked directly and that cycle's query for its
source succeeded below its 50-item limit; the cycle prints `drop <key>: …`, and a failed read keeps
the record. A transient `gh` error holds the item for the next cycle and prints
`hold <key>: workflow "<label>" phase "<phase>": <reason>` to stderr.

#### Crons (recurring scheduled slings)

A **cron** is an operator-owned recurring sling: on its normal polling tick the dispatcher
re-slings a named agent on a fixed cadence, with no triggering issue or PR behind it. Each
fire is a bare re-sling — the same shape as `af sling --agent <name> --bare` — so it carries
no task text and creates no assignment bead, only the `vars` the schedule declares. Cadence
belongs to the operator, so schedules live in `dispatch.json`, not in formulas. Add a `crons`
array alongside `mappings`:

```json
{
  "repos": ["myorg/myrepo"],
  "trigger_label": "agentic",
  "notify_on_complete": "manager",
  "interval_seconds": 300,
  "retry_after_seconds": 1800,
  "remove_trigger_after_dispatch": true,
  "mappings": [
    {
      "labels": ["bug"],
      "source": "issue",
      "agent": "rapid-implement"
    }
  ],
  "crons": [
    {
      "name": "daily-pr-review",
      "agent": "ultra-review",
      "every": "1d",
      "vars": {
        "pr_uri": "https://github.com/myorg/myrepo/pull/42"
      }
    },
    {
      "name": "twice-daily-increment",
      "agent": "rapid-increment",
      "every": "12h",
      "vars": {
        "pr_uri": "https://github.com/myorg/myrepo/pull/42"
      }
    }
  ]
}
```

Each schedule needs a unique `name` (its durable identity — timing state and the status row
both key off it), an `agent` that exists in `agents.json` and carries a formula, and an
`every` cadence: a positive whole number plus one unit — `m`, `h` or `d` (`30m`, `4h`, `14d`).
Put any var the target formula requires under `vars`; omit `vars` entirely for a bare wake.
Cadence is a floor rounded up to a whole `interval_seconds` tick, so `1m` under the default
300s tick fires roughly every five minutes. `af config dispatch set` validates the whole
document — agent, formula, cadence grammar and var keys — before writing, and `af dispatch
status` grows a `Schedules:` block showing each schedule's last fire and next due time.

### Adding more agents manually (not recommended. use: agent-gen or agent-gen-all.sh)

Edit `.agentfactory/agents.json` at the project root:

```json
{
  "agents": {
    "manager":    { "type": "interactive", "description": "Human-supervised agent" },
    "supervisor": { "type": "autonomous",  "description": "Decision facilitator" },
    "researcher": { "type": "autonomous",  "description": "Research and analysis agent" }
  }
}
```

Add mail groups in `.agentfactory/messaging.json`:

```json
{
  "groups": {
    "all": ["manager", "supervisor", "researcher"],
    "workers": ["researcher"]
  }
}
```

Then: `af install researcher && af up researcher`

### What the hooks do

| Hook | Trigger | Action |
|------|---------|--------|
| `SessionStart` | Session opens | Three independent entries, in the order the settings declare them: `af prime --hook` (session header, worktree block, startup directive, current formula step, checkpoint, and the economics/advisory blocks; no identity, because the harness already loaded the agent's `CLAUDE.md`), `af mail check --inject` (mail not yet delivered to this session), and `af memory check --inject` (the agent's top notes from its learnings vault). Each entry is budgeted separately because the harness replaces any single hook string over roughly 10,000 characters with a short preview, and matching hooks run in parallel, so no entry may depend on another having run. |
| `PreCompact` | Context compaction | `af compact-handoff` (interactive agents: `af compact-handoff --interactive`) — checkpoint and recycle the session. The fresh session gets its identity from `CLAUDE.md`, which the harness loads the way it does for any session, and the recycle prompt's `af prime` restores the current formula step. |
| `UserPromptSubmit` | Each prompt | `af mail check --inject` — deliver mail not yet delivered to this session |
| `PreToolUse` | Before a tool call | `af containment-check` (every `Bash`, `Write` and `Edit` call) tells the agent when a command reaches outside its worktree; while remote-only delivery is on (`af remoteonly on`), it also refuses a Bash command that would open a new pull request and tells the agent to push its branch instead. It also refuses an agent's `gh` review-thread reply whose body is written in the command without the `[agent: <role>]` signature line, and tells the agent to add it. `af remoteonly guard` refuses an MCP tool that creates a pull request (`mcp__…__create_pull_request`) while remote-only delivery is on. `af dispatch-admit` (every `Task` or `Agent` launch) refuses a sub-agent launch that would oversubscribe the shared backend pool; while token economics is on, it also sets an `Agent` launch from a step `models.json` opts in to the Haiku-class model and never refuses one for that reason ([Sub-agent model routing](USING_TOKENOMICS.md#sub-agent-model-routing)). |
| `PermissionRequest`, `Elicitation` | An MCP permission prompt or elicitation (autonomous agents only) | `af plugin guard-event permission\|elicitation` — with an integration pin present, denies the prompt (an autonomous agent has nobody to answer it) and mails `INTEGRATION_GUARD_DENIED <integration>:` once; without a pin it passes the event through. See [USING_PLUGINS.md](USING_PLUGINS.md#integrations-af-integrationtoml). |
| `Stop` | Each response | `quality-gate.sh` — haiku grades against 7 generic principles, mails verdict on failure. **Off by default** — `af quality on` (or `echo on > "$(af root)/.agentfactory/.quality-gate"`) to enable. |
| `Stop` | Each response | `fidelity-gate.sh` — haiku grades against the *current formula step's* title + description and mails a `STEP_FIDELITY` verdict on failure. Fires only while a formula is active (`.runtime/hooked_formula`). **On by default** — `af fidelity off` to disable (an operator action, refused inside an af-managed agent session); `af fidelity off --agent <name>` records a per-agent override that `af fidelity status` lists. See [Fidelity gate not running](#fidelity-gate-not-running). |

**Re-provision after upgrading the binary.** After `make install`, run `af up` (or `af install --init`) so each agent's `settings.json` is rewritten to match the new binary. A session started on stale settings — an interactive `/clear` or `--resume` in a worktree whose agent has not been relaunched — gets its SessionStart context as plain text instead of the hook's structured output. `make install`, `af up` and `af install --init` do not converge pinned tools such as gh; `./quickstart.sh`, `af install --agents` and `af plugin install` do.

### Step descriptions and the per-string cap

The harness replaces any single SessionStart hook string longer than roughly 10,000 characters with
a short preview. Mail and memory are budgeted under that cap, but `af prime --hook` embeds the
current formula step's `description` verbatim, so a step description that pushes it over the cap
never reaches the session at SessionStart — only the `af prime` an agent runs itself delivers it
whole. Keep step descriptions short enough to fit.

### Continuous improvement hook

On a qualifying final `af done`, af can keep the just-finished agent's session alive and hand it an `/improve-agent` instruction so it refines its **own** formula from that session's learnings before the session tears down. This hook fires from `af done` — **not** a Claude `Stop` hook — so it lives here rather than in the hook table above.

**AND-gated, off by default.** The hook fires for an agent only when **both** toggles are on:

- the **factory** toggle — `.agentfactory/.improvement-hook` reads `on` (set with `af improvement on`), **and**
- that **agent's** `continuous_improvement` flag in `agents.json` is true (set with `af improvement on --agent <name>`).

Unlike the fidelity gate, `.improvement-hook` is **never** seeded by `af install --init` — absent means off, so the whole capability stays inert until an operator explicitly enables both sides. `af improvement` (no args) prints the factory line, a per-agent effective (AND) table, and any pending sessions.

**What fires, and what it does.** When both toggles are on and the finishing `af done` was dispatched (`.runtime/formula_caller` is set), af keeps the session alive and hands it the `/improve-agent` instruction. The agent edits its formula at `<factory-root>/.agentfactory/store/formulas/<agent>.formula.toml` — the factory root, never a worktree copy — then runs `af improvement complete`, which validates the edited formula, mails a `changed/unchanged` + `passed/FAILED` verdict to the caller, and finishes the deferred teardown.

**Promotion is the human's responsibility.** The improvement self-edit lands in the factory root's store formula (`<factory-root>/.agentfactory/store/formulas/<agent>.formula.toml`); to promote and install it, run `af install --agents`.

### Directory layout (after setup)

```
~/af/myproject/                  # Agent Factory root = project root
  .agentfactory/
    factory.json                 # Root marker
    agents.json                  # Role registry
    messaging.json               # Groups
    dispatch.json                # GitHub dispatch configuration
    agents/
      manager/
        CLAUDE.md                # Role template
        .claude/settings.json    # Hooks
        .agent-checkpoint.json   # Crash recovery (created at runtime by af prime, gitignored)
        .runtime/                # Formula execution state (created at runtime, gitignored)
          hooked_formula         # Current formula instance bead ID
          formula_caller         # Who dispatched this formula
          session_id             # Current Claude session ID
          dispatched             # Dispatch marker (present if dispatched via af sling --agent)
          worktree_id            # Worktree ID (if agent runs in a worktree)
          worktree_owner         # Ownership flag (if this agent owns the worktree)
      supervisor/
        CLAUDE.md
        .claude/settings.json
        .agent-checkpoint.json
        .runtime/
    memory/                      # Agent learnings vault — plain Markdown, outside every
      manager/                   # directory a teardown destroys, gitignored
        2026-08-15T1204Z-flaky-probe.md
        index.md                 # Derived summary, rebuilt on every write
      supervisor/
  .agentfactory/hooks/
    quality-gate.sh
    quality-gate-prompt.txt
    fidelity-gate.sh
    fidelity-gate-prompt.txt
  .agentfactory/store/
    ...                          # Issue store (SQLite)
    formulas/                    # Formula TOML files
      investigate.formula.toml
      factoryworker.formula.toml
      ...
  ... your project source ...
```

## Formula-Driven Workflows

Formulas are TOML files that define multi-step workflows with DAG dependencies. Instead of ad-hoc instructions, a formula encodes the full execution plan — steps, ordering, variables, and gates — in a declarative file.

### The Three-Way Architecture

1. **Agent `.md`** — thin persona shell (identity, startup protocol, which commands to run)
2. **Formula `.toml`** — workflow logic (steps, dependencies, variables, gates)
3. **`af` runtime** — bridges the two (instantiates steps as beads, injects context, tracks progress)

The agent doesn't need to know the full workflow. It runs `af prime` to get its current step, executes it, runs `af done` to advance, and repeats.

### Formula Types

| Type | Structure | Use Case |
|------|-----------|----------|
| `workflow` | Sequential steps with DAG dependencies | Most common — multi-step tasks |
| `convoy` | Parallel legs with synthesis | Parallel analysis (e.g., code review) |
| `expansion` | Template-based step generation | Repeating patterns across inputs |
| `aspect` | Multi-aspect parallel analysis | Specialized parallel investigation |

### Basic Flow (an agent typically utilizes)

```bash
# 1. Instantiate the formula (creates step beads with DAG deps)
af sling --formula investigate --var issue=ag-xyz --agent researcher

# 2. Cycle to a clean session (prevents pre-sling context from contaminating step execution)
af handoff

# 3. Agent loads step context (automatic at SessionStart; manual refresh anytime)
af prime
# Output: formula name, progress (Step 2 of 8), current step instructions, gate warnings

# 4. Agent executes the step instructions, then advances
af done
# Output: "Next step: Run tests and verify coverage"

# 5. Repeat steps 3-4 until all steps complete
# On final step: af done sends WORK_DONE mail to the dispatcher
```

### Minimal Formula Example

```toml
formula = "deploy-check"
description = "Verify deployment readiness"
version = 1

[vars]
[vars.environment]
description = "Target environment"
required = true
source = "cli"

[[steps]]
id = "check-config"
title = "Validate configuration"
description = """
Verify that config files for {{environment}} exist and are valid.
Run: validate-config --env {{environment}}
"""

[[steps]]
id = "run-smoke"
title = "Run smoke tests"
needs = ["check-config"]
description = """
Execute smoke test suite against {{environment}}.
Run: gt test --smoke --env {{environment}}
"""

[[steps]]
id = "report"
title = "Generate readiness report"
needs = ["run-smoke"]
description = """
Summarize results and mail the dispatcher.
"""
```

Steps execute in dependency order (`needs`). Variables (`{{environment}}`) are substituted at instantiation time from `--var` flags. The `source` field controls where variable values come from: `cli` (from `--var`), `env` (environment variable), `literal` (hardcoded in TOML), `hook_bead` (the hooked bead's ID), `bead_title` (the hooked bead's title), `bead_description` (the hooked bead's description), or `deferred` (resolved later — excluded from the initial resolved map).

### Gate Steps

Some steps have a **gate** — a structural interlock that prevents the step from closing until an external condition is met (e.g., approval, external dependency).

When an agent hits a gate step it will:

1. Complete the work described in the step (push code, send review request, etc.)
2. Run `af done --phase-complete --gate <gate-id>`
3. Session ends. A fresh agent is dispatched when the gate resolves.

The agent does NOT poll or wait in a loop. The gate mechanism handles the waiting externally.

### Formula File Locations

- **Project-local:** `.agentfactory/store/formulas/<name>.formula.toml` (in the project repo)
- **Global:** `~/.agentfactory/store/formulas/<name>.formula.toml` (shared across projects)

The `af sling` command searches both locations.

### Runtime State

Runtime state lives in the agent's `.runtime/` directory:

| File | Written by | Purpose |
|------|-----------|---------|
| `hooked_formula` | `af sling` | Bead ID of the current formula instance |
| `formula_caller` | `af sling` | Address of who dispatched the formula (for WORK_DONE mail) |
| `integration_bindings` | `af sling`, `af up` | The integration pin: the snapshots the formula's integrations were admitted against. Every launch and respawn of the instance binds these snapshots, not a later install |
| `session_id` | `af prime --hook` | Claude session ID (persisted at SessionStart) |
| `mail_delivered` | `af mail check --inject` | per-session delivered mail ids (deleting the file re-delivers everything once — fail-open) |

This state enables crash recovery: when an agent restarts, `af prime` reads the
hooked formula ID and resumes from the last unclosed step.

## Formula Succession

When you run `af sling --formula <name>` in a workspace that already has an active
formula (`.runtime/hooked_formula` exists), sling refuses with an error:

```
prior formula <instance-id> is still active; use --reset to clean runtime state and re-sling
```

This prevents accidentally overwriting a running formula's state. The prior formula
may be abandoned (the agent crashed, was stopped, or the operator moved on) — but
sling cannot distinguish "abandoned" from "actively running," so it always errors.

### Resolving with --reset

Pass `--reset` to clean the stale runtime state and proceed:

```bash
af sling --formula my-workflow --var issue=bd-42 --agent researcher --reset
```

`--reset` removes:
- The entire `.runtime/` directory (including `hooked_formula`, `formula_caller`, `dispatched`, `session_id`, and any other runtime state)
- The entire `.agent-checkpoint.json` file (all crash-recovery state, not just the formula reference)

In the dispatch path (`af sling --agent`), `--reset` additionally removes:
- The agent's tmux session (if running)
- The agent's worktree (if present)

After cleanup, sling proceeds normally — instantiating the new formula fresh.

### Factory teardown is operator-only

Factory-wide teardown is an **operator action**. The commands that stop the whole
factory — `af down` with no target, `af down --all`, `af down --reset`,
`af install --agents`, and `af dispatch stop` — refuse when they are run from
inside an af-managed agent session (including the interactive manager).

Scoped `af down <agent>` is authorized in **three tiers**, all narrower than
factory-wide teardown:

- **self** — an agent may always stop its own session;
- **dispatcher-scoped** — an agent may stop a **specialist it dispatched**
  (`af down <that-agent>`);
- **manager-scoped** — the interactive manager may stop an autonomous worker
  specialist **whether or not it dispatched it**, so the human can direct fleet
  teardown through the manager in a crisis.

A granted tier covers `--reset` on its targets too: whoever may `af down <agent>`
may also `af down <agent> --reset`. This is the same stop + state-reclamation
authority that `af sling --agent <agent> --reset` already carries — the two
commands share one authority model. Only the factory-wide shapes (bare `af down`,
`--all`, `--reset` with no target) are operator-only.

**`af down --reset` (factory-wide) KILLS all worktrees and CLOSES all beads.** Run it from a
host shell, and only when you are completely done and want to clean up all state and start
fresh. `af down <agent-name> --reset` more safely tears down one specific agent and closes
its associated beads/worktree.

**"Agent-class" is scoped to factory-wide teardown only.** The manager is
agent-class **for factory-wide teardown** — a bare `af down` / `--all` / `--reset`
typed into its Claude pane is refused and redirected here — but it holds the
manager-scoped tier above for a single named worker. Run factory-wide teardown
from a host shell (or any non-af context); that is where `af down --all` and
friends actually run.

**Crisis workflow.** To stop a runaway or orphaned worker, have the manager run the
scoped `af down <worker>`; to also reclaim that worker's state (worktree + beads),
the scoped `af down <worker> --reset` — the same tier grants both.

**Manager: verify teardown requests independently.** A mailed "stop agent X" request
is a *request*, not authorization. Before acting, confirm the target and its state
yourself with `af agents list` — the confused-deputy risk is that a forged or
mistaken mail directs a stop you would not otherwise make.

An agent that attempts a factory-wide teardown sees a refusal message directing it to skip
the step and tell its operator. Commands run from your own shell are not affected. A stop
acts only on the factory it is run in: a session of another factory on the same machine
that has the same name is left running, and the stop says so. This is a guardrail against
accidental invocation, not a security boundary.

### Dispatch path

`af sling --agent <specialist> "task"` replaces any prior formula on that agent without the
succession error: dispatch implies intent to replace.

### Input bridging

When you dispatch with `af sling --agent <name> "text"`, the quoted text is automatically assigned to the formula's single unsatisfied required input. If the formula has multiple required inputs, use `--var` to satisfy all but one — the remaining one receives the text.

```bash
# Single required input — text fills it automatically
af sling --agent plan "https://github.com/org/repo/issues/42"

# Multiple required inputs — satisfy all but one with --var
af sling --agent engineer --var outline_path=implementation_plan_outline.md "factoryworker"
```

If multiple required inputs are unsatisfied and no `--var` flags are provided, the command errors listing which inputs need `--var` flags.

### No interactive prompt

Sling never prompts for confirmation (y/N). When it cannot proceed, it errors.

## Generating Specialist Agents from Formulas

A generic autonomous agent can execute any formula, but it has a problem: when Claude's context fills up and compresses, the session recycles and comes back holding the generic identity the harness reloads from `CLAUDE.md` — which knows nothing about the formula. The agent forgets its sling command, step structure, gate protocol, and behavioral discipline. It stalls.

`af formula agent-gen` solves this by creating a **specialist agent** — one whose identity IS the formula. The agent's role template contains the full operational playbook (sling command, step structure, gate protocol, behavioral discipline) plus standard agent capabilities (mail, startup, constraints). That template is rendered into the agent's own `CLAUDE.md`, which the harness reloads after every compression, so the agent never forgets what it is or how to work.

### When to create a specialist

- **Do create one** when a formula will be executed repeatedly, has complex behavioral discipline, or runs long enough to hit context compression.
- **Don't bother** for one-off formulas or short workflows that complete in a single context window. A generic autonomous agent works fine for those — `af prime` automatically injects formula context.

### How it works

```bash
# 1. Generate the specialist agent (writes template + provisions workspace)
af formula agent-gen investigate

# 2. Rebuild the binary so the next identity render uses the new template
make build

# 3. Start the agent
af up investigate
```

Or, generate and rebuild in one step with `--build`:

```bash
af formula agent-gen investigate --build
af up investigate
```

Step 1 does four things:
- Writes a Go template to `internal/templates/roles/investigate.md.tmpl` — the formula's identity baked into the template system
- Renders that template to `.agentfactory/agents/investigate/CLAUDE.md` — the workspace is immediately usable
- Writes `.agentfactory/agents/investigate/.claude/settings.json` — hooks for formula-step context, mail delivery, memory delivery, and quality gate
- Registers the agent in `.agentfactory/agents.json` with its formula name

Step 2 compiles the template into the `af` binary. The identity render reads templates from the binary, not from disk, so skipping this step makes the next re-render fall back to `autonomous.md.tmpl`.

Step 3 starts the agent with its specialist `CLAUDE.md`; the SessionStart hook adds the current formula step on top of it.

### What the specialist knows (and doesn't)

The specialist template gives the agent **procedural identity** — what it is and how it works:
- Its sling command with the correct formula name, required `[inputs]` as `--var` flags, and required CLI-sourced `[vars]` as `--var` flags. Non-CLI variables (e.g., `hook_bead`, `deferred`, `env`) are excluded from the sling command but listed in the Variables table so the agent knows they exist
- The full step structure (step table, gate markers)
- Gate protocol (if the formula has gates)
- Behavioral discipline (the formula's `description` field, verbatim)
- Standard agent capabilities (mail protocol, startup protocol, constraints)

The template does NOT contain **operational state** — which step the agent is on right now. That comes from `af prime` at every session start, including the fresh session a PreCompact recycle opens. No manual command is needed.

### Dry run

Preview the rendered CLAUDE.md without provisioning:

```bash
af formula agent-gen investigate -o
```

### Name override

Create a specialist with a different name than the formula:

```bash
af formula agent-gen investigate --name detective
```

This creates `.agentfactory/agents/detective/` workspace and `detective.md.tmpl` template, but the sling command still references the `investigate` formula.

### Source tree and build flags

`--af-src` overrides where the template `.md.tmpl` file is written. Resolution chain: `--af-src` flag > `AF_SOURCE_ROOT` environment variable > compiled source root > factory root fallback.

```bash
af formula agent-gen my-agent --af-src ~/projects/agentfactory
```

`--build` runs `make install` after writing the template, so the new template is compiled into the binary immediately.

```bash
af formula agent-gen my-agent --build
```

Neither flag is needed with `agent-gen-all.sh`, which handles source resolution and does a single build at the end.

### Creating a new agent

Paths assume: AF source at `~/projects/agentfactory`, target project at `~/af/myproject`.

```bash
# 1. Create the formula from a skill (writes to .agentfactory/store/formulas/my-agent.formula.toml)
cd ~/af/myproject
claude -p "/formula-create /path/to/my-agent-SKILL.md"

# 2. Generate the agent and rebuild in one step
af formula agent-gen my-agent --af-src ~/projects/agentfactory --build

# 3. Promote the formula TOML to ship with agentfactory
cp .agentfactory/store/formulas/my-agent.formula.toml ~/projects/agentfactory/internal/cmd/install_formulas/

# 4. Start the agent
af up my-agent
```

Step 2 writes the template directly to the AF source tree (`--af-src`) and rebuilds the binary (`--build`). The agent functions immediately via its workspace CLAUDE.md even before the rebuild completes — `--build` ensures the next identity re-render uses the specialist template instead of falling back to `autonomous.md.tmpl`.

Step 3 is the reverse flow: promoting the formula TOML to ship with agentfactory. The template is already in the AF source tree from step 2 thanks to `--af-src`.

### Batch regeneration with `af install --agents`

Regenerates all specialist agents from promoted formulas and re-bootstraps the factory in one command. Run from the **main project checkout** (not a worktree — `af install --agents` refuses to run from one), e.g. `~/af/myproject`:

```bash
cd ~/af/myproject
af install --agents
af up
```

`af install --agents` runs **both** scripts in order — `agent-gen-all.sh` (regenerate every specialist template + rebuild) **then** `quickstart.sh` (full bootstrap) — non-interactively. It operates on an **already-initialized factory**: `agent-gen-all.sh` runs first and aborts if `.agentfactory/store/formulas/` is absent, so for a first-time / cold-start setup run `quickdocker.sh` / `quickstart.sh` first (see the setup section above) — it is the *same command at both moments*.

**Agents are stopped during regeneration — run `af up` to restart them.** The wrapped `agent-gen-all.sh` runs `af down --all` and nothing restarts the agents, so even on full success they are left down; once `af install --agents` finishes you bring them back up with `af up`.

**Customer formulas are safe — with one rule.** The redeploy loop is data-safe for **new** customer formulas (those not in the AF source's `internal/cmd/install_formulas/` are preserved). But **edits to shipped formulas must be made (and promoted) in `internal/cmd/install_formulas/`** — otherwise the `-nt` sync overwrites your edits with the AF source copy on the next redeploy.

**About `--no-build`.** It skips only the rebuild inside `agent-gen-all.sh`; `quickstart.sh` always rebuilds and reinstalls the `af` binary, so every successful `af install --agents` lands a fresh binary either way.

**Bootstrap options.** `--litellm` also sets up the gateway for running agents on OpenAI models (see `USING_LITELLM.md`); it asks for your OpenAI API key the first time and reuses the stored key on later runs. `--litellm-auth=<api-key|codex-subscription>` picks the gateway's upstream-auth mode (default `api-key`) and requires `--litellm`. In `codex-subscription` mode the bootstrap authenticates your ChatGPT subscription in one command: after a consent prompt (it will INSTALL the Codex CLI; asked only when `codex` is absent), it installs `codex` at the pinned `CODEX_VERSION` (a `codex` already present is converged to that version instead) and runs `codex login --device-auth` for you; see `USING_LITELLM.md`'s Subscription mode section for details. `--no-telemetry` skips installing the telemetry backend and turns recording off (a backend that is already installed is still kept at its pinned `OPENOBSERVE_VERSION`); without it, a successful redeploy turns recording **on**. Every redeploy resets recording to match the flag — even if you toggled it by hand with `af telemetry` in between, so keep passing `--no-telemetry` on redeploys if you want it to stay off.

**Every run converges what is installed.** Every run of `./quickstart.sh`, `af install --agents` or `af plugin install` converges each installed component to its pin: the Ubuntu security pocket, Node.js, gh, Go, Claude Code, Playwright, the Codex CLI, OpenObserve and both Python locks (Go and Playwright on Linux only). Each component's row — pin, installed version, result — is written to `.runtime/bootstrap/convergence.json` and printed as a table. A `required` component that did not converge makes the run exit 1 at the end, after every other component was attempted; Playwright is the one optional component, so its failure is a warning. `./quickstart.sh --check` is a read-only drift report: it installs nothing and exits 1 when any component is off its pin. When a run changed Python packages or system libraries it ends with a reminder to run `af down && af up`, because running sessions keep the old code until they restart.

**Changes outside your home directory.** With root or passwordless `sudo`, a converging run also changes three machine-wide things. Once the pinned gh answers, the image's apt gh package is removed and `/usr/local/bin/gh` links the pinned build (an existing file there is left alone), so callers that use the image PATH still find a gh; a run as root takes `/usr/bin/gh` from every user, and the link points into root's home, which other users usually cannot read. The image's github-cli apt source is renamed with a `.disabled` suffix, because gh no longer comes from apt and that dead index would otherwise fail `apt-get update` whenever its host is down; a source file that also lists another repository stays enabled, with a warning. A managed-settings drop-in at `/etc/claude-code/managed-settings.d/agentfactory.json` turns Claude Code auto-update off for every session on the machine, so none moves off the pinned release.

**Egress.** A converging run downloads, so the container needs egress to the Ubuntu mirror configured under `/etc/apt/sources.list.d/`, `deb.nodesource.com`, `go.dev`, `github.com`, `downloads.claude.ai`, `claude.ai`, `downloads.openobserve.ai`, PyPI, the npm registry and the Go module proxy; Playwright's browser download (`cdn.playwright.dev`) is needed only for its optional row. A re-run without egress exits 1 at the end even on a container that has already converged, because the security-pocket check needs a fresh `apt-get update`; restore egress and re-run.

**Not transactional.** A mid-run failure can leave agents down and the factory half-regenerated, so check the exit code and the end state. To confirm a redeploy end-to-end, run `af up`, dispatch work with `af sling`, and confirm an agent produces a PR using its current identity.

## Decisions

When an agent needs you to choose, the question goes to the supervisor's decision ledger.

- Open the **Decisions page** in the web console to see every open question, with its options, and answer or ask for a rephrase there.
- Or run `af attach supervisor` and ask "what needs me?". Answer in that chat; the supervisor quotes the question and the option you chose, records it, and delivers it to the agent or document that asked.
- A question raised in a pull-request review thread can also be answered where it was asked: reply in the thread. The supervisor reads the reply on its next check, about every 15 minutes, and takes the question off your list; the Decisions page then shows it as settled on the pull request, with a link to the reply. If it is still listed after that, answer it on the Decisions page. An answer you give on the Decisions page or in the chat is posted on the pull request.
- The supervisor never takes formula work. Do not sling a formula onto it; dispatch work to another agent.
- Upgrading an existing factory: add `"supervisor"` to the `agents` list in `.agentfactory/startup.json`, set the supervisor's `description` in `.agentfactory/agents.json` to `Decision facilitator: keeps the operator's decision ledger and delivers the operator's answers; takes no formula work`, then run `af down --all` and `af up`. A running watchdog keeps its old code until it is restarted. After upgrading `af`, restart the supervisor (`af down supervisor`, then `af up supervisor`) so that it follows its current instructions.

## Important: One Factory Per Repo

Each repository is its own independent factory. Agents in `~/src/myproject/.agentfactory/agents/manager/` cannot mail agents in `~/src/mysecondproject/.agentfactory/agents/supervisor/` — they have separate mail stores. If you have 5 repos, you run `af install --init` in each one.

You can run more than one factory for the same repository (`./quickdocker.sh <github-repo-path> --name <name>`). They share its issues, branches and pull requests, and each one's install lists the repository in `repos`, so each one's `af up` starts a dispatcher. Let only one of them dispatch: in every other factory, once `af install --agents` has run there and before you run `af up`, turn the dispatcher off from the factory root with `jq '.start_dispatch = false' .agentfactory/startup.json | af config startup set`, or both will dispatch the same issue. The command sends the whole file back because `af config startup set` replaces all of `startup.json`. If that factory's dispatcher is already running, stop it with `af dispatch stop`, and do not run `af dispatch` by hand there.

## Feature Guides

Deep guides for the factory's measurement, model, and token-economics subsystems, plugin repositories and integrations live beside this one:

- [USING_TELEMETRY.md](USING_TELEMETRY.md) — run measurement: the telemetry backend, its dashboards, and the session statusline; and the cost figures `af telemetry report` reads from local records — tokens, time and dollars per step, run, agent and model
- [USING_RECOVERY.md](USING_RECOVERY.md) — the watchdog, context-exhaustion recovery, and the step-context ladder
- [USING_MEMORY.md](USING_MEMORY.md) — the per-agent memory vault: what survives teardown, export/import, host mounts
- [USING_MODELS.md](USING_MODELS.md) — model profiles and classes (`.agentfactory/models.json`)
- [USING_LITELLM.md](USING_LITELLM.md) — running agents on non-Anthropic models through a gateway
- [USING_TOKENOMICS.md](USING_TOKENOMICS.md) — the af tokenomics behavior contract: the `capacity` and `efficiency` objectives, guarantees, permitted interventions, per-mechanism records, and how an improvement is proven
- [USING_PLUGINS.md](USING_PLUGINS.md) — plugin repositories: installing third-party specialist agents and integrations with `af plugin list|install|verify|acquire|check|remove`, and keeping them updated
- [USING_INTEGRATIONS.md](USING_INTEGRATIONS.md) — third-party tools (hooks, MCP, services) bound per formula or factory-wide
- [USING_ADVISORYLOOPS.md](USING_ADVISORYLOOPS.md) — the advisory healing loop: a red `advisory-decay` run files issues that a three-phase dispatcher workflow heals into pull requests
- [web/README.md](web/README.md) — the optional web console

## Troubleshooting

### "not in an agentfactory workspace"

You're not under a directory containing `.agentfactory/factory.json`. Run `af install --init` at the project root first.

### "agent X not found in agents.json"

The directory name must match a key in `.agentfactory/agents.json`. Add the agent there, then `af install <name>`.

### "identity lock" warning

Another session is running as this agent. Lock is PID-based and stale-safe — dead sessions release automatically.

### Quality gate not running

The quality gate is OFF by default. Create `<factory-root>/.agentfactory/.quality-gate` containing `on` (or run `af quality on`) to enable it. Also requires `claude`, `jq`, and `af` on PATH — exits silently if missing (non-fatal). Check: `which claude && which jq && which af`. WARNING: Quality gate can be very noisy because it catches every mis-step claude takes, which happens surprisingly often.

### Fidelity gate not running

Start with `af fidelity status`: it reports whether the gate is on, which agents have an override recorded, what each agent's run record has counted, and who last moved the switch. The gate is ON by default (`af install --init` creates `.agentfactory/.fidelity-gate` containing "on"); `af fidelity off` disables it. Every toggle write is logged to `.agentfactory/.fidelity-gate.log` as `ts actor source state`, where `source` is `cli`, `af-up` or `install`; only a hand-edited toggle file leaves no trace. A per-agent override (`af fidelity off --agent <name>`) is a recorded operator decision, not a mute — it is never the reason a gate is not firing. The gate also requires `claude`, `jq` and `af` on PATH, and only fires while a formula is active in the agent's working directory (`af step current --json` should show `state == "ready"`). It is much less noisy than the quality gate because it only fires when claude fails to follow a formula step.

### Improvement hook not firing

The continuous-improvement hook is AND-gated and OFF by default. If a finished agent never receives its `/improve-agent` instruction, run `af improvement` and confirm the factory line reads `on` and the agent's row shows `effective: fires` (both `af improvement on` and `af improvement on --agent <name>`; a fresh factory is always off). The hook fires only on a dispatched `WORK_DONE` `af done` (needs a non-empty `.runtime/formula_caller`), the store formula `<factory-root>/.agentfactory/store/formulas/<agent>.formula.toml` must exist (check the factory root, not a worktree copy — a worktree's git-tracked duplicate always exists and tells you nothing), and it won't re-fire while `.runtime/improvement_pending` is pending (run `af improvement complete` to clear). A stale session that never completed is auto-reaped only for agents in `startup.json`'s `watchdog_agents`; otherwise run `af improvement complete` yourself.

### Agent can't see project files

Agent working directory is `<project>/.agentfactory/agents/<agent-name>/`. The role template injects the factory root and working directory as absolute paths.

### Mouse wheel scrolls the pane history, and I can't select text by dragging

This is expected. Agent sessions keep their earlier output as tmux pane history, and they are
started with tmux `mouse on`, so the wheel scrolls that history in tmux copy-mode instead of being
translated into arrow keys by the outer terminal. Scroll back down to the bottom, or press `q`, to
return to the live view. The trade-off is that `mouse on` captures click-drag, so a normal drag no
longer makes a native terminal text selection. **To select/copy text the usual way, hold `Shift`
while you click and drag** — this bypasses tmux's mouse handling and gives you your terminal's
native selection. (If you ever attach and the wheel does *not* scroll, check the session:
`tmux show-options -t af-<agent> -v mouse` should report `on`; `af up` also prints a `warning:` to
stderr if the option failed to apply.)

### Which endpoint/model/telemetry is this agent running with?

Read the running claude process, not tmux. Every configuration value (model, endpoint, telemetry, effort,
git identity, build host) rides the launch line into the process. The tmux session environment carries only the
agent's identity (`AF_ROOT AF_ROLE AF_ACTOR AF_WORKTREE AF_WORKTREE_ID`), so `tmux show-environment` shows no
configuration at all:

```bash
tr '\0' '\n' < /proc/$(ps -o tpgid= -p $(tmux display -p -t af-<agent> '#{pane_pid}') | tr -d ' ')/environ \
  | grep -E '^(ANTHROPIC_|OTEL_|AF_BUILD_|AF_EFFORT_|GIT_AUTHOR_)' \
  | sed -E 's/^((ANTHROPIC_AUTH_TOKEN|ANTHROPIC_API_KEY|OTEL_EXPORTER_OTLP_HEADERS)=).*/\1<redacted>/'
```

The process holds `file:` secret references already dereferenced, which is why the last line redacts them.
`af config models check` tests the profile and the harness window.

### Which integrations is this agent running with?

Run `af prime` in the agent's session: it prints one line per integration its formula instance pinned (`ok`,
`check failed at <time>`, `not bound …` or `skipped (optional): …`). The pin itself is
`.runtime/integration_bindings` in the agent dir, and `af plugin list --json` shows each installed integration's
snapshot and last check. A factory-scope integration is bound to every agent, whatever its
formula declares. The integrations guide, `USING_INTEGRATIONS.md`, has the full read.

### Disclaimer
The contributors to this project take no responsibility for your agent (or their respective LLMs) actions.

Good luck, and enjoy your Factory of Agents!