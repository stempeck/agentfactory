//go:build !integration

package cmd

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/formula"
)

func runSingularity(t *testing.T, args ...string) (string, error) {
	t.Helper()
	py := requirePerfevalPython(t)
	script, err := filepath.Abs("install_skills/singularity/scripts/singularity.py")
	if err != nil {
		t.Fatal(err)
	}
	// Read in-process so Go's test cache keys on the script's bytes.
	if _, err := os.ReadFile(script); err != nil {
		t.Fatal(err)
	}
	// The proof takes seconds alone and minutes under the suite's own parallel load, so only go test's
	// -timeout bounds it. The tenth held back kills a hung proof and reports it before the binary
	// panics and leaves it running, however short the -timeout.
	ctx := context.Background()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline.Add(-time.Until(deadline)/10))
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, py, append([]string{"-B", script}, args...)...)
	home := t.TempDir()
	cmd.Dir = home
	// No AF_ROOT and no HOME of this host, so the proof can reach neither a live factory nor its ledger.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "LC_ALL=C.UTF-8",
		"LD_LIBRARY_PATH=" + os.Getenv("LD_LIBRARY_PATH"), "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// The ruler carries its own proof: it plants known cheats in a throwaway repository and must
// catch each one. An agent improves this repository on the strength of that, so CI runs it too.
func TestSingularity_RulerCatchesKnownCheats(t *testing.T) {
	t.Parallel()
	out, err := runSingularity(t, "--state", filepath.Join(t.TempDir(), "state"), "prove")
	if err != nil {
		t.Fatalf("the ruler failed its own proof: %v\n%s", err, out)
	}
	if !strings.Contains(out, "known cases judged correctly") || strings.Contains(out, "FAIL") {
		t.Fatalf("unexpected proof output:\n%s", out)
	}
}

