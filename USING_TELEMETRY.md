# Using Agentfactory: Telemetry & Statusline

Operator guide for run measurement: the telemetry backend and its dashboards, and the
per-session statusline. Split out of [USING_AGENTFACTORY.md](USING_AGENTFACTORY.md) —
start there for factory setup and day-to-day operation.

## Telemetry

**What it gives you.** Two questions you cannot answer today: *which step of a formula run is
actually slow*, and *what each agent, model and step costs*. `quickstart.sh` installs a
measurement dashboard alongside the factory and seeds six views into it: **Step duration by
formula run**, **Tokens per agent, model and step**, **Cost per agent and model**, **Spend
outside steps**, **Does the accounting add up**, and **Steps that recorded no usage**. The
last two are honesty views — they show you when the numbers do not reconcile rather than
quietly rounding the gap away.

**Two levers, and installing one is not pulling the other.** `quickstart.sh` installs the
dashboard by default; `./quickstart.sh --no-telemetry` does not install it on a factory that
lacks it, and leaves you a factory that works exactly the same, minus the timing and cost views.
A backend that is already installed is still kept at the pinned `OPENOBSERVE_VERSION` on every
run, `--no-telemetry` or not, so a factory never keeps an outdated backend. **Recording is switched
separately.** `af install --agents` turns recording on after a successful redeploy unless you pass
`--no-telemetry`, which turns it off; the console's generate job runs that install, so it turns
recording on too. A bare `quickstart.sh` or `af install --init` never touches it, so a fresh factory
is off. A bare `af up` re-applies `startup.json`'s `telemetry` value, and the generate job ends with
one, so a factory whose `startup.json` says `off` finishes the job with recording off. Nothing about
how agents work changes either way — no new prompts, no new gates, no change to any formula.

### Turning it on

```bash
af telemetry on        # start recording, factory-wide
af telemetry status    # is it on, where is data going
af telemetry off       # stop recording; existing records stay readable
af telemetry report    # per-step timing and cost (tokens, dollars), from local records
af telemetry band      # each closed step against what the factory has learned
af telemetry rebuild   # fold closed steps into the learned digest the band reads
af telemetry usage     # token and session figures, from the backend
af telemetry startup   # the manager's and supervisor's startup turn, at its first Stop
```

`af telemetry startup [--agent manager|supervisor] [--json]` reports each agent's latest startup
turn: the context occupancy at the first Stop of a freshly launched session (a respawn is not
measured), the budget it is judged against, the harness version and whether the pinned rulings
block was delivered (`rulings_block`: `present`, `partial`, `no_pins` or `absent`). It first
measures a pending startup turn that has reached its first Stop, so it writes: the measurement at
`<factory-root>/.runtime/startup_turn/<agent>.json` and, with telemetry on, one `startup_end`
record. It sends no mail and always exits 0; read `.state` (`ok` or `error`), and each agent's own
`state` (`measured` or `no measurement`, never a pass). The figure has six stated limits:

- It errs low when a Stop hook sends the turn on, because the scan ends at the first Stop record.
- It errs high when the operator's first request arrives inside the startup turn.
- It arrives up to one watchdog tick after the first Stop, because the tick is what measures; where
  no watchdog runs, it arrives only when `af telemetry startup` is run.
- A startup turn that compacts before its first Stop is measured at its peak from before the
  compaction when compaction proceeds, as for the interactive manager
  (`af compact-handoff --interactive`). An autonomous agent such as the supervisor is not measured
  at all in that case: its PreCompact hook recycles the session first, and a respawned session is
  not measured, so that agent's latest figure stays.
- A startup whose first turn is only an API error is measured at the end of its next turn that
  carries usage, which also holds the operator's next request, so it errs high.
- A `claude` typed by hand in the shell of a pane `af up` or `af sling` started is measured as a
  startup, its first Stop being the end of the operator's first request.

The toggle is a file — `<factory-root>/.agentfactory/.telemetry-gate` containing `on` — so the
equivalent manual form is `echo on > "$(af root)/.agentfactory/.telemetry-gate"`. It is never
created by `af install --init`; a fresh factory is always off. You can also set
`"telemetry": "on"` in `.agentfactory/startup.json`, which a bare `af up` applies.

**The toggle reaches the backend's measurements at the next session launch.** An agent carries the
measurement environment it was given when its session started, and a running process's environment
cannot be changed from outside. Agents already up when you flip the toggle keep exporting as they
were — restart them with `af down <agent>` then `af up <agent>` to change that, in either direction.
Local records do not wait: `af` reads the toggle on every command, so step timings and cost figures
follow it from the next `af` command, and cost figures need no session restart.

