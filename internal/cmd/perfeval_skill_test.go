package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// These tests run the perfeval script the binary ships, against payloads the report's own fold
// emits over a fixture store. perfeval never runs af here: every payload is a file and --af names
// a path that does not exist, and the subprocess gets a temp HOME, a PATH of python3 and git, and
// python3's loader path only, so nothing can reach this host's factory or transcripts.

// perfevalScriptPath is fixed before any test runs, because the tests that emit payloads chdir
// into a temp factory first.
var perfevalScriptPath = func() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Join(wd, "install_skills", "perfeval-agent", "scripts", "perfeval.py")
}()

func requirePerfevalPython(t *testing.T) string {
	t.Helper()
	fail := t.Skipf
	if afRequirePython3 {
		fail = t.Fatalf
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		fail("python3 not on PATH: %v", err)
	}
	return py
}

type perfevalResult struct {
	stdout, stderr string
	code           int
}

func runPerfeval(t *testing.T, args ...string) perfevalResult {
	t.Helper()
	py := requirePerfevalPython(t)
	script := perfevalScriptPath
	// Read in-process so Go's test cache keys on the script's bytes; a subprocess's reads are
	// invisible to it.
	if _, err := os.ReadFile(script); err != nil {
		t.Fatal(err)
	}
	path := filepath.Dir(py)
	if git, err := exec.LookPath("git"); err == nil {
		path += string(os.PathListSeparator) + filepath.Dir(git)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, py, append([]string{"-I", "-B", script}, args...)...)
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"PATH=" + path, "HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "LC_ALL=C.UTF-8"}
	// A toolcache python3 (actions/setup-python) is a shared-library build: without the loader
	// path its setup exported it exits 127 before running a line of perfeval.
	for _, k := range []string{"LD_LIBRARY_PATH", "DYLD_LIBRARY_PATH"} {
		if v, ok := os.LookupEnv(k); ok {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	res := perfevalResult{stdout: stdout.String(), stderr: stderr.String()}
	var exitErr *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exitErr):
		res.code = exitErr.ExitCode()
	default:
		t.Fatalf("running perfeval %v: %v\n%s", args, err, stderr.String())
	}
	return res
}

// perfevalRun is one agent's finished run, settled, with the report and --requests payloads the
// command emitted for it written to files.
type perfevalRun struct {
	f                  *costfxFactory
	agent, instance    string
	report, requests   string
	rep, req           map[string]any
	stepsLog, projects string
	noAf               string
}

func emitReportPayloads(t *testing.T, f *costfxFactory, agent, instance string) (repPath, reqPath string, rep, req map[string]any) {
	t.Helper()
	t.Chdir(f.Root)
	resetReportFlags(t)
	enableTelemetryJSON(t)
	set := func(k, v string) {
		if err := telemetryCmd.Flags().Set(k, v); err != nil {
			t.Fatalf("set --%s: %v", k, err)
		}
	}
	set("agent", agent)
	repOut, err := runTelemetryJSON(t, "report")
	if err != nil {
		t.Fatalf("report --json: %v", err)
	}
	set("agent", "")
	set("instance", instance)
	set("requests", "true")
	reqOut, err := runTelemetryJSON(t, "report")
	if err != nil {
		t.Fatalf("report --json --requests: %v", err)
	}
	dir := t.TempDir()
	repPath, reqPath = filepath.Join(dir, "report.json"), filepath.Join(dir, "requests-"+instance+".json")
	for p, body := range map[string]string{repPath: repOut, reqPath: reqOut} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	decodeJSON(t, repOut, &rep)
	decodeJSON(t, reqOut, &req)
	return repPath, reqPath, rep, req
}

