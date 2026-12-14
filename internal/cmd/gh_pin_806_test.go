package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

const ghPin806SpecReadMarker = `gh pr view "$PR_NUM" --json title,body`

const ghPin806FidelityGateViewBytes = 4096

const ghPin806AgentHint = "\nhint: if you need to wait for this pull request to be reviewed, merged, or closed before continuing, use this instead of polling:\n    gh event listen --resource https://github.com/o/r/pull/42 --event com.github.pull_request.review.submitted.v1,com.github.pull_request.state.changed.v1\n  - Event subscriptions are in preview and may not be enabled for your account.\n"

// ghPin806FakeGh2106 answers as gh 2.106.0 does against github.com: a piped body carrying ESC or a C1
// control is refused (exit 1, empty stdout) unless --allow-escape-sequences is passed, except a
// JSON-typed `gh api` response, which go-gh sanitises in its transport instead. github.com labels
// a response with the type the Accept header asked for; SERVER_CT overrides that.
const ghPin806FakeGh2106 = `has_escape() { od -An -v -tx1 "$1" | tr -s ' \n' '  ' | grep -qE ' (1b|c2 [89][0-9a-f])( |$)'; }
case "$1 $2" in
  "pr view") case "$*" in *headRefName*) echo feature-806 ;; *closingIssuesReferences*) echo 806 ;; *) printf 'Title\nBody\n' ;; esac ;;
  "pr diff")
    allow=; nameonly=
    for a in "$@"; do case "$a" in --allow-escape-sequences) allow=1 ;; --name-only) nameonly=1 ;; esac; done
    [ -z "${DIFF_FAIL:-}" ] || { echo "HTTP 502: Bad Gateway (https://api.github.com/repos/o/r/pulls/7)" >&2; exit 1; }
    [ -z "$nameonly" ] || { echo ".designs/9/design-doc.md"; exit 0; }
    if [ -z "$allow" ] && [ ! -t 1 ] && has_escape "$DIFF_FIXTURE"; then
      echo "the diff contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2; exit 1
    fi
    cat "$DIFF_FIXTURE" ;;
  "api "*)
    allow=; accept=; path=; prev=
    for a in "$@"; do
      case "$a" in --allow-escape-sequences) allow=1 ;; repos/*) path=$a ;; esac
      [ "$prev" = -H ] && accept=${a#Accept: }
      prev=$a
    done
    case "$path" in "repos/o/r/contents/.designs/806/design-doc.md?ref="*) ;; *) echo "gh: Not Found (HTTP 404)" >&2; exit 1 ;; esac
    ct=${SERVER_CT:-$accept}
    case "$ct" in *[/+]json*) LC_ALL=C tr '\200-\237' '?' < "$DOC_FIXTURE"; exit 0 ;; esac
    if [ -z "$allow" ] && [ ! -t 1 ] && has_escape "$DOC_FIXTURE"; then
      echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2; exit 1
    fi
    cat "$DOC_FIXTURE" ;;
  *) echo "UNROUTED gh $*" >&2; exit 2 ;;
esac
`

const ghPin806FakeAfMailOnly = `case "$1 $2" in "mail send") ;; *) echo "UNROUTED af $*" >&2; exit 2 ;; esac
`

// The diff carries U+0080 inside a mis-encoded apostrophe, the kind of byte a real PR diff picks up.
var ghPin806C1Diff = []byte("diff --git a/.designs/9/design-doc.md b/.designs/9/design-doc.md\n--- /dev/null\n+++ b/.designs/9/design-doc.md\n@@ -0,0 +1,2 @@\n+# Design doc\n+the operator\xc3\xa2\xc2\x80\xc2\x99s spec\n")

var ghPin806C1DesignDoc = []byte("# Design doc\n\nline one\xc2\x85line two \xc2\x9b ok\n")

