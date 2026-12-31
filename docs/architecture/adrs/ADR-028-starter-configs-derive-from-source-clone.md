# ADR-028: Starter configs derive from the bootstrapping source clone; af ships no copy of them

**Status:** Proposed
**Date:** 2026-10-18 (issue #654, `.designs/654/design-doc.md` — cited as text: the OSS repository
does not carry `.designs/`; revised by the PR #655 review)
**Amended:** 2026-12-28 (#880, the dispatcher half of decision 7)

## Context

`af install --init` used to write a new factory's starter configs from Go literals in
`internal/cmd/install.go`. Those literals drifted from the tracked `.agentfactory/` configs the
agentfactory repo actually runs on, so every fresh factory started from a 2-agent scaffold far
behind the tracked roster and dispatch configs, and keeping them current took dedicated re-sync
commits — a Go edit per config change.

There is more than one agentfactory: the pro and OSS variants track different agents in their
`.agentfactory/` configs (`models.json` pins, `startup.json` `watchdog_agents`, `dispatch.json`
mappings). A repository bootstrapped from either must get that variant's configs. And
`agents.json` is not a starter config at all: `af install --agents` generates it from the formulas
installed in the repository being bootstrapped, so its contents are unique to that repository.

The configs are also transplanted into a *foreign* project. Bytes that are right for the
agentfactory repo (its own repos, cron triggers, factory name, gateway-bound model pins) are
wrong — and in the dispatcher's case actively harmful — anywhere else.

## Decision

1. **Derived from the clone, never copied into af.** `resolveAFSource` (`internal/cmd/formula.go`)
   picks `AF_SOURCE_ROOT` when set, else the source tree `af` was built from (`-X main.sourceRoot`,
   `Makefile`). The seed reads that clone's working-tree `.agentfactory/` (uncommitted edits
   included; no runtime git dependency), so a factory bootstrapped from pro gets pro's configs and
   one bootstrapped from OSS gets OSS's. The binary carries no mirror of those files: a mirror holds
   one variant's agent names and has to be re-synced by hand whenever the tracked files change.

2. **`agents.json` is af's own.** A fresh factory's `agents.json` holds only the built-in manager
   and supervisor roles (`builtinRoleEntries`, `internal/cmd/seed_configs.go`), per ADR-020 D1; the
   rest of the roster is what `af install --agents` generates in that repository. No clone's
   `agents.json` is ever read.

3. **No source tree, no derived configs.** When no clone resolves, only the files a factory cannot
   run without and af itself owns are written — `agents.json`, `messaging.json` (`all` = the
   built-in roles) and `factory.json` (`config.DefaultFactoryConfigJSON`). Every other member is
   logged `not-seeded (no agentfactory source tree)` and one notice names them and
   `AF_SOURCE_ROOT`.

4. **A closed name list is the manifest and the allowlist.** `seedConfigNames`
   (`internal/cmd/seed_configs.go`) names every seeded file. Only those names are ever read from a
   clone, so machine-local files in a source checkout (`telemetry.json`, `secrets/`, gate files)
   can never be transplanted. `.agentfactory/litellm.codex-subscription.yaml` is deliberately
   absent: quickstart writes it only for a subscription-mode factory.

5. **Stat first, all-or-nothing over what will be written.** A name that already exists in the
   target factory is `kept-existing`: it is never resolved, sanitized or validated, so a drifted
   clone cannot break `--init` on a populated factory. `litellm.yaml` is seeded only when
   `models.json` is seeded with it, because the two are a coherent pair. Every to-be-written
   candidate is resolved and validated before anything is written; one refusal writes nothing.

6. **Hard errors under a resolved clone.** For a to-be-written name, a missing file, invalid JSON,
   an unknown key (strict decode — this binary does not know the key, so the clone is newer than
   the binary), or a failed validation is a hard error carrying the remedy. The one exception is a
   `messaging.json` or `factory.json` the clone lacks: af owns content for both (decision 3), so it
   writes that content and the provenance line says the clone lacked the file; a member that is
   present but unreadable is still a hard error. Agent references are
   checked against the roster the factory will hold: `startup.json` and `dispatch.json` against the
   built-in roles plus one agent per formula `--init` installs (the agents `af install --agents`
   generates), `messaging.json` against the `agents.json` actually written, because the mail router
   rejects an unknown member when it loads. A reference that only fails against an operator's
   pre-existing `agents.json` is a warning, because that file is the operator's, not the seed's.

7. **The sanitizer is a property, not a key list.** A seeded config must not carry the agentfactory
   repo's project identity or machine substrate, and must not arm the dispatcher (reversed by the 2026-12-28 amendment below):
   - identity and substrate keys are rewritten — the factory `name` is re-derived from the project
     directory, model pins to non-portable profiles are dropped, startup `telemetry` `"on"`
     becomes `"default"` when the factory has no `telemetry.json`, and startup `improvement` `"on"`
     becomes `"default"` unless the factory's `.improvement-hook` already reads `on` (`--init`
     never arms the improvement hook);
   - dispatcher triggers are neutralised — `repos` is emptied and `crons` dropped — so the seeded
     `dispatch.json` loads as not-configured and the dispatcher friendly-skips until the operator
     opts in (reversed by the 2026-12-28 amendment below);
   - every effective rewrite is reported as a `sanitized:` record on stdout and in
     `.agentfactory/.config-seed.log`.

   The dispatcher half of the property is enforced at seed time, not only in CI. The seam
   re-parses its sanitized `dispatch.json` with `config.ParseDispatchConfig`, the loader's own
   validation, and refuses to write it unless the verdict is the `ErrMissingField`
   not-configured skip (reversed by the 2026-12-28 amendment below). Run on the seed with its
   repository removed, a section that arms the dispatcher without `repos` therefore fails the
   seed loudly.

