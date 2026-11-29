"""Cut the content-free reducer corpus from host Claude Code transcripts.

Usage:
    python3 -I cut_corpus.py --src <projects dir> --out <corpus dir> \
        --rewrite-from <private root> --rewrite-to <public root>

Reads the transcripts under --src read-only and writes one excerpt per CUTS
row. Every record keeps only the keys in the allowlist below; see README.md.
Run once by the implementer on the cutting host, never in CI.
"""

import argparse
import glob
import json
import os
import sys

MARKERS = (
    "[Request interrupted by user]",
    "[Request interrupted by user for tool use]",
)

TOP_LEVEL_KEYS = (
    "type",
    "timestamp",
    "sessionId",
    "agentId",
    "isSidechain",
    "isApiErrorMessage",
    "entrypoint",
    "version",
    "cwd",
    "subtype",
    "durationMs",
    "toolUseResult",
    "message",
)

MESSAGE_KEYS = ("id", "model", "stop_reason", "usage", "content")

FORK = "259e85c8-0ed4-4f29-8111-feb4695a0373"
STREAMING = "d550adc5-7dda-4aeb-8e4a-73a503369f2f"

# (class, session id, file within the session ("" = main file), first, last, truncate)
# first/last are 1-based inclusive line numbers of the source file; None = whole file.
# truncate: the last kept line is cut to half its length and written without a newline.
CUTS = (
    ("fork_tree", FORK, "subagents/agent-a0ba4872b35573c1d.jsonl", 1, 48, False),
    ("fork_tree", FORK, "subagents/agent-a13d89270387ecba3.jsonl", 1, 64, False),
    ("fork_tree", FORK, "subagents/agent-a7e27a8a062e6cd78.jsonl", 1, 51, False),
    ("fork_tree", FORK, "subagents/agent-aa199fd847fd9c8c1.jsonl", 1, 44, False),
    ("fork_tree", FORK, "subagents/agent-ae1c13d7f6af4a9ed.jsonl", 1, 52, False),
    ("straddle", STREAMING, "subagents/agent-aeed381f9df3d5739.jsonl", None, None, False),
    ("straddle", "e1546f91-5639-4a40-af8a-eb05500d554a", "", 316, 334, False),
    ("partial_tail", STREAMING, "subagents/agent-aeed381f9df3d5739.jsonl", 1, 44, True),
    ("partial_tail", "af26fa3f-1ee7-408a-9949-e2a330e6ae27", "", 1, 33, True),
    ("interruption", "40c997d1-736c-4b5d-ba0b-56a1106ad755", "", None, None, False),
    ("interruption", "a4682d2d-71d5-4fbe-9594-cb55b2f8102c", "subagents/agent-a4759dbaf1967328c.jsonl", None, None, False),
    ("zero_length_host_turn", "f7ac0c06-4054-4b6d-b8dc-31faf27508e1", "", 382, 397, False),
    ("zero_length_host_turn", "2e6451b4-9caa-42e6-b1c6-2ec3d49ee215", "", 620, 648, False),
    ("host_versions", "e243c622-80ef-4e53-9fda-8cd717b5d42e", "", 1418, 1435, False),
    ("host_versions", "768436ff-b64c-46c9-aab6-48fbc46b77b4", "", 353, 367, False),
    ("multi_span_host_turn", "d9dffee8-d8ea-4faa-b777-6477777743e1", "", None, None, False),
    ("failed_request", "56081840-a231-4666-b8da-4581e561854b", "", None, None, False),
)


class CutError(Exception):
    pass


def find_source(src, sid, rel):
    if rel:
        pattern = os.path.join(glob.escape(src), "*", sid, *rel.split("/"))
    else:
        pattern = os.path.join(glob.escape(src), "*", sid + ".jsonl")
    hits = glob.glob(pattern)
    if len(hits) != 1:
        raise CutError("%s %s: expected exactly one source file, found %d" % (sid, rel or "main", len(hits)))
    return hits[0]


def output_path(out, cls, sid, rel):
    if rel:
        return os.path.join(out, cls, sid, *rel.split("/"))
    return os.path.join(out, cls, sid + ".jsonl")


