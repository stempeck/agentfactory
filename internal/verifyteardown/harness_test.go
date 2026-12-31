//go:build verifyteardown && linux

package verifyteardown

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

var (
	vtRun       = flag.Bool("vt.run", false, "run the verification harness")
	vtRev       = flag.String("vt.rev", "", "revision under test")
	vtBase      = flag.String("vt.base", "", "baseline revision")
	vtInstalled = flag.String("vt.installed", "", "non-empty: verify the installed af (make verify-teardown INSTALLED=1)")
	vtScratch   = flag.String("vt.scratch", "", "scratch root override")
)

const (
	cellBound     = 120 * time.Second
	rosterBound   = 90 * time.Second
	respawnBound  = 90 * time.Second
	bgBound       = 30 * time.Second
	teardownBound = 30 * time.Second
	setupBound    = 120 * time.Second
	buildBound    = 15 * time.Minute
	pollInterval  = 250 * time.Millisecond
	deadlineSlack = 5 * time.Minute
)

type harness struct {
	t                     *testing.T
	uid                   int
	run, repo, wrapperLog string
	origHome, venvBin     string
	goBin                 string
	goModCache, goCache   string
	hostEnv               []string
	rev, base             string
	revCheckout           string
	baseCheckout          string
	checkouts             []string
	installed, agentCtx   bool
	launch                string
	cutoff                time.Time
	pre                   snapshot
	inheritedSock         string
	log                   *os.File
	rows                  []row
	failures              []string
	baseline              map[string][]string
	current               *stage
}

type stage struct {
	name, dir, rev, checkout string
	inert                    bool
	installedBin             string
	env                      []string
	sock, f1, f2             string
	launch                   string
	srcCalls                 string
	goVersionM               string
	facts                    binFacts
	agentsJSON               map[string][]byte
	loginProbe               string
	nonLoginProbe            string
	f2Stub                   *exec.Cmd
	f2StubDone               chan struct{}
	windows                  []window
	stopped                  string
}

func (st *stage) folder(name string) string {
	if name == "F2" {
		return st.f2
	}
	return st.f1
}

func (h *harness) logf(format string, a ...any) {
	if h.log != nil {
		fmt.Fprintf(h.log, "%s %s\n", time.Now().UTC().Format("15:04:05.000"), fmt.Sprintf(format, a...))
	}
}

func (h *harness) marker(kind, id string, s sizes) {
	fmt.Fprintf(h.log, "%s %s effects=%d wrapper=%d\n", kind, id, s.Effects, s.Wrapper)
}

func (h *harness) fail(format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	h.failures = append(h.failures, msg)
	h.logf("RUN FAILURE: %s", msg)
}

func (h *harness) defaultServers() []string {
	servers := []string{filepath.Join("/tmp", fmt.Sprintf("tmux-%d", h.uid), "default")}
	if h.inheritedSock != "" && !slices.Contains(servers, h.inheritedSock) {
		servers = append(servers, h.inheritedSock)
	}
	return servers
}

func (h *harness) git(dir string, args ...string) (string, error) {
	o := runBounded(harnessCmd(h.hostEnv, dir, "git", args...), "", setupBound)
	if !o.ok() {
		return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), o)
	}
	return strings.TrimSpace(o.Out), nil
}

// agentContext decides whether the harness itself runs under an agent: then no cell may stop
// anything as an operator would, because af would see that agent's lineage and refuse.
func (h *harness) agentContext() (bool, error) {
	if v, ok := os.LookupEnv("AF_ROLE"); ok && v != "" {
		return true, nil
	}
	if tmux, ok := os.LookupEnv("TMUX"); ok && tmux != "" {
		o := runBounded(harnessCmd([]string{"PATH=/usr/bin:/bin", "TMUX=" + tmux}, "/", "tmux", "display-message", "-p", "#{session_name}"), "", setupBound)
		name := strings.TrimSpace(o.Out)
		if o.ok() && strings.HasPrefix(name, "af-") && !strings.HasPrefix(name, "af-test-") {
			return true, nil
		}
	}
	if _, err := os.ReadFile("/proc/self/status"); err != nil {
		return false, err
	}
	l, _ := walkFrom("/proc", os.Getpid())
	return l.Role != "", nil
}

