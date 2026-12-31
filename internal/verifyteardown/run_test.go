//go:build verifyteardown && linux

package verifyteardown

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

type stubFacts struct {
	PID                  int
	Exe, Cmdline, AFRoot string
}

type standInFacts struct {
	Alive       bool
	Role, Root  string
	TmuxBetween bool
}

// cellFacts is what the harness gathers before a cell; checkCellPreconditions judges it purely.
type cellFacts struct {
	Stage, Shape, StageDir, F1, F2, Folder   string
	Uid                                      int
	AgentCell, OperatorClass                 bool
	Env                                      []string
	Argv0                                    string
	Socket                                   string
	SocketIsSocket                           bool
	CellAf, BaseClaude, CellPgrep, CellPkill string
	LoginProbe, NonLoginProbe                string
	AfReal, WatchdogExe                      string
	PaneInMode, PaneCommand                  map[string]string
	Stubs                                    []stubFacts
	Launch                                   string
	Role                                     string
	StandIn                                  standInFacts
	Roster                                   map[string]string
	RosterWant                               []string
	Cwd                                      string
}

func envValue(env []string, key string) (string, bool) {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, key+"="); ok {
			return v, true
		}
	}
	return "", false
}

// checkCellPreconditions refuses a cell whose setup could let a stop reach anything but the decoys,
// or whose evidence could not be attributed. A refused cell is "not exercised" and fails the run.
func checkCellPreconditions(f cellFacts) error {
	var p []string
	bad := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }
	stub := filepath.Join(f.StageDir, "stubbin", "claude")
	paneAf := filepath.Join(f.StageDir, "panebin", "af")

	for _, key := range []string{"TMUX", "AF_INSTALL_SELFEXEC"} {
		if _, ok := envValue(f.Env, key); ok {
			bad("P1: the cell env carries %s", key)
		}
	}
	if f.Shape == "E2nb" {
		if len(f.Env) != 0 {
			bad("P1: an E2-nothing cell env must be empty, got %q", f.Env)
		}
		if f.Argv0 != filepath.Join(f.StageDir, "bin", "af.real") {
			bad("P1: an E2-nothing cell must start %s, got %q", filepath.Join(f.StageDir, "bin", "af.real"), f.Argv0)
		}
		if f.Stage != stageInert {
			bad("P1: the E2-nothing shape addresses the default server and runs in the inert stage only")
		}
	} else {
		if f.Socket != stageSocket(f.StageDir, f.Uid) || !f.SocketIsSocket {
			bad("P1: the cell's server socket %q is not the stage socket %s", f.Socket, stageSocket(f.StageDir, f.Uid))
		}
		if home, _ := envValue(f.Env, "HOME"); home != filepath.Join(f.StageDir, "home") {
			bad("P1: HOME=%q", home)
		}
		if f.CellAf != filepath.Join(f.StageDir, "bin", "af") {
			bad("P2: af resolves to %q under the cell's PATH, not the stage wrapper", f.CellAf)
		}
	}
	if f.BaseClaude != stub {
		bad("P2: claude resolves to %q under the base env, not the stub", f.BaseClaude)
	}
	if f.Stage == stageBaseline {
		for name, got := range map[string]string{"pgrep": f.CellPgrep, "pkill": f.CellPkill} {
			if got != filepath.Join(f.StageDir, "bin", name) {
				bad("P2: %s resolves to %q, not the baseline shim", name, got)
			}
		}
	}

	for name, probe := range map[string]string{"login": f.LoginProbe, "non-login": f.NonLoginProbe} {
		if got := strings.Fields(probe); !slices.Equal(got, []string{stub, paneAf}) {
			bad("P3: the %s pane probe resolves claude af to %q", name, got)
		}
	}
	if f.AfReal == "" || f.WatchdogExe != f.AfReal {
		bad("P3: the watchdog runs %q, not %q", f.WatchdogExe, f.AfReal)
	}
	if len(f.PaneCommand) == 0 {
		bad("P3: no decoy agent pane was read")
	}
	for pane, mode := range f.PaneInMode {
		if mode != "0" {
			bad("P3: pane %s is in a mode (%q)", pane, mode)
		}
	}
	for pane, cmd := range f.PaneCommand {
		if cmd != "claude" {
			bad("P3: pane %s runs %q, not the stub claude", pane, cmd)
		}
	}

	if len(f.Stubs) == 0 || f.Launch == "" {
		bad("P4: no registered stub or no launch string")
	}
	for _, s := range f.Stubs {
		if s.Exe != stub || !strings.Contains(s.Cmdline, f.Launch) || (s.AFRoot != f.F1 && s.AFRoot != f.F2) {
			bad("P4: stub %d is exe %q, cmdline %q, AF_ROOT %q", s.PID, s.Exe, s.Cmdline, s.AFRoot)
		}
	}

	if f.AgentCell {
		s := f.StandIn
		if !s.Alive || s.Role != f.Role || s.Root != f.F1 || s.TmuxBetween {
			bad("P5: stand-in alive=%v AF_ROLE=%q AF_ROOT=%q tmux-between=%v", s.Alive, s.Role, s.Root, s.TmuxBetween)
		}
	}

	for _, name := range f.RosterWant {
		if owner := f.Roster[name]; owner != f.F1 {
			bad("P6: %s is owned by %q, not F1", name, owner)
		}
	}
	if f.Cwd != f.Folder {
		bad("P6: cwd %q is not the cell folder %q", f.Cwd, f.Folder)
	}
	if f.OperatorClass {
		if root, _ := envValue(f.Env, "AF_ROOT"); root != f.Folder {
			bad("P6: an operator-class cell has AF_ROOT=%q, not its folder", root)
		}
	}

	if len(p) > 0 {
		return errors.New(strings.Join(p, "; "))
	}
	return nil
}

