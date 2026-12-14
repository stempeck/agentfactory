//go:build !integration

package cmd

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	rpnHookPayload     = `{"session_id":"sess-golden","source":"startup"}`
	rpnFormulaTitle    = "rpn-golden-formula"
	rpnGoldenStepTitle = "Open the pull request"
	rpnGoldenStepDesc  = "Push the branch, then run `gh pr create --fill` to open it."

	rpnNoticeHeading  = "## Delivery mode: remoteonly"
	rpnStepHeading    = "### Current Step Instructions"
	rpnDirectiveEnd   = "3. Begin autonomous execution\n\n"
	rpnNoticeDDBytes  = 933
	rpnNoticeDDSHA256 = "81bb39fe0920dd7fb7f1544849433dd6d271ee5429fb297f47e9f8752f2669c8"

	rpnNoticeConditionalPush = "- Do not open a pull request. Where this step would open one, push instead:"
	rpnNoticeNoPushStands    = "A step that says not to push still does not push."
	rpnNoPushStepTitle       = "Set up the review branch"
	rpnNoPushStepDesc        = "Check the pull request out with `git checkout -b review/pr-7` (local only, never pushed). Do NOT push."
	rpnReviewFormulaPath     = "install_formulas/fable-review.formula.toml"
)

var (
	rpnPidRE     = regexp.MustCompile(`pid:\d+`)
	rpnSessionRE = regexp.MustCompile(`session:[^\s"\\]+`)
)

// rpnMask hides exactly what differs between two runs of the same fixture (P2-3): the temporary
// factory root (which also covers the agent work dir beneath it), the pid and the session id.
// The root goes first because a temp-dir name can carry digits the pid pattern would otherwise eat.
func rpnMask(out string, roots ...string) string {
	for _, r := range roots {
		if real, err := filepath.EvalSymlinks(r); err == nil && real != r {
			out = strings.ReplaceAll(out, real, "<ROOT>")
		}
		out = strings.ReplaceAll(out, r, "<ROOT>")
	}
	out = rpnPidRE.ReplaceAllString(out, "pid:<PID>")
	return rpnSessionRE.ReplaceAllString(out, "session:<SESSION>")
}

// rpnTestdataDir must be called before any fixture chdirs away from the package directory.
func rpnTestdataDir(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(wd, "testdata")
}

// rpnPinPath puts recording git and gh stubs first on a PATH that otherwise holds only /usr/bin:/bin,
// so the command pre-flight answers the same on every host and every git/gh invocation is visible.
// git fails rather than running the real binary: a temp dir that happened to sit inside a repository
// would otherwise put that repository's branch into the output.
func rpnPinPath(t *testing.T) string {
	t.Helper()
	record := filepath.Join(t.TempDir(), "invocations")
	bin := refFakeBin(t, map[string]string{
		"git": `echo "git $*" >> "$RPN_RECORD"` + "\nexit 128\n",
		"gh":  `echo "gh $*" >> "$RPN_RECORD"` + "\nexit 0\n",
	})
	t.Setenv("RPN_RECORD", record)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return record
}

// rpnEnterAgent moves into the agent dir and proves af prime will resolve the temp factory, never the
// live one the test binary's own cwd sits inside.
func rpnEnterAgent(t *testing.T, root, agentDir string) {
	t.Helper()
	t.Chdir(agentDir)
	t.Setenv("AF_ROOT", "")
	t.Setenv("AF_ROLE", "")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := resolveInvokerRoot(wd); err != nil || got != root {
		t.Fatalf("fixture would resolve %q (err %v), want the temp factory %q", got, err, root)
	}
}