func ghPin806C1FixtureEnv(t *testing.T, dir string) []string {
	t.Helper()
	diff, doc := filepath.Join(dir, "fixture.diff"), filepath.Join(dir, "fixture.md")
	if err := os.WriteFile(diff, ghPin806C1Diff, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(doc, ghPin806C1DesignDoc, 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{"DIFF_FIXTURE=" + diff, "DOC_FIXTURE=" + doc, "STUB_DIR=" + dir}
}

func ghPin806SourceAndInstalled(name string) map[string]string {
	return map[string]string{
		"source":    filepath.Join("install_formulas", name+".formula.toml"),
		"installed": filepath.Join("..", "..", ".agentfactory", "store", "formulas", name+".formula.toml"),
	}
}

func ghPin806StepDescription(t *testing.T, path, id string) string {
	t.Helper()
	f, err := formula.ParseFile(path)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, s := range f.Steps {
		if s.ID == id {
			return s.Description
		}
	}
	t.Fatalf("%s has no %s step", path, id)
	return ""
}

func ghPin806BlockContaining(t *testing.T, text, marker string) string {
	t.Helper()
	for _, b := range fencedBlocks(text) {
		if strings.Contains(b.body, marker) {
			return b.body
		}
	}
	t.Fatalf("no fenced block contains %q", marker)
	return ""
}

func ghPin806FullPRDiffLines(block string) []string {
	var lines []string
	for _, ln := range strings.Split(block, "\n") {
		if strings.Contains(ln, "gh pr diff") && !strings.Contains(ln, "--name-only") {
			lines = append(lines, ln)
		}
	}
	return lines
}

var ghPin806StdoutRedirectRe = regexp.MustCompile(`(?:^|[^0-9&>])>\s*("[^"]+"|'[^']+'|[^\s;|&<>]+)`)

func ghPin806StdoutRedirectTarget(line string) string {
	code, _, _ := strings.Cut(line, " #")
	m := ghPin806StdoutRedirectRe.FindStringSubmatch(code)
	if m == nil || m[1] == "/dev/null" {
		return ""
	}
	return m[1]
}

// ghPin806FirstLineAfterFence is the prose an agent reads straight after the fenced block holding line.
func ghPin806FirstLineAfterFence(desc, line string) string {
	i := strings.Index(desc, line)
	if i < 0 {
		return ""
	}
	rest := desc[i+len(line):]
	j := strings.Index(rest, "```")
	if j < 0 {
		return ""
	}
	for _, ln := range strings.Split(rest[j+3:], "\n")[1:] {
		if strings.TrimSpace(ln) != "" {
			return strings.TrimSpace(ln)
		}
	}
	return ""
}

func ghPin806RunSpecReadBlock(t *testing.T, block string, extraEnv ...string) (refRunResult, string) {
	t.Helper()
	dir := t.TempDir()
	fake := refFakeBin(t, map[string]string{"gh": ghPin806FakeGh2106})
	env := refEnv(dir, fake, append(ghPin806C1FixtureEnv(t, dir), extraEnv...)...)
	script := strings.ReplaceAll(block, "<bead-input>", "https://github.com/o/r/pull/7")
	r := refRun(t, dir, env, "", "bash", "-c", script)
	if strings.Contains(r.stderr, "UNROUTED") {
		t.Fatalf("the block called gh in a way the fake does not model:\n%s", r.stderr)
	}
	return r, dir
}

func assertGhPin806SpecDiffReadPassesTheFlagToAFile(t *testing.T, name string) {
	for label, path := range ghPin806SourceAndInstalled(name) {
		t.Run(label, func(t *testing.T) {
			desc := ghPin806StepDescription(t, path, "load-context")
			lines := ghPin806FullPRDiffLines(ghPin806BlockContaining(t, desc, ghPin806SpecReadMarker))
			if len(lines) != 1 {
				t.Fatalf("the MODE=pr requirements block has %d full gh pr diff calls, want 1: %q", len(lines), lines)
			}
			line := lines[0]
			if !strings.Contains(line, "--allow-escape-sequences") {
				t.Errorf("the spec diff read lacks --allow-escape-sequences; gh 2.106.0 refuses a piped diff carrying a C1 control: %q", line)
			}
			target := ghPin806StdoutRedirectTarget(line)
			if target == "" {
				t.Fatalf("the spec diff is printed to the terminal, not written to a file: %q", line)
			}
			if p := strings.Trim(target, `"'`); filepath.IsAbs(p) || !strings.HasPrefix(p, "todos/") || strings.Contains(line, "TMPDIR") || strings.Contains(line, "mktemp") {
				t.Errorf("the spec diff is written to %s; keep it under the formula's own todos/ dir in the workspace", target)
			}
			if strings.Contains(line, "2>/dev/null") || strings.Contains(line, "2>&1") {
				t.Errorf("the spec diff read hides gh's stderr; a refusal or fetch error must stay visible: %q", line)
			}
			if i := strings.Index(desc, "--allow-escape-sequences"); i < 0 || i >= ghPin806FidelityGateViewBytes {
				t.Errorf("--allow-escape-sequences sits at byte %d of load-context; the fidelity gate reads only the first %d", i, ghPin806FidelityGateViewBytes)
			}
		})
	}
}

func assertGhPin806SpecDiffCarryingAC1CharacterReachesTheAgent(t *testing.T, name string) {
	for label, path := range ghPin806SourceAndInstalled(name) {
		t.Run(label, func(t *testing.T) {
			desc := ghPin806StepDescription(t, path, "load-context")
			block := ghPin806BlockContaining(t, desc, ghPin806SpecReadMarker)
			r, dir := ghPin806RunSpecReadBlock(t, block)
			if r.exit != 0 || strings.Contains(r.stderr, "terminal escape sequences") {
				t.Errorf("the spec read failed on a PR diff carrying a C1 character: exit %d\nstderr:\n%s", r.exit, r.stderr)
			}
			lines := ghPin806FullPRDiffLines(block)
			if len(lines) != 1 || ghPin806StdoutRedirectTarget(lines[0]) == "" {
				t.Fatalf("the spec diff is not written to a file, so there is nothing for the agent to read back: %q", lines)
			}
			target := strings.Trim(ghPin806StdoutRedirectTarget(lines[0]), `"'`)
			got, err := os.ReadFile(filepath.Join(dir, target))
			if err != nil {
				t.Fatalf("the spec diff file %s was not written: %v", target, err)
			}
			if !bytes.Equal(got, ghPin806C1Diff) {
				t.Errorf("%s holds %q, want the PR's diff byte for byte %q", target, got, ghPin806C1Diff)
			}
			if strings.Contains(block, "cat "+target) {
				t.Errorf("the block prints %s back to the terminal, which is what gh refuses to do", target)
			}
			directive := ghPin806FirstLineAfterFence(desc, lines[0])
			if !strings.Contains(directive, "Read `"+target+"`") || !strings.Contains(directive, "Read tool") {
				t.Errorf("the line after the spec read does not tell the agent to read %s with its Read tool: %q", target, directive)
			}
			if i := strings.Index(desc, "Read `"+target+"`"); i < 0 || i >= ghPin806FidelityGateViewBytes {
				t.Errorf("the read directive sits at byte %d of load-context; the fidelity gate reads only the first %d", i, ghPin806FidelityGateViewBytes)
			}
		})
	}
}

func assertGhPin806SpecDiffFetchErrorStaysVisible(t *testing.T, name string) {
	for label, path := range ghPin806SourceAndInstalled(name) {
		t.Run(label, func(t *testing.T) {
			block := ghPin806BlockContaining(t, ghPin806StepDescription(t, path, "load-context"), ghPin806SpecReadMarker)
			r, _ := ghPin806RunSpecReadBlock(t, block, "DIFF_FAIL=1")
			if !strings.Contains(r.stdout+r.stderr, "HTTP 502") {
				t.Errorf("a failed spec diff fetch hides gh's error from the agent (exit %d)\nstdout:\n%s\nstderr:\n%s", r.exit, r.stdout, r.stderr)
			}
			var target string
			if lines := ghPin806FullPRDiffLines(block); len(lines) == 1 {
				target = strings.Trim(ghPin806StdoutRedirectTarget(lines[0]), `"'`)
			}
			if !strings.Contains(r.stdout, "WARNING") || !strings.Contains(r.stdout, target) {
				t.Errorf("a failed spec diff fetch leaves %q empty with no WARNING naming it; an empty diff reads as a PR carrying no spec\nstdout:\n%s", target, r.stdout)
			}
		})
	}
}

func TestGhPin806_FakeGhModelsGh2106sC1Refusal(t *testing.T) {
	dir := t.TempDir()
	fake := refFakeBin(t, map[string]string{"gh": ghPin806FakeGh2106})
	env := refEnv(dir, fake, ghPin806C1FixtureEnv(t, dir)...)
	for _, c := range []struct {
		name, script string
		exit         int
		stderr       string
	}{
		{"piped C1 diff refused", `gh pr diff 7 > d`, 1, "the diff contains terminal escape sequences; pass --allow-escape-sequences"},
		{"flag writes it byte for byte", `gh pr diff 7 --allow-escape-sequences > d && cmp -s d "$DIFF_FIXTURE"`, 0, ""},
		{"name-only unaffected", `gh pr diff 7 --name-only > d`, 0, ""},
		{"JSON-typed raw sanitised", `gh api "repos/o/r/contents/.designs/806/design-doc.md?ref=x" -H "Accept: application/vnd.github.raw+json" > d`, 0, ""},
		{"non-JSON raw refused", `gh api "repos/o/r/contents/.designs/806/design-doc.md?ref=x" -H "Accept: application/vnd.github.raw" > d`, 1, "the response contains terminal escape sequences"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := refRun(t, dir, env, "", "bash", "-c", c.script)
			if r.exit != c.exit || !strings.Contains(r.stderr, c.stderr) {
				t.Errorf("exit %d stderr %q, want %d and %q", r.exit, r.stderr, c.exit, c.stderr)
			}
		})
	}
}

func TestGhPin806_SpecDiffReadPassesTheFlagToAFile(t *testing.T) {
	for _, name := range []string{"fable-implement", "rapid-implement"} {
		t.Run(name, func(t *testing.T) { assertGhPin806SpecDiffReadPassesTheFlagToAFile(t, name) })
	}
}

func TestGhPin806_SpecDiffCarryingAC1CharacterReachesTheAgent(t *testing.T) {
	for _, name := range []string{"fable-implement", "rapid-implement"} {
		t.Run(name, func(t *testing.T) { assertGhPin806SpecDiffCarryingAC1CharacterReachesTheAgent(t, name) })
	}
}

func TestGhPin806_SpecDiffFetchErrorStaysVisible(t *testing.T) {
	for _, name := range []string{"fable-implement", "rapid-implement"} {
		t.Run(name, func(t *testing.T) { assertGhPin806SpecDiffFetchErrorStaysVisible(t, name) })
	}
}

func TestGhPin806_ReprovisionParagraphNamesTheCommandsThatConvergePinnedTools(t *testing.T) {
	const lead = "**Re-provision after upgrading the binary.**"
	doc, err := os.ReadFile(filepath.Join("..", "..", "USING_AGENTFACTORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	start := bytes.Index(doc, []byte(lead))
	if start < 0 {
		t.Fatalf("USING_AGENTFACTORY.md lost the paragraph led by %q", lead)
	}
	paragraph, _, _ := strings.Cut(string(doc[start:]), "\n\n")
	for _, converging := range []string{"`./quickstart.sh`", "`af install --agents`", "`af plugin install`"} {
		if !strings.Contains(paragraph, converging) {
			t.Errorf("the upgrade paragraph does not name %s, so an operator who upgrades with make install and af up is never told how pinned tools such as gh converge:\n%s", converging, paragraph)
		}
	}
}

// github.com labels a raw+json read JSON, so gh sanitises the body rather than refusing it and
// fable-review's spec probe still finds a design doc carrying a C1 character. An Accept header
// that gets a non-JSON type back would turn the probe into a silent "Spec: none".
func TestGhPin806_SpecProbeFindsADesignDocCarryingAC1Character(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	for label, path := range ghPin806SourceAndInstalled("fable-review") {
		t.Run(label, func(t *testing.T) {
			block := ghPin806BlockContaining(t, ghPin806StepDescription(t, path, "validate-contract"), "read_at_head()")
			script := strings.NewReplacer("<owner>/<repo>", "o/r", "<owner/repo>", "o/r", "<number>", "7").Replace(block)
			script = formula.ExpandTemplateVars(script, map[string]string{"spec": "", "orchestrator": "supervisor"})
			dir := t.TempDir()
			targetMd := filepath.Join(dir, "todos", "fable-review", "target.md")
			if err := os.MkdirAll(filepath.Dir(targetMd), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(targetMd, []byte("head: "+head+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			fake := refFakeBin(t, map[string]string{"gh": ghPin806FakeGh2106, "af": ghPin806FakeAfMailOnly})
			r := refRun(t, dir, refEnv(dir, fake, ghPin806C1FixtureEnv(t, dir)...), "", "bash", "-c", script)
			if strings.Contains(r.stderr, "UNROUTED") {
				t.Fatalf("the block called a tool in a way the fakes do not model:\n%s", r.stderr)
			}
			got, _ := os.ReadFile(targetMd)
			if want := "Spec: .designs/806/design-doc.md (default, read at " + head + ")"; r.exit != 0 || !strings.Contains(string(got), want) {
				t.Errorf("exit %d; target.md does not record %q:\n%s\nstderr:\n%s", r.exit, want, got, r.stderr)
			}
		})
	}
}

// gh 2.105.0 and later print a polling hint on stderr to agent callers of gh pr view and pulls
// GETs. The Go callers stay correct only while they parse stdout alone.
func TestGhPin806_GoGhCallersIgnoreTheAgentHintOnStderr(t *testing.T) {
	bin := refFakeBin(t, map[string]string{"gh": `printf '%s' "$AGENT_HINT" >&2
case "$1 $2" in
  "pr view") echo '{"state":"OPEN"}' ;;
  "pr list") echo '[{"number":42,"title":"t","url":"https://github.com/o/r/pull/42","labels":[{"name":"go"}]}]' ;;
  *) echo "unrouted gh $*" >&2; exit 2 ;;
esac
`})
	t.Setenv("AGENT_HINT", ghPin806AgentHint)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got, err := ghItemState("o/r", 42, "pr"); err != nil || got != "OPEN" {
		t.Errorf("ghItemState(pr 42) with the agent hint on stderr = (%q, %v), want (\"OPEN\", nil)", got, err)
	}
	if items, err := queryGitHubPRs("o/r", "go"); err != nil || len(items) != 1 || items[0].Number != 42 {
		t.Errorf("queryGitHubPRs with the agent hint on stderr = (%+v, %v), want PR 42", items, err)
	}
}

const ghPin806PRURL = "https://github.com/o/r/pull/42"

const ghPin806CreateError = "pull request create failed: GraphQL: Head sha can't be blank (createPullRequest)"

// gh 2.105.0 and later print the agent hint on stderr after a successful gh pr create, so a
// capture that merges stderr records the hint as part of the PR URL.
const ghPin806FakeGhPRCreate = `case "$1 $2" in
  "issue view") echo "Issue title" ;;
  "pr list") ;;
  "pr create")
    if [ -n "${CREATE_FAIL:-}" ]; then echo "$CREATE_ERROR" >&2; exit 1; fi
    echo "$PR_URL_OUT"; printf '%s' "$AGENT_HINT" >&2 ;;
  *) echo "UNROUTED gh $*" >&2; exit 2 ;;
esac
`

const ghPin806FakeAfMailLedger = `case "$1 $2" in
  "mail send") printf '%s\n' "$@" >> "$STUB_DIR/af.ledger" ;;
  "remoteonly status") echo '{"state":"off"}' ;;
  *) echo "UNROUTED af $*" >&2; exit 2 ;;
esac
`

type ghPin806PRCreateRun struct {
	refRunResult
	dir, actor string
}

func ghPin806RunPRCreate(t *testing.T, path, stepID, actor string, vars map[string]string, extraEnv ...string) ghPin806PRCreateRun {
	t.Helper()
	desc := ghPin806StepDescription(t, path, stepID)
	script := ghPin806BlockContaining(t, desc, "gh pr create")
	for _, b := range fencedBlocks(desc) {
		if strings.Contains(b.body, `case "$PR_URL"`) && b.body != script {
			script += "\n" + b.body
			break
		}
	}
	script = formula.ExpandTemplateVars(script, vars)
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".designs", "9", "cross-review"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".designs", "9", "cross-review", "pr-body.md"), []byte("body\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fake := refFakeBin(t, map[string]string{"gh": ghPin806FakeGhPRCreate, "af": ghPin806FakeAfMailLedger})
	env := refEnv(dir, fake, append([]string{
		"STUB_DIR=" + dir, "AF_ROOT=" + dir, "AF_WORKTREE=" + dir, "AF_ACTOR=" + actor,
		"PR_URL_OUT=" + ghPin806PRURL, "AGENT_HINT=" + ghPin806AgentHint, "CREATE_ERROR=" + ghPin806CreateError,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
	}, extraEnv...)...)
	for _, args := range [][]string{{"init", "-q", "-b", "design-9"}, {"commit", "-q", "--allow-empty", "-m", "base"}} {
		if r := refRun(t, dir, env, "", append([]string{"git"}, args...)...); r.exit != 0 {
			t.Fatalf("git %v: %s", args, r.stderr)
		}
	}
	r := refRun(t, dir, env, "", "bash", "-c", script)
	if strings.Contains(r.stderr, "UNROUTED") {
		t.Fatalf("the block called a tool in a way the fakes do not model:\n%s", r.stderr)
	}
	return ghPin806PRCreateRun{refRunResult: r, dir: dir, actor: actor}
}

func (r ghPin806PRCreateRun) ledger(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(r.dir, ".agentfactory", "agents", r.actor, ".work", "formula-vars.env"))
	if err != nil {
		t.Fatalf("the step recorded no ledger: %v", err)
	}
	return string(b)
}

func (r ghPin806PRCreateRun) mail() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "af.ledger"))
	return string(b)
}

var ghPin806RecordedPRCreateSteps = []struct{ name, step string }{
	{"rapid-soldesign-plan", "commit-and-pr"},
	{"rapid-soldesign", "commit-and-pr"},
}

func TestGhPin806_PRCreateRecordsOnlyTheURLWhenGhPrintsTheAgentHint(t *testing.T) {
	for _, f := range ghPin806RecordedPRCreateSteps {
		for label, path := range ghPin806SourceAndInstalled(f.name) {
			t.Run(f.name+"/"+label, func(t *testing.T) {
				r := ghPin806RunPRCreate(t, path, f.step, f.name, map[string]string{"issue_uri": "https://github.com/o/r/issues/9", "orchestrator": "supervisor"})
				if r.exit != 0 {
					t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", r.exit, r.stdout, r.stderr)
				}
				if got, want := r.ledger(t), "pr_url="+ghPin806PRURL+"\n"; !strings.Contains(got, want) || strings.Contains(got, "hint") {
					t.Errorf("the ledger records %q, want the line %q and none of gh's stderr", got, want)
				}
				if m := r.mail(); m != "" {
					t.Errorf("a created PR escalated:\n%s", m)
				}
			})
		}
	}
}

func TestGhPin806_PRCreateFailureReasonReachesTheEscalation(t *testing.T) {
	for _, f := range ghPin806RecordedPRCreateSteps {
		for label, path := range ghPin806SourceAndInstalled(f.name) {
			t.Run(f.name+"/"+label, func(t *testing.T) {
				r := ghPin806RunPRCreate(t, path, f.step, f.name, map[string]string{"issue_uri": "https://github.com/o/r/issues/9", "orchestrator": "supervisor"}, "CREATE_FAIL=1")
				if r.exit == 0 {
					t.Errorf("a failed gh pr create let the step succeed\nstdout:\n%s", r.stdout)
				}
				if m := r.mail(); !strings.Contains(m, "ESCALATE") || !strings.Contains(m, ghPin806CreateError) {
					t.Errorf("the escalation does not carry gh's error %q:\n%s", ghPin806CreateError, m)
				}
				if !strings.Contains(r.stdout+r.stderr, ghPin806CreateError) {
					t.Errorf("gh's error is hidden from the agent\nstdout:\n%s\nstderr:\n%s", r.stdout, r.stderr)
				}
			})
		}
	}
}
