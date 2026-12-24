package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

// argvLedger reads the records a stub wrote with `printf '%s\0' "$@"; printf '\036'`: one argv per
// record, so arguments holding spaces (titles, bodies) survive intact.
func argvLedger(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out [][]string
	for _, rec := range strings.Split(string(data), "\x1e") {
		if rec == "" {
			continue
		}
		out = append(out, strings.Split(strings.TrimSuffix(rec, "\x00"), "\x00"))
	}
	return out
}

func ledgerHas(calls [][]string, prefix ...string) bool {
	for _, c := range calls {
		if len(c) >= len(prefix) && slices.Equal(c[:len(prefix)], prefix) {
			return true
		}
	}
	return false
}

// The MODE=issue block of submit-and-exit is the only place a healing PR gets the closing reference
// that lets the operator's merge close the issue; these pins keep it, and keep it scoped to issue input.
func TestFableImplementClosingReference(t *testing.T) {
	const step = "submit-and-exit"
	copies := map[string]string{
		"source":    "install_formulas/fable-implement.formula.toml",
		"installed": "../../.agentfactory/store/formulas/fable-implement.formula.toml",
	}
	issueBlock := func(t *testing.T, path string) (desc, issue, pr string) {
		t.Helper()
		f, err := formula.ParseFile(path)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, s := range f.Steps {
			if s.ID == step {
				desc = s.Description
			}
		}
		if desc == "" {
			t.Fatalf("%s has no %s step", path, step)
		}
		for _, b := range fencedBlocks(desc) {
			switch {
			case strings.Contains(b.body, "gh pr create"):
				issue = b.body
			case strings.Contains(b.body, "gh pr comment"):
				pr = b.body
			}
		}
		if issue == "" || pr == "" {
			t.Fatalf("%s %s: cannot find both the MODE=issue (gh pr create) and MODE=pr (gh pr comment) blocks", path, step)
		}
		return desc, issue, pr
	}

	for label, path := range copies {
		t.Run(label+" copy", func(t *testing.T) {
			desc, issue, pr := issueBlock(t, path)
			for _, want := range []string{
				"Resolves $ISSUE_REPO#$ISSUE_NUM ({{issue}}).", "Resolves {{issue}}.", "af bead show {{issue}} --json",
				"gh pr view", "--json body", "exit 1", "gh repo view", "visibility", "PUBLIC", "gh pr lock",
			} {
				if !strings.Contains(issue, want) {
					t.Errorf("%s's MODE=issue block lacks %q", step, want)
				}
			}
			if strings.Contains(pr, "lock") {
				t.Errorf("%s's MODE=pr block locks the PR; only an issue-link PR is locked:\n%s", step, pr)
			}
			if len(desc) >= 4096 {
				t.Errorf("%s's description is %d bytes; the fidelity gate reads only the first 4096", step, len(desc))
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "closedByPullRequestsReferences") {
				t.Error("fable-implement looks up linked PRs; a healing run opens its own PR and never reuses another")
			}
		})
	}

	t.Run("the self-check and the lock sit inside the issue-link guard", func(t *testing.T) {
		_, issue, _ := issueBlock(t, copies["source"])
		create := strings.Index(issue, "gh pr create")
		guard := regexp.MustCompile(`(?m)^if \[ -n "\$ISSUE_URL" \]; then$`).FindStringIndex(issue[create:])
		if guard == nil {
			t.Fatalf("no `if [ -n \"$ISSUE_URL\" ]; then` line follows gh pr create:\n%s", issue)
		}
		body := issue[create+guard[1]:]
		end := regexp.MustCompile(`(?m)^fi$`).FindStringIndex(body)
		if end == nil {
			t.Fatalf("the issue-link guard after gh pr create is never closed:\n%s", issue)
		}
		inside, after := body[:end[0]], body[end[1]:]
		for _, want := range []string{"gh pr view", "--json body", "exit 1", "gh repo view", "gh pr lock"} {
			if !strings.Contains(inside, want) {
				t.Errorf("%q is not inside the issue-link guard", want)
			}
			if strings.Contains(after, want) {
				t.Errorf("%q also runs after the issue-link guard", want)
			}
		}
	})

	t.Run("the rendered block", func(t *testing.T) {
		_, issue, _ := issueBlock(t, copies["source"])
		rendered := formula.ExpandTemplateVars(issue, map[string]string{"issue": "af-t1"})
		const ledgers = `printf '%s\0' "$@" >> "$STUB_DIR/$(basename "$0").ledger"; printf '\036' >> "$STUB_DIR/$(basename "$0").ledger"` + "\n"
		fake := refFakeBin(t, map[string]string{
			"af": ledgers + `case "$1 $2" in
  "bead show")
    [ -z "${AF_SHOW_FAIL:-}" ] || { echo "af: issue store unavailable" >&2; exit 1; }
    if [ -n "${AF_SHOW_JSON:-}" ]; then printf '%s\n' "$AF_SHOW_JSON"; else jq -cn --arg d "$AF_DESC" '{id:"af-t1", description:$d}'; fi ;;
  "mail send") ;;
  *) echo "UNROUTED af $*" >&2; exit 2 ;;
esac
`,
			"gh": ledgers + `case "$1 $2" in
  "pr create")
    prev=""; for a in "$@"; do [ "$prev" = --body ] && printf '%s' "$a" > "$STUB_DIR/body"; prev=$a; done
    printf '%s\n' "$PR_CREATE_URL" ;;
  "pr view")
    if [ -n "${PR_VIEW_OVERRIDE:-}" ]; then printf '%s\n' "$PR_VIEW_OVERRIDE"; else cat "$STUB_DIR/body"; echo; fi ;;
  "repo view") printf '%s\n' "$VIS" ;;
  "pr lock") [ -z "${LOCK_FAIL:-}" ] || { echo "gh: lock failed" >&2; exit 1; } ;;
  *) echo "UNROUTED gh $*" >&2; exit 2 ;;
esac
`,
		})
		const prURL = "https://github.com/stempeck/agentfactory/pull/5"
		type run struct {
			res    refRunResult
			gh, af [][]string
			line1  string
		}
		attempt := func(t *testing.T, env ...string) run {
			t.Helper()
			dir := t.TempDir()
			base := []string{"STUB_DIR=" + dir, "PR_CREATE_URL=" + prURL, "VIS=PUBLIC", "AF_DESC="}
			res := refRun(t, dir, refEnv(dir, fake, append(base, env...)...), "", "bash", "-c", rendered)
			body, _ := os.ReadFile(filepath.Join(dir, "body"))
			r := run{res: res, gh: argvLedger(t, filepath.Join(dir, "gh.ledger")), af: argvLedger(t, filepath.Join(dir, "af.ledger")),
				line1: strings.SplitN(string(body), "\n", 2)[0]}
			for _, c := range append(r.gh, r.af...) {
				if strings.Contains(strings.Join(c, " "), "UNROUTED") {
					t.Errorf("an unrouted stub call: %q", c)
				}
			}
			if strings.Contains(res.stderr, "UNROUTED") {
				t.Errorf("an unrouted stub call:\n%s", res.stderr)
			}
			return r
		}
		drive := func(t *testing.T, env ...string) run {
			t.Helper()
			r := attempt(t, env...)
			if !ledgerHas(r.gh, "pr", "create") {
				t.Fatalf("the block never reached gh pr create (exit %d)\nstdout:\n%s\nstderr:\n%s", r.res.exit, r.res.stdout, r.res.stderr)
			}
			return r
		}

		t.Run("a pro issue link resolves on agentfactory-pro", func(t *testing.T) {
			r := drive(t, "AF_DESC=Heal https://github.com/stempeck/agentfactory-pro/issues/9 please")
			if want := "Resolves stempeck/agentfactory-pro#9 (af-t1)."; r.res.exit != 0 || r.line1 != want {
				t.Errorf("exit %d, PR body line 1 = %q; want 0 and %q (a heal merge closes its issue in pro)", r.res.exit, r.line1, want)
			}
		})

		t.Run("an issue link closes the issue and locks the public PR", func(t *testing.T) {
			r := drive(t, "AF_DESC=Heal https://github.com/stempeck/agentfactory/issues/9 please")
			if r.res.exit != 0 {
				t.Fatalf("exit = %d, want 0\nstderr:\n%s", r.res.exit, r.res.stderr)
			}
			if want := "Resolves stempeck/agentfactory#9 (af-t1)."; r.line1 != want {
				t.Errorf("PR body line 1 = %q, want %q", r.line1, want)
			}
			if !ledgerHas(r.gh, "pr", "view", prURL) {
				t.Errorf("the block never re-read the created PR's body: %q", r.gh)
			}
			if !ledgerHas(r.gh, "repo", "view", "stempeck/agentfactory") {
				t.Errorf("the block never read the PR repository's visibility: %q", r.gh)
			}
			if !ledgerHas(r.gh, "pr", "lock", prURL) {
				t.Errorf("a public issue-link PR was not locked: %q", r.gh)
			}
			if ledgerHas(r.af, "mail", "send") {
				t.Errorf("a matching body sent mail: %q", r.af)
			}
		})

		t.Run("without an issue link the step does what it did before", func(t *testing.T) {
			r := drive(t, "AF_DESC=Implement the thing described inline.")
			if r.res.exit != 0 {
				t.Fatalf("exit = %d, want 0\nstderr:\n%s", r.res.exit, r.res.stderr)
			}
			if want := "Resolves af-t1."; r.line1 != want {
				t.Errorf("PR body line 1 = %q, want %q", r.line1, want)
			}
			if len(r.gh) != 1 {
				t.Errorf("gh calls = %q, want only pr create", r.gh)
			}
			if ledgerHas(r.af, "mail", "send") {
				t.Errorf("mail was sent: %q", r.af)
			}
			if !strings.Contains(r.res.stdout, prURL) {
				t.Errorf("the step no longer prints the created PR's URL; stdout:\n%s", r.res.stdout)
			}
		})

		t.Run("a body that lost its closing reference fails and asks for help", func(t *testing.T) {
			r := drive(t, "AF_DESC=https://github.com/stempeck/agentfactory/issues/9", "PR_VIEW_OVERRIDE=Resolves af-t1.")
			if r.res.exit != 1 {
				t.Errorf("exit = %d, want 1", r.res.exit)
			}
			if !ledgerHas(r.af, "mail", "send", "supervisor", "-s", "HELP: PR body lacks closing reference") {
				t.Errorf("no HELP mail to supervisor: %q", r.af)
			}
			if ledgerHas(r.gh, "pr", "lock") {
				t.Errorf("a PR that failed its self-check was locked: %q", r.gh)
			}
		})

		t.Run("a private repository's PR is not locked", func(t *testing.T) {
			r := drive(t, "AF_DESC=https://github.com/stempeck/agentfactory/issues/9", "VIS=PRIVATE")
			if r.res.exit != 0 {
				t.Errorf("exit = %d, want 0 (a private repository is not a failure)\nstderr:\n%s", r.res.exit, r.res.stderr)
			}
			if ledgerHas(r.gh, "pr", "lock") {
				t.Errorf("a private repository's PR was locked: %q", r.gh)
			}
		})

		t.Run("the first issue link wins", func(t *testing.T) {
			r := drive(t, "AF_DESC=https://github.com/stempeck/agentfactory/issues/9 then https://github.com/stempeck/agentfactory/issues/12")
			if want := "Resolves stempeck/agentfactory#9 (af-t1)."; r.line1 != want {
				t.Errorf("PR body line 1 = %q, want %q", r.line1, want)
			}
		})

		t.Run("visibility comes from the PR's repository", func(t *testing.T) {
			r := drive(t, "AF_DESC=https://github.com/upstream/project/issues/3")
			if want := "Resolves upstream/project#3 (af-t1)."; r.line1 != want {
				t.Errorf("PR body line 1 = %q, want %q", r.line1, want)
			}
			if !ledgerHas(r.gh, "repo", "view", "stempeck/agentfactory") {
				t.Errorf("visibility was not read from the PR's repository stempeck/agentfactory: %q", r.gh)
			}
		})

		t.Run("an issue link the step cannot read fails before any PR is opened", func(t *testing.T) {
			for name, env := range map[string][]string{
				"the bead read fails":                   {"AF_SHOW_FAIL=1", "AF_DESC=https://github.com/stempeck/agentfactory/issues/9"},
				"the bead has no description":           {`AF_SHOW_JSON={"id":"af-t1"}`},
				"the bead answer is not JSON":           {"AF_SHOW_JSON=issue store unavailable"},
				"a link without its scheme":             {"AF_DESC=Heal github.com/stempeck/agentfactory/issues/9 please"},
				"a link the strict pattern cannot read": {"AF_DESC=Heal http://github.com/stempeck/agentfactory/issues/9 please"},
			} {
				t.Run(name, func(t *testing.T) {
					r := attempt(t, env...)
					if r.res.exit != 1 {
						t.Errorf("exit = %d, want 1\nstdout:\n%s\nstderr:\n%s", r.res.exit, r.res.stdout, r.res.stderr)
					}
					if ledgerHas(r.gh, "pr", "create") {
						t.Errorf("a PR was opened although the step could not prove its closing reference (line 1 %q): %q", r.line1, r.gh)
					}
					sent := false
					for _, c := range r.af {
						if len(c) > 4 && c[0] == "mail" && c[1] == "send" && c[2] == "supervisor" && c[3] == "-s" && strings.HasPrefix(c[4], "HELP: ") {
							sent = true
						}
					}
					if !sent {
						t.Errorf("no HELP mail to supervisor: %q", r.af)
					}
				})
			}
		})

		t.Run("a failed lock asks for help and fails", func(t *testing.T) {
			r := drive(t, "AF_DESC=https://github.com/stempeck/agentfactory/issues/9", "LOCK_FAIL=1")
			if r.res.exit != 1 {
				t.Errorf("exit = %d, want 1", r.res.exit)
			}
			if !ledgerHas(r.af, "mail", "send", "supervisor", "-s", "HELP: PR lock failed") {
				t.Errorf("no HELP mail to supervisor after the lock failed: %q", r.af)
			}
		})

		t.Run("an empty PR URL fails before any PR is read", func(t *testing.T) {
			r := drive(t, "AF_DESC=https://github.com/stempeck/agentfactory/issues/9", "PR_CREATE_URL=")
			if r.res.exit != 1 {
				t.Errorf("exit = %d, want 1", r.res.exit)
			}
			if ledgerHas(r.gh, "pr", "view") || ledgerHas(r.gh, "pr", "lock") {
				t.Errorf("gh pr view with no URL picks the current branch's PR: %q", r.gh)
			}
			if !ledgerHas(r.af, "mail", "send", "supervisor") {
				t.Errorf("no HELP mail to supervisor: %q", r.af)
			}
		})
	})

	t.Run("the Supervisor does not close an issue the merge closes", func(t *testing.T) {
		for label, path := range copies {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, stale := range []string{"Close your issue after successful merge", "The Supervisor will close it after successful merge"} {
				if strings.Contains(string(raw), stale) {
					t.Errorf("the %s copy still says %q; for an issue link the merge closes the issue through $CLOSES", label, stale)
				}
			}
			desc, _, _ := issueBlock(t, path)
			if model := section(desc, "**Ephemeral Agent Model:**", "**3."); !strings.Contains(model, "$CLOSES") {
				t.Errorf("the %s copy's Supervisor list does not say which issues the merge closes ($CLOSES):\n%s", label, model)
			}
		}
	})

	t.Run("no healing formula merges", func(t *testing.T) {
		needle := "gh pr " + "merge"
		for _, name := range []string{"fable-implement", "fable-review", "fable-increment"} {
			raw, err := os.ReadFile(filepath.Join("install_formulas", name+".formula.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), needle) {
				t.Errorf("%s runs %q; the operator's merge is the acceptance act", name, needle)
			}
		}
	})
}

var fableImplementCopies = map[string]string{
	"source":    "install_formulas/fable-implement.formula.toml",
	"installed": "../../.agentfactory/store/formulas/fable-implement.formula.toml",
}

func fableImplementStep(t *testing.T, path, id string) formula.Step {
	t.Helper()
	f, err := formula.ParseFile(path)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	for _, s := range f.Steps {
		if s.ID == id {
			return s
		}
	}
	t.Fatalf("%s has no %s step", path, id)
	return formula.Step{}
}

// Phase 4's escalation files a typed decision on the operator's ledger, and falls back to the old
// supervisor mail only when the raise itself fails, so an escalation is never lost.
func TestFableImplementDecisionRaise_TypedWithMailFallback(t *testing.T) {
	const fallback = `|| af mail send supervisor -s "DECISION NEEDED: spec ambiguity"`
	flagValue := regexp.MustCompile(`--(option|implication) "([^"]*)"`)
	key := regexp.MustCompile(`^([A-Za-z0-9_-]+)=`)

	for label, path := range fableImplementCopies {
		t.Run(label+" copy", func(t *testing.T) {
			desc := fableImplementStep(t, path, "phase-4-decisions-on-record").Description
			var raises []fencedBlock
			for _, b := range fencedBlocks(desc) {
				if strings.Contains(b.body, "af decision raise") {
					raises = append(raises, b)
				}
			}
			if len(raises) != 1 {
				t.Fatalf("phase-4 has %d blocks holding `af decision raise`, want exactly one", len(raises))
			}
			body := raises[0].body
			if raises[0].lang != "bash" {
				t.Errorf("the raise block is %q, want bash", raises[0].lang)
			}
			for _, flag := range []string{"--title", "--question", "--option", "--implication", "--excerpt"} {
				if !strings.Contains(body, flag) {
					t.Errorf("the raise does not pass %s", flag)
				}
			}
			if _, excerpt, ok := strings.Cut(body, `--excerpt "`); !ok || !strings.Contains(strings.SplitN(excerpt, `"`, 2)[0], "{{issue}}") {
				t.Errorf("the --excerpt value does not carry {{issue}}:\n%s", body)
			}
			if strings.Contains(body, "--blocking") {
				t.Error("the raise block passes --blocking; the raise must not hold the run")
			}

			raise, fb := strings.Index(body, "af decision raise"), strings.Index(body, fallback)
			if fb < 0 || raise > fb {
				t.Errorf("the supervisor mail must follow the raise as its fallback (%s); raise=%d fallback=%d", fallback, raise, fb)
				fb = len(body)
			}
			// The bead read that yields the issue number may use --json, so that ban covers only the raise
			// command; --json on the raise itself exits 0 on refusal and the fallback would never run.
			cmd := body[raise:fb]
			if strings.Contains(cmd, "--json") {
				t.Errorf("the raise command passes --json; a refused raise would then exit 0 and skip its fallback:\n%s", cmd)
			}
			const issueFlag = `${ISSUE_NUM:+--issue "$ISSUE_NUM"}`
			if !strings.Contains(cmd, issueFlag) {
				t.Errorf("the raise command does not pass %s; without it the record has no issue:\n%s", issueFlag, cmd)
			}
			if strings.Contains(strings.ReplaceAll(cmd, issueFlag, ""), "--issue") {
				t.Errorf("the raise command passes --issue outside %s; --issue \"\" is refused, which would turn every "+
					"raise without a number into the mail fallback:\n%s", issueFlag, cmd)
			}
			pre := body[:raise]
			if !strings.Contains(pre, "af bead show {{issue}} --json") || !strings.Contains(pre, "ISSUE_NUM=") {
				t.Errorf("the raise block does not derive ISSUE_NUM from `af bead show {{issue}} --json` before the raise:\n%s", body)
			}
			if regexp.MustCompile(`\bexit\b`).MatchString(body) {
				t.Errorf("the raise block can exit; a failed bead read must degrade the issue label, never skip the raise and its fallback:\n%s", body)
			}

			options := map[string]bool{}
			var implications []string
			for _, m := range flagValue.FindAllStringSubmatch(body, -1) {
				k := key.FindStringSubmatch(m[2])
				if k == nil {
					t.Errorf("--%s %q has no KEY= prefix", m[1], m[2])
					continue
				}
				if m[1] == "option" {
					options[k[1]] = true
				} else {
					implications = append(implications, k[1])
				}
			}
			if len(options) == 0 || len(implications) == 0 {
				t.Errorf("found options=%v implications=%v; want both", options, implications)
			}
			for _, k := range implications {
				if !options[k] {
					t.Errorf("--implication key %q has no --option", k)
				}
			}

			if findings := checkShellText(desc); len(findings) != 0 {
				t.Errorf("phase-4 shell text: %v", findings)
			}
		})
	}
}

// The phase-4 raise block is run as written, with af and git stubbed, so the issue number is proven to reach
// the raise argv only when the bead links an issue in origin's own repository (the one a recorded issue number
// is read against), and never at the cost of the raise or its fallback.
func TestFableImplementDecisionRaise_IssueNumberReachesTheRecord(t *testing.T) {
	const ledgers = `printf '%s\0' "$@" >> "$STUB_DIR/$(basename "$0").ledger"; printf '\036' >> "$STUB_DIR/$(basename "$0").ledger"` + "\n"
	fake := refFakeBin(t, map[string]string{
		"af": ledgers + `case "$1 $2" in
  "bead show")
    [ -z "${AF_SHOW_FAIL:-}" ] || { echo "af: issue store unavailable" >&2; exit 1; }
    jq -cn --arg d "$AF_DESC" '{id:"af-abc12", description:$d}' ;;
  "decision raise") exit "${RAISE_EXIT:-0}" ;;
  "mail send") ;;
  *) echo "UNROUTED af $*" >&2; exit 2 ;;
esac
`,
		"git": ledgers + `case " $* " in
  *" get-url origin "*|*" remote.origin.url "*) printf '%s\n' "$ORIGIN_URL" ;;
  *) echo "UNROUTED git $*" >&2; exit 2 ;;
esac
`,
	})
	const sameRepoIssue = "Heal https://github.com/acme/widgets/issues/812 please"

	type run struct {
		af        [][]string
		raise     []string
		raiseRuns int
	}
	runBlock := func(t *testing.T, block string, env ...string) run {
		t.Helper()
		dir := t.TempDir()
		base := []string{"STUB_DIR=" + dir, "ORIGIN_URL=https://github.com/acme/widgets.git", "AF_DESC="}
		res := refRun(t, dir, refEnv(dir, fake, append(base, env...)...), "", "bash", "-c", block)
		if strings.Contains(res.stderr, "UNROUTED") {
			t.Errorf("an unrouted stub call:\n%s", res.stderr)
		}
		if res.exit != 0 {
			t.Errorf("the raise block exited %d, want 0\nstdout:\n%s\nstderr:\n%s", res.exit, res.stdout, res.stderr)
		}
		r := run{af: argvLedger(t, filepath.Join(dir, "af.ledger"))}
		for _, c := range r.af {
			if len(c) >= 2 && c[0] == "decision" && c[1] == "raise" {
				r.raise = c
				r.raiseRuns++
			}
		}
		if r.raiseRuns != 1 {
			t.Fatalf("the block ran af decision raise %d times, want 1; af calls: %q", r.raiseRuns, r.af)
		}
		return r
	}
	issueArg := func(argv []string) (string, bool) {
		for i, a := range argv {
			if a == "--issue" && i+1 < len(argv) {
				return argv[i+1], true
			}
			if v, ok := strings.CutPrefix(a, "--issue="); ok {
				return v, true
			}
		}
		return "", false
	}
	fallbackSent := func(r run) bool {
		return ledgerHas(r.af, "mail", "send", "supervisor", "-s", "DECISION NEEDED: spec ambiguity")
	}
	readBead := func(t *testing.T, r run) {
		t.Helper()
		if !ledgerHas(r.af, "bead", "show", "af-abc12", "--json") {
			t.Errorf("the block never read the bead with `af bead show af-abc12 --json`; af calls: %q", r.af)
		}
	}

	for label, path := range fableImplementCopies {
		t.Run(label+" copy", func(t *testing.T) {
			var block string
			for _, b := range fencedBlocks(fableImplementStep(t, path, "phase-4-decisions-on-record").Description) {
				if strings.Contains(b.body, "af decision raise") {
					block = formula.ExpandTemplateVars(b.body, map[string]string{"issue": "af-abc12"})
				}
			}
			if block == "" {
				t.Fatal("phase-4 has no block holding `af decision raise`")
			}

			// The forms decisionRepo reads origin in, since the page builds the issue chip's link from it.
			for form, origin := range map[string]string{
				"https":        "https://github.com/acme/widgets.git",
				"https-no-git": "https://github.com/acme/widgets",
				"scp-ssh":      "git@github.com:acme/widgets.git",
				"ssh-url":      "ssh://git@github.com/acme/widgets",
			} {
				t.Run("an issue in origin's repository reaches the raise ("+form+" origin)", func(t *testing.T) {
					r := runBlock(t, block, "AF_DESC="+sameRepoIssue, "ORIGIN_URL="+origin)
					if got, ok := issueArg(r.raise); !ok || got != "812" {
						t.Errorf("the raise argv carries --issue %q (present %v), want 812: %q", got, ok, r.raise)
					}
					if !slices.ContainsFunc(r.raise, func(a string) bool { return strings.Contains(a, "af-abc12") }) {
						t.Errorf("the raise argv no longer names the bead af-abc12 (in --excerpt): %q", r.raise)
					}
					if fallbackSent(r) {
						t.Errorf("an accepted raise also sent the fallback mail: %q", r.af)
					}
				})
			}

			for name, env := range map[string][]string{
				"no issue link in the bead":           {"AF_DESC=Implement the thing described inline."},
				"an issue link in another repository": {"AF_DESC=Heal https://github.com/other/project/issues/812 please"},
				"the bead read fails":                 {"AF_SHOW_FAIL=1", "AF_DESC=" + sameRepoIssue},
			} {
				t.Run(name+": the raise still runs, without --issue", func(t *testing.T) {
					r := runBlock(t, block, env...)
					readBead(t, r)
					if got, ok := issueArg(r.raise); ok {
						t.Errorf("the raise argv carries --issue %q, want no --issue flag at all: %q", got, r.raise)
					}
					if fallbackSent(r) {
						t.Errorf("an accepted raise also sent the fallback mail: %q", r.af)
					}
				})
			}

			t.Run("a refused raise falls back to the supervisor mail", func(t *testing.T) {
				r := runBlock(t, block, "AF_DESC="+sameRepoIssue, "RAISE_EXIT=1")
				if !fallbackSent(r) {
					t.Errorf("a refused raise sent no DECISION NEEDED mail to supervisor: %q", r.af)
				}
			})
		})
	}
}

func TestFableImplementDecisionRaise_StepOrderAndGateFourUnchanged(t *testing.T) {
	wantIDs := []string{
		"load-context", "branch-setup", "validate-contract", "preflight-tests", "phase-0-intake",
		"gate-0-intake-complete", "phase-1-claims-verification", "gate-1-claims-verified", "phase-2-consumer-sweep",
		"gate-2-consumer-map", "phase-3-parallel-investigation", "gate-3-consensus", "phase-4-decisions-on-record",
		"gate-4-no-open-decisions", "phase-5-pinning-tests-red", "gate-5-failing-tests-proven", "phase-6-implement-green",
		"gate-6-target-tests-pass", "phase-7-verify-wide-sideways", "gate-7-suite-and-sideways", "phase-8-blind-review",
		"gate-8-blind-review-score", "phase-9-clause-audit", "gate-9-every-clause-confirmed", "phase-10-evidence-report",
		"gate-10-evidence-complete", "self-review", "run-tests", "self-verify", "cleanup-workspace", "prepare-for-review",
		"submit-and-exit",
	}
	wantNeeds := map[string][]string{
		"phase-4-decisions-on-record": {"gate-3-consensus"},
		"gate-4-no-open-decisions":    {"phase-4-decisions-on-record"},
		"phase-5-pinning-tests-red":   {"gate-4-no-open-decisions"},
	}
	const gateFour = `F=todos/fable-implement/decisions.md
if grep -qE "Status\**: ?OPEN" $F; then echo "GATE 4 FAIL: open decisions remain"
elif ! grep -q "Flip condition" $F; then echo "GATE 4 FAIL: decisions lack flip conditions"
elif grep -qE "Status\**: ?(CLOSED|ESCALATED)" $F; then echo "GATE 4 PASS"
else echo "GATE 4 FAIL: decision log missing"; fi`

	for label, path := range fableImplementCopies {
		t.Run(label+" copy", func(t *testing.T) {
			f, err := formula.ParseFile(path)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			var ids []string
			byID := map[string]formula.Step{}
			for _, s := range f.Steps {
				ids = append(ids, s.ID)
				byID[s.ID] = s
			}
			if !slices.Equal(ids, wantIDs) {
				t.Errorf("step ids = %v, want %v", ids, wantIDs)
			}
			for id, want := range wantNeeds {
				if got := byID[id].Needs; !slices.Equal(got, want) {
					t.Errorf("%s needs %v, want %v", id, got, want)
				}
			}

			phase4 := byID["phase-4-decisions-on-record"]
			if phase4.Title != "Phase 4: Decisions on the record" {
				t.Errorf("phase-4 title = %q", phase4.Title)
			}
			if !strings.Contains(phase4.Description, "ESCALATED") {
				t.Error("phase-4's rules no longer name ESCALATED")
			}

			blocks := fencedBlocks(byID["gate-4-no-open-decisions"].Description)
			if len(blocks) != 1 || blocks[0].lang != "bash" || blocks[0].body != gateFour {
				t.Errorf("GATE 4's check block changed; blocks = %+v", blocks)
			}
		})
	}
}