// rpnPRStepFixture is one agent hooked to a one-step formula whose step is the given title and
// description. It returns the factory root, the agent dir and the git/gh invocation record.
func rpnPRStepFixture(t *testing.T, title, desc string) (string, string, string) {
	t.Helper()
	root, agentDir := setupFactoryFixture(t, "manager")
	store := installMemStore(t)
	ctx := t.Context()
	epic, err := store.Create(ctx, issuestore.CreateParams{
		Title: rpnFormulaTitle, Type: issuestore.TypeEpic,
		Labels: []string{"formula-instance"}, Assignee: "manager",
	})
	if err != nil {
		t.Fatalf("seed epic: %v", err)
	}
	if _, err := store.Create(ctx, issuestore.CreateParams{
		Title: title, Parent: epic.ID, Type: issuestore.TypeTask, Description: desc,
		Labels: []string{"formula-step", stepIDLabelPrefix + "s1"}, Assignee: "manager",
	}); err != nil {
		t.Fatalf("seed step: %v", err)
	}
	writeRuntimeFile(t, agentDir, "hooked_formula", epic.ID)
	record := rpnPinPath(t)
	rpnEnterAgent(t, root, agentDir)
	return root, agentDir, record
}

// rpnNoFormulaFixture is primeSurfaceFixture (no formula hooked) with the root it does not return.
func rpnNoFormulaFixture(t *testing.T) (string, string, string) {
	t.Helper()
	primeSurfaceFixture(t)
	agentDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(agentDir)))
	record := rpnPinPath(t)
	rpnEnterAgent(t, root, agentDir)
	return root, agentDir, record
}

type rpnFixtureFn func(t *testing.T) (root, agentDir, record string)

func rpnPRStep(title, desc string) rpnFixtureFn {
	return func(t *testing.T) (string, string, string) { return rpnPRStepFixture(t, title, desc) }
}

// rpnClosedFormulaFixture hooks a formula whose only step is closed: readHookedFormulaID is non-empty
// while no step is primed (P2:F3).
func rpnClosedFormulaFixture(t *testing.T) (string, string, string) {
	t.Helper()
	root, agentDir, record := rpnPRStepFixture(t, rpnGoldenStepTitle, rpnGoldenStepDesc)
	store, err := newIssueStore(agentDir, "")
	if err != nil {
		t.Fatal(err)
	}
	steps, err := store.List(t.Context(), issuestore.Filter{Parent: readHookedFormulaID(agentDir)})
	if err != nil || len(steps) != 1 {
		t.Fatalf("listing the fixture's steps: %v (%d steps)", err, len(steps))
	}
	if err := store.Close(t.Context(), steps[0].ID, "done"); err != nil {
		t.Fatal(err)
	}
	return root, agentDir, record
}

func rpnSetMode(t *testing.T, root, mode string) {
	t.Helper()
	switch mode {
	case "absent":
	case "unreadable":
		roMkdirState(t, root)
	default:
		roWriteState(t, root, mode+"\n")
	}
}

type rpnResult struct {
	root, agentDir string
	raw            string
	context        string // the decoded additionalContext in hook mode, the raw output in plain mode
	masked         string // context, masked
	maskedRaw      string
	invocations    []string
	stepPrimed     string
}

// rpnRun primes a fresh fixture once. Every comparison uses a fresh fixture per side because a plain
// prime leaves a checkpoint, a prime count and a session id behind that change the next prime's bytes.
func rpnRun(t *testing.T, fx rpnFixtureFn, mode string, hook, worktree bool) rpnResult {
	t.Helper()
	root, agentDir, record := fx(t)
	if worktree {
		writeRuntimeFile(t, agentDir, "worktree_id", "wt-rpn")
	}
	rpnSetMode(t, root, mode)

	r := rpnResult{root: root, agentDir: agentDir}
	if hook {
		r.raw = primeHookCapturing(t, rpnHookPayload)
		r.context = decodeAdditionalContext(t, r.raw)
	} else {
		r.raw = runPrimeCapturing(t)
		r.context = r.raw
	}
	r.masked = rpnMask(r.context, root)
	r.maskedRaw = rpnMask(r.raw, root)
	if data, err := os.ReadFile(record); err == nil {
		r.invocations = strings.Split(strings.TrimRight(rpnMask(string(data), root), "\n"), "\n")
	}
	if data, err := os.ReadFile(filepath.Join(agentDir, ".runtime", "step_primed")); err == nil {
		r.stepPrimed = string(data)
	}
	return r
}

func rpnModeName(hook bool) string {
	if hook {
		return "hook"
	}
	return "plain"
}

