# Announced-Features Ledger — stempeck/agentfactory

Cross-run state for marketing-cycle. One row per feature publicly told. Features in git
history but absent here are the untold backlog.

| Feature | Venue | Date | URL |
|---|---|---|---|
| agentfactory launch: formulas, SKILL.md→agent pipeline, crash/compression recovery, inter-agent mail, fidelity gates | Medium article "95% reliable agents give you 86% reliable workflows" | 2026-07-11 | https://medium.com/@glennstempeck/95-reliable-agents-give-you-86-reliable-workflows-b264170eb66c |
| Same launch story, short form (SKILL.md→agents, formula separation, docker factory floor) | LinkedIn post (Glenn's hook) | 2026-07-11 | (post URL not captured — lnkd.in shortlink used) |
| v0.1.0 release: 19 formulas, web console, dispatch pipeline, themed CHANGELOG | GitHub release + README landing page | 2026-07-11 | https://github.com/stempeck/agentfactory/releases/tag/v0.1.0 |
| agentfactory web console + Run telemetry (observability: the Floor view, per-step timing + per-run token/cost, honest degradation banner) | Medium article "I run a factory of AI agents. Here's the window into it." | 2026-08-03 | https://medium.com/@glennstempeck/i-run-a-factory-of-ai-agents-heres-the-window-into-it-ad0321bfce9f |
| Same story, short form (web console = the control room; telemetry; continuous improvement loop) | LinkedIn post (Glenn's edited short version) | 2026-08-03 | https://www.linkedin.com/posts/glenn-stempeck_i-run-a-factory-of-ai-agents-heres-the-share-7490182070434951168-Jwbi/ |
| v0.2.0 release: Run telemetry, multi-provider agents (OpenAI via gateway + gpt-* formulas), operator-only factory teardown, reliable improvement self-edits, web console Telemetry view, +5 formulas (24 total), +7 skills documented (10 total) | GitHub release + README/CHANGELOG refresh (PR #95) | 2026-08-03 | https://github.com/stempeck/agentfactory/releases/tag/v0.2.0 |
| Guided tour of the web console — every `--web` screen (Floor, Agent detail, Sling, Dispatch, Formulas, Telemetry, Settings, Prototypes), each tied to a #104-wave feature: self-recovering agents (Floor recovery badges), browser formula authoring (Formulas — was Roadmap "future"), honest telemetry (not-measured≠zero), trustworthy config (unknown keys ride through). 8 real Playwright screenshots. | Medium article "I run a factory of AI agents. Last time I cracked the door — here's every room." | 2026-08-23 | https://medium.com/@glennstempeck/in-my-factory-of-ai-agents-last-time-i-cracked-the-door-heres-every-room-a04f14babef0 |
| v0.3.0 release: self-recovery, durable memory & honest surfaces — README five new command families (`af memory`/`af statusline`/`af recovery`/`af fidelity`/`af config fingerprint`), Roadmap "browser formula authoring" corrected to shipped, `docs/recovery-model.md` context-exhaustion section, CHANGELOG v0.3.0 (PR #107) | GitHub release + README/CHANGELOG/docs refresh (PR #107) | 2026-08-23 | https://github.com/stempeck/agentfactory/releases/tag/v0.3.0 |
| #117 flagship "three things my factory couldn't do": third-party agent **plugins** behind a trust boundary (`af plugin list/install/verify` — consent on install, recorded provenance/content hashes, drift detection, shadow-name & non-embedded-role-template refusals, redeploy-survival; tools/integrations install from pinned commits), the **ChatGPT-subscription model gateway** (`af gateway auth import/status`, `quickstart.sh --litellm --litellm-auth=codex-subscription`, `af config models check --first`), and **stale-config relaunch fidelity** (every respawn rebuilds the launch the same way `af up` does; no token left in the tmux env; `af fidelity status` gains `interventions`/`effort` columns) | Medium article "Three things my agent factory couldn't do last month." | 2026-10-06 | https://medium.com/@glennstempeck/three-things-my-agent-factory-couldnt-do-last-month-4c98d4a7c1b4 |
| Tier A docs refresh for #117 (**no release cut this cycle**): README formula count 24→**26** (+`lineage`, +`rapid-soldesign`), skills 12→**13** (+`architecture-diagram`), new "Plugins & the model gateway" command block (`af plugin` family + `af gateway auth import/status`), quickstart `--litellm --litellm-auth=codex-subscription`; CHANGELOG `## Unreleased` section for #117 | GitHub README/CHANGELOG (PR #119, merged to `main` `82afc5a7`) | 2026-10-06 | https://github.com/stempeck/agentfactory/pull/119 |
| #124 **security** flagship, Tier A: new README "Security & reproducible installs" section — ADR-026 (every change keeps or strengthens every security control), bootstrap **convergence** (every `quickstart.sh` / `af install --agents` run brings each component to its pin and verifies it: sha256/sha512 digests, signed apt, pip `--require-hashes`; a required component that can't converge exits non-zero), pending Ubuntu security updates installed for the original build's packages, `convergence.json` (ADR-027), the daily CI advisory audit, trust-bounded plugins (ADR-025) and the `fable-secure` optional external-scanner scan-gate; CHANGELOG entry for #124 | GitHub README/CHANGELOG (PR #129, merged to `main` `0bf9f381`) | 2026-11-01 | https://github.com/stempeck/agentfactory/pull/129 |
| v0.4.0 release: security & reproducible installs (#124) first, then plugins + ChatGPT-subscription gateway + config-faithful relaunch (#117) and token economics (#111), plus #127 model-generation config; CHANGELOG folded into one `## v0.4.0 — 2026-11-01` (PR #131, closes the standing v0.4.0 tag gap); **first release with prebuilt binaries** (`af` + `webui`, linux amd64/arm64, `SHA256SUMS`) | GitHub release (Latest, tag → `eab2b02c`) | 2026-11-01 | https://github.com/stempeck/agentfactory/releases/tag/v0.4.0 |
| v0.5.0 release (#135; **release-only cycle**): agents run on the context window they really get (recorded window per identity, `WINDOW_MISMATCH` mail + `WINDOW` alarm, `unobserved` state, short-window launch refusal with `--accept-window`, `af config models check` measures the window, Claude Code pin 2.1.322); startup turns measured (`af telemetry startup`, 90,000-token budget, `STARTUP` alarm) and rulings pinned (`af memory pin/unpin`); af's own mail arrives in-process from sender `af`, plus `WORKFLOW_STALL` and the `stall` field in dispatch status; advisory findings become healing pull requests (`advisory-audit.sh` exit codes, `excused-fixable`, locked `agentic` + `advisory-heal` issues, `advisory-heal` dispatcher workflow, USING_ADVISORYLOOPS.md); new factories seeded from current configs (ADR-028); CHANGELOG `## v0.5.0` (PR #137); prebuilt binaries (`af` + `webui`, linux amd64/arm64, `SHA256SUMS`) | GitHub release (Latest, tag → `637fa507`) + CHANGELOG (PR #137) | 2026-11-15 | https://github.com/stempeck/agentfactory/releases/tag/v0.5.0 |
| #143 flagship "a reviewed plan becomes a pull request": two new agents. **`rapid-soldesign-engineer`** (`af sling --agent rapid-soldesign-engineer "<plan PR URL>"`) runs every phase in order; for each one a fresh `design-phase-impl` writes the spec and a fresh `fable-implement` builds it. Each phase must pass `make build && make test`, progress is committed to the PR as `engineering-progress.md` so an interrupted run resumes, and the run finishes on green CI and mails `COMPLETE`/`BLOCKED`; `--var start_phase`, `--var impl_name`. **`design-phase-impl`** writes one phase per dispatch and re-reads every file it touches. Supporting beats: the console Sling form comes pre-filled, the `feature-workflow` dispatch chain, per-step cost in `af telemetry report` and the console Telemetry view, the Floor **Up** button. Two real figures: a pipeline diagram and a live Sling screen | Medium article "GitHub issues turned into autonomous solution design, plan, implementation, code review with fixes ready to merge" (operator's title; drafted as "I hand my agent factory a reviewed plan. It hands me back a pull request.") | 2026-11-29 | https://medium.com/@glennstempeck/my-factory-could-already-take-a-github-issue-all-the-way-to-a-reviewed-design-and-a-phased-aaa59c59175e |
| Tier A docs refresh for #143: new README section "4. Hand the factory a reviewed plan, get back a pull request" (`rapid-soldesign-plan` → `rapid-soldesign-engineer`, or `design-phase-impl` + `fable-implement` one phase at a time; prerequisites: authenticated `gh`, working `make build`/`make test`, CI on pull requests), formula count 26→**28** (+`rapid-soldesign-engineer`, +`design-phase-impl`), the Floor **Up** button and session scrollback, telemetry as per-step timing, tokens and list-price dollars (turned on by `af install --agents` unless `--no-telemetry`), a pointer to prebuilt release binaries; CHANGELOG `## Unreleased` section for #143 | GitHub README/CHANGELOG (PR #145, merged to `main` `47a1df5e`) | 2026-11-29 | https://github.com/stempeck/agentfactory/pull/145 |
| v0.6.0 release (#143): two new agents take a reviewed plan to a pull request (`rapid-soldesign-engineer`, `design-phase-impl`, the `feature-workflow` dispatch chain); every formula step reports what it cost (`af telemetry report`, the console Telemetry view, 13-month / 250 MiB retention); agent panes keep their history, and the Floor restarts stopped work (**Up**, `open_step_id`/`open_step_title` in `af agents list --json`); LiteLLM 1.111.0 / gh 2.106.0 pins (ADR-030) and on-demand advisory heals; prebuilt binaries (`af` + `webui`, linux amd64/arm64, `SHA256SUMS`). #145 merged before the heading rename, so the tagged CHANGELOG still heads these entries `## Unreleased`; the cycle's state PR dates it on `main` | GitHub release (Latest, tag → `47a1df5e`) | 2026-11-29 | https://github.com/stempeck/agentfactory/releases/tag/v0.6.0 |
| Tier A docs refresh for #150: new README section "5. Deliver on branches instead of pull requests" (`af remoteonly on` / `off` / `status`; refused before the call runs whether via `gh` or an MCP tool, ADR-031; comments, reviews, edits, ready, merge, close and pushes to an existing pull request keep working; the fidelity gate, dispatch and `af done` follow the mode; `on`/`off` from a host shell only), the Command Reference line `af remoteonly on\|off\|status`, the Review formula row "a merge workflow that resolves merge conflicts itself", the `/github-issue` skill row "with key results you can measure"; CHANGELOG `## Unreleased` section for #150 | GitHub README/CHANGELOG (PR #152, merged to `main` `346c1df8`) | 2026-12-14 | https://github.com/stempeck/agentfactory/pull/152 |
| v0.7.0 release (#150): one switch stops new pull requests factory-wide so agents deliver on branches (`af remoteonly`, ADR-031 guard); mergepatrol resolves true merge conflicts itself (keeps both sides, regenerates, runs your tests, lands with `--merge`); `github-issue` key results that measure outcomes; pins off known advisories (litellm 1.112.2, filelock 4.4.2, semver 3.1.3, Go 1.27.5, Node.js 22.24.0, meteorjson for orjson PYSEC-2026-4403 to 4406); prebuilt binaries (`af` + `webui`, linux amd64/arm64, `SHA256SUMS`). #152 merged before the heading rename, so the tagged CHANGELOG still heads these entries `## Unreleased`; the cycle's state PR dates it on `main` | GitHub release (Latest, tag → `346c1df8`) | 2026-12-14 | https://github.com/stempeck/agentfactory/releases/tag/v0.7.0 |
| #157 flagship "a factory of agents need you to decide things ALL the time": the web console's **Decisions** page puts every question any agent is waiting on, across all open work, on one page (count in the nav; question, options and what each implies, PR/branch, halt meter); **Send to supervisor** / **Rephrase this**; under Decided each answer shows where it went (mail id or commit) and a stopped agent starts again; "Nothing needs you" only after a real sweep; the **supervisor is now the decision facilitator** (sweeps halt mail, open questions in design docs/plans on unmerged branches and PRs, feedback gates, review threads; carries answers back; only the operator answers, mail answers are notes); `af attach supervisor` answers from the same ledger; agents raise typed decisions (`fable-implement`); the watchdog leaves a waiting agent alone. Supporting beats: `quickdocker.sh --name` (more than one factory per repo), the daily advisory audit red 12-17 → 12-24 then green with gh 2.108.0 / OpenObserve v1.2.0 / LiteLLM 1.114.1. Three real read-only screenshots of the operator's console, including the decided dialog for this cycle's own release question (af-dbd3b326) | Medium article "A factory of agents need you to decide things ALL the time" (operator's title; drafted as "I used to tell my agents to 'just make a reasonable decision.' Now every question they have is on one page.") | 2026-12-27 | https://medium.com/@glennstempeck/a-factory-of-agents-need-you-to-decide-things-all-the-time-d4ebac7a9fee |
| Tier A docs refresh for #157: new README section "6. Answer what your agents ask, from one page" (Decisions page, Send to supervisor / Rephrase this, the supervisor's decision ledger, `af attach supervisor`, `af decision list --json`, upgrade pointer to USING_AGENTFACTORY.md#decisions); README getting-started corrected (`af up` starts the manager and the supervisor, "The supervisor is not a worker", `af sling --agent rapid-implement "<issue URL>"`, the manager slings agents and keeps in touch by mail); `quickdocker.sh --name` for more than one factory per repository; custom agents fall back to the generic autonomous template (README + docs/formulas.md); docs/agent-lifecycle.md (three SessionStart entries, identity from `CLAUDE.md`, mail to a specialist, autonomous agent + Decisions); CHANGELOG `## v0.8.0 — 2026-12-27` (Decisions, Haiku sub-agent routing, Also) renamed from Unreleased before the merge | GitHub README/docs/CHANGELOG (PR #159, merged to `main` `772c2862`) | 2026-12-27 | https://github.com/stempeck/agentfactory/pull/159 |
| v0.8.0 release (#157): every question your agents need you to answer is on one page (the web console's Decisions tab, the supervisor as decision facilitator, `af decision` verbs, typed decisions with options, a generic `autonomous` role template); the sub-agent steps you choose run on Haiku (`haiku_subagent_steps` in `models.json` under token economics, `af tokenomics status`, `"subagent_route": "off"`); console writes work at the first click on loopback; `quickdocker.sh --name`; ADR-030 amended; pins gh 2.108.0, OpenObserve v1.2.0, litellm 1.114.1 (+ `a2a-sdk` 1.1.0); fable-review and formula refinements; prebuilt binaries (`af` + `webui`, linux amd64/arm64, `SHA256SUMS`). The CHANGELOG heading was renamed on #159 before the merge, so the tag carries `## v0.8.0 — 2026-12-27`; notes published with soft wraps joined so the release page has no hard line breaks | GitHub release (Latest, tag → `772c2862`) | 2026-12-27 | https://github.com/stempeck/agentfactory/releases/tag/v0.8.0 |
| Tier A docs refresh for #165: new README section "7. Let an agent improve your repository, one proven pull request at a time" (`singularity` finds its own work; proves before it builds with a probe that fails today and a ruler it does not own, three runs of three; judged blind by three fresh sub-agents, two of three and no blocker; one issue and one pull request per kept version; your answer is the score; `af up singularity` / `af sling --agent singularity`, `singularity.py status` / `loop`; needs `gh`, Python 3 and a `pr-review-increment-workflow` dispatch workflow and label); §2 `af install --agents` fills `repos` from `origin` so the first `af up` starts the dispatcher, with `start_dispatch = false` for every other factory on the repository; §6 a code-review question is answered once on its review thread, agents sign PR comments with `[agent: <role>]`; Formulas table (twenty-nine, Self-improvement row) and Skills table (fourteen, `/singularity` row); Command Reference `af down` is scoped to this factory and refused to agents; `docs/agent-lifecycle.md` teardown paragraph (factory-scoped stops, exit 3, `.runtime/teardown.log`); CHANGELOG `## v0.9.0 — 2027-01-01` section for #165 | GitHub README/docs/CHANGELOG (PR #167, merged to `main` `0f5ae474`) | 2027-01-01 | https://github.com/stempeck/agentfactory/pull/167 |
| v0.9.0 release (#165): an agent that improves your repository one proven pull request at a time (`singularity`: ruler, blind judges, one PR per kept version, the merge as its score); agents can no longer stop your factory (any process descended from an agent session is an agent, factory-scoped stops and respawns, refused stop exits 3, `.runtime/teardown.log`, `make verify-teardown` in CI, ADR-021); answer a code-review question once on the pull request ("Settled on the pull request", `[agent: <role>]` signing, `af decision track`, ADR-033); new factories dispatch at once (`repos` from `origin`); also login shells skip the LiteLLM import, Codex CLI 0.180.0 with `gpt-6.2-sol` / `gpt-6.1-terra` / `gpt-6-luna` and `models-behind` (ADR-030), test tmux servers end with their process; `af` + `webui` linux amd64/arm64 binaries with `SHA256SUMS` | GitHub release (Latest, tag → `0f5ae474`) | 2027-01-01 | https://github.com/stempeck/agentfactory/releases/tag/v0.9.0 |

*LinkedIn (short-form) was **SKIPPED** this cycle by operator decision (#108: "I'll post the next
one to LinkedIn. Not this one."). The draft `cycle-af-c967c569-linkedin.md` stays ready with the
live Medium URL in its footer for reuse next cycle — no row is claimed because nothing was posted.*

*Cycle af-91fe0795 (2026-10-06): LinkedIn **SKIPPED** again — operator chose "Medium only" (recorded
on the publish checklist / #121). The short-form draft `cycle-af-91fe0795-linkedin.md` was approved
**READY** (#120) and stays reusable with the Medium URL in its footer — no row claimed, nothing was
posted. No **GitHub release** was cut this cycle: the operator merged PR #119 with no A/B/C release
decision, so #117 stays under CHANGELOG `## Unreleased` and the standing `## v0.4.0 — 2026-09-17`
release gap (token economics, #111) is still open for a future cycle.*

*Cycle af-a6b105d1 (2026-11-01): Medium **and** LinkedIn **SKIPPED**. Both drafts were operator-EDITED
on PR #129 and reconciled, then the operator chose not to post: "I'm not posting to social media for
now, no one reads it." Nothing was posted, so no social row is claimed. The drafts
`cycle-af-a6b105d1-medium.md` / `-linkedin.md` stay in the tree as unpublished. The release and README
carried this cycle. The v0.4.0 tag gap from the cycles above is closed.*

*Cycle af-4073aec6 (2026-11-14 to 2026-11-15): **release-only** by operator instruction ("skip straight
to the part where it publishes a release, no actually medium article or marketing this time"). No
Tier B drafts were written, Medium and LinkedIn are SKIP, and no social row is claimed. The v0.5.0
release and its CHANGELOG section are the only surfaces that told #135.*

*Cycle af-b6091b1a (2026-11-29): LinkedIn **SKIPPED** by operator decision (#144: "APPROVE + MEDIUM (no
LinkedIn)"). No short-form draft was written and no LinkedIn row is claimed. The operator published Medium
under his own title, with 4 topics of his choosing and no subtitle.*

*Cycle af-48b34859 (2026-12-14): Medium **and** LinkedIn **SKIPPED** by operator decision (af mail
af-f2832e91: "we will not be actually posting the Medium article or LinkedIn for this update, however we should
proceed with the release"). LinkedIn was never drafted ("Medium only", #151). The Medium draft
`cycle-af-48b34859-medium.md`, with its real refusal figure, is on `main` unpublished, so no social row is
claimed. The README and the v0.7.0 release are the surfaces that told #150.*

*Cycle af-2c7791e3 (2026-12-27): LinkedIn **SKIPPED** by operator decision (default "Medium draft only" plan on
#158, restated with the READY on af-73ff67de: "We will not post LinkedIn this round, only Medium (as published)").
No short-form draft was written and no LinkedIn row is claimed. The operator published Medium from revision 3,
under their own title, with 5 topics of their choosing (AI Agent, Agentic Ai, Agents, Decision Making, Ai Agents In
Action) and no subtitle. The release decision, the revision-2 EDITED and the READY came through the Decisions page
itself; the story approval came as a #158 comment and the revision-1 edits as inline review comments on #159.*

*Cycle af-d58272f2 (2027-01-01): Medium **and** LinkedIn **SKIPPED** by operator decision. The Medium draft was
approved READY on #167 ("APPROVE. I'll post to medium later, go ahead with finalizing and release."). Then, after
the merge, the operator's web-console mail af-7072fc49 said: "Not publishing to medium for now, wrap it up. Don't
expect that to happen." LinkedIn was never drafted ("Medium draft only" on #166). The approved revision 3
`cycle-af-d58272f2-medium.md` is on `main` unpublished, with its four real figures (singularity's own claim screen,
`singularity.py prove` output, and #170's judges section and header); its paste vehicle was removed in Phase 6.
No social row is claimed. The README (new section 7), `docs/agent-lifecycle.md`, the CHANGELOG and the v0.9.0
release are the surfaces that told #165.*

## Untold backlog (updated cycle af-d58272f2)
Now told (cycle af-d58272f2), in the README (new section 7 plus §2 and §6), `docs/agent-lifecycle.md`, the CHANGELOG
and the v0.9.0 release notes only, with no social piece: `singularity` head-on; the teardown-authority guard and
factory-scoped stops; PR-reply settlement of review questions; dispatch filled in at install. The LiteLLM-import fix,
Codex 0.180.0 with the gpt-6.x gateway models, and the test-hygiene items reach users through the release notes only.

Top 3 for next cycle (ranked):
1. **singularity, told with its score** (this cycle's flagship, unpublished). The approved revision 3 and its four
   figures are on `main`. What it lacks is the ending: #170 (singularity's first pull request, closes #169) is still
   open with no reviews. Once the operator decides it, `singularity.py status` has a real scoreboard for the figure
   that was dropped this cycle. Re-check the draft's line "`fable-review` and `fable-increment` go over it before I
   ever do" against whether the `pr-review-increment-workflow` label exists by then.
2. **Agents can no longer stop your factory** (#165, ranked #2 this cycle). Any process descended from an agent's
   session is refused a factory-wide stop (exit 3); stops act only on their own factory; `make verify-teardown`
   proves it against decoy factories in CI (ADR-021). A safety story that fits the security positioning (#125).
3. **The daily audit caught it, the pins moved** (carried #2; #165 adds the Codex 0.180.0 move and the audit's new
   `models-behind` report, which flags a harness pin that can't use a model a newer advisory-free release adds). Or the dogfooding story (carried #1), which this cycle's record
   strengthens: the marketing agent shipped the release of the agent that improves the repository it markets.

## Prior backlog (cycle af-2c7791e3)
Now told (cycle af-2c7791e3), on Medium and in the README (new section 6), docs, CHANGELOG and v0.8.0 release notes:
the Decisions tab and the supervisor as decision facilitator head-on; `quickdocker.sh --name` and the advisory-audit
pin moves as supporting beats. Haiku sub-agent routing, first-click console writes and the fable-review refinements
reach users through the README/release notes only (token economics stays off social per #125).

Top 3 for next cycle (ranked):
1. **The dogfooding story, told head-on** (carried for many cycles, now with real material): this cycle's marketing
   agent raised its own release question on the Decisions page, the supervisor found the article's own
   READY/EDITED/SKIP form on its pull request, and the operator answered both there; the agent then cut v0.8.0. The
   decided-dialog figure already exists. Needs a fresh angle beyond the Decisions article, not a repeat of it.
2. **The daily audit caught it, the pins moved** (carried #3; now two real instances): red 2026-12-02 → 12-14
   (#150, incl. the meteorjson fork swap) and 2026-12-17 → 12-24 (#157), each green at the merge; ADR-030's amended
   rule (a pin never moves below the version it already holds). Fits the security positioning (#125).
3. **Deliver on branches instead of pull requests** (`af remoteonly`, #150; carried #1). The approved-shape Medium
   draft `cycle-af-48b34859-medium.md` and its real figure are on `main`, unpublished; re-verify its claims against
   the then-current `af` first.

## Prior backlog (cycle af-48b34859)
Now told (cycle af-48b34859), in the README (new section 5), the CHANGELOG and the v0.7.0 release notes only:
`af remoteonly` head-on; mergepatrol's conflict resolution as one formula-table phrase plus a release-notes
section; `github-issue` key results as one skill-table phrase; and the #150 pins. None of it has a social piece.

Top 3 for next cycle (ranked):
1. **Deliver on branches instead of pull requests** (`af remoteonly`, #150). The approved-shape Medium draft
   `cycle-af-48b34859-medium.md` is on `main`, with a real-output figure (two refusals, two admits,
   `af remoteonly status` counting them). The operator can post it whenever they come back to social;
   re-verify its claims against the then-current `af` first.
2. **The issue-to-merge chain, run for real** (carried #1 from af-b6091b1a). Tell `feature-workflow` with one
   real run's result and its per-step cost. It still needs a real run and the dispatch labels.
3. **The daily audit caught it, the pins moved** (#150; pairs with the carried "advisory findings become
   healing pull requests", #135). It is demonstrable from real CI: twelve red scheduled runs from 2026-12-02,
   then green on 2026-12-14 at `3a3cbe48`, including a fork swap (meteorjson) where no upstream fix exists.
   It fits the security positioning (#125).

Still untold (carried): **mergepatrol resolves merge conflicts itself**, to be told once a real resolution is on
record; agents run on the context window they really get (#135); the dogfooding story told head-on; the durable
memory vault ("recover AND remember"); a reference security-scanner integration for `fable-secure` (#128), to be
told when it ships.

## Prior backlog (cycle af-b6091b1a)
Now told (cycle af-b6091b1a): #143's two new agents, `rapid-soldesign-engineer` and `design-phase-impl`,
head-on in Medium, the README (new section 4) and the v0.6.0 release. Supporting beats got one paragraph
each in the article, plus README and release notes: per-step cost (`af telemetry report`), the Floor **Up**
button, pane scrollback, and the `feature-workflow` dispatch chain. The article claims no run result.

Top 3 for next cycle (ranked):
1. **The issue-to-merge chain, run for real.** The operator's own title points here ("GitHub issues turned
   into autonomous solution design, plan, implementation, code review with fixes ready to merge"). Tell
   `feature-workflow` (plan → engineer → `fable-review` → `fable-increment`) with one real run's result and
   its per-step cost from `af telemetry report`. It needs a real run first: this cycle claimed none, and the
   dispatch labels don't exist in this repo (no `LABELS` reply at deliver).
2. **Advisory findings become healing pull requests** (#135, carried #1 from af-4073aec6). v0.6.0 adds
   on-demand heals: any red audit of the default branch files its healing issues, including one started by
   `gh workflow run test.yml`. It fits the security positioning (#125). Confirm the dispatcher route on a
   real advisory before telling it.
3. **Agents run on the context window they really get** (#135, carried). HIGH pain and reach, never told
   as a story. Demo: one `WINDOW` alarm line and one refused `af up`.

Still untold (carried): the dogfooding story told head-on (this cycle the agent cut v0.6.0 with binaries
within minutes of the merge); the durable memory vault with pinned rulings, as "recover AND remember"; a
reference security-scanner integration for `fable-secure` (#128, still OPEN), to be told when it ships.

## Prior backlog (cycle af-4073aec6)
Now told (cycle af-4073aec6), in the v0.5.0 release notes and CHANGELOG only: all of #135. None of it has
a README section or a social piece. The strongest #135 items are still untold as stories (see Top 3).

Top 3 for next cycle (ranked):
1. **Advisory findings become healing pull requests** (#135): a red scheduled audit files a locked
   issue, the `advisory-heal` dispatcher workflow takes it through fable-implement / fable-review /
   fable-increment to a PR, and the operator merges. This fits the security positioning the operator set
   (#125). This cycle showed the same fable chain end to end: #138 (labelled `advisory-heal`)
   became PR #139 (`af/fable-implement-fd5e3f`), which went through review threads T1–T5 and
   fable-increment fixes, was merged as `ef5287e7`, and closed #138. Before telling it, confirm which
   dispatcher route launched #139. #138 was a CI-timeout fix, not an advisory, so tell the mechanism with an honest example.
2. **Agents run on the context window they really get** (#135): ranked first for pain and reach in
   this cycle's ranking. Every Claude Code user can be handed a smaller window than declared without
   being told. Demo: one `WINDOW` alarm line and one refused `af up`.
3. **A reference security-scanner integration for `fable-secure`** (#128, still OPEN): tell it when it
   ships, not before.

Still untold (carried): the dogfooding story told head-on (this cycle: the agent held a release on red
CI, routed the blocker, and cut v0.5.0 with binaries once main was green); the durable memory vault,
now with pinned rulings (`af memory pin`), as "recover AND remember".

## Prior backlog (cycle af-a6b105d1)
Now told (cycle af-a6b105d1), on GitHub surfaces only: the **security / supply-chain** story (#124:
convergence, integrity verification, daily advisory audit, ADR-026/027) in the README and the v0.4.0
release; **token economics** (#111) reaches users through the v0.4.0 release notes. Both were drafted for
social and not posted. The operator rejected token economics as a social story ("played-out and old",
#125).

Top 3 for next cycle (ranked):
1. **A reference security-scanner integration for `fable-secure`** (#128, OPEN): the next visible step
   of the "most secure way to run multi-agent orchestration" positioning the operator set on #125
   (the operator named DefenseClaw). Tell it when #128 ships, not before; no claim of a bundled scanner until then.
2. **The dogfooding story, told head-on**: an agent that runs its own repo's marketing cycle, including
   cutting this release. It has surfaced obliquely for several cycles and is still never its own piece.
3. **The durable memory vault** (`af memory`): agents that remember across teardowns. It pairs with
   self-recovery as "recover AND remember" and has never been told head-on.

## Prior backlog (cycle af-91fe0795)
Now told (cycle af-91fe0795): third-party **plugins** + the trust model (`af plugin` family) head-on;
the **ChatGPT-subscription gateway** (`af gateway auth`, `--litellm-auth=codex-subscription`);
**stale-config relaunch fidelity** (`af fidelity status` interventions/effort). Documented in Tier A
but NOT yet storied: `lineage`, `rapid-soldesign`, `/architecture-diagram`.

Top 3 for next cycle (ranked): (1) **Token economics** — `af tokenomics`, `af telemetry
compare`/`band`, operator `--input-digest` attestation (v0.4.0/#111; still untold, strongest
candidate and it closes the standing release gap); (2) the **dogfooding story** told head-on — an
agent that runs its own repo's marketing cycle (surfaced obliquely for cycles, never its own piece);
(3) the **durable memory vault** (`af memory` — agents remember across teardowns), pairs with
self-recovery as "recover AND remember".

Prior (cycle-3) — now told: the full web console screen tour (all 8 `--web` screens); self-recovering
agents (surfaced via the Floor screen only, not head-on); browser formula authoring (told as the
Formulas screen + Roadmap line corrected); honest telemetry/config as framing. Still untold:
- **Self-recovering agents, head-on** (context-exhaustion recycle → resume on the open step) — only shown obliquely via the Floor screen this cycle; the strongest ranked candidate, never its own story
- **Durable memory vault** (agents remember across teardowns) — never told; pairs naturally with self-recovery ("recover AND remember")
- Fable agent family: fable-implement / fable-increment / fable-review / fable-secure (#83) — named in the formula table only, never a story
- Autonomous dispatch pipeline: label matching, issue→PR handoff, cycle locking, phase advancement (#38, #79) — got a first visual via the Dispatch screen, never told head-on
- Multi-provider agents (`gpt-*` formulas + gateway) — documented cycle-2, never its own story
- Per-agent model selection + in-session gate continuation (`af done --phase-complete --gate`) (#81)
- Marketing-cycle itself (the dogfooding story — an agent that markets its own repo; surfaced obliquely, never told head-on)
- Machine-readable JSON contracts (`af agents/dispatch/formula ... --json`), `af handoff`, `af watchdog`