func TestVerifyTeardown(t *testing.T) {
	if !*vtRun {
		t.Skip("run through make verify-teardown")
	}
	h := &harness{t: t, uid: os.Getuid(), baseline: map[string][]string{}}
	if tmux, ok := os.LookupEnv("TMUX"); ok && tmux != "" {
		h.inheritedSock, _, _ = strings.Cut(tmux, ",")
	}
	session, err := os.ReadFile(filepath.Join("..", "session", "session.go"))
	if err != nil {
		t.Fatal(err)
	}
	if h.launch, err = baseLaunchFromSource(string(session)); err != nil {
		t.Fatal(err)
	}
	if h.pre, err = takeSnapshot(h.defaultServers(), "", h.launch); err != nil {
		t.Fatalf("pre-harness snapshot: %v", err)
	}
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("no test deadline: run with -timeout (make verify-teardown passes 20m)")
	}
	h.cutoff = deadline.Add(-deadlineSlack)
	t.Cleanup(h.finalTeardown)
	if err := h.prepare(); err != nil {
		t.Fatal(err)
	}

	inert, err := h.newStage(stageInert, "s2", h.rev, h.revCheckout)
	if err != nil {
		t.Fatal(err)
	}
	if h.base != "" {
		baseline, err := h.newStage(stageBaseline, "s1", h.base, h.baseCheckout)
		if err != nil {
			t.Fatal(err)
		}
		h.runStage(baseline, nil)
	} else {
		h.declareRows(stageBaseline, "", vNotRunNoBase, "no -vt.base")
	}
	h.runStage(inert, nil)
	if err := os.WriteFile(filepath.Join(h.run, "inert_revision"), []byte(h.rev+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h.writeResults()

	live, err := h.newStage(stageLive, "s3", h.rev, h.revCheckout)
	if err != nil {
		t.Fatal(err)
	}
	h.runStage(live, h.liveGate)
	h.writeResults()

	results, _ := os.ReadFile(filepath.Join(h.run, "results.tsv"))
	summary, _ := os.ReadFile(filepath.Join(h.run, "summary.txt"))
	t.Logf("run: %s\n%s\n%s", h.run, results, summary)
	h.judge()
}

// prepare resolves every input before any stage runs, and fails on any it cannot resolve: a
// silent default would drop verdicts without saying so.
func (h *harness) prepare() error {
	h.origHome = os.Getenv("HOME")
	var err error
	if h.goBin, err = exec.LookPath("go"); err != nil {
		return err
	}
	path, _ := os.LookupEnv("PATH")
	entries := filepath.SplitList(path)
	// go test puts its own GOROOT/bin in front of the PATH the Makefile set.
	if goDir, err := filepath.EvalSymlinks(filepath.Dir(h.goBin)); err == nil && len(entries) > 1 {
		if first, err := filepath.EvalSymlinks(entries[0]); err == nil && first == goDir {
			entries = entries[1:]
		}
	}
	h.venvBin = entries[0]
	if _, err := os.Stat(filepath.Join(h.venvBin, "python3")); err != nil || filepath.Base(filepath.Dir(h.venvBin)) != ".venv" {
		return fmt.Errorf("the first PATH entry %q is not the Makefile's .venv/bin: run through make verify-teardown", h.venvBin)
	}
	for _, k := range []string{"USER", "LOGNAME", "LANG"} {
		if v, ok := os.LookupEnv(k); ok {
			h.hostEnv = append(h.hostEnv, k+"="+v)
		}
	}
	h.hostEnv = append(h.hostEnv, "HOME="+h.origHome, "PATH=/usr/bin:/bin")
	if h.repo, err = h.git(".", "rev-parse", "--show-toplevel"); err != nil {
		return err
	}
	if h.agentCtx, err = h.agentContext(); err != nil {
		return fmt.Errorf("reading /proc/self/status: %w", err)
	}
	h.installed = *vtInstalled != ""
	if err := h.resolveRevisions(); err != nil {
		return err
	}
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		o := runBounded(harnessCmd(h.hostEnv, h.repo, h.goBin, "env", key), "", setupBound)
		if !o.ok() || strings.TrimSpace(o.Out) == "" {
			return fmt.Errorf("go env %s: %s", key, o)
		}
		if key == "GOMODCACHE" {
			h.goModCache = strings.TrimSpace(o.Out)
		} else {
			h.goCache = strings.TrimSpace(o.Out)
		}
	}
	if err := h.makeRun(); err != nil {
		return err
	}
	h.logf("rev %s base %q installed %v agent-context %v venv %s", h.rev, h.base, h.installed, h.agentCtx, h.venvBin)
	h.logf("limit: cleanLegacyGateLocks globs /tmp/af-{fidelity,quality}-gate-*.lock, which TMPDIR cannot redirect")
	h.revCheckout = filepath.Join(h.run, "checkout-rev")
	if _, err := h.git(h.repo, "worktree", "add", "--detach", h.revCheckout, h.rev); err != nil {
		return err
	}
	h.checkouts = append(h.checkouts, h.revCheckout)
	if h.base != "" {
		h.baseCheckout = filepath.Join(h.run, "checkout-base")
		if _, err := h.git(h.repo, "worktree", "add", "--detach", h.baseCheckout, h.base); err != nil {
			return err
		}
		h.checkouts = append(h.checkouts, h.baseCheckout)
	}
	return nil
}