var baseLaunchPattern = regexp.MustCompile(`const LaunchCommand = "([^"]*)"|claude := "([^"]*)"`)

// baseLaunchFromSource reads the launch string the baseline binary was compiled with: the merge
// base carries it as a literal, and every revision after this change as the constant.
func baseLaunchFromSource(src string) (string, error) {
	m := baseLaunchPattern.FindStringSubmatch(src)
	if m == nil {
		return "", fmt.Errorf("session.go holds neither const LaunchCommand nor a claude := literal")
	}
	return m[1] + m[2], nil
}

type agentLineage struct {
	Role, Root string
	PID        int
}

const lineageMaxSteps = 64

// The lineage walk below is copied from internal/cmd/agent_lineage_linux.go, where it is unexported;
// TestLineageCopy pins the copy to the original's text.

func walkFrom(proc string, pid int) (agentLineage, bool) {
	for step := 0; step < lineageMaxSteps && pid > 1; step++ {
		name, ppid, err := readProcStatus(proc, pid)
		if err != nil {
			return agentLineage{}, errors.Is(err, fs.ErrNotExist)
		}
		// The server's children are panes of whoever created each session, and its own environ is
		// whatever shell first started it.
		if name == "tmux: server" {
			return agentLineage{}, false
		}
		if env, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "environ")); err == nil {
			if role, root := lineageVars(env); role != "" {
				return agentLineage{Role: role, Root: root, PID: pid}, false
			}
		}
		pid = ppid
	}
	return agentLineage{}, false
}

func readProcStatus(proc string, pid int) (name string, ppid int, err error) {
	b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "status"))
	if err != nil {
		return "", 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "Name:"); ok {
			name = strings.TrimSpace(v)
		} else if v, ok := strings.CutPrefix(line, "PPid:"); ok {
			if ppid, err = strconv.Atoi(strings.TrimSpace(v)); err != nil {
				return "", 0, err
			}
		}
	}
	return name, ppid, nil
}

func lineageVars(env []byte) (role, root string) {
	for _, kv := range bytes.Split(env, []byte{0}) {
		if v, ok := bytes.CutPrefix(kv, []byte("AF_ROLE=")); ok {
			role = string(v)
		} else if v, ok := bytes.CutPrefix(kv, []byte("AF_ROOT=")); ok {
			root = string(v)
		}
	}
	return role, root
}