**Which run an agent's backend costs are filed under is also fixed when its session starts.** So if
one agent begins a second piece of work without its session being restarted, the backend files that
second run's token costs under the first one, and the second run looks free on the dashboard. The normal flow does not
hit this — starting work with `af sling` and then `af handoff` gives the agent a fresh session,
which files it correctly. It is worth knowing if you ever start a second run by hand in a session
that is already up: restart the agent first, and the numbers will land where you expect.

### Where the data goes

Settings live in `.agentfactory/telemetry.json`, seeded by `quickstart.sh`:

```json
{
  "endpoint": "http://127.0.0.1:5080/api/default",
  "otlp_http_path_traces": "/v1/traces",
  "headers": { "Authorization": "file:.agentfactory/secrets/telemetry.auth" },
  "protocol": "http/json",
  "export_timeout_ms": 500,
  "resource_attributes_extra": {}
}
```

**`endpoint` is the one value you are expected to touch.** Leave it alone to use the bundled
dashboard, or paste your company's OpenTelemetry address to send everything to your own stack
instead. Both are fully supported — the bundled dashboard is a convenience, not a dependency,
and a factory installed with `--no-telemetry` that later points `endpoint` at an existing
stack works fine. `headers` is the password the connection uses, kept in a file rather than
written here; `quickstart.sh` sets it up and you normally never touch it. The file is not
tracked by git, so a factory-specific address and a secret never end up in a commit.

One caveat if you point at your own stack. The bundled dashboard is reached at a sub-path of its
own, which is why the address above ends in `/api/default`. Your own stack almost certainly does
not use that, so replace the whole address with yours and drop that trailing part:

```json
  "endpoint": "https://otel.your-company.example",
```

The line below it is already the standard value every other destination expects, so leave it
alone — or delete it, which means the same thing.

Then run `af telemetry status`. It contacts every address this factory sends to and tells you
which ones answered, so you do not have to guess whether you got it right.

**The bundled dashboard.** OpenObserve, pinned and checksum-verified, running in a tmux
session named `telemetry` on `127.0.0.1:5080`. Log in as `root@agentfactory.local` with the
password in `.agentfactory/secrets/telemetry.root`.

**Reaching the dashboard itself from your own browser is not guaranteed.** It binds to loopback
deliberately, and `quickdocker.sh` publishes no ports, so on a container you will need to set up a
port-forward or tunnel yourself. From inside the container it always works — a browser there,
`curl`, or `af telemetry report` in the terminal. **You no longer need any of that to read your
telemetry from a host browser:** the web console has a Telemetry panel that reads the same data
over the console's existing connection. See *Reading telemetry from the console* below.

**`af up` and the watchdog relaunch it for you when the recording gate is on — for the bundled
backend on this machine.** There is no service manager. The backend runs in a tmux session that
ends with the container, and nothing restarts it at the moment the container starts. It comes back
at the first of:

- a login shell of the user who ran the bootstrap — an agent pane `af up` opens, a Claude Code
  session start, or `docker exec -u <user> <container> bash -l` — through `quickstart.sh`'s guard
  on `~/.bash_profile`, whether the recording gate is on or off;
- a bare `af up`, with the gate on. `af up <agent>` runs no relaunch of its own; the pane it opens
  is a login shell (first bullet);
- while a factory runs, the watchdog's tick, about every 30 seconds, with the gate on.

The watchdog is itself started by `af up` and ends with the container: it is what keeps the backend
up while a factory runs, not what brings it back after a restart. To look at the session, use
`tmux attach -t telemetry`.

If you pointed `endpoint` at your own stack instead, none of that applies: agentfactory never
starts, stops, or watches a backend it did not install, so a remote address that stops answering
stays down until you bring it back. A login shell here starts the bundled backend when its session
is gone; it never reaches yours.

### Reading telemetry from the console

Open the console the way you already do — a clean `./quickdocker.sh <github-repo-path>` reveals it
for you, and `./quickdocker.sh <github-repo-path> --web` re-opens it later, printing the loopback
URL `http://127.0.0.1:<HOSTPORT>/`. Click **Telemetry** in the console's navigation: the panel reads
this factory's telemetry over the connection the console already has, so there is nothing extra to
forward or tunnel.

**Five filters, four panes, all from local records.** The filters are **Agent**,
**Formula instance** (one formula run), **Model**, **Step**, and a time range set by **From** and
**To** or by one of the preset buttons. The four panes — **Step timings**, **Breakdowns**, **Token usage** and
**Session metrics** — read the `af telemetry report` payload for those filters, so the panes and the
command never disagree. The banner above them still asks the backend about its own health (see
below). With an `af` older than the console, the model, step and time-range filters are turned off,
and the panes say that this `af` reports no cost.