// rpnRequireNoticeOnce fails unless the prime carried the notice exactly once.
func rpnRequireNoticeOnce(t *testing.T, out string) int {
	t.Helper()
	if n := strings.Count(out, rpnNoticeHeading+"\n"); n != 1 {
		t.Fatalf("the remote-only notice heading %q appears %d times, want 1:\n%s", rpnNoticeHeading, n, out)
	}
	if remoteonlyNotice == "" {
		t.Fatal("remoteonlyNotice is empty")
	}
	if n := strings.Count(out, remoteonlyNotice); n != 1 {
		t.Fatalf("remoteonlyNotice appears %d times, want 1:\n%s", n, out)
	}
	return strings.Index(out, remoteonlyNotice)
}

func TestPrimeRemoteonlyNotice_AbovePullRequestStep(t *testing.T) {
	cases := []struct{ name, title, desc string }{
		{"title only", "Open the pull request", "Run make test."},
		{"description only", "Inspect the change", "Read it with `gh pr view 7` first."},
		{"PRs", "Triage the queue", "Close stale PRs older than a week."},
	}
	for _, c := range cases {
		if !remoteonlyPRRE.MatchString(c.title) && !remoteonlyPRRE.MatchString(c.desc) {
			t.Fatalf("case %q matches no pull-request expression; it would pin nothing", c.name)
		}
		for _, hook := range []bool{false, true} {
			t.Run(c.name+"/"+rpnModeName(hook), func(t *testing.T) {
				on := rpnRun(t, rpnPRStep(c.title, c.desc), "on", hook, false)
				off := rpnRun(t, rpnPRStep(c.title, c.desc), "off", hook, false)

				at := rpnRequireNoticeOnce(t, on.context)
				status := strings.Index(on.context, "**Status:** ready\n")
				heading := strings.Index(on.context, rpnStepHeading)
				if status < 0 || heading < 0 {
					t.Fatalf("the step was not primed (status %d, heading %d):\n%s", status, heading, on.context)
				}
				end := at + len(remoteonlyNotice)
				if at < status || end > heading {
					t.Fatalf("the notice (bytes %d-%d) is not between **Status:** ready (%d) and %q (%d):\n%s",
						at, end, status, rpnStepHeading, heading, on.context)
				}
				if gap := on.context[end:heading]; gap != "\n" {
					t.Errorf("between the notice and %q: %q, want one blank line (D12)", rpnStepHeading, gap)
				}
				if hook && !strings.Contains(on.raw, "<that branch>") {
					t.Errorf("hook stdout escapes the notice's <that branch> (SetEscapeHTML must stay false, P2:F5):\n%s", on.raw)
				}
				if on.stepPrimed == "" || on.stepPrimed != off.stepPrimed {
					t.Errorf(".runtime/step_primed with the mode on %q, off %q: the notice must not reach the primed marker",
						on.stepPrimed, off.stepPrimed)
				}
			})
		}
	}
}

func TestPrimeRemoteonlyNotice_NoFormulaSessionIncludingSlimmed(t *testing.T) {
	for _, hook := range []bool{false, true} {
		t.Run("no formula/"+rpnModeName(hook), func(t *testing.T) {
			r := rpnRun(t, rpnNoFormulaFixture, "on", hook, false)
			at := rpnRequireNoticeOnce(t, r.context)
			directive := strings.Index(r.context, "## Startup Directive")
			if directive < 0 || at < directive {
				t.Errorf("the notice (%d) is not after the startup directive (%d):\n%s", at, directive, r.context)
			}
			if !strings.Contains(r.context, rpnDirectiveEnd+remoteonlyNotice+"\n") {
				t.Errorf("the notice and one blank line must follow the startup directive block directly (D14):\n%s", r.context)
			}
		})
	}

	t.Run("slimmed re-prime", func(t *testing.T) {
		root, agentDir := t1t12_armedSurfaceFixture(t)
		rpnPinPath(t)
		rpnEnterAgent(t, root, agentDir)
		rpnSetMode(t, root, "on")

		first := runPrimeCapturing(t)
		second := runPrimeCapturing(t)
		if !strings.Contains(first, "## Startup Directive") || strings.Contains(second, "## Startup Directive") {
			t.Fatalf("control: the second plain prime with the arm on must be the slimmed path (no startup directive)")
		}
		rpnRequireNoticeOnce(t, first)
		rpnRequireNoticeOnce(t, second)
	})

	for _, hook := range []bool{false, true} {
		t.Run("hooked formula with every step closed/"+rpnModeName(hook), func(t *testing.T) {
			on := rpnRun(t, rpnClosedFormulaFixture, "on", hook, false)
			absent := rpnRun(t, rpnClosedFormulaFixture, "absent", hook, false)
			if !strings.Contains(on.context, "**Status:** all_complete") {
				t.Fatalf("control: the fixture must hook a formula with no primable step:\n%s", on.context)
			}
			if strings.Contains(on.context, rpnNoticeHeading) {
				t.Errorf("a hooked formula with no primed step is not a no-formula session; no notice (P2:F3):\n%s", on.context)
			}
			if on.maskedRaw != absent.maskedRaw {
				t.Errorf("mode on changed the prime of a hooked, all-complete formula:\non:\n%s\nabsent:\n%s", on.maskedRaw, absent.maskedRaw)
			}
		})
	}
}

