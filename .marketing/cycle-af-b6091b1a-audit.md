# Cycle af-b6091b1a — Audit

Operator focus (bead af-b6091b1a): "new cycle, focus marketing on positively highlighting the new agent
additions". This is a full cycle: audit, story, Tier A, Tier B drafts and publish support.

## Snapshot (live, 2026-11-29)

- Description: "Multi-agent orchestration CLI for Claude Code — declarative TOML workflows, autonomous
  agents, context-compression recovery, inter-agent mail." This is unchanged from last cycle.
- Topics: 18 — agentic, agentic-ai, agentic-coding, agentic-workflow, claude, claude-code, claude-skills,
  enterprise, agentfactory, ai-agents, agent-framework, anthropic, autonomous-agents, cli, golang,
  llm-orchestration, multi-agent-systems, workflow-automation. All four runbook primary discovery topics
  (claude-code, ai-agents, multi-agent-systems, agentic-ai) are present. This is unchanged.
- Latest release: **v0.5.0**, published 2026-11-15T15:28:32Z (tag → `637fa507`). The assets are
  `agentfactory_v0.5.0_linux_amd64.tar.gz`, `agentfactory_v0.5.0_linux_arm64.tar.gz` and `SHA256SUMS`.
- Homepage: https://medium.com/@glennstempeck/three-things-my-agent-factory-couldnt-do-last-month-4c98d4a7c1b4
  (passes the runbook `### homepage-allowlist` prefix `https://medium.com`). This is unchanged.
- Pinned repositories (`stempeck`): agentfactory, stempeck. This is unchanged.
- Labels on the repo: no `feature-workflow`, `soldesign-plan` or `soldesign-engineer` label exists yet.
  This repo's own `.agentfactory/dispatch.json` wires all three (see NEW 1c).

## Development since the last cycle

Boundary: the ledger's last row is the v0.5.0 release (2026-11-15, tag → `637fa507`).
`git log v0.5.0..origin/main`:

| Commit | PR | What it is | Ships to users? |
|---|---|---|---|
| `54e6f114` | #141 | Marketing cycle af-4073aec6 close-out state (`.marketing/` ledger, report, verify) | No, it holds cycle records only |
| `760ee7d4` | #143 (resolves #142) | Two new agents that take a reviewed plan to a pull request; exact per-step cost; agent-pane scrollback and agent name; resume stopped agents from the web console; LiteLLM/gh pins; on-demand advisory healing; in-place console upgrade; sturdier formulas and skills | **Yes** |

## NEW (untold features — none of these has a ledger row)

All of these are from #143. Checked with
`grep -niE 'soldesign-engineer|design-phase-impl|#143|#142|scrollback|list-price|ADR-030|open step' announced-ledger.md`,
which matches one line only. That line is ledger:98, in the carried *untold* backlog: "Self-recovering agents,
head-on (context-exhaustion recycle → resume on the open step)". It is a backlog note about self-recovery,
not a told row. It does not claim the Floor's stopped-agent open step or the Up button (NEW 4). No table row
(ledger:8–20) claims any item below.