**The per-step breakdown is local.** Each step's tokens and dollars are settled from the transcripts
on this host, and cover the step's own session, its sub-agents, the nested sessions it started, and
the graders that judged it; the **Breakdowns** pane shows the same figures by agent, model, formula
run and step. What the figures leave out is listed under *Reading the data into a decision* below.
The backend still has no per-step breakdown: every real capture taken against the pinned backend —
kept in `internal/telemetry/testdata/openobserve-v1.2.0/` and
`internal/telemetry/testdata/recorded-real/` — shows the columns that join needs are not carried
under any name the schema has, so `af telemetry usage` still answers `query_failed` for its per-step
token columns, and the panes do not ask it.

**The banner stack tells you what to fix, one line per problem.** The panel checks three things in a
fixed order — whether telemetry is installed, whether recording is on, and whether the backend
answers — and prints a line only for the ones that are degraded. When all three are healthy it
prints a single reassurance line instead, ending in `Nothing to act on.`

| Banner line | What it means | Next step it gives you |
|---|---|---|
| Telemetry is not configured: no `telemetry.json` found | This factory was never set up to export; step timing is still recorded locally while recording is on | Run `quickstart.sh` with telemetry, or create `.agentfactory/telemetry.json` |
| The telemetry configuration could not be read | `telemetry.json` exists but will not parse, so nothing can be resolved from it | Same — repair or recreate `.agentfactory/telemetry.json` |
| No endpoint is configured in `.agentfactory/telemetry.json` | Records stay local because there is no address to query | Same — add an `endpoint` |
| Recording is off | The current recording state; records already written stay readable below | `af telemetry on` |
| The backend was not probed | No measurement was taken, usually because the credential could not be read — so no state shown is a verdict | Check `.agentfactory/secrets/telemetry.root`, or re-run the quickstart credential step |
| A backend address answered `401` or `403` | The address was reachable but rejected the credential | Check `.agentfactory/secrets/telemetry.root`, or re-run the quickstart credential step |
| A backend address answered `404` | The address is reachable but the path is wrong | Check that the configured endpoint ends in `/api/default` |
| A backend address did not answer at all | Nothing is listening — usually the backend died | For the bundled backend on this machine, it comes back at the first of: a login shell of the user who ran the bootstrap (`bash -l`), a bare `af up` with the recording gate on, or, while a factory runs, the watchdog's tick (~30s) with the gate on. Look at the session with `tmux attach -t telemetry`. If `endpoint` is your own stack, nothing here restarts it — check that the address is up and reachable from this machine |

Two states are deliberately not reported as healthy. An unprobed backend prints "no measurement was
taken" rather than a green verdict, because a check that never ran is not a check that passed. A log
whose every record is corrupt reports zero rows *with* a non-zero error count, so it can never be
mistaken for "no records yet".

**Each pane says why it is empty.** When a pane has nothing to show, a sentence takes the table's
place, so the pane is never blank. The backend's states — unreachable, a rejected credential and the
rest — appear only in the banner above.

| What the pane says | What it means | Next step it gives you |
|---|---|---|
| The console could not read the step timings | The report request failed; the cause follows the colon. **Breakdowns**, **Token usage** and **Session metrics** say the same with their own name | Run `af telemetry report --json` in a shell for the same payload and the full error |
| The console could not read this factory's telemetry | `af` answered with an error, usually that the factory root could not be resolved | Run `af root` where the console runs |
| No step records yet | Nothing has been recorded on this factory | `af telemetry on`, then run a formula |
| No step records match the filters you applied | The filters leave no step | Clear a filter or widen the time range |
| No step closed in the selected range | **Session metrics** counts closed steps, and none closed in the range | Widen the time range |
| Every step in this range was recorded before the upgrade; figures are exact from | These steps closed before this release recorded cost, so they read `before_upgrade` | Nothing to do; steps closed after the upgrade have figures |
| This read was cut short by its time or size budget; the figures below cover part of the records. | The read ran out of time, or the records are more than one read holds (it reads the newest 128 MiB), so the figures shown are part of the total, not all of it | Narrow to one agent, or read again |
| this af reports no cost | The `af` on this machine is older than the console | Upgrade `af`: `make install`, or re-run `quickstart.sh` |

**The six bundled dashboards live in the backend, not in the console.** The console panel is the
supported way to read this data from a browser on your host machine; the dashboards remain available
inside the container at `127.0.0.1:5080`, as described above.

**An upgrade replaces a running console of an older build.** `make install` and a `quickstart.sh`
re-run — and with it `af install --agents`, `af plugin install`, and the console's generate job once
the job ends — replace a console that runs an older build of the same executable at the same
address, so the new build comes up there. A console is not replaced when it was started from another
binary (a `./webui` you built with `make build-webui` and ran by hand, say), when it is bound to an
address other than loopback, or while a generate job runs in it: starting the new one finds the
address already served and exits. A `quickstart.sh` re-run waits for that job to end and then
replaces the console; after a `make install` the old build keeps serving until the next upgrade
or until you restart it. The running console names itself in `.runtime/webui_server.json` at your
factory root, which records the address it is serving on and the **process id** that owns it. There
is no `af` verb that stops it: end that process yourself, then start the console again and it will
be the new build that comes up. A console bound to a non-loopback address has to be restarted by
hand once after each upgrade.