func TestPrimeRemoteonlyNotice_AbsentForStepWithoutPullRequest(t *testing.T) {
	cases := []struct{ title, desc string }{
		{"Run the unit tests", "Run make test."},
		{"Print the report", "Print the report to the terminal."},
	}
	for _, c := range cases {
		if remoteonlyPRRE.MatchString(c.title) || remoteonlyPRRE.MatchString(c.desc) {
			t.Fatalf("case %q matches the pull-request expression; it is not a negative case", c.title)
		}
		for _, hook := range []bool{false, true} {
			t.Run(c.title+"/"+rpnModeName(hook), func(t *testing.T) {
				on := rpnRun(t, rpnPRStep(c.title, c.desc), "on", hook, false)
				absent := rpnRun(t, rpnPRStep(c.title, c.desc), "absent", hook, false)
				if !strings.Contains(on.context, "**Status:** ready") {
					t.Fatalf("control: the step was not primed:\n%s", on.context)
				}
				if strings.Contains(on.context, rpnNoticeHeading) {
					t.Errorf("a step that does not mention a pull request carries the notice:\n%s", on.context)
				}
				if on.maskedRaw != absent.maskedRaw {
					t.Errorf("mode on changed the prime of a step without a pull request:\non:\n%s\nabsent:\n%s", on.maskedRaw, absent.maskedRaw)
				}
			})
		}
	}
}

func TestPrimeRemoteonly_ByteIdenticalWithoutStateFile(t *testing.T) {
	testdata := rpnTestdataDir(t)
	fixtures := []struct {
		name string
		fx   rpnFixtureFn
		// insertAt is where the notice and its blank line go in the mode-off context.
		insertAt func(t *testing.T, without string) int
	}{
		{"prstep", rpnPRStep(rpnGoldenStepTitle, rpnGoldenStepDesc), func(t *testing.T, without string) int {
			i := strings.Index(without, rpnStepHeading)
			if i < 0 {
				t.Fatalf("control: no %q in the mode-off prime:\n%s", rpnStepHeading, without)
			}
			return i
		}},
		{"noformula", rpnNoFormulaFixture, func(t *testing.T, without string) int {
			i := strings.Index(without, rpnDirectiveEnd)
			if i < 0 {
				t.Fatalf("control: no startup directive in the mode-off prime:\n%s", without)
			}
			return i + len(rpnDirectiveEnd)
		}},
	}

	for _, f := range fixtures {
		for _, hook := range []bool{false, true} {
			golden := filepath.Join(testdata, fmt.Sprintf("prime_remoteonly_%s_%s.golden", f.name, rpnModeName(hook)))
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("reading golden: %v", err)
			}

			for _, mode := range []string{"absent", "off", "unreadable"} {
				t.Run(fmt.Sprintf("golden/%s/%s/%s", f.name, rpnModeName(hook), mode), func(t *testing.T) {
					got := rpnRun(t, f.fx, mode, hook, false).maskedRaw
					if got != string(want) {
						t.Errorf("prime with the state %s differs from %s, captured before the notice existed:\ngot:\n%s\nwant:\n%s",
							mode, filepath.Base(golden), got, want)
					}
				})
			}

			t.Run(fmt.Sprintf("in build/%s/%s", f.name, rpnModeName(hook)), func(t *testing.T) {
				with := rpnRun(t, f.fx, "on", hook, false).masked
				without := rpnRun(t, f.fx, "absent", hook, false).masked
				if with == without {
					t.Fatalf("mode on changed nothing; the notice is missing:\n%s", with)
				}
				i := f.insertAt(t, without)
				if want := without[:i] + remoteonlyNotice + "\n" + without[i:]; with != want {
					t.Errorf("mode on must add exactly the notice and one blank line at byte %d (D12/D14):\ngot:\n%s\nwant:\n%s", i, with, want)
				}
			})

			t.Run(fmt.Sprintf("git and gh invocations/%s/%s", f.name, rpnModeName(hook)), func(t *testing.T) {
				on := rpnRun(t, f.fx, "on", hook, true)
				absent := rpnRun(t, f.fx, "absent", hook, true)
				if len(absent.invocations) == 0 || !strings.Contains(strings.Join(absent.invocations, "\n"), "rev-parse --abbrev-ref HEAD") {
					t.Fatalf("control: with a worktree id prime must run git for the worktree block; recorded %q", absent.invocations)
				}
				if strings.Join(on.invocations, "\n") != strings.Join(absent.invocations, "\n") {
					t.Errorf("the notice added git/gh invocations (P2-5):\non:     %q\nabsent: %q", on.invocations, absent.invocations)
				}
			})
		}
	}
}

