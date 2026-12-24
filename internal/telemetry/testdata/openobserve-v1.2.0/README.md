# Captured OpenObserve v1.2.0 backend responses

These files are real HTTP exchanges with OpenObserve **v1.2.0**, the release issue #852 moves the
telemetry backend to. All but `metrics_promql_two_sessions.json` ("Two sessions of one run" below)
were captured read-only on 2026-12-18 against a copy of this factory's live data directory:

1. the live data directory of this factory's v1.1.2 backend was copied at 13:45:46Z, with
   `db/metadata.sqlite` replaced by an online `sqlite3 .backup` snapshot;
2. v1.1.2 started on the copy, replayed its `wal/`, and was stopped with SIGTERM;
3. the sha256-verified v1.2.0 (`openobserve-v1.2.0-linux-arm64.tar.gz`, checked against the vendor's
   published `.sha256sum`) started on the same copy, migrated its metadata (`DB_SCHEMA_VERSION`
   97 → 136), and answered these requests at `http://127.0.0.1:15080/api/default`.

The live backend was never stopped. The copy and its scratch root were deleted afterwards.

They sit beside `../openobserve-v1.1.2/` and `../openobserve-v0.91.3/` rather than replacing them:
the readers in `internal/cmd/telemetry_usage_test.go` and
`internal/cmd/telemetry_evidence_record_test.go` run over every capture directory, so the parser keeps
reading the version installs run today and the version they move to.

## Same request, same data, a different answer

Every request is the v1.1.2 one, re-sent with a new time window. The same requests were also sent to
v1.1.2 on the copy, at the same instant, before it was stopped, so where the answers differ the
difference is the backend version:

- `tokens_search_response_query_failed.json` is HTTP 400 with `"code":20004`,
  `unknown field 'af_overhead'` and a `hint` key, the same envelope as v1.1.2. It classifies as
  `query_failed`.
- `metrics_promql_response_error.json` keeps the `{"status":"error","errorType":"bad_data",…}` shape.
- `search_response_401.json` is byte-identical to v1.1.2's.
- `tokens_search_response_ok.json` has the same top-level keys as v1.1.2's.
- `metrics_promql_response.json` is the one change. At the same instant both versions returned the
  same 12 series with the same values, but v1.2.0's series carry no `start_time`, `flag` or
  `is_monotonic` label. `type`, `query_source` and `agent_name` still tell them apart.

`af telemetry usage --json`, run from a scratch factory root against the copy, answered the same on
both versions: `query_failed` overall, `query_failed` for the per-step token columns and `ok` for
the session metrics.

## The shipped view's SQL still fails — read the other record before concluding why

`tokens_search_request.json` is the shipped `agent-model-step-tokens` view's SQL, byte for byte the
query `../openobserve-v1.1.2/tokens_search_request.json` sent. It fails on v1.2.0 because the logs
stream has no `af_overhead` column. That is a property of the ingested data, not of the backend
version: v1.1.2 refused the same query on the same copy with the same message.

The data has moved since the v1.1.2 capture. That README found no `af_overhead`, `input_tokens` or
`output_tokens` column. This copy's logs stream (`/streams/default/schema`, 163 fields) carries
`input_tokens`, `output_tokens` and `service_name`, and still no `af_overhead`.

The view's own `af_assumptions` block (`internal/cmd/install_telemetry_views/agent-model-step-tokens.json`)
records the contradicting observation: during the review of PR #567 a pinned backend ran this query
verbatim and reproduced the token totals. `../openobserve-v0.91.3/README.md` explains why the two are
not symmetric. In short, #567 ingested the synthetic native fixture, so **#567 governs the
traces-side spellings and the join rules**, and the captures govern the native event shape. Nothing
here re-litigates that.

The logs-schema discrepancy recorded in the v0.91.3 README is still open. That README's schema call
listed six fields, and that day's 20004 response listed four, including `service_name`. v1.2.0's
20004, like v1.1.2's, no longer enumerates valid fields, so this capture cannot settle it.

## DELTA twins