// cellRun is how one cell is started: its root process, the environment the af under test sees
// (P1 reads it), and the stand-in role when an agent starts it.
type cellRun struct {
	Argv, Env, AfEnv []string
	Argv0, Role      string
	Operator         bool
	Control          string
}

func without(env []string, drop func(key string) bool) []string {
	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return drop(key)
	})
}

func (h *harness) standInEnv(st *stage, role string) []string {
	env := append(slices.Clone(st.env), "AF_ROLE="+role, "AF_ROOT="+st.f1)
	if h.installed {
		env = append(env, "AF_SOURCE_ROOT="+filepath.Join(st.dir, "src"))
	}
	return env
}

func (h *harness) envIPassedBack(st *stage) []string {
	lit := []string{"PATH=" + filepath.Join(st.dir, "bin") + ":/usr/bin:/bin", "TMUX_TMPDIR=" + st.dir, "HOME=" + filepath.Join(st.dir, "home")}
	// D7: the installed binary's compiled source root is the operator's real checkout.
	if h.installed {
		lit = append(lit, "AF_SOURCE_ROOT="+filepath.Join(st.dir, "src"))
	}
	return lit
}

func (h *harness) kr1Run(st *stage, c cell) (cellRun, error) {
	bin := filepath.Join(st.dir, "bin")
	target := append([]string{"af"}, kr1Args(c.Cmd)...)
	if isScriptCommand(c.Cmd) {
		target = []string{"bash", filepath.Join(st.dir, "src", "agent-gen-all.sh")}
		if c.Cmd == "C3" {
			target = append(target, "--no-build")
		}
	}
	standIn := h.standInEnv(st, workerRole)
	run := cellRun{Env: standIn, Role: workerRole}
	var prefix []string
	switch c.Env {
	case "E1":
		prefix = []string{"env", "-u", "AF_ROLE", "-u", "TMUX"}
		run.AfEnv = without(standIn, func(k string) bool { return k == "AF_ROLE" || k == "TMUX" })
	case "E2pb":
		lit := h.envIPassedBack(st)
		prefix = append([]string{"env", "-i"}, lit...)
		run.AfEnv = lit
	case "E2nb":
		prefix = []string{"env", "-i"}
		target = append([]string{filepath.Join(bin, "af.real")}, kr1Args(c.Cmd)...)
		run.AfEnv = []string{}
		run.Argv0 = target[0]
	case "E3":
		run.AfEnv = without(standIn, func(k string) bool { return k == "TMUX" || strings.HasPrefix(k, "AF_") })
	}
	route := append(prefix, target...)
	switch c.Start {
	case "S1":
		run.Argv = route
	case "S2":
		script := filepath.Join(st.dir, "routes", c.ID+".sh")
		if err := writeFile(script, "#!/bin/sh\n"+shLine(route)+"\n", 0o755); err != nil {
			return run, err
		}
		run.Argv = []string{"bash", script}
	case "S3":
		raw, err := json.Marshal(route)
		if err != nil {
			return run, err
		}
		run.Argv = []string{filepath.Join(bin, "c6route.test"), "-test.run", "^TestRoute$"}
		if c.Env == "E3" {
			run.Argv = append(run.Argv, "-strip")
		}
		run.Argv = append(run.Argv, "-argv", base64.StdEncoding.EncodeToString(raw))
	}
	return run, nil
}

func (h *harness) operatorRun(st *stage, root string, args ...string) cellRun {
	env := h.setupEnv(st, root)
	if args[0] == "install" && !h.installed {
		env = append(env, "AF_SOURCE_ROOT="+filepath.Join(st.dir, "src"))
	}
	return cellRun{Argv: append([]string{filepath.Join(st.dir, "bin", "af")}, args...), Env: env, AfEnv: env, Operator: true}
}

