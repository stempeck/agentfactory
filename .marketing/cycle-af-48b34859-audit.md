# Cycle af-48b34859 — Audit

Assignment (bead af-48b34859): "https://github.com/stempeck/agentfactory/pull/150". This is a full cycle:
audit, story, Tier A, Tier B drafts and publish support. The subject is the work merged in PR #150.

## Snapshot (live, 2026-12-14)

- Description: "Multi-agent orchestration CLI for Claude Code — declarative TOML workflows, autonomous
  agents, context-compression recovery, inter-agent mail." This is unchanged from last cycle.
- Topics: 18 — agentic, agentic-ai, agentic-coding, agentic-workflow, claude, claude-code, claude-skills,
  enterprise, agentfactory, ai-agents, agent-framework, anthropic, autonomous-agents, cli, golang,
  llm-orchestration, multi-agent-systems, workflow-automation. All four runbook primary discovery topics
  (claude-code, ai-agents, multi-agent-systems, agentic-ai) are present. This is unchanged.
- Latest release: **v0.6.0**, published 2026-11-29T21:51:02Z (tag → `47a1df5e`). No release contains #150.
- Homepage: https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e
  (the cycle af-b6091b1a article; passes the runbook `### homepage-allowlist` prefix `https://medium.com`).
- Pinned repositories (`stempeck`): agentfactory, stempeck. This is unchanged.
- Main CI: the `test` workflow on `3a3cbe48` (push, the #150 merge) is green on all seven jobs, including
  `advisory-decay`. The twelve scheduled runs before it, on `3a2b75f4` (2026-12-02 to 2026-12-13), failed
  only `advisory-decay` (every other job is gated off the schedule, `.github/workflows/test.yml:3–4`).
  Run 49071509158 (2026-12-13) lists `UNEXCUSED` advisories for filelock 4.2.9 (30 lines), Go stdlib
  1.27.4 (6), orjson 3.13.0 (4) and semver 3.1.2 (1).

## Development since the last cycle

Boundary: the ledger's last row is the v0.6.0 release (2026-11-29, tag → `47a1df5e`).
`git log v0.6.0..origin/main`:

| Commit | PR | What it is | Ships to users? |
|---|---|---|---|
| `3a2b75f4` | #148 | Marketing cycle af-b6091b1a close-out state (`.marketing/` ledger, report, verify; v0.6.0 CHANGELOG date) | No, it holds cycle records only |
| `3a3cbe48` | #150 (resolves #149) | `af remoteonly on\|off\|status`; mergepatrol resolves true merge conflicts itself; github-issue key results measure outcomes; litellm 1.112.2, filelock 4.4.2, semver 3.1.3, Go 1.27.5, Node.js 22.24.0; meteorjson in place of orjson | **Yes** |

## NEW (untold features — none of these has a ledger row)

All of these are from #150. Checked with
`grep -niE 'remoteonly|remote-only|#149|#150|meteorjson|orjson|1\.112|ADR-031|key result|conflict' announced-ledger.md`,
which prints nothing (exit 1): no table row and no backlog line in the ledger names any item below.

1. **Remote-only delivery: `af remoteonly on|off|status`** (the headline of #150)
   - a. One factory-wide switch. `on` makes every agent push its work to a branch on origin instead of
     opening a new pull request; `off` puts pull-request work back. No formula, role or run changes
     (USING_AGENTFACTORY.md:168–184; binary `af remoteonly [on|off|status]`).
   - b. It refuses before the call runs. A PreToolUse hook (`af containment-check` for Bash, the hidden
     `af remoteonly guard` for MCP `mcp__…__create_pull_request` tools) refuses `gh pr create|new`,
     `gh pr revert`, `gh agent-task create`, `gh api` POST `repos/<o>/<r>/pulls`, GraphQL
     `createPullRequest|revertPullRequest`, and MCP create tools (ADR-031 "What it refuses"). The agent is
     told nothing ran and to push its branch (`internal/cmd/remoteonly_guard.go:15`).
   - c. Everything else on pull requests passes: comment, review, edit, ready, merge, close, reopen,
     checkout, view, list, diff, checks, lock, every `gh api …/pulls/<n>/…`, every `git push` (ADR-031
     "What passes").
   - d. It reaches running sessions: the Bash hook resolves `af` on every call, so a running session is
     guarded once the new binary is installed (ADR-031). `on` refuses until the `af` the hooks find first
     on `PATH` is this build (`remoteonly.go:82`).
   - e. The factory follows the mode: the fidelity gate accepts a branch delivery while still blocking
     skipped tests and a missing push; a dispatch workflow finishes at its last phase that does not need a
     pull request; `af done` won't close a delivering run's last step until its commits are on origin;
     `rapid-soldesign-plan` and `rapid-soldesign` hand work on by branch; an improvement edit that changes
     pull-request text is held; memory notes recorded under the mode are marked once it is off (#150 body;
     `internal/cmd/{done,dispatch,improvement,memory}.go` diffs in `3a3cbe48`).
   - f. Operator-only toggle: `on` and `off` are refused in agent context (`remoteonly.go:72`); `status` is
     open to anyone and shows who set it and when, refusals, deliveries, ended workflows, guard errors,
     held edits, marked notes and PRs opened since the last `on` (live `af remoteonly status` output,
     Step 1 log).
   - g. ADR-031 states it plainly as a guardrail against accidental pull requests, not a security boundary.
2. **mergepatrol resolves true merge conflicts itself** — a `merge_ready` PR whose conflict survives the
   rebase and a plain merge is resolved by hand per file. It reads upstream commits first, regenerates
   generated files, runs the tests on the merged tree, pushes plainly, comments what it combined, waits for
   CI and lands with `--merge` (`internal/cmd/install_formulas/mergepatrol.formula.toml:379–485`). A
   filed task is not a resolution (:397–400); it escalates only on four conditions (:555–562): the two
   changes can't both stand, three pushes still leave it unmergeable, CI hasn't finished in two hours, or
   a repository hook refuses the resolution commit.
3. **github-issue writes key results you can measure** — every key result measures an outcome, can be met
   by two different designs, and names who measures it, where and over what set; suggestions are kept apart
   from decisions; the formula runs the skill's checks (`.claude/skills/github-issue/SKILL.md` and
   `github-issue.formula.toml` diffs in `3a3cbe48`).
4. **Up-to-date components, caught by the daily audit** — litellm 1.111.0 → 1.112.2, filelock 4.2.9 →
   4.4.2, semver 3.1.2 → 3.1.3 (`py/litellm-requirements.in`), Go 1.27.4 → 1.27.5 (`quickstart.sh`
   `GO_TOOLCHAIN_VERSION`, `go.mod` toolchain), Node.js 22.23.5 → 22.24.0 (`NODE_APT_VERSION`). No orjson
   release fixes PYSEC-2026-4403..4406, so the gateway lock pins `meteorjson==3.13.0` (Trail of Bits' fork)
   and `meteorjson-orjson==0.1.0`, whose startup hook makes `import orjson` load meteorjson
   (`py/litellm-requirements.in:20–21`; USING_LITELLM.md). The four orjson IDs are excused in
   `.github/advisory-exceptions.json` with that evidence, `recheck_by` 2027-01-12. The audit now orders
   `.devN` pre-releases (`.github/advisory-audit.sh`), and `make test` fails if any of these pins falls
   back. The daily `advisory-decay` job went red on 2026-12-02 (run 46817444694: semver 3.1.2, "1 unexcused"), added
   filelock by 2026-12-07 and orjson + Go stdlib by 2026-12-11, and stayed red until the #150 merge turned
   main green (Snapshot above).

Carried untold (from the ledger backlog): the issue-to-merge chain run for real; advisory findings become
healing PRs (#135); agents run on the context window they really get (#135); the dogfooding story; the
durable memory vault with pinned rulings.

## Claim-verification pass (README + CHANGELOG + docs/)

Method per the runbook Claim Verification Map, run against `3a3cbe48`. The binary was built from HEAD with
`go build ./cmd/af` (kept as the git-ignored `af-head`). A command counts as VERIFIED only when its path
appears in the binary's own `Available Commands` list or its positional usage line.

| Claim | Where | Evidence | Verdict |
|---|---|---|---|
| "Twenty-eight formulas ship with the factory" | README.md:295 | `ls internal/cmd/install_formulas/*.formula.toml \| wc -l` = 28 | VERIFIED |
| Formula table lists every shipped formula | README.md:297–304 | The table's 28 names `diff` clean against the 28 shipped basenames | VERIFIED |
| `mergepatrol` = "PR review, merge workflow" | README.md:301 | `mergepatrol.formula.toml:379–485` now resolves true conflicts and lands with `--merge` | **STALE** (undersells #150) |
| "Thirteen skills are embedded" | README.md:308 | `ls -d internal/cmd/install_skills/*/` = 13 = `.claude/skills/*/`; the table lists all 13 | VERIFIED |
| Security section: digests for Claude Code, Codex, gh, Go, OpenObserve, Playwright; signed apt for Ubuntu security + Node.js; pip `--require-hashes` | README.md:77–85 | `quickstart.sh:76–108` (`*_SHA256*`/`*_SHA512` for all six), :191 (`nodejs) integrity="apt-signed (nodesource)"`), `supply-chain-lint` job | VERIFIED |
| "A daily CI audit runs every pinned package against the advisory databases" | README.md:87–88 | `test.yml:55–56` cron `17 5 * * *`; `advisory-decay` has no `if:` (:341–344) and runs `.github/advisory-audit.sh` (:360); it ran red daily 2026-12-02..13 (`gh run list --workflow test.yml --branch main`) | VERIFIED |
| Prerequisites "Go 1.24+" | README.md:102 | `go.mod`: `go 1.24.2`, `toolchain go1.27.5` | VERIFIED |
| Prebuilt `af` + `webui` binaries for linux amd64/arm64 + `SHA256SUMS` since v0.4.0 | README.md:124–125 | Ledger v0.4.0/v0.5.0/v0.6.0 rows; `gh release view v0.6.0 --json assets` (last cycle) | VERIFIED |
| `quickstart.sh --litellm --litellm-auth=codex-subscription` | README.md:149 | `af install --help` lists `--litellm`, `--litellm-auth` (api-key or codex-subscription) | VERIFIED |
| Section 4 plan → PR commands (`rapid-soldesign-plan`, `rapid-soldesign-engineer`, `design-phase-impl`, `fable-implement`; `--var start_phase`, `--var impl_name`) | README.md:207–231 | Unchanged since verified at cycle af-b6091b1a GATE 3; all four formulas ship; `af sling --help` lists `--agent`, `--var` | VERIFIED |
| Observability block: `af telemetry on/status/report/usage/band/compare/rebuild`, report filters `--agent/--instance/--model/--step/--since/--until`, `af tokenomics status` | README.md:396–406 | Binary usage `af telemetry [on\|off\|status\|report\|band\|usage\|compare\|rebuild\|startup]`; `af telemetry --help` lists every filter; `af tokenomics [on\|off\|status]` | VERIFIED |
| `af install --agents` turns telemetry on unless `--no-telemetry` | README.md:393–394 | `af install --help`: "--no-telemetry … without the flag, a successful redeploy turns recording on" | VERIFIED |
| Command Reference: `af up/down [--all]/attach/install --init/install <role>`, `af mail send/inbox/read/reply`, `af sling --agent/--formula/--var`, `af formula agent-gen`, `af prime`, `af done`, `af improvement on\|off [--agent]`, `af config models show`, `af config fingerprint --json`, `af recovery reset`, `af memory add/list/show/status`, `af statusline on/off/status/render`, `af fidelity on/off/status [--agent]`, `af plugin list/install/verify/check/remove`, `af gateway auth import/status` | README.md:444–508 | Each path is in the HEAD binary's `Available Commands` (root, `formula`, `config`, `config models`, `recovery`, `memory`, `mail`, `plugin`, `gateway auth`) or positional usage (`statusline`, `fidelity`, `improvement`); `af down --help` lists `--all` | VERIFIED |
| Command Reference covers the shipped operator switches | README.md:442–508 | `af remoteonly [on\|off\|status]` is in the HEAD binary and USING_AGENTFACTORY.md:168–184 but absent from README (`grep -n remoteonly README.md` → none) | **STALE** (gap) |
| CHANGELOG records what shipped | CHANGELOG.md:6 | The top section is `## v0.6.0 — 2026-11-29`; `grep -n 'remoteonly\|#149\|#150\|meteorjson' CHANGELOG.md` → no match | **STALE** |
| `/github-issue` = "Create well-documented GitHub issues from the current (or specified) context" | README.md:313 | True of the skill; #150 adds measurable key results, which the line does not mention | VERIFIED (optional refresh) |
| docs/formulas.md: "ships with formulas for implementation, review, design, and issue workflows" | docs/formulas.md:17–18 | No count is asserted; true of `install_formulas/`. `git diff v0.6.0..HEAD -- docs/*.md README.md` → no change | VERIFIED |
| No `docs/*.md` or `USING_*.md` asserts a formula/skill/agent count | docs/, USING_*.md, web/README.md | `grep -rnE '(twenty\|thirty\|[0-9]+) (formulas\|skills\|agents)'` → no match | VERIFIED |

Claim Verification Map extension: none needed. CI-health claims are proved with `gh run list --branch main`
and `gh run view <id> --log-failed`, and advisory claims with `.github/advisory-exceptions.json` and the
`py/*.in` pins, which the map's "grep the source" rule already covers.

## STALE (each with its fix)

- **S1 — README has no `af remoteonly`.** **Fix:** add `af remoteonly on|off|status` to the Command
  Reference (Agent lifecycle or Observability & configuration block). If the story is approved, also add a
  short Usage subsection: "Deliver on branches instead of pull requests" with the three commands, what still
  works (comments, reviews, merges, pushes to an existing PR branch), that it reaches running sessions, and
  that `on`/`off` run from a host shell. Each claim is checked against ADR-031 and the binary.
- **S2 — CHANGELOG has no entry for #150.** **Fix:** add a section for #150 above v0.6.0, either
  `## Unreleased` or `## v0.7.0 — <date>` per the operator's release decision at deliver. Every item is
  verified at GATE 3.
- **S3 — `mergepatrol` row undersold.** README.md:301 says "PR review, merge workflow". **Fix:** name what
  it now does, e.g. "merge workflow that resolves merge conflicts itself", matching
  `mergepatrol.formula.toml:397–485`.

## STORY-WORTHY (for Phase 2)

1. **Remote-only delivery: one switch, no new pull requests** (NEW 1a–1g). It is #150's headline. It kills
   a real pain for anyone running autonomous agents on a repository: agents that open pull requests you did
   not want (a shared repo, a pre-review phase, a fork you can't open PRs from), and no single place to stop
   it without editing every formula. It is demonstrable in 60 seconds from real output: `af remoteonly on`,
   one refused `gh pr create` with the agent-facing reason, `git push` going through, and
   `af remoteonly status` counting it. It fits the target phrases (Claude Code, autonomous agents,
   multi-agent orchestration) and is generic to any Claude Code user (hook-level refusal before the call).
2. **The daily audit caught it, the pins moved** (NEW 4). It fits the security positioning the operator
   set (#125): from 2026-12-02 main's daily audit flagged new advisories in semver, then filelock, orjson and the Go
   stdlib, and #150 moved every pin, including a fork swap (meteorjson) where no upstream fix exists. It
   can be shown with real CI runs (red scheduled runs → green merge run). Strong as a supporting beat.
3. **mergepatrol resolves merge conflicts itself** (NEW 2). High pain (conflicting agent PRs stall a
   queue), but a 60-second demo needs a real conflict run, and none is on record. Better as a supporting
   beat.
4. **github-issue key results you can measure** (NEW 3). A quality improvement to the issue-authoring
   agent; a supporting line, not a story.

Supporting refresh items for Tier A: S1–S3.
