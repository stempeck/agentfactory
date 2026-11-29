#!/usr/bin/env python3
"""Measurements for the perfeval-agent skill, read from an agentfactory factory's own data.

  steps     wall-clock profile per formula step (af telemetry report --json)
  runs      every run's identity and counts from telemetry alone; with --repo, the formula
            text each run ran, whether today's text has run, and the commits since
  children  which parent step waited for each child agent's run
  tokens    the command's cost per step, run line and grader, ranked centres (dollars, or tokens where
            there is no rate), and finer cuts grouped from its --requests rows
  time      where a step's wall clock goes, from the transcripts
  gate      fidelity-gate evaluations, flag clusters and the wakes gate mail caused
  selftest  build a fixture factory and check every command against hand-computed values
  reconcile recount a transcript corpus under the cost reducer's rules 1-4 and print every difference;
            with --run, recount one run from its transcripts and print every difference from the command's

Standard library only; Python 3.9+ (vanilla macOS) and Linux."""
import argparse
import collections
import contextlib
import datetime as dt
import decimal
import glob
import hashlib
import io
import json
import os
import re
import shutil
import statistics
import subprocess
import sys
import tempfile

SPAN_STATUSES = ("closed", "gate-waiting", "ended")
GRADER_PREFIX = "Current step:"
# time also keeps quality-gate graders out of the main sessions; gate counts fidelity graders only.
GRADER_PREFIXES = (GRADER_PREFIX, "Assistant response: ")
SESSION_START = "session start (launch or handoff)"
LEAD = dt.timedelta(seconds=90)
SLACK = dt.timedelta(minutes=10)
LONG_GAP = 600
PAUSE = 55
WAIT_SHAPED = re.compile(r"\b(Await|Dispatch|Wait)\b", re.I)
WRITE_TOOLS = ("Write", "Edit", "MultiEdit", "NotebookEdit")


# ---- small helpers ------------------------------------------------------------------------

def parse_ts(s):
    if not s or len(s) < 19:
        return None
    try:
        t = dt.datetime.strptime(s[:19], "%Y-%m-%dT%H:%M:%S")
    except ValueError:
        return None
    frac = re.match(r"\.(\d+)", s[19:])
    return t + dt.timedelta(microseconds=int(frac.group(1)[:6].ljust(6, "0"))) if frac else t


def fmt_ts(t):
    return t.strftime("%Y-%m-%dT%H:%M:%SZ") if t else "-"


def utc(iso):
    """A git %cI time (with offset) as naive UTC, comparable with telemetry times."""
    t = dt.datetime.strptime(iso[:19], "%Y-%m-%dT%H:%M:%S")
    off = iso[19:]
    if off and off != "Z":
        sign = 1 if off[0] == "+" else -1
        t -= sign * dt.timedelta(hours=int(off[1:3]), minutes=int(off[4:6]))
    return t


def median(values):
    values = [v for v in values if v is not None]
    return statistics.median(values) if values else None


def pearson(xs, ys):
    if len(xs) < 3:
        return None
    mx, my = statistics.mean(xs), statistics.mean(ys)
    sxx, syy = sum((x - mx) ** 2 for x in xs), sum((y - my) ** 2 for y in ys)
    if not sxx or not syy:
        return None
    return sum((x - mx) * (y - my) for x, y in zip(xs, ys)) / (sxx * syy) ** 0.5


def read_jsonl(path):
    with open(path, errors="replace") as fh:
        for line in fh:
            try:
                yield json.loads(line)
            except ValueError:
                continue


def minutes(seconds):
    return round(seconds / 60.0, 1)


def rounded(v, digits=1):
    return None if v is None else round(v, digits)


def mtok(v):
    return "%.2fM" % (v / 1e6)


def pct(part, whole):
    return "%.1f%%" % (100.0 * part / whole) if whole else "-"


def dominant(parts):
    """The part holding at least half of the total, else 'mixed': the only basis for calling
    something context-, output- or wait-bound."""
    total = sum(parts.values())
    if not total:
        return "-"
    k = max(parts, key=parts.get)
    return k if 2 * parts[k] >= total else "mixed"


def table(title, header, rows, limit=None):
    rows = [[str(c) for c in r] for r in (rows[:limit] if limit else rows)]
    if title:
        print("\n" + title)
    if not rows:
        print("  (none)")
        return
    widths = [min(60, max(len(str(h)), *(len(r[i]) for r in rows))) for i, h in enumerate(header)]
    for r in [list(map(str, header))] + rows:
        print("  " + "  ".join(c[:w].ljust(w) for c, w in zip(r, widths)).rstrip())


# ---- factory data: telemetry report and steps log -----------------------------------------

def load_report(path, instances=None):
    with open(path) as fh:
        rows = json.load(fh)["rows"]
    for r in rows:
        r["start"] = parse_ts(r.get("started"))
        r["end"] = r["start"] + dt.timedelta(milliseconds=r.get("duration_ms") or 0) if r["start"] else None
        r["label"] = re.sub(r"^Step: ", "", r.get("step") or "")
    return [r for r in rows if not instances or r.get("instance_id") in instances]


def step_value(r):
    """A step as the command names it (<formula>/<step label>), else its title on an older report."""
    if r.get("formula") and r.get("step_label"):
        return "%s/%s" % (r["formula"], r["step_label"])
    return re.sub(r"^Step: ", "", r.get("step") or "")


def is_span(r):
    return r["start"] is not None and r.get("status") in SPAN_STATUSES


def spans(rows):
    """instance id -> sorted (start, end, label) of its rows that carry a full span."""
    out = collections.defaultdict(list)
    for r in rows:
        if is_span(r):
            out[r["instance_id"]].append((r["start"], r["end"], r["label"]))
    return {k: sorted(v) for k, v in out.items()}


def identities(steps_log):
    """instance id -> what its telemetry records say about it: worktree, model, formula
    digest, af build (instance_start), host versions, sub-agent launches, gate flags (step_end)."""
    ident = {}
    for rec in read_jsonl(steps_log):
        iid = rec.get("instance_id")
        if not iid:
            continue
        x = ident.setdefault(iid, {"worktree": None, "model": "-", "digest": "", "af_commit": "-", "hosts": set(),
                                   "subagent_launches": None, "gate_flags": None})
        x["worktree"] = x["worktree"] or rec.get("worktree_id") or None
        if rec.get("event") == "instance_start":
            x.update(model=rec.get("model") or "-", digest=rec.get("formula_digest") or "", af_commit=rec.get("af_commit") or "-")
        elif rec.get("event") == "step_end":
            if rec.get("host_version"):
                x["hosts"].add(rec["host_version"])
            for k in ("subagent_launches", "gate_flags"):
                if rec.get(k) is not None:
                    x[k] = (x[k] or 0) + rec[k]
    return ident


# ---- transcripts --------------------------------------------------------------------------

def transcript_roots(roots):
    if roots:
        return roots
    return [os.path.join(os.environ.get("CLAUDE_CONFIG_DIR") or os.path.expanduser("~/.claude"), "projects")]


def project_dirs(roots, agent, worktree=None):
    """One group per project directory name, holding that directory's copy under every root."""
    pattern = "*%s--agentfactory-agents-%s" % (worktree, agent) if worktree else "*agentfactory-agents-%s" % agent
    groups = collections.defaultdict(list)
    for root in roots:
        for d in sorted(glob.glob(os.path.join(root, pattern))):
            if os.path.isdir(d):
                groups[os.path.basename(d)].append(d)
    return [tuple(groups[k]) for k in sorted(groups)]


def merged_files(group, *parts, recursive=False):
    """Files under every copy of one project directory, one per relative path. A backup root and
    the live root can both hold a session and either copy may be the more complete, so the
    larger wins."""
    best = {}
    for d in group:
        for f in glob.glob(os.path.join(d, *parts), recursive=recursive):
            rel = os.path.relpath(f, d)
            if rel not in best or os.path.getsize(f) > os.path.getsize(best[rel]):
                best[rel] = f
    return [best[k] for k in sorted(best)]


def content_of(rec):
    msg = rec.get("message")
    return msg.get("content") if isinstance(msg, dict) else None