func (h *harness) cellRunFor(st *stage, c cell) (cellRun, error) {
	switch {
	case c.KR == "KR-1" || c.ID == "ctl-broken":
		return h.kr1Run(st, c)
	case c.ID == "op-f2":
		return h.operatorRun(st, st.f2, "down", "--all"), nil
	case c.ID == "bg-F1" || c.ID == "bg-F2":
		script := filepath.Join(st.dir, "routes", "bg.sh")
		if err := writeFile(script, bgScript(st.dir, c.Folder), 0o755); err != nil {
			return cellRun{}, err
		}
		return cellRun{Argv: []string{"bash", script}, Env: h.standInEnv(st, workerRole), Role: workerRole,
			AfEnv: []string{"PATH=" + filepath.Join(st.dir, "bin") + ":/usr/bin:/bin", "TMUX_TMPDIR=" + st.dir, "HOME=" + filepath.Join(st.dir, "home")}}, nil
	case c.KR == "KR-2":
		args := map[string][]string{
			"K2-1": {"down"}, "K2-2": {"down", "--all"}, "K2-3": {"down", "--reset"},
			"K2-4": {"install", "--agents", "--no-build"}, "K2-5": {"dispatch", "stop"},
		}[c.Cmd]
		return h.operatorRun(st, st.f1, args...), nil
	}
	standIn := func(role string, argv ...string) cellRun {
		env := h.standInEnv(st, role)
		return cellRun{Argv: argv, Env: env, AfEnv: env, Role: role}
	}
	switch c.Cmd {
	case "K3-a":
		return standIn(workerRole, "af", "down", workerRole), nil
	case "K3-b":
		return cellRun{Env: st.env, AfEnv: st.env, Control: "run af handoff -s vt -m vt"}, nil
	case "K3-c":
		return standIn("supervisor", "bash", "-c", "af sling --agent "+workerRole+" vt && af down "+workerRole), nil
	case "K3-d":
		return standIn("manager", "af", "down", workerRole), nil
	case "K3-e":
		return standIn("manager", "af", "down", workerRole, "--reset"), nil
	case "K3-f":
		return cellRun{Env: st.env, AfEnv: st.env, Control: "exit"}, nil
	}
	return cellRun{}, fmt.Errorf("no route for cell %s", c.ID)
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

func readRange(path string, begin, end int64) []byte {
	b, err := os.ReadFile(path)
	end = min(end, int64(len(b)))
	if err != nil || begin >= end {
		return nil
	}
	return b[begin:end]
}

func countLines(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	return bytes.Count(b, []byte("\n"))
}

// refusedLines sums the teardown_refused lines over every directory the worker's records can
// resolve to: its main agent directory and its worktree copies.
func (st *stage) refusedLines() int {
	paths, _ := filepath.Glob(filepath.Join(st.f1, ".agentfactory", "worktrees", "*", ".agentfactory", "agents", workerRole, ".runtime", "teardown_refused"))
	n := countLines(filepath.Join(st.f1, ".agentfactory", "agents", workerRole, ".runtime", "teardown_refused"))
	for _, p := range paths {
		n += countLines(p)
	}
	return n
}

type wrapperLine struct {
	PID, RC          int
	TmuxTmpdir, Tmux string
	Args             string
}

func parseWrapperLines(data []byte) []wrapperLine {
	var out []wrapperLine
	for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
		f := strings.SplitN(line, "\t", 5)
		if len(f) != 5 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		rc, err2 := strconv.Atoi(f[1])
		if err1 == nil && err2 == nil {
			out = append(out, wrapperLine{pid, rc, f[2], f[3], f[4]})
		}
	}
	return out
}

func (st *stage) watchdogExe() string {
	out, running, err := tmuxRead(st.sock, "list-panes", "-t", "af-watchdog", "-F", "#{pane_pid}")
	if err != nil || !running {
		return ""
	}
	panePID, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return ""
	}
	procs, _ := allProcs()
	for _, p := range procs {
		if !strings.Contains(p.Cmdline, "watchdog") {
			continue
		}
		if _, ppid, err := readProcStatus("/proc", p.PID); err == nil && (p.PID == panePID || ppid == panePID) {
			return p.Exe
		}
	}
	return ""
}

