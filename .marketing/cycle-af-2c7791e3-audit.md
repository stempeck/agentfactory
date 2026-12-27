# Cycle af-2c7791e3 — Audit

Assignment (bead af-2c7791e3): "https://github.com/stempeck/agentfactory/pull/157". This is a full cycle:
audit, story, Tier A, Tier B drafts and publish support. The subject is the work merged in PR #157
(resolves #156).

## Snapshot (live, 2026-12-27)

- Description: "Multi-agent orchestration CLI for Claude Code — declarative TOML workflows, autonomous
  agents, context-compression recovery, inter-agent mail." This is unchanged from last cycle.
- Topics: 18 — agentic, agentic-ai, agentic-coding, agentic-workflow, claude, claude-code, claude-skills,
  enterprise, agentfactory, ai-agents, agent-framework, anthropic, autonomous-agents, cli, golang,
  llm-orchestration, multi-agent-systems, workflow-automation. All four runbook primary discovery topics
  (claude-code, ai-agents, multi-agent-systems, agentic-ai) are present. This is unchanged.
- Latest release: **v0.7.0**, published 2026-12-14T12:50:03Z (tag → `346c1df8`), with assets
  `agentfactory_v0.7.0_linux_amd64.tar.gz`, `agentfactory_v0.7.0_linux_arm64.tar.gz` and `SHA256SUMS`.
  No release contains #157.
- Homepage: https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e
  (the cycle af-b6091b1a article; passes the runbook `### homepage-allowlist` prefix `https://medium.com`).
  A plain `curl` gets HTTP 403, which is Medium's bot wall, not a dead page. This is unchanged.
- Pinned repositories (`stempeck`): agentfactory, stempeck. This is unchanged.
- Main CI: the `test` workflow on `6bebcd73` (push, the #157 merge) is green, and so are the scheduled runs
  on 2026-12-25, 12-26 and 12-27. The eight scheduled runs before it, on `4117dc12` (2026-12-17 to
  2026-12-24), failed only `advisory-decay` (every other job is skipped on a schedule). Run 51516977901
  (2026-12-24) lists `UNEXCUSED` advisories against `cli/cli 2.106.0` (GHSA-jxhj-jfw3-9f2v) and
  `openobserve/openobserve v1.1.2` (GHSA-w566-g8gq-53q4, GHSA-4pxj-j4h7-jv5f, GHSA-rfwh-rhf9-rpjf and
  more). #157 moved gh to 2.108.0 and OpenObserve to v1.2.0.
  *Corrected in Phase 4:* the same run also lists 27 UNEXCUSED advisories against `BerriAI/litellm
  1.112.2` (and 15 against OpenObserve, 1 against gh). The first red run, 49983085413 (2026-12-17), lists
  22 against litellm and 1 against gh. #157 also moved litellm to 1.114.1.
- This factory: `af decision list --json` → `state: ok`, supervisor `running: true`, last sweep
  2026-12-27T14:53:53Z `complete: true`, `open: []`, `decided: []`. `af tokenomics status` → tokenomics
  on, sub-agent model routing on, 24 eligible steps from `models.json` `haiku_subagent_steps`,
  `route_model=0` (no routed launch recorded yet).

## Development since the last cycle

`git log v0.7.0..origin/main --oneline`:

- `4117dc12` (#155): marketing close-out state for cycle af-48b34859 (v0.7.0 CHANGELOG date, ledger,
  report). It is not a product change.
- `6bebcd73` (#157, resolves #156): 307 files, +47,928 / −2,573. Its PR body ("What you get") is the
  feature list below. #157 did not touch `README.md` or `CHANGELOG.md`; it updated USING_AGENTFACTORY.md,
  USING_TOKENOMICS.md, web/README.md and the other USING_* pages.

## NEW (untold features — none of these has a ledger row)

All of #157 is untold. Nothing from it is in the README, the CHANGELOG or any release.

1. **The operator decision ledger and the web console's Decisions tab** (headline of #157).
   - Every question any agent is waiting on, across all open work, is on one page (nav item
     "Decisions" with an open count, `web/internal/web/static/index.html:25`, view at `:551`).
   - Each decision shows its question, its options with what each implies, the pull request or branch it
     belongs to, and a meter for how long an agent has been halted on it. Filters: Open / Rephrasing /
     Decided, halted only, by source (mail, document, feedback gate, review), PR vs branch.
   - Answer with one click (**Send**), or ask for a **Rephrase**; the supervisor rewrites the question
     and puts it back. Under Decided, each answer shows where it landed (mail id, or commit). A stopped
     agent that was waiting is started again (`supervisor.md.tmpl` "After proof of delivery … run
     `af up <agent>`").
   - "Nothing needs you" appears only after a complete sweep; a ledger read error is shown as an error,
     never an empty list (`supervisor.md.tmpl` "The Chat Door").
   - The supervisor's role changed: it is the **decision facilitator** — it "never takes a formula and is
     never slung one" (`internal/templates/roles/supervisor.md.tmpl:5`; `internal/cmd/seed_configs.go:34`
     description "Decision facilitator: keeps the operator's decision ledger and delivers the operator's
     answers; takes no formula work"). A fresh factory starts it: `.agentfactory/startup.json` `agents`
     went from `["manager"]` to `["manager","supervisor"]`, and `startup.json` is a seeded config
     (`seed_configs.go:23`).
   - Only the operator answers: an answer by mail is recorded as a note and leaves the question open
     (`supervisor.md.tmpl` "Never Answers for the Operator").
   - CLI: `af decision list|raise|track|answer|rephrase|restate|note|withdraw|reopen|intake|sweep|deliver|form`
     (`af decision --help`). `af attach supervisor` answers from the same ledger.
   - Formulas raise typed decisions: `fable-implement` calls `af decision raise`.
2. **Run the sub-agent steps you choose on Haiku** — `models.json` `haiku_subagent_steps`; while token
   economics is on, sub-agents launched from those steps run on the profile's Haiku-class model; the main
   session keeps its model; never refuses a launch; `af tokenomics status` lists eligible steps and routed
   launches; off with `"subagent_route": "off"` in `startup.json` `tokenomics` or `af tokenomics off`.
   This repo's factory opts in 24 read-and-report steps across seven formulas.
3. **Every web console write works at the first click** — Decisions Send/Rephrase, Prototypes Send and
   formula editor Save/Generate need no session token on the default loopback console; a non-loopback
   bind still requires it.
4. **More than one factory per repository** — `quickdocker.sh owner/repo --name <name>` creates
   `af_<name>`; `--shell`, `--web`, `--codex-auth` take the same `--name`.
5. **Advisory issues never send a pin backwards** — ADR-030 amended: a pin never moves below the version
   it already holds; every advisory-decay issue states the rule; the LiteLLM pin is described as living
   in the gateway's hash lock.
6. **Up-to-date components** — GitHub CLI 2.106.0 → 2.108.0; OpenObserve v1.1.2 → v1.2.0 (data directory
   migrates on first start; quickstart refuses the downgrade); litellm 1.112.2 → 1.114.1 plus `a2a-sdk`
   1.1.0; orjson leaves the gateway lock. `make test` fails if a pin falls back or an advisory exception
   excuses nothing.
7. **Faster, more portable formulas** — fable-review drops its mutation-check phase and runs head and
   base suites in one background runner, using the repository's own test command; improve-agent writes
   lessons that hold in any repository; design-v7, design-plan-impl, fable-implement, lineage,
   rapid-soldesign-plan and ultra-review pass long prompts and ground truth as files.
8. Smaller items with no operator-facing beat: ADR-007 "hooks never block" written up
   (`docs/architecture/adrs/ADR-007-hooks-never-block.md`); `/perfeval-agent` can now investigate one
   formula step (keep-or-delete verdict); an `autonomous.md.tmpl` fallback role template.

Carried untold (from the ledger's backlog): `af remoteonly` social piece (draft on `main`, unpublished);
the issue-to-merge chain run for real; "the daily audit caught it, the pins moved" (now with a second
instance, above); mergepatrol conflict resolution on record; agents run on the context window they really
get (#135); the dogfooding story; the durable memory vault; a `fable-secure` reference scanner (#128).

## Claim-verification pass (README + docs/)

Map used: runbook `## Claim Verification Map` (commands → `internal/cmd/` and `af <cmd> --help` on the
installed `af v0.7.0-2-g6bebcd7`; formulas → `internal/cmd/install_formulas/`; skills →
`internal/cmd/install_skills/`). The map has no row for role-template and agent-role claims; this pass
verified them against `internal/templates/roles/*.md.tmpl`, `internal/templates/identity.go` and
`internal/cmd/seed_configs.go`, and that row was added to the runbook map (`approach.md` `## Claim Verification Map`) in this step, so it rides the same commit as this audit.

| Claim (file:line) | Verdict | Evidence |
|---|---|---|
| README:315 "Twenty-eight formulas" + table lists 28 names | VERIFIED | `ls internal/cmd/install_formulas/*.formula.toml \| wc -l` → 28; table rows 5+9+4+2+2+6 = 28, every name present |
| README:328 "Thirteen skills" + 13 rows | VERIFIED | `ls -d internal/cmd/install_skills/*/` → 13, names match the table |
| README:124–125 release binaries since v0.4.0 | VERIFIED | v0.7.0 assets: linux amd64/arm64 tarballs + `SHA256SUMS` |
| README:413–414 `af install --agents` turns telemetry on, `--no-telemetry` | VERIFIED | `af install --help` `--no-telemetry` text |
| README:464–537 every Command Reference verb and flag | VERIFIED | `af <cmd> --help` for each: up/down/attach/install/remoteonly; mail send/inbox/read/reply; sling/formula agent-gen/prime/done; telemetry on/off/status/report/usage/band/compare/rebuild (+ `--agent/--instance/--model/--step/--since/--until/--json`); tokenomics on/off/status; improvement on/off `--agent`; config models show; config fingerprint `--json`; recovery reset; memory add/list/show/status; statusline on/off/status/render; fidelity on/off/status `--agent`; plugin list/install/verify `--all`/check/remove; gateway auth import `--from` / status `--json` |
| README:383–389 `quickdocker.sh --web`, web/README covers multiple factories | VERIFIED | `web/README.md:118` "Multiple factories", `:135` `--name <name> --web` |
| README:405–407 non-loopback bind requires a session token | VERIFIED | #157 body: "A console bound to a non-loopback address still requires the token" |
| README:166–167, docs/agent-lifecycle.md:12–14 `af install supervisor` | VERIFIED | USING_AGENTFACTORY.md:104 keeps it |
| README:180–184 "start the supervisor for autonomous work … runs independently, picks up mail" | **STALE** | `supervisor.md.tmpl:5` "You are not a worker. The supervisor never takes a formula and is never slung one"; USING_AGENTFACTORY.md:84–86 |
| README:191 `af sling --agent supervisor "Fix the auth bug in login.go"` | **STALE** | same; USING_AGENTFACTORY.md:496/606 now sling to `researcher` |
| README:201–205 manager delegates to the supervisor by mail | **STALE** | USING_AGENTFACTORY.md §6 dropped "Send tasks to the supervisor" in #157 |
| README:286–287 "falls back to the generic supervisor template" | **STALE** | `internal/templates/identity.go:28` `templateRole = entry.Type` → `autonomous.md.tmpl`; USING_AGENTFACTORY.md:727, :795 |
| README:348–356 web console screen list | VERIFIED but incomplete | lists no Decisions page (`index.html:25`); added as a NEW item, not a stale claim |
| docs/formulas.md:103 "falls back to the generic supervisor template" | **STALE** | `identity.go:28` |
| docs/agent-lifecycle.md:77 `af mail send supervisor -s "Fix auth bug"` | **STALE** | `supervisor.md.tmpl:5` |
| docs/agent-lifecycle.md:84–85 "A supervisor started with `af up supervisor` … picks up mail and works" | **STALE** | `supervisor.md.tmpl:5` |
| docs/agent-lifecycle.md:51–58 SessionStart runs `af prime --hook && af mail check --inject`; `af prime` outputs the role template | **STALE** (since #104, not #157) | `internal/claude/config/settings-autonomous.json:81–96` declares three separate entries (`af prime --hook`, `af mail check --inject`, `af memory check --inject`); `internal/cmd/prime.go:280–281` "a hook prime delivers no identity"; USING_AGENTFACTORY.md:393 |
| docs/agent-lifecycle.md:30 `af up manager supervisor` | VERIFIED | a valid invocation |
| CHANGELOG.md | **STALE** (missing) | no entry for #157; top section is `## v0.7.0 — 2026-12-14` |

## STALE (each with its fix)

1. **README §2 (lines 180–184).** Replace "Or start the supervisor for autonomous work: `af up supervisor`
   # runs independently, picks up mail" with `af up` (starts the agents in `.agentfactory/startup.json` —
   the manager and the supervisor — and the watchdog) and one line that the supervisor keeps your
   decisions; it is not a worker.
2. **README §3 (line 191).** Replace `af sling --agent supervisor "Fix the auth bug in login.go"` with a
   specialist dispatch, `af sling --agent rapid-implement "<issue URL>"` (the USING_AGENTFACTORY.md §6
   example).
3. **README §3 (lines 201–205).** Drop the supervisor as the mail target. Keep the point that the
   manager slings or mails specialist agents, with a specialist example.
4. **README "Creating Custom Agents" step 3 (lines 286–287).** "falls back to the generic supervisor
   template" → "falls back to the generic autonomous template".
5. **docs/formulas.md:103.** Same fix as 4.
6. **docs/agent-lifecycle.md:77.** Change the example recipient from `supervisor` to a worker agent
   (`researcher`, as USING_AGENTFACTORY.md now uses).
7. **docs/agent-lifecycle.md:84–85.** Replace with: an autonomous agent needs no operator attention — it
   picks up mail and works; the supervisor collects what agents need you to decide (link the README
   Decisions section).
8. **docs/agent-lifecycle.md:51–58.** State the three separate SessionStart entries (`af prime --hook`,
   `af mail check --inject`, `af memory check --inject`), and that the hook prime adds session state and
   the current step, while identity comes from the agent's `CLAUDE.md`, which the harness loads.
9. **CHANGELOG.md.** Add a `## Unreleased` section for #157 (renamed to the release heading if a release
   is cut at deliver).

Additions (NEW, not stale) for the Tier A refresh, subject to the GATE-2 story choice: a README section
for the Decisions tab; Decisions in the Web Console screen list; `af decision list` in the Command
Reference; `haiku_subagent_steps` in Observability; `--name` in the Docker install section.

## STORY-WORTHY (for Phase 2)

1. **Every question your agents raise, on one page, answered with one click** (#157 headline: the
   Decisions tab + the supervisor as decision facilitator). Pain: high — the operator otherwise chases
   questions through mail, unmerged design docs, review threads and sessions, or tells agents to "make a
   reasonable decision". Demonstrable: a real Decisions page screenshot with a real raised decision
   (`af decision raise` → page → Send → Decided shows the mail id). Fit: multi-agent orchestration,
   autonomous agents. Reach: every operator running more than one agent.
2. **The daily audit caught it, the pins moved — twice** (#157 + #150): eight red scheduled runs
   2026-12-17 → 12-24 on litellm 1.112.2 / gh 2.106.0 / OpenObserve v1.1.2 advisories (litellm added in
   Phase 4), green at the #157 merge; ADR-030 now
   says a pin never moves backwards. Fits the security positioning the operator set on #125. Real CI
   output is the figure.
3. **Run the sub-agent steps you choose on Haiku** (`haiku_subagent_steps`). Demonstrable from
   `af tokenomics status` (24 eligible steps), but no routed launch or saving is on record yet
   (`route_model=0`), and the operator rejected token economics as a social story on #125.
4. Supporting beats: more than one factory per repository (`quickdocker.sh --name`); console writes at
   the first click; faster fable-review.