**Rejected alternative:** an embedded mirror of the tracked configs (`internal/cmd/install_configs/`)
kept by a `make sync-configs` target and a drift test, as the no-clone fallback. It shipped one
variant's agent names into every binary built from the tree, including the OSS one, and stayed
current only by hand.

## Amendment (2026-12-28 — issue #880)

The dispatcher half of decision 7 is reversed. The new rule:
- the clone's `repos` is always discarded;
- `repos` is the GitHub repository that the factory root's own `origin` remote names, or empty
  when the root is not the top of a git checkout, its origin cannot be read, or its origin is not
  a plain GitHub URL;
- `crons` is still dropped;
- the seed-time gate still runs, on the seed without its repository, and refuses a section that
  arms the dispatcher without `repos`. It runs before the checkout's repository is attached, so
  it cannot catch a section that only works alongside `repos`; a test that classifies every
  `DispatchConfig` field, and every field of its kept element structs, is that guard.

Why: the operator's correction on issue #880 was that the empty list and a dispatcher that stays
off were never requirements. The one standing rule is that a new factory must not work on
agentfactory's own issues, and the clone's `repos` is what named them. A factory dispatching on
its own project's repository breaks no rule, and a seeded factory now starts its dispatcher at
`af up` with nothing to edit.

Against the question [ADR-026](ADR-026-most-secure-way-to-run-an-agent.md) asks of every
change, which control it touches and whether it keeps or strengthens it: the control touched is
decision 7's seed property, and the part that changes is "must not arm the dispatcher". What the
empty list stopped, the clone's repository transplanted into a new factory, stays stopped, so the
standing rule above (the design's C-3) is kept by construction: the clone's `repos` is discarded
unconditionally, and the only value the seed can write is the one read from the factory root's
own `origin`, so nothing the clone holds can name the repository a new factory works on. What is
dropped is the dispatcher staying off, which the operator ruled was never a requirement. The
surface this opens, whoever can apply the trigger label, is an accepted cost below (design risk
R6).

Design: `.designs/880/design-doc.md` (cited as text, as the Date line does for `.designs/654`).

## Consequences

**Accepted costs:**
- An `af` built by hand (no `-X main.sourceRoot`) and run without `AF_SOURCE_ROOT` gives a new
  factory no `dispatch.json`, `startup.json`, `models.json` or `litellm.yaml` until `--init` is
  re-run with a clone; the documented flows (quickstart, `make install`) always resolve one.
- Between the first `--init` and `af install --agents`, a seeded `startup.json` can name formula
  agents the factory does not have yet; `af up` warns about them until `--agents` runs.
- A clone newer than the binary that adds a formula agent to `startup.json` or `dispatch.json` is
  refused until `af` is rebuilt from that clone, the same remedy as an unknown key.
- Two factories on one repository both dispatch, unless every factory but one turns its dispatcher
  off with `start_dispatch: false` in `startup.json` (`af config startup set`, once
  `af install --agents` has run there) and stops one that is already running (`af dispatch stop`).
- Issues already carrying the trigger label are dispatched at the first `af up`.
- Anyone who can apply the trigger label (`agentic` in agentfactory's own `dispatch.json`) to an
  issue or pull request in the repository starts autonomous work on a new factory at its first
  `af up`, and that issue's text reaches the agents (design risk R6).
- A workflow item stalls until the repository has that workflow's phase labels, which nothing
  creates.
- In a gh-cloned fork the dispatcher polls the fork while agents' pull requests go to the parent.

**Earned properties:**
- A fresh factory starts from the configs of the agentfactory variant it was bootstrapped from,
  with no hand-maintained literal or copy to drift.
- A populated or legacy factory's `--init` writes nothing it already has and is not blocked by
  clone anomalies in files it will not write.
- Where every seeded file came from, and what was rewritten in it, is auditable in
  `.agentfactory/.config-seed.log`.

The status stays Proposed until a corpus file cites this ADR (see README "How ADRs are updated").

## Corpus links

- ADR-020 — `af install --init` bootstraps manager + supervisor only
- `.designs/654/design-doc.md` (cited as text) — seeding mechanism, source-granularity,
  anomaly-policy and sanitizer decision rows
- `internal/cmd/install.go` — `seedStarterConfigs`
- `internal/cmd/seed_configs.go` — `seedConfigNames`, `builtinRoleEntries`, `baseConfigContent`,
  `futureRoster`, `sanitizeSeed`, `validateSeed`
- `internal/cmd/formula.go` — `resolveAFSource`
- `internal/cmd/install_configs_seedworthy_test.go`, `internal/cmd/starter_config_source_pinning_test.go`