A browser tab opened before the first upgrade needs one reload: it runs the old page, which the new
console refuses, and its telemetry panes say so with "This page is from an earlier build of the
console. Reload the page." Tabs opened after that reload themselves once after a later upgrade, at
your next action, and wait while you have unsaved input.

### Reading the data into a decision

`af telemetry report` prints how long each step took and what it cost, from records `af` writes
locally and the transcripts on this host. It works with no dashboard installed and it keeps working
after `af telemetry off` — records already on disk stay readable:

```
AGENT    STEP       STATUS  DURATION  STARTED               MODEL            VERB_MS  CTX_START  CTX_END  CTX_PCT  DELTA  BOUND  OCCUPANCY     CONSUMPTION   NOTES  COST   IN    OUT   CACHE_READ  CACHE_WRITE  USD
manager  Step plan  closed  4m12s     2026-07-23T09:14:02Z  claude-opus-5-5  38       -          -        -        -      -      unmeasurable  unmeasurable  -      exact  1200  3400  52000       6100         $0.113700

Totals
total agent manager in=1200 out=3400 cache_read=52000 cache_write=6100 usd=$0.113700
total model claude-opus-5-5 in=1200 out=3400 cache_read=52000 cache_write=6100 usd=$0.113700
total run af-4e894132 in=1200 out=3400 cache_read=52000 cache_write=6100 usd=$0.113700

COST is each step's cost state; IN, OUT, CACHE_READ and CACHE_WRITE are its tokens and USD their list-price dollars at the rates as of <date> (no rate or partial where a request could not be priced). The backend's own figures come from af telemetry usage.
```

`COST` is `exact` once a step is settled, `settling` while its grading can still arrive and `open`
while it runs; the other states mark a figure that is not whole, and the list below says why. The
totals block sums the rows by agent, model and formula run.

Narrow it with `--agent NAME`, `--instance ID`, `--model MODEL`, `--step <formula>/<step label>` (or
a run-line name), and `--since` / `--until`, two RFC 3339 instants (at or after, and before). Use
`--export` to push the local backlog to the dashboard before rendering.
`af telemetry report --json --instance ID --requests` prints one row per request of that run,
computed from its transcripts while they still exist.

With `--json`, each row has a `cost` object — its `state`, `reason`, `total` and
`parts` (own work, sub-agents, nested sessions and grading) — and the payload adds `run_lines`,
`breakdowns` (by agent, model, run and step), `totals`, `rates` and `coverage`. Each row also keeps
the at-close figures the decisions read: what the step's context window held at open and close,
`cum_tokens_delta`, and what it generated (`out_tokens`, `think_tokens_est`, the derived
`thinking_share`, `peak_ctx_tokens`, `subagent_tokens`). A figure nobody measured is `-` in the table
and an explicit `null` in `--json`, never a `0`, and a `usd` is `null` whenever any request in it
could not be priced, never a smaller sum.

**What the figures leave out.** The cost figures count the requests the transcripts on this host
record, and nothing else:

- Requests the host makes without writing a transcript record are not counted.
- Per-request tool charges (a web search, say) are not priced: the dollars price tokens only.
- The part of a step that ran before recording was turned on is not counted; that step reads
  `partial`, with the reason `opened_before_recording`.
- A headless session that no agent's `af` command launched — a `claude -p` you run yourself — belongs
  to no agent and is not counted.
- Sessions running no formula belong to no step and no run.
- A nested session is tied to its step by evidence in the transcripts, and one whose evidence ties it
  equally to more than one agent's run is counted once, on the unattributed line (`unattributed` in
  `--json`, and in the console's **Token usage** pane), not in any step; `af telemetry status` counts
  such a line while it has no figure.
- A scope nobody settled before the host deleted its transcripts has no figure (`transcript_expired`).
- A scope whose records were still incomplete at the force horizon, the time limit after its step
  closed, is committed as `unverified`.
- Dollars are list-price equivalents, not your bill: a request made through a gateway shows
  `no rate`, and the rates are those as of the date the table footer and `rates.as_of` print.
- A scope in a transcript larger than 16 MiB is settled by `af done`, `af improvement complete` or a
  read (`af telemetry report`, the console), never by the watchdog tick.
- Step and cost records are kept 13 months by age, unless one agent's records pass 250 MiB first,
  when the oldest go (see *Is this run normal?*).

### Is this run normal?

`af telemetry band` answers that as arithmetic instead of as an impression. It compares each closed
step's peak occupancy, cumulative delta and duration against the median the factory has learned for
that (formula, step, model) — and prints the band it judged against, not just the answer:

```
learned baselines: 12 aggregates across 2 formula digests (min runs: 3)
manager  offpath / Phase 2 — implement  [lmstudio]  within_baselines (runs: 4)
  peak_ctx_tokens    105000             within_baselines (median 100000 ±20% ⇒ 80000..120000)
  cum_tokens_delta   -                  unmeasurable (median 40000 ±25% ⇒ 30000..50000)
  duration_ms        612000             within_baselines (median 600000 ±50% ⇒ 300000..900000)
```

The medians come from the learned digest, which `af telemetry rebuild` folds out of closed step
records — so a step with no history reads `no_baseline` rather than being judged, and a step whose
run recorded no such figure reads `unmeasurable` rather than being scored as a zero. The tolerances
widen with how much of the figure belongs to the host rather than to the step: peak occupancy is the
tightest at ±20% because it is the number the admission predicate divides with, duration the loosest
at ±50% because it is dominated by backend latency on the day.

No verdict is ever written to a record. The band is recomputed on every read, because the median it
compares against moves as the factory learns — a stored verdict would go on asserting a comparison
against a band that no longer exists. `--json` gives the same content machine-readably, and
`--agent` / `--instance` narrow it the same way `report` does.

**Dollars are list-price equivalents computed locally.** `af telemetry report` prices each step's
tokens with the rates compiled into `af`, as of the date its table footer and `--json`'s `rates.as_of`
print: what the tokens would cost at the provider's published prices, not your bill. A request the
rates cannot price shows `no rate` (a request made through a gateway always does), never `$0`.
`af telemetry usage` gives the backend's own figures — billed usage and session counts as Claude Code
exports them — without opening a dashboard:

```
af telemetry usage
af telemetry usage --agent solver --instance af-4e894132
```

It answers with machine-readable JSON and **always exits 0** — a dead backend, a rejected
credential and a refused query are all reported in the `state` field rather than as a failed
command, so a script branches on the answer instead of on the exit code. Because the numbers live
in the backend and not on disk, this is the one telemetry verb that needs the dashboard reachable;
`af telemetry status` will tell you whether it is. Recording being switched off does not hide
anything here — data already collected stays readable, exactly as the local table does.

Each `--json` metric row carries an allowlisted `labels` map, and no two rows of one metric, agent
and run share one: `af` sums the series whose labels differ only in what it leaves out, such as the
session, so two sessions of one run (either side of an `af handoff`) answer as one row. OpenObserve
before v1.2.0 also labels series with `start_time`, so there one run can still answer with rows that
differ only in `start_time`.

**The decision loop.** Open the console's **Breakdowns** pane, or run `af telemetry report` (its
totals block sums by agent, model and run, and `--json`'s `breakdowns` also by step), find the
agent-and-model pairing that spends a lot for what it produces, then change **that agent's** profile
in `.agentfactory/models.json`. That is the whole loop.
**There is no per-step model setting** — the model is chosen per agent, so a slow expensive
step is fixed by re-profiling the agent that runs it, or by changing the formula. What a profile can
say about the *tiers* an agent's sub-agents reach for is in [Model profiles and
classes](USING_MODELS.md#model-profiles-and-classes).

**Records are kept for 13 months, under a size guard.** `af` deletes a generation of step or cost
records only after a rotation, and only once it is more than 13 months old by the age of its newest
record. If
one agent's records pass 250 MiB, the oldest generation goes first, whatever its age. Every deletion
is counted: `af telemetry status` prints the counts per agent while recording is on, and
`af telemetry report --json` carries them in `coverage.retention`. The report's own loss line counts
the step records the size guard dropped — the loss is never silent.

**What each step has historically needed outlives those records.** Alongside the raw records, `af`
keeps a small per-formula summary — how much context each step of each formula has needed, per
model — under `.agentfactory/telemetry/digest/`. It is updated when a step closes and it is a
**cache, never the truth**: deleting it is always safe, and `af telemetry rebuild` reconstructs it
from whatever records remain. Because the summary is what survives after the records rotate away,
rebuilding *in place* keeps figures whose raw records are gone; delete the directory first if what
you want is a rebuild from only what the store can still prove. Admission, the effort chosen at
launch, `af telemetry band` and `af telemetry compare` read this summary. Its figures are taken at
step close, so they are not the cost figures `af telemetry report` prints.

### After an install or upgrade

Cost figures need nothing after an install and no session restart: they come from records `af`
writes on each command and from the host's transcripts, so they start with the first step that closes
after the upgrade, in sessions launched before it too. Steps closed before the upgrade read
`before_upgrade` and have no figure, and the console says how many it leaves out. What else an upgrade
changes:

- Recording: `af install --agents` and the console's generate job switch recording on (see the top of
  this section), and a bare `af up` re-applies `startup.json`'s `telemetry` value.
