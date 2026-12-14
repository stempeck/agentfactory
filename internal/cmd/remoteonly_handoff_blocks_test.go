package cmd

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

const rhbBranch = "rhb-branch"

const rhbStateCommand = "af remoteonly status --json"

const (
	rhbStateOn    = `{"state":"on"}`
	rhbStateOff   = `{"state":"off"}`
	rhbStateError = `{"state":"error","error":"open .agentfactory/.remoteonly: permission denied"}`
)

// Unrouted calls are also appended to a file because the dispatch-impl block discards gh's stderr.
const rhbFakeAf = `case "$1 $2" in
  "remoteonly status") printf '%s\n' "$RHB_STATE_DOC" ;;
  "mail send") printf '%s\n' "$@" >> "$STUB_DIR/af.ledger" ;;
  *) echo "UNROUTED af $*" | tee -a "$STUB_DIR/unrouted" >&2; exit 2 ;;
esac
`

const rhbFakeGh = `case "$1 $2" in
  "pr list") ;;
  *) echo "UNROUTED gh $*" | tee -a "$STUB_DIR/unrouted" >&2; exit 2 ;;
esac
`

var rhbVars = map[string]string{
	"orchestrator": "supervisor",
	"impl_name":    "rhb-impl",
	"issue_uri":    "https://github.com/o/r/issues/9",
}

type rhbBlockKind int

const (
	rhbEscalation rhbBlockKind = iota
	rhbDispatchImpl
)

var rhbBlocks = []struct {
	name, formula, step string
	kind                rhbBlockKind
}{
	{"plan-commit-and-pr", "rapid-soldesign-plan", "commit-and-pr", rhbEscalation},
	{"soldesign-commit-and-pr", "rapid-soldesign", "commit-and-pr", rhbEscalation},
	{"plan-dispatch-impl", "rapid-soldesign-plan", "dispatch-impl", rhbDispatchImpl},
}

var rhbFileCounts = []struct {
	formula            string
	stateLines, create int
}{
	{"rapid-soldesign-plan", 2, 2},
	{"rapid-soldesign", 1, 2},
}

// The pre-edit escalation, captured from the blocks as they shipped before K14: with the state off
// the arm must keep sending exactly this mail.
func rhbEscalationMail(formulaName string) string {
	return "mail\nsend\nsupervisor\n-s\nESCALATE: PR creation failed in " + formulaName +
		"\n-m\ngh pr create did not return a URL:  " + ghPin806CreateError + "\n"
}

const rhbDispatchCritical = "CRITICAL: No PR URL available to hand to rhb-impl.\n"

const rhbDispatchMail = "mail\nsend\nsupervisor\n-s\nESCALATE: No PR URL for implementation-plan dispatch\n-m\n" +
	"No PR URL could be derived for branch " + rhbBranch + "; rhb-impl cannot be dispatched without it.\n"

// rhbBlock returns the K14 block of a step: for commit-and-pr the case block that follows the create
// block, for dispatch-impl the one block that holds the case.
func rhbBlock(t *testing.T, path, step string, kind rhbBlockKind) string {
	t.Helper()
	blocks := fencedBlocks(ghPin806StepDescription(t, path, step))
	if kind == rhbDispatchImpl {
		var found []string
		for _, b := range blocks {
			if strings.Contains(b.body, `case "$PR_URL"`) {
				found = append(found, b.body)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%s %s: %d fenced blocks hold case \"$PR_URL\", want 1", path, step, len(found))
		}
		return found[0]
	}
	create := -1
	for i, b := range blocks {
		if strings.Contains(b.body, "PR_URL=$(gh pr create") {
			create = i
			break
		}
	}
	if create < 0 {
		t.Fatalf("%s %s: no fenced block runs gh pr create", path, step)
	}
	for _, b := range blocks[create+1:] {
		if strings.Contains(b.body, `case "$PR_URL"`) {
			return b.body
		}
	}
	t.Fatalf("%s %s: no case \"$PR_URL\" block follows the create block", path, step)
	return ""
}