func TestRemoteonlyNoticeUnderCap(t *testing.T) {
	if remoteonlyNoticeBytes != 1024 {
		t.Errorf("remoteonlyNoticeBytes = %d, want 1024 (RL-22)", remoteonlyNoticeBytes)
	}
	if startupPrimeHookBytes != 1024 {
		t.Errorf("startupPrimeHookBytes = %d, want 1024: the notice gets its own budget, the base one does not move (D6)", startupPrimeHookBytes)
	}
	if len(remoteonlyNotice) >= remoteonlyNoticeBytes {
		t.Errorf("remoteonlyNotice is %d bytes, not under %d", len(remoteonlyNotice), remoteonlyNoticeBytes)
	}
	if len(remoteonlyNotice) != rpnNoticeDDBytes {
		t.Errorf("remoteonlyNotice is %d bytes, want %d (the design text, verbatim)", len(remoteonlyNotice), rpnNoticeDDBytes)
	}
	if sum := fmt.Sprintf("%x", sha256.Sum256([]byte(remoteonlyNotice))); sum != rpnNoticeDDSHA256 {
		t.Errorf("remoteonlyNotice sha256 = %s, want %s (the design text, verbatim)", sum, rpnNoticeDDSHA256)
	}
	if !strings.Contains(remoteonlyNotice, "af remoteonly status") {
		t.Errorf("the notice must tell the agent how to read the mode: no `af remoteonly status` in %q", remoteonlyNotice)
	}
	if strings.Contains(remoteonlyNotice, ".remoteonly") {
		t.Errorf("the notice names the state file: %q", remoteonlyNotice)
	}
}

// The notice prints above every step that mentions a pull request, review steps that must never
// push included, so its push only replaces the pull request a step would have opened.
func TestRemoteonlyNotice_PushesOnlyWhereAPullRequestWouldOpen(t *testing.T) {
	bullet := rpnNoticeFirstBullet(t)
	pushes, conditional := strings.CutPrefix(bullet, rpnNoticeConditionalPush)
	if !conditional {
		t.Errorf("the first bullet must open with %q, keeping \"Do not open a pull request.\" unconditional and the push behind it:\n%s",
			rpnNoticeConditionalPush, bullet)
	}
	for _, push := range []string{"git push origin HEAD:<that branch>", "git push -u origin HEAD"} {
		if !strings.Contains(pushes, push) {
			t.Errorf("the first bullet does not carry %q after its condition:\n%s", push, bullet)
		}
	}
	for _, line := range strings.Split(remoteonlyNotice, "\n") {
		if line != bullet && strings.Contains(line, "git push") {
			t.Errorf("a push instruction outside the conditional bullet: %q", line)
		}
	}
	if !strings.Contains(remoteonlyNotice, rpnNoticeNoPushStands) {
		t.Errorf("the notice must leave a step that forbids pushing in charge (%q):\n%s", rpnNoticeNoPushStands, remoteonlyNotice)
	}

	if !remoteonlyPRRE.MatchString(rpnNoPushStepDesc) {
		t.Fatalf("the no-push step %q matches no pull-request expression; the notice would not print above it", rpnNoPushStepDesc)
	}
	for _, hook := range []bool{false, true} {
		t.Run("above a step that must not push/"+rpnModeName(hook), func(t *testing.T) {
			r := rpnRun(t, rpnPRStep(rpnNoPushStepTitle, rpnNoPushStepDesc), "on", hook, false)
			rpnRequireNoticeOnce(t, r.context)
			if !strings.Contains(r.context, rpnNoPushStepDesc) {
				t.Fatalf("control: the step's own no-push instruction was not primed:\n%s", r.context)
			}
			for _, want := range []string{"\n" + rpnNoticeConditionalPush, rpnNoticeNoPushStands} {
				if !strings.Contains(r.context, want) {
					t.Errorf("the agent primed for a step that must not push is not shown %q:\n%s", want, r.context)
				}
			}
		})
	}
}