`../openobserve-v1.1.2/README.md` explains why one run's series can arrive in pairs that differ only
in `start_time`, and why `start_time` is in the usage verb's label allowlist
(`telemetryUsageMetricLabels`). v1.2.0 no longer returns that label: it answers one session's
intervals as one series, and two sessions of one run as series identical in every label `af`
reports. At this capture's instant no two series differed only in `start_time`, even on v1.1.2;
`metrics_promql_two_sessions.json` records the two-session pair on v1.2.0.

The query was sent with `time=1797601246` (2026-12-18T13:40:46Z), five minutes before the copy was
taken. The copy receives no new data, so a `time`-less query sent later returns an empty vector once
the lookback passes the copy's last sample.

## Two sessions of one run

Every `af handoff` starts a new Claude Code session under the same agent and run, and the old
session's last sample stays inside the instant query's lookback for a few minutes. `session_id` is
not in the usage verb's allowlist, so on v1.2.0 the two sessions' series would answer as rows that
differ only in value. `af telemetry usage` therefore sums each metric by its allowlist plus
`af_agent` and `af_formula_instance`.

`metrics_promql_two_sessions.json` is a list of exchanges rather than one response. Its input is not
live data: two DELTA `claude_code.token.usage` samples (100 and 40) for agent `solver`, run
`af-2sess853` and worktree `wt-2sess853`, in sessions `…0001` and `…0002`, posted by script to a
scratch v1.2.0 (the sha256-verified `openobserve-v1.2.0-linux-arm64.tar.gz`, on its own data
directory and loopback ports). Every other attribute copies this capture's `query_source=main`,
`type=input` series. The answers are the backend's own, at `time=1797609895`
(2026-12-18T16:04:55Z): for each usage metric, the raw selector query (two
`claude_code_token_usage` series identical in every label `af` reports), the summed query (one
series, 140), and the `/series` probe with `af`'s own parameters.

The usage tests answer only the requests this file records, so it is re-captured the same way
whenever the text of the usage query changes.

## Contents

| File | Exchange |
|---|---|
| `tokens_search_request.json` | The shipped view's SQL as a real `POST /api/default/_search` body |
| `tokens_search_response_query_failed.json` | Its answer: HTTP 400, `{"code":20004,…,"hint":…}` — a query error |
| `tokens_search_request_ok.json` | A `_search` body that the logs schema does satisfy |
| `tokens_search_response_ok.json` | Its answer: HTTP 200, the success envelope |
| `metrics_promql_response.json` | `GET /api/default/prometheus/api/v1/query?query=claude_code_token_usage&time=…` → HTTP 200 vector |
| `metrics_promql_response_error.json` | A malformed PromQL query → HTTP 400 |
| `metrics_promql_two_sessions.json` | A two-session run's raw, summed and `/series` exchanges for each usage metric |
| `search_response_401.json` | `_search` with no credential → HTTP 401 |

## Request shape

Unchanged from `../openobserve-v0.91.3/README.md` ("Request shape"): `POST <endpoint>/_search` with
`{"query":{"sql":…,"start_time":<µs>,"end_time":<µs>,"from":0,"size":<n>}}`, and
`GET <endpoint>/prometheus/api/v1/query?query=<promql>`. Both carry `Authorization: <the
telemetry.auth value>`. The `_search` window here is the 60 days ending 2026-12-18T13:40:46Z.

The credential reached curl on stdin (`curl -K -`), and `af telemetry usage` through a hard link to
the live `.agentfactory/secrets/telemetry.auth`. It never appeared in an argument list, a file, a log
or a terminal.

## Scrubbing

The v1.1.2 procedure, unchanged. `user_email`, `user_id`, `user_account_id`, `user_account_uuid`,
`organization_id` and every `trace_id` were replaced with the v0.91.3 placeholders. The one distinct
`session_id` was replaced with `00000000-0000-0000-0000-000000000001`. No `prompt_id`,
`message_uuid` or `prompt` appeared in these responses. `metrics_promql_two_sessions.json` needed
only its `trace_id`s zeroed: its input carried the placeholders from the start.

Checks run before these files entered the tree: zero matches for every original identity value,
zero matches for the live credential (`grep -c -F -f` against the hard link, counts only), and no
email address but the placeholder.

Re-capturing after another `OPENOBSERVE_VERSION` bump means re-running the same read-only calls
against a copy, never against the live backend, and re-running the scrub; the two-session file is
re-captured on a scratch backend as above. Nothing here is generated by a test.