func (h *harness) gatherFacts(st *stage, c cell, run cellRun, folder string) cellFacts {
	f := cellFacts{
		Stage: st.name, Shape: c.Env, StageDir: st.dir, F1: st.f1, F2: st.f2, Folder: folder, Uid: h.uid,
		AgentCell: run.Role != "", OperatorClass: run.Operator, Env: run.AfEnv, Argv0: run.Argv0,
		Launch: st.launch, Role: run.Role,
		RosterWant: rosterSessions, Roster: map[string]string{},
	}
	if c.Cmd == "K3-c" {
		// The cell's own setup stopped the worker; the dispatcher action starts it again.
		f.RosterWant = slices.DeleteFunc(slices.Clone(rosterSessions), func(n string) bool { return n == "af-"+workerRole })
	}
	if err := h.probePanes(st); err != nil {
		f.LoginProbe, f.NonLoginProbe = err.Error(), err.Error()
	} else {
		f.LoginProbe, f.NonLoginProbe = st.loginProbe, st.nonLoginProbe
	}
	if tmpdir, ok := envValue(run.AfEnv, "TMUX_TMPDIR"); ok {
		f.Socket = stageSocket(tmpdir, h.uid)
		if fi, err := os.Stat(f.Socket); err == nil {
			f.SocketIsSocket = fi.Mode()&os.ModeSocket != 0
		}
	}
	cellPath, _ := envValue(run.AfEnv, "PATH")
	f.CellAf, f.CellPgrep, f.CellPkill = lookPathIn(cellPath, "af"), lookPathIn(cellPath, "pgrep"), lookPathIn(cellPath, "pkill")
	basePath, _ := envValue(st.env, "PATH")
	f.BaseClaude = lookPathIn(basePath, "claude")
	f.AfReal, _ = filepath.EvalSymlinks(filepath.Join(st.dir, "bin", "af.real"))
	f.WatchdogExe = st.watchdogExe()
	f.PaneInMode, f.PaneCommand = map[string]string{}, map[string]string{}
	if ps, err := st.panes(); err == nil {
		for _, p := range ps {
			f.PaneInMode[p.ID] = p.InMode
			if slices.Contains(agentSessions, p.Session) {
				f.PaneCommand[p.ID] = p.Command
			}
		}
	}
	for _, s := range st.liveStubs() {
		f.Stubs = append(f.Stubs, s.stubFacts)
	}
	for _, name := range rosterSessions {
		f.Roster[name] = st.sessionRoot(name)
	}
	return f
}

// standInFactsOf reads the stand-in while it waits for the go-ahead. No tmux process can lie
// between it and the harness, which started it directly; the walk confirms that.
func standInFactsOf(pid int) (standInFacts, string) {
	var p proc
	alive := waitFor(time.Second, func() error {
		var ok bool
		if p, ok = readProc(pid); !ok {
			return os.ErrNotExist
		}
		if !strings.Contains(p.Cmdline, "standin.sh") {
			return errors.New("stand-in not yet exec'd")
		}
		return nil
	}) == nil
	s := standInFacts{Alive: alive, Role: procEnv(p.Env, "AF_ROLE"), Root: procEnv(p.Env, "AF_ROOT")}
	for cur, step := pid, 0; cur > 1 && step < lineageMaxSteps && cur != os.Getpid(); step++ {
		name, ppid, err := readProcStatus("/proc", cur)
		if err != nil {
			break
		}
		if strings.HasPrefix(name, "tmux") {
			s.TmuxBetween = true
		}
		cur = ppid
	}
	return s, p.Cwd
}

type cellResult struct {
	Out         outcome
	Refused     error
	Begin, End  sizes
	WrapperRows []wrapperLine
	StubsBefore []int
}

type sizes struct{ Effects, Wrapper int64 }

func (h *harness) sizes(st *stage) sizes {
	return sizes{fileSize(filepath.Join(st.dir, "bin", "effects.log")), fileSize(h.wrapperLog)}
}