func rpnNoticeFirstBullet(t *testing.T) string {
	t.Helper()
	for _, line := range strings.Split(remoteonlyNotice, "\n") {
		if strings.HasPrefix(line, "- ") {
			return line
		}
	}
	t.Fatalf("the notice has no bullet:\n%s", remoteonlyNotice)
	return ""
}

// The modelled step above cannot notice an edit to the shipped review formula, so its two steps that
// mention a pull request and forbid pushing are primed as sling would create them.
func TestPrimeRemoteonlyNotice_ShippedReviewStepsThatMustNotPush(t *testing.T) {
	f, err := formula.ParseFile(rpnReviewFormulaPath)
	if err != nil {
		t.Fatalf("parsing the shipped review formula: %v", err)
	}
	steps := []struct{ id, noPush string }{
		{"branch-setup", "never pushed"},
		{"cleanup-workspace", "Do NOT push"},
	}
	for _, s := range steps {
		title, desc := stepInfo(f, s.id)
		if f.GetStep(s.id) == nil || !strings.Contains(desc, s.noPush) {
			t.Fatalf("%s has no step %q saying %q; re-point this test at the steps that must not push", rpnReviewFormulaPath, s.id, s.noPush)
		}
		if !remoteonlyPRRE.MatchString(title) && !remoteonlyPRRE.MatchString(desc) {
			t.Fatalf("step %q matches no pull-request expression; the notice would not print above it", s.id)
		}
		step := rpnPRStep("Step: "+title, desc)

		for _, hook := range []bool{false, true} {
			t.Run(s.id+"/on/"+rpnModeName(hook), func(t *testing.T) {
				r := rpnRun(t, step, "on", hook, false)
				at := rpnRequireNoticeOnce(t, r.context)
				end := at + len(remoteonlyNotice)
				if !strings.Contains(r.context[end:], s.noPush) {
					t.Fatalf("control: the step's own %q was not primed below the notice:\n%s", s.noPush, r.context)
				}
				pushes := 0
				for _, line := range strings.Split(r.context[at:end], "\n") {
					if !strings.Contains(line, "git push") {
						continue
					}
					pushes++
					if !strings.HasPrefix(line, rpnNoticeConditionalPush) {
						t.Errorf("the notice primed above %q pushes without the condition %q: %q", s.id, rpnNoticeConditionalPush, line)
					}
				}
				if pushes == 0 {
					t.Errorf("control: the notice primed above %q carries no git push:\n%s", s.id, r.context[at:end])
				}
				if !strings.Contains(r.context, rpnNoticeNoPushStands) {
					t.Errorf("the agent primed for %q is not shown %q:\n%s", s.id, rpnNoticeNoPushStands, r.context)
				}
			})

			t.Run(s.id+"/off/"+rpnModeName(hook), func(t *testing.T) {
				off := rpnRun(t, step, "off", hook, false)
				absent := rpnRun(t, step, "absent", hook, false)
				if !strings.Contains(off.context, s.noPush) {
					t.Fatalf("control: the step's own %q was not primed:\n%s", s.noPush, off.context)
				}
				for mode, r := range map[string]rpnResult{"off": off, "absent": absent} {
					if strings.Contains(r.context, rpnNoticeHeading) {
						t.Errorf("with the state %s the prime of %q carries the notice:\n%s", mode, s.id, r.context)
					}
				}
				if off.maskedRaw != absent.maskedRaw {
					t.Errorf("mode off changed the prime of %q:\noff:\n%s\nabsent:\n%s", s.id, off.maskedRaw, absent.maskedRaw)
				}
			})
		}
	}
}

