# Changelog

Notable changes to agentfactory. The project began 2026-05-01; snapshot tags `V001`–`V012`
mark pre-release checkpoints. `v0.1.0` is the first formal release.

## v0.9.0 — 2027-01-01

A new agent improves your repository on its own and sends you only what it proved better; agents can
no longer stop your factory; a code-review question is answered once, on the pull request; login shells
stop paying for a LiteLLM import; and a new factory dispatches at once. (#165)

### singularity: an agent that improves your repository, one proven pull request at a time

- New `singularity` formula, agent and skill. Every other agent works on what you hand it; singularity
  looks for something wrong or missing in the repository it lives in, and sends you only changes that
  measured better and that judges who were not told which version is new preferred. `af install
  --agents` generates it with every other agent. (#165)
- Each cycle it registers one claim that is false today and a probe that fails today for a predicted
  reason. In clean clones, a ruler script it does not own checks that the probe fails on the old version
  and passes on the new one three runs of three, that every check that was green stays green, that no
  existing test asks for less, and that the claims of versions you merged still hold. (#165)
- Three fresh sub-agents compare the old and new versions without being told which is new. Two of the
  three must choose it, and none may find a blocker. (#165)
- A kept version goes out as one issue and one pull request that closes it, cut from your default branch,
  with what is better, how to see it yourself, what changes for you, and the ruler's evidence with the
  judges' own words. The dispatcher runs fable-review and fable-increment on it, and the next cycle waits
  for that review, never for you. (#165)
- Your answer is the score. A merge with nothing said scores 10; review findings, changes you ask for,
  questions and closes cost points, and a finding you overrule costs nothing. When you keep taking what
  it sends, it is asked for a less obvious idea, never a bigger change. After ten decided pull requests it
  may change one of its own steps, and its scoreboard tells it to go back if the newer version of itself
  does clearly worse. (#165)
- It never comments on, labels, merges or closes its own pull requests. A change to what judges it (the
  ruler, its own formula, the review and increment formulas, `dispatch.json`, CI) is neither measured nor
  judged, and says so on its first line. (#165)
- Run it with `af up singularity` (cycle after cycle, until `af down singularity`),
  `af sling --agent singularity "<what matters now>"` (one cycle), or a `crons` entry in
  `dispatch.json`. `singularity.py status` is the scoreboard and `singularity.py loop` shows which links
  of its loop are open. It needs `gh` logged in, Python 3, and a `pr-review-increment-workflow` dispatch
  workflow and label, run by exactly one dispatcher. Leave its pull requests to you, not to mergepatrol,
  and keep remote-only delivery off. Every cycle spends tokens, whether or not it keeps anything. (#165)

### Agents can no longer stop your factory, and every stop stays in its own factory

- Any process that descends from an agent's session is recognised as an agent, so a factory-wide stop
  run from inside an agent's session is refused. (#165)
- Every stop and respawn acts only on the sessions and processes of the factory it is run in, for you as
  well. A same-named session of another factory on the machine is left running, and the stop says so.
  (#165)
- A refused stop exits 3, and `agent-gen-all.sh` reads it: in an agent session it skips the stop and the
  rebuild. Every stop appends one line to `.runtime/teardown.log`: the command, whether an agent or you
  ran it, and what it stopped, left running or refused. The web console's launch guard declines inside an
  agent's process lineage. (#165)
- `make verify-teardown` (Linux) proves the stops against decoy factories on a private tmux server, first
  with a build that only records what it would have killed, then live, and CI runs it on every
  integration job. It is a guardrail against accidental stops, not a security boundary
  ([ADR-021](docs/architecture/adrs/ADR-021-teardown-authority-guardrail.md)). (#165)

### Answer a code-review question once, on the pull request

- Reply on a review thread and that reply counts: the supervisor reads it on its next check and takes
  the question off your list, and the Decisions page shows it as "Settled on the pull request", with the
  reply and a link to it. An answer you give on the Decisions page or in the supervisor's chat outranks
  it, `af decision reopen` undoes it, and answers you give on the Decisions page are still posted on the
  pull request ([ADR-033](docs/architecture/adrs/ADR-033-pr-reply-settles-by-reference.md)). (#165)
- Agents sign every comment they post on a pull request with an `[agent: <role>]` line, and the
  containment hook refuses an agent's unsigned review-thread reply, so their replies are not taken for
  yours. `af decision track` links a decision to the review comment that asked it, so one question gets
  one record. fable-review, gpt-fable-review and ultra-review say that a reply answers a question and
  resolving a thread does not. (#165)

### A new factory dispatches at once

- `af install --agents` writes your project's GitHub repository, taken from its `origin`, into `repos`
  in `.agentfactory/dispatch.json`, so the first `af up` starts the dispatcher with nothing to edit.
  When `af up` skips the dispatcher it says why, and it warns when the dispatcher would start before the
  agents it maps to have been generated. To run more than one factory on one repository, turn the
  dispatcher off in all but one (`jq '.start_dispatch = false' .agentfactory/startup.json | af config
  startup set`). (#165)

### Also (#165)

- Login shells and Bash calls no longer pay for a LiteLLM import: the gateway and telemetry relaunch
  scripts check whether the service is already running first, and exit. Before, a sub-agent fan-out
  could hold a container at its CPU and memory limits. Every bootstrap run rewrites both scripts.
  `af gateway auth status --json` reports the gateway's launch record again, and `af up` and the watchdog
  wait at most 120 seconds for a gateway relaunch. (#165)
- Codex CLI 0.180.0 (from 0.164.0). The shipped gateway files add `gpt-6.2-sol`, `gpt-6.1-terra` and
  `gpt-6-luna` and route every `claude-*` alias to the newest model of its size family, and the shipped
  `codex-subscription` profile moves to those models. The advisory audit reports `models-behind` when a
  harness pin cannot use a model a newer advisory-free release adds ([ADR-030](docs/architecture/adrs/ADR-030-pins-move-to-the-lowest-advisory-free-version-and-hold-while-they-meet-the-bar.md)). (#165)
- A test process's private tmux server ends with that process, however it ends, so test runs no longer
  leave tmux servers piling up in a long-lived container. Test files that use only stubs and fakes run
  once, in the unit job, instead of in both jobs. (#165)
- `recovering` ends when the recovery stops counting; fable-implement's GATE 6 follows the test runner's
  exit status; `af prime`'s pre-flight lists only real missing commands; fable-secure keeps its findings
  at the factory root and out of git. fable-increment, fable-review, rapid-soldesign-engineer, design-v7,
  mergepatrol and rapid-soldesign-plan are refined. (#165)
- Upgrade: from your project root run `af install --agents` (add `--litellm` if you run the gateway),
  then `af up`. Restart the supervisor so that it follows its new instructions (`af down supervisor`,
  then `af up supervisor`). `repos` is filled in only when `dispatch.json` is created; if yours is still
  empty, set it with `af config dispatch set`. Gateway files you already have are not rewritten
  ([USING_LITELLM.md](USING_LITELLM.md)). (#165)

## v0.8.0 — 2026-12-27

Every question your agents need you to answer is on one page in the web console, and the supervisor
carries your answers back; the sub-agent steps you choose run on Haiku; one repository can have more
than one factory; and the GitHub CLI, OpenObserve and LiteLLM pins move off known advisories. (#157)

### Answer what your agents ask, from the web console's Decisions tab

- New **Decisions** page in the web console, between Dispatch and Prototypes. Every question an agent
  is waiting on, across all open work, is on one page, with the open count in the navigation bar.
  Each decision shows its question, its options and what each implies, the pull request or branch it
  belongs to, and a meter that fills the longer an agent has been halted waiting on you. Filter to
  Open, Rephrasing or Decided, to halted only, by source (mail, document, gate, review), or to
  decisions on a pull request or on a branch only. (#157)
- Pick an option and press **Send to supervisor**, or **Rephrase this** to have the supervisor rewrite
  the question and put it back. Under Decided, each answer shows where it landed: delivered to the waiting agent with
  its mail id, or written into the document with its commit. A waiting agent that had stopped is
  started again. "Nothing needs you" appears only after the supervisor's last sweep found no open
  question, and a ledger the page cannot read is reported as such, never shown as an empty list.
  (#157)
- The supervisor is now the decision facilitator. It finds the questions (agents' halt mail, open
  questions in design documents and plans on unmerged branches and pull requests, feedback gates,
  review threads), delivers your answers, and takes no formula work. A fresh factory's `startup.json`
  starts the manager and the supervisor. Only you answer: an answer sent by mail is recorded as a
  note, and the question stays open. `af attach supervisor` answers from the same ledger. (#157)
- New `af decision` verbs keep the ledger in the issue store: `list`, `raise`, `track`, `answer`,
  `rephrase`, `restate`, `note`, `withdraw`, `reopen`, `intake`, `sweep`, `deliver` and `form`.
  `af decision list --json` is the one read and always exits 0 (branch on `.state`). Formulas raise
  typed decisions with options (`af decision raise`), and the watchdog does not nudge an agent holding
  on a blocking decision it raised. (#157)
- An autonomous agent with no role template of its own now falls back to a new generic `autonomous`
  template instead of the supervisor's. (#157)

### Run the sub-agent steps you choose on Haiku

- List agent steps under `haiku_subagent_steps` in `models.json` (any agent in `agents.json`,
  including your own and plugin-installed ones), and while token economics is on, every sub-agent
  those steps launch runs on your profile's Haiku-class model. Main sessions keep their own model.
  The route never refuses a launch: it leaves the launch as written, and records why, when a host key
  forces the model, when the profile's Haiku class is not served, or when coverage is unknown.
  `af tokenomics status` lists every opted-in step and each routed launch. Switch the route off on
  its own with `"subagent_route": "off"` under `tokenomics` in `startup.json`
  ([Sub-agent model routing](USING_TOKENOMICS.md#sub-agent-model-routing)). This repository's factory
  opts in the read-and-report steps of design-phase-impl, design-plan-impl, design-v7,
  fable-implement, fable-increment, fable-review and ultra-review. (#157)

### Also (#157)

- Every web console write works at the first click: Decisions Send and Rephrase, Prototypes Send and
  formula editor Save and Generate need no session token on the default loopback console, the same as
  Send mail. A console bound to a non-loopback address still requires the token. (#157)
- `quickdocker.sh <repo> --name <name>` creates another factory container for the same repository,
  named `af_<name>`; pass the same `--name` with `--shell`, `--web` or `--codex-auth` to reach it.
  Without `--name`, containers keep the names they get today. (#157)
- [ADR-030](docs/architecture/adrs/ADR-030-pins-move-to-the-lowest-advisory-free-version-and-hold-while-they-meet-the-bar.md) is amended: a pin never moves below the version it already
  holds, and every advisory-decay issue states the rule that way. The issue also describes the LiteLLM
  gateway's pin as living in the gateway's hash lock. (#157)
- Pins: GitHub CLI 2.108.0 (from 2.106.0), OpenObserve v1.2.0 (from v1.1.2) and litellm 1.114.1
  (from 1.112.2), plus `a2a-sdk` 1.1.0, which the new proxy needs to start; orjson leaves the gateway
  lock. OpenObserve v1.2.0 migrates your telemetry data directory on first start, and quickstart then
  refuses to launch an older build on it. `make test` fails if any of these pins falls back, or if an
  advisory exception excuses nothing. (#157)
- fable-review drops its mutation-check phase, runs the head and base test suites in one background
  runner, and uses your repository's own test command. improve-agent writes lessons that hold in any
  repository. design-v7, design-plan-impl, fable-implement, lineage, rapid-soldesign-plan and
  ultra-review pass long prompts and ground truth as files. (#157)
- Upgrade: from your project root run `af install --agents` (add `--litellm` if you run the
  gateway), then `af up`. To use the decision ledger in an existing factory, add `"supervisor"` to
  `agents` in `.agentfactory/startup.json`, set the supervisor's `description` in
  `.agentfactory/agents.json` to `Decision facilitator: keeps the operator's decision ledger and
  delivers the operator's answers; takes no formula work`, run `af down --all` and `af up`, and open
  **Decisions** ([USING_AGENTFACTORY.md](USING_AGENTFACTORY.md#decisions)). (#157)

## v0.7.0 — 2026-12-14

One switch stops new pull requests factory-wide so agents deliver on branches; mergepatrol
resolves merge conflicts itself; and the gateway, Go and Node.js pins move off known advisories.
(#150)

### Deliver on branches instead of pull requests

- New `af remoteonly on|off|status`: `on` makes every agent in the factory push its work to a branch
  on origin instead of opening a new pull request, and `off` puts pull-request work back. No formula,
  role or run changes either way, and sessions already running follow the mode. Comments, reviews,
  edits, marking ready, merging, closing and pushes to a branch that already has a pull request keep
  working. (#150)
- An agent that tries to open a pull request anyway is refused before the call runs and told to push
  its branch. This covers `gh pr create`, `gh pr revert`, `gh agent-task create`, `gh api` calls that
  create a pull request, and MCP tools named `…__create_pull_request`
  ([ADR-031](docs/architecture/adrs/ADR-031-remoteonly-guard.md)). (#150)
- The factory follows the mode: the fidelity gate accepts a branch delivery; a dispatched workflow
  finishes at its last phase that does not need a pull request; `af done` closes a delivering run's
  last step only once its commits are on origin; `rapid-soldesign-plan` and `rapid-soldesign` hand
  work on by branch; an improvement edit that adds or removes pull-request text while the mode is on
  is held for you; and memory notes recorded under the mode are marked once it is off. A formula with
  its own `remoteonly` input keeps working as written. (#150)
- Run `on` and `off` from a host shell. Agents can read the mode with `af remoteonly status`, which
  shows who set it and when and what is waiting for you, but cannot change it. `on` refuses until
  the `af` that agent hooks find first on `PATH` is the same build. (#150)

### mergepatrol resolves merge conflicts itself

- A `merge_ready` pull request whose conflict survives the rebase and a plain merge is now resolved
  by mergepatrol. It reads the pull request and the upstream commits first, keeps both sides'
  changes, regenerates generated files with your repository's own command, runs your tests on the
  merged tree and pushes with a plain push. It comments on the pull request with what it combined,
  waits for CI, and lands a branch that carries a merge commit with `--merge` so the resolution is
  kept. When both changes cannot stand, it mails the manager and comments on the pull request. (#150)

### Also (#150)

- `github-issue` writes key results that measure an outcome rather than a design, that two different
  designs could each meet, and that name who measures them, where and over what set. The issue keeps
  your suggestions apart from your decisions, and the formula runs the same checks as the skill.
  (#150)
- Pins: litellm 1.112.2 (from 1.111.0), filelock 4.4.2, semver 3.1.3, Go 1.27.5 and Node.js
  22.24.0. No orjson release fixes PYSEC-2026-4403 to 4406, so the gateway loads meteorjson, Trail of
  Bits' fork of orjson that fixes them; any Python that shares the gateway's site-packages gets
  meteorjson for `import orjson` too ([USING_LITELLM.md](USING_LITELLM.md)). The advisory audit reads
  versions such as `1.113.0.dev1`, and `make test` fails if any of these pins falls back. (#150)
- Upgrade: from your project root run `af install --agents` (add `--litellm` if you run the
  gateway), then `af up`. Your gateway restarts once on the new lock. In a session started before
  the upgrade, MCP pull-request tools are refused once you run `af down <agent>` and
  `af up <agent>`. (#150)

## v0.6.0 — 2026-11-29

Two new agents take a reviewed plan to a pull request, phase by phase; every formula step reports
what it cost; agent panes keep their history; and the web console restarts stopped work. (#143)

### A reviewed plan becomes a pull request

- New agent **`rapid-soldesign-engineer`**: `af sling --agent rapid-soldesign-engineer "<plan PR URL>"`
  (or the issue that pull request closes, or a plan file path, which opens a draft pull request)
  runs the plan's phases in order. For each phase a fresh `design-phase-impl` agent writes the spec
  and a fresh `fable-implement` agent implements it, and the phase must pass
  `make build && make test` before the next one starts. Progress is committed to the pull request as
  `engineering-progress.md`, so an interrupted run resumes at the first unfinished phase. The run
  finishes on green CI, fixing a red final build itself within an attempt limit, and mails whoever
  dispatched it `COMPLETE` or `BLOCKED`. `--var start_phase=<N>` starts at a later phase and
  `--var impl_name=<agent>` picks the implementer. (#143)
- New agent **`design-phase-impl`**: one dispatch writes the next pending phase of a reviewed
  `implementation_plan_outline.md` as `IMPLREADME_PHASE{N}.md`, re-reading every file the phase
  touches so the spec matches the code earlier phases left. It is the second half of
  `design-plan-impl`. (#143)
- This repository's `dispatch.json` adds a `feature-workflow` that runs `rapid-soldesign-plan`,
  `rapid-soldesign-engineer`, `fable-review` and `fable-increment` in turn; new factories are seeded
  with it, inert until you add your repository. (#143)

### See what every step costs

- `af telemetry report` shows each formula step's timing, tokens and list-price dollars, with totals
  by agent, model and run, from local records. A step's figures cover its own session, its
  sub-agents, the nested sessions it started and the graders that judged it. Filter with `--agent`,
  `--instance`, `--model`, `--step`, `--since` and `--until`; `--json --instance <id> --requests`
  lists every request in a run. The web console's Telemetry section shows the same figures with the
  same filters and breakdowns. (#143)
- Step and cost records are kept 13 months, within 250 MiB per agent. Dollars are list-price
  equivalents at the providers' published rates; a request through a gateway shows `no rate`.
  Figures start with steps closed after the upgrade, while recording is on. (#143)

### Agent panes you can read, and stopped work you can restart

- Agent panes keep their history: scroll back with the mouse wheel when attached (`q` returns to the
  live view), or in the web console's session snapshot. Each pane's statusline starts with that
  agent's name, and factory alarms moved off the pane to `af statusline status`. (#143)
- On the web console Floor, a stopped agent with an open formula step shows that step and an
  **Up** button that starts just that agent, which continues from that step. `af agents list --json`
  names each agent's open step (`open_step_id`, `open_step_title`). An upgrade replaces a running
  console with the new build at the same address. (#143)

### Also in this release (#143)

- Pins: the LiteLLM gateway moves to 1.111.0 and GitHub CLI to 2.106.0, which clears their known
  advisories; OpenObserve stays on v1.1.2 with re-reviewed exceptions. The gateway no longer reads
  database settings from your shell or downloads a remote price list. ADR-030 records when a pin
  moves and where to. (#143)
- In the repository the `advisory-decay` job's filing steps name, any red audit of the default
  branch now files its healing issues (a merge, the schedule, or `gh workflow run test.yml`), so you
  can start a heal on demand instead of waiting for the daily run. (#143)
- Sturdier formulas and skills: `fable-increment` can finish when every remaining review thread is
  deferred; `fable-review` also checks open pull requests that touch the same files; `mergepatrol`
  stops filing duplicate items for one conflict; `design-v7`, `lineage` and the rapid formulas handle
  shared worktrees, stale checkouts and the newer `gh`; `github-issue` writes smaller issues with
  measurable key results; `perfeval-agent` and `improve-agent` rank steps by their real cost. (#143)
- Upgrade: from your project root run `af install --agents`, then `af up`. This installs the two new
  agents and moves the pinned tools; it also turns telemetry recording on unless you pass
  `--no-telemetry`. (#143)

## v0.5.0 — 2026-11-14

Agents run on the context window they really get, af's own alarms reach you, advisory findings
become healing pull requests, and new factories start from current configs. (#135)

### Agents run on the context window they really get

- af records the context window Claude Code actually applied for each identity (profile, model
  id, Claude Code version, declared window). A harness upgrade or a changed declaration starts a
  fresh record. (#135)
- The first time a session reports a window other than its profile's declaration, `manager` and
  `supervisor` get a `WINDOW_MISMATCH` mail and a `WINDOW` alarm shows in the alerts of
  `af statusline status`. A session that has reported no window since launch shows
  as `unobserved` instead of looking healthy. (#135)
- `af up`, `af sling --agent` and `af sling --formula` refuse a launch whose recorded window is
  smaller than its profile declares, naming both figures. `--accept-window` launches it anyway
  and prints the warning. (#135)
- `af config models check` runs the installed Claude Code against every profile whose model id
  is not foreign and fails on an unrecognised model id, a window that differs from the
  declaration, or a probe that cannot complete. `af tokenomics status` prints the context window it
  resolved and where that number came from. `af agents list --json` adds `window_declared` and
  `window_applied`. (#135)
- Claude Code is pinned to **2.1.322**, and CI's integration lane runs the window agreement test
  against that pin. (#135)

### Startup turns are measured, and rulings are pinned

- `af telemetry startup [--agent manager|supervisor] [--json]` reports each role's latest startup
  turn: context occupancy at its first Stop against a 90,000-token budget, the harness version,
  and whether the pinned rulings were delivered. A startup over budget, or one missing its
  rulings, raises a `STARTUP` alarm; `af recovery reset <agent>` clears it. (#135)
- Startup no longer reads the whole memory vault, and `af up` warns when `agents.json` still
  carries the old `af memory list` directive. (#135)
- `af memory pin <id> --agent <name>` serves a note's date and subject at the head of every
  session start for that agent until `af memory unpin`; the pinned block is capped at 3,072 bytes.
  `af memory status` lists every agent's pins. `af memory list` shows pinned notes first, stops at
  8,192 bytes unless `--all-rows`, and adds `--type` and `--formula` filters. (#135)

### af's own mail arrives, and dispatcher workflows report stalls

- `WORKFLOW_COMPLETE`, `WORKFLOW_STALL`, `RECOVERY HALTED` and the `WINDOW` / `STARTUP` alarms
  are filed in-process from sender `af`, so they arrive from an operator-started dispatcher and
  from the watchdog alike. (#135)
- Each new stall reason mails `WORKFLOW_STALL: <workflow>` once and shows as `stall` in
  `af dispatch status --json` and as a STALL column in the text table. Each
  dispatcher cycle says what it did: `hold …` on a transient `gh` error, `drop …` for an item
  merged or closed before its pipeline ended, `skip …` for a trigger-labelled item that matches
  nothing. (#135)

### Advisory findings become healing pull requests

- `.github/advisory-audit.sh` writes a record of every finding and its exit status separates the
  outcomes: 0 clean, 1 a finding, 2 a setup error, 3 infrastructure errors only. An exception that
  still excuses an advisory whose fix is published is reported as `excused-fixable`. (#135)
- In the repository the `advisory-decay` job's filing steps name, a failed scheduled run files one
  locked issue per pin, labelled `agentic` and `advisory-heal`, using the checksum-verified `gh`
  that `quickstart.sh` pins. An `advisory-heal` dispatcher workflow takes each issue through
  fable-implement, fable-review and fable-increment to a pull request for you to merge, and the
  merge closes the issue. New operator guide [USING_ADVISORYLOOPS.md](USING_ADVISORYLOOPS.md). (#135)

### New factories start from current configs

- `af install --init` seeds `dispatch.json`, `startup.json`, `models.json`, `litellm.yaml`,
  `messaging.json` and `factory.json` from the clone you bootstrapped from (`AF_SOURCE_ROOT`, or
  the tree `af` was built from); `agents.json` holds only `manager` and `supervisor`. Files you
  already have are kept, and every rewrite is logged to `.agentfactory/.config-seed.log`
  (ADR-028). `quickstart.sh` works with BSD sed. (#135)

### Also in this release  (#135)

- Sturdier `design-v7`, `rapid-soldesign-plan`, `fable-review`, `fable-increment` and
  `improve-agent` formulas. (#135)
- Pins: Go 1.27.4, Node.js 22.23.5, `oauthlib` 4.0.1 and `filelock` 4.2.9 in the gateway lock. (#135)
- ADR-029 (a declared window is a prediction, a recorded one an observation); window, startup and
  pinning coverage in USING_RECOVERY, USING_TELEMETRY, USING_MEMORY, USING_MODELS and
  USING_TOKENOMICS; "User-scope `env` and the profile" and "Moving the Claude Code pin" in
  USING_LITELLM. (#135)

## v0.4.0 — 2026-11-01

Security and reproducible installs, plugins and a ChatGPT-subscription gateway, and token
economics. This release leads with the security and supply-chain milestone (#124), then the
plugins / gateway / config-faithful-relaunch work (#117) and token economics (#111).

### Security and reproducible installs  (#124)

Bootstrap is now a convergence: every re-run brings each installed component to a pinned,
digest-verified version or fails. This makes agentfactory's standing security commitment
operational — by accepted decision every change keeps or strengthens every security control,
and a capability that cannot be built without weakening one is not built (ADR-026).

- Every bootstrap re-run **converges** each installed component to its pinned version and
  **verifies its integrity before use** — `sha256`/`sha512` digests for the downloaded
  toolchains (Claude Code, Codex, gh, Go, OpenObserve, Playwright), signed apt packages for the
  system layer (Ubuntu security updates, Node.js), and pip `--require-hashes` for Python; a
  **required** component that cannot converge **exits non-zero** instead of running on a drifted
  version (`quickstart.sh` `_converge` / `_apt_converge`, `CONVERGE_FAILURES` ledger). (#124)
- `convergence.json` (`.runtime/bootstrap/convergence.json`) records one row per component, so a
  container can prove what it is running without re-probing it. (#124)
- `quickstart.sh --check` is now a **read-only drift report** against the pins — it audits an
  install without changing anything. (#124)
- A **daily advisory audit** (`.github/advisory-audit.sh` + `advisory-exceptions.json`) runs
  every pinned package against the advisory databases on a schedule, so a CVE newly disclosed
  against a pin surfaces without waiting for the next release. (#124)
- Recorded as **ADR-026** (agentfactory is committed to being the most secure way to run an
  agent; controls only strengthen) and **ADR-027** (the bootstrap convergence contract). (#124)
- `fable-secure` (security-program review) gains an **optional external-scanner scan-gate**: it
  runs when a scanner plugin is bound and records `tool absent` and continues when none is —
  agentfactory ships the integration point, and the scanner is operator-supplied. (#124)

### Also in this change  (#124)

- Playwright and aws-agents reference integrations, loopback-only telemetry, a recycle-safe
  `design-plan-impl`, a reworked `design-v7`, `fable-review` / `fable-increment` enhancements,
  and scripted `perfeval-agent` measurement. (#124)

---

Plugins, a ChatGPT-subscription gateway, and relaunches that run on exactly the config you
set. Extend the factory with third-party agents and tools behind a trust boundary, bill the
model gateway to a ChatGPT subscription, and get every relaunch to honor the configuration
you declared instead of whatever an earlier launch left behind. (#117)

### Extend — plugins and integrations

- Add a third-party agent from a git repository: `af plugin install <name>` validates,
  stages, records and verifies it; `af plugin list` reviews what's acquired; `af plugin
  verify` reports drift against recorded provenance (source, commit, content hashes).
  Install is the consent step, installed agents survive redeploys, and a name that would
  shadow a shipped / `manager` / `supervisor` agent — or a role template not built into the
  binary — is refused. New operator guide `USING_PLUGINS.md`. (#117)
- Give agents tools: an integration installs from a pinned upstream commit as a read-only
  snapshot; literal credentials, reserved env keys and toolchain names are refused; formulas
  declare required/optional integrations and reference a plugin's skills as `plugin:skill`;
  a formula whose required tool is missing, drifted, unhealthy or down is refused before any
  bead or worktree exists; `af plugin check` runs health checks; `af up` and the watchdog
  supervise integration services without ever killing a session. (#117)
- Unattended agents stop hanging on prompts: in a session bound to an integration,
  permission prompts and MCP input requests are answered "no" at once and the manager is
  mailed what was refused. (#117)

### Bill the model gateway to a ChatGPT subscription

- `quickstart.sh --litellm --litellm-auth=codex-subscription` (or `af install --agents
  --litellm --litellm-auth=codex-subscription`) installs the Codex CLI with consent, runs
  the device login before any agent is taken down, then routes every lane through the
  subscription; a compatibility callback fixes the "System messages are not allowed"
  rejection that otherwise breaks every Claude Code turn on that route. (#117)
- `af gateway auth import` / `af gateway auth status` manage and audit the credential,
  stored readable by its owner only; neither command ever prints a token. (#117)
- `af config models check --live` now sends the same kind of request a real session sends
  (streamed, block-array system prompt), reports a timeout separately, and quotes the
  gateway's own error text instead of a bare 500; `--first` gives one quick verdict line.
  Bootstrap restarts the gateway whenever its config, auth mode, credential, litellm version
  or port has changed; a port held by a process af did not start is refused; `af up` and the
  watchdog bring back a gateway that has gone missing. (#117)

### Every relaunch runs on exactly the config you set

- Handoffs, watchdog and recovery respawns, `af sling` and the dispatcher now build the
  launch the same way `af up` does. Removing a build host or setting a git identity takes
  effect on the next recycle; build delegation reaches agents started by `af sling` and the
  dispatcher; no auth token sits in the tmux environment; a window opened by hand no longer
  inherits an agent's endpoint or model; a malformed `build-host.json` warns instead of
  aborting every agent. (#117)
- Effort levels mean what they say: turning tokenomics off no longer wipes the effort level
  declared in `models.json`; a reduced-effort launch is recorded on the session, survives
  formula completion, never leaks into a later session and cannot be forged by a profile;
  the grader is told of a reduction only when the session it is grading actually ran reduced;
  `af fidelity status` gains `interventions` and `effort` columns, and the statusline shows
  effort next to the model. (#117)

### Also in this change

- `af up` leaves a running agent alone — it prints `already running` and changes nothing
  (with `--model` it tells you the model was not applied); a zombie session (tmux alive,
  claude dead) is still relaunched. (#117)
- The dispatcher records a refused dispatch with its reason, backs off before any retry, and
  shows it in `af dispatch status` as `refused (<class>, Nx)` without counting toward the
  attempts ceiling. (#117)
- Shipped formulas no longer run their own prose as shell: a test reads the shell embedded
  in every shipped formula and fails on constructs that would execute or break when the
  orchestrator runs them; rapid-soldesign-plan, design-plan-impl, design-v7, fable-increment
  and fable-review fix their measured failures. (#117)
- New formulas `rapid-soldesign` (a rapid solution design that ends at the design PR, with no
  implementation plan) and `lineage` (an inheritance audit that tests the memory-vault notes
  an agent inherited before it acts on them, keeping or expiring each), and a new
  `architecture-diagram` skill (a design doc → C4 and Mermaid diagrams in which every element
  cites a line of the document). Shipped formulas 24 → 26; skills 12 → 13. (#117)
- New ADR-024 (gateway protocol shims and the LiteLLM pin gate) and ADR-025 (the plugin
  repository trust boundary); updates to `USING_LITELLM.md`, `USING_MODELS.md`,
  `USING_TOKENOMICS.md`, `USING_AGENTFACTORY.md`, `USING_RECOVERY.md`, `USING_TELEMETRY.md`
  and `CLAUDE.md`. (#117)

---

Token economics. The factory can now **see, bound, and prove** what a run costs its own
context window — the questions you couldn't answer before: is this run normal, and did my
change actually help? Off by default. (#111)

### See — generation telemetry

- Every closed step records what it *generated* (output, thinking, peak, sub-agent spend)
  beside its timing, with unmeasured figures kept as `null`, never `0` (#111)
- `af telemetry band` judges each closed step against its learned medians and prints the
  tolerance band it used; `af telemetry rebuild` re-derives that learned data from the records
  so it survives record rotation (#111)

### Bound — admission control, adaptive effort, context budgets

- Sub-agent admission control: a model profile can declare its shared backend pool
  (`AF_BACKEND_POOL_TOKENS`), and a child launch that would oversubscribe the pool is refused
  *before it starts*, with the arithmetic shown — through the permission channel, never a
  non-zero exit. A child-footprint floor (`AF_BACKEND_CHILD_FLOOR_TOKENS`) guards the first
  child near the ceiling and `AF_DISABLE_PARALLEL_SUBAGENTS` enforces a hard semaphore of one.
  Fails open on any resolution error; structurally inert on any profile that declares no pool
  (every cloud profile) (#111)
- Adaptive effort: a step that historically over-generates gets a reduced effort level on its
  next session, chosen from history, never above the profile's ceiling, and bounded so a run
  can't spend itself relaunching; self-edits from the improvement loop can't buy tokens by
  deleting a gate (#111)
- Session-start context budgets: formula context, mail, and memory each get their own budget,
  so a large step body can no longer evict your mail, and each message reaches a session once
  (#111)

### Prove — the compare verb

- `af telemetry compare` is the only verb allowed to claim a change worked — it weighs two
  arms of runs and *voids* the verdict rather than fabricating one when the arms weren't held
  constant; `af tokenomics status` names every reason the surface is inert (#111)

### Also in this release

- Recurring dispatch: `dispatch.json` accepts a `crons` list (name, agent, cadence, vars);
  schedules survive restarts, back off with a bound, validate against the target formula at
  write time, fire without GitHub access, and appear in `af dispatch status` (#111)
- The fidelity grader is shown every intervention taken during a turn and grades compliance
  accordingly; grader sub-processes no longer fire the agent's hooks or take its session id;
  the watchdog no longer recycles an agent told to wait (#111)
- mergepatrol counts a PR merged only when GitHub says so, not local git (#111)
- Two new skills (10 → 12): `/improve-solution` and `/perfeval-agent`, both shipped by
  `af install`; new operator guide `USING_TOKENOMICS.md` (#111)
- This repository's own checked-in factory config moves to the current model generation:
  Opus 5.5, Sonnet 5.5 and Fable 5.1 profiles, Haiku 5.5 as the default haiku class, declared
  effort levels and context windows, remapped agents, a runnable lmstudio profile, and a
  checked-in subscription-mode gateway config. The defaults `af install` writes are
  unchanged. (#127)

## v0.3.0 — 2026-08-23

Self-recovery, durable memory, and honest surfaces. The factory now recovers from context
exhaustion on its own, keeps what its agents learn across teardowns, and tells the operator
the truth on every surface — including when it has no data. (#104)

### Self-recovering agents

- Automatic context-exhaustion recovery: the watchdog watches every agent's context
  occupancy and recycles an exhausted agent with its state checkpointed, so a filled window
  no longer wedges the agent burning tokens indefinitely (#104)
- A durable recovery breaker halts repeated re-stall loops and escalates to the operator
  instead of destroying work over and over; `af recovery reset <agent>` re-arms it after you
  investigate (#104)
- Supervision is always on: default factories are no longer unsupervised, a heartbeat file
  proves the watchdog itself is alive, and steps ending near a full window hand off to a
  fresh session cooperatively (#104)

### Durable memory

- A memory vault (`af memory add|list|check|status|export`) survives step close, teardown,
  reset, and worktree removal; learnings are re-injected (bounded) at session start; and
  `quickdocker.sh` can bind the vault to a host directory so `docker rm` can't take it (#104)

### Live statuslines

- `af statusline` renders model, directory, git branch, diff size, elapsed time, a
  context-fill bar, and session/daily spend with accurate token accounting; `af statusline
  status` self-diagnoses its pipeline and warns about config drift (#104)

### Config integrity

- Config setters reject unknown keys instead of silently erasing them on write-back,
  validate agent-name references across files, and accept an optional `--if-content-hash`
  compare-and-set precondition so concurrent edits conflict instead of clobbering; new
  setters for messaging and statusline config (#104)
- `af config fingerprint` reports a digest of the config schema this binary speaks, so any
  consumer can detect schema skew before writing; `af config models check` verifies per-class
  model coverage before a dead sub-agent does (#104)

### Fair quality gates

- Gate judges now see exactly the turn being graded — calls paired with their results,
  sub-agent noise excluded — and block only on contradiction, never on absence of proof;
  `af fidelity off --agent <name>` exempts one misfiring agent instead of the whole factory,
  every toggle is recorded in a provenance log, and agents can no longer disable their own
  grader (#104)

### Honest observability

- Telemetry step records carry context occupancy, consumption, and budget verdicts;
  interrupted steps show as INTERRUPTED instead of vanishing; and "not measured" is always
  distinct from "zero" in the table, the JSON, and the web console (#104)
- The web console Settings surface covers messaging, statusline, and model-profile pins
  without silently erasing keys it doesn't understand, saves per panel with write
  preconditions and an audit line, and leaves absent files absent instead of inventing
  defaults; the Floor shows context-fill and recovery badges (#104)

### Formulas, docs & CI

- Formula fixes: no literal `{{placeholder}}` text in operator mail or PR titles, artifacts
  survive to the PR, and an unavailable review sub-agent is recorded as unavailable rather
  than as a clean pass (#104)
- CI now runs the web module, client-JS conformance lanes, and the hook end-to-end tests it
  was silently skipping (#104)

## v0.2.0 — 2026-08-03

Observability and multi-provider agents.

### Observability

- Run telemetry: `af telemetry on|off|status|report|usage` records per-step latency and
  token usage for every agent and formula instance — a local timing table plus a backend
  usage query. Off by default; opt-in factory-wide, taking effect at the next session
  launch (#92)

### Multi-provider agents

- Agents can run on non-Claude models: `af config models` (show/set/check/attest) over a
  `models.json` registry; `af install --agents --litellm` sets up an OpenAI gateway;
  `af sling --model` overrides the model per launch; a fitness-attestation gate guards
  non-loopback profiles; `gpt-fable-review` and `gpt-rootcause-all` run review and
  root-cause formulas on OpenAI models (#92)

### Reliability & safety

- Operator-only factory teardown: factory-wide `af down` is now gated so an agent cannot
  tear down the whole floor (#92)
- Reliable improvement self-edits: the AND-gated continuous-improvement hook
  (`af improvement`) hardened so agents apply post-run formula edits reliably (#92)

### Formula & agent library

- New shipped formulas: `fable-secure` (security-program review), `multi-agent`
  (multi-perspective architecture consultation), and `marketing-cycle` (a self-marketing
  cycle for the repository the factory serves) (#92)

## v0.1.0 — 2026-07-11

First formal release, consolidating ten weeks of development.

### Orchestration core

- Formula system: declarative TOML workflows with steps, DAG dependencies, variables, and
  gates; `af sling --formula` instantiation and `af prime`/`af done` step tracking (#2)
- Agent generation from formulas: `af formula agent-gen` creates workspace, role template,
  and hook configuration with no manual file moves (#8)
- Skill-to-formula pipeline: `/formula-create` turns a `SKILL.md` into a runnable formula;
  built-in skills embedded and extracted during `af install --init` (#16)
- Prime-before-done enforcement with velocity tracking, formula skill validation, and
  per-agent model/endpoint configuration (#43, #81)
- Startup.json-driven `af up` with declarative agent subset selection, dispatcher
  auto-start, and scoped watchdog (#58)

### Reliability & recovery

- Mandatory step execution block and fidelity hook corrections for agents drifting off
  formula steps (#26, #28)
- Worktree isolation hardening: dispatched agents get independent worktrees; teardown gated
  on session termination; branch-committed skills preserved (#30, #32, #61, #69)
- Unified reset semantics: `af sling --reset` and `af down --reset` perform identical full
  cleanup — worktrees, open work items, runtime state, checkpoints (#40)
- Gate locks migrated to `.runtime` with stale-PID recovery (#43)
- Test/production tmux isolation with build-tag-gated constructor guard; compact-handoff
  PreCompact hook for context-compression safety (#52)
- Agents made default-branch-agnostic; regen/lint CI gates (#63)

### Multi-agent coordination

- Inter-agent mail over the issue store, with broadcast groups and reply threading
- Autonomous dispatch: PR/issue label matching, multi-label AND semantics, dispatch cycle
  locking, idle back-off, phase advancement, and issue→PR handoff (#36, #38, #79)
- MergePatrol PR-review agent with label-based discovery (#36)

### Formula & agent library

- rapid-implement, rapid-increment, ultra-review formulas (#65); web-design agent with
  consensus gate (#68); minimalworker (#52); the fable agent family — fable-implement,
  fable-increment, fable-review (#83)

### Web console

- Loopback-only web console: Floor view, task slinging, dispatch status, settings, design
  prototypes; singleton-launch rendezvous; agent detail and operator mail (#72, #81, #83)
- Browser formula authoring (#83)

### Platform & tooling

- Containerized setup via `quickdocker.sh` + `quickstart.sh`; stack-agnostic customer repo
  discovery (#56); iOS build-host configuration with ssh-agent forwarding (#48, #50)
- Server-wide tmux mouse/clipboard UX at session creation (#77)
- CI: unit, integration, template-regen, and supply-chain-lint jobs

[Full commit history](https://github.com/stempeck/agentfactory/commits/main)