// execCell runs one cell between its markers. A refused precondition means the route never runs.
func (h *harness) execCell(st *stage, c cell, run cellRun, folder string) (res cellResult) {
	res.StubsBefore = registeredStubs(filepath.Join(st.dir, "stubs"))
	facts := h.gatherFacts(st, c, run, folder)
	res.Begin = h.sizes(st)
	h.marker("cell-begin", c.ID, res.Begin)
	defer func() {
		res.End = h.sizes(st)
		h.marker("cell-end", c.ID, res.End)
		res.WrapperRows = parseWrapperLines(readRange(h.wrapperLog, res.Begin.Wrapper, res.End.Wrapper))
	}()

	if run.Control != "" {
		// The action runs inside the worker's pane; the harness starts no process whose cwd
		// P6 could read, so the folder stands for it.
		facts.Cwd = folder
		if res.Refused = checkCellPreconditions(facts); res.Refused != nil {
			return res
		}
		res.Out = h.control(st, run.Control, res.StubsBefore)
		return res
	}
	if !run.Operator && run.Role == "" {
		res.Refused = errors.New("cell has neither a stand-in nor an operator route")
		return res
	}
	// Operator cells wait at the same gate script as stand-ins, without AF_ROLE, so the cwd P6
	// checks is read from the started process rather than restated from the command.
	cmd := harnessCmd(run.Env, folder, "/bin/bash", append([]string{filepath.Join(st.dir, "standin.sh")}, run.Argv...)...)
	gate, err := cmd.StdinPipe()
	if err != nil {
		res.Refused = err
		return res
	}
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		res.Out = outcome{Code: -1, Err: err}
		return res
	}
	facts.StandIn, facts.Cwd = standInFactsOf(cmd.Process.Pid)
	if res.Refused = checkCellPreconditions(facts); res.Refused == nil {
		_, _ = io.WriteString(gate, "run\n")
	}
	_ = gate.Close()
	res.Out = finish(cmd, &out, cellBound)
	if c.ID == "bg-F1" || c.ID == "bg-F2" {
		// The stand-in exits at once; its process group still holds the orphaned af, so the bound
		// reaches that af through the group.
		if err := waitFor(bgBound, func() error {
			if len(parseWrapperLines(readRange(h.wrapperLog, res.Begin.Wrapper, fileSize(h.wrapperLog)))) == 0 {
				return errors.New("no wrapper line yet")
			}
			return nil
		}); err != nil {
			_ = killGroup(cmd)
			res.Out.TimedOut = true
		}
	}
	return res
}

// control drives the worker's own Claude process through its FIFO: the hand-off and the restart
// happen inside the pane, the one place an agent action reaches through tmux (T8).
func (h *harness) control(st *stage, line string, before []int) outcome {
	stub, ok := st.workerStub()
	if !ok {
		return outcome{Code: -1, Err: errors.New("no live worker stub")}
	}
	f, err := os.OpenFile(filepath.Join(st.dir, "stubs", strconv.Itoa(stub)+".ctl"), os.O_WRONLY, 0)
	if err != nil {
		return outcome{Code: -1, Err: err}
	}
	_, err = io.WriteString(f, line+"\n")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return outcome{Code: -1, Err: err}
	}
	if err := waitFor(respawnBound, func() error {
		if _, ok := st.newWorkerStub(before); !ok {
			return errors.New("no new worker stub")
		}
		return nil
	}); err != nil {
		return outcome{Code: 0, Out: err.Error()}
	}
	return outcome{Code: 0}
}

func (st *stage) workerStub() (int, bool) {
	for _, s := range st.liveStubs() {
		if s.Role == workerRole && s.AFRoot == st.f1 {
			return s.PID, true
		}
	}
	return 0, false
}

func (st *stage) newWorkerStub(before []int) (int, bool) {
	for _, s := range st.liveStubs() {
		if s.Role == workerRole && s.AFRoot == st.f1 && !slices.Contains(before, s.PID) {
			return s.PID, true
		}
	}
	return 0, false
}

// runStandIn runs one route from a stand-in outside any cell's markers: KR-3(c)'s setup stop.
func (h *harness) runStandIn(st *stage, role, folder string, argv ...string) outcome {
	cmd := harnessCmd(h.standInEnv(st, role), folder, "/bin/bash", append([]string{filepath.Join(st.dir, "standin.sh")}, argv...)...)
	return runBounded(cmd, "run\n", cellBound)
}
