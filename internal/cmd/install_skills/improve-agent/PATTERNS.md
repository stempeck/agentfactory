# Fix Patterns Reference

Pattern templates for each failure category. Adapt to the specific formula's variables and paths.

## Artifact Pollution

**When**: Unwanted files appear in the PR. Agent workspace artifacts, intermediate analysis files, or superseded iterations committed during pipeline steps.

**Root cause**: Agents commit to their workspace during intermediate steps. Later finalize steps cannot undo already-pushed commits with `git reset`.

**Fix pattern — Zero-Diff Restore**:

```bash
cd "$AF_ROOT"
BASE=$(git merge-base HEAD origin/<default-branch>)

for path in <list-of-directories-that-must-show-zero-diff>; do
  # Remove files ADDED during pipeline (don't exist on base)
  git diff --diff-filter=A --name-only "$BASE" HEAD -- "$path" | xargs -r git rm -f 2>/dev/null || true
  # Restore files MODIFIED during pipeline to base state
  git checkout "$BASE" -- "$path" 2>/dev/null || true
done

# For specific file globs (e.g., todos/rootcause*)
git diff --diff-filter=A --name-only "$BASE" HEAD -- "<glob-path>" | grep -E '<pattern>' | xargs -r git rm -f 2>/dev/null || true
git checkout "$BASE" -- <glob-path> 2>/dev/null || true

git diff --cached --quiet || git commit -m "<formula-name>: revert intermediate agent artifacts to base branch state"
git push origin HEAD
```

**Key principle**: The goal is NOT "delete unwanted files" — it's "make these paths identical to the base branch in the PR diff." This preserves permanent files (CLAUDE.md, settings) while removing pipeline additions.

---

## Missing Step

**When**: The formula assumes an agent will perform work that nothing enforces. The agent skips it or does it incorrectly.

**Root cause**: Instruction-level enforcement (text says "do X") without a mechanical gate (script verifies X was done).

**Fix pattern — Verification + Nudge-Retry**:

```bash
# Verify the expected artifact exists
if [ ! -f "<expected-artifact-path>" ]; then
  echo "MISSING: <artifact> not produced by <agent>"
  af mail send <agent> -s "<FORMULA>: REMINDER" -m "You must produce <artifact> at <path>. Do it now and signal: af mail send <orchestrator> -s '<SIGNAL>'"

  # Poll with retry
  RETRIES=0
  while [ $RETRIES -lt 3 ]; do
    sleep {{poll_interval}}
    if [ -f "<expected-artifact-path>" ]; then break; fi
    RETRIES=$((RETRIES + 1))
    af mail send <agent> -s "<FORMULA>: RETRY $RETRIES" -m "Still missing <artifact>."
  done

  if [ ! -f "<expected-artifact-path>" ]; then
    af mail send <orchestrator> -s "ESCALATE: <agent> failed to produce <artifact> after 3 retries"
    exit 1
  fi
fi
```

**Key principle**: Every expected artifact gets a verification check. If missing, nudge the agent. If still missing after retries, escalate — don't silently proceed.

---

## Wrong Output Location

**When**: Artifacts land in the wrong directory. Common causes: relative vs absolute path resolution, variable contains bead ID instead of issue number, agent's working directory differs from expected.

**Root cause**: Path variable resolves differently than formula author expected, OR agent writes relative to its own working dir instead of `$AF_ROOT`.

**Fix pattern — Post-hoc Move + Cleanup**:

```bash
cd "$AF_ROOT"

# Move artifacts from wrong location to correct location
WRONG_PATH="<where-artifacts-actually-landed>"
CORRECT_PATH="<where-they-should-be>"

if [ -d "$WRONG_PATH" ] && [ "$WRONG_PATH" != "$CORRECT_PATH" ]; then
  mkdir -p "$CORRECT_PATH"
  cp -r "$WRONG_PATH"/* "$CORRECT_PATH"/ 2>/dev/null || true
  git rm -r --ignore-unmatch "$WRONG_PATH" 2>/dev/null || true
  git add "$CORRECT_PATH"
  git diff --cached --quiet || git commit -m "<formula-name>: relocate artifacts to correct path"
  git push origin HEAD
fi
```

**Alternative — Fix at source**: If the variable resolution is the problem, fix the variable in the dispatch step's instructions rather than moving after the fact. Prefer fixing upstream when possible.

**Key principle**: Determine whether to fix the cause (variable/path in dispatch instructions) or the effect (move after completion). Fix cause when the same agent runs repeatedly; fix effect when it's a one-time correction.

---

## Signal Ordering

**When**: Steps depend on signals that agents don't send, send with wrong subject, or send before work is actually complete.

**Root cause**: Signal subject doesn't match the `test()` regex in the polling loop, OR agent's formula completes (WORK_DONE) without sending the orchestrator-specific signal.

**Fix pattern — Signal Verification + Fallback**:

```bash
# Primary: wait for explicit signal
SIGNAL_RECEIVED=false
RETRIES=0

while [ "$SIGNAL_RECEIVED" = "false" ] && [ $RETRIES -lt 3 ]; do
  SIGNAL=$(af mail inbox --json 2>/dev/null | jq -r '
    .[] | select(.subject | test("<EXPECTED_SIGNAL_REGEX>")) | .id
  ' | head -1)

  if [ -n "$SIGNAL" ]; then
    SIGNAL_RECEIVED=true
    af mail delete "$SIGNAL"
  else
    # Fallback: check if work is done even without signal
    if [ -f "<artifact-that-proves-work-done>" ]; then
      echo "WARNING: Agent completed work but did not send signal. Proceeding."
      SIGNAL_RECEIVED=true
    else
      RETRIES=$((RETRIES + 1))
      af mail send <agent> -s "<FORMULA>" -m "Send signal now: af mail send <orchestrator> -s '<EXACT_SIGNAL_TEXT>'"
      sleep {{poll_interval}}
    fi
  fi
done
```

