# agentfactory — multi-agent orchestration for Claude Code

**Turn your `SKILL.md` files into an autonomous agent workforce.** agentfactory is a
multi-agent orchestration CLI that runs Claude Code agents through declarative TOML
workflows — with crash recovery, context re-injection, and inter-agent mail built in.

[![CI](https://github.com/stempeck/agentfactory/actions/workflows/test.yml/badge.svg)](https://github.com/stempeck/agentfactory/actions/workflows/test.yml)
[![Go](https://img.shields.io/github/go-mod/go-version/stempeck/agentfactory)](go.mod)
[![License: AGPL-3.0](https://img.shields.io/github/license/stempeck/agentfactory)](LICENSE)
[![Release](https://img.shields.io/github/v/release/stempeck/agentfactory)](https://github.com/stempeck/agentfactory/releases)

## Why agentfactory

Long-running LLM agents fail in predictable ways. Give an agent a list of steps and at some
point it will improvise — skip a step, substitute a heuristic, and keep going. Recency bias
means whatever entered the context last dominates what the agent does next. When the context
window fills and gets compressed, the agent quietly loses its identity, its place in the
workflow, or both. And when a session crashes mid-task, there is usually nothing to recover:
the plan lived inside the conversation.

Skills (`SKILL.md` files) capture *what you know*, but a skill alone can't hold an agent to a
workflow — the agent needs a harness. agentfactory separates the two concerns: **personas**
stay thin (identity, startup protocol, available commands), while **workflows live in
formulas** — declarative TOML files with steps, DAG dependencies, variables, and quality
gates. The `af` runtime bridges them: it instantiates a formula into trackable work items,
re-injects identity and the current step on every prompt (surviving context compression),
checkpoints progress so a crashed agent resumes where it stopped, and gives agents a mail
system to coordinate multi-agent work.

## Architecture

```mermaid
flowchart LR
    S["SKILL.md<br/>what you know"] -- "/formula-create" --> F["formula.toml<br/>steps · DAG deps · vars · gates"]
    F -- "af formula agent-gen" --> A["agent workspace<br/>thin persona + hooks"]
    A -- "af up" --> T["tmux session<br/>running Claude Code"]
    T -- "af prime<br/>context re-injection" --> T
    T -- "af done<br/>step advancement" --> F
    T <-- "af mail" --> M[("inter-agent<br/>mail")]
    T -- crash --> C["checkpoint<br/>resume on restart"] --> T
```

Three layers:

1. **Agent templates** (`.md.tmpl`) — thin persona shells: identity, startup protocol, commands
2. **Formulas** (`.formula.toml`) — declarative workflows: steps, DAG dependencies, variables, gates
3. **`af` runtime** — instantiates formulas as work items, injects context via `af prime`, tracks progress via `af done`

Agents don't need to know their full workflow. They run `af prime` to get the current step,
execute it, run `af done` to advance, and repeat. On context compression, `af prime`
re-injects identity and step context automatically. Deeper reading:
[formulas reference](docs/formulas.md) · [agent lifecycle](docs/agent-lifecycle.md) ·
[recovery model](docs/recovery-model.md) · [architecture corpus](docs/architecture/overview.md).

## How it compares

| | Workflow definition | Execution substrate | Crash / context-loss recovery |
|---|---|---|---|
| **agentfactory** | Declarative TOML DAGs, separate from personas | Claude Code sessions in tmux — inspectable, attachable | First-class: checkpoints, `af prime` re-injection, and automatic context-exhaustion recovery |
| **LangGraph** | Graphs built in Python/JS application code | Your app process calling model APIs | Checkpointing available; you build the harness |
| **CrewAI** | Role/task definitions in Python code | Your app process calling model APIs | Not a core concern; retries at task level |
| **Claude Code subagents** | Prompts inside one session | In-session fan-out | None — subagent state dies with the session |

Honest scope: agentfactory orchestrates **Claude Code** specifically — it is not a
model-agnostic framework. If you want programmatic graphs inside a Python app, LangGraph is
the better fit. If you live in Claude Code and want autonomous, restartable, coordinated
agents driven by workflows you can diff and review, that's what this is for.

## Security & reproducible installs

agentfactory runs autonomous agents unattended, holding your credentials, so its security is
your repository's security. By accepted architecture decision
([ADR-026](docs/architecture/adrs/ADR-026-most-secure-way-to-run-an-agent.md)), every change
keeps or strengthens every security control — a capability that cannot be built without
weakening one is not built.

**Reproducible, integrity-verified installs.** Bootstrap is a *convergence*: every run of
`quickstart.sh` or `af install --agents` brings each installed component to its pinned version
and verifies its integrity before use — `sha256`/`sha512` digests for the downloaded toolchains
(Claude Code, Codex, gh, Go, OpenObserve, Playwright), signed apt packages for the system layer
(Ubuntu security updates, Node.js), and pip `--require-hashes` for Python — and a required
component that cannot converge exits non-zero instead of running on a drifted version. Packages
from the original container build don't go stale: every run installs each pending Ubuntu security
update for what is already installed. It writes `convergence.json` so a container can prove what
it is running ([ADR-027](docs/architecture/adrs/ADR-027-bootstrap-convergence-contract.md)).

**Continuously audited.** A daily CI audit runs every pinned package against the advisory
databases, so a newly disclosed CVE in a pin surfaces without waiting for the next release.

**Trust-bounded extensions.** Third-party agents and tools install behind a trust boundary with
recorded provenance and fail-closed manifest readers
([ADR-025](docs/architecture/adrs/ADR-025-plugin-repositories-trust-boundary.md)); see
[Plugins & the model gateway](#plugins--the-model-gateway). The `fable-secure` formula runs a
fixed-checklist security-program review and can call an optional external-scanner scan-gate when
one is bound as a plugin — agentfactory ships the integration point; the scanner is
operator-supplied.

## Quick Start

### Prerequisites

- Go 1.24+
- Python 3.12
- Node.js 18+
- tmux 3.0+
- jq
- git 2.20+
- GitHub CLI (`gh`)
- Docker (optional, for containerized setup)

### Installation

#### From Source

```bash
git clone https://github.com/stempeck/agentfactory.git
cd agentfactory
make build
make install    # installs af to ~/.local/bin
```

Verify: `af --version`

Each release since v0.4.0 also attaches prebuilt `af` and `webui` binaries for linux amd64 and
arm64, with `SHA256SUMS`, on the [releases page](https://github.com/stempeck/agentfactory/releases).

#### Using Docker

```bash
git clone https://github.com/stempeck/agentfactory.git
cd agentfactory
./quickdocker.sh <github-repo-path>
```

This builds a container with all prerequisites, clones your target repo, and runs
`quickstart.sh` inside it. When it finishes, the container is ready for `af up`.

To run more than one factory on the same repository, name each container:

```bash
./quickdocker.sh <github-repo-path> --name review          # creates af_review
./quickdocker.sh <github-repo-path> --name review --shell  # reaches it later (also --web, --codex-auth)
```

Factories on one repository share its issues, branches and pull requests, and each one's install lists
the repository in `repos`, so let only one of them dispatch. In every other factory, after
`af install --agents` and before `af up`, turn its dispatcher off from the factory root:

```bash
jq '.start_dispatch = false' .agentfactory/startup.json | af config startup set
```

A clean install now also **reveals the web console before the shell**: when it finishes it
prints the loopback URL `http://127.0.0.1:<HOSTPORT>/` (and opens your browser on macOS)
immediately before dropping you into the interactive shell — so you no longer have to run
`--web` yourself just to first see it. Use `--web` only to **re-open** the console later. See
the **Web Console (optional)** section below and [`web/README.md`](web/README.md) for details.

#### Using quickstart.sh (inside the docker container @ docker exec -it -u dev "af_ghusername_repo" bash)

```bash
cd ~/projects/agentfactory/
./quickstart.sh           # full setup — installs af, Claude Code, configures workspace
./quickstart.sh --litellm --litellm-auth=codex-subscription   # also stand up the model gateway on your ChatGPT subscription (installs the Codex CLI and runs its device login)
```

### Authenticate Claude Code

After installation, run `claude` once to authenticate. Agents require an authenticated Claude
Code session to function.

## Usage

### 1. Initialize a factory in your project (unnecessary if you run quickstart.sh)

Every repository gets its own factory. Run from your project root:

```bash
cd ~/src/myproject
af install --init
af install manager
af install supervisor
```

`af install --init` automatically excludes factory directories from git via
`.git/info/exclude` — no `.gitignore` changes needed.

### 2. Start agents

```bash
af up                   # start the agents in .agentfactory/startup.json (the manager and the supervisor), the watchdog and the dispatcher
af attach manager       # attach to interact with the manager
```

The install fills `repos` in `.agentfactory/dispatch.json` with the GitHub repository your project's
`origin` names, so the first `af up` starts the dispatcher with nothing to edit. Its labels must already
exist on the repository (see [Dispatch](USING_AGENTFACTORY.md#dispatch-commands--configuration)).

The supervisor is not a worker. It keeps your decisions: every question an agent needs you to answer
lands on one page (see [section 6](#6-answer-what-your-agents-ask-from-one-page)).

### 3. Dispatch work to agents (the REAL value)

From any context:

```bash
af sling --agent rapid-implement "<issue URL>"
```

Or talk to the manager directly after attaching:

```bash
af attach manager
# now you're in the manager's Claude session — just talk to it
```

The manager can sling agents for you and keep in touch with them by mail (see
[Messaging](#messaging)).

### 4. Hand the factory a reviewed plan, get back a pull request

`rapid-soldesign-plan` turns a GitHub issue into a design and a phased implementation plan on a pull
request. Review the plan, then let the factory build it:

```bash
af sling --agent rapid-soldesign-plan "<issue URL>"         # design + phased plan on a pull request
# after you review the plan, build every phase:
af sling --agent rapid-soldesign-engineer "<plan PR URL>"
# or one phase at a time, with you in between:
af sling --agent design-phase-impl "<plan PR URL>"          # write the next phase's spec
af sling --agent fable-implement "<plan PR URL>"            # implement that phase
```

`rapid-soldesign-engineer` runs the phases in order. For each one, a fresh `design-phase-impl` agent
writes the phase spec and a fresh `fable-implement` agent implements it, and the phase has to pass
`make build && make test` before the next one starts. Progress is committed to the pull request, so an
interrupted run picks up at the first unfinished phase. It finishes on green CI, fixing a red build
itself within a limit, and mails whoever dispatched it `COMPLETE` or `BLOCKED`; you review and merge.
`--var start_phase=<N>` starts at a later phase, and `--var impl_name=<agent>` picks a different
implementer. It needs an authenticated `gh`, a repository where `make build` and `make test` work, and
CI that runs on pull requests.

`design-phase-impl` writes one phase per dispatch: it finds the next pending phase itself and re-reads
every file that phase touches, so the spec matches the code as earlier phases left it.

### 5. Deliver on branches instead of pull requests

One switch stops every agent in the factory from opening new pull requests. They push their work to a
branch on origin instead:

```bash
af remoteonly on        # stop new pull requests; agents push branches instead
af remoteonly off       # agents open pull requests again
af remoteonly status    # current state, who set it and when, and what is waiting for you
```

No formula changes, and sessions already running follow the mode. An agent that tries to open a pull
request anyway is refused before the command runs and told to push its branch, whether it uses `gh` or
an MCP tool that creates pull requests ([ADR-031](docs/architecture/adrs/ADR-031-remoteonly-guard.md)).
Everything else on pull requests keeps working: comments, reviews, edits, marking ready, merging,
closing, and pushes to a branch that already has a pull request. The rest of the factory follows the
mode: the fidelity gate accepts a branch delivery, a dispatched workflow finishes at its last phase that
does not need a pull request, and `af done` closes a delivering run's last step only once its commits are
on origin. Run `on` and `off` from a host shell; agents can read the mode but cannot change it.

### 6. Answer what your agents ask, from one page

Open the [web console](#web-console-optional) and click **Decisions**. Every question an agent is waiting
on you for, across all open work, is on one page, and the count in the navigation bar says how many are
open. Each decision shows its question, its options and what each option implies, the pull request or
branch it belongs to, and a meter that fills the longer an agent has been halted waiting on you. Pick an
option and press **Send to supervisor**, or **Rephrase this** and the supervisor rewrites the question and
puts it back. Under Decided, each answer shows where it landed: delivered to the waiting agent with its mail id, or
written into the document with its commit. A waiting agent that had stopped is started again.

The supervisor keeps this decision ledger. It finds the questions (agents' halt mail, open questions in
design documents and plans on unmerged branches and pull requests, feedback gates, review threads) and
carries your answers back. It takes no formula work, and a fresh factory starts it. Only you answer: an
answer sent by mail is recorded as a note, and the question stays open. "Nothing needs you" appears only
after the supervisor's last sweep found no open question, and the watchdog leaves an agent alone while it
waits on you.

A code-review question is answered once. Reply on its review thread and the supervisor reads the reply on its
next check and takes the question off your list: the page shows it as "Settled on the pull request", with the
reply and a link to it. An answer you give on the page or in the supervisor's chat outranks a reply, and
`af decision reopen` undoes a settlement. Agents sign every comment they post on a pull request with an
`[agent: <role>]` line, so their replies are not taken for yours.

```bash
af attach supervisor        # ask it what needs deciding; it answers from the same ledger
af decision list --json     # the ledger as one JSON document (always exits 0; branch on .state)
```

Upgrading an existing factory: see [Decisions](USING_AGENTFACTORY.md#decisions).

### 7. Let an agent improve your repository, one proven pull request at a time

Every other agent works on what you hand it. `singularity` finds the work itself: it looks for something
wrong or missing in the repository it lives in, and sends you only changes that measured better and that
judges who were not told which version is new preferred.

- **It proves before it builds.** Each cycle it registers one claim that is false today and a probe that
  fails today. In clean clones, a ruler script it does not own checks that the probe fails on the old version
  and passes on the new one, three runs of three, and that every check that was green stays green.
- **It is judged blind.** Three fresh sub-agents compare the old and new versions without being told which
  is new. Two of the three must choose it, and none may find a blocker.
- **One change, one pull request.** A kept version goes out as one issue and one pull request that closes
  it, cut from your default branch, with the ruler's evidence and the judges' own words. The dispatcher runs
  `fable-review` and `fable-increment` on it.
- **Your answer is the score.** A merge with nothing said scores 10; review findings, changes you ask for,
  questions and closes cost points. What you keep taking decides where it looks next and how far from the
  obvious. It never comments on, labels, merges or closes its own pull requests.

`af install --agents` generates it with every other agent. Then:

```bash
af up singularity                                    # cycle after cycle, until af down singularity
af sling --agent singularity "<what matters now>"    # one cycle, with that task as its assigned issue
S="$(af root)/.claude/skills/singularity/scripts/singularity.py"
python3 -B "$S" status                               # the scoreboard
python3 -B "$S" loop                                 # which links of its loop are open, and how to close each
```

It needs `gh` logged in, Python 3, and a dispatch workflow that sends its pull requests through review, run
by exactly one dispatcher:

```bash
jq '.workflows += [{"label":"pr-review-increment-workflow","phases":["pr-review","pr-iterate"]}]' .agentfactory/dispatch.json | af config dispatch set
gh label create pr-review-increment-workflow
```

Leave its pull requests to you, not to `mergepatrol`, because your merge is its score, and keep remote-only
delivery off so that its versions go out. Every cycle spends tokens, whether or not it keeps anything. The
ruler also judges any change by hand: see the [singularity skill](.claude/skills/singularity/SKILL.md).

## Creating Custom Agents from Skills (the REAL value)

This is the core workflow: turn a SKILL.md into an autonomous agent.

### 1. Create a formula from your skill

```bash
claude
/formula-create "/path/to/your/SKILL.md"
# e.g. ./.claude/skills/rapid-implement/SKILL.md")
```

This generates a `.formula.toml` file in `.agentfactory/store/formulas/`. Be patient. It can
take some time.

NOTICE: `.claude/skills/rapid-implement/SKILL.md` was provided in case you want to try
creating your first coding agent.

### 2. Generate an agent from your formula (your-agent-name.formula.toml -> your-agent-name)

```bash
af formula agent-gen your-agent-name
```

This creates the agent's workspace, CLAUDE.md template, hook configuration, and registers it
in `agents.json`.

### 3. Rebuild af with the new agent template

```bash
make install
```

Required because `af prime` reads templates from the compiled binary (`go:embed`). Without
this, the agent falls back to the generic autonomous template on context compression.

### 4. Start the agent

```bash
af up your-agent-name
```

Or dispatch work to it directly:

```bash
af sling --agent your-agent-name "do the thing"
```

### Batch regeneration

To regenerate all specialist agents from formulas and re-bootstrap the factory, run the
redeploy command from the main project checkout:

```bash
af install --agents          # regenerate all + rebuild, then bootstrap
af up                        # agents are stopped during regen — restart them
```

See `USING_AGENTFACTORY.md` for preconditions, data-safety, and `--no-build` notes.

## Included Formulas

Twenty-nine formulas ship with the factory (see [docs/formulas.md](docs/formulas.md) for the format):

| Family | Formulas | Purpose |
|---------|----------|---------|
| Implementation | `rapid-implement`, `rapid-increment`, `fable-implement`, `fable-increment`, `rapid-soldesign-engineer` | Structured feature implementation with quality gates; `rapid-soldesign-engineer` builds a reviewed phased plan, phase by phase, into a pull request |
| Design | `design`, `design-v3`, `design-v7`, `design-plan-impl`, `design-phase-impl`, `rapid-soldesign`, `rapid-soldesign-plan`, `web-design`, `multi-agent` | Design exploration with constraint verification; `rapid-soldesign` delivers a solution design that ends at the design PR (no implementation plan); `design-phase-impl` writes the next phase of a reviewed plan as a spec an implementer can follow; `multi-agent` coordinates persistent analysts for deep architecture questions |
| Review | `mergepatrol`, `ultra-review`, `fable-review`, `fable-secure` | PR review, a merge workflow that resolves merge conflicts itself, deep multi-pass review, and security-program review |
| Root cause | `rootcause-all`, `investigate` | Failure investigation and verified root-cause analysis |
| Multi-provider | `gpt-fable-review`, `gpt-rootcause-all` | Review and root-cause variants that run on OpenAI models via the gateway (see `af config models`) |
| Self-improvement | `singularity` | Finds its own work in the repository it lives in and sends one pull request at a time, each proven by a probe that failed before, measured in clean clones and chosen by blind judges; your merge is its score |
| Utility | `factoryworker`, `minimalworker`, `gherkin-breakdown`, `github-issue`, `marketing-cycle`, `lineage` | General workers, scenario breakdown, issue authoring, a self-marketing cycle for the repo the factory serves, and `lineage` — an inheritance audit that tests the memory-vault notes an agent inherited before it acts on them, keeping or expiring each |

## Included Skills

Fourteen skills are embedded and written to `.claude/skills/` during `af install`:

| Skill | Purpose |
|-------|---------|
| `/formula-create` | Create a formula TOML from a description or a SKILL.md |
| `/github-issue` | Create well-documented GitHub issues, with key results you can measure, from the current (or specified) context |
| `/documentation-update` | Audit and update a documentation file (.md) against the codebase, citing source lines |
| `/architecture-docs` | Generate or refresh the `/docs/architecture/` corpus, grounded in code and git history |
| `/architecture-elevation` | Validate the architectural altitude of a root cause or proposed fix before review |
| `/architecture-diagram` | Turn a design doc into C4 and Mermaid diagrams in which every element cites a line of the document |
| `/rapid-implement` | Lean, complexity-scaled implementation using sub-agents and checkpoints |
| `/rootcause-review` | Scientific peer review of a root-cause analysis, verifying every claim independently |
| `/six-sigma-challenge` | Stress-test a completed review for what would reach six-sigma quality |
| `/agentic-skill-eval` | Evaluate a skill library to find which SKILL.md files would make valuable agents |
| `/improve-agent` | Improve an agent's formula TOML from post-execution learnings |
| `/improve-solution` | Propagate a design conversation's decisions into the derived design docs, then peer-review the result |
| `/perfeval-agent` | Find an agent's single highest-impact performance cost from its telemetry and transcripts |
| `/singularity` | Decide whether a change is really better: a probe that must fail today, clean-clone measurement, blind judges, and a score from what became of its pull request |

## Web Console (optional)

Agentfactory ships an **optional** web console for managing the factory — the **Floor view** (a
live skyline where every running agent is a lit sign showing its honest status, now including a
context-fill bar and recovery badges so an exhausted or self-recovering agent is visibly distinct
from a healthy one), slinging tasks, dispatch status, a **Decisions** page (every question your agents
need you to answer, answered with one click; see [section 6](#6-answer-what-your-agents-ask-from-one-page)),
browser **formula authoring**, agent detail with operator mail, design prototypes, settings, and a
**Telemetry** view (per-step timing plus token and cost usage; see [Observability](#observability)). A
stopped agent that still has an open
formula step shows that step on its Floor card with an **Up** button that starts just that agent, which
continues from that step, and an agent's session snapshot scrolls back through its earlier output. It is
a separate Go module under `web/` and is **not** required to run `af`.

**Build and install (best-effort):**

```bash
make build-webui          # builds ./web/cmd/afweb -> ./webui at the repo root
make install              # installs af and, if present, copies webui to ~/.local/bin/webui
```

Inside the container, `quickstart.sh` launches the console **iff** the `webui` binary is present
(`$HOME/.local/bin/webui`) and stays silent when it is absent — the factory bootstrap never depends
on it. A second launch finds the already-running server (via its `.runtime/webui_server.json`
rendezvous + start-lock) and no-ops, so relaunching is safe.

### Remote access — loopback-only (do NOT publish the port)

The console binds **loopback only** (`127.0.0.1`). This is deliberate and load-bearing: the control
plane can stop/sling agents and edit config, so an exposed socket is a remote-code-execution and
irreversible-loss risk (cross-review **CR-1**).

**Do not** publish the port. The container is started **without** `-p`/`--publish`
(`quickdocker.sh`/`Dockerfile` never expose it), and that must stay true — adding `-p` turns an
unauthenticated loopback control plane into an open one.

**Standard path — `quickdocker.sh <repo> --web`.** When your laptop is also the docker host, just run:

```bash
quickdocker.sh user/myrepo --web    # -> 🔗 Open your factory:  http://127.0.0.1:<HOSTPORT>/
```

This stands up a detached, idempotent, `127.0.0.1`-only bridge to the console's in-container loopback
and prints a clickable URL — no SSH, no reading port files, no container rebuild. The full operator
runbook (access, `--shell`, prerequisites, multiple factories, restart, security, troubleshooting) is
[`web/README.md`](web/README.md).

**Alternative — operator SSH local-forward (headless / remote docker hosts).** When the docker host is
*not* your workstation (a remote or headless server, where the `--web` bridge cannot reach a local
browser), reach the console with an operator **SSH local-forward**, which keeps the socket on loopback
at both ends:

```bash
# Find the console's port from inside the container (printed at startup, or read the rendezvous file):
cat .runtime/webui_server.json     # -> {"transport":"tcp","address":"127.0.0.1:PORT",...}

# From your workstation, forward a local port to the container's loopback console port:
ssh -L 127.0.0.1:8888:127.0.0.1:PORT user@host
# then open http://127.0.0.1:8888/ in your browser
```

When the bind is ever non-loopback (not the default), the console additionally requires a
session token (printed at startup) as defense-in-depth — but that is **not** a license to publish
the port; the socket stays loopback whether you reach it via the `--web` bridge or the SSH forward.

## Observability

Long-running agents are expensive and opaque — you can't improve what you can't measure.
agentfactory records **per-step timing, tokens and list-price dollars** for every agent and formula
instance. Recording is off in a new factory, and `af install --agents` turns it on (add
`--no-telemetry` to keep it off); switch it yourself whenever you like:

```bash
af telemetry on                     # start recording (takes effect at the next session launch)
af telemetry status                 # gate state, config, and export posture
af telemetry report                 # per-step timing, tokens and list-price dollars, with totals by agent, model and run
af telemetry report --agent NAME    # or scope to one agent / --instance ID / --model / --step / --since / --until
af telemetry usage                  # token usage and session metrics from the backend
af telemetry band                   # judge each closed step against its learned medians (--json for the band used)
af telemetry compare                # did a change help? a verdict over two arms of runs
af telemetry rebuild                # rebuild the learned-data cache from the records it derives from
af tokenomics status                # token-economics policy surface: names every reason it is inert
```

`report` reads local records; `usage` queries the backend (it always exits 0 — branch on
`.state`). Both accept `--json` for machine-readable output. A step's cost covers its own
session, its sub-agents, the nested sessions it started and the graders that judged it; dollars
are list-price equivalents at the providers' published rates, not your bill.

Beyond measuring cost, agentfactory can **bound and prove** it. Sub-agent admission control
refuses a child launch that would oversubscribe a declared backend pool *before it starts*;
adaptive effort trims the effort level of a step that historically over-generates; and
`af telemetry compare` is the only verb allowed to claim a change worked — it *voids* rather
than fabricates a verdict when the two arms of runs weren't held constant. The whole surface
is **off by default** and **structurally inert on any profile that declares no backend pool**
(so it can never refuse a launch on a cloud profile). See
[USING_TOKENOMICS.md](USING_TOKENOMICS.md) for the full model.

You choose which agent steps run their sub-agents on Haiku. List them under `haiku_subagent_steps` in
`models.json` (agent name → step ids; any agent in `agents.json`, including your own and plugin-installed
ones) and send the document with `af config models set`. While token economics is on, every sub-agent those
steps launch runs on your profile's Haiku-class model, and main sessions keep their own model. The route
never refuses a launch. `af tokenomics status` lists every opted-in step and each routed launch, and
`"subagent_route": "off"` under `tokenomics` in `startup.json` switches the route off on its own. See
[Sub-agent model routing](USING_TOKENOMICS.md#sub-agent-model-routing).

The optional [web console](#web-console-optional) surfaces the same figures in a **Telemetry** view:
each step's timing, tokens and list-price dollars, filtered by agent, run, model, step or time range
and broken down by agent, model, run and step, plus session metrics — with a banner that reports
any backend degradation as data rather than hiding it.

## Key directories

```
.agentfactory/
  factory.json              # root marker
  agents.json               # agent registry
  messaging.json            # mail groups
  agents/<name>/            # per-agent workspace
    CLAUDE.md               # role template
    .claude/settings.json   # hooks
.agentfactory/store/
  formulas/                 # formula TOML files
.agentfactory/hooks/                      # quality/fidelity gate scripts
```

## Command Reference

### Agent lifecycle

```bash
af up [agents...]                  # start agent tmux sessions
af down [agents...] [--all]        # stop this factory's sessions (factory-wide teardown is operator-only: an agent asking for it is refused)
af attach <agent>                  # attach to a running session
af install --init                  # initialize factory
af install <role>                  # provision an agent
af remoteonly on|off|status        # agents push branches instead of opening new pull requests (on/off are operator-only)
```

### Messaging

```bash
af mail send <to> -s <subj> -m <msg>   # send mail
af mail send @all -s <subj> -m <msg>   # broadcast
af mail inbox                           # list unread
af mail read <id>                       # read message
af mail reply <id> -m <msg>             # reply
af decision list [--json]               # every decision waiting on you, and those already decided
```

### Agent & Formula execution

```bash
af sling --agent <name> "task"                            # dispatch task (common/simple use)
af formula agent-gen <name>                               # generate your own specialist agent
af sling --formula <name> --var key=val --agent <agent>   # instantiate formula (uncommon/complex use)
af prime                                                  # inject identity, get next step instruction (used by agents)
af done                                                   # complete and advance to next step (used by agents)
```

### Observability & configuration

```bash
af telemetry on|off|status                    # toggle/inspect run measurement (off by default)
af telemetry report [--agent N|--instance I]  # per-step timing, tokens and list-price dollars (local records)
af telemetry usage [--json]                   # token usage + session metrics (backend)
af telemetry band [--json]                    # judge each closed step against its learned medians
af telemetry compare [--json]                 # did a change help? verdict over two arms (only verb that claims a win)
af telemetry rebuild                          # rebuild the learned-data cache from its records
af tokenomics on|off|status                   # token-economics policy surface (off by default; status says why it is inert)
af improvement on|off [--agent <name>]        # continuous-improvement hook (AND-gated, off by default)
af config models show                         # model registry for multi-provider agents (secrets redacted)
af config fingerprint --json                  # digest of the config schema this binary speaks (detect skew)
```

### Recovery, memory & session health

```bash
af recovery reset <agent>                     # clear an agent's context-exhaustion recovery breaker (operator-only)
af memory add|list|show|status                # durable learning vault; survives teardown, reset, worktree removal
af statusline on|off|status|render            # session statusline: model, branch, context-fill bar, spend
af fidelity on|off|status [--agent <name>]    # per-agent or factory-wide quality-gate toggle (every write logged)
```

### Plugins & the model gateway

```bash
af plugin list                                # enumerate acquired plugins + per-formula install status (read-only)
af plugin install <name>...                   # validate, stage, record, rebuild, and verify acquired plugin(s)
af plugin verify [--all]                      # check plugin agents are registered, embedded, and hash-clean
af plugin check                               # run installed integrations' health checks
af plugin remove <name>                       # uninstall an integration: drop its record + snapshots (operator-only)
af gateway auth import [--from <path>]        # import an authenticated Codex CLI session (ChatGPT subscription)
af gateway auth status [--json]               # report the gateway credential handle's state (never prints a token)
```

Add a third-party agent or tool from a git repository with consent and recorded provenance
(source, commit, content hashes); install is the consent step, and `af plugin verify` tells
you later whether anything drifted. A name that would shadow a shipped agent, `manager` or
`supervisor` is refused, and an agent whose role template is not built into the binary is
refused at launch. See [USING_PLUGINS.md](USING_PLUGINS.md). To run the model gateway on a
ChatGPT subscription instead of an API key, install with `--litellm-auth=codex-subscription`
(see Installation) and manage the credential with `af gateway auth`.

## Roadmap

- **Richer shipped formula library** — more turnkey specialist agents out of the box
- **Web console growth** — deeper agent detail and richer per-screen views

Have a use case these don't cover? [Open an issue](https://github.com/stempeck/agentfactory/issues/new/choose).

## Contributing

Contributions are welcome — see [CONTRIBUTING.md](CONTRIBUTING.md) for guidelines, CLA
requirements, and development setup. Good entry points are labeled
[good first issue](https://github.com/stempeck/agentfactory/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22).

## License

AGPL-3.0. See [CONTRIBUTING.md](CONTRIBUTING.md) for commercial licensing inquiries.

### Disclaimer

The contributors to this project take no responsibility for your agent (or their respective
LLMs) actions.

---

Built and maintained by **[Glenn Stempeck](https://github.com/stempeck)** ·
[LinkedIn](https://www.linkedin.com/in/glenn-stempeck/) ·
[Medium](https://medium.com/@glennstempeck)

Good luck, and enjoy your Factory of Agents!
