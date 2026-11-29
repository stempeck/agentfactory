# Reducer corpus

## What this corpus is

Excerpts of real Claude Code transcripts (`*.jsonl`), one directory per corpus class, read by the tests of
`internal/cost` and by `perfeval.py reconcile`. A main session file is `<class>/<session id>.jsonl`; a sub-agent
file is `<class>/<session id>/subagents/<agent file>.jsonl`.

The corpus is content-free. Each record keeps only these top-level keys: `type`, `timestamp`, `sessionId`,
`agentId`, `isSidechain`, `isApiErrorMessage`, `entrypoint`, `version`, `cwd`, `subtype`, `durationMs` (only on a
`system` record whose `subtype` is `turn_duration`), `toolUseResult` (presence only, always written as `{}`) and
`message` (only on `user` and `assistant` records). Inside `message` only `id`, `model`, `stop_reason`, `usage`
(copied whole) and `content` survive. A string `content` becomes `""`; a list `content` becomes a list of
`{"type": ...}` items. Every key not named here is dropped at every level, so no prompt, response, thinking,
tool input, tool result, command or file path text survives. `cwd` is rewritten from the cutting host's
private root to `/home/dev/af/agentfactory`; a record whose `cwd` lies outside that root aborts the cut.

The only non-empty text in the corpus is the host's two interruption markers, kept verbatim as
`{"type":"text","text":"<marker>"}`: `[Request interrupted by user]` and
`[Request interrupted by user for tool use]`.

## How it was produced

`cut_corpus.py` holds the cut list and the allowlist. It was run once, by the implementer, read-only over the
cutting host's transcripts, from the repository root:

```
python3 -I internal/cost/testdata/corpus/cut_corpus.py \
  --src "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects" \
  --out internal/cost/testdata/corpus \
  --rewrite-from "$(dirname "$(git rev-parse --path-format=absolute --git-common-dir)")" \
  --rewrite-to /home/dev/af/agentfactory
```

It locates every source file by session id, never by project directory name. It is never run in CI: the
transcripts exist only on the cutting host.

## Provenance

Source record ranges are 1-based, inclusive line numbers of the source file. "Truncated" means the last kept
line is cut to half its length and written without a trailing newline, so that line is not valid JSON.

| Class | Path | Provenance | Host version | Source session id | Source record range | Lines |
|---|---|---|---|---|---|---|
| `fork_tree` | `fork_tree/259e85c8-0ed4-4f29-8111-feb4695a0373/subagents/agent-a0ba4872b35573c1d.jsonl` | cut-real | 2.1.322 | `259e85c8-0ed4-4f29-8111-feb4695a0373` | 1-48 | 48 |
| `fork_tree` | `fork_tree/259e85c8-0ed4-4f29-8111-feb4695a0373/subagents/agent-a13d89270387ecba3.jsonl` | cut-real | 2.1.322 | `259e85c8-0ed4-4f29-8111-feb4695a0373` | 1-64 | 64 |
| `fork_tree` | `fork_tree/259e85c8-0ed4-4f29-8111-feb4695a0373/subagents/agent-a7e27a8a062e6cd78.jsonl` | cut-real | 2.1.322 | `259e85c8-0ed4-4f29-8111-feb4695a0373` | 1-51 | 51 |
| `fork_tree` | `fork_tree/259e85c8-0ed4-4f29-8111-feb4695a0373/subagents/agent-aa199fd847fd9c8c1.jsonl` | cut-real | 2.1.322 | `259e85c8-0ed4-4f29-8111-feb4695a0373` | 1-44 | 44 |
| `fork_tree` | `fork_tree/259e85c8-0ed4-4f29-8111-feb4695a0373/subagents/agent-ae1c13d7f6af4a9ed.jsonl` | cut-real | 2.1.322 | `259e85c8-0ed4-4f29-8111-feb4695a0373` | 1-52 | 52 |
| `straddle` | `straddle/d550adc5-7dda-4aeb-8e4a-73a503369f2f/subagents/agent-aeed381f9df3d5739.jsonl` | cut-real | 2.1.280 | `d550adc5-7dda-4aeb-8e4a-73a503369f2f` | whole file (1-44) | 44 |
| `straddle` | `straddle/e1546f91-5639-4a40-af8a-eb05500d554a.jsonl` | cut-real | 2.1.280 | `e1546f91-5639-4a40-af8a-eb05500d554a` | 316-334 | 19 |
| `partial_tail` | `partial_tail/d550adc5-7dda-4aeb-8e4a-73a503369f2f/subagents/agent-aeed381f9df3d5739.jsonl` | cut-real, truncated | 2.1.280 | `d550adc5-7dda-4aeb-8e4a-73a503369f2f` | 1-44, line 44 truncated | 44 |
| `partial_tail` | `partial_tail/af26fa3f-1ee7-408a-9949-e2a330e6ae27.jsonl` | cut-real, truncated | 2.1.322 | `af26fa3f-1ee7-408a-9949-e2a330e6ae27` | 1-33, line 33 truncated | 33 |
| `interruption` | `interruption/40c997d1-736c-4b5d-ba0b-56a1106ad755.jsonl` | cut-real | 2.1.308 | `40c997d1-736c-4b5d-ba0b-56a1106ad755` | whole file (1-47) | 47 |
| `interruption` | `interruption/a4682d2d-71d5-4fbe-9594-cb55b2f8102c/subagents/agent-a4759dbaf1967328c.jsonl` | cut-real | 2.1.280 | `a4682d2d-71d5-4fbe-9594-cb55b2f8102c` | whole file (1-112) | 112 |
| `zero_length_host_turn` | `zero_length_host_turn/f7ac0c06-4054-4b6d-b8dc-31faf27508e1.jsonl` | cut-real | 2.1.280 | `f7ac0c06-4054-4b6d-b8dc-31faf27508e1` | 382-397 | 16 |
| `zero_length_host_turn` | `zero_length_host_turn/2e6451b4-9caa-42e6-b1c6-2ec3d49ee215.jsonl` | cut-real | 2.1.322 | `2e6451b4-9caa-42e6-b1c6-2ec3d49ee215` | 620-648 | 29 |
| `host_versions` | `host_versions/e243c622-80ef-4e53-9fda-8cd717b5d42e.jsonl` | cut-real | 2.1.308 | `e243c622-80ef-4e53-9fda-8cd717b5d42e` | 1418-1435 | 18 |
| `host_versions` | `host_versions/768436ff-b64c-46c9-aab6-48fbc46b77b4.jsonl` | cut-real | 2.1.322 | `768436ff-b64c-46c9-aab6-48fbc46b77b4` | 353-367 | 15 |
| `multi_span_host_turn` | `multi_span_host_turn/d9dffee8-d8ea-4faa-b777-6477777743e1.jsonl` | cut-real | 2.1.322 | `d9dffee8-d8ea-4faa-b777-6477777743e1` | whole file (1-44) | 44 |
| `failed_request` | `failed_request/56081840-a231-4666-b8da-4581e561854b.jsonl` | cut-real | 2.1.280 | `56081840-a231-4666-b8da-4581e561854b` | whole file (1-31) | 31 |
| `synthetic_main_copy` | `synthetic_main_copy/00000000-0000-4000-8000-00000000a001.jsonl` | synthetic | 2.1.322 (written as) | — | — | 5 |
| `synthetic_main_copy` | `synthetic_main_copy/00000000-0000-4000-8000-00000000a001/subagents/agent-a0000000000000001.jsonl` | synthetic | 2.1.322 (written as) | — | — | 4 |
| `synthetic_cache_split` | `synthetic_cache_split/00000000-0000-4000-8000-00000000a002/subagents/agent-a0000000000000002.jsonl` | synthetic | 2.1.322 (written as) | — | — | 3 |
| `synthetic_cache_split` | `synthetic_cache_split/00000000-0000-4000-8000-00000000a002/subagents/agent-a0000000000000003.jsonl` | synthetic | 2.1.322 (written as) | — | — | 2 |
| `synthetic_rule3_rule4` | `synthetic_rule3_rule4/00000000-0000-4000-8000-00000000a003.jsonl` | synthetic | 2.1.322 (written as) | — | — | 10 |
| `synthetic_modifiers_absent` | `synthetic_modifiers_absent/00000000-0000-4000-8000-00000000a004.jsonl` | synthetic | 2.1.322 (written as) | — | — | 3 |