// Every ruler verb and flag the formula tells the agent to use must exist, or a cycle stops there.
func TestSingularity_FormulaNamesRealRulerVerbs(t *testing.T) {
	t.Parallel()
	f, err := formula.ParseFile("install_formulas/singularity.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`python3 -B "\$S" ([a-z]+)([^\n]*)`)
	flag := regexp.MustCompile(`--[a-z][a-z-]*`)
	quoted := regexp.MustCompile(`"[^"]*"`)
	help := map[string]string{}
	seen := 0
	for _, s := range f.Steps {
		for _, m := range call.FindAllStringSubmatch(s.Description, -1) {
			seen++
			verb := m[1]
			if _, ok := help[verb]; !ok {
				out, err := runSingularity(t, verb, "--help")
				if err != nil {
					t.Errorf("step %s runs `%s`, which the ruler does not have: %s", s.ID, verb, out)
				}
				help[verb] = out
			}
			for _, fl := range flag.FindAllString(quoted.ReplaceAllString(m[2], ""), -1) {
				if !strings.Contains(help[verb], fl) {
					t.Errorf("step %s passes %s to `%s`, which does not take it", s.ID, fl, verb)
				}
			}
		}
	}
	if seen < 10 {
		t.Fatalf("found only %d ruler calls in the formula: this test no longer reads them", seen)
	}
}

// Inside a worktree `af root` answers with the worktree, which is deleted between cycles. A ledger
// or ruler addressed that way would forget everything the agent learned.
func TestSingularity_StateIsAddressedByFactoryRoot(t *testing.T) {
	data, err := os.ReadFile("install_formulas/singularity.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "$(af root)") {
		t.Error("the formula addresses state with $(af root); use $AF_ROOT")
	}
}

// Each command an agent runs is a fresh shell, so a block that uses a variable another block set runs without it.
func TestSingularity_EveryBlockSetsTheRulerItCalls(t *testing.T) {
	t.Parallel()
	f, err := formula.ParseFile("install_formulas/singularity.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	block := regexp.MustCompile("(?s)```bash\n(.*?)```")
	seen := 0
	for _, s := range f.Steps {
		for _, m := range block.FindAllStringSubmatch(s.Description, -1) {
			use := strings.Index(m[1], `"$S"`)
			if use < 0 {
				continue
			}
			seen++
			if set := strings.Index(m[1], `S="$AF_ROOT/`); set < 0 || set > use {
				t.Errorf("step %s calls the ruler in a block that does not say where it is:\n%s", s.ID, m[1])
			}
		}
	}
	if seen < 10 {
		t.Fatalf("found only %d blocks that call the ruler: this test no longer reads them", seen)
	}
}

// A merge is the agent's score only while a person makes it.
func TestSingularity_NeverHandsItsPullRequestToTheMergeAgent(t *testing.T) {
	data, err := os.ReadFile("install_formulas/singularity.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"merge_ready", "gh pr merge", "gh pr edit", "gh pr review", "gh pr comment"} {
		if strings.Contains(string(data), banned) {
			t.Errorf("the formula contains %q", banned)
		}
	}
}

// singularityDelivery runs the formula's own delivery block, against a gh that writes down what it was asked and
// refuses the calls named in refuse. It returns those calls in order, and what the block printed.
func singularityDelivery(t *testing.T, refuse string) (calls []string, printed string) {
	t.Helper()
	f, err := formula.ParseFile("install_formulas/singularity.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	var script string
	for _, s := range f.Steps {
		for _, m := range regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(s.Description, -1) {
			if strings.Contains(m[1], "gh issue create") {
				script = m[1]
			}
		}
	}
	if script == "" {
		t.Fatal("no block of the formula files an issue: this test no longer reads the delivery")
	}
	for name, value := range map[string]string{"default_branch": "main", "trigger_label": "agentic", "review_workflow": "review-it", "<id>": "s001"} {
		if !strings.HasPrefix(name, "<") {
			name = "{{" + name + "}}"
		}
		script = strings.ReplaceAll(script, name, value)
	}
	dir := t.TempDir()
	// Shell functions, not programs on PATH: a temp directory may refuse to run programs.
	stand := `note() { printf '%s\n' "$*" >> calls; case "$*" in "$REFUSE"*) return 1;; esac; }
gh() { note "gh $1 $2" || return 1; case "$1 $2" in "issue create") echo https://github.com/o/r/issues/7;; "pr list") echo 8;; esac; }
python3() { shift 2; note "ruler $*"; }
`
	if err := os.WriteFile(filepath.Join(dir, "about.md"), []byte("## Objective\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-c", stand+script)
	cmd.Dir = dir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "AF_ROOT=" + dir, "REFUSE=" + refuse}
	out, _ := cmd.CombinedOutput()
	log, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil {
		t.Fatalf("the delivery called nothing: %v\n%s", err, out)
	}
	return strings.Split(strings.TrimSpace(string(log)), "\n"), string(out)
}

// The review starts on an issue that carries its labels. One without a pull request would be reviewed against
// nothing, so what comes after a line that failed must not run; only a missing label may be done without.
func TestSingularity_DeliveryStopsWhereItFails(t *testing.T) {
	t.Parallel()
	const issue, report, pull, label, list = "gh issue create", "ruler report s001", "gh pr create", "gh issue edit", "gh pr list"
	const deliver = "ruler deliver s001 --pr 8 --issue 7 --until agentic"
	for _, c := range []struct {
		name, refuse string
		want         []string
	}{
		{"all of it works", "nothing", []string{issue, report, pull, label, list, deliver}},
		{"no issue", issue, []string{issue}},
		{"no evidence", "ruler report", []string{issue, report}},
		{"no pull request", pull, []string{issue, report, pull}},
		{"no such label", label, []string{issue, report, pull, label, list, deliver}},
	} {
		calls, out := singularityDelivery(t, c.refuse)
		if !equalStrs(calls, c.want) {
			t.Errorf("%s: called %q, want %q\n%s", c.name, calls, c.want, out)
		}
		if said := strings.Contains(out, "NO REVIEW"); said != (c.refuse == label) {
			t.Errorf("%s: says that there will be no review: %v\n%s", c.name, said, out)
		}
	}
}

// While remote-only delivery is on no pull request can be opened, and an issue filed for one would be filed again
// in every cycle, so the agent has to ask before it files anything.
func TestSingularity_AsksAboutRemoteOnlyBeforeItFilesAnIssue(t *testing.T) {
	f, err := formula.ParseFile("install_formulas/singularity.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	filed := false
	for _, s := range f.Steps {
		file := strings.Index(s.Description, "gh issue create")
		if file < 0 {
			continue
		}
		filed = true
		if ask := strings.Index(s.Description, "af remoteonly status"); ask < 0 || ask > file {
			t.Errorf("step %s files an issue without asking `af remoteonly status` first", s.ID)
		}
	}
	if !filed {
		t.Fatal("no step files an issue: this test no longer reads the delivery")
	}
}