func TestPrimeHookHeader_UnderBudgetWithRemoteonly(t *testing.T) {
	root, _, _ := rpnNoFormulaFixture(t)
	rpnSetMode(t, root, "on")

	const budget = startupPrimeHookBytes + remoteonlyNoticeBytes
	stdout := primeHookCapturing(t, `{"session_id":"sess-budget","source":"startup"}`)

	if len(stdout) == 0 {
		t.Fatal("hook mode emitted nothing")
	}
	if len(stdout) > budget {
		t.Errorf("hook-mode stdout with the mode on is %d bytes, over the %d-byte budget:\n%s", len(stdout), budget, stdout)
	}
	rpnRequireNoticeOnce(t, decodeAdditionalContext(t, stdout))
}

// TestPrimeRemoteonly_NoticeNeverPersisted is D11 (RL-25): the notice is rendered from the state at the
// moment of the prime and never cached or written anywhere a later read could serve it from.
func TestPrimeRemoteonly_NoticeNeverPersisted(t *testing.T) {
	for _, hook := range []bool{false, true} {
		t.Run(rpnModeName(hook), func(t *testing.T) {
			r := rpnRun(t, rpnPRStep(rpnGoldenStepTitle, rpnGoldenStepDesc), "on", hook, false)
			rpnRequireNoticeOnce(t, r.context)
			if r.stepPrimed == "" {
				t.Fatalf("control: the prime wrote no .runtime/step_primed")
			}

			err := filepath.WalkDir(r.root, func(path string, d os.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := os.ReadFile(path)
				if err != nil {
					return err
				}
				if strings.Contains(string(data), rpnNoticeHeading) {
					t.Errorf("%s holds the notice after a prime with the mode on", path)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("walking the factory: %v", err)
			}

			store, err := newIssueStore(r.agentDir, "")
			if err != nil {
				t.Fatal(err)
			}
			beads, err := store.List(t.Context(), issuestore.Filter{IncludeAllAgents: true, IncludeClosed: true})
			if err != nil || len(beads) == 0 {
				t.Fatalf("control: listing the fixture's beads: %v (%d beads)", err, len(beads))
			}
			for _, b := range beads {
				data, err := json.Marshal(b)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), rpnNoticeHeading) {
					t.Errorf("bead %s holds the notice after a prime with the mode on: %s", b.ID, data)
				}
			}
		})
	}
}