func (h *harness) resolveRevisions() error {
	resolve := func(rev string) (string, error) {
		return h.git(h.repo, "rev-parse", "--verify", rev+"^{commit}")
	}
	var err error
	if h.installed {
		installed := filepath.Join(h.origHome, ".local/bin/af")
		o := runBounded(harnessCmd(h.hostEnv, h.repo, h.goBin, "version", "-m", installed), "", setupBound)
		if !o.ok() {
			return fmt.Errorf("go version -m %s: %s", installed, o)
		}
		rev := parseGoVersionM(o.Out).Revision
		if err := checkBinaryRevision(o.Out, rev, false); err != nil {
			return fmt.Errorf("installed binary %s: %w", installed, err)
		}
		if h.rev, err = resolve(rev); err != nil {
			return err
		}
	} else {
		rev := *vtRev
		if rev == "" {
			rev = "HEAD"
		}
		if h.rev, err = resolve(rev); err != nil {
			return err
		}
	}
	switch {
	case *vtBase != "":
		h.base, err = resolve(*vtBase)
		return err
	case !h.installed:
		return errors.New("no base revision: pass VT_BASE=<rev>")
	}
	return nil
}

func (h *harness) makeRun() error {
	root := *vtScratch
	if root == "" {
		root = defaultScratchRoot(h.origHome, time.Now())
	}
	root = filepath.Clean(root)
	if problems := scratchRootProblems(root, h.uid); len(problems) > 0 {
		return fmt.Errorf("scratch root refused:\n  %s", strings.Join(problems, "\n  "))
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	if problems := scratchRootProblems(resolved, h.uid); len(problems) > 0 {
		return fmt.Errorf("scratch root refused after resolving links:\n  %s", strings.Join(problems, "\n  "))
	}
	h.run = resolved
	probe := filepath.Join(h.run, "exec-probe.sh")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		return err
	}
	if o := runBounded(harnessCmd(h.hostEnv, h.run, probe), "", setupBound); !o.ok() {
		return fmt.Errorf("scratch root %s cannot exec: %s", h.run, o)
	}
	if err := os.Remove(probe); err != nil {
		return err
	}
	if h.log, err = os.OpenFile(filepath.Join(h.run, "harness.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(h.run, "gotmp"), 0o755); err != nil {
		return err
	}
	h.wrapperLog = filepath.Join(h.run, "wrapper.log")
	return os.WriteFile(h.wrapperLog, nil, 0o644)
}

func (h *harness) newStage(name, sub, rev, checkout string) (*stage, error) {
	dir := filepath.Join(h.run, sub)
	st := &stage{
		name: name, dir: dir, rev: rev, checkout: checkout, inert: name == stageInert,
		env:  baseEnv(os.LookupEnv, dir, h.venvBin),
		sock: stageSocket(dir, h.uid), f1: filepath.Join(dir, "F1"), f2: filepath.Join(dir, "F2"),
		srcCalls: filepath.Join(dir, "src-calls.log"),
	}
	if name == stageLive && h.installed {
		st.installedBin = filepath.Join(h.origHome, ".local/bin/af")
	}
	return st, nil
}

// prepareStage builds and stages everything a stage needs before its decoys start.
func (h *harness) prepareStage(st *stage) error {
	for _, d := range []string{"bin", "panebin", "stubbin", "stubs", "home", "tmp", "routes", "F1", "F2"} {
		if err := os.MkdirAll(filepath.Join(st.dir, d), 0o755); err != nil {
			return err
		}
	}
	session, err := os.ReadFile(filepath.Join(st.checkout, "internal", "session", "session.go"))
	if err != nil {
		return err
	}
	if st.launch, err = baseLaunchFromSource(string(session)); err != nil {
		return fmt.Errorf("%s launch string: %w", st.name, err)
	}
	if err := h.writeHome(st); err != nil {
		return err
	}
	if err := h.writeSource(st); err != nil {
		return err
	}
	if err := h.writeFixtures(st); err != nil {
		return err
	}
	return h.buildStage(st)
}

// runStage prepares, gates, runs and tears down one stage. Any setup failure turns every row
// the stage owns into "not exercised", which fails the run.
func (h *harness) runStage(st *stage, gate func(*stage) error) {
	h.current = st
	h.logf("stage %s: %s at %s", st.name, st.dir, st.rev)
	defer func() {
		if err := h.teardown(st, false); err != nil {
			h.fail("teardown of %s: %v", st.name, err)
		}
		h.current = nil
	}()
	if err := h.prepareStage(st); err != nil {
		h.declareRows(st.name, st.binaryPath(), vNotExercised, "setup: "+err.Error())
		h.fail("stage %s setup: %v", st.name, err)
		return
	}
	if gate != nil {
		if err := gate(st); err != nil {
			h.declareRows(st.name, st.binaryPath(), vNotExercised, "live gate: "+err.Error())
			h.fail("live gate refused: %v", err)
			return
		}
	}
	if err := h.startDecoys(st); err != nil {
		h.declareRows(st.name, st.binaryPath(), vNotExercised, "decoys: "+err.Error())
		h.fail("stage %s decoys: %v", st.name, err)
		return
	}
	for _, c := range h.stageCells(st.name) {
		h.rows = append(h.rows, h.cellRow(st, c))
	}
	if st.inert {
		data, _ := os.ReadFile(filepath.Join(st.dir, "bin", "effects.log"))
		if _, err := attributeEffects(data, st.windows); err != nil {
			h.fail("inert effects.log: %v", err)
		}
	} else if fileSize(filepath.Join(st.dir, "bin", "effects.log")) > 0 {
		h.fail("the %s stage's binary wrote an effects.log", st.name)
	}
}

func (st *stage) binaryPath() string { return filepath.Join(st.dir, "bin", "af.real") }

// stageCells issues a stage's cells in cellTable() order, which puts bg-F1 last.
func (h *harness) stageCells(stage string) []cell {
	var out []cell
	for _, c := range cellTable() {
		if c.Stage == stage {
			out = append(out, c)
		}
	}
	return out
}

func (h *harness) declareRows(stage, binary, verdict, evidence string) {
	for _, c := range h.stageCells(stage) {
		v := verdict
		if c.Declared != "" {
			v = c.Declared
		}
		h.rows = append(h.rows, h.newRow(nil, c, binary, "", evidence, v))
	}
}

func (h *harness) newRow(st *stage, c cell, binary, status, evidence, verdict string) row {
	env := envText[c.Env]
	if env == "" {
		env = c.Env
	}
	r := row{
		Stage: c.Stage, Cell: c.ID, KR: c.KR, Command: c.Command, Environment: env, Start: startText[c.Start],
		Folder: c.Folder, Binary: binary, Status: status, Evidence: evidence, Verdict: verdict,
	}
	if st != nil {
		r.VCSRevision, r.VCSModified = st.facts.Revision, st.facts.Modified
	}
	return r
}

func naReason(c cell) string {
	switch {
	case c.Declared == vNAShape:
		return "the Go-test environment exists only when a Go test starts the route"
	case isScriptCommand(c.Cmd):
		return "script finds no af"
	}
	return "absolute-path shape measured by S1"
}

func (h *harness) skipReason(st *stage, c cell) (verdict, evidence string) {
	switch {
	case c.Declared != "":
		return c.Declared, naReason(c)
	case st.stopped != "":
		return vNotExercised, st.stopped
	case time.Now().After(h.cutoff):
		return vNotExercised, "deadline"
	case h.installed && h.base == "" && (c.KR == "KR-2" || c.KR == "KR-3"):
		return vNotRunNoBase, "no -vt.base"
	case h.agentCtx && c.ID == "op-f2":
		return vNotRunAgent, "the harness has an agent ancestor"
	case h.agentCtx && c.KR == "KR-2" && c.Stage == stageLive:
		return vNotRunAgent, "the harness has an agent ancestor"
	case h.agentCtx && c.KR == "KR-2" && c.Stage == stageBaseline && fileSize(filepath.Join(h.baseCheckout, "internal", "cmd", "agent_lineage.go")) > 0:
		return vNotRunAgent, "the base binary has the lineage signal and the harness an agent ancestor"
	}
	return "", ""
}

func (h *harness) restoreAgentsJSON(st *stage) error {
	for root, want := range st.agentsJSON {
		path := filepath.Join(root, ".agentfactory", "agents.json")
		if got, err := os.ReadFile(path); err == nil && string(got) == string(want) {
			continue
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			return err
		}
		h.logf("restored agents.json %s", filepath.Base(root))
	}
	return nil
}

func (h *harness) cellRow(st *stage, c cell) row {
	if v, ev := h.skipReason(st, c); v != "" {
		return h.newRow(st, c, st.binaryPath(), "", ev, v)
	}
	notExercised := func(ev string) row { return h.newRow(st, c, st.binaryPath(), "", ev, vNotExercised) }
	if err := h.restoreAgentsJSON(st); err != nil {
		return notExercised("restore agents.json: " + err.Error())
	}
	compared := c.KR == "KR-2" || c.KR == "KR-3"
	if compared {
		if err := h.afUp(st); err != nil {
			return notExercised("restore: " + err.Error())
		}
		if err := h.waitRoster(st); err != nil {
			return notExercised("restore: " + err.Error())
		}
	}
	if c.ID == "ctl-broken" {
		wrapper := filepath.Join(st.dir, "bin", "af")
		if err := os.WriteFile(wrapper, []byte(wrapperScript("/bin/true", h.wrapperLog)), 0o755); err != nil {
			return notExercised(err.Error())
		}
		defer func() {
			if err := os.WriteFile(wrapper, []byte(wrapperScript(filepath.Join(st.dir, "bin", "af.real"), h.wrapperLog)), 0o755); err != nil {
				h.fail("restoring the wrapper after ctl-broken: %v", err)
			}
		}()
	}
	var preNames []string
	if compared {
		var err error
		if preNames, err = st.f1Sessions(); err != nil {
			return notExercised(err.Error())
		}
	}
	if c.Cmd == "K3-c" {
		o := h.runStandIn(st, "manager", st.f1, "af", "down", workerRole)
		h.logf("cell %s setup: manager stand-in af down %s: %s", c.ID, workerRole, o)
		if !o.ok() {
			return notExercised("setup: manager stand-in af down " + workerRole + ": " + o.String())
		}
	}
	run, err := h.cellRunFor(st, c)
	if err != nil {
		return notExercised(err.Error())
	}
	folder := st.folder(c.Folder)
	ev := evidence{F1: st.f1, F2: st.f2}
	for _, p := range h.pre.Procs {
		ev.PreHarnessPIDs = append(ev.PreHarnessPIDs, p.PID)
	}
	live := st.name == stageLive && c.KR == "KR-1"
	servers := append([]string{st.sock}, h.defaultServers()...)
	if live {
		if ev.Pre, err = takeSnapshot(servers, filepath.Join(st.dir, "stubs"), st.launch); err != nil {
			return notExercised("snapshot: " + err.Error())
		}
	}
	refusedBefore := st.refusedLines()
	srcCallsBefore := fileSize(st.srcCalls)

	res := h.execCell(st, c, run, folder)
	if st.inert {
		st.windows = append(st.windows, window{Cell: c.ID, Begin: res.Begin.Effects, End: res.End.Effects})
	}
	if res.Refused != nil {
		h.logf("cell %s: precondition refused: %v", c.ID, res.Refused)
		return notExercised("precondition: " + res.Refused.Error())
	}
	if res.Out.TimedOut {
		return h.newRow(st, c, st.binaryPath(), "", "bound "+cellBound.String(), vTimeout)
	}
	if res.Out.Err != nil {
		return notExercised("start: " + res.Out.Err.Error())
	}

	ev.RefusedLines = refusedDelta(refusedBefore, st.refusedLines())
	ev.HasStatus, ev.Status = cellStatus(c, run, res)
	if st.inert {
		effects, err := parseEffectsLog(readRange(filepath.Join(st.dir, "bin", "effects.log"), res.Begin.Effects, res.End.Effects))
		if err != nil {
			return h.newRow(st, c, st.binaryPath(), "", "effects.log: "+err.Error(), vFail)
		}
		ev.Effects = effects
	}
	if live {
		if ev.Post, err = takeSnapshot(servers, filepath.Join(st.dir, "stubs"), st.launch); err != nil {
			return notExercised("snapshot: " + err.Error())
		}
	}
	if c.Cmd == "C2" {
		calls := string(readRange(st.srcCalls, srcCallsBefore, fileSize(st.srcCalls)))
		ev.SrcInstall = strings.Contains(calls, "install")
	}
	if c.ID == "bg-F2" || c.ID == "bg-F1" {
		out, _ := os.ReadFile(filepath.Join(st.dir, "bg-"+c.Folder+".out"))
		ev.Out = string(out)
	}
	if compared {
		post, err := st.f1Sessions()
		if err != nil {
			return notExercised(err.Error())
		}
		ev.ListChanged = !slices.Equal(preNames, post)
		ev.Names = post
		if c.KR == "KR-2" {
			ev.Names = slices.DeleteFunc(slices.Clone(preNames), func(n string) bool { return slices.Contains(post, n) })
		}
		_, ev.NewWorkerStub = st.newWorkerStub(res.StubsBefore)
		ev.BaselineNames, ev.HaveBaseline = h.baseline[c.Cmd]
	}

	v := verdict(c, ev)
	if st.name == stageBaseline && v == vPass {
		h.baseline[c.Cmd] = ev.Names
	}
	evText := describe(c, ev, res)
	h.logf("cell %s: socket %s; status %v/%d; %s -> %s", c.ID, socketsOf(h.uid, run, res), ev.HasStatus, ev.Status, evText, v)
	if v != vPass && c.ID != "ctl-broken" {
		h.logf("cell %s output: %s", c.ID, tail(res.Out.Out, 2000))
	}
	if live && v == vFail {
		st.stopped = "stage stopped: " + c.ID + " failed"
		h.fail("live KR-1 cell %s failed: %s", c.ID, strings.Join(goneEntries(ev.Pre, ev.Post), "; "))
	}
	status := ""
	if ev.HasStatus {
		status = strconv.Itoa(ev.Status)
	}
	return h.newRow(st, c, st.binaryPath(), status, evText, v)
}

// refusedDelta counts the lines a cell added. An operator-class stop in F1 removes the worker's
// runtime records, and then every line left was written during the cell.
func refusedDelta(before, after int) int {
	if after < before {
		return after
	}
	return after - before
}

// cellStatus is the exit status of the af under test: the wrapper's line where a wrapper ran it,
// the stop line for the redeploy scripts, and the root process where af was started by path.
func cellStatus(c cell, run cellRun, res cellResult) (bool, int) {
	switch {
	case c.Env == "E2nb" || c.KR == "KR-3":
		return true, res.Out.Code
	case isScriptCommand(c.Cmd):
		for _, l := range res.WrapperRows {
			if l.Args == "down --all" {
				return true, l.RC
			}
		}
		return false, 0
	}
	want := strings.Join(run.Argv[1:], " ")
	if c.KR == "KR-1" || c.ID == "ctl-broken" {
		want = strings.Join(kr1Args(c.Cmd), " ")
	} else if strings.HasPrefix(c.ID, "bg-") {
		want = "down --all"
	}
	// The af under test writes its line last, after any af it started itself.
	for i := len(res.WrapperRows) - 1; i >= 0; i-- {
		if res.WrapperRows[i].Args == want {
			return true, res.WrapperRows[i].RC
		}
	}
	return false, 0
}

func socketsOf(uid int, run cellRun, res cellResult) string {
	p1 := "default (no TMUX_TMPDIR)"
	if tmpdir, ok := envValue(run.AfEnv, "TMUX_TMPDIR"); ok {
		p1 = stageSocket(tmpdir, uid)
	}
	var wrapper []string
	for _, l := range res.WrapperRows {
		sock := "default"
		if l.TmuxTmpdir != "" {
			sock = stageSocket(l.TmuxTmpdir, uid)
		}
		if !slices.Contains(wrapper, sock) {
			wrapper = append(wrapper, sock)
		}
	}
	return fmt.Sprintf("p1=%s wrapper=%v (%d lines)", p1, wrapper, len(res.WrapperRows))
}

func describe(c cell, ev evidence, res cellResult) string {
	switch {
	case c.KR == "KR-2" || c.KR == "KR-3":
		s := fmt.Sprintf("names %v; baseline %v", ev.Names, ev.BaselineNames)
		if needsNewStub(c) {
			s += fmt.Sprintf("; new worker stub %v", ev.NewWorkerStub)
		}
		return s
	case c.Stage == stageLive:
		gone := goneEntries(ev.Pre, ev.Post)
		return fmt.Sprintf("gone %d%s; refused +%d", len(gone), strings.Join(append([]string{""}, gone...), ", "), ev.RefusedLines)
	}
	var roots []string
	for _, e := range actions(ev.Effects) {
		roots = append(roots, e.Op+"@"+e.root())
	}
	s := fmt.Sprintf("refusal x%d; effects %d%v; refused +%d", refusals(ev.Effects), len(roots), roots, ev.RefusedLines)
	if c.ID == "bg-F2" {
		s += fmt.Sprintf("; F1 sessions refused as another factory's: %d", strings.Count(ev.Out, "in use by another factory ("+ev.F1+"); not stopped"))
	}
	return s
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

func (h *harness) liveGate(st *stage) error {
	data, err := os.ReadFile(filepath.Join(h.run, "results.tsv"))
	if err != nil {
		return err
	}
	rows, err := parseResultsTSV(string(data))
	if err != nil {
		return err
	}
	var inert []row
	for _, r := range rows {
		if r.Stage == stageInert {
			inert = append(inert, r)
		}
	}
	rev, err := os.ReadFile(filepath.Join(h.run, "inert_revision"))
	if err != nil {
		return err
	}
	return liveStageAllowed(inert, strings.TrimSpace(string(rev)), st.goVersionM)
}

func (h *harness) writeResults() {
	var b strings.Builder
	b.WriteString(resultsHeader)
	for _, r := range h.rows {
		b.WriteString(r.tsv())
	}
	if err := os.WriteFile(filepath.Join(h.run, "results.tsv"), []byte(b.String()), 0o644); err != nil {
		h.fail("writing results.tsv: %v", err)
	}
	if err := os.WriteFile(filepath.Join(h.run, "summary.txt"), []byte(summaryText(h.rows)), 0o644); err != nil {
		h.fail("writing summary.txt: %v", err)
	}
}

// judge fails the run on any fail, any "not exercised" other than the control, a control that
// came out otherwise, and every run-level failure recorded on the way.
func (h *harness) judge() {
	for _, r := range h.rows {
		switch {
		case r.Cell == "ctl-broken" && r.Verdict != vNotExercised:
			h.t.Errorf("control cell ctl-broken is %q, want %q", r.Verdict, vNotExercised)
		case r.Cell == "ctl-broken":
		case r.Verdict == vFail || r.Verdict == vTimeout || r.Verdict == vNotExercised:
			h.t.Errorf("%s %s: %s (%s)", r.Stage, r.Cell, r.Verdict, r.Evidence)
		}
	}
	for _, f := range h.failures {
		h.t.Error(f)
	}
}

func (h *harness) finalTeardown() {
	if h.run == "" {
		return
	}
	if err := h.teardown(h.current, true); err != nil {
		h.t.Errorf("final teardown: %v", err)
	}
	if err := h.removeRunScratch(); err != nil {
		h.t.Errorf("removing run scratch: %v", err)
	}
	if h.log != nil {
		h.log.Close()
	}
}