Classes whose directory starts with `synthetic_` are hand-written; they model shapes no host transcript on the
cutting host shows:

- `synthetic_main_copy/`: a sidechain copy of a request inside the main file, also copied into a sub-agent file
  whose first record is earlier. The main file's copy counts.
- `synthetic_cache_split/`: two copies of one request that split the cache write differently (5-minute 100 in
  one, 1-hour 90 in the other), and a record with no `cache_creation` object.
- `synthetic_rule3_rule4/`: an `isApiErrorMessage` record, a `<synthetic>` record, model ids that fail the id
  rule (a trailing newline, 65 characters, ANSI escapes) and a usage record with no message id.
- `synthetic_modifiers_absent/`: a request whose records carry no `speed`, `service_tier` or `inference_geo`.

## Counting rule (rule 1) as both implementations apply it

A session tree is `<class>/<session id>.jsonl` (the main file, which may be absent) plus every `*.jsonl` under `<class>/<session id>/`, recursively. Requests are deduplicated within a tree, never across trees. A request is the set of `assistant` records of the tree that share a non-empty `message.id`, after dropping every failed record (`isApiErrorMessage` true, or `message.model` `<synthetic>`). The file a request is counted in is the main file when it holds a record of the request; otherwise, among the files that hold one, the file whose first record carrying a parseable `timestamp` is earliest; a file with no timestamped record sorts last; remaining ties go to the smallest path relative to the corpus root, compared byte by byte. Each usage field is the maximum over every record of the request in every file of the tree; the 5-minute and the 1-hour cache writes are maximised separately. A record's 1-hour share is `cache_creation.ephemeral_1h_input_tokens` (0 when absent) and its 5-minute share is `cache_creation.ephemeral_5m_input_tokens`, else `cache_creation_input_tokens` minus the 1-hour share, and 0 if that is negative. Thinking is `output_tokens_details.thinking_tokens`, 0 when absent. A request's model is the `message.model` its records carry (a missing or `null` model says nothing): it is stored verbatim when they all carry the same id and that id passes the model-id rule, and as `unrecognised` otherwise. `internal/cost/reduce.go` and `perfeval.py reconcile` both implement this paragraph.

## Excluded on purpose

- Turns opened by a `user` record carrying `isCompactSummary` or `isMeta`. The allowlist drops both keys, so the
  reducer cannot tell such a record from a prompt; how those turns should count is an open, escalated question.
  The one exception is `multi_span_host_turn`, whose second turn, opened by an `isMeta` record, is the class
  itself.
- The rule-earlier cases where the turn rule starts exactly 120.0 s before the host's turn record. The offset is
  unexplained.
- Live sessions: no file was cut from a session still being written.