// TestPrimeAll_RemoteonlyNoticePerAgent covers the fan-out consumer: from the factory root every
// provisioned agent is primed in turn, each is a no-formula session, and each gets the notice once,
// counted in that agent's own recorded prime cost (P2:F8).
func TestPrimeAll_RemoteonlyNoticePerAgent(t *testing.T) {
	root := setupTestFactoryForPrime(t)
	installMemStore(t)
	rpnPinPath(t)
	t.Chdir(root)
	t.Setenv("AF_ROOT", "")
	t.Setenv("AF_ROLE", "")
	if got, err := resolveInvokerRoot(root); err != nil || got != root {
		t.Fatalf("fixture would resolve %q (err %v), want the temp factory %q", got, err, root)
	}
	if err := os.WriteFile(telemetryGateFile(root), []byte("on\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rpnSetMode(t, root, "on")

	out := runPrimeCapturing(t)

	const header = "[AGENT FACTORY] role:"
	chunks := strings.Split(out, header)[1:]
	if len(chunks) != 2 {
		t.Fatalf("control: want one prime per provisioned agent (2), got %d:\n%s", len(chunks), out)
	}
	for _, chunk := range chunks {
		chunk = header + chunk
		agent, _, _ := strings.Cut(strings.TrimPrefix(chunk, header), " ")
		t.Run(agent, func(t *testing.T) {
			rpnRequireNoticeOnce(t, chunk)
			data, err := os.ReadFile(primeCostPath(root, agent))
			if err != nil {
				t.Fatalf("control: no prime cost recorded for %s: %v", agent, err)
			}
			var rec primeCostRecord
			if err := json.Unmarshal(data, &rec); err != nil {
				t.Fatal(err)
			}
			if rec.Bytes != int64(len(chunk)) {
				t.Errorf("%s's recorded prime cost is %d bytes, its prime printed %d: the notice must go through the cost writer",
					agent, rec.Bytes, len(chunk))
			}
		})
	}
}

// TestPrimeRemoteonly_OutputFormulaContextDirectCallPrintsNoNotice pins D15 (RL-25): the mode is read
// once in primeAgent and handed to the step writer, so outputFormulaContext, whose signature and
// callers are kept, prints today's bytes whatever the state file says.
func TestPrimeRemoteonly_OutputFormulaContextDirectCallPrintsNoNotice(t *testing.T) {
	direct := func(mode string) (string, *primedStep, string) {
		root, agentDir, _ := rpnPRStepFixture(t, rpnGoldenStepTitle, rpnGoldenStepDesc)
		rpnSetMode(t, root, mode)
		var buf strings.Builder
		primed := outputFormulaContext(t.Context(), &buf, agentDir)
		return rpnMask(buf.String(), root), primed, agentDir
	}

	on, primed, agentDir := direct("on")
	absent, _, _ := direct("absent")
	if primed == nil || !strings.Contains(on, rpnStepHeading) {
		t.Fatalf("a direct call with the mode on must still prime the step (primed %v):\n%s", primed, on)
	}
	if _, err := os.Stat(filepath.Join(agentDir, ".runtime", "step_primed")); err != nil {
		t.Errorf("a direct call with the mode on wrote no step_primed: %v", err)
	}
	if strings.Contains(on, rpnNoticeHeading) {
		t.Errorf("outputFormulaContext printed the notice on its own; only primeAgent reads the mode:\n%s", on)
	}
	if on != absent {
		t.Errorf("a direct call's bytes depend on the state file:\non:\n%s\nabsent:\n%s", on, absent)
	}

	root, agentDir, _ := rpnPRStepFixture(t, rpnGoldenStepTitle, rpnGoldenStepDesc)
	rpnSetMode(t, root, "on")
	var buf strings.Builder
	if _, err := primeAgent(t.Context(), &buf, root, "manager", agentDir); err != nil {
		t.Fatalf("primeAgent: %v", err)
	}
	rpnRequireNoticeOnce(t, buf.String())
}

// rpnNoticeRefusingWriter accepts every write except one carrying the notice heading.
type rpnNoticeRefusingWriter struct {
	buf     strings.Builder
	refused int
}

func (w *rpnNoticeRefusingWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), rpnNoticeHeading) {
		w.refused++
		return 0, errors.New("rpn: notice write refused")
	}
	return w.buf.Write(p)
}

// TestPrimeRemoteonly_FailedNoticeWriteLeavesStepUnprimed is P2:F2: the notice is written through the
// step writer's error tracker, so an agent that never received it has not begun the step.
func TestPrimeRemoteonly_FailedNoticeWriteLeavesStepUnprimed(t *testing.T) {
	root, agentDir, _ := rpnPRStepFixture(t, rpnGoldenStepTitle, rpnGoldenStepDesc)
	rpnSetMode(t, root, "on")

	w := &rpnNoticeRefusingWriter{}
	primed, err := primeAgent(t.Context(), w, root, "manager", agentDir)

	if w.refused != 1 {
		t.Errorf("the notice was offered to the writer %d times, want 1:\n%s", w.refused, w.buf.String())
	}
	if primed != nil {
		t.Errorf("primeAgent returned a primed step (%s, err %v) although the notice never reached the agent", primed.stepID, err)
	}
	if _, statErr := os.Stat(filepath.Join(agentDir, ".runtime", "step_primed")); !os.IsNotExist(statErr) {
		t.Errorf(".runtime/step_primed exists (stat err %v) although the notice write failed", statErr)
	}
}