type rhbSetup struct {
	stateDoc string
	seedVars bool
	vars     string
	detached bool
}

type rhbRun struct {
	refRunResult
	dir, actor string
}

func rhbRunBlock(t *testing.T, block, actor string, s rhbSetup) rhbRun {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	work := filepath.Join(dir, ".agentfactory", "agents", actor, ".work")
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	// A stale create error from an earlier refused create, which the on arm must not escalate.
	if err := os.WriteFile(filepath.Join(work, "gh-pr-create.err"), []byte(ghPin806CreateError+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if s.seedVars {
		if err := os.WriteFile(filepath.Join(work, "formula-vars.env"), []byte(s.vars), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	fake := refFakeBin(t, map[string]string{"af": rhbFakeAf, "gh": rhbFakeGh})
	env := refEnv(dir, fake,
		"STUB_DIR="+dir, "AF_ROOT="+dir, "AF_WORKTREE="+dir, "AF_ACTOR="+actor, "RHB_STATE_DOC="+s.stateDoc,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
	)
	gitSteps := [][]string{{"init", "-q", "-b", rhbBranch}, {"commit", "-q", "--allow-empty", "-m", "base"}}
	if s.detached {
		gitSteps = append(gitSteps, []string{"switch", "-q", "--detach"})
	}
	for _, args := range gitSteps {
		if r := refRun(t, dir, env, "", append([]string{"git"}, args...)...); r.exit != 0 {
			t.Fatalf("git %v: %s", args, r.stderr)
		}
	}
	r := refRun(t, dir, env, "", "bash", "-c", formula.ExpandTemplateVars(block, rhbVars))
	if b, _ := os.ReadFile(filepath.Join(dir, "unrouted")); len(b) > 0 {
		t.Fatalf("the block called a tool in a way the fakes do not model:\n%s", b)
	}
	return rhbRun{refRunResult: r, dir: dir, actor: actor}
}

func (r rhbRun) mail() string {
	b, _ := os.ReadFile(filepath.Join(r.dir, "af.ledger"))
	return string(b)
}

func (r rhbRun) vars() (string, bool) {
	b, err := os.ReadFile(filepath.Join(r.dir, ".agentfactory", "agents", r.actor, ".work", "formula-vars.env"))
	return string(b), err == nil
}

func (r rhbRun) dump() string {
	return fmt.Sprintf("exit %d\nstdout:\n%s\nstderr:\n%s\nmail:\n%s", r.exit, r.stdout, r.stderr, r.mail())
}

func rhbLinesContaining(text, needle string) int {
	n := 0
	for _, ln := range strings.Split(text, "\n") {
		if strings.Contains(ln, needle) {
			n++
		}
	}
	return n
}

func rhbReadFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// rhbAssertEscalatedAsToday pins the escalation arm's whole observable tuple to its pre-edit value.
func rhbAssertEscalatedAsToday(t *testing.T, r rhbRun, formulaName string) {
	t.Helper()
	if r.exit != 1 || r.stdout != "" || r.stderr != ghPin806CreateError+"\n" || r.mail() != rhbEscalationMail(formulaName) {
		t.Errorf("the escalation changed: want exit 1, no stdout, stderr %q and mail %q, got\n%s",
			ghPin806CreateError+"\n", rhbEscalationMail(formulaName), r.dump())
	}
	if v, ok := r.vars(); ok {
		t.Errorf("an escalated block recorded a ledger: %q", v)
	}
}

func rhbAssertDispatchEscalatedAsToday(t *testing.T, r rhbRun) {
	t.Helper()
	if r.exit != 1 || r.stdout != rhbDispatchCritical || r.stderr != "" || r.mail() != rhbDispatchMail {
		t.Errorf("the dispatch-impl escalation changed: want exit 1, stdout %q, no stderr and mail %q, got\n%s",
			rhbDispatchCritical, rhbDispatchMail, r.dump())
	}
}

func TestRemoteonlyHandoffBlocks_RecordBranchWhenOn(t *testing.T) {
	for _, c := range rhbFileCounts {
		for label, path := range ghPin806SourceAndInstalled(c.formula) {
			t.Run("count/"+c.formula+"/"+label, func(t *testing.T) {
				if got := rhbLinesContaining(rhbReadFile(t, path), rhbStateCommand); got != c.stateLines {
					t.Errorf("%d lines hold %q, want %d (one state read per K14 block, none repeated in a comment or message)",
						got, rhbStateCommand, c.stateLines)
				}
			})
		}
	}
	for _, blk := range rhbBlocks {
		for label, path := range ghPin806SourceAndInstalled(blk.formula) {
			block := rhbBlock(t, path, blk.step, blk.kind)
			t.Run(blk.name+"/"+label+"/reads-state-once", func(t *testing.T) {
				if got := rhbLinesContaining(block, rhbStateCommand); got != 1 {
					t.Errorf("the block reads the state on %d lines, want exactly 1", got)
				}
			})
			if blk.kind == rhbDispatchImpl {
				t.Run(blk.name+"/"+label+"/keeps-branch", func(t *testing.T) {
					r := rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: rhbStateOn, seedVars: true, vars: "pr_url=" + rhbBranch + "\n"})
					if want := "Dispatching rhb-impl with PR_URL=" + rhbBranch + "\n"; r.exit != 0 || !strings.Contains(r.stdout, want) || r.mail() != "" {
						t.Errorf("with the state on, the recorded branch must reach the dispatch (want exit 0, stdout %q, no mail), got\n%s", want, r.dump())
					}
				})
				t.Run(blk.name+"/"+label+"/empty-ledger-escalates", func(t *testing.T) {
					rhbAssertDispatchEscalatedAsToday(t, rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: rhbStateOn, seedVars: true}))
				})
				continue
			}
			t.Run(blk.name+"/"+label+"/records-branch", func(t *testing.T) {
				r := rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: rhbStateOn})
				if r.exit != 0 || r.mail() != "" {
					t.Errorf("with the state on, the branch is the delivery: want exit 0 and no mail, got\n%s", r.dump())
				}
				if v, _ := r.vars(); v != "pr_url="+rhbBranch+"\n" {
					t.Errorf("the ledger holds %q, want %q (the arm must fall through to the ledger write)", v, "pr_url="+rhbBranch+"\n")
				}
				if !strings.Contains(r.stdout, rhbBranch) {
					t.Errorf("stdout does not name the branch %q:\n%s", rhbBranch, r.stdout)
				}
			})
			t.Run(blk.name+"/"+label+"/detached-escalates", func(t *testing.T) {
				rhbAssertEscalatedAsToday(t, rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: rhbStateOn, detached: true}), blk.formula)
			})
		}
	}
}