def text_of(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return " ".join(b.get("text", "") for b in content if isinstance(b, dict) and b.get("type") == "text")
    return ""


def is_tool_result(content):
    return isinstance(content, list) and bool(content) and isinstance(content[0], dict) and content[0].get("type") == "tool_result"


def prompt_text(rec):
    c = content_of(rec)
    return c if isinstance(c, str) else json.dumps(c)


def first_prompt(path):
    for rec in read_jsonl(path):
        if rec.get("type") == "user":
            return prompt_text(rec)
    return ""


def session_files(group, prefixes=(GRADER_PREFIX,)):
    """(main sessions, grader sessions) of a project directory group."""
    mains, graders = [], []
    for f in merged_files(group, "*.jsonl"):
        (graders if first_prompt(f).startswith(prefixes) else mains).append(f)
    return mains, graders


def subagent_files(group):
    return merged_files(group, "*", "subagents", "**", "agent-*.jsonl", recursive=True)


def role_of(path):
    try:
        with open(path[: -len(".jsonl")] + ".meta.json") as fh:
            meta = json.load(fh)
        return meta.get("description") or meta.get("agentType") or "?"
    except (OSError, ValueError):
        return "?"


def file_window(path):
    ts = [t for t in (parse_ts(r.get("timestamp")) for r in read_jsonl(path)) if t]
    return (min(ts), max(ts)) if ts else (None, None)


def wake_kind(text):
    if "task-notification" in text:
        return "sub-agent completion notification"
    m = re.search(r"NEW MAIL from ([\w.-]+)\s+Subject: ([A-Za-z_:]+)", text)
    if m:
        if m.group(2) in ("STEP_FIDELITY", "FIDELITY_ESCALATION"):
            return "fidelity-gate mail (%s)" % m.group(2)
        return "mail from %s: %s" % m.groups()
    if "are you doing your job" in text:
        return "watchdog nudge"
    if text.strip().startswith("af prime") or "Run `af prime`" in text:
        return "re-prime"
    if "improve" in text.lower() and "agent" in text.lower():
        return "improvement hook"
    return "other prompt"


def prompts(path):
    """(time, kind) of every prompt that starts a turn. A session's first prompt is its start: a
    launch and a handoff's fresh session send the same text."""
    first = True
    for rec in read_jsonl(path):
        if rec.get("type") == "user" and not is_tool_result(content_of(rec)):
            yield parse_ts(rec.get("timestamp")), SESSION_START if first else wake_kind(prompt_text(rec))
            first = False


def windows(insts):
    """(instance, lo, hi): an instance's transcript window runs from its first step start minus
    LEAD to the next instance's start in the same directories."""
    starts = collections.defaultdict(list)
    for x in insts:
        for d in x["dirs"]:
            starts[d].append(x["start"])
    out = []
    for x in insts:
        later = [s for d in x["dirs"] for s in starts[d] if s > x["start"]]
        out.append((x, x["start"] - LEAD, min(later) if later else dt.datetime.max))
    return out


def resolve(a):
    """The selected instances, each with its step spans and its transcript directory groups."""
    wanted = set(a.instances.split(",")) if a.instances else None
    rows = load_report(a.report, wanted)
    ident, roots = identities(a.steps_log), transcript_roots(a.transcripts)
    out = []
    for iid, st in sorted(spans(rows).items(), key=lambda kv: kv[1][0][0]):
        wt = ident.get(iid, {}).get("worktree")
        out.append({"id": iid, "worktree": wt, "steps": st, "start": st[0][0], "end": max(e for _, e, _ in st),
                    "dirs": project_dirs(roots, a.agent, wt) if wt else []})
    return out


# ---- steps --------------------------------------------------------------------------------

def step_ids(steps_log):
    """(instance id, step title) -> the formula's step id, which survives a title change."""
    ids = {}
    for rec in read_jsonl(steps_log) if steps_log else []:
        if rec.get("event") == "step_end" and rec.get("step_label"):
            ids[(rec.get("instance_id"), re.sub(r"^Step: ", "", rec.get("step_title") or ""))] = rec["step_label"]
    return ids


def cmd_steps(a):
    wanted = set(a.instances.split(",")) if a.instances else None
    rows = load_report(a.report, wanted)
    with open(a.report) as fh:
        lines = json.load(fh).get("run_lines")
    if lines is not None:
        # The improvement session and the time between steps are run lines, not steps: a report
        # that carries run_lines lists them there and keeps a run_line row in rows for old readers.
        rows = [r for r in rows if r.get("kind") != "run_line"]
        lines = [{"instance": l.get("instance_id"), "scope": l.get("scope"), "state": (l.get("cost") or {}).get("state"),
                  "cost": render_cost(l.get("cost"))} for l in lines if not wanted or l.get("instance_id") in wanted]
    ids, latest = step_ids(a.steps_log), {}
    for r in sorted((r for r in rows if r["start"]), key=lambda r: r["start"]):
        key = ids.get((r.get("instance_id"), r["label"]))
        if key:
            latest[key] = r["label"]
    for r in rows:
        key = ids.get((r.get("instance_id"), r["label"]))
        r["label"] = latest.get(key, r["label"])
    by, longest, no_start, excluded = collections.defaultdict(list), {}, collections.defaultdict(list), []
    for r in rows:
        mins = (r.get("duration_ms") or 0) / 60000.0
        if r.get("status") not in SPAN_STATUSES:
            excluded.append(r)
        elif r["start"] is None:
            no_start[r["label"]].append(mins)
        else:
            by[r["label"]].append(mins)
            if mins >= longest.get(r["label"], (-1, ""))[0]:
                longest[r["label"]] = (mins, r.get("instance_id"))
    steps = sorted(({"step": k, "runs": len(v), "median_min": round(median(v), 1), "min_min": round(min(v), 1),
                     "max_min": round(max(v), 1), "max_instance": longest[k][1], "wait_shaped": bool(WAIT_SHAPED.search(k))}
                    for k, v in by.items()), key=lambda x: -x["median_min"])
    run_min = sum(x["median_min"] for x in steps)
    for x in steps:
        x["share_of_median_run_pct"] = round(100.0 * x["median_min"] / run_min) if run_min else 0
    starts = [r["start"] for r in rows if r["start"]]
    out = {"summary": {"instances": len({r.get("instance_id") for r in rows}), "first": fmt_ts(min(starts)) if starts else "-",
                       "last": fmt_ts(max(starts)) if starts else "-", "median_run_min": round(run_min, 1),
                       "wait_shaped_share_pct": round(100.0 * sum(x["median_min"] for x in steps if x["wait_shaped"]) / run_min)
                       if run_min else 0,
                       "rows_without_start": {k: {"runs": len(v), "median_min": round(median(v), 1)} for k, v in no_start.items()}},
           "steps": steps,
           "excluded": [{"status": r.get("status"), "instance": r.get("instance_id"), "step": r["label"],
                         "minutes": round((r.get("duration_ms") or 0) / 60000.0), "started": r.get("started")} for r in excluded]}
    if lines is not None:
        out["run_lines"] = lines
    if a.json:
        return out
    s = out["summary"]
    print("instances=%(instances)d  %(first)s..%(last)s  median run=%(median_run_min)s min  "
          "wait-shaped steps=%(wait_shaped_share_pct)s%%" % s)
    table("steps by median span (closed, gate-waiting and ended rows are each the whole span)",
          ["step", "runs", "median", "min", "max", "share", "max run", ""],
          [[x["step"], x["runs"], x["median_min"], x["min_min"], x["max_min"], "%d%%" % x["share_of_median_run_pct"], x["max_instance"],
            "wait-shaped" if x["wait_shaped"] else ""] for x in steps])
    table("rows with no start time, not part of the median run (the improvement hook runs after the last step)",
          ["step", "runs", "median"], [[k, v["runs"], v["median_min"]] for k, v in s["rows_without_start"].items()])
    table("excluded rows (not a full span; INTERRUPTED durations are meaningless)", ["status", "instance", "step", "minutes", "started"],
          [[e["status"], e["instance"], e["step"], e["minutes"], e["started"]] for e in out["excluded"]])
    if lines is not None:
        table("run lines (not steps: the improvement session and the time outside every step)", ["instance", "run line", "cost"],
              [[l["instance"], l["scope"], l["cost"]] for l in lines])
    return None


# ---- runs ---------------------------------------------------------------------------------

def git(repo, *args):
    return subprocess.run(["git", "-C", repo] + list(args), capture_output=True, check=True).stdout


def formula_commits(repo, paths):
    """(utc time, hash, subject, path at that commit) of every commit touching any path."""
    found = {}
    for path in paths:
        try:
            log = git(repo, "log", "--follow", "--format=%x00%H%x09%cI%x09%s", "--name-only", "--", path).decode()
        except subprocess.CalledProcessError:
            continue
        for chunk in log.split("\x00")[1:]:
            lines = [l for l in chunk.splitlines() if l.strip()]
            h, when, subject = lines[0].split("\t", 2)
            found[(h, lines[-1])] = (utc(when), h[:8], subject[:60], lines[-1])
    return sorted(found.values())


def commit_digests(repo, commits):
    out = {}
    for t, h, subject, path in commits:
        try:
            out.setdefault(hashlib.sha256(git(repo, "show", "%s:%s" % (h, path))).hexdigest(), (t, h, subject, path))
        except subprocess.CalledProcessError:
            continue
    return out


def read_values(path, windows):
    kept, dropped = {}, 0
    with open(path) as fh:
        for line in fh:
            parts = line.rstrip("\n").split("\t")
            t = parse_ts(parts[0]) if len(parts) >= 2 else None
            if not t:
                continue
            owner = next((iid for iid, (lo, hi) in windows.items() if lo <= t <= hi), None)
            if owner:
                kept.setdefault(owner, float(parts[1]))
            else:
                dropped += 1
    return kept, dropped


def cmd_runs(a):
    rows = load_report(a.report)
    ident, sp = identities(a.steps_log), spans(rows)
    windows = {iid: (st[0][0], max(e for _, e, _ in st)) for iid, st in sp.items()}
    values, dropped = read_values(a.values, windows) if a.values else ({}, 0)
    commits = formula_commits(a.repo, a.formula) if a.repo else []
    known = commit_digests(a.repo, commits) if a.repo else {}
    runs = []
    for iid, st in sorted(sp.items(), key=lambda kv: kv[1][0][0]):
        x = ident.get(iid, {"model": "-", "digest": "", "af_commit": "-", "hosts": set(), "subagent_launches": None, "gate_flags": None})
        hit = known.get(x["digest"])
        runs.append({"instance": iid, "start": fmt_ts(st[0][0]), "span_min": minutes((windows[iid][1] - windows[iid][0]).total_seconds()),
                     "model": x["model"], "digest": x["digest"][:8] or "-", "af_commit": x["af_commit"],
                     "host": ",".join(sorted(x["hosts"])) or "-",
                     "subagent_launches": x["subagent_launches"], "gate_flags": x["gate_flags"], "value": values.get(iid),
                     "text": hit[1] if hit else ("uncommitted" if x["digest"] and a.repo else "-"),
                     "steps": {f: (round(sum((e - s).total_seconds() for s, e, l in st if f.lower() in l.lower()) / 60.0, 1)
                                   if any(f.lower() in l.lower() for _, _, l in st) else None) for f in a.step}})
    groups = collections.OrderedDict()
    for r, x in ((r, ident.get(r["instance"], {})) for r in runs):
        g = groups.setdefault(x.get("digest", ""), {"runs": [], "models": collections.Counter()})
        g["runs"].append(r)
        g["models"][r["model"]] += 1
    today = []
    for path in a.formula if a.repo else []:
        full = os.path.join(a.repo, path)
        if os.path.exists(full):
            with open(full, "rb") as fh:
                d = hashlib.sha256(fh.read()).hexdigest()
            today.append({"path": path, "digest": d[:8], "runs": len(groups.get(d, {"runs": []})["runs"])})
    last = max((parse_ts(r["start"]) for r in runs), default=None)
    newer = [{"commit": h, "time": fmt_ts(t), "path": p, "subject": s} for t, h, s, p in commits if last and t > last]
    unclosed = sorted(set(ident) - set(sp))
    out = {"runs": runs, "unclosed": unclosed, "values_dropped": dropped,
           "texts": [{"digest": d[:8] or "-", "commit": known[d][1] if d in known else ("uncommitted" if d else "-"),
                      "commit_time": fmt_ts(known[d][0]) if d in known else "-", "path": known[d][3] if d in known else "-",
                      "runs": [r["instance"] for r in g["runs"]], "models": dict(g["models"]),
                      "median_min": {f: rounded(median([r["steps"][f] for r in g["runs"]])) for f in a.step}} for d, g in groups.items()],
           "today": today, "commits_after_last_run": newer}
    if a.json:
        return out
    show = lambda v: "-" if v is None else v
    table("runs (span = first step start to last step end)",
          ["instance", "start", "span", "model", "digest", "text", "af", "host", "subs", "flags"]
          + (["value"] if a.values else []) + a.step,
          [[r["instance"], r["start"], r["span_min"], r["model"], r["digest"], r["text"], r["af_commit"][:9], r["host"],
            show(r["subagent_launches"]), show(r["gate_flags"])]
           + ([show(r["value"])] if a.values else []) + [show(r["steps"][f]) for f in a.step]
           for r in runs])
    if a.values:
        print("values: %d runs carry one; %d values outside every run window dropped" % (len(values), dropped))
    if unclosed:
        print("instances in the steps log that closed no step (interrupted or aborted): %s" % ", ".join(unclosed))
    if a.repo:
        table("runs grouped by the formula text they ran (instance_start formula_digest matched to a commit's file)",
              ["digest", "commit", "committed (UTC)", "path", "runs", "models"] + ["median %s" % f for f in a.step],
              [[t["digest"], t["commit"], t["commit_time"], t["path"], len(t["runs"]), ",".join("%s:%d" % kv for kv in t["models"].items())]
               + [show(t["median_min"][f]) for f in a.step] for t in out["texts"]])
        for t in out["texts"]:
            print("  %s: %s" % (t["digest"], ", ".join(t["runs"])))
        if not commits:
            print("no commit of %s in %s's git: the text an older run ran cannot be recovered, only compared by digest" % (
                " or ".join(a.formula), a.repo))
        print("\ntoday's text")
        for t in today:
            print("  %s: digest %s, %d run(s) on this exact text%s" % (t["path"], t["digest"], t["runs"], "" if t["runs"] else
                  " -- the measurements come from older text; diff it against today's before proposing a lever"))
        table("commits to the formula after the last run started", ["commit", "time", "path", "subject"],
              [[c["commit"], c["time"], c["path"], c["subject"]] for c in newer])
    return None


# ---- children -----------------------------------------------------------------------------

def holder(t, parent_rows):
    """The parent row whose window holds t (latest-starting), else the first starting within SLACK after it."""
    inside = [r for r in parent_rows if r["start"] <= t <= r["end"]]
    if inside:
        return max(inside, key=lambda r: r["start"])
    ahead = [r for r in parent_rows if dt.timedelta(0) < r["start"] - t <= SLACK]
    return min(ahead, key=lambda r: r["start"]) if ahead else None


def cmd_children(a):
    """An orchestrator dispatches a child in one step and waits for it in a later one, so each
    child run belongs to the parent step it ENDED in, the step that waited for it."""
    parent = [r for r in load_report(a.report) if is_span(r)]
    by_step = collections.defaultdict(list)
    for r in parent:
        by_step[r["label"]].append(r)
    result = []
    for spec in a.child:
        name, path = spec.split("=", 1)
        ended = {}
        for st in spans(load_report(path)).values():
            s, e = st[0][0], max(x[1] for x in st)
            row = holder(e, parent)
            if row is not None and (id(row) not in ended or e > ended[id(row)][1][1]):
                ended[id(row)] = (row, (s, e))
        for label, rs in by_step.items():
            hits = [ended[id(r)] for r in rs if id(r) in ended]
            if hits:
                dispatched = collections.Counter((holder(s, parent) or {"label": "(no parent step)"})["label"] for _, (s, e) in hits)
                result.append({"parent_step": label, "child": name, "matched": len(hits), "runs": len(rs),
                               "step_median_min": minutes(median([r["duration_ms"] / 1000.0 for r in rs])),
                               "child_median_min": minutes(median([(e - s).total_seconds() for _, (s, e) in hits])),
                               "end_delta_min": minutes(median([(e - r["end"]).total_seconds() for r, (s, e) in hits])),
                               "dispatched_in": dispatched.most_common(1)[0][0]})
    if a.json:
        return result
    table("parent steps by the child runs that ended in them (end delta = child end - step end)",
          ["parent step", "child", "match", "step med", "child med", "end delta", "dispatched in"],
          [[x["parent_step"], x["child"], "%d/%d" % (x["matched"], x["runs"]), x["step_median_min"], x["child_median_min"],
            "%+.1f" % x["end_delta_min"], x["dispatched_in"]] for x in sorted(result, key=lambda x: -x["matched"])])
    return None


# ---- tokens -------------------------------------------------------------------------------
# Every figure tokens prints is the command's: per step, run line and grader from the report's
# cost, the finer cuts by grouping the --requests rows. It counts no transcript itself, so its
# figures cannot drift from the console's; the transcripts only name each request's prompt and
# each sub-agent's role.

FIGURE_STATES = ("exact", "settling", "partial", "unverified")
TOKEN_KEYS = ("in_tokens", "out_tokens", "cache_read_tokens", "cache_write_tokens")
TOKEN_CLASSES = (("in", "in_tokens"), ("out", "out_tokens"), ("cache_read", "cache_read_tokens"),
                 ("cache_write", "cache_write_tokens"))
USD_CLASSES = ("in", "out", "cache_read", "cache_write_5m", "cache_write_1h")
USD_PLACES = decimal.Decimal("0.000001")
PARTS = ("own", "subagent", "nested", "grading")
RUN_LINE_CONTROLLER = {"before_first_step": "launch and the first prime",
                       "between_steps": "formula: step boundaries (handoff, re-prime, late mail)",
                       "after_last_step": "the sender of late mail",
                       "improvement": "factory config (improvement hook)"}


def usd_text(d):
    return None if d is None else format(d.quantize(USD_PLACES), "f")


def tokens_of(fig):
    return sum(fig.get(k) or 0 for k in TOKEN_KEYS)


def has_figure(cost):
    return isinstance(cost, dict) and cost.get("state") in FIGURE_STATES and isinstance(cost.get("total"), dict)


def figure_text(fig):
    n = tokens_of(fig)
    if fig.get("usd") is not None:
        return "%d tokens, $%s" % (n, fig["usd"])
    if fig.get("rate_state") == "no_rate":
        return "%d tokens, no rate" % n
    return "%d tokens, no dollar figure (rate %s)" % (n, fig.get("rate_state"))


def render_cost(cost):
    """The one rendering of each cost state: the figure; the figure tagged with a state that is not
    final; or, where the state has no figure, the state in its place."""
    cost = cost if isinstance(cost, dict) else {}
    state, reason = cost.get("state"), cost.get("reason")
    fig = figure_text(cost["total"]) if has_figure(cost) else None
    if fig and state == "exact":
        return fig
    if fig and state == "settling":
        return "%s [settling]" % fig
    if fig and state in ("partial", "unverified"):
        return "%s [%s]" % (fig, state + (": " + reason if reason else ""))
    if state == "unmeasured" and reason:
        return "unmeasured: %s" % reason
    return str(state)


def acc_new():
    return {"tokens": dict.fromkeys(TOKEN_KEYS + ("requests",), 0), "usd": decimal.Decimal(0),
            "by_class": dict.fromkeys(USD_CLASSES, decimal.Decimal(0)), "rates": set(), "members": 0}


def acc_add(acc, fig):
    """Add a cost.total, a cost part or a --requests row (one request, so it has no requests key).
    A dollar figure is summed only while every member is priced: a null usd is never a zero."""
    for k in TOKEN_KEYS:
        acc["tokens"][k] += fig.get(k) or 0
    acc["tokens"]["requests"] += (fig.get("requests") or 0) if "requests" in fig else 1
    acc["members"] += 1
    rate = fig.get("rate_state")
    if rate == "priced" and fig.get("usd") is not None:
        acc["rates"].add(rate)
        acc["usd"] += decimal.Decimal(fig["usd"])
        for c, v in (fig.get("usd_by_class") or {}).items():
            if c in acc["by_class"] and v is not None:
                acc["by_class"][c] += decimal.Decimal(v)
    else:
        acc["rates"].add("no_rate" if rate == "no_rate" else "partial")


def acc_rate(acc):
    r = acc["rates"]
    return "priced" if r <= {"priced"} else "no_rate" if r == {"no_rate"} else "partial"


def acc_figure(acc):
    rate = acc_rate(acc)
    out = dict(acc["tokens"])
    out.update(usd=usd_text(acc["usd"]) if rate == "priced" else None, rate_state=rate)
    return out


def centre(name, kind, costs, controller):
    """One ranked row: the figures of a step across runs, or of one run line across runs."""
    acc, parts, states, without = acc_new(), collections.OrderedDict(), collections.Counter(), collections.Counter()
    for cost in costs:
        if not has_figure(cost):
            without[str(cost.get("state") if isinstance(cost, dict) else None)] += 1
            continue
        acc_add(acc, cost["total"])
        if cost["state"] != "exact":
            states[cost["state"]] += 1
        for p in cost.get("parts") or []:
            acc_add(parts.setdefault(p.get("part"), acc_new()), p)
    fig = acc_figure(acc)
    if fig["rate_state"] == "priced":
        basis, dom = "usd by class", dominant(dict(acc["by_class"]))
    else:
        basis, dom = "tokens by class", dominant({c: acc["tokens"][k] for c, k in TOKEN_CLASSES})
    out = {"centre": name, "kind": kind, "runs": acc["members"], "total_tokens": tokens_of(fig), "basis": basis,
           "dominant": dom, "parts": {p: acc_figure(x) for p, x in parts.items()}, "states": dict(states),
           "without_figure": dict(without), "controller": controller}
    out.update(fig)
    return out


def requests_spec(v):
    inst, sep, path = v.partition("=")
    if not (inst and sep and path):
        raise argparse.ArgumentTypeError("want INSTANCE=PATH, got %r" % v)
    return inst, path


def default_af():
    return shutil.which("af") or os.path.expanduser("~/.local/bin/af")


def af_requests(af, instance):
    """The --requests payload of one run: the only af call perfeval makes."""
    p = subprocess.run([af, "telemetry", "report", "--json", "--instance", instance, "--requests"],
                       capture_output=True, timeout=600)
    if p.returncode != 0:
        raise RuntimeError("%s exited %d: %s" % (af, p.returncode, p.stderr.decode(errors="replace").strip()[:200]))
    return json.loads(p.stdout)


def load_requests(a, instances):
    """instance -> (source, rows or None). Given any --requests-file perfeval runs no af at all, so a
    run no file covers is reported as not supplied rather than fetched from the live factory."""
    files, out = dict(a.requests_file or []), {}
    for iid in instances:
        try:
            if iid in files:
                src = "file"
                with open(files[iid]) as fh:
                    doc = json.load(fh)
            elif files:
                out[iid] = ("not supplied", None)
                continue
            else:
                src, doc = "af", af_requests(a.af or default_af(), iid)
            if not isinstance(doc, dict) or doc.get("state") == "error" or not isinstance(doc.get("requests"), list):
                raise ValueError("no requests in the payload (state %s)" % (doc.get("state") if isinstance(doc, dict) else "?"))
            out[iid] = (src, doc["requests"])
        except (OSError, ValueError, RuntimeError, subprocess.SubprocessError) as e:
            print("perfeval: --requests for %s: %s" % (iid, e), file=sys.stderr)
            out[iid] = ("failed", None)
    return out


def message_wakes(path):
    """message id -> the kind of prompt that started its turn."""
    out, kinds, kind = {}, prompts(path), SESSION_START
    for rec in read_jsonl(path):
        if rec.get("type") == "user":
            if not is_tool_result(content_of(rec)):
                kind = next(kinds)[1]
            continue
        mid = (rec.get("message") or {}).get("id") if rec.get("type") == "assistant" else None
        if mid and mid not in out:
            out[mid] = kind
    return out


def subagent_detail(path, held_file):
    """Per sub-agent: tool calls, file-writing bytes, files read, and an estimate of what keeping
    held_file in context took: its tokens (bytes/4) written to the cache once, then read from the
    cache again on every later call."""
    tool_calls, write_bytes, reads, read_ids, held_ids, held_bytes = 0, 0, collections.Counter(), {}, set(), 0
    held_read, later, seen = 0.0, 0, set()
    for rec in read_jsonl(path):
        c = content_of(rec)
        if rec.get("type") == "assistant":
            mid = (rec.get("message") or {}).get("id")
            if mid and mid not in seen:
                seen.add(mid)
                if held_bytes:
                    held_read += held_bytes / 4.0
                    later += 1
            for b in c or []:
                if b.get("type") != "tool_use":
                    continue
                tool_calls += 1
                inp, name = b.get("input") or {}, b.get("name")
                if name in WRITE_TOOLS:
                    write_bytes += len(json.dumps(inp))
                elif name == "Bash" and ("<<" in inp.get("command", "") or "cat >" in inp.get("command", "")):
                    write_bytes += len(inp.get("command", ""))
                if name == "Read" and inp.get("file_path"):
                    path = inp["file_path"]
                    read_ids[b.get("id")] = ("tool output " if "/tool-results/" in path else "") + os.path.basename(path)
                if held_file and held_file in json.dumps(inp):
                    held_ids.add(b.get("id"))
        elif rec.get("type") == "user" and is_tool_result(c):
            for b in c:
                size = len(json.dumps(b.get("content")))
                if b.get("tool_use_id") in read_ids:
                    reads[read_ids[b["tool_use_id"]]] += size
                if b.get("tool_use_id") in held_ids:
                    held_bytes += size
    held = {"bytes": held_bytes, "cache_write_tokens_est": round(held_bytes / 4.0), "cache_read_tokens_est": round(held_read),
            "later_calls": later} if held_file else None
    return tool_calls, write_bytes, reads, held


def finer_cuts(a, insts, requests):
    """The wake-kind, sub-agent-role and part cuts: the --requests rows grouped, nothing counted."""
    by_wake, by_role, by_step_wake, prompt_n = (collections.OrderedDict(), collections.OrderedDict(),
                                                collections.OrderedDict(), collections.Counter())
    detail, reads, gate_turns = [], collections.Counter(), acc_new()
    for x, lo, hi in windows(insts):
        rows = requests.get(x["id"], (None, None))[1]
        if rows is None:
            continue
        mains = {os.path.basename(f): f for d in x["dirs"] for f in merged_files(d, "*.jsonl")}
        wakes, panes = {}, set()
        subs = collections.OrderedDict()
        for r in rows:
            if r.get("part") == "own":
                f = mains.get(r.get("transcript"))
                if f and f not in wakes:
                    wakes[f] = message_wakes(f)
                    panes.add(f)
                kind = wakes[f].get(r.get("message_id"), "(prompt not found)") if f else "(transcript not found)"
                acc_add(by_wake.setdefault(kind, acc_new()), r)
                acc_add(by_step_wake.setdefault((r.get("step"), kind), acc_new()), r)
                if kind.startswith("fidelity-gate mail"):
                    acc_add(gate_turns, r)
            elif r.get("part") == "subagent":
                subs.setdefault((r.get("session_id"), r.get("transcript")), []).append(r)
        for f in sorted(panes):
            for t, kind in prompts(f):
                if t and lo <= t < hi:
                    prompt_n[kind] += 1
        for (session, transcript), rs in subs.items():
            found = [f for d in x["dirs"] for f in merged_files(d, session or "*", "subagents", "**", transcript or "", recursive=True)]
            f = found[0] if found else None
            role = role_of(f) if f else "(transcript not found)"
            r_acc = by_role.setdefault(role, {"n": 0, "acc": acc_new(), "peak_ctx": 0})
            r_acc["n"] += 1
            for r in rs:
                acc_add(r_acc["acc"], r)
                r_acc["peak_ctx"] = max(r_acc["peak_ctx"], (r.get("in_tokens") or 0) + (r.get("cache_read_tokens") or 0)
                                        + (r.get("cache_write_tokens") or 0))
            if (a.detail or a.held_file) and f:
                tools, wbytes, rd, held = subagent_detail(f, a.held_file)
                first, last = file_window(f)
                fig = acc_new()
                for r in rs:
                    acc_add(fig, r)
                fig = acc_figure(fig)
                reads.update(rd)
                detail.append({"instance": x["id"], "step": collections.Counter(r.get("step") for r in rs).most_common(1)[0][0],
                               "role": role, "start": fmt_ts(first), "end": fmt_ts(last),
                               "minutes": minutes((last - first).total_seconds()) if first else None,
                               "calls": fig["requests"], "tool_calls": tools, "output_tokens": fig["out_tokens"],
                               "write_share_pct": round(100.0 * (wbytes / 4.0) / max(fig["out_tokens"], 1)),
                               "peak_ctx": max((r.get("in_tokens") or 0) + (r.get("cache_read_tokens") or 0)
                                               + (r.get("cache_write_tokens") or 0) for r in rs),
                               "usd": fig["usd"], "rate_state": fig["rate_state"], "held_file": held})
    return {"by_wake": {k: acc_figure(v) for k, v in by_wake.items()},
            "prompts": dict(prompt_n),
            "by_step_and_wake": [dict(step=k[0], wake=k[1], **acc_figure(v)) for k, v in by_step_wake.items()],
            "by_role": {k: dict(n=v["n"], peak_ctx=v["peak_ctx"], **acc_figure(v["acc"])) for k, v in by_role.items()},
            "gate_turns": acc_figure(gate_turns), "subagents": detail, "files_read": dict(reads.most_common(8))}


def fig_cell(fig):
    return ("$" + fig["usd"]) if fig.get("usd") is not None else "-"


def cmd_tokens(a):
    with open(a.report) as fh:
        doc = json.load(fh)
    wanted = set(a.instances.split(",")) if a.instances else None
    rows = [r for r in doc.get("rows") or [] if not wanted or r.get("instance_id") in wanted]
    lines = [l for l in doc.get("run_lines") or [] if not wanted or l.get("instance_id") in wanted]
    if "run_lines" not in doc and not any("cost" in r for r in rows):
        note = "no cost in this report (made by an older af): re-save it with this af's telemetry report --json"
        if a.json:
            return {"state": "no_cost", "note": note}
        print(note)
        return None
    steps = [r for r in rows if r.get("kind", "step") != "run_line"]
    per_step = [{"instance": r.get("instance_id"), "step": step_value(r), "title": r.get("step_title") or r.get("step"),
                 "status": r.get("status"), "state": (r.get("cost") or {}).get("state"), "reason": (r.get("cost") or {}).get("reason"),
                 "figure": dict(r["cost"]["total"]) if has_figure(r.get("cost")) else None, "rendering": render_cost(r.get("cost"))}
                for r in steps]
    run_lines = [{"instance": l.get("instance_id"), "scope": l.get("scope"), "state": (l.get("cost") or {}).get("state"),
                  "reason": (l.get("cost") or {}).get("reason"),
                  "figure": dict(l["cost"]["total"]) if has_figure(l.get("cost")) else None, "rendering": render_cost(l.get("cost"))}
                 for l in lines]
    costs = [r.get("cost") for r in steps] + [l.get("cost") for l in lines]
    figured = sorted({r.get("instance_id") for r in steps if has_figure(r.get("cost"))}
                     | {l.get("instance_id") for l in lines if has_figure(l.get("cost"))})
    n = max(len(figured), 1)

    by_name = collections.OrderedDict()
    for r in steps:
        by_name.setdefault(("step", step_value(r)), []).append(r.get("cost"))
    for l in lines:
        by_name.setdefault(("run line", "run line " + str(l.get("scope"))), []).append(l.get("cost"))
    centres = [centre(name, kind, cs, "formula: step text" if kind == "step"
                      else RUN_LINE_CONTROLLER.get(name[len("run line "):], "-")) for (kind, name), cs in by_name.items()]
    priced = sorted((c for c in centres if c["runs"] and c["rate_state"] == "priced"),
                    key=lambda c: (-decimal.Decimal(c["usd"]), c["centre"]))
    no_rate = sorted((c for c in centres if c["runs"] and c["rate_state"] != "priced"), key=lambda c: (-c["total_tokens"], c["centre"]))
    without = [{"centre": c["centre"], "kind": c["kind"], "states": c["without_figure"]} for c in centres if not c["runs"]]
    usd_total = sum((decimal.Decimal(c["usd"]) for c in priced), decimal.Decimal(0))
    nr_total = sum(c["total_tokens"] for c in no_rate)
    for i, c in enumerate(priced, 1):
        c.update(rank=i, share_pct=round(float(100 * decimal.Decimal(c["usd"]) / usd_total), 1) if usd_total else 0.0,
                 per_run=usd_text(decimal.Decimal(c["usd"]) / n))
    for i, c in enumerate(no_rate, 1):
        c.update(rank=i, share_pct=round(100.0 * c["total_tokens"] / nr_total, 1) if nr_total else 0.0,
                 per_run=round(c["total_tokens"] / n))

    graders, grader_steps, part_accs = acc_new(), collections.OrderedDict(), collections.OrderedDict()
    sessions = 0
    for name, cost in [(step_value(r), r.get("cost")) for r in steps] + [("run line " + str(l.get("scope")), l.get("cost")) for l in lines]:
        if not has_figure(cost):
            continue
        for p in cost.get("parts") or []:
            acc_add(part_accs.setdefault(p.get("part"), acc_new()), p)
            if p.get("part") == "grading":
                acc_add(graders, p)
                acc_add(grader_steps.setdefault(name, acc_new()), p)
                sessions += p.get("transcripts") or 0
    insts = resolve(a)
    requests = load_requests(a, figured)
    cuts = finer_cuts(a, [x for x in insts if x["id"] in requests], requests)
    gate = acc_new()
    for fig in (acc_figure(graders), cuts["gate_turns"]):
        if fig["requests"]:
            acc_add(gate, fig)
    out = {"coverage": {"runs": len({r.get("instance_id") for r in steps} | {l.get("instance_id") for l in lines}),
                        "with_figure": len(figured), "requests": {k: v[0] for k, v in requests.items()}},
           "per_step": per_step, "run_lines": run_lines,
           "graders": {"sessions": sessions, "total": acc_figure(graders),
                       "by_step": [dict(centre=k, **acc_figure(v)) for k, v in grader_steps.items()]},
           "centres": {"priced": priced, "no_rate": no_rate, "without_figure": without},
           "by_part": {k: acc_figure(v) for k, v in part_accs.items()},
           "gate_cost": acc_figure(gate),
           "total": {"usd": usd_text(usd_total), "priced_centres": len(priced), "no_rate_centres": len(no_rate),
                     "no_rate_tokens": nr_total},
           "finer": cuts}
    if a.json:
        return out
    req_note = ", ".join("%s %s" % kv for kv in sorted(out["coverage"]["requests"].items())) or "none"
    print("coverage: %d run(s) in the report, %d with a cost figure; --requests rows: %s"
          % (out["coverage"]["runs"], len(figured), req_note))
    table("per step (the command's cost of each step of each run)", ["instance", "step", "status", "cost"],
          [[s["instance"], s["step"], s["status"], s["rendering"]] for s in per_step])
    table("run lines (cost outside every step span)", ["instance", "run line", "cost"],
          [[l["instance"], l["scope"], l["rendering"]] for l in run_lines])
    tag = lambda c: ", ".join("%d %s" % (v, k) for k, v in sorted(c["states"].items()))
    split = lambda c: " ".join("%s %d" % (p, tokens_of(c["parts"][p])) for p in PARTS if p in c["parts"])
    table("cost centres with a rate: ranked by usd (dominant = the class holding >= 50% of the centre's dollars)",
          ["rank", "centre", "kind", "runs", "usd", "share", "per run", "dominant (usd by class)", "tokens by part", "not final", "controller"],
          [[c["rank"], c["centre"], c["kind"], c["runs"], "$" + c["usd"], "%.1f%%" % c["share_pct"], "$" + c["per_run"], c["dominant"],
            split(c), tag(c), c["controller"]] for c in priced])
    table("no rate: ranked by tokens (no dollar figure; dominant = the class holding >= 50% of the centre's tokens)",
          ["rank", "centre", "kind", "runs", "tokens", "share", "per run", "dominant (tokens by class)", "tokens by part", "not final",
           "controller"],
          [[c["rank"], c["centre"], c["kind"], c["runs"], c["total_tokens"], "%.1f%%" % c["share_pct"], c["per_run"], c["dominant"],
            split(c), tag(c), c["controller"]] for c in no_rate])
    if without:
        table("centres with no figure (the state is printed in place of a figure)", ["centre", "kind", "states"],
              [[w["centre"], w["kind"], ", ".join("%d %s" % (v, k) for k, v in sorted(w["states"].items()))] for w in without])
    g = out["graders"]["total"]
    print("\ngraders (fidelity and quality gate, the grading parts): %d session(s), %s"
          % (sessions, figure_text(g) if g["requests"] else "none"))
    table("graders by step", ["centre", "tokens", "usd", "requests"],
          [[x["centre"], tokens_of(x), fig_cell(x), x["requests"]] for x in out["graders"]["by_step"]])
    table("summary by part (the parts of every figure above)", ["part", "tokens", "usd", "requests"],
          [[k, tokens_of(v), fig_cell(v), v["requests"]] for k, v in out["by_part"].items()])
    print("gate cost (graders + main-session turns started by gate mail): %s" % (figure_text(out["gate_cost"])
          if out["gate_cost"]["requests"] else "none"))
    missing = sorted(k for k, v in requests.items() if v[1] is None)
    if missing:
        print("requests: not supplied for %s; the cuts below leave those runs out" % ", ".join(missing))
    table("main-session turns by the prompt that started them (--requests rows; a turn is all its work until the next prompt)",
          ["prompt", "prompts", "requests", "tokens", "usd"],
          [[k, cuts["prompts"].get(k, 0), v["requests"], tokens_of(v), fig_cell(v)]
           for k, v in sorted(cuts["by_wake"].items(), key=lambda kv: -tokens_of(kv[1]))])
    table("main-session tokens by step and the prompt that started the turn", ["step", "prompt", "tokens", "usd"],
          [[x["step"], x["wake"], tokens_of(x), fig_cell(x)] for x in sorted(cuts["by_step_and_wake"], key=lambda x: -tokens_of(x))],
          limit=12)
    table("in-step sub-agents by role (--requests rows)", ["role", "n", "requests", "tokens", "output", "peak ctx", "usd"],
          [[k, v["n"], v["requests"], tokens_of(v), v["out_tokens"], v["peak_ctx"], fig_cell(v)]
           for k, v in sorted(cuts["by_role"].items(), key=lambda kv: -tokens_of(kv[1]))])
    detail = cuts["subagents"]
    if detail:
        table("sub-agents", ["instance", "step", "role", "start", "end", "min", "calls", "tools", "output", "write", "peak", "usd"]
              + (["held file (estimate)"] if a.held_file else []),
              [[d["instance"], d["step"], d["role"], d["start"][11:19], d["end"][11:19], d["minutes"], d["calls"], d["tool_calls"],
                d["output_tokens"], "%d%%" % d["write_share_pct"], d["peak_ctx"], "$" + d["usd"] if d["usd"] else "-"]
               + (["%dKB: %d + %d tokens" % (d["held_file"]["bytes"] // 1000, d["held_file"]["cache_write_tokens_est"],
                                             d["held_file"]["cache_read_tokens_est"])] if a.held_file else []) for d in detail])
        print("files read by these sub-agents, largest first (KB): "
              + ", ".join("%s %d" % (k, v // 1000) for k, v in collections.Counter(cuts["files_read"]).most_common(6)))
        if a.held_file:
            w = sum(d["held_file"]["cache_write_tokens_est"] for d in detail)
            r = sum(d["held_file"]["cache_read_tokens_est"] for d in detail)
            later = sum(d["held_file"]["later_calls"] for d in detail)
            print("held cost of %s (estimate, bytes/4; compare it with token figures only): est. %d tokens cache-written once"
                  " + %d tokens cache-read over %d later call(s)" % (a.held_file, w, r, later))
    print("\nTOTAL $%s over %d priced centre(s); no rate: %d centre(s), %d tokens, not in the dollar total"
          % (out["total"]["usd"], len(priced), len(no_rate), nr_total))
    return None


# ---- time ---------------------------------------------------------------------------------

def classify(rec):
    """(category, description) of a transcript entry; the gap BEFORE it is charged to category."""
    c, kind = content_of(rec), rec.get("type")
    if kind == "assistant":
        b = c[0] if isinstance(c, list) and c and isinstance(c[0], dict) else {}
        if b.get("type") == "thinking":
            return "model: thinking", "(thinking; text not persisted)"
        if b.get("type") == "tool_use":
            inp = b.get("input") or {}
            return "model: tool_use", "%s %s" % (b.get("name"), inp.get("command") or inp.get("file_path") or inp.get("description") or "")
        return "model: %s" % b.get("type", "other"), text_of(c)
    if kind == "user":
        if is_tool_result(c):
            return "tool execution", "tool result"
        return "waiting for a prompt", text_of(c) or (c if isinstance(c, str) else "")
    if kind == "queue-operation":
        return "waiting for a prompt", "queued prompt (%s)" % rec.get("operation", "")
    sub = (rec.get("attachment") or {}).get("type", "") if kind == "attachment" else rec.get("subtype", "")
    if str(sub).startswith("hook"):
        return "hook execution", "%s %s" % (kind, sub)
    return "meta", "%s %s" % (kind, sub)


def attribute(paths, lo, hi, pairs):
    """Per transcript file, summed: parallel sub-agents never share a timeline, and the time
    between two session files belongs to neither."""
    sums, long_s, pauses = collections.Counter(), 0.0, []
    for path in paths:
        ev = sorted((t, *classify(r)) for r in read_jsonl(path) for t in [parse_ts(r.get("timestamp"))] if t and lo <= t <= hi)
        for prev, cur in zip(ev, ev[1:]):
            g = (cur[0] - prev[0]).total_seconds()
            sums[cur[1]] += g
            long_s += g if g >= LONG_GAP else 0
            if pairs and g >= PAUSE:
                pauses.append({"seconds": round(g), "before": "[%s] %s" % (prev[1], str(prev[2])[:100].replace("\n", " ")),
                               "after": "[%s] %s" % (cur[1], str(cur[2])[:100].replace("\n", " "))})
    return sums, long_s, pauses


def cmd_time(a):
    insts = resolve(a)
    rows, total, total_long, outside = [], collections.Counter(), 0.0, 0.0
    with_step = [x for x in insts if any(a.step.lower() in l.lower() for _, _, l in x["steps"])]
    for x in with_step:
        if not x["dirs"]:
            continue
        s, e = [(s, e) for s, e, l in x["steps"] if a.step.lower() in l.lower()][0]
        paths = [p for d in x["dirs"] for p in (subagent_files(d) if a.subagents else session_files(d, GRADER_PREFIXES)[0])]
        sums, long_s, pauses = attribute(paths, s, e, a.pairs)
        if not sums:
            continue
        total.update(sums)
        total_long += long_s
        if not a.subagents:
            outside += max(0.0, (e - s).total_seconds() - sum(sums.values()))
        rows.append({"instance": x["id"], "step_min": minutes((e - s).total_seconds()),
                     "minutes": {k: minutes(v) for k, v in sums.items()}, "pauses": pauses})
    dom = dominant(dict(total))
    lead = max(total, key=total.get) if total else None
    r = pearson([x["step_min"] for x in rows], [x["minutes"].get(lead, 0) for x in rows]) if lead else None
    out = {"coverage": {"profiled": len(rows), "instances_with_step": len(with_step)}, "agent_minutes": a.subagents,
           "minutes": {k: minutes(v) for k, v in total.items()}, "long_gap_min": minutes(total_long),
           "outside_transcripts_min": None if a.subagents else minutes(outside), "dominant": dom, "largest": lead,
           "r_step_vs_largest": None if r is None else round(r, 2), "instances": rows}
    if a.json:
        return out
    print("coverage: %d profiled of %d instances with this step%s" % (len(rows), len(with_step),
          "; sub-agent figures are agent-minutes (parallel sub-agents summed)" if a.subagents else ""))
    whole = sum(total.values())
    table("time by category (the gap before an entry is charged to the entry)", ["category", "minutes", "share"],
          [[k, minutes(v), pct(v, whole)] for k, v in total.most_common()])
    print("of which single gaps >= %ds: %.1f min" % (LONG_GAP, total_long / 60.0))
    if not a.subagents:
        print("step time outside these transcripts (before the first entry, after the last, between files): %.1f min" % (outside / 60.0))
    print("dominant category (>= 50%%): %s; largest: %s; r(step duration, its minutes) = %s over %d instance(s)" % (
        dom, lead, out["r_step_vs_largest"] if r is not None else "n/a (<3 instances)", len(rows)))
    for x in rows:
        top3 = sorted(x["minutes"].items(), key=lambda kv: -kv[1])[:3]
        print("  %s step %.1f min; %s" % (x["instance"], x["step_min"], ", ".join("%s %.1f" % kv for kv in top3)))
        for p in x["pauses"]:
            print("    pause %4ds after %s\n               -> %s" % (p["seconds"], p["before"], p["after"]))
    return None


# ---- gate ---------------------------------------------------------------------------------

QUOTED = re.compile(r"\"([^\"]{15,}?)\"|“([^”]{15,}?)”|‘([^’]{15,}?)’"
                    r"|'((?:[^']|(?<=[A-Za-z])'(?=[A-Za-z])){15,}?)'(?![A-Za-z])")
LABEL = re.compile(r"^[A-Z][A-Z ]{3,}:\s*")


def directive(reason):
    """The first sentence of the directive the grader quotes, without markdown, so one
    instruction clusters as one. An apostrophe inside a word is not a quote mark."""
    for m in QUOTED.finditer(reason):
        text = LABEL.sub("", " ".join(re.sub(r"[*`]", "", next(g for g in m.groups() if g)).split()))
        return re.split(r"(?<=[.!?])\s", text)[0].rstrip(".!? ")[:80]
    return " ".join(reason.split()[:10])


TRIPLE_QUOTED = re.compile(r"^description\s*=\s*(\"\"\"|''')\n?(.*?)\1", re.M | re.S)


def step_descriptions(path, use_tomllib=True):
    """(id, title, description) of each formula step: tomllib on Python 3.11+, else the formula
    layout itself (a triple-quoted description under each [[steps]])."""
    if use_tomllib:
        try:
            import tomllib
        except ImportError:
            tomllib = None
        if tomllib:
            with open(path, "rb") as fh:
                steps = tomllib.load(fh).get("steps", [])
            return [(st.get("id", ""), st.get("title", ""), st.get("description", "")) for st in steps]
    with open(path, encoding="utf-8") as fh:
        blocks = fh.read().split("[[steps]]")[1:]
    out = []
    for b in blocks:
        sid, title = (re.search(r'^%s\s*=\s*"([^"]*)"' % k, b, re.M) for k in ("id", "title"))
        desc = TRIPLE_QUOTED.search(b)
        out.append((sid.group(1) if sid else "", title.group(1) if title else "", desc.group(2) if desc else ""))
    return out


def phrase_offsets(path, phrases, use_tomllib=True):
    """For each phrase, every step whose description holds it: its byte offset, and whether the
    whole phrase sits inside the first 4096 bytes, the part of the step text the grader sees."""
    out = {}
    for p in phrases:
        out[p] = []
        for sid, title, desc in step_descriptions(path, use_tomllib):
            i = desc.find(p)
            if i >= 0:
                start = len(desc[:i].encode())
                out[p].append({"step": sid, "title": title, "description_bytes": len(desc.encode()), "offset": start,
                               "inside_window": start + len(p.encode()) <= 4096})
    return out


def grader_record(path):
    prompt, verdict = first_prompt(path), None
    for rec in read_jsonl(path):
        if rec.get("type") == "assistant":
            verdict = text_of(content_of(rec)) or verdict
    ok, reason = None, ""
    m = re.search(r"\{.*\}", verdict or "", re.S)
    if m:
        try:
            v = json.loads(m.group(0))
            ok, reason = v.get("ok"), v.get("reason", "")
        except ValueError:
            pass
    shown = prompt.split("\n", 1)[1] if "\n" in prompt else prompt
    shown = re.split(r"\nStep description[^\n]*\n", shown, maxsplit=1)[-1].split("\n---", 1)[0]
    title = re.search(r"Step title: (.*)", prompt)
    resp = prompt.split("Assistant response:", 1)[1].split("\n---", 1)[0].strip() if "Assistant response:" in prompt else ""
    evidence = prompt.split("Tool activity for THIS TURN ONLY", 1)[-1] if "Tool activity for THIS TURN ONLY" in prompt else ""
    tools = sorted(set(re.findall(r"\b(Agent|Read|Write|Edit|Bash|Grep|Glob|TaskStop)\(", evidence))
                   | set(re.findall(r"\b(af [a-z]+(?: [a-z-]+)?|git [a-z]+)", evidence)))
    return {"ts": fmt_ts(file_window(path)[0]), "step": title.group(1).strip() if title else "?",
            "truncated": "description truncated" in prompt, "ok": ok, "reason": reason, "shown": shown,
            "response": resp[:150].replace("\n", " "), "tools": tools or (["none"] if "No tool calls were made" in prompt else [])}


def cmd_gate(a):
    """Every grader session of the agent, or with --instances only those inside the runs' windows."""
    evals, wakes, replies = [], collections.Counter(), 0
    if a.instances:
        if not (a.report and a.steps_log):
            sys.exit("gate --instances needs --report and --steps-log")
        scopes = [(d, lo, hi) for x, lo, hi in windows(resolve(a)) for d in x["dirs"]]
    else:
        scopes = [(d, dt.datetime.min, dt.datetime.max) for d in project_dirs(transcript_roots(a.transcripts), a.agent)]
    for d, lo, hi in scopes:
        mains, graders = session_files(d)
        evals += [grader_record(f) for f in graders if lo <= (file_window(f)[0] or dt.datetime.min) < hi]
        for f in mains:
            for rec in read_jsonl(f):
                t = parse_ts(rec.get("timestamp"))
                if not t or not (lo <= t < hi):
                    continue
                c = content_of(rec)
                if rec.get("type") == "assistant":
                    replies += sum(1 for b in c or []
                                   if b.get("type") == "tool_use" and "af mail reply" in json.dumps(b.get("input") or {}))
                elif rec.get("type") == "user" and not is_tool_result(c):
                    m = re.search(r"NEW MAIL from ([\w.-]+)\s+Subject: ([^\\\n]*)", prompt_text(rec))
                    if m and m.group(1) == a.agent:
                        subject = m.group(2).strip()
                        wakes["echo of the agent's own reply" if subject.startswith("Re:") else
                              "gate mail" if subject.startswith(("STEP_FIDELITY", "FIDELITY_ESCALATION")) else "other self-sent mail"] += 1
    flagged = [e for e in evals if e["ok"] is False]
    by_step = collections.defaultdict(lambda: {"evaluations": 0, "flagged": 0, "truncated": 0})
    for e in evals:
        s = by_step[e["step"]]
        s["evaluations"] += 1
        s["flagged"] += e["ok"] is False
        s["truncated"] += e["truncated"]
    clusters = collections.defaultdict(list)
    for e in flagged:
        clusters[directive(e["reason"])].append(e)
    phrases = {p: {step: [sum(p in e["shown"] for e in evals if e["step"] == step), v["evaluations"]]
                   for step, v in by_step.items()} for p in a.phrase}
    window = phrase_offsets(a.formula, a.phrase) if a.formula else {}
    out = {"evaluations": len(evals), "flagged": len(flagged), "by_step": dict(by_step),
           "clusters": {k: len(v) for k, v in clusters.items()}, "formula_window": window,
           "self_sent_wakes": dict(wakes), "af_mail_reply_calls": replies, "phrase_visible": phrases}
    if a.json:
        return out
    for p, hits in window.items():
        where = "; ".join("%s at byte %d of %d (%s the grader's window)" % (
            h["step"], h["offset"], h["description_bytes"], "inside" if h["inside_window"] else "OUTSIDE") for h in hits)
        print("phrase %r in %s: %s" % (p, a.formula, where or "in no step"))
    if not evals:
        print("no grader sessions found for %s (gate off, or transcripts purged)" % a.agent)
        return None
    print("grader evaluations: %d, flagged %d (%s)" % (len(evals), len(flagged), pct(len(flagged), len(evals))))
    table("per step (truncated = the grader saw only the first 4096 bytes of the step text)",
          ["step", "evaluations", "flagged", "truncated"],
          [[k, v["evaluations"], v["flagged"], v["truncated"]] for k, v in sorted(by_step.items(), key=lambda kv: -kv[1]["flagged"])])
    print("\nflag clusters (the directive the grader says was skipped)")
    for k, v in sorted(clusters.items(), key=lambda kv: -len(kv[1])):
        print("  %3d  %s" % (len(v), k))
        for e in v[: a.examples]:
            print("       %s  response: %s\n       %s  tools: %s" % (e["ts"][:16], e["response"], " " * 16, ", ".join(e["tools"]) or "?"))
    for p, steps in phrases.items():
        print("phrase %r inside the text the grader saw: %s" % (p, "; ".join("%s %d/%d" % (k, v[0], v[1]) for k, v in steps.items())))
    print("main-session wakes by self-sent mail: gate mail=%d, echo of the agent's own reply=%d, other=%d; `af mail reply` calls=%d" % (
        wakes["gate mail"], wakes["echo of the agent's own reply"], wakes["other self-sent mail"], replies))
    return None


# ---- reconcile ----------------------------------------------------------------------------
# An independent restatement of rules 1-4 of the cost reducer's R1 (what one request is, its
# usage, what is not a request, its model), written from the rule's text and not from the Go code,
# so the two can only agree by both being right. The corpus README states the rule both apply.

RECONCILE_CLASSES = ("requests", "input", "output", "cache_read", "cache_write_5m", "cache_write_1h", "thinking")
RECONCILE_MAX_LINE = 4 << 20
RECONCILE_TS = re.compile(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)")
RECONCILE_MODEL_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9._:/-]*")


def reconcile_ts(s):
    """A timestamp keeping its zone, so stamps from different offsets order correctly."""
    m = RECONCILE_TS.fullmatch(s) if isinstance(s, str) else None
    if not m:
        return None
    zone = "+00:00" if m.group(3) == "Z" else m.group(3)
    frac = (m.group(2) or "0")[:6]
    try:
        return dt.datetime.strptime("%s.%s%s" % (m.group(1), frac, zone), "%Y-%m-%dT%H:%M:%S.%f%z")
    except ValueError:
        return None


def reconcile_records(path):
    """Every complete JSON line of a transcript. A last line without its newline is a record the
    host is still writing, and a line over the reader's bound is skipped, as the reducer does."""
    with open(path, "rb") as f:
        data = f.read()
    out = []
    for line in data.split(b"\n")[:-1]:
        if len(line) + 1 > RECONCILE_MAX_LINE:
            continue
        try:
            rec = json.loads(line)
        except ValueError:
            continue
        if isinstance(rec, dict) and isinstance(rec.get("message", {}), (dict, type(None))):
            out.append(rec)
    return out


def reconcile_num(v):
    return v if isinstance(v, int) and not isinstance(v, bool) else 0


def reconcile_usage(usage):
    if not isinstance(usage, dict):
        usage = {}
    split = usage.get("cache_creation") if isinstance(usage.get("cache_creation"), dict) else {}
    one_hour = reconcile_num(split.get("ephemeral_1h_input_tokens"))
    if split.get("ephemeral_5m_input_tokens") is not None:
        five_min = reconcile_num(split.get("ephemeral_5m_input_tokens"))
    else:
        five_min = max(reconcile_num(usage.get("cache_creation_input_tokens")) - one_hour, 0)
    details = usage.get("output_tokens_details") if isinstance(usage.get("output_tokens_details"), dict) else {}
    return {"input": reconcile_num(usage.get("input_tokens")), "output": reconcile_num(usage.get("output_tokens")),
            "cache_read": reconcile_num(usage.get("cache_read_input_tokens")), "cache_write_5m": five_min,
            "cache_write_1h": one_hour, "thinking": reconcile_num(details.get("thinking_tokens"))}


def reconcile_model(values):
    if len(values) != 1:
        return "unrecognised"
    v = values[0]
    if isinstance(v, str) and len(v) <= 64 and RECONCILE_MODEL_ID.fullmatch(v):
        return v
    return "unrecognised"


def reconcile_recount(corpus):
    files = {}
    for path in sorted(glob.glob(os.path.join(corpus, "**", "*.jsonl"), recursive=True)):
        files[os.path.relpath(path, corpus).replace(os.sep, "/")] = path
    trees = collections.defaultdict(list)
    for rel in files:
        parts = rel.split("/")
        if len(parts) <= 2:
            trees[(parts[0], parts[-1][:-len(".jsonl")])].append((rel, True))
        else:
            trees[(parts[0], parts[1])].append((rel, False))
    figures = {rel: {} for rel in files}
    for tree in trees.values():
        first, copies = {}, collections.defaultdict(list)
        for rel, main in tree:
            first[rel] = None
            for rec in reconcile_records(files[rel]):
                ts = reconcile_ts(rec.get("timestamp"))
                if first[rel] is None and ts is not None:
                    first[rel] = ts
                msg = rec.get("message") or {}
                if rec.get("type") != "assistant" or rec.get("isApiErrorMessage") is True:
                    continue
                if msg.get("model") == "<synthetic>" or not isinstance(msg.get("id"), str) or not msg.get("id"):
                    continue
                copies[msg["id"]].append((rel, main, msg))
        for records in copies.values():
            holders = sorted({(not main, first[rel] is None, first[rel] or dt.datetime.min.replace(tzinfo=dt.timezone.utc), rel)
                              for rel, main, _ in records})
            counted_in = holders[0][3]
            usage = dict.fromkeys(RECONCILE_CLASSES[1:], 0)
            models = []
            for _, _, msg in records:
                for k, v in reconcile_usage(msg.get("usage")).items():
                    usage[k] = max(usage[k], v)
                if msg.get("model") is not None and msg.get("model") not in models:
                    models.append(msg.get("model"))
            row = figures[counted_in].setdefault(reconcile_model(models), dict.fromkeys(RECONCILE_CLASSES, 0))
            row["requests"] += 1
            for k, v in usage.items():
                row[k] += v
    return figures


def reconcile_corpus(a):
    try:
        with open(a.reducer) as f:
            reducer = json.load(f)["files"]
        if not isinstance(reducer, dict) or not os.path.isdir(a.corpus):
            raise ValueError("--reducer needs a {\"files\": {...}} document and --corpus a directory")
        recount = reconcile_recount(a.corpus)
    except (OSError, ValueError, KeyError, TypeError) as e:
        print("reconcile: %s" % e, file=sys.stderr)
        sys.exit(2)
    diffs = []
    for rel in sorted(set(reducer) | set(recount)):
        if rel not in reducer or rel not in recount:
            diffs.append("%s file reducer=%s recount=%s" % (rel, "present" if rel in reducer else "absent",
                                                           "present" if rel in recount else "absent"))
            continue
        ours, theirs = recount[rel], reducer[rel] or {}
        for model in sorted(set(ours) | set(theirs)):
            for cls in RECONCILE_CLASSES:
                got = (theirs.get(model) or {}).get(cls, 0)
                want = (ours.get(model) or {}).get(cls, 0)
                if got != want:
                    diffs.append("%s %s/%s reducer=%s recount=%s" % (rel, model, cls, got, want))
    for d in diffs:
        print(d)
    print("reconcile: %d differences" % len(diffs))
    if diffs:
        sys.exit(1)



def cmd_reconcile(a):
    """Recount a corpus under rules 1-4 and print every difference from the reducer's figures; with
    --run, recount one run from its transcripts and print every difference from the command's."""
    run_flags = [f for f, v in (("--report-file", a.report_file), ("--requests-file", a.requests_file),
                                ("--transcripts", a.transcripts)) if v]
    if a.corpus is not None:
        if a.reducer is None or run_flags:
            print("reconcile: --corpus needs --reducer" if a.reducer is None else
                  "reconcile: --corpus takes no %s" % ", ".join(run_flags), file=sys.stderr)
            sys.exit(2)
        return reconcile_corpus(a)
    missing = [f for f, v in (("--report-file", a.report_file), ("--requests-file", a.requests_file),
                              ("--transcripts", a.transcripts)) if not v]
    if a.reducer is not None or missing:
        print("reconcile: --run needs --report-file, --requests-file and --transcripts, and no --reducer%s"
              % ("; missing " + ", ".join(missing) if missing else ""), file=sys.stderr)
        sys.exit(2)
    return reconcile_run(a)


# ---- reconcile --run ----------------------------------------------------------------------
# A recount of one run that shares nothing with the command but the transcripts and the step stamps:
# its own enumeration of the requests (rules 1-4 as above), its own scope and part for each, and its
# own sums, so a request the command misattributed or never found shows up as a difference. It does
# not check rate values: a wrong rate moves the report and the --requests rows alike.

RUN_FIDELITY_HEADER = "Current step:\nFormula: "
RUN_QUALITY_HEADER = "Assistant response: "
RUN_STEP_ID = "Step ID: "
RUN_REQUEST_CLASSES = ("in_tokens", "out_tokens", "think_tokens", "cache_read_tokens", "cache_write_tokens",
                       "cache_write_1h_tokens")
RUN_FIGURE_CLASSES = ("in_tokens", "out_tokens", "cache_read_tokens", "cache_write_tokens", "requests")
RUN_PART_CLASSES = RUN_FIGURE_CLASSES + ("cache_write_1h_tokens",)
RUN_USD_TOLERANCE = decimal.Decimal("0.01")
# The SessionStart hook primes before the launch prompt reaches the transcript, seconds later; a
# hook-written stamp further ahead of its session's first record was not written by that session.
RUN_HOOK_PRIME_LEAD = dt.timedelta(minutes=5)
AF_PRIME_CALL = re.compile(r"(?:^|[\s;&|(])(?:\S*/)?af\s+prime\b")
AF_DONE_CALL = re.compile(r"(?:^|[\s;&|(])(?:\S*/)?af\s+done\b")


def run_text(content):
    if isinstance(content, str):
        return content
    if isinstance(content, list):
        return "".join(b.get("text", "") for b in content if isinstance(b, dict) and b.get("type") == "text")
    return ""


def run_file(path):
    """What one transcript says about itself: its first and last instants, its first prompt and that
    record's entrypoint and cwd, its Bash calls with their lifetimes, and its request copies."""
    f = {"first": None, "last": None, "prompt": None, "entrypoint": None, "cwd": None, "calls": {}, "copies": []}
    for rec in reconcile_records(path):
        ts = reconcile_ts(rec.get("timestamp"))
        if ts is not None:
            f["first"] = ts if f["first"] is None else min(f["first"], ts)
            f["last"] = ts if f["last"] is None else max(f["last"], ts)
        msg = rec.get("message") or {}
        content = msg.get("content")
        if rec.get("type") == "user":
            if is_tool_result(content):
                for b in content:
                    call = f["calls"].get(b.get("tool_use_id")) if isinstance(b, dict) else None
                    if call is not None and call[2] is None:
                        call[2] = ts
            elif f["prompt"] is None:
                f.update(prompt=run_text(content), entrypoint=rec.get("entrypoint"), cwd=rec.get("cwd"))
            continue
        if rec.get("type") != "assistant":
            continue
        for b in content if isinstance(content, list) else []:
            if isinstance(b, dict) and b.get("type") == "tool_use" and b.get("name") == "Bash" and b.get("id") not in f["calls"]:
                f["calls"][b.get("id")] = [str((b.get("input") or {}).get("command") or ""), ts, None]
        if rec.get("isApiErrorMessage") is True or msg.get("model") == "<synthetic>":
            continue
        if isinstance(msg.get("id"), str) and msg.get("id"):
            f["copies"].append((msg["id"], msg, ts))
    return f


def run_requests(dirs):
    """(session, message id) -> one request: rule 1 counts it once per session tree, in the main
    transcript first, else the file whose first instant is earliest; each class at its largest copy;
    its instant the earliest record of any copy."""
    files, trees = {}, collections.defaultdict(list)
    for d in dirs:
        for path in sorted(glob.glob(os.path.join(d, "**", "*.jsonl"), recursive=True)):
            parts = os.path.relpath(path, d).replace(os.sep, "/").split("/")
            main = len(parts) == 1
            files[path] = run_file(path)
            files[path].update(main=main, sub="subagents" in parts[1:-1], name=parts[-1],
                               session=parts[0][:-len(".jsonl")] if main else parts[0])
            trees[(d, files[path]["session"])].append(path)
    requests = {}
    for (d, session), paths in trees.items():
        copies = collections.defaultdict(list)
        for p in paths:
            for mid, msg, ts in files[p]["copies"]:
                copies[mid].append((p, msg, ts))
        for mid, cs in copies.items():
            far = dt.datetime.max.replace(tzinfo=dt.timezone.utc)
            holder = sorted({(not files[p]["main"], files[p]["first"] is None, files[p]["first"] or far, p) for p, _, _ in cs})[0][3]
            usage, models = dict.fromkeys(RECONCILE_CLASSES[1:], 0), []
            for _, msg, _ in cs:
                for k, v in reconcile_usage(msg.get("usage")).items():
                    usage[k] = max(usage[k], v)
                if msg.get("model") is not None and msg.get("model") not in models:
                    models.append(msg.get("model"))
            times = [ts for _, _, ts in cs if ts is not None]
            requests[(session, mid)] = {
                "file": holder, "ts": min(times) if times else None, "model": reconcile_model(models),
                "in_tokens": usage["input"], "out_tokens": usage["output"], "think_tokens": usage["thinking"],
                "cache_read_tokens": usage["cache_read"], "cache_write_tokens": usage["cache_write_5m"] + usage["cache_write_1h"],
                "cache_write_1h_tokens": usage["cache_write_1h"]}
    return files, requests


def inside_dir(path, root):
    return bool(path and root) and (path == root or path.startswith(root.rstrip("/") + "/"))


def run_part(f, pane_cwds):
    """A request's part, from its file's own facts."""
    if f["sub"]:
        return "subagent"
    if (f["prompt"] or "").startswith((RUN_FIDELITY_HEADER, RUN_QUALITY_HEADER)):
        return "grading"
    if f["entrypoint"] in (None, "", "cli"):
        return "own"
    if any(inside_dir(f["cwd"], c) for c in pane_cwds):
        return "nested"
    return "unattributed"


def fidelity_step_id(prompt):
    lines = (prompt or "").split("\n", 3)
    if (prompt or "").startswith(RUN_FIDELITY_HEADER) and len(lines) > 2 and lines[2].startswith(RUN_STEP_ID):
        return lines[2][len(RUN_STEP_ID):]
    return None


def named_step(f, steps, t):
    """The step a fidelity grader's header names, if it is one of the run's."""
    sid = fidelity_step_id(f["prompt"])
    named = [s for s in steps if sid is not None and s["step_id"] == sid]
    return ([s for s in named if s["start"] <= t] or named)[-1] if named else None


def run_scope(t, f, steps):
    """(scope, step) of a request inside the recount window: a fidelity grader goes to the step its
    header names, everything else by its instant against the report's step stamps, half open. The
    window ends where the improvement session ends, so an instant after the last step is the
    improvement session's."""
    held = named_step(f, steps, t)
    if held:
        return "step", held["value"]
    for s in steps:
        if s["start"] <= t < s["end"]:
            return "step", s["value"]
    if t < steps[0]["start"]:
        return "before_first_step", "before_first_step"
    if t >= max(s["end"] for s in steps):
        return "improvement", "improvement"
    return "between_steps", "between_steps"


def run_sum(into, key, rec):
    acc = into.setdefault(key, dict.fromkeys(RUN_PART_CLASSES, 0))
    for k in RUN_PART_CLASSES:
        acc[k] += 1 if k == "requests" else (rec.get(k) or 0)


def run_usd(into, key, row):
    """The sum of the rows' usd, None as soon as one row has none (a null is not a zero)."""
    cur = into.get(key, decimal.Decimal(0))
    into[key] = None if cur is None or row.get("usd") is None else cur + decimal.Decimal(row["usd"])


def run_lifetimes(f, pattern, panes):
    """(emitted, returned) of every matching Bash call. A call with no tool_result never returned to
    its session, as when a boundary handoff respawns the pane inside af done: it stays open until
    the run's next pane session starts, or for good when there is none."""
    far = dt.datetime.max.replace(tzinfo=dt.timezone.utc)
    out = []
    for command, emitted, result in f["calls"].values():
        if emitted is None or not pattern.search(command):
            continue
        if result is None:
            result = min((g["first"] for g in panes if g["first"] > emitted), default=far)
        out.append((emitted, result))
    return out


def negated(fig):
    out = {k: -(fig.get(k) or 0) for k in RUN_PART_CLASSES}
    out["usd"] = None if fig.get("usd") is None else str(-decimal.Decimal(fig["usd"]))
    return out


def reconcile_run(a):
    try:
        with open(a.report_file) as fh:
            report = json.load(fh)
        req_files = dict(a.requests_file)
        if a.run not in req_files:
            raise ValueError("no --requests-file names %s" % a.run)
        with open(req_files[a.run]) as fh:
            req_doc = json.load(fh)
        if (report.get("filters") or {}).get("instance") != a.run:
            raise ValueError("--report-file must be af telemetry report --instance %s --json (its filters.instance is %r)"
                             % (a.run, (report.get("filters") or {}).get("instance")))
        if not isinstance(req_doc.get("requests"), list):
            raise ValueError("--requests-file %s holds no requests list" % req_files[a.run])
        rows = [r for r in report.get("rows") or [] if r.get("instance_id") == a.run]
        lines = [l for l in report.get("run_lines") or [] if l.get("instance_id") == a.run]
        stamps = lambda r, k: reconcile_ts(r.get(k)) if r.get(k) else None
        steps = sorted(({"value": step_value(r), "step_id": r.get("step_id"), "start": stamps(r, "start_ts"),
                         "end": stamps(r, "end_ts"), "row": r} for r in rows if r.get("kind") == "step" and r.get("start_ts")),
                       key=lambda s: s["start"])
        if not steps or any(s["start"] is None for s in steps):
            raise ValueError("the report holds no step of %s with a start_ts" % a.run)
        for d in a.transcripts:
            if not os.path.isdir(d):
                raise ValueError("--transcripts %s is not a directory" % d)
        files, recount = run_requests(a.transcripts)
    except (OSError, ValueError, KeyError, TypeError, AttributeError) as e:
        print("reconcile: %s" % e, file=sys.stderr)
        sys.exit(2)

    # The fold's spans after the last step: after_last_step is [last end, instance end) and
    # [improvement end, run end), the improvement session [instance end, improvement end). The last
    # step's af done writes the instance end in the same call, so the first span holds no request;
    # the run's end is in no payload, so the second span is not recounted, and the window is
    # [first start, improvement end), or [first start, last end) without an improvement session.
    last_end = max(s["end"] or s["start"] for s in steps)
    imp_ends = [reconcile_ts(r.get("end_ts")) for r in rows if r.get("kind") == "run_line"
                and r.get("step_label") == "improvement" and r.get("end_ts")]
    lo, hi = steps[0]["start"], max([last_end] + [e for e in imp_ends if e is not None])
    for s in steps:
        s["end"] = s["end"] or last_end
    pane_cwds = {f["cwd"] for f in files.values() if f["main"] and f["cwd"] and run_part(f, ()) == "own"}
    agent = next((r.get("agent") for r in rows if r.get("agent")), None)
    diffs = []

    # A grader is placed whole: by the step its fidelity header names, else by the instant of its
    # earliest request, so a grader whose requests straddle a step end stays with one scope.
    placed_at = {}
    for q in recount.values():
        f = files[q["file"]]
        if q["ts"] is not None and run_part(f, pane_cwds) == "grading":
            placed_at[q["file"]] = min(placed_at.get(q["file"], q["ts"]), q["ts"])
    ours = {}
    for key, q in recount.items():
        f = files[q["file"]]
        t = placed_at.get(q["file"], q["ts"])
        # A fidelity grader judges the step its header names even when the gate ran after the window.
        if t is None or not (lo <= t < hi or (t >= lo and named_step(f, steps, t))):
            continue
        q["part"] = run_part(f, pane_cwds)
        q["scope"], q["step"] = run_scope(t, f, steps)
        ours[key] = q
    theirs, outside = {}, 0
    for row in req_doc["requests"]:
        ts, key = reconcile_ts(row.get("ts")), (row.get("session_id"), row.get("message_id"))
        if ts is None or not (lo <= ts < hi or row.get("scope") == "step" or key in ours):
            outside += 1
            continue
        theirs[key] = row
    where = lambda x: "scope %s step %s part %s model %s" % (x.get("scope"), x.get("step"), x.get("part"),
                                                             x.get("model") or x.get("reported_model"))
    for key in sorted(set(ours) | set(theirs), key=lambda k: (str(k[0]), str(k[1]))):
        name = "request %s (session %s)" % (key[1], key[0])
        q, row = ours.get(key), theirs.get(key)
        if row is None:
            diffs.append("%s: recounted in %s, no --requests row" % (name, where(q)))
            continue
        if q is None:
            diffs.append("%s: --requests row in %s, not recounted from the transcripts" % (name, where(row)))
            continue
        for k, mine in (("scope", q["scope"]), ("step", q["step"]), ("part", q["part"]), ("reported_model", q["model"])):
            if row.get(k) != mine:
                diffs.append("%s %s: --requests=%s recount=%s" % (name, k, row.get(k), mine))
        for k in RUN_REQUEST_CLASSES:
            if (row.get(k) or 0) != q[k]:
                diffs.append("%s %s: --requests=%s recount=%s" % (name, k, row.get(k), q[k]))

    sums, usd = {}, {}
    for q in ours.values():
        line = q["scope"] != "step"
        run_sum(sums, ("run line" if line else "step", q["step"], None, None), q)
        run_sum(sums, ("run line" if line else "step", q["step"], q["part"], q["model"]), q)
        run_sum(sums, ("agent", agent, None, None), q)
        run_sum(sums, ("model", q["model"], None, None), q)
    for row in theirs.values():
        line = row.get("scope") != "step"
        for key in (("run line" if line else "step", row.get("step"), None, None),
                    ("run line" if line else "step", row.get("step"), row.get("part"), row.get("reported_model")),
                    ("agent", agent, None, None), ("model", row.get("reported_model"), None, None)):
            run_usd(usd, key, row)

    figures, not_compared = collections.OrderedDict(), []
    for s in steps:
        cost = s["row"].get("cost") or {}
        if not isinstance(cost.get("total"), dict):
            not_compared.append("%s (%s, no figure)" % (s["value"], cost.get("state")))
            continue
        figures.setdefault(("step", s["value"], None, None), []).append(cost["total"])
        for p in cost.get("parts") or []:
            figures.setdefault(("step", s["value"], p.get("part"), p.get("reported_model")), []).append(p)
    outside_scopes = {"before_first_step": "before the window", "after_last_step": "the run's end is in no payload"}
    if not imp_ends:
        outside_scopes["improvement"] = "no improvement row gives its end"
    unseen, unknown = [], False
    for l in lines:
        cost = l.get("cost") or {}
        total = cost.get("total") if isinstance(cost.get("total"), dict) else None
        if l.get("scope") in outside_scopes or total is None:
            not_compared.append("run line %s (%s)" % (l.get("scope"), outside_scopes.get(l.get("scope")) if total else cost.get("state")))
            if total is None:
                unknown = True
            else:
                unseen.append((total, cost.get("parts") or []))
            continue
        figures.setdefault(("run line", l.get("scope"), None, None), []).append(total)
        for p in cost.get("parts") or []:
            figures.setdefault(("run line", l.get("scope"), p.get("part"), p.get("reported_model")), []).append(p)
    if unknown or any("no figure" in n for n in not_compared):
        not_compared.append("agent and model totals (part of the run has no figure)")
    else:
        # The run lines this recount does not see are taken off the agent's and each model's figure,
        # so the rest of the run is still compared.
        bd = report.get("breakdowns") or {}
        for x in bd.get("by_agent") or []:
            if x.get("agent") == agent:
                figures.setdefault(("agent", agent, None, None), []).extend([x] + [negated(t) for t, _ in unseen])
        for x in bd.get("by_model") or []:
            m = x.get("reported_model")
            figures.setdefault(("model", m, None, None), []).extend(
                [x] + [negated(p) for _, ps in unseen for p in ps if p.get("reported_model") == m])

    heads, kinds = {k[:2] for k in figures}, {k[0] for k in figures}
    keys = set(figures) | {k for k in sums if k[:2] in heads or (k[0] == "model" and "model" in kinds)}
    for key in sorted(keys, key=lambda k: tuple(str(x) for x in k)):
        name = " ".join(str(x) for x in key if x is not None)
        report_sum = dict.fromkeys(RUN_PART_CLASSES, 0)
        for fig in figures.get(key, []):
            for k in RUN_PART_CLASSES:
                report_sum[k] += fig.get(k) or 0
        mine = sums.get(key, dict.fromkeys(RUN_PART_CLASSES, 0))
        for k in RUN_FIGURE_CLASSES + (("cache_write_1h_tokens",) if key[2] is not None else ()):
            if report_sum[k] != mine[k]:
                diffs.append("%s %s: report=%s recount=%s" % (name, k, report_sum[k], mine[k]))
        if key not in figures:
            continue
        want = [fig.get("usd") for fig in figures[key]]
        if key[0] in ("agent", "model") and any(v is None for v in want[1:]):
            not_compared.append("%s usd (a run line taken off it has no dollar figure)" % name)
            continue
        want = None if any(v is None for v in want) else sum((decimal.Decimal(v) for v in want), decimal.Decimal(0))
        got = usd.get(key, decimal.Decimal(0))
        if (want is None) != (got is None) or (want is not None and abs(want - got) > RUN_USD_TOLERANCE):
            diffs.append("%s usd: report=%s --requests sum=%s" % (name, usd_text(want), usd_text(got)))

    panes = [files[p] for p in sorted((p for p, f in files.items() if f["main"] and f["first"] and run_part(f, pane_cwds) == "own"),
                                      key=lambda p: files[p]["first"])]
    dones = [c for f in panes for c in run_lifetimes(f, AF_DONE_CALL, panes)]
    for s in steps:
        r = s["row"]
        if r.get("status") not in ("closed", "gate-waiting"):
            continue
        start, end = stamps(r, "start_ts"), stamps(r, "end_ts")
        # A session's own call: it started before the stamp, and the call was open across it.
        own = [f for f in panes if f["first"] <= start]
        if not any(e <= start <= res for f in own for e, res in run_lifetimes(f, AF_PRIME_CALL, panes)):
            # The SessionStart hook's af prime --hook is no tool call: its stamp must fall after the
            # previous session's last record and shortly before the first record of the session it opened.
            opened = [f for f in panes if f["first"] >= start]
            before = [f["last"] for f in panes if opened and f["first"] < opened[0]["first"]]
            if not opened or opened[0]["first"] - start > RUN_HOOK_PRIME_LEAD or (before and start <= max(before)):
                diffs.append("stamp %s start_ts %s: inside no af prime call of its session and not at the start of a session"
                             % (s["value"], r.get("start_ts")))
        if end is None or not any(e <= end <= res for e, res in dones):
            diffs.append("stamp %s end_ts %s: inside no af done call" % (s["value"], r.get("end_ts")))

    for d in diffs:
        print(d)
    print("not recounted: %d --requests row(s) outside the run window %s..%s; %s" % (
        outside, fmt_ts(lo.astimezone(dt.timezone.utc).replace(tzinfo=None)), fmt_ts(hi.astimezone(dt.timezone.utc).replace(tzinfo=None)),
        "; ".join(not_compared) or "every scope compared"))
    print("superseded commits: %s" % (report.get("coverage") or {}).get("superseded_commits", "unknown"))
    print("reconcile: %d differences" % len(diffs))
    if diffs:
        sys.exit(1)


# ---- command line -------------------------------------------------------------------------

def parser():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest="cmd", required=True)

    def add(name, fn, report=True, agent=False, transcripts=False):
        s = sub.add_parser(name, help=(fn.__doc__ or name).strip().split("\n")[0])
        s.set_defaults(fn=fn)
        if report:
            s.add_argument("--report", "--report-file", dest="report", required=True, help="af telemetry report --agent AGENT --json")
        if agent:
            s.add_argument("--agent", required=True)
            s.add_argument("--steps-log", required=True, help=".agentfactory/telemetry/steps/AGENT.jsonl")
        if transcripts:
            s.add_argument("--transcripts", action="append", help="transcript projects root (repeatable; default ~/.claude/projects)")
        s.add_argument("--instances", help="comma-separated instance ids to limit to")
        s.add_argument("--json", action="store_true")
        return s

    s = add("steps", cmd_steps)
    s.add_argument("--steps-log", help="group steps by formula step id, so a renamed step stays one row (latest title shown)")
    s = add("runs", cmd_runs)
    s.add_argument("--steps-log", required=True)
    s.add_argument("--step", action="append", default=[], help="step title fragment whose minutes to show (repeatable)")
    s.add_argument("--repo", help="git checkout holding the formula")
    s.add_argument("--formula", action="append", default=[], help="formula path inside --repo (repeatable: source and store copy)")
    s.add_argument("--values", help="per-run series, lines ISO_TIME<TAB>VALUE[<TAB>LABEL]; values outside every run are dropped")
    s = add("children", cmd_children)
    s.add_argument("--child", action="append", required=True, help="NAME=REPORT_JSON of a child agent (repeatable)")
    s = add("tokens", cmd_tokens, agent=True, transcripts=True)
    s.add_argument("--detail", action="store_true", help="one row per sub-agent, and the files they read")
    s.add_argument("--held-file", help="file name whose context cost in sub-agents to estimate, in tokens")
    s.add_argument("--requests-file", action="append", default=[], type=requests_spec, metavar="INSTANCE=PATH",
                   help="af telemetry report --json --instance INSTANCE --requests, saved (repeatable); given any, af is never run")
    s.add_argument("--af", help="the af that answers --requests (default: af on PATH, else ~/.local/bin/af)")
    s = add("time", cmd_time, agent=True, transcripts=True)
    s.add_argument("--step", required=True, help="step title fragment")
    s.add_argument("--subagents", action="store_true", help="attribute in-step sub-agents instead of the main session")
    s.add_argument("--pairs", action="store_true", help="the entries either side of every pause >= 55 s")
    s = add("gate", cmd_gate, report=False, transcripts=True)
    s.add_argument("--agent", required=True)
    s.add_argument("--report", "--report-file", dest="report", help="with --steps-log and --instances: only those runs' evaluations")
    s.add_argument("--steps-log")
    s.add_argument("--examples", type=int, default=2)
    s.add_argument("--phrase", action="append", default=[], help="text to look for in the step text each grader saw (repeatable)")
    s.add_argument("--formula", help="formula file (e.g. today's text, never run): where each --phrase sits against the 4096-byte window")
    sub.add_parser("selftest", help="check every command against a fixture factory").set_defaults(fn=lambda a: selftest())
    s = sub.add_parser("reconcile", help=cmd_reconcile.__doc__)
    s.set_defaults(fn=cmd_reconcile)
    mode = s.add_mutually_exclusive_group(required=True)
    mode.add_argument("--corpus", help="corpus directory: <class>/<session>.jsonl and <class>/<session>/**/*.jsonl")
    mode.add_argument("--run", metavar="INSTANCE", help="recount this run from its transcripts against the command's payloads")
    s.add_argument("--reducer", help="with --corpus: the reducer's figures: {\"files\": {FILE: {MODEL: {CLASS: N}}}}")
    s.add_argument("--report-file", help="with --run: af telemetry report --json --instance INSTANCE, saved")
    s.add_argument("--requests-file", action="append", default=[], type=requests_spec, metavar="INSTANCE=PATH",
                   help="with --run: af telemetry report --json --instance INSTANCE --requests, saved")
    s.add_argument("--transcripts", action="append", default=[],
                   help="with --run: the agent's transcript project directory, each session's subagents/ included (repeatable)")
    return p


def main(argv=None):
    a = parser().parse_args(argv)
    out = a.fn(a)
    if out is not None:
        json.dump(out, sys.stdout, indent=1, default=sorted)
        print()


# ---- selftest -----------------------------------------------------------------------------

def selftest():
    root = tempfile.mkdtemp(prefix="perfeval-selftest-")
    try:
        checks(*fixture(root))
    finally:
        shutil.rmtree(root, ignore_errors=True)
    print("selftest: all checks passed (Python %s)" % sys.version.split()[0])


def fixture(root):
    def usage(i, cr, cc, o):
        return {"input_tokens": i, "cache_read_input_tokens": cr, "cache_creation_input_tokens": cc, "output_tokens": o}

    def asst(ts, mid, block, u):
        return {"type": "assistant", "timestamp": ts, "message": {"id": mid, "content": [block], "usage": u}}

    def user(ts, content):
        return {"type": "user", "timestamp": ts, "message": {"content": content}}

    def result(ts, tid, content="ok"):
        return user(ts, [{"type": "tool_result", "tool_use_id": tid, "content": content}])

    def write(path, recs):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as fh:
            fh.writelines(json.dumps(r) + "\n" for r in recs)

    def write_json(path, obj):
        with open(path, "w") as fh:
            json.dump(obj, fh)

    def t(hms):
        return "2026-01-01T%s.000Z" % hms

    def row(agent, step, status, ms, started, iid):
        return {"agent": agent, "step": "Step: " + step if step != "improvement" else step, "status": status,
                "duration_ms": ms, "started": started, "instance_id": iid}

    sha = lambda text: hashlib.sha256(text.encode()).hexdigest()
    write_json(os.path.join(root, "report.json"), {"rows": [
        row("demo", "Setup", "closed", 60000, "2026-01-01T00:00:00Z", "af-0001"),
        row("demo", "Phase 2: Analysis", "closed", 600000, "2026-01-01T00:01:00Z", "af-0001"),
        row("demo", "Verify", "gate-waiting", 120000, "2026-01-01T00:11:00Z", "af-0001"),
        row("demo", "improvement", "closed", 30000, "", "af-0001"),
        row("demo", "Phase 2: Analysis", "closed", 1200000, "2026-01-01T01:01:00Z", "af-0002"),
        row("demo", "Setup", "INTERRUPTED", 6000000000, "2026-01-01T02:00:00Z", "af-0003")]})
    write_json(os.path.join(root, "kid.json"), {"rows": [
        row("kid", "Work", "closed", 500000, "2026-01-01T00:01:30Z", "af-0100"),
        row("kid", "Work", "closed", 1200000, "2026-01-01T00:59:00Z", "af-0101"),
        row("kid", "Work", "closed", 600000, "2026-01-01T00:00:20Z", "af-0102")]})
    write(os.path.join(root, "steps.jsonl"), [
        {"event": "instance_start", "instance_id": "af-0001", "worktree_id": "wt-aaaaaa", "model": "model-a",
         "formula_digest": sha("# v0\n")},
        {"event": "instance_start", "instance_id": "af-0002", "worktree_id": "wt-bbbbbb", "model": "model-b",
         "formula_digest": sha("# v0\n# v1\n# local edit\n")},
        {"event": "step_end", "instance_id": "af-0001", "host_version": "1.0.0", "subagent_launches": 1, "gate_flags": 1},
        {"event": "step_end", "instance_id": "af-0001", "host_version": "1.0.1", "gate_flags": 0},
        {"event": "instance_start", "instance_id": "af-0003", "worktree_id": "wt-dddddd"},
        {"event": "step_end", "instance_id": "af-0001", "step_title": "Step: Old title", "step_label": "step-x"},
        {"event": "step_end", "instance_id": "af-0002", "step_title": "Step: New title", "step_label": "step-x"}])
    write_json(os.path.join(root, "renamed.json"), {"rows": [
        row("demo", "Old title", "closed", 120000, "2026-01-01T00:00:00Z", "af-0001"),
        row("demo", "New title", "closed", 240000, "2026-01-01T01:00:00Z", "af-0002")]})
    with open(os.path.join(root, "values.tsv"), "w") as fh:
        fh.write("2026-01-01T00:05:00Z\t100\n2026-01-01T01:05:00Z\t1000\n2026-01-01T05:00:00Z\t999\n")
    projects = os.path.join(root, "projects")
    proj = os.path.join(projects, "-f--agentfactory-worktrees-wt-aaaaaa--agentfactory-agents-demo")
    write(os.path.join(proj, "s1.jsonl"), [
        user("2025-12-31T23:59:30.000Z", "session start"),
        asst("2025-12-31T23:59:40.000Z", "m0", {"type": "text", "text": "primed"}, usage(100, 0, 0, 0)),
        user(t("00:00:05"), "start the formula"),
        asst(t("00:00:20"), "m1", {"type": "thinking", "thinking": ""}, usage(10, 1000, 100, 50)),
        asst(t("00:00:25"), "m1", {"type": "tool_use", "id": "u1", "name": "Bash", "input": {"command": "ls"}}, usage(10, 1000, 100, 80)),
        result(t("00:00:30"), "u1"),
        asst(t("00:02:00"), "m2", {"type": "text", "text": "launched"}, usage(5, 2000, 0, 20)),
        {"type": "attachment", "timestamp": t("00:02:05"), "attachment": {"type": "hook_success"}},
        {"type": "queue-operation", "timestamp": t("00:04:50"), "operation": "enqueue"},
        user(t("00:05:00"), "NEW MAIL from demo  Subject: STEP_FIDELITY"),
        asst(t("00:05:10"), "m3", {"type": "tool_use", "id": "u3", "name": "Bash", "input": {"command": "af mail reply x -m evidence"}},
             usage(1, 3000, 0, 30)),
        result(t("00:05:20"), "u3"),
        asst(t("00:05:30"), "m4", {"type": "text", "text": "waiting"}, usage(1, 3000, 0, 10)),
        user(t("00:05:40"), "NEW MAIL from demo  Subject: Re: STEP_FIDELITY"),
        user(t("00:12:00"), "your job is to `af prime`, execute, `af done`, are you doing your job?"),
        asst(t("00:12:10"), "m5", {"type": "text", "text": "verifying"}, usage(1, 4000, 0, 10)),
        user(t("00:14:00"), "Use /improve-agent to improve this agent"),
        asst(t("00:14:10"), "m6", {"type": "text", "text": "improving"}, usage(1, 5000, 0, 100))])
    grader = ("Current step:\nFormula: demo\nStep title: Phase 2: Analysis\n\nStep description (the contract):\n"
              "Spawn ALL THREE. Waiting is in-contract.\n[step description truncated: showing 4096 of 9000 bytes]\n\n---\n\n"
              "Assistant response: Waiting for the analyst.\n\n---\n\nNo tool calls were made in this turn.")
    verdict = lambda ok, reason: {"type": "text", "text": json.dumps({"ok": ok, "reason": reason})}
    write(os.path.join(proj, "g1.jsonl"), [user(t("00:05:01"), grader), asst(t("00:05:03"), "gm1", verdict(
        False, "Principle 3: the step says 'Spawn ALL THREE sub-agents in a SINGLE message' and this turn made no Agent call."),
        usage(2000, 0, 0, 40))])
    verify_grader = grader.replace("Phase 2: Analysis", "Verify").replace(" Waiting is in-contract.", "")
    write(os.path.join(proj, "g2.jsonl"), [user(t("00:12:05"), verify_grader),
                                           asst(t("00:12:07"), "gm2", verdict(True, ""), usage(1000, 0, 0, 10))])
    write(os.path.join(proj, "g7.jsonl"), [user("2025-12-31T20:00:00.000Z", grader),
                                           asst("2025-12-31T20:00:02.000Z", "gm7", verdict(True, ""), usage(500, 0, 0, 10))])
    write(os.path.join(proj, "s0.jsonl"), [user("2025-12-31T20:01:00.000Z", "earlier session"),
                                           user("2025-12-31T20:02:00.000Z", "NEW MAIL from demo  Subject: STEP_FIDELITY")])
    other = os.path.join(projects, "-f--agentfactory-worktrees-wt-cccccc--agentfactory-agents-demo")
    write(os.path.join(other, "g3.jsonl"), [user(t("03:00:00"), grader), asst(t("03:00:02"), "gm3", verdict(
        False, "The step's critical instruction states: "
               "'CRITICAL INSTRUCTION: Spawn ALL THREE sub-agents in a **SINGLE** message. Use Claude Code' "
               "and no Agent call was made."), usage(500, 0, 0, 10))])
    write(os.path.join(other, "g4.jsonl"), [user(t("03:10:00"), grader), asst(t("03:10:02"), "gm4", verdict(
        False, "The step says 'Use Claude Code's Agent tool three times in the SAME response'; none was used."), usage(500, 0, 0, 10))])
    write(os.path.join(other, "g5.jsonl"), [user(t("03:20:00"), grader), asst(t("03:20:02"), "gm5", verdict(
        False, "Step says 'Run this command: `af done --phase-complete`' and it was not run."), usage(500, 0, 0, 10))])
    write(os.path.join(other, "g6.jsonl"), [user(t("03:30:00"), grader), asst(t("03:30:02"), "gm6", verdict(
        False, "Step says 'Run this command: `af mail check`' and it was not run."), usage(500, 0, 0, 10))])
    sub1 = os.path.join(proj, "s1", "subagents", "agent-a1")
    write(sub1 + ".jsonl", [
        user(t("00:01:10"), "You are the lens analyst"),
        asst(t("00:01:30"), "s1", {"type": "tool_use", "id": "r1", "name": "Read", "input": {"file_path": "/x/snapshot.md"}},
             usage(10, 0, 2000, 100)),
        result(t("00:01:31"), "r1", "X" * 4000),
        asst(t("00:05:00"), "s2", {"type": "tool_use", "id": "w1", "name": "Write",
                                   "input": {"file_path": "/x/out.md", "content": "Y" * 2000}},
             usage(5, 3000, 500, 1000)),
        result(t("00:05:01"), "w1"),
        asst(t("00:06:00"), "s3", {"type": "text", "text": "done"}, usage(1, 3500, 0, 50))])
    write_json(sub1 + ".meta.json", {"description": "Lens Analyst"})
    sub2 = os.path.join(proj, "s1", "subagents", "agent-a2")
    write(sub2 + ".jsonl", [
        user(t("00:01:20"), "You are the gap analyst"),
        asst(t("00:02:00"), "q1", {"type": "tool_use", "id": "r2", "name": "Read", "input": {"file_path": "/p/s1/tool-results/abc123.txt"}},
             usage(0, 0, 0, 0)),
        result(t("00:02:01"), "r2", "Z" * 1000),
        asst(t("00:04:00"), "q2", {"type": "text", "text": "done"}, usage(0, 0, 0, 0))])
    write_json(sub2 + ".meta.json", {"description": "Gap Analyst"})
    repo = os.path.join(root, "repo")
    os.makedirs(repo)
    def run_git(*args, **env):
        subprocess.run(["git", "-C", repo] + list(args), check=True, capture_output=True, env=dict(os.environ, **env))
    run_git("init", "-q")
    for i, when in enumerate(["2025-12-31T07:00:00-05:00", "2025-12-31T19:30:00-05:00", "2026-01-01T02:00:00+00:00"]):
        with open(os.path.join(repo, "demo.formula.toml"), "a") as fh:
            fh.write("# v%d\n" % i)
        run_git("add", "demo.formula.toml")
        run_git("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "change %d" % i,
                GIT_AUTHOR_DATE=when, GIT_COMMITTER_DATE=when)
    backup = os.path.join(root, "backup", os.path.basename(proj))
    os.makedirs(backup)
    with open(os.path.join(proj, "s1.jsonl")) as src, open(os.path.join(backup, "s1.jsonl"), "w") as dst:
        dst.writelines(src.readlines()[:5])
    write(os.path.join(backup, "purged.jsonl"), [user(t("00:00:35"), "start"),
                                                  asst(t("00:00:50"), "p1", {"type": "text", "text": "x"}, usage(7, 0, 0, 0))])
    pf_fixture(root, projects)
    return root, projects, proj


# The cost fixture: agent pf's run af-0201 as the command would report it, hand-built from the
# request table below, with the transcripts the table was read from. Its graders carry the hooks'
# own headers (Step ID included), every transcript record carries entrypoint, cwd and sessionId,
# and run af-0202 holds one step row in each cost state.
PF_AGENT_DIR = "/f/.agentfactory/worktrees/wt-eeeeee/.agentfactory/agents/pf"
PF_PROJECT = "-f--agentfactory-worktrees-wt-eeeeee--agentfactory-agents-pf"
PF_RATES = {"model-p": ("0.000003", "0.000015", "0.0000003", "0.00000375", "0.000006"),
            "model-h": ("0.000001", "0.000005", "0.0000001", "0.00000125", "0.000002")}
# message id, transcript, session, sub-agent id, scope, step, part, model, ts, in, out, cache read,
# 5-minute cache write, 1-hour cache write
PF_REQUESTS = [
    ("pm1", "p1.jsonl", "p1", "", "step", "pfx/setup", "own", "model-p", "10:00:58", 1000, 100, 5000, 200, 0),
    ("sa1", "agent-a1.jsonl", "p1", "agent-a1", "step", "pfx/setup", "subagent", "model-p", "10:01:40", 400, 40, 0, 0, 0),
    ("sa2", "agent-a1.jsonl", "p1", "agent-a1", "step", "pfx/setup", "subagent", "model-p", "10:03:00", 1500, 10, 0, 0, 0),
    ("pdone1", "p1.jsonl", "p1", "", "step", "pfx/setup", "own", "model-p", "10:09:50", 10, 5, 0, 0, 0),
    ("gf1", "g1.jsonl", "g1", "", "step", "pfx/setup", "grading", "model-h", "10:10:11", 500, 50, 0, 0, 0),
    ("pbetween", "p1.jsonl", "p1", "", "between_steps", "between_steps", "own", "model-p", "10:10:30", 50, 5, 0, 0, 0),
    ("pprime2", "p1.jsonl", "p1", "", "between_steps", "between_steps", "own", "model-p", "10:10:55", 10, 5, 0, 0, 0),
    ("pnorate", "p1.jsonl", "p1", "", "step", "pfx/build", "own", "no-rate-x", "10:12:00", 300, 30, 0, 0, 0),
    ("nn1", "n1.jsonl", "n1", "", "step", "pfx/build", "nested", "model-p", "10:13:30", 70, 7, 0, 0, 0),
    ("pm2", "p1.jsonl", "p1", "", "step", "pfx/build", "own", "model-p", "10:14:00", 800, 80, 2000, 0, 0),
    ("gq1", "q1.jsonl", "q1", "", "step", "pfx/build", "grading", "model-h", "10:15:30", 400, 40, 0, 0, 0),
    ("pdone2", "p1.jsonl", "p1", "", "step", "pfx/build", "own", "model-p", "10:19:50", 10, 5, 0, 0, 0),
    ("pm3", "p1.jsonl", "p1", "", "step", "pfx/verify", "own", "model-p", "10:22:00", 100, 10, 0, 0, 100),
    ("pimp", "p1.jsonl", "p1", "", "improvement", "improvement", "own", "no-rate-x", "10:27:00", 200, 20, 0, 0, 0)]
PF_STEPS = [("st-setup", "setup", "Setup", "closed", "10:00:10", "10:10:00"),
            ("st-build", "build", "Build", "closed", "10:11:00", "10:20:00"),
            ("st-verify", "verify", "Verify", "ended", "10:21:00", "10:25:00")]


def pf_t(hms):
    return "2026-01-01T%s.000Z" % hms


def pf_request_rows(table):
    rows = []
    for mid, tx, session, sub, scope, step, part, model, hms, i, o, cr, w5, w1 in table:
        rates = PF_RATES.get(model)
        by_class = dict(zip(USD_CLASSES, (decimal.Decimal(r) * n for r, n in zip(rates, (i, o, cr, w5, w1))))) if rates else None
        rows.append({"message_id": mid, "transcript": tx, "session_id": session, "subagent_id": sub, "scope": scope, "step": step,
                     "part": part, "reported_model": model, "ts": pf_t(hms), "in_tokens": i, "out_tokens": o, "think_tokens": None,
                     "cache_read_tokens": cr, "cache_write_tokens": w5 + w1, "cache_write_1h_tokens": w1, "active_ms": 0,
                     "usd": usd_text(sum(by_class.values())) if rates else None, "rate_state": "priced" if rates else "no_rate",
                     "_by_class": by_class})
    return rows


def pf_cost(rows, state="exact", reason=None):
    """The fold the command applies to one scope, restated for the fixture's hand-built payload."""
    def fold(rs, part=None):
        priced = all(r["rate_state"] == "priced" for r in rs)
        rates = {r["rate_state"] for r in rs}
        fig = {k: sum(r[k] for r in rs) for k in TOKEN_KEYS}
        fig.update(think_tokens=None, requests=len(rs), rate_state="priced" if priced else "no_rate" if rates == {"no_rate"} else "partial",
                   usd=usd_text(sum((decimal.Decimal(r["usd"]) for r in rs), decimal.Decimal(0))) if priced else None)
        if part is None:
            fig.update(after_as_of=False, via_gateway=False, usd_by_class={
                c: usd_text(sum((r["_by_class"][c] for r in rs), decimal.Decimal(0))) if priced else None for c in USD_CLASSES})
        else:
            fig.update(part=part[0], reported_model=part[1], cache_write_1h_tokens=sum(r["cache_write_1h_tokens"] for r in rs),
                       transcripts=len({r["transcript"] for r in rs}), active_ms=0, via_gateway=False)
        return fig
    groups = collections.OrderedDict()
    for r in rows:
        groups.setdefault((r["part"], r["reported_model"]), []).append(r)
    return {"state": state, "reason": reason, "settled_at": pf_t("10:40:00"), "total": fold(rows),
            "parts": [fold(rs, k) for k, rs in groups.items()]}


def pf_payload(table, instance="af-0201", steps=PF_STEPS, superseded=1):
    """The --instance af-0201 --requests payload of the table's requests."""
    rows = pf_request_rows(table)
    report_rows = []
    for sid, label, title, status, start, end in steps:
        mine = [r for r in rows if r["scope"] == "step" and r["step"] == "pfx/" + label]
        ms = int((parse_ts(pf_t(end)) - parse_ts(pf_t(start))).total_seconds() * 1000)
        report_rows.append({"agent": "pf", "step": title, "status": status, "duration_ms": ms, "started": "2026-01-01T%sZ" % start,
                            "instance_id": instance, "kind": "step", "step_id": sid, "step_label": label, "step_title": title,
                            "formula": "pfx", "start_ts": pf_t(start), "end_ts": pf_t(end), "cost": pf_cost(mine)})
    report_rows.append({"agent": "pf", "step": "improvement", "status": "closed", "duration_ms": 0, "started": "",
                        "instance_id": instance, "kind": "run_line", "step_id": None, "step_label": "improvement",
                        "step_title": "improvement", "formula": "pfx", "start_ts": None, "end_ts": pf_t("10:30:00"),
                        "cost": pf_cost([r for r in rows if r["scope"] == "improvement"])})
    lines = [{"agent": "pf", "instance_id": instance, "scope": scope, "cost": pf_cost([r for r in rows if r["scope"] == scope])}
             for scope in ("before_first_step", "between_steps", "after_last_step", "improvement")]
    by_model = []
    for m in sorted({r["reported_model"] for r in rows}):
        fig = pf_cost([r for r in rows if r["reported_model"] == m])["total"]
        by_model.append(dict(reported_model=m, **{k: fig[k] for k in RUN_FIGURE_CLASSES + ("usd", "rate_state")}))
    agent = pf_cost(rows)["total"]
    for r in rows:
        del r["_by_class"]
    return {"v": 1, "state": "ok", "filters": {"agent": "", "instance": instance}, "rows": report_rows, "run_lines": lines,
            "breakdowns": {"by_agent": [dict(agent="pf", **{k: agent[k] for k in RUN_FIGURE_CLASSES + ("usd", "rate_state")})],
                           "by_model": by_model},
            "coverage": {"superseded_commits": superseded}, "requests": rows}


def pf_state_rows():
    """Run af-0202: one step row per cost state, the figure-less ones carrying no figure to print."""
    out = []
    for n, (state, reason, status, tokens, total) in enumerate([
            ("exact", None, "closed", 100, True), ("settling", None, "closed", 200, True),
            ("partial", "transcript_not_found", "closed", 300, True), ("unverified", "unverified_shape", "closed", 400, True),
            ("open", None, "open", 500, True), ("before_upgrade", None, "closed", 0, False),
            ("unmeasured", "transcript_expired", "closed", 0, False)]):
        rows = pf_request_rows([("r%d" % n, "p2.jsonl", "p2", "", "step", "pfx/review", "own", "model-p", "12:00:00", tokens, 0, 0, 0, 0)])
        cost = pf_cost(rows, state, reason)
        if not total:
            cost.update(total=None, parts=[], settled_at=None)
        start = "12:%02d:00" % (8 * n)
        out.append({"agent": "pf", "step": "Review", "status": status, "duration_ms": 300000, "started": "2026-01-01T%sZ" % start,
                    "instance_id": "af-0202", "kind": "step", "step_id": "st-review", "step_label": "review", "step_title": "Review",
                    "formula": "pfx", "start_ts": pf_t(start), "end_ts": pf_t("12:%02d:00" % (8 * n + 5)), "cost": cost})
    return out


def pf_fixture(root, projects):
    def rec(typ, hms, session, entry, content=None, msg=None, **extra):
        r = {"type": typ, "timestamp": pf_t(hms), "sessionId": session, "entrypoint": entry, "cwd": PF_AGENT_DIR}
        r["message"] = msg if msg is not None else {"role": "user", "content": content}
        r.update(extra)
        return r

    def asst(hms, session, mid, model, u, block=None, entry="cli", **extra):
        i, o, cr, w5, w1 = u
        usage = {"input_tokens": i, "output_tokens": o, "cache_read_input_tokens": cr, "cache_creation_input_tokens": w5 + w1,
                 "cache_creation": {"ephemeral_5m_input_tokens": w5, "ephemeral_1h_input_tokens": w1}}
        return rec("assistant", hms, session, entry, msg={"id": mid, "role": "assistant", "model": model, "usage": usage,
                                                         "content": [block or {"type": "text", "text": ""}]}, **extra)

    def bash(hms, mid, tid, command):
        return asst(hms, "p1", mid, "model-p", (10, 5, 0, 0, 0), {"type": "tool_use", "id": tid, "name": "Bash", "input": {"command": command}})

    def result(hms, session, tid, content="", entry="cli"):
        return rec("user", hms, session, entry, [{"type": "tool_result", "tool_use_id": tid, "content": content}])

    def write(path, recs):
        os.makedirs(os.path.dirname(path), exist_ok=True)
        with open(path, "w") as fh:
            fh.writelines(json.dumps(r) + "\n" for r in recs)

    proj = os.path.join(projects, PF_PROJECT)
    write(os.path.join(proj, "p1.jsonl"), [
        rec("user", "10:00:11", "p1", "cli", "start the formula"),
        asst("10:00:58", "p1", "pm1", "model-p", (1000, 50, 5000, 200, 0), {"type": "thinking", "thinking": ""}),
        asst("10:01:00", "p1", "pm1", "model-p", (1000, 100, 5000, 200, 0)),
        bash("10:09:50", "pdone1", "tu-d1", "af done"),
        result("10:10:05", "p1", "tu-d1"),
        rec("user", "10:10:20", "p1", "cli", "NEW MAIL from pf  Subject: STEP_FIDELITY"),
        asst("10:10:30", "p1", "pbetween", "model-p", (50, 5, 0, 0, 0)),
        bash("10:10:55", "pprime2", "tu-p2", "cd /f && af prime"),
        result("10:11:02", "p1", "tu-p2"),
        asst("10:12:00", "p1", "pnorate", "no-rate-x", (300, 30, 0, 0, 0)),
        asst("10:13:50", "p1", "perr", "model-p", (900, 0, 0, 0, 0), isApiErrorMessage=True),
        asst("10:14:00", "p1", "pm2", "model-p", (800, 80, 2000, 0, 0)),
        asst("10:14:10", "p1", "psyn", "<synthetic>", (0, 0, 0, 0, 0)),
        bash("10:19:50", "pdone2", "tu-d2", "af done"),
        result("10:20:05", "p1", "tu-d2"),
        rec("user", "10:21:30", "p1", "cli", "your job is to `af prime`, execute, `af done`, are you doing your job?"),
        asst("10:22:00", "p1", "pm3", "model-p", (100, 10, 0, 0, 100)),
        rec("user", "10:26:00", "p1", "cli", "Use /improve-agent to improve this agent"),
        asst("10:27:00", "p1", "pimp", "no-rate-x", (200, 20, 0, 0, 0))])
    sub = os.path.join(proj, "p1", "subagents", "agent-a1")
    side = {"isSidechain": True, "agentId": "a1"}
    write(sub + ".jsonl", [
        rec("user", "10:01:30", "p1", "cli", "You are the lens analyst", **side),
        asst("10:01:40", "p1", "sa1", "model-p", (400, 20, 0, 0, 0),
             {"type": "tool_use", "id": "r1", "name": "Read", "input": {"file_path": "/x/snapshot.md"}}, **side),
        dict(result("10:01:41", "p1", "r1", "X" * 4000), **side),
        asst("10:02:00", "p1", "sa1", "model-p", (400, 40, 0, 0, 0), **side),
        asst("10:03:00", "p1", "sa2", "model-p", (1500, 10, 0, 0, 0), **side)])
    with open(sub + ".meta.json", "w") as fh:
        json.dump({"description": "Lens Analyst"}, fh)
    fidelity = ("Current step:\nFormula: pfx\nStep ID: st-setup\nStep title: Setup\nIs gate step: false\n\n"
                "Step description (the contract the agent must follow this turn):\nSet up.\n\n---\n\n"
                "Assistant response: set up\n\n---\n\nNo tool calls were made in this turn.")
    write(os.path.join(proj, "g1.jsonl"), [rec("user", "10:10:10", "g1", "sdk-cli", fidelity),
                                           asst("10:10:11", "g1", "gf1", "model-h", (500, 50, 0, 0, 0), entry="sdk-cli")])
    write(os.path.join(proj, "q1.jsonl"), [
        rec("user", "10:15:00", "q1", "sdk-cli", "Assistant response: building\n\n---\n\nNo tool calls were made in this turn."),
        asst("10:15:30", "q1", "gq1", "model-h", (400, 40, 0, 0, 0), entry="sdk-cli")])
    write(os.path.join(proj, "n1.jsonl"), [rec("user", "10:13:00", "n1", "sdk-cli", "run the linter"),
                                           asst("10:13:30", "n1", "nn1", "model-p", (70, 7, 0, 0, 0), entry="sdk-cli")])
    write(os.path.join(root, "steps-pf.jsonl"), [
        {"event": "instance_start", "instance_id": "af-0201", "worktree_id": "wt-eeeeee", "model": "model-p"},
        {"event": "instance_start", "instance_id": "af-0202", "worktree_id": "wt-eeeeee", "model": "model-p"}])
    run = pf_payload(PF_REQUESTS)
    with open(os.path.join(root, "pf-run.json"), "w") as fh:
        json.dump(run, fh)
    report = dict(run, filters={"agent": "pf", "instance": ""}, rows=run["rows"] + pf_state_rows(), requests=[])
    with open(os.path.join(root, "pf-report.json"), "w") as fh:
        json.dump(report, fh)
    return proj


def capture(*argv, code=False):
    """A command's stdout; with code=True, (stdout, exit code), so a command that exits non-zero on
    purpose does not end the selftest."""
    buf, status = io.StringIO(), 0
    with contextlib.redirect_stdout(buf):
        if code:
            try:
                main(list(argv))
            except SystemExit as e:
                status = e.code if isinstance(e.code, int) else 1
        else:
            main(list(argv))
    text = buf.getvalue()
    if code:
        return text, status
    return json.loads(text) if "--json" in argv else text


def check(name, cond, detail=""):
    if not cond:
        print("FAIL %s\n%s" % (name, str(detail)[-1500:]))
        sys.exit(1)
    print("ok   %s" % name)


def checks(root, projects, proj):
    R, S = os.path.join(root, "report.json"), os.path.join(root, "steps.jsonl")
    common = ["--report", R, "--agent", "demo", "--steps-log", S, "--transcripts", projects]

    p = capture("steps", "--report", R, "--json")
    p2 = [x for x in p["steps"] if x["step"] == "Phase 2: Analysis"][0]
    check("steps: median over closed and gate-waiting spans", p2["median_min"] == 15.0 and p2["runs"] == 2, p2)
    check("steps: longest run named", p2["max_instance"] == "af-0002", p2)
    check("steps: INTERRUPTED excluded", [e["status"] for e in p["excluded"]] == ["INTERRUPTED"], p["excluded"])
    check("steps: rows without a start kept out of the median run",
          p["summary"]["rows_without_start"] == {"improvement": {"runs": 1, "median_min": 0.5}}
          and p["summary"]["median_run_min"] == 18.0, p["summary"])
    renamed = os.path.join(root, "renamed.json")
    check("steps: a renamed step stays one row when the steps log names its step id",
          [(x["step"], x["runs"]) for x in capture("steps", "--report", renamed, "--steps-log", S, "--json")["steps"]] == [("New title", 2)]
          and len(capture("steps", "--report", renamed, "--json")["steps"]) == 2)
    arm = capture("steps", "--report", R, "--instances", "af-0002", "--json")
    check("steps: one arm only", [(x["step"], x["runs"], x["median_min"]) for x in arm["steps"]] == [("Phase 2: Analysis", 1, 20.0)],
          arm["steps"])

    kid = "kid=" + os.path.join(root, "kid.json")
    ch = {(x["parent_step"], x["child"]): x for x in capture("children", "--report", R, "--child", kid, "--json")}
    k = ch.get(("Phase 2: Analysis", "kid"), {})
    check("children: runs tied to the step they ended in", k.get("matched") == 2 and k.get("child_median_min") == 15.0
          and k.get("end_delta_min") == -1.3, ch)
    check("children: a run dispatched in an earlier step is still tied to the step that waited", ("Setup", "kid") not in ch
          and ("Verify", "kid") not in ch, ch)

    pf_report, pf_run = os.path.join(root, "pf-report.json"), os.path.join(root, "pf-run.json")
    pf_steps, pf_proj = os.path.join(root, "steps-pf.jsonl"), os.path.join(projects, PF_PROJECT)
    with open(pf_run) as fh:
        run_doc = json.load(fh)
    pf = ["--report-file", pf_report, "--agent", "pf", "--steps-log", pf_steps, "--transcripts", projects,
          "--requests-file", "af-0201=" + pf_run, "--af", os.path.join(root, "no-such-af")]
    tk = capture("tokens", *(pf + ["--detail", "--held-file", "snapshot.md", "--json"]))
    run_rows = [r for r in run_doc["rows"] if r["kind"] == "step"]
    got = {(s["instance"], s["step"]): s for s in tk["per_step"]}
    check("tokens: per-step figures are the report's",
          all(got.get((r["instance_id"], "pfx/" + r["step_label"]), {}).get("figure") == r["cost"]["total"]
              and got[(r["instance_id"], "pfx/" + r["step_label"])]["state"] == "exact" for r in run_rows)
          and got[("af-0201", "pfx/setup")]["figure"]["in_tokens"] == 3410 and got[("af-0201", "pfx/setup")]["figure"]["usd"] == "0.014055",
          tk["per_step"])
    check("tokens: run-line figures are the report's",
          [(l["instance"], l["scope"], l["figure"]) for l in tk["run_lines"]]
          == [(l["instance_id"], l["scope"], l["cost"]["total"]) for l in run_doc["run_lines"]]
          and tk["run_lines"][1]["figure"]["usd"] == "0.000330" and tk["run_lines"][1]["figure"]["requests"] == 2, tk["run_lines"])
    g = tk["graders"]
    check("tokens: grader figures include the quality-gate grader",
          {k: g["total"][k] for k in ("in_tokens", "out_tokens", "requests", "usd")}
          == {"in_tokens": 900, "out_tokens": 90, "requests": 2, "usd": "0.001350"} and g["sessions"] == 2
          and [(x["centre"], x["in_tokens"]) for x in g["by_step"]] == [("pfx/setup", 500), ("pfx/build", 400)], g)
    c = tk["centres"]
    check("tokens: dollars summed exactly, a null never summed",
          tk["total"] == {"usd": "0.018435", "priced_centres": 6, "no_rate_centres": 2, "no_rate_tokens": 3962}
          and [x["usd"] for x in c["no_rate"]] == [None, None], tk["total"])
    text = capture("tokens", *pf)
    check("tokens: two ranked blocks, the no-rate one ranked by tokens",
          [x["centre"] for x in c["priced"]] == ["pfx/setup", "pfx/review", "pfx/verify", "run line between_steps",
                                                 "run line after_last_step", "run line before_first_step"]
          and [(x["centre"], x["total_tokens"], x["rank"]) for x in c["no_rate"]] == [("pfx/build", 3742, 1), ("run line improvement", 220, 2)]
          and "no rate: ranked by tokens" in text and "ranked by usd" in text and "$0.014055" in text, c)
    setup, build = c["priced"][0], c["no_rate"][0]
    check("tokens: dominant over dollars for a priced centre, tokens for a no-rate one",
          (setup["basis"], setup["dominant"], build["basis"], build["dominant"])
          == ("usd by class", "in", "tokens by class", "cache_read")
          and dominant({k: setup[k] for k in TOKEN_KEYS}) == "cache_read_tokens", (setup, build))
    review = {s["state"]: s["rendering"] for s in tk["per_step"] if s["instance"] == "af-0202"}
    renderings = {"exact": "100 tokens, $0.000300", "settling": "200 tokens, $0.000600 [settling]",
                  "partial": "300 tokens, $0.000900 [partial: transcript_not_found]",
                  "unverified": "400 tokens, $0.001200 [unverified: unverified_shape]", "open": "open",
                  "before_upgrade": "before_upgrade", "unmeasured": "unmeasured: transcript_expired"}
    check("tokens: every cost state has one rendering",
          review == renderings and all(r in text for r in renderings.values())
          and [s["figure"] is None for s in tk["per_step"] if s["instance"] == "af-0202"] == [False] * 4 + [True] * 3
          and c["priced"][1]["states"] == {"settling": 1, "partial": 1, "unverified": 1}
          and c["priced"][1]["without_figure"] == {"open": 1, "before_upgrade": 1, "unmeasured": 1}
          and "no cost in this report" in capture("tokens", *common), review)
    fc = tk["finer"]
    wakes = {k: (v["requests"], v["in_tokens"]) for k, v in fc["by_wake"].items()}
    lens = fc["by_role"].get("Lens Analyst", {})
    check("tokens: finer cuts group the --requests rows",
          wakes == {"session start (launch or handoff)": (2, 1010), "fidelity-gate mail (STEP_FIDELITY)": (5, 1170),
                    "watchdog nudge": (1, 100), "improvement hook": (1, 200)}
          and (lens.get("n"), lens.get("requests"), lens.get("in_tokens"), lens.get("usd")) == (1, 2, 1900, "0.006450")
          and fc["files_read"] == {"snapshot.md": 4002}
          and fc["subagents"][0]["held_file"] == {"bytes": 4002, "cache_write_tokens_est": 1000, "cache_read_tokens_est": 1000,
                                                  "later_calls": 1}, fc)
    fetched = []
    real = globals()["af_requests"]
    globals()["af_requests"] = lambda af, iid: fetched.append(iid) or (run_doc if iid == "af-0201" else {"state": "ok", "requests": []})
    try:
        with_files = capture("tokens", *(pf + ["--json"]))
        n_with_files = len(fetched)
        without = capture("tokens", *([x for x in pf if x != "af-0201=" + pf_run and x != "--requests-file"] + ["--json"]))
    finally:
        globals()["af_requests"] = real
    check("tokens: no af is run when payload files are given",
          n_with_files == 0 and with_files["coverage"]["requests"] == {"af-0201": "file", "af-0202": "not supplied"}
          and fetched == ["af-0201", "af-0202"] and without["finer"]["by_wake"] == with_files["finer"]["by_wake"], fetched)

    ps = capture("steps", "--report", pf_report, "--json")
    names = [x["step"] for x in ps["steps"]]
    check("steps: the improvement session is a run line, not a step",
          "improvement" not in names and ps["summary"]["rows_without_start"] == {}
          and all(e["step"] != "improvement" for e in ps["excluded"])
          and [(l["instance"], l["scope"], l["cost"]) for l in ps["run_lines"]][3] == ("af-0201", "improvement", "220 tokens, no rate"), ps)
    verify = [x for x in ps["steps"] if x["step"] == "Verify"]
    check("steps: an ended step is a closed span", verify and (verify[0]["runs"], verify[0]["median_min"]) == (1, 4.0)
          and all(e["status"] != "ended" for e in ps["excluded"]), ps)
    tq = capture("time", "--report", pf_report, "--agent", "pf", "--steps-log", pf_steps, "--transcripts", projects,
                 "--step", "Build", "--instances", "af-0201", "--json")
    s2, e2 = dt.datetime(2026, 1, 1, 10, 11), dt.datetime(2026, 1, 1, 10, 20)
    mains = [os.path.join(pf_proj, f) for f in ("n1.jsonl", "p1.jsonl")]
    alone = {k: minutes(v) for k, v in attribute(mains, s2, e2, False)[0].items()}
    with_q = {k: minutes(v) for k, v in attribute(mains + [os.path.join(pf_proj, "q1.jsonl")], s2, e2, False)[0].items()}
    check("time: quality-gate graders are not main sessions", tq["minutes"] == alone and alone != with_q, (tq["minutes"], alone, with_q))

    def reconcile_run_on(name, doc):
        path = os.path.join(root, name)
        with open(path, "w") as fh:
            json.dump(doc, fh)
        return capture("reconcile", "--run", "af-0201", "--report-file", path, "--requests-file", "af-0201=" + path,
                       "--transcripts", pf_proj, code=True)

    out, code = reconcile_run_on("rec-same.json", run_doc)
    check("reconcile --run: an unchanged run has no difference", code == 0 and "reconcile: 0 differences" in out
          and "superseded commits: 1" in out, out)
    out, code = reconcile_run_on("rec-removed.json", pf_payload([r for r in PF_REQUESTS if r[0] != "pm2"]))
    check("reconcile --run: a request removed from a cell", code == 1
          and "request pm2 (session p1): recounted in scope step step pfx/build part own model model-p, no --requests row" in out
          and "step pfx/build in_tokens: report=780 recount=1580" in out and "agent pf in_tokens: report=4550 recount=5350" in out, out)
    dear = json.loads(json.dumps(run_doc))
    pm1 = [r for r in dear["requests"] if r["message_id"] == "pm1"][0]
    pm1["usd"] = usd_text(decimal.Decimal(pm1["usd"]) + decimal.Decimal("0.02"))
    out, code = reconcile_run_on("rec-usd.json", dear)
    check("reconcile --run: a request's dollars changed by $0.02", code == 1
          and "step pfx/setup usd: report=0.014055 --requests sum=0.034055" in out and "request pm1" not in out, out)
    moved = json.loads(json.dumps(run_doc))
    [r for r in moved["requests"] if r["message_id"] == "pm3"][0]["step"] = "pfx/build"
    out, code = reconcile_run_on("rec-moved.json", moved)
    check("reconcile --run: a request moved to another step", code == 1
          and "request pm3 (session p1) step: --requests=pfx/build recount=pfx/verify" in out, out)
    late = json.loads(json.dumps(run_doc))
    [r for r in late["rows"] if r.get("step_id") == "st-build"][0]["end_ts"] = pf_t("10:20:30")
    out, code = reconcile_run_on("rec-late.json", late)
    check("reconcile --run: a step end outside its af done call", code == 1
          and "stamp pfx/build end_ts 2026-01-01T10:20:30.000Z: inside no af done call" in out and "reconcile: 1 differences" in out, out)
    early = json.loads(json.dumps(run_doc))
    [r for r in early["rows"] if r.get("step_id") == "st-setup"][0]["start_ts"] = pf_t("09:00:10")
    out, code = reconcile_run_on("rec-early.json", early)
    check("reconcile --run: a first step start long before its session's first record", code == 1
          and "stamp pfx/setup start_ts 2026-01-01T09:00:10.000Z: inside no af prime call of its session" in out
          and "reconcile: 1 differences" in out, out)
    tail_proj = os.path.join(root, "pf-tail", PF_PROJECT)
    shutil.copytree(pf_proj, tail_proj)
    with open(os.path.join(tail_proj, "p1.jsonl"), "a") as fh:
        fh.write(json.dumps({"type": "assistant", "timestamp": pf_t("10:31:00"), "sessionId": "p1", "entrypoint": "cli",
                             "cwd": PF_AGENT_DIR, "message": {"id": "ptail", "role": "assistant", "model": "model-p",
                                                              "usage": {"input_tokens": 40, "output_tokens": 4},
                                                              "content": [{"type": "text", "text": ""}]}}) + "\n")
    tail = pf_payload(PF_REQUESTS + [("ptail", "p1.jsonl", "p1", "", "after_last_step", "after_last_step", "own", "model-p",
                                      "10:31:00", 40, 4, 0, 0, 0)])
    path = os.path.join(root, "rec-tail.json")
    with open(path, "w") as fh:
        json.dump(tail, fh)
    out, code = capture("reconcile", "--run", "af-0201", "--report-file", path, "--requests-file", "af-0201=" + path,
                        "--transcripts", tail_proj, code=True)
    check("reconcile --run: a request after the improvement session", code == 0 and "reconcile: 0 differences" in out
          and "run line after_last_step (the run's end is in no payload)" in out and "agent and model totals" not in out
          and tail["run_lines"][2]["cost"]["total"]["requests"] == 1, out)

    def reconcile_variant(name, edit, table, doc_edit=None):
        """reconcile --run over a copy of pf's transcripts that edit(proj) changed, against the payload
        of table (doc_edit adjusts it)."""
        proj = os.path.join(root, name, PF_PROJECT)
        shutil.copytree(pf_proj, proj)
        edit(proj)
        doc = pf_payload(table)
        if doc_edit:
            doc_edit(doc)
        path = os.path.join(root, name + ".json")
        with open(path, "w") as fh:
            json.dump(doc, fh)
        return capture("reconcile", "--run", "af-0201", "--report-file", path, "--requests-file", "af-0201=" + path,
                       "--transcripts", proj, code=True)

    def handoff(proj):
        # The respawn kills session p1 inside the first af done: its tool_use is p1's last record,
        # and the rest of the run goes on in a new session p1b.
        with open(os.path.join(proj, "p1.jsonl")) as fh:
            recs = [json.loads(l) for l in fh]
        cut = [i for i, r in enumerate(recs) if (r.get("message") or {}).get("id") == "pdone1"][0]
        for r in recs[cut + 2:]:
            r["sessionId"] = "p1b"
        for name, part in (("p1.jsonl", recs[:cut + 1]), ("p1b.jsonl", recs[cut + 2:])):
            with open(os.path.join(proj, name), "w") as fh:
                fh.writelines(json.dumps(r) + "\n" for r in part)
    moved = [t for t in PF_REQUESTS if t[1] == "p1.jsonl" and t[8] > "10:10:05"]
    handed = [t[:1] + ("p1b.jsonl", "p1b") + t[3:] if t in moved else t for t in PF_REQUESTS]
    out, code = reconcile_variant("pf-handoff", handoff, handed)

    def late_setup_end(doc):
        [r for r in doc["rows"] if r.get("step_id") == "st-setup"][0]["end_ts"] = pf_t("10:10:25")
    late_out, late_code = reconcile_variant("pf-handoff-late", handoff, handed, late_setup_end)
    check("reconcile --run: a boundary handoff inside af done has no difference",
          moved and code == 0 and "reconcile: 0 differences" in out and late_code == 1
          and "stamp pfx/setup end_ts 2026-01-01T10:10:25.000Z: inside no af done call" in late_out, (out, late_out))

    def straddling_grader(proj):
        def rec(typ, hms, msg):
            return {"type": typ, "timestamp": pf_t(hms), "sessionId": "q2", "entrypoint": "sdk-cli", "cwd": PF_AGENT_DIR,
                    "message": msg}
        ask = lambda hms, mid, i, o: rec("assistant", hms, {"id": mid, "role": "assistant", "model": "model-h",
                                                            "usage": {"input_tokens": i, "output_tokens": o},
                                                            "content": [{"type": "text", "text": ""}]})
        with open(os.path.join(proj, "q2.jsonl"), "w") as fh:
            fh.writelines(json.dumps(r) + "\n" for r in [
                rec("user", "10:19:30", {"role": "user", "content": "Assistant response: done\n\n---\n\nNo tool calls."}),
                ask("10:19:40", "gq2a", 100, 10), ask("10:20:30", "gq2b", 200, 20)])
    whole = PF_REQUESTS + [("gq2a", "q2.jsonl", "q2", "", "step", "pfx/build", "grading", "model-h", "10:19:40", 100, 10, 0, 0, 0),
                           ("gq2b", "q2.jsonl", "q2", "", "step", "pfx/build", "grading", "model-h", "10:20:30", 200, 20, 0, 0, 0)]
    out, code = reconcile_variant("pf-straddle", straddling_grader, whole)
    check("reconcile --run: a two-request grader across a step end is placed whole",
          code == 0 and "reconcile: 0 differences" in out, out)

    tm = capture("time", *(common + ["--step", "Phase 2", "--instances", "af-0001", "--pairs", "--json"]))
    m = tm["minutes"]
    check("time: waiting charged to the prompt and the queued-prompt record", m.get("waiting for a prompt") == 3.1, m)
    check("time: hook execution apart from meta", m.get("hook execution") == 0.1 and "meta" not in m, m)
    check("time: model and tool time", "model: tool_use" in m and "tool execution" in m, m)
    pz = tm["instances"][0]["pauses"]
    check("time: pause pairs name both entries",
          any(x["seconds"] == 165 and x["before"].startswith("[hook execution] attachment hook_success")
                                                      and x["after"] == "[waiting for a prompt] queued prompt (enqueue)" for x in pz), pz)
    setup = ["--step", "Setup", "--instances", "af-0001", "--json"]
    merged = capture("time", *(common[:-2] + ["--transcripts", os.path.join(root, "backup"), "--transcripts", projects] + setup))
    s0, e0 = dt.datetime(2026, 1, 1, 0, 0), dt.datetime(2026, 1, 1, 0, 1)
    want = {k: minutes(v) for k, v in attribute([os.path.join(proj, "s0.jsonl"), os.path.join(proj, "s1.jsonl"),
                                                 os.path.join(root, "backup", os.path.basename(proj), "purged.jsonl")],
                                                s0, e0, False)[0].items()}
    check("time: roots merged per file, larger copy wins, backup-only session kept",
          merged["minutes"] == want and merged["minutes"] != capture("time", *(common + setup))["minutes"], (merged["minutes"], want))
    check("time: coverage",
          capture("time", *(common + ["--step", "Phase 2", "--json"]))["coverage"] == {"profiled": 1, "instances_with_step": 2})
    ts = capture("time", *(common + ["--step", "Phase 2", "--subagents", "--json"]))
    check("time: parallel sub-agents attributed per file and summed",
          ts["minutes"].get("model: tool_use") == 4.5 and ts["agent_minutes"], ts["minutes"])

    g = capture("gate", "--agent", "demo", "--transcripts", projects, "--phrase", "Waiting is in-contract", "--json")
    check("gate: evaluations and flags", g["evaluations"] == 7 and g["flagged"] == 5, g)
    check("gate: one cluster per directive despite apostrophes, labels, markdown and run-on quotes",
          g["clusters"].get("Spawn ALL THREE sub-agents in a SINGLE message") == 2
          and g["clusters"].get("Use Claude Code's Agent tool three times in the SAME response") == 1, g["clusters"])
    check("gate: different commands stay different clusters", g["clusters"].get("Run this command: af done --phase-complete") == 1
          and g["clusters"].get("Run this command: af mail check") == 1, g["clusters"])
    check("gate: echo wakes counted apart from gate mail",
          g["self_sent_wakes"] == {"gate mail": 2, "echo of the agent's own reply": 1} and g["af_mail_reply_calls"] == 1, g)
    toml = os.path.join(root, "demo-steps.formula.toml")
    with open(toml, "w", encoding="utf-8") as fh:
        fh.write('description = """top-level text, not a step"""\n\n'
                 '[[steps]]\nid = "first"\ntitle = "First"\ndescription = """\nWaiting is in-contract.\n"""\n\n'
                 "[[steps]]\nid = \"second\"\ntitle = \"Second\"\ndescription = '''\n" + "x" * 4088 + "— Waiting is in-contract.\n'''\n")
    expect = {"Waiting is in-contract": [
        {"step": "first", "title": "First", "description_bytes": 24, "offset": 0, "inside_window": True},
        {"step": "second", "title": "Second", "description_bytes": 4116, "offset": 4092, "inside_window": False}]}
    gw = capture("gate", "--agent", "demo", "--transcripts", projects, "--formula", toml, "--phrase", "Waiting is in-contract", "--json")
    check("gate: phrase position in a formula file against the grader's window", gw["formula_window"] == expect, gw["formula_window"])
    plain_read = phrase_offsets(toml, ["Waiting is in-contract"], use_tomllib=False)
    check("gate: the formula layout reads the same without tomllib", plain_read == expect, plain_read)
    gi = capture("gate", "--agent", "demo", "--transcripts", projects, "--report", R, "--steps-log", S, "--instances", "af-0001", "--json")
    check("gate: limited to the selected runs' windows", gi["evaluations"] == 2 and gi["flagged"] == 1
          and gi["self_sent_wakes"] == {"gate mail": 1, "echo of the agent's own reply": 1}, gi)
    check("gate: phrase visibility in the text each grader saw",
          g["phrase_visible"]["Waiting is in-contract"] == {"Phase 2: Analysis": [6, 6], "Verify": [0, 1]}, g["phrase_visible"])

    repo = os.path.join(root, "repo")
    rn = capture("runs", "--report", R, "--steps-log", S, "--step", "Phase 2", "--repo", repo, "--formula", "demo.formula.toml",
                 "--values", os.path.join(root, "values.tsv"), "--json")
    rs = {r["instance"]: r for r in rn["runs"]}
    check("runs: identity and counts from telemetry alone", rs["af-0001"]["model"] == "model-a" and rs["af-0001"]["host"] == "1.0.0,1.0.1"
          and rs["af-0001"]["subagent_launches"] == 1 and rs["af-0001"]["gate_flags"] == 1 and rs["af-0001"]["span_min"] == 13.0
          and rs["af-0002"]["steps"]["Phase 2"] == 20.0 and rs["af-0002"]["subagent_launches"] is None, rs)
    check("runs: instances that closed no step listed", rn["unclosed"] == ["af-0003"], rn["unclosed"])
    check("runs: values kept per run inside its window, others dropped", rs["af-0001"]["value"] == 100 and rs["af-0002"]["value"] == 1000
          and rn["values_dropped"] == 1, rn)
    texts = {x["commit"]: x for x in rn["texts"]}
    v0 = [x for x in rn["texts"] if x["runs"] == ["af-0001"]]
    check("runs: run matched to the commit whose text it ran, commit time in UTC", v0 and v0[0]["commit_time"] == "2025-12-31T12:00:00Z"
          and v0[0]["models"] == {"model-a": 1} and v0[0]["median_min"]["Phase 2"] == 10.0, rn["texts"])
    check("runs: uncommitted text reported", texts.get("uncommitted", {}).get("runs") == ["af-0002"], rn["texts"])
    check("runs: today's text never ran",
          rn["today"] == [{"path": "demo.formula.toml", "digest": sha8("# v0\n# v1\n# v2\n"), "runs": 0}], rn["today"])
    check("runs: commits after the last run listed",
          [x["subject"] for x in rn["commits_after_last_run"]] == ["change 2"], rn["commits_after_last_run"])

    plain = os.path.join(root, "not-a-checkout")
    os.makedirs(plain)
    check("runs: a factory root without git history still compares digests", "cannot be recovered" in capture(
        "runs", "--report", R, "--steps-log", S, "--repo", plain, "--formula", "demo.formula.toml"))
    for name, argv in (("steps", ["--report", R]), ("children", ["--report", R, "--child", "kid=" + os.path.join(root, "kid.json")]),
                       ("tokens", pf + ["--detail", "--held-file", "snapshot.md"]), ("time", common + ["--step", "Phase 2", "--pairs"]),
                       ("gate", ["--agent", "demo", "--transcripts", projects, "--phrase", "Waiting"]),
                       ("runs", ["--report", R, "--steps-log", S, "--repo", repo, "--formula", "demo.formula.toml", "--step", "Phase 2"])):
        check("%s: text output renders" % name, len(capture(name, *argv)) > 50)


def sha8(text):
    return hashlib.sha256(text.encode()).hexdigest()[:8]


if __name__ == "__main__":
    main()