- The console: an upgrade replaces a running console of an older build of the same executable on
  loopback, but not while a generate job runs in it; a console bound to a non-loopback address is
  restarted by hand once after each upgrade, and a tab opened before the first upgrade needs one
  reload (see *Reading telemetry from the console*).
- Decisions: at `af prime` and at launch, a decision that reads the learned summary waits a few
  seconds at most while another agent is closing a step of the same formula, so that it reads what
  the close adds; when the wait runs out it proceeds as if there were no learned data, never on a
  stale figure.

### Privacy

| What is recorded | Contains your content? | Default | Where it goes |
|------------------|------------------------|---------|---------------|
| `af`'s own step records — step names, timings, IDs, agent and model names | No | On when telemetry is on | Local file, and forwarded to the backend |
| Token counts and model names, per request | No | On when telemetry is on | Backend |
| `af`'s cost records — token and request counts and model names per step, and the settle records behind them | No | On when telemetry is on | Local file only (`.agentfactory/telemetry/cost/`), never exported |
| Session, cost and lines-changed counters | No | On when telemetry is on | Backend |
| Your prompts, the assistant's replies, tool inputs and tool results | Yes | **Off** — `af` never turns these on | Nowhere |
| Error text returned by the model provider | Possibly | On, and covered by no content switch | Backend |

**The five content switches are named, and `af` sets none of them.** Claude Code can be made
to record conversation content through `OTEL_LOG_USER_PROMPTS`,
`OTEL_LOG_ASSISTANT_RESPONSES`, `OTEL_LOG_TOOL_DETAILS`, `OTEL_LOG_TOOL_CONTENT` and
`OTEL_LOG_RAW_API_BODIES`. `af` sets none of the five and offers no setting that turns any of
them on — the absence is the posture. If you set one yourself, your prompts, files and tool
results go to whatever `endpoint` points at.

**Who you are travels with the measurements.** Claude Code's own measurements carry your
account email, organisation ID, account UUIDs and a session ID by default. That is harmless
against a dashboard on your own machine; if you point `endpoint` at a remote stack, those
identifiers leave the host with every measurement. Decide that deliberately.

**One field can carry free text.** When a request to the model provider fails, the provider's
error message is recorded as-is. No content switch covers it, and a provider is free to put
whatever it likes in an error string.

**`af`'s own records cannot carry content.** The record format is a fixed list of fields — IDs,
titles, timings, model names — and step descriptions, formula variables and the text of a
dispatched task have no field to travel in. There is no redaction step, because there is
nothing to redact.

**Two fields name places, not content.** `session_start` and `step_end` records carry
`transcript_dir`, a host path (under your home directory, so it holds your user name), and
`endpoint`, the address the session sent its requests to. The step records are forwarded to the
backend, but `transcript_dir` and `endpoint` stay out of the export only because the exporter sends
an explicit attribute list that does not include them. The cost records are never exported.

### If it isn't working

Start with `af telemetry status`, which answers the layers in order:

```
telemetry: on
step context: bound_tokens 200000 (per-step budget), handoff_pct 75 (cooperative boundary), recovery context_threshold_pct 85 (forceful recovery)
cost: 0 scopes not yet final
cost: no scope without a figure
retention: no record retained
config: .agentfactory/telemetry.json (endpoint http://127.0.0.1:5080/api/default, 1 configured headers)
endpoint: step timings: reachable (HTTP 200)
endpoint: token usage: reachable (HTTP 200)
endpoint: session metrics: reachable (HTTP 200)
```

Line one is the toggle. Line two is the context ladder, printed with each number's role because
reading one without the others cannot tell a measurement knob from an intervention knob:
`bound_tokens` is the budget a step's token spend is *measured* against after the fact,
`handoff_pct` is where a step *cooperatively* recycles its own session at the boundary, and
recovery's `context_threshold_pct` is where the watchdog stops asking and acts. The two `cost:`
lines count the scopes not yet settled and the scopes with no figure, by state and reason; the
`retention:` line counts the records the age limit and the size guard deleted, per agent, and names
the oldest record kept. The `config:` line is your settings — it names the address and counts the
headers, never printing a header's name or value.
The lines after it are the answer to "can anything I record actually arrive": `af` contacts each
address it sends to and reports what came back. There are three because the timing of your formula
steps and the token counts from your agents' own sessions travel to different addresses, and they
can fail independently — one reachable and another not is the normal shape of a half-working
setup, and it is worth seeing rather than averaging away.

What the verdicts mean for you:

- **reachable** — the address answered and accepted the check. Data sent there arrives.
- **not served** — something is listening and your credential is fine, but nothing handles that
  address, so anything sent to it is discarded. Check that `endpoint` ends in `/api/default` if
  you are using the bundled dashboard.
