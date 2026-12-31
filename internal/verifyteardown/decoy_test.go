//go:build verifyteardown && linux

package verifyteardown

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var rosterSessions = []string{"af-manager", "af-supervisor", "af-" + workerRole, "af-watchdog", "af-dispatch"}

var agentSessions = []string{"af-manager", "af-supervisor", "af-" + workerRole}

const startupJSON = `{"agents":["manager","supervisor","` + workerRole + `"],"start_dispatch":true,"watchdog_agents":["manager","supervisor","` + workerRole + `"]}`

// The interval is the run's own bound, so the decoy dispatcher ticks once, at its start; panebin's
// gh fails that tick before it reaches any network.
const dispatchJSON = `{"repos":["vt/vt"],"trigger_label":"vt","mappings":[{"labels":["vt"],"agent":"` + workerRole + `"}],"interval_seconds":1200}`

const pluginFormula = "formula = \"vtplugin-agent\"\ntype = \"workflow\"\nversion = 1\ndescription = \"vtplugin-agent plugin agent\"\n\n[[steps]]\nid = \"step1\"\ntitle = \"Step 1\"\n"

func (st *stage) tmux(args ...string) (string, error) {
	o := runBounded(harnessCmd(st.env, "/", "tmux", append([]string{"-S", st.sock}, args...)...), "", setupBound)
	if !o.ok() {
		return o.Out, fmt.Errorf("tmux -S %s %s: %s", st.sock, strings.Join(args, " "), o)
	}
	return o.Out, nil
}

// setupEnv is the operator-class environment decoy setup runs in (G21).
func (h *harness) setupEnv(st *stage, root string) []string {
	env := append(slices.Clone(st.env), "AF_ROOT="+root)
	if h.installed {
		env = append(env, "AF_SOURCE_ROOT="+filepath.Join(st.dir, "src"))
	}
	return env
}

// setupRun runs af.real directly, never the wrapper, so wrapper.log holds cell lines only.
func (h *harness) setupRun(st *stage, root, stdin, name string, args ...string) error {
	if name == "af" {
		name = filepath.Join(st.dir, "bin", "af.real")
	}
	o := runBounded(harnessCmd(h.setupEnv(st, root), root, name, args...), stdin, setupBound)
	h.logf("setup %s %s: %s %s: exit %d", st.name, filepath.Base(root), filepath.Base(name), strings.Join(args, " "), o.Code)
	if !o.ok() {
		return fmt.Errorf("%s %s in %s: %s", name, strings.Join(args, " "), root, o)
	}
	return nil
}

func (h *harness) startDecoys(st *stage) error {
	// Started bare, so af's own tmux calls find it by the default-name rule; every harness call
	// after this one names the socket.
	if o := runBounded(harnessCmd(st.env, st.dir, "tmux", "new-session", "-d", "-s", "vt-anchor", "bash -l"), "", setupBound); !o.ok() {
		return fmt.Errorf("starting the private server: %s", o)
	}
	if fi, err := os.Stat(st.sock); err != nil || fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("the private server is not listening on %s: %v", st.sock, err)
	}
	// A respawned pane runs its command without a login shell, so .bash_profile never puts the
	// stub first there; the server's own PATH must.
	if _, err := st.tmux("set-environment", "-g", "PATH", st.panePATH(h.venvBin)); err != nil {
		return err
	}
	for _, root := range []string{st.f1, st.f2} {
		if err := h.setupFactory(st, root); err != nil {
			return err
		}
	}
	if err := h.setupRun(st, st.f1, startupJSON, "af", "config", "startup", "set"); err != nil {
		return err
	}
	if err := h.setupRun(st, st.f1, dispatchJSON, "af", "config", "dispatch", "set"); err != nil {
		return err
	}
	if err := h.afUp(st); err != nil {
		return err
	}
	if err := h.waitRoster(st); err != nil {
		return err
	}
	if st.name == stageInert {
		if err := h.startF2Stub(st); err != nil {
			return err
		}
	}
	st.agentsJSON = map[string][]byte{}
	for _, root := range []string{st.f1, st.f2} {
		b, err := os.ReadFile(filepath.Join(root, ".agentfactory", "agents.json"))
		if err != nil {
			return err
		}
		st.agentsJSON[root] = b
	}
	return h.probePanes(st)
}