def rewrite_cwd(cwd, rewrite_from, rewrite_to):
    if cwd == rewrite_from:
        return rewrite_to
    if isinstance(cwd, str) and cwd.startswith(rewrite_from + "/"):
        return rewrite_to + cwd[len(rewrite_from):]
    raise CutError("cwd outside --rewrite-from: refusing to emit it")


def cut_content(content):
    if isinstance(content, str):
        if content in MARKERS:
            return [{"type": "text", "text": content}]
        return ""
    if isinstance(content, list):
        items = []
        for item in content:
            if not isinstance(item, dict):
                raise CutError("content item is not an object")
            kept = {"type": item.get("type")}
            if item.get("type") == "text" and item.get("text") in MARKERS:
                kept["text"] = item["text"]
            items.append(kept)
        return items
    raise CutError("content is neither a string nor a list")


def cut_message(message):
    if not isinstance(message, dict):
        raise CutError("message is not an object")
    kept = {}
    for key in MESSAGE_KEYS:
        if key not in message:
            continue
        kept[key] = cut_content(message[key]) if key == "content" else message[key]
    return kept


def cut_record(rec, rewrite_from, rewrite_to):
    if not isinstance(rec, dict):
        raise CutError("record is not an object")
    rtype = rec.get("type")
    kept = {}
    for key in TOP_LEVEL_KEYS:
        if key not in rec:
            continue
        value = rec[key]
        if key == "durationMs":
            if rtype != "system" or rec.get("subtype") != "turn_duration":
                continue
        elif key == "toolUseResult":
            value = {}
        elif key == "message":
            if rtype not in ("user", "assistant"):
                continue
            value = cut_message(value)
        elif key == "cwd":
            value = rewrite_cwd(value, rewrite_from, rewrite_to)
        kept[key] = value
    return kept


def read_lines(path):
    with open(path, "r", encoding="utf-8") as f:
        return f.read().split("\n")


def cut_one(src, out, row, rewrite_from, rewrite_to):
    cls, sid, rel, first, last, truncate = row
    path = find_source(src, sid, rel)
    lines = read_lines(path)
    if lines and lines[-1] == "":
        lines.pop()
    if first is None:
        first, last = 1, len(lines)
    if not (1 <= first <= last <= len(lines)):
        raise CutError("%s %s: range %d-%d outside 1-%d" % (sid, rel or "main", first, last, len(lines)))
    emitted = []
    for number in range(first, last + 1):
        try:
            rec = json.loads(lines[number - 1])
        except ValueError:
            raise CutError("%s %s: line %d is not JSON" % (sid, rel or "main", number))
        try:
            kept = cut_record(rec, rewrite_from, rewrite_to)
        except CutError as e:
            raise CutError("%s %s: line %d: %s" % (sid, rel or "main", number, e))
        emitted.append(json.dumps(kept, separators=(",", ":")))
    body = "".join(line + "\n" for line in emitted[:-1])
    tail = emitted[-1]
    body += tail[: len(tail) // 2] if truncate else tail + "\n"
    target = output_path(out, cls, sid, rel)
    os.makedirs(os.path.dirname(target), exist_ok=True)
    with open(target, "w", encoding="utf-8", newline="") as f:
        f.write(body)
    return os.path.relpath(target, out), len(emitted)


def main(argv):
    parser = argparse.ArgumentParser(description="Cut the content-free reducer corpus.")
    parser.add_argument("--src", required=True)
    parser.add_argument("--out", required=True)
    parser.add_argument("--rewrite-from", required=True)
    parser.add_argument("--rewrite-to", required=True)
    args = parser.parse_args(argv)
    rewrite_from = args.rewrite_from.rstrip("/")
    if not rewrite_from:
        parser.error("--rewrite-from must not be empty")
    try:
        for row in CUTS:
            rel, count = cut_one(args.src, args.out, row, rewrite_from, args.rewrite_to)
            print("%s\t%d" % (rel.replace(os.sep, "/"), count))
    except CutError as e:
        print("cut_corpus: %s" % e, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