**Key principle**: Don't rely solely on signals. Check for the ARTIFACT that proves work was done as a fallback. Signals confirm; artifacts verify.

---

## Enforcement Gap

**When**: Step instructions tell the agent to do something, but there's no verification it happened. Agent skips or partially completes.

**Root cause**: Instruction-level enforcement without a forcing function or mechanical check.

**Fix pattern — Post-action Verification Gate**:

```bash
# After the agent claims completion, verify mechanically
<verification-command>
if [ $? -ne 0 ]; then
  echo "ENFORCEMENT FAILED: <what was expected>"
  af mail send <agent> -s "<FORMULA>: ENFORCEMENT" -m "<specific instruction on what to fix>"
  # Retry loop...
fi
```

Verification examples by type:
- **File must exist**: `[ -f "$PATH" ]`
- **File must contain pattern**: `grep -qE '<pattern>' "$PATH"`
- **Commit must exist**: `git log --oneline -1 | grep -q '<expected>'`
- **Tests must pass**: `<the formula's test command>` exits 0
- **PR must be created**: `gh pr list --head "$BRANCH" --json url | jq -e '.[0]'`

**Key principle**: Every agent claim of "done" gets mechanical verification. Trust but verify. The verification should check the ARTIFACT, not the agent's word.

---

## Judgment Gap

**When**: The formula's mechanics ran fine, but its domain work missed something: a review let a finding through, a design skipped a constraint, an implementation broke a contract. The evidence is a fact about the repository under work, not about the formula.

**Root cause**: The step never told the agent to look where the missing fact lived, or looked with a probe too narrow to reach it. Writing the session's own discovery into the formula (the name it found, the file it lived in, the wording it used) teaches the next run nothing it can use anywhere else.

**Fix pattern — Generalize the move**:

```text
# BEFORE: the instance this run's repository happened to hold.
#   git grep -n -E 'may never be relaxed|stays at least as strict' -- '*.md'
#   "Exclude TestFooFlaky and TestBarFlaky from every verdict."

# AFTER: the move, with the trigger, where to look, and the verdict rule.
#   "For every check the diff removes or relaxes, find the repository's own rule on weakening a
#    control (its ADRs, security policy and decision records) and quote it; a removal the rule
#    forbids with no recorded exception is a finding. No such rule: record `none`."
#   "A test that fails only under parallel runs (fixed paths, shared ports, global locks) is
#    confirmed green in the serial control and excluded from every verdict."
```

**Key principle**: The edit names what to look for, where any repository keeps it, and how a pass differs from a fail. The thing this run found is how you know the move works, never what the formula says.

---

## Authoring-Artifact Waste

**When**: A step costs far more than its output justifies — a high `cost.total` (dollars, or tokens where the step has no dollar figure; its `subagent` part in `cost.parts[]` included) in `af telemetry report --instance <id> --json`, `"direction":"above"` in `af telemetry band --instance <id> --json` — and reading the step text shows it re-reading, re-copying or re-deriving something the run has already produced. Selected in Phase 1.5b, which ranks the steps by `cost.total`.

**Root cause**: The formula asks the agent to carry a whole artifact through the context window when it needs a fact ABOUT that artifact. Four spellings of the same mistake: a top-to-bottom re-read of a file an earlier step wrote, a re-verification sub-agent that re-derives an established fact, a re-copy table that reproduces content already on disk, and a sub-agent prompt handed a large file when a section would do.

**Fix pattern — Extract once, carry the answer**:

```bash
# BEFORE: the step re-reads the whole artifact to answer one question about it,
# and pays for the whole artifact every time it does.
#   "Read reports/analysis.md top to bottom and confirm every section is present."

# AFTER: extract mechanically, once, and carry only the answer forward.
SECTIONS=$(grep -c '^## ' reports/analysis.md)
if [ "$SECTIONS" -lt 5 ]; then
  echo "GATE FAILED: reports/analysis.md has $SECTIONS sections, expected 5"
  exit 1
fi

# A re-copy table becomes a digest check: the guarantee is that the content did
# not drift, and a digest proves that without reproducing one byte of it.
sha256sum -c reports/analysis.md.sha256 || exit 1

# A sub-agent gets a SECTION, not the file. The prompt names what to read and
# where it stops, so the sub-agent's window holds the work and not the archive.
af sling --agent reviewer "Read only the '## Findings' section of reports/analysis.md \
(lines $(grep -n '^## Findings' reports/analysis.md | cut -d: -f1) onward, up to the next '## ') \
and list every finding that names no owner."
```

**Do not buy tokens with semantics.** The cheapest way to make a step generate less is to delete its gate, its `Verbatim` capture directive, or the artifact path it names — and that is not a saving, it is a regression that happens to be fast. `af improvement complete` counts the step-id set, the gate steps, the artifact paths named in step text and the protected directives before and after the edit, and reports the delta in the outcome mail. Phase 7's SEMANTICS PRESERVED check is the same test, run before you ship rather than after.

**Key principle**: A step should pay for what it needs to KNOW, not for what it needs to know ABOUT. Replace a read with an extraction, a re-copy with a digest, and a whole-file sub-agent prompt with a scoped one — and change nothing the formula declares while doing it.