1. **Two new agents: a reviewed plan to a pull request** (the operator's focus)
   - a. **`rapid-soldesign-engineer`** — "Autonomous phase-by-phase execution of a reviewed implementation
     plan outline, each phase run by a dispatched factory agent"
     (`internal/cmd/install_formulas/rapid-soldesign-engineer.formula.toml:2`). It has three steps:
     `load-and-plan`, `execute-phases` and `finalize` (formula :166, :367, :543). For each phase a fresh
     `design-phase-impl` agent extracts the spec and a fresh `fable-implement` agent implements it. These are
     the defaults of inputs `extract_name` and `impl_name` (:88–98), and both can be overridden with `--var`.
     It runs a `make build && make test` gate between every phase. It resumes from the ledger row committed
     to the PR (`engineering-progress.md`) and starts at a chosen phase with `start_phase` (:82–86, default
     "1"). Completion is gated on CI green, and on a red final CI the orchestrator fixes the build itself
     (description, "Tech-lead ownership"). It mails COMPLETE or BLOCKED. It takes a PR URL, a GitHub issue
     URI or a plan file path (`inputs.outline_path`, :77–80).
   - b. **`design-phase-impl`** — one dispatch, one phase. It mechanically detects the NEXT pending phase
     of a reviewed `implementation_plan_outline.md` and writes `IMPLREADME_PHASE{N}.md`. It re-reads every
     file the phase references, so the spec matches the code as earlier phases left it. It extracts only
     and adds no requirements of its own (`design-phase-impl.formula.toml:1–40`). It is the missing
     second half of `design-plan-impl` (Mode A → Mode B), per #142.
   - c. **The `feature-workflow` dispatch example**: in this repo's `.agentfactory/dispatch.json`, a
     workflow `feature-workflow` chains `soldesign-plan` → `soldesign-engineer` → `pr-review` →
     `pr-iterate`, which maps to `rapid-soldesign-plan` → `rapid-soldesign-engineer` → `fable-review` →
     `fable-increment`. `dispatch.json` is one of the starter configs seeded into a new factory
     (`internal/cmd/seed_configs.go:23`), and it is seeded inert with `repos` cleared (seed_configs.go:161–187).
     Not yet verified: whether the whole chain has run end to end on a real issue. This repo has no
     `feature-workflow` issue or label, so no public run exists to cite.
   - d. Both agents are registered in `.agentfactory/agents.json` and both formulas ship in
     `internal/cmd/install_formulas/`, so `af install --agents` installs them.
2. **See what every step costs** — `af telemetry report` shows per-step timing, tokens and list-price
   dollars with totals by agent, model and run. It takes the filters `--agent/--instance/--model/--step/
   --since/--until` and has a `--json --instance <id> --requests` per-request view (binary `af telemetry --help`,
   built from `760ee7d4`). Each step's figures include its sub-agents, nested sessions and graders. The web
   console Telemetry section shows the same figures, with a "List-price equivalent (USD)" column and by-model and
   by-run breakdowns (`web/internal/web/static/app.js:2579`, :2656, :2756). Retention is 13 months within
   250 MiB per agent (#143 body).
3. **Agent panes you can read** — tmux pane history and scrollback (wheel or copy-mode, `q` returns to live),
   and the pane statusline starts with the agent's name. Factory alarms moved off the pane into
   `af statusline status` (USING_AGENTFACTORY.md "Mouse wheel scrolls the pane history"; #142 Problem
   section).
4. **Pick up stopped work from the web console** — a stopped agent with an open step shows that step and an
   **Up** button that starts just that agent (`app.js:3123–3180`). `af agents list --json` names each
   agent's open step (`open_step_id` / `open_step_title`). An upgrade replaces a running console in place.
5. **Up-to-date components** — LiteLLM 1.93.2 → 1.111.0 and gh 2.103.2 → 2.106.0, which clears their known
   advisories. ADR-030 sets when a pin moves and where to. Advisory healing can be started on demand on the
   current head.
6. **Sturdier formulas and skills** — `fable-increment`, `fable-review` (also checks sibling PRs touching
   the same files), `mergepatrol` (no duplicate conflict items), `design-v7`, `lineage`, the rapid
   formulas, `github-issue` (smaller, scoped issues with measurable key results), and `perfeval-agent` and
   `improve-agent` (rank steps by real cost).

Carried untold (from the ledger backlog): advisory findings become healing PRs (#135); agents run on the
context window they really get (#135); the dogfooding story; the durable memory vault with pinned rulings.

## Claim-verification pass (README + CHANGELOG + docs/)

Method per the runbook Claim Verification Map, run against `760ee7d4`. The binary was built from HEAD with
`go build ./cmd/af`. A command counts as VERIFIED only when its path appears in the binary's own
`Available Commands` list or its positional usage line. `--help` exit 0 is not accepted as proof (lesson
from cycle af-4073aec6 GATE 3).

| Claim | Where | Evidence | Verdict |
|---|---|---|---|
| "Twenty-six formulas ship with the factory" | README.md:266 | `ls internal/cmd/install_formulas/*.toml \| wc -l` = **28** | **STALE** |
| Formula table lists every shipped formula | README.md:268–275 | The table names 26. `rapid-soldesign-engineer` and `design-phase-impl` ship (`install_formulas/`) but are absent | **STALE** |
| "Thirteen skills are embedded" | README.md:279 | `ls -d .claude/skills/*/ \| wc -l` = 13; the table lists all 13 | VERIFIED |
| `af telemetry report` = "per-step latency table" | README.md:367, :445 | `af telemetry --help`: "per-step timing, tokens and list-price dollars, with totals by agent, model and run" | **STALE** (undersells; cost columns are the #143 feature) |
| Web console Telemetry view = "per-step timing (Duration), per-run token usage, and session metrics" | README.md:389–392 | `app.js:2579` per-step table carries In/Out/Cache/Requests/"List-price equivalent (USD)"; by-model and by-run breakdowns at :2656 and :2756 | **STALE** (undersells) |
| Telemetry "is off by default … Nothing is recorded unless you turn telemetry on" | README.md:362, :377–378 | The gate is off in a new factory, but `af install --agents` writes the gate **on** unless `--no-telemetry` is passed (`install.go:984–996`; flag help :103–104; since #92). README:258 recommends `af install --agents` | **STALE** (imprecise) |
| Roadmap: "Prebuilt release binaries (GoReleaser) so `af` installs without a Go toolchain" | README.md:487 | v0.4.0 and v0.5.0 both attach `agentfactory_<v>_linux_{amd64,arm64}.tar.gz` + `SHA256SUMS` (`gh release view v0.5.0 --json assets`; ledger v0.4.0 row) | **STALE** (shipped, still listed as future) |
| Every command in Command Reference + Observability (README.md:365–373, 413–475): `af up/down/attach/install --init/install <role>`, `af mail send/inbox/read/reply`, `af sling --agent/--formula/--var`, `af formula agent-gen`, `af prime`, `af done`, `af telemetry on/off/status/report/usage/band/compare/rebuild`, `af tokenomics`, `af improvement`, `af config models show`, `af config fingerprint`, `af recovery reset`, `af memory add/list/show/status`, `af statusline on/off/status/render`, `af fidelity`, `af plugin list/install/verify/check/remove`, `af gateway auth import/status` | README.md | Each path is present in the HEAD binary's `Available Commands` lists (root, `formula`, `config`, `config models`, `recovery`, `memory`, `mail`, `plugin`, `gateway auth`) or its positional usage line (`telemetry [on\|off\|status\|report\|band\|usage\|compare\|rebuild\|startup]`, `tokenomics [on\|off\|status]`, `statusline [on\|off\|status\|render]`, `fidelity [on\|off\|status]`, `improvement [on\|off]`). `af sling --help` lists `--var stringArray`, `--agent` and `--formula`; `af down --help` lists `--all` | VERIFIED |
| `af install --agents` / `--no-build` / `--litellm` / `--litellm-auth` | README.md:146, :258 | `af install --help` lists each | VERIFIED |
| CHANGELOG records what shipped | CHANGELOG.md:6 | The top section is `## v0.5.0 — 2026-11-14`; `grep -n '#143\|#142' CHANGELOG.md` → no match | **STALE** |
| docs/formulas.md: "ships with formulas for implementation, review, design, and issue workflows" | docs/formulas.md:17–18 | No count is asserted; true of `install_formulas/` | VERIFIED |
| No public doc names the two new agents | README, USING_*.md, docs/ | `grep -rl 'rapid-soldesign-engineer\|design-phase-impl'` over public docs → none | Gap (not a false claim; covered by S1) |

Claim Verification Map extension: none needed. Web console claims are proved from
`web/internal/web/static/app.js`, which the map's "grep the source" rule already covers. Release-asset claims are
proved with `gh release view <tag> --json assets`, which this audit records as the method.

## STALE (each with its fix)

- **S1 — Formula count and table.** README.md:266 says 26 and 28 ship. The table omits
  `rapid-soldesign-engineer` and `design-phase-impl`.
  **Fix:** "Twenty-eight formulas ship…". Add both to the table. If the story is approved, also add a short
  README subsection that shows the plan → PR flow (`af sling --agent rapid-soldesign-plan "<issue URL>"` →
  review → `af sling --agent rapid-soldesign-engineer "<PR URL>"`, or `design-phase-impl` +
  `fable-implement` one phase at a time). Every command is checked against `af sling --help` and the
  formula inputs.
- **S2 — CHANGELOG has no entry for #143.** **Fix:** add a section for #143 above v0.5.0, either
  `## Unreleased` or `## v0.6.0 — <date>` per the operator's release decision at deliver. Every item is
  verified at GATE 3.
- **S3 — `af telemetry report` undersold.** README.md:367 and :445 say "per-step latency table".
  **Fix:** "per-step timing, tokens and list-price dollars, with totals by agent, model and run", matching
  `af telemetry --help`.
- **S4 — Web console Telemetry view undersold.** README.md:389–392. **Fix:** say it shows the same per-step
  cost figures (tokens and list-price dollars) with filters and by-model / by-run breakdowns.
- **S5 — Telemetry default imprecise.** README.md:362/377–378. **Fix:** precise wording, stated as an operator
  choice and not as a caveat: "Recording is off in a new factory; `af install --agents` turns it on (add
  `--no-telemetry` to keep it off)."
- **S6 — Roadmap lists shipped binaries as future.** README.md:487. **Fix:** remove that Roadmap bullet. Add
  one Installation line saying each release since v0.4.0 attaches prebuilt `af` + `webui` binaries for
  linux amd64/arm64 with `SHA256SUMS`. The tarball contents must be verified before that line is written.

## STORY-WORTHY (for Phase 2)

1. **The two new agents: hand the factory a reviewed plan, get back a pull request** (NEW 1a–1d). This is
   the operator's stated focus. It kills real pain: after a reviewed plan, someone had to dispatch, check and
   track every phase by hand (#142 Problem). It fits the target phrases (autonomous agents, multi-agent
   orchestration, Claude Code). It is demonstrable from real artifacts: the plan → PR command sequence, the
   phase loop (`design-phase-impl` + `fable-implement` per phase, a `make build && make test` gate between
   phases, `engineering-progress.md` resume, a CI-green finish), the `feature-workflow` label chain, and
   both agents installed (`af agents list --json`).
2. **See what every step costs** (NEW 2). A strong supporting beat: real `af telemetry report` output with
   dollars per step, and this cycle's own run can be the live example. The operator rejected token
   economics as a social story ("played-out and old", #125), so this beat supports the agents story and
   does not lead.
3. **Pick up stopped work from the web console** (NEW 4) and **readable agent panes** (NEW 3). These are
   visual supporting beats (the Floor card with its open step + Up), and a real screenshot is possible if a
   console is running.

Supporting refresh items for Tier A: S1–S6.