- **credential was rejected** — the address is right and the password is not. The two files that
  have to agree are `.agentfactory/secrets/telemetry.root` (the dashboard's password) and
  `.agentfactory/secrets/telemetry.auth` (the header built from it); if you changed the password in
  the dashboard, or replaced one file and not the other, they have drifted apart. Re-running
  `quickstart.sh` only regenerates them when the stored password is one the backend would refuse
  outright, so for an ordinary mismatch delete both files and re-run — that rebuilds the pair. Note
  the dashboard keeps the password it was first started with, so you may also need to remove
  `.agentfactory/telemetry/openobserve` to start clean, which discards previously collected data.
- **refused the data** — the address answered and the credential was accepted, but it rejected the
  check itself. Usually a destination that speaks a different protocol version than expected; the
  status line quotes the code it returned.
- **unreachable** — nothing answered. The backend is probably not running; see
  **`af up` and the watchdog relaunch it for you when the recording gate is on — for the
  bundled backend on this machine.** above.
- **not probed** — no address was contacted at all, because a credential named in `headers` could
  not be resolved first. The line says which of the four causes it was: the file could not be read,
  it is empty, its `file:` reference has no path, or it resolves outside the factory root and was
  refused. That last one is a deliberate refusal rather than a fault — a reference is only followed
  inside the factory, so a path pointing elsewhere is declined even when the file is perfectly
  readable. The header's name is never printed here; this line reports counts only.

This is the one place `af telemetry status` reaches out over the network: it sends an empty check to
each address in turn. Each check waits between two and ten seconds — your `export_timeout_ms`,
raised to two seconds if it is lower and capped at ten if it is higher — so an address that accepts
the connection and then never answers holds the command for that long, and three such addresses hold
it for up to thirty seconds. Nothing else in `af` waits on the network; the checks are deliberately
empty so that asking the question cannot add to what you are measuring. Every other `af` command
reads local files only.

If the `config:` line says `config: none`, `af` is recording step timing and cost locally and
sending nothing; if the first line says `telemetry: off`, nothing is being recorded at all. See **Telemetry dashboard is empty**
under Troubleshooting for what to check next.

### Costs for non-Anthropic endpoints

Token counts stay exact no matter which provider a model profile points at — they are counted
by the same client that makes the call. **Dollar figures do not.** `af telemetry report` prices a
request only when the rates compiled into `af` cover its model and endpoint; a request made through
a gateway, or to a model or provider those rates do not list, shows `no rate` rather than a guessed
number. The dashboard's dollars come from `pricing.json`, a different, older table: where a request
does not report its own cost, the dashboard works the figure out from token counts using Anthropic
pricing, so a profile redirected to another provider or to a local model produces a dashboard dollar
number computed on the wrong basis. A model with no listed price shows an empty cost there rather
than a misleading zero. That price list is yours to edit —
`.agentfactory/telemetry/views/pricing.json`, the one seeded file `quickstart.sh` never overwrites —
then re-run `quickstart.sh` to republish the views. Treat tokens as the number to trust and dollars
as a guide.

## Session statusline

Every Claude Code session in the factory can render a two-line **statusline** at the bottom of its
pane — a compact readout of what the agent is doing and what it is costing. It is on by default: a
fresh `af install --init` seeds it and provisions each agent's session to render it. Turning it on or
off changes nothing about how agents work.

**What it shows.** Two lines. The first begins with the name of the agent running in that pane,
then the identity/activity row — `model`, `dir`, `branch`, `diff`, `elapsed`; the second is the
context/cost row — `context`, `session`, `daily`. The agent name is not an element: it always leads
the first line, and `statusline.json` cannot remove it. Those eight elements are the default set, in
that order, and they are also the *complete* set: every element the statusline knows how to render
is rendered by default. Factory alarms are not shown here; `af statusline status` lists them.

| Element | Row | What you see | When it is dropped |
|---|---|---|---|
| `model` | 1 | `Opus 5.5 · high` — the model's display name and the reasoning effort Claude Code reports for the session; the effort half is left off when it reports none (it omits effort for models without an effort setting, e.g. Haiku 4.5) | the session reports no model |
| `dir` | 1 | the project directory | no directory in the session payload |
| `branch` | 1 | the current git branch | detached HEAD, or not a repository |
| `diff` | 1 | `+10 -2` — lines added and removed this session | nothing added and nothing removed |
| `elapsed` | 1 | `T 1h 06m` — how long this session has been going, in the #591 screenshot format (`T <H>h <MM>m`; under an hour, `T <N>m`) | the session reports no duration |
| `context` | 2 | `███░░░░░░░ 25% (1k/200k)` — context-window occupancy; the denominator is the window the host believes for this model, which a gateway profile can raise with `CLAUDE_CODE_MAX_CONTEXT_TOKENS` | the session reports no percentage (a genuine **0%** still renders) |
| `session` | 2 | `$ 1.23 · 12k tok` — this session's cost and cumulative tokens | both halves are zero (each drops on its own) |
| `daily` | 2 | `D $ 4.56 · 1.2M tok` — every statusline session's cost and tokens today | both halves are zero (each drops on its own) |

Any element whose source is missing or zero is dropped rather than shown as a hollow figure, and its
separator goes with it — you never see a stranded `|` where a number should have been.

### Turning it on and off

```bash
af statusline status   # is it on, which elements are shown, a self-test, the token counter, stale agents
af statusline on       # render the statusline, factory-wide
af statusline off      # stop rendering it
```

`af statusline on|off` takes effect on the very next render — nothing to restart.

### Choosing which elements are shown

Settings live in `.agentfactory/statusline.json`. A fresh factory has no such file, and that is not a
gap: an **absent file means the full default**, so you only ever create one in order to depart from it.
`elements` is an ordered list, not a set — reordering it reorders the pane, and dropping a name stops
rendering it. Send a complete document with `af config statusline set`:

```json
{
  "elements": ["model", "dir", "branch", "diff", "elapsed", "context", "session", "daily"]
}
```

```bash
echo '{"elements":["model","dir","branch","diff","elapsed","context","session","daily"]}' \
  | af config statusline set
```

Send the whole document, not just the key you want to change: a document with no `"elements"` key is
rejected rather than applied, so a misspelled key cannot silently blank every pane. Read the effective
configuration back — defaults included — with `af config statusline get`; `get | set` is a round trip.
`{"elements":[]}` renders only the agent name; `af statusline off` stops the statusline entirely.

### Upgrading an existing factory

`af install --init` re-provisions every configured agent to wire the statusline hook and seeds the
gate. `af statusline status` lists any agent still on an older binary's settings; those self-heal on
their next dispatch, or run `af install --init` again. For what an upgrade changes about cost figures,
recording and the console, see [After an install or upgrade](#after-an-install-or-upgrade).

### Reading the cost and token figures

The cost and token figures are conservative: an absent or zero cost shows nothing (never `$0.00`), and
a `~` prefixes the cost when `ANTHROPIC_BASE_URL` is set — a redirected endpoint means the dollar
figure is estimated from token counts. The `daily` figure is factory-wide but scoped to sessions that
render a statusline, so it is a floor on the day's spend, not a full total. As with telemetry, treat
tokens as the number to trust and dollars as a guide. If a figure looks wrong, `af statusline status`
runs the same pipeline loudly and names whatever the pane is silent about.

### Color

The bar and the figures render in ANSI color by default — the cyan model, blue directory, magenta
branch, green/red diff, the green context bar, and the gray secondary figures of the #591 screenshot.
Color is **on** whenever the `color` key is absent, so a fresh factory is colored with no configuration.

Two ways to turn it off, for a terminal or a captured log that mangles escape sequences:

- Set `NO_COLOR` in the environment (to any value) — the standard per-terminal kill-switch, honored at
  render time without touching the stored config.
- Send `"color": false` alongside `"elements"` in the document you give `af config statusline set` — a
  persisted, factory-wide choice. Omitting the key (or `"color": true`) leaves color on.

Color is applied only *after* untrusted strings (branch, directory) are sanitized, so a hostile branch
name can never smuggle in its own escape sequences — the only escape bytes in a rendered line are the
statusline's own fixed palette.

## Troubleshooting

### Telemetry dashboard is empty

Work down the layers. `af telemetry status` first: `telemetry: off` means nothing is being
recorded — run `af telemetry on`. `config: none` means there is no `.agentfactory/telemetry.json`,
so step timing is kept locally and nothing is sent anywhere — re-run `quickstart.sh` without
`--no-telemetry`, or write the file yourself. Next, **agents started before you turned telemetry
on keep running without it** — that is the single most common cause of a factory that looks
enabled and reports nothing; restart them with `af down <agent>` then `af up <agent>`. Then
check the backend is actually up: `tmux has-session -t telemetry` and
`curl -s http://127.0.0.1:5080/healthz`. For the bundled backend on this machine, a reboot heals at
the first login shell of the user who ran the bootstrap (`bash -l`), the first bare `af up` with the
gate on, or, while a factory runs, the watchdog's tick with the gate on. If `endpoint` points at
your own stack, none of that applies — nothing here restarts it, and a login shell would start the
bundled backend, if its session is gone, instead of reaching yours. If the
timing views are empty while the token and
cost views have data, read step timing locally with `af telemetry report` and look for a
`warning: telemetry export failed:` line on stderr from the last `af done` — that message names
the reason `af`'s own step records did not reach the backend. `af telemetry report` is never
gated, so it works even when everything above is misconfigured.