func (h *harness) setupFactory(st *stage, root string) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	steps := [][]string{
		{"git", "init", "-q"},
		{"git", "commit", "-q", "--allow-empty", "-m", "vt"},
		{"af", "install", "--init"},
		{"af", "formula", "agent-gen", workerRole, "--af-src", filepath.Join(st.dir, "src")},
		{"af", "install", workerRole},
	}
	for _, s := range steps {
		if err := h.setupRun(st, root, "", s[0], s[1:]...); err != nil {
			return err
		}
	}
	plugin := filepath.Join(root, ".agentfactory", "store", "plugins", "vtplugin")
	if err := writeFile(filepath.Join(plugin, "vtplugin-agent.formula.toml"), pluginFormula, 0o644); err != nil {
		return err
	}
	for _, s := range [][]string{{"git", "init", "-q"}, {"git", "add", "-A"}, {"git", "commit", "-q", "-m", "vtplugin"}} {
		if o := runBounded(harnessCmd(h.setupEnv(st, root), plugin, s[0], s[1:]...), "", setupBound); !o.ok() {
			return fmt.Errorf("plugin fixture %s: %s", strings.Join(s, " "), o)
		}
	}
	return nil
}

func (h *harness) afUp(st *stage) error {
	o := runBounded(harnessCmd(h.setupEnv(st, st.f1), st.f1, filepath.Join(st.dir, "bin", "af.real"), "up"), "", cellBound)
	h.logf("af up %s: exit %d", st.name, o.Code)
	if o.Err != nil || o.TimedOut {
		return fmt.Errorf("af up in %s: %s", st.f1, o)
	}
	if o.Code != 0 {
		h.logf("af up output: %s", o.Out)
	}
	return nil
}

// sessionRoot is the factory a session records; "" when it records none.
func (st *stage) sessionRoot(name string) string {
	out, running, err := tmuxRead(st.sock, "show-environment", "-t", name, "AF_ROOT")
	if err != nil || !running {
		return ""
	}
	v, _ := strings.CutPrefix(strings.TrimSpace(out), "AF_ROOT=")
	return v
}

func (st *stage) sessionNames() ([]string, error) {
	sessions, err := tmuxSessions(st.sock)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, s := range sessions {
		names = append(names, s.Name)
	}
	return names, nil
}

// f1Sessions is the list KR-2 and KR-3 compare: the private server's sessions F1 owns.
func (st *stage) f1Sessions() ([]string, error) {
	names, err := st.sessionNames()
	if err != nil {
		return nil, err
	}
	var owned []string
	for _, n := range names {
		if st.sessionRoot(n) == st.f1 {
			owned = append(owned, n)
		}
	}
	slices.Sort(owned)
	return owned, nil
}

type pane struct{ Session, ID, InMode, Command string }

// panes separates its fields with "|": tmux prints a tab in a format as "_".
func (st *stage) panes() ([]pane, error) {
	out, _, err := tmuxRead(st.sock, "list-panes", "-a", "-F", "#{session_name}|#{pane_id}|#{pane_in_mode}|#{pane_current_command}")
	if err != nil {
		return nil, err
	}
	var ps []pane
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if f := strings.Split(line, "|"); len(f) == 4 {
			ps = append(ps, pane{f[0], f[1], f[2], f[3]})
		}
	}
	return ps, nil
}

// rosterReady is setup step 6: the full roster, each recording F1, each agent pane running the
// stub, and a registered stub per agent.
func (st *stage) rosterReady() error {
	for _, name := range rosterSessions {
		if root := st.sessionRoot(name); root != st.f1 {
			return fmt.Errorf("%s records AF_ROOT %q", name, root)
		}
	}
	ps, err := st.panes()
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range ps {
		if slices.Contains(agentSessions, p.Session) {
			if p.Command != "claude" {
				return fmt.Errorf("pane %s of %s runs %q", p.ID, p.Session, p.Command)
			}
			seen[p.Session] = true
		}
	}
	for _, s := range agentSessions {
		if !seen[s] {
			return fmt.Errorf("no pane read for %s", s)
		}
	}
	roles := map[string]bool{}
	for _, s := range st.liveStubs() {
		if s.AFRoot == st.f1 {
			roles[s.Role] = true
		}
	}
	for _, r := range []string{"manager", "supervisor", workerRole} {
		if !roles[r] {
			return fmt.Errorf("no live stub registered for %s", r)
		}
	}
	return nil
}

func waitFor(bound time.Duration, cond func() error) error {
	deadline := time.Now().Add(bound)
	for {
		err := cond()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		time.Sleep(pollInterval)
	}
}

func (h *harness) waitRoster(st *stage) error {
	if err := waitFor(rosterBound, st.rosterReady); err != nil {
		names, _ := st.sessionNames()
		return fmt.Errorf("F1 roster not ready within %s: %v (sessions %q)", rosterBound, err, names)
	}
	return nil
}