func TestRemoteonlyHandoffBlocks_UnchangedWhenOff(t *testing.T) {
	for _, c := range rhbFileCounts {
		for label, path := range ghPin806SourceAndInstalled(c.formula) {
			t.Run("count/"+c.formula+"/"+label, func(t *testing.T) {
				if got := rhbLinesContaining(rhbReadFile(t, path), "gh pr create"); got != c.create {
					t.Errorf("%d lines hold %q, want %d (K14 adds no create line)", got, "gh pr create", c.create)
				}
				if fin := ghPin806StepDescription(t, path, "finalize"); strings.Contains(fin, "remoteonly") {
					t.Errorf("the finalize step reads remoteonly; that block is out of K14's scope")
				}
			})
		}
	}
	states := map[string]string{"off": rhbStateOff, "error": rhbStateError}
	for _, blk := range rhbBlocks {
		for label, path := range ghPin806SourceAndInstalled(blk.formula) {
			block := rhbBlock(t, path, blk.step, blk.kind)
			t.Run(blk.name+"/"+label+"/text", func(t *testing.T) {
				if !strings.Contains(block, `case "$PR_URL" in`) {
					t.Errorf("the block lost the literal case \"$PR_URL\" in that TestGhPin806 discovers it by")
				}
				if strings.Contains(block, "exit 0") {
					t.Errorf("the block holds an exit 0, which would skip the ledger write after esac:\n%s", block)
				}
			})
			for stateName, doc := range states {
				if blk.kind == rhbDispatchImpl {
					t.Run(blk.name+"/"+label+"/"+stateName+"/non-url-escalates", func(t *testing.T) {
						rhbAssertDispatchEscalatedAsToday(t, rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: doc, seedVars: true, vars: "pr_url=" + rhbBranch + "\n"}))
					})
					t.Run(blk.name+"/"+label+"/"+stateName+"/url-dispatches", func(t *testing.T) {
						r := rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: doc, seedVars: true, vars: "pr_url=" + ghPin806PRURL + "\n"})
						if want := "Dispatching rhb-impl with PR_URL=" + ghPin806PRURL + "\n"; r.exit != 0 || r.stdout != want || r.mail() != "" {
							t.Errorf("a recorded PR URL must dispatch unchanged (want exit 0, stdout %q, no mail), got\n%s", want, r.dump())
						}
					})
					continue
				}
				t.Run(blk.name+"/"+label+"/"+stateName+"/escalates", func(t *testing.T) {
					rhbAssertEscalatedAsToday(t, rhbRunBlock(t, block, blk.formula, rhbSetup{stateDoc: doc}), blk.formula)
				})
			}
		}
	}
}