// perfevalSeedRun writes alpha's run r-1: two steps, the first with a sub-agent and a fidelity
// grader that starts after the step closed, the second with a quality-gate grader and a request
// on a model with no rate, a request between the steps, one in the improvement session and one
// after it (the fold's after_last_step), and the af prime and af done Bash calls that wrote the
// steps' stamps.
func perfevalSeedRun(t *testing.T) perfevalRun {
	t.Helper()
	f := newCostfxFactory(t, "alpha")
	f.inWorktree("wt-pf", "alpha")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	s, m := time.Second, time.Minute
	r := f.run("alpha", "r-1")
	r.instanceStart(at(0))
	r.sessionStart(at(1*s), "sess-r1")
	r.step(at(10*s), at(10*m), "s1", 1, "sess-r1", gldDuration(590000))
	r.step(at(11*m), at(20*m), "s2", 2, "sess-r1", gldDuration(540000))
	r.instanceEnd(at(20*m), "sess-r1")
	r.improvementEnd(at(25*m), "sess-r1")

	think := int64(30)
	bash := costfxU(10, 5, 0, 0, 0)
	f.pane("alpha", "sess-r1", at(26*m),
		costfxPrompt(at(11*s), "go"),
		costfxAsst("msg-1", at(1*m), costfxModel, "end_turn", costfxUsage{In: 1000, Out: 100, CacheRead: 5000, CW5m: 200, Think: &think}),
		costfxBash("msg-done1", at(9*m+50*s), bash, "tu-done1", "af done", false),
		costfxBashResult(at(10*m+5*s), "msg-done1", "tu-done1", ""),
		costfxPrompt(at(10*m+20*s), "NEW MAIL from alpha  Subject: STEP_FIDELITY"),
		costfxAsst("msg-between", at(10*m+30*s), costfxModel, "end_turn", costfxU(50, 5, 0, 0, 0)),
		costfxBash("msg-prime2", at(10*m+55*s), bash, "tu-prime2", "af prime", false),
		costfxBashResult(at(11*m+2*s), "msg-prime2", "tu-prime2", ""),
		costfxAsst("msg-norate", at(12*m), gldNoRateModel, "end_turn", costfxU(300, 30, 0, 0, 0)),
		costfxAsst("msg-2", at(14*m), costfxModel, "end_turn", costfxU(800, 80, 2000, 0, 0)),
		costfxBash("msg-done2", at(19*m+50*s), bash, "tu-done2", "af done", false),
		costfxBashResult(at(20*m+5*s), "msg-done2", "tu-done2", ""),
		costfxPrompt(at(21*m), "Use /improve-agent to improve this agent"),
		costfxAsst("msg-imp", at(22*m), gldNoRateModel, "end_turn", costfxU(200, 20, 0, 0, 0)),
		costfxAsst("msg-after-imp", at(25*m+30*s), costfxModel, "end_turn", costfxU(40, 4, 0, 0, 0)),
		costfxHostEnd())
	sub := f.sub("alpha", "sess-r1", "a1", at(2*m+s),
		costfxPrompt(at(90*s), "You are the lens analyst"),
		costfxAsst("msg-sub", at(2*m), costfxModel, "end_turn", costfxU(400, 40, 0, 0, 0)))
	if err := os.WriteFile(strings.TrimSuffix(sub.Path, ".jsonl")+".meta.json", []byte(`{"description":"Lens Analyst"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	f.fidelityGrader("alpha", "g-fid", costfxFormula, "s1", at(10*m+10*s), costfxUsage{In: 500, Out: 50, Geo: "not_available"})
	f.qualityGrader("alpha", "g-q", at(15*m), costfxUsage{In: 400, Out: 40, Geo: "not_available"})

	f.settle("alpha", at(25*m+costGradingAllowance+m))
	gateOff(t, f.Root)
	rep, req, repDoc, reqDoc := emitReportPayloads(t, f, "alpha", "r-1")
	return perfevalRun{f: f, agent: "alpha", instance: "r-1", report: rep, requests: req, rep: repDoc, req: reqDoc,
		stepsLog: filepath.Join(f.TelemetryDir, "steps", "alpha.jsonl"), projects: filepath.Join(f.ConfigDir, "projects"),
		noAf: filepath.Join(t.TempDir(), "no-such-af")}
}

func (p perfevalRun) tokensArgs(extra ...string) []string {
	return append([]string{"tokens", "--report-file", p.report, "--requests-file", p.instance + "=" + p.requests,
		"--agent", p.agent, "--steps-log", p.stepsLog, "--transcripts", p.projects, "--af", p.noAf}, extra...)
}

func decodeJSON(t *testing.T, text string, into any) {
	t.Helper()
	if err := json.Unmarshal([]byte(text), into); err != nil {
		t.Fatalf("decode: %v\n%s", err, text)
	}
}

func jsonObj(v any) map[string]any { m, _ := v.(map[string]any); return m }
func jsonArr(v any) []any          { a, _ := v.([]any); return a }

func usdRat(t *testing.T, v any) *big.Rat {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		return nil
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("usd %q is not a decimal", s)
	}
	return r
}

var figureKeys = []string{"in_tokens", "out_tokens", "cache_read_tokens", "cache_write_tokens", "requests", "usd", "rate_state"}

func sameFigure(t *testing.T, what string, got, want map[string]any) {
	t.Helper()
	for _, k := range figureKeys {
		if g, w := got[k], want[k]; !jsonEqual(g, w) {
			t.Errorf("%s: %s = %v, want the command's %v", what, k, g, w)
		}
	}
}

func jsonEqual(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

func stepValue(row map[string]any) string {
	return row["formula"].(string) + "/" + row["step_label"].(string)
}

func TestPerfevalReportsCommandFigures(t *testing.T) {
	p := perfevalSeedRun(t)

	var stepRows []map[string]any
	for _, x := range jsonArr(p.rep["rows"]) {
		if row := jsonObj(x); row["kind"] == "step" {
			stepRows = append(stepRows, row)
		}
	}
	grading := map[string]float64{}
	for _, row := range append(append([]map[string]any{}, stepRows...), func() (out []map[string]any) {
		for _, x := range jsonArr(p.rep["run_lines"]) {
			out = append(out, jsonObj(x))
		}
		return
	}()...) {
		for _, part := range jsonArr(jsonObj(row["cost"])["parts"]) {
			if pt := jsonObj(part); pt["part"] == "grading" {
				for _, k := range []string{"in_tokens", "out_tokens", "requests"} {
					grading[k] += pt[k].(float64)
				}
			}
		}
	}
	if len(stepRows) != 2 || grading["in_tokens"] != 900 || grading["requests"] != 2 {
		t.Fatalf("fixture: want 2 step rows and the fidelity and quality graders' 900 input tokens in grading parts; "+
			"got %d rows, grading %v", len(stepRows), grading)
	}

	res := runPerfeval(t, p.tokensArgs("--json")...)
	if res.code != 0 {
		t.Fatalf("perfeval tokens --json exit %d\nstdout:\n%s\nstderr:\n%s", res.code, res.stdout, res.stderr)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &out); err != nil {
		t.Fatalf("perfeval tokens --json is not JSON: %v\n%s", err, res.stdout)
	}

	t.Run("per step", func(t *testing.T) {
		got := map[string]map[string]any{}
		for _, x := range jsonArr(out["per_step"]) {
			e := jsonObj(x)
			got[e["instance"].(string)+" "+e["step"].(string)] = e
		}
		for _, row := range stepRows {
			key := row["instance_id"].(string) + " " + stepValue(row)
			e := got[key]
			if e == nil {
				t.Fatalf("perfeval prints no figure for %s; per_step = %v", key, out["per_step"])
			}
			cost := jsonObj(row["cost"])
			if e["state"] != cost["state"] {
				t.Errorf("%s state = %v, want %v", key, e["state"], cost["state"])
			}
			sameFigure(t, key, jsonObj(e["figure"]), jsonObj(cost["total"]))
		}
	})

	t.Run("run lines", func(t *testing.T) {
		want := jsonArr(p.rep["run_lines"])
		got := jsonArr(out["run_lines"])
		if len(got) != len(want) || len(want) == 0 {
			t.Fatalf("run lines: perfeval %d, command %d (want equal and non-zero)", len(got), len(want))
		}
		for i := range want {
			w, g := jsonObj(want[i]), jsonObj(got[i])
			if g["scope"] != w["scope"] || g["instance"] != w["instance_id"] {
				t.Errorf("run line %d = %v/%v, want %v/%v", i, g["instance"], g["scope"], w["instance_id"], w["scope"])
			}
			if total := jsonObj(jsonObj(w["cost"])["total"]); total != nil {
				sameFigure(t, "run line "+w["scope"].(string), jsonObj(g["figure"]), total)
			}
		}
	})

	t.Run("graders, the quality-gate grader included", func(t *testing.T) {
		total := jsonObj(jsonObj(out["graders"])["total"])
		for k, want := range grading {
			if total[k] != want {
				t.Errorf("graders total %s = %v, want the grading parts' %v", k, total[k], want)
			}
		}
	})

	t.Run("dollars and the two ranked blocks", func(t *testing.T) {
		type centre struct {
			usd    *big.Rat
			tokens float64
			priced bool
		}
		want := map[string]*centre{}
		add := func(name string, total map[string]any) {
			if total == nil {
				return
			}
			c := want[name]
			if c == nil {
				c = &centre{usd: new(big.Rat), priced: true}
				want[name] = c
			}
			for _, k := range []string{"in_tokens", "out_tokens", "cache_read_tokens", "cache_write_tokens"} {
				c.tokens += total[k].(float64)
			}
			if total["rate_state"] != "priced" {
				c.priced = false
				return
			}
			c.usd.Add(c.usd, usdRat(t, total["usd"]))
		}
		for _, row := range stepRows {
			add(stepValue(row), jsonObj(jsonObj(row["cost"])["total"]))
		}
		for _, x := range jsonArr(p.rep["run_lines"]) {
			l := jsonObj(x)
			add("run line "+l["scope"].(string), jsonObj(jsonObj(l["cost"])["total"]))
		}
		sum, pricedN, noRateN := new(big.Rat), 0, 0
		for _, c := range want {
			if c.priced {
				sum.Add(sum, c.usd)
				pricedN++
			} else {
				noRateN++
			}
		}
		if pricedN == 0 || noRateN == 0 {
			t.Fatalf("fixture: want priced and no-rate centres, got %d and %d", pricedN, noRateN)
		}
		centres := jsonObj(out["centres"])
		priced, noRate := jsonArr(centres["priced"]), jsonArr(centres["no_rate"])
		if len(priced) != pricedN || len(noRate) != noRateN {
			t.Errorf("blocks: %d priced and %d no-rate centres, want %d and %d", len(priced), len(noRate), pricedN, noRateN)
		}
		for i, x := range priced {
			c := jsonObj(x)
			if c["basis"] != "usd by class" {
				t.Errorf("priced centre %v: dominant basis %v, want usd by class", c["centre"], c["basis"])
			}
			if i > 0 && usdRat(t, c["usd"]).Cmp(usdRat(t, jsonObj(priced[i-1])["usd"])) > 0 {
				t.Errorf("priced block is not ordered by usd")
			}
		}
		for i, x := range noRate {
			c := jsonObj(x)
			if c["basis"] != "tokens by class" || c["usd"] != nil {
				t.Errorf("no-rate centre %v: basis %v usd %v, want tokens by class and no dollar figure", c["centre"], c["basis"], c["usd"])
			}
			if i > 0 && c["total_tokens"].(float64) > jsonObj(noRate[i-1])["total_tokens"].(float64) {
				t.Errorf("no-rate block is not ordered by tokens")
			}
		}
		if got := usdRat(t, jsonObj(out["total"])["usd"]); got == nil || got.Cmp(sum) != 0 {
			t.Errorf("total usd = %v, want the exact sum of the priced centres %s", jsonObj(out["total"])["usd"], sum.FloatString(6))
		}
	})

	t.Run("the text form names the no-rate block and the command's dollars", func(t *testing.T) {
		res := runPerfeval(t, p.tokensArgs()...)
		if res.code != 0 {
			t.Fatalf("exit %d\n%s", res.code, res.stderr)
		}
		if !strings.Contains(res.stdout, "no rate: ranked by tokens") {
			t.Errorf("no heading for the no-rate block:\n%s", res.stdout)
		}
		for _, row := range stepRows {
			total := jsonObj(jsonObj(row["cost"])["total"])
			if usd, ok := total["usd"].(string); ok && !strings.Contains(res.stdout, "$"+usd) {
				t.Errorf("the text output does not print %s's dollars $%s:\n%s", stepValue(row), usd, res.stdout)
			}
		}
	})
}

func TestPerfevalReconcileOnFixtureRun(t *testing.T) {
	p := perfevalSeedRun(t)
	reconcile := func(t *testing.T, requests string) perfevalResult {
		return runPerfeval(t, "reconcile", "--run", p.instance, "--report-file", requests,
			"--requests-file", p.instance+"="+requests, "--transcripts", p.f.projectDir(p.agent))
	}

	t.Run("an unchanged run has no difference", func(t *testing.T) {
		res := reconcile(t, p.requests)
		if res.code != 0 || !strings.Contains(res.stdout, "reconcile: 0 differences") {
			t.Fatalf("exit %d, want 0 and 'reconcile: 0 differences'\nstdout:\n%s\nstderr:\n%s", res.code, res.stdout, res.stderr)
		}
		if !strings.Contains(res.stdout, "superseded commits: ") {
			t.Errorf("no superseded-commits line:\n%s", res.stdout)
		}
	})

	t.Run("a request the transcripts hold and no cell holds", func(t *testing.T) {
		pane := filepath.Join(p.f.projectDir(p.agent), "sess-r1.jsonl")
		orig, err := os.ReadFile(pane)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.WriteFile(pane, orig, 0o644) })
		extra, _ := json.Marshal(costfxAsst("msg-extra", costfxT0.Add(5*time.Minute), costfxModel, "end_turn", costfxU(70, 7, 0, 0, 0)))
		if err := os.WriteFile(pane, append(append([]byte{}, orig...), append(extra, '\n')...), 0o644); err != nil {
			t.Fatal(err)
		}
		res := reconcile(t, p.requests)
		if res.code != 1 || !strings.Contains(res.stdout, "msg-extra") {
			t.Errorf("exit %d, want 1 and a line naming msg-extra\n%s\n%s", res.code, res.stdout, res.stderr)
		}
	})

	t.Run("a request the --requests payload no longer holds", func(t *testing.T) {
		var doc map[string]any
		decodeJSON(t, readFileString(t, p.requests), &doc)
		rows := jsonArr(doc["requests"])
		sort.Slice(rows, func(i, j int) bool {
			return jsonObj(rows[i])["message_id"].(string) < jsonObj(rows[j])["message_id"].(string)
		})
		dropped := jsonObj(rows[0])["message_id"].(string)
		doc["requests"] = rows[1:]
		body, _ := json.Marshal(doc)
		edited := filepath.Join(t.TempDir(), "requests.json")
		if err := os.WriteFile(edited, body, 0o644); err != nil {
			t.Fatal(err)
		}
		res := reconcile(t, edited)
		if res.code != 1 || !strings.Contains(res.stdout, dropped) {
			t.Errorf("exit %d, want 1 and a line naming %s\n%s\n%s", res.code, dropped, res.stdout, res.stderr)
		}
	})
}

func TestPerfevalOverPreUpgradeRunPrintsState(t *testing.T) {
	f := newCostfxFactory(t, "charlie")
	f.inWorktree("wt-pu", "charlie")
	at := func(d time.Duration) time.Time { return costfxT0.Add(d) }
	m := time.Minute
	rc := f.run("charlie", "c-1")
	rc.Legacy = true
	rc.instanceStart(at(0))
	rc.step(at(1*m), at(11*m), "s5", 1, "sess-c1", gldDuration(600000))
	rc.instanceEnd(at(12*m), "sess-c1")
	gateOff(t, f.Root)
	rep, req, repDoc, _ := emitReportPayloads(t, f, "charlie", "c-1")
	var row map[string]any
	for _, x := range jsonArr(repDoc["rows"]) {
		if r := jsonObj(x); r["kind"] == "step" {
			row = r
		}
	}
	if row == nil || jsonObj(row["cost"])["state"] != "before_upgrade" {
		t.Fatalf("fixture: want one before_upgrade step row, got %v", row)
	}
	args := []string{"tokens", "--report-file", rep, "--requests-file", "c-1=" + req, "--agent", "charlie",
		"--steps-log", filepath.Join(f.TelemetryDir, "steps", "charlie.jsonl"), "--transcripts", filepath.Join(f.ConfigDir, "projects"),
		"--af", filepath.Join(t.TempDir(), "no-such-af")}

	res := runPerfeval(t, append(args, "--json")...)
	if res.code != 0 {
		t.Fatalf("tokens --json over a pre-upgrade run: exit %d\n%s", res.code, res.stderr)
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(res.stdout), &out); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, res.stdout)
	}
	steps := jsonArr(out["per_step"])
	if len(steps) != 1 || jsonObj(steps[0])["state"] != "before_upgrade" || jsonObj(steps[0])["figure"] != nil {
		t.Errorf("per_step = %v, want one before_upgrade entry with no figure", steps)
	}

	text := runPerfeval(t, args...)
	if text.code != 0 || !strings.Contains(text.stdout, "before_upgrade") {
		t.Errorf("text form: exit %d, want 0 and the state printed in place of a figure\n%s", text.code, text.stdout)
	}
	if st := runPerfeval(t, "steps", "--report", rep); st.code != 0 {
		t.Errorf("steps over a pre-upgrade run: exit %d\n%s", st.code, st.stderr)
	}
}

// perfevalSelftestChecks are the checks this phase adds to perfeval's selftest. The bare selftest
// passes on the old script too, so the test is only as strong as this list.
var perfevalSelftestChecks = []string{
	"tokens: per-step figures are the report's",
	"tokens: run-line figures are the report's",
	"tokens: grader figures include the quality-gate grader",
	"tokens: dollars summed exactly, a null never summed",
	"tokens: two ranked blocks, the no-rate one ranked by tokens",
	"tokens: dominant over dollars for a priced centre, tokens for a no-rate one",
	"tokens: every cost state has one rendering",
	"tokens: finer cuts group the --requests rows",
	"tokens: no af is run when payload files are given",
	"steps: the improvement session is a run line, not a step",
	"steps: an ended step is a closed span",
	"time: quality-gate graders are not main sessions",
	"reconcile --run: an unchanged run has no difference",
	"reconcile --run: a request removed from a cell",
	"reconcile --run: a request's dollars changed by $0.02",
	"reconcile --run: a request moved to another step",
	"reconcile --run: a step end outside its af done call",
	"reconcile --run: a request after the improvement session",
	"reconcile --run: a first step start long before its session's first record",
	"reconcile --run: a boundary handoff inside af done has no difference",
	"reconcile --run: a two-request grader across a step end is placed whole",
	"time: roots merged per file, larger copy wins, backup-only session kept",
}

func TestPerfevalSelftest(t *testing.T) {
	res := runPerfeval(t, "selftest")
	if res.code != 0 {
		t.Fatalf("selftest exit %d\nstdout:\n%s\nstderr:\n%s", res.code, res.stdout, res.stderr)
	}
	lines := strings.Split(strings.TrimSpace(res.stdout), "\n")
	if last := lines[len(lines)-1]; !strings.HasPrefix(last, "selftest: all checks passed") {
		t.Errorf("last line = %q", last)
	}
	for _, name := range perfevalSelftestChecks {
		if !strings.Contains(res.stdout, "\nok   "+name+"\n") {
			t.Errorf("the selftest did not pass the check %q", name)
		}
	}
}

func gateOff(t *testing.T, root string) {
	t.Helper()
	if err := os.Remove(telemetryGateFile(root)); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}