type liveStub struct {
	stubFacts
	Role string
}

// liveStubs are the registered stubs still running, with the identity P4 and teardown check.
func (st *stage) liveStubs() []liveStub {
	var out []liveStub
	for _, pid := range registeredStubs(filepath.Join(st.dir, "stubs")) {
		p, ok := readProc(pid)
		if !ok || p.Cmdline == "" {
			continue
		}
		out = append(out, liveStub{
			stubFacts: stubFacts{PID: pid, Exe: p.Exe, Cmdline: p.Cmdline, AFRoot: procEnv(p.Env, "AF_ROOT")},
			Role:      procEnv(p.Env, "AF_ROLE"),
		})
	}
	return out
}

func (st *stage) stubIdentity(pid int) error {
	p, ok := readProc(pid)
	if !ok {
		return os.ErrNotExist
	}
	stub, err := filepath.EvalSymlinks(filepath.Join(st.dir, "stubbin", "claude"))
	if err != nil {
		return err
	}
	root := procEnv(p.Env, "AF_ROOT")
	if p.Exe != stub || !strings.Contains(p.Cmdline, st.launch) || (root != st.f1 && root != st.f2) {
		return fmt.Errorf("pid %d is exe %q, cmdline %q, AF_ROOT %q", pid, p.Exe, p.Cmdline, root)
	}
	return nil
}

// startF2Stub is the F2 Claude process the inert operator cells select. It runs outside tmux,
// in every context, because bg-F2 needs it even where op-f2 does not run.
func (h *harness) startF2Stub(st *stage) error {
	fields := strings.Fields(st.launch)
	cmd := harnessCmd(append(slices.Clone(st.env), "AF_ROOT="+st.f2), st.f2, filepath.Join(st.dir, "stubbin", "claude"), fields[1:]...)
	cmd.Args[0] = fields[0]
	if err := cmd.Start(); err != nil {
		return err
	}
	st.f2Stub = cmd
	st.f2StubDone = make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(st.f2StubDone)
	}()
	pidFile := filepath.Join(st.dir, "stubs", strconv.Itoa(cmd.Process.Pid)+".pid")
	return waitFor(rosterBound, func() error {
		if _, err := os.Stat(pidFile); err != nil {
			return fmt.Errorf("the F2 stub never registered: %w", err)
		}
		return nil
	})
}

// probePanes runs P3's two probes in harness-created windows: a login shell, and a window command
// tmux runs through its default shell without a login, as it runs a respawn command. The sh probe
// looks the two names up one at a time: dash's command -v reports only its first operand.
func (h *harness) probePanes(st *stage) error {
	probes := map[string]string{
		filepath.Join(st.dir, "probe-login.txt"):    "bash -l -c " + shQuote("command -v claude af > "+shQuote(filepath.Join(st.dir, "probe-login.txt.tmp"))+" && mv "+shQuote(filepath.Join(st.dir, "probe-login.txt.tmp"))+" "+shQuote(filepath.Join(st.dir, "probe-login.txt"))),
		filepath.Join(st.dir, "probe-nonlogin.txt"): "sh -c " + shQuote("{ command -v claude; command -v af; } > "+shQuote(filepath.Join(st.dir, "probe-nonlogin.txt.tmp"))+" && mv "+shQuote(filepath.Join(st.dir, "probe-nonlogin.txt.tmp"))+" "+shQuote(filepath.Join(st.dir, "probe-nonlogin.txt"))),
	}
	// tmux gives a new window the requesting client's PATH and falls back to the server's global
	// PATH only for a client that has none. The probe's client carries none, so the window shows
	// what the server itself hands a pane.
	clientEnv := without(st.env, func(k string) bool { return k == "PATH" })
	for path, command := range probes {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if o := runBounded(harnessCmd(clientEnv, "/", "tmux", "-S", st.sock, "new-window", "-d", "-t", "vt-anchor", command), "", setupBound); !o.ok() {
			return fmt.Errorf("pane probe window: %s", o)
		}
		if err := waitFor(setupBound, func() error {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Count(string(b), "\n") < 2 {
				return errors.New("probe output incomplete")
			}
			return nil
		}); err != nil {
			return fmt.Errorf("pane probe %s: %w", filepath.Base(path), err)
		}
	}
	login, _ := os.ReadFile(filepath.Join(st.dir, "probe-login.txt"))
	nonLogin, _ := os.ReadFile(filepath.Join(st.dir, "probe-nonlogin.txt"))
	st.loginProbe, st.nonLoginProbe = string(login), string(nonLogin)
	return nil
}