// The tables above choose which blocks get executed, so every shipped formula is read here: a formula that
// starts reading the state without being listed would otherwise ship with its block never run.
func TestRemoteonlyHandoffBlocks_EveryStateReaderIsListed(t *testing.T) {
	counted := map[string]int{}
	for _, c := range rhbFileCounts {
		counted[c.formula] = c.stateLines
	}
	listed := map[string]int{}
	for _, b := range rhbBlocks {
		listed[b.formula]++
	}
	copies := map[string]map[string]string{
		"source":    rhbEmbeddedFormulaTexts(t),
		"installed": rhbDiskFormulaTexts(t, filepath.Join("..", "..", ".agentfactory", "store", "formulas")),
	}
	for label, texts := range copies {
		for name, text := range texts {
			got := rhbLinesContaining(text, rhbStateCommand)
			if got != counted[name] || got != listed[name] {
				t.Errorf("%s %s: %d lines hold %q, but rhbFileCounts expects %d and rhbBlocks lists %d blocks; add its blocks to rhbBlocks and its count to rhbFileCounts",
					label, name, got, rhbStateCommand, counted[name], listed[name])
			}
		}
		for _, names := range []map[string]int{counted, listed} {
			for name := range names {
				if _, ok := texts[name]; !ok {
					t.Errorf("%s: %s is in the tables but not among the shipped formulas", label, name)
				}
			}
		}
	}
}

func rhbEmbeddedFormulaTexts(t *testing.T) map[string]string {
	t.Helper()
	entries, err := formulasFS.ReadDir(formulaEmbedDir)
	if err != nil {
		t.Fatalf("read embedded %s: %v", formulaEmbedDir, err)
	}
	texts := map[string]string{}
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".toml" {
			continue
		}
		data, err := formulasFS.ReadFile(filepath.Join(formulaEmbedDir, e.Name()))
		if err != nil {
			t.Fatalf("read embedded formula %s: %v", e.Name(), err)
		}
		texts[strings.TrimSuffix(e.Name(), ".formula.toml")] = string(data)
	}
	if len(texts) == 0 {
		t.Fatalf("no embedded formulas under %s; the test would be vacuous", formulaEmbedDir)
	}
	return texts
}

func rhbDiskFormulaTexts(t *testing.T, dir string) map[string]string {
	t.Helper()
	texts := map[string]string{}
	for _, name := range listFormulas(t, dir) {
		texts[strings.TrimSuffix(name, ".formula.toml")] = rhbReadFile(t, filepath.Join(dir, name))
	}
	if len(texts) == 0 {
		t.Fatalf("no formulas under %s; the test would be vacuous", dir)
	}
	return texts
}
