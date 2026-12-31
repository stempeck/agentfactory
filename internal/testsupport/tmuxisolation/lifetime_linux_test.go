//go:build linux

package tmuxisolation

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// These tests measure #938's key results from a parent that never runs tmux: each re-execs this
// binary as a child that runs Setup, ends it one way, and then reads /proc for anything the child
// left. A child's whole tree is confined to its own run dir, so attribution is exact even while
// other test runs on the host own private servers of their own.

const (
	childMarkerEnv  = "AF_TEST_TMUXISOLATION_MARKER"
	childHomeOutEnv = "AF_TEST_TMUXISOLATION_HOMEOUT"
	childFakeLogEnv = "AF_TEST_TMUXISOLATION_FAKELOG"
	childFakeRCEnv  = "AF_TEST_TMUXISOLATION_FAKE_RC"

	childPanicSentinel = "tmuxisolation-child-deliberate-panic"
	childTimeout       = "3s"
	serverComm         = "tmux: server"
)

// runDir is one child run's TMPDIR. It is short on purpose: Setup's socket lands at
// <run>/af-tmux-isolation-N/tmux-UID/default, and a unix socket path must stay under ~104 bytes.
type runDir struct {
	path     string
	since    uint64
	children map[int]bool
	poison   string
}

func newRun(t *testing.T) *runDir {
	t.Helper()
	p, err := os.MkdirTemp("", "tmi")
	if err != nil {
		t.Fatal(err)
	}
	if p, err = filepath.Abs(p); err != nil {
		t.Fatal(err)
	}
	worst := filepath.Join(p, "af-tmux-isolation-0123456789", fmt.Sprintf("tmux-%d", os.Getuid()), "default")
	if len(worst) >= 100 {
		t.Fatalf("run dir %s gives a %d-byte socket path; it must stay under 100", p, len(worst))
	}
	_, since, ok := procStat(os.Getpid())
	if !ok {
		t.Fatal("cannot read this process's start time from /proc")
	}
	r := &runDir{path: p, since: since, children: map[int]bool{}, poison: filepath.Join(p, "no-such-dir", "s") + ",0,0"}
	t.Cleanup(func() { _ = os.RemoveAll(p) })
	t.Cleanup(func() { r.endOwnLeftovers(t) })
	return r
}

// endOwnLeftovers keeps a red run from leaking: it signals only processes whose /proc entry names
// this run's own dir, re-checked after the pidfd-backed handle is taken, and it issues no tmux
// command, so nothing is ever addressed through TMUX or TMUX_TMPDIR.
func (r *runDir) endOwnLeftovers(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL} {
		left := r.scan()
		if len(left) == 0 {
			return
		}
		for _, p := range left {
			h, err := os.FindProcess(p.pid)
			if err != nil {
				continue
			}
			if r.attribution(p.pid) != "" {
				_ = h.Signal(sig)
			}
			_ = h.Release()
		}
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) && len(r.scan()) > 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if left := r.scan(); len(left) > 0 {
		t.Errorf("processes of run %s survived SIGKILL: %v", r.path, left)
	}
}

type procInfo struct {
	pid  int
	comm string
	via  string
}

func (p procInfo) String() string { return fmt.Sprintf("%d(%s via %s)", p.pid, p.comm, p.via) }

// procStat parses after the last ')' because a server's comm, "tmux: server", contains a space.
func procStat(pid int) (state string, start uint64, ok bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", 0, false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return "", 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return "", 0, false
	}
	start, err = strconv.ParseUint(f[19], 10, 64)
	return f[0], start, err == nil
}

func readNul(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(b), "\x00"), "\x00")
}

func under(path, dir string) bool { return path == dir || strings.HasPrefix(path, dir+"/") }

// attribution names the /proc source that ties pid to the run dir, or "" if none does. A server
// started with an explicit -S carries the run dir in its command line; one started any other way
// (the pre-#938 Setup, or a lazy restart) still carries it in TMUX_TMPDIR or HOME.
func attributionUnder(pid int, dir string) string {
	for _, a := range readNul(fmt.Sprintf("/proc/%d/cmdline", pid)) {
		if strings.Contains(a, dir+"/") {
			return "cmdline"
		}
	}
	for _, e := range readNul(fmt.Sprintf("/proc/%d/environ", pid)) {
		k, v, _ := strings.Cut(e, "=")
		if (k == "TMUX_TMPDIR" || k == "HOME") && under(v, dir) {
			return "environ " + k
		}
	}
	if cwd, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid)); err == nil && under(cwd, dir) {
		return "cwd"
	}
	return ""
}

func (r *runDir) attribution(pid int) string { return attributionUnder(pid, r.path) }

// scanUnder lists this user's live processes, started no earlier than since, that are tied to dir.
func scanUnder(dir string, since uint64, exclude map[int]bool) []procInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := uint32(os.Getuid())
	var out []procInfo
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || exclude[pid] || pid == os.Getpid() {
			continue
		}
		fi, err := os.Stat("/proc/" + e.Name())
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			continue
		}
		state, start, ok := procStat(pid)
		if !ok || state == "Z" || start < since {
			continue
		}
		via := attributionUnder(pid, dir)
		if via == "" {
			continue
		}
		comm, _ := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
		out = append(out, procInfo{pid: pid, comm: strings.TrimSpace(string(comm)), via: via})
	}
	return out
}

func (r *runDir) scan() []procInfo { return scanUnder(r.path, r.since, r.children) }

func servers(ps []procInfo) []procInfo {
	var out []procInfo
	for _, p := range ps {
		if p.comm == serverComm {
			out = append(out, p)
		}
	}
	return out
}

func (r *runDir) privateDirs() []string {
	m, _ := filepath.Glob(filepath.Join(r.path, "af-tmux-isolation-*"))
	return m
}

func requireTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type child struct {
	cmd     *exec.Cmd
	release io.WriteCloser
	out     *syncBuffer
	done    chan struct{}
	err     error
	also    string
}

func (r *runDir) childEnv(mode string, extra ...string) []string {
	drop := map[string]bool{"TMPDIR": true, "TMUX": true, "TMUX_TMPDIR": true, "TMUX_PANE": true, "HOME": true}
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if drop[k] || strings.HasPrefix(k, "AF_TEST_TMUXISOLATION_") {
			continue
		}
		env = append(env, kv)
	}
	return append(append(env,
		"TMPDIR="+r.path,
		"HOME="+filepath.Join(r.path, "canary-home"),
		"TMUX="+r.poison,
		"TMUX_TMPDIR="+filepath.Join(r.path, "orig-tmpdir"),
		"AF_ROOT=tmi-junk",
		"CLAUDE_SESSION_ID=tmi-junk",
		childModeEnv+"="+mode,
		childMarkerEnv+"="+filepath.Join(r.path, "started"),
	), extra...)
}

// start re-execs this binary as a child that runs Setup and then TestChild in the given mode. The
// child blocks on stdin until released, so a parent that dies releases it too.
func (r *runDir) start(t *testing.T, mode string, extraEnv []string, args ...string) *child {
	t.Helper()
	return r.startAlso(t, mode, func(abs string) string { return abs }, extraEnv, args...)
}

// startAlso is start with the alsoRemove entry the child receives spelled by as; c.also stays the
// absolute clean dir, because the parent's cwd is not the child's.
func (r *runDir) startAlso(t *testing.T, mode string, as func(abs string) string, extraEnv []string, args ...string) *child {
	t.Helper()
	_ = os.MkdirAll(filepath.Join(r.path, "canary-home"), 0o700)
	_ = os.Remove(filepath.Join(r.path, "started"))
	also, err := os.MkdirTemp(r.path, "also-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(also, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := append([]string{"-test.run=^TestChild$", "-test.v", "-test.count=1"}, args...)
	cmd := exec.Command(os.Args[0], argv...)
	cmd.Dir = r.path
	cmd.Env = r.childEnv(mode, append(extraEnv, childAlsoEnv+"="+as(also))...)
	c := &child{cmd: cmd, out: &syncBuffer{}, done: make(chan struct{}), also: also}
	cmd.Stdout, cmd.Stderr = c.out, c.out
	if c.release, err = cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.children[cmd.Process.Pid] = true
	go func() { c.err = cmd.Wait(); close(c.done) }()
	t.Cleanup(func() {
		_ = c.release.Close()
		select {
		case <-c.done:
		case <-time.After(30 * time.Second):
			_ = cmd.Process.Kill()
			<-c.done
		}
	})
	return c
}

func (c *child) waitMarker(t *testing.T, r *runDir) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(r.path, "started")); err == nil {
			return
		}
		select {
		case <-c.done:
			t.Fatalf("child ended before its test body ran (err %v):\n%s", c.err, c.out)
		case <-time.After(10 * time.Millisecond):
		}
	}
	t.Fatalf("child never reached its test body:\n%s", c.out)
}

func (c *child) wait(t *testing.T) {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(30 * time.Second):
		_ = c.cmd.Process.Kill()
		<-c.done
		t.Fatalf("child did not end within 30s:\n%s", c.out)
	}
}

// requireLive proves the counter can see this run's server before any assertion that it is gone.
func (r *runDir) requireLive(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if s := servers(r.scan()); len(s) > 0 {
			t.Logf("live child's server attributed: %v", s)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no tmux server attributed to live run %s: the counter cannot see a server, so a later 0 would prove nothing", r.path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// assertGone is KR-1/KR-2's measurement: within 2s of the child ending, nothing of its run is left
// running and none of its private dirs remains.
func (r *runDir) assertGone(t *testing.T, c *child) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		left, dirs := r.scan(), r.privateDirs()
		_, alsoErr := os.Stat(c.also)
		alsoGone := errors.Is(alsoErr, os.ErrNotExist)
		if len(left) == 0 && len(dirs) == 0 && alsoGone {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("2s after the child ended: left running %v (servers %v), private dirs %v, also-remove dir gone=%v\nchild output:\n%s",
				left, servers(left), dirs, alsoGone, c.out)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

type ending struct {
	mode    string
	args    []string
	trigger func(c *child)
	check   func(t *testing.T, c *child)
}

func released(c *child) { _ = c.release.Close() }

func killed(c *child) { _ = c.cmd.Process.Kill() }

func exitsZero(t *testing.T, c *child) {
	if c.err != nil {
		t.Fatalf("child exit: %v, want 0:\n%s", c.err, c.out)
	}
}

var endings = map[string]ending{
	"normal":          {mode: "normal", trigger: released, check: exitsZero},
	"os_exit_in_test": {mode: "os_exit_in_test", trigger: released, check: exitsZero},
	"panic": {mode: "panic", trigger: released, check: func(t *testing.T, c *child) {
		if exitCode(c.err) == 0 || !strings.Contains(c.out.String(), childPanicSentinel) {
			t.Fatalf("child did not end by its panic (err %v):\n%s", c.err, c.out)
		}
	}},
	"timeout": {mode: "timeout", args: []string{"-test.timeout=" + childTimeout}, trigger: func(*child) {}, check: func(t *testing.T, c *child) {
		if !strings.Contains(c.out.String(), "test timed out after "+childTimeout) {
			t.Fatalf("child did not end by its test timeout (err %v):\n%s", c.err, c.out)
		}
	}},
	"sigkill": {mode: "sigkill", trigger: killed, check: func(t *testing.T, c *child) {
		ws, ok := c.cmd.ProcessState.Sys().(syscall.WaitStatus)
		if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGKILL {
			t.Fatalf("child was not ended by SIGKILL (err %v)", c.err)
		}
	}},
}

func (r *runDir) runEnding(t *testing.T, e ending) {
	t.Helper()
	c := r.start(t, e.mode, nil, e.args...)
	c.waitMarker(t, r)
	r.requireLive(t)
	e.trigger(c)
	c.wait(t)
	e.check(t, c)
	r.assertGone(t, c)
}

// TestPrivateServerEndsWithOwner is KR-1 (normal endings, including a test's os.Exit, which is how
// every re-exec'd helper copy ends) and KR-2 (every early ending, and a later run on the same host).
func TestPrivateServerEndsWithOwner(t *testing.T) {
	requireTmux(t)
	for _, name := range []string{"normal", "os_exit_in_test", "panic", "timeout", "sigkill"} {
		t.Run(name, func(t *testing.T) { newRun(t).runEnding(t, endings[name]) })
	}
	t.Run("later_run_after_sigkill", func(t *testing.T) {
		r := newRun(t)
		c := r.start(t, "sigkill", nil)
		c.waitMarker(t, r)
		r.requireLive(t)
		killed(c)
		c.wait(t)
		r.runEnding(t, endings["normal"])
	})
}

// TestSetupRemovesUncleanAlsoRemoveDirs pins that Setup accepts an alsoRemove entry spelled the
// way a non-clean or relative TMPDIR makes os.MkdirTemp spell it, and that the holder is handed the
// absolute clean path. The child ends by os.Exit, so only the holder's rm can remove the dir.
func TestSetupRemovesUncleanAlsoRemoveDirs(t *testing.T) {
	requireTmux(t)
	for _, tc := range []struct {
		name string
		as   func(r *runDir) func(abs string) string
	}{
		{"doubled_slash", func(r *runDir) func(string) string {
			return func(abs string) string { return r.path + "//" + filepath.Base(abs) }
		}},
		{"relative", func(*runDir) func(string) string {
			return func(abs string) string { return filepath.Base(abs) }
		}},
		{"trailing_slash", func(*runDir) func(string) string {
			return func(abs string) string { return abs + "/" }
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRun(t)
			c := r.startAlso(t, "os_exit_in_test", tc.as(r), nil)
			c.waitMarker(t, r)
			r.requireLive(t)
			dirs := r.privateDirs()
			if len(dirs) != 1 {
				t.Fatalf("want one private dir, got %v", dirs)
			}
			script, err := os.ReadFile(filepath.Join(dirs[0], "holder.sh"))
			if err != nil {
				t.Fatal(err)
			}
			if want := "rm -rf -- " + shq(dirs[0]) + " " + shq(c.also) + "\n"; !strings.Contains(string(script), want) {
				t.Errorf("holder.sh does not hand rm the absolute clean %s:\n%s", c.also, script)
			}
			released(c)
			c.wait(t)
			exitsZero(t, c)
			r.assertGone(t, c)
		})
	}
}

// TestServerAddressedByExplicitSocket pins how Setup builds the server: an explicit -S socket under
// the private dir (never an address taken from the environment), TMUX_TMPDIR and HOME kept in the
// server's environment, no TMUX, and the owner's lifeline FIFO and holder script in place.
func TestServerAddressedByExplicitSocket(t *testing.T) {
	requireTmux(t)
	r := newRun(t)
	c := r.start(t, "normal", nil)
	c.waitMarker(t, r)
	r.requireLive(t)
	dirs := r.privateDirs()
	if len(dirs) != 1 {
		t.Fatalf("want one private dir under %s, got %v", r.path, dirs)
	}
	dir := dirs[0]
	sock := filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
	for _, s := range servers(r.scan()) {
		argv := readNul(fmt.Sprintf("/proc/%d/cmdline", s.pid))
		explicit := false
		for i := 0; i+1 < len(argv); i++ {
			if argv[i] == "-S" && argv[i+1] == sock {
				explicit = true
			}
		}
		if !explicit {
			t.Errorf("server %d argv %q lacks -S %s", s.pid, argv, sock)
		}
		env := map[string]string{}
		for _, kv := range readNul(fmt.Sprintf("/proc/%d/environ", s.pid)) {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		if env["TMUX_TMPDIR"] != dir || env["HOME"] != dir {
			t.Errorf("server %d has TMUX_TMPDIR=%q HOME=%q, want both %s", s.pid, env["TMUX_TMPDIR"], env["HOME"], dir)
		}
		if v, ok := env["TMUX"]; ok {
			t.Errorf("server %d environment carries TMUX=%q", s.pid, v)
		}
	}
	for name, want := range map[string]os.FileMode{"owner.fifo": os.ModeNamedPipe | 0o600, "holder.sh": 0o600} {
		fi, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
		} else if fi.Mode() != want {
			t.Errorf("%s mode %v, want %v", name, fi.Mode(), want)
		}
	}
	released(c)
	c.wait(t)
	exitsZero(t, c)
	r.assertGone(t, c)
}

// TestPrivateHomeSurvivesTestSessionsClosing is KR-3: the run's first shell, and one opened after every
// earlier test session has closed, both report the run's private dir as HOME.
func TestPrivateHomeSurvivesTestSessionsClosing(t *testing.T) {
	requireTmux(t)
	r := newRun(t)
	out := filepath.Join(r.path, "home")
	if err := os.Mkdir(out, 0o700); err != nil {
		t.Fatal(err)
	}
	c := r.start(t, "home", []string{childHomeOutEnv + "=" + out})
	c.waitMarker(t, r)
	dirs := r.privateDirs()
	if len(dirs) != 1 {
		t.Fatalf("want one private dir under %s, got %v", r.path, dirs)
	}
	for _, name := range []string{"a", "b"} {
		b, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatalf("shell %s wrote no HOME: %v\n%s", name, err, c.out)
		}
		if got := strings.TrimSpace(string(b)); got != dirs[0] || got == os.Getenv("HOME") {
			t.Errorf("shell %s reported HOME=%q, want the run's private dir %s", name, got, dirs[0])
		}
	}
	released(c)
	c.wait(t)
	exitsZero(t, c)
	r.assertGone(t, c)
}

const fakeTmux = `#!/bin/sh
{
  printf 'argv'
  for a in "$@"; do printf ' [%s]' "$a"; done
  printf ' TMUX=[%s] TMUX_TMPDIR=[%s] HOME=[%s]\n' "${TMUX-<unset>}" "${TMUX_TMPDIR-}" "${HOME-}"
} >> "$` + childFakeLogEnv + `"
exit "${` + childFakeRCEnv + `:-0}"
`

// runFake runs a child whose PATH resolves tmux to a logging stub, so Setup's own tmux commands
// can be inspected with no real server anywhere.
func runFake(t *testing.T, rc string) (*runDir, *child, []string, time.Duration) {
	t.Helper()
	r := newRun(t)
	bin := filepath.Join(r.path, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(fakeTmux), 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(r.path, "fake.log")
	began := time.Now()
	c := r.start(t, "fake", []string{"PATH=" + bin + ":" + os.Getenv("PATH"), childFakeLogEnv + "=" + log, childFakeRCEnv + "=" + rc})
	c.wait(t)
	elapsed := time.Since(began)
	b, _ := os.ReadFile(log)
	return r, c, strings.Split(strings.TrimSpace(string(b)), "\n"), elapsed
}

func (r *runDir) assertFailedClosed(t *testing.T, c *child) {
	t.Helper()
	if exitCode(c.err) != 1 {
		t.Errorf("child exit %v, want 1 (fail closed):\n%s", c.err, c.out)
	}
	if _, err := os.Stat(filepath.Join(r.path, "started")); err == nil {
		t.Errorf("child ran its tests although Setup could not arm the private server:\n%s", c.out)
	}
	if d := r.privateDirs(); len(d) != 0 {
		t.Errorf("private dirs left after fail-closed Setup: %v", d)
	}
	if _, err := os.Stat(c.also); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("also-remove dir %s left after fail-closed Setup", c.also)
	}
}

func TestSetupFailsClosedWhenServerCannotStart(t *testing.T) {
	r, c, _, _ := runFake(t, "1")
	r.assertFailedClosed(t, c)
}

// TestSetupFailsClosedWhenHolderNeverArms runs Setup against a tmux that accepts every command but
// never starts a holder: Setup must give up after its readiness bound, run no stop command at a
// socket that does not exist, and address every command it did issue by explicit -S.
func TestSetupFailsClosedWhenHolderNeverArms(t *testing.T) {
	r, c, records, elapsed := runFake(t, "0")
	r.assertFailedClosed(t, c)
	if elapsed < 5*time.Second || elapsed > 20*time.Second {
		t.Errorf("Setup gave up after %v, want its 5s readiness bound", elapsed)
	}
	sawStart := false
	for _, rec := range records {
		if !strings.HasPrefix(rec, "argv [-S] ["+r.path+"/af-tmux-isolation-") {
			t.Errorf("tmux command not addressed by an explicit -S under the private dir: %s", rec)
		}
		if strings.Contains(rec, "[kill-server]") {
			t.Errorf("stop command issued at a socket that does not exist: %s", rec)
		}
		if !strings.Contains(rec, " TMUX=[<unset>] ") {
			t.Errorf("tmux command carries TMUX: %s", rec)
		}
		if strings.Contains(rec, "[new-session]") {
			sawStart = true
			for _, want := range []string{"[-s] [tmuxisolation-holder]", "[;] [set-option] [-s] [exit-empty] [off]"} {
				if !strings.Contains(rec, want) {
					t.Errorf("server start lacks %q: %s", want, rec)
				}
			}
			if strings.Contains(rec, " [-e] ") {
				t.Errorf("server start uses new-session -e (needs tmux 3.2): %s", rec)
			}
		}
	}
	if !sawStart {
		t.Errorf("no new-session among Setup's tmux commands: %q", records)
	}
}

// TestChild is the body of every re-exec'd child; in the parent run it skips.
func TestChild(t *testing.T) {
	mode := os.Getenv(childModeEnv)
	if mode == "" {
		t.Skip("runs only as a re-exec'd child of this package's tests")
	}
	if v := os.Getenv("TMUX"); v != "" {
		t.Fatalf("TMUX=%q survived Setup", v)
	}
	if v := os.Getenv("AF_ROOT") + os.Getenv("CLAUDE_SESSION_ID"); v != "" {
		t.Fatalf("NeutralizeAFEnv left AF_ROOT/CLAUDE_SESSION_ID (%q)", v)
	}
	tmpdir, run := os.Getenv("TMUX_TMPDIR"), os.Getenv("TMPDIR")
	if !strings.HasPrefix(tmpdir, filepath.Join(run, "af-tmux-isolation-")) {
		t.Fatalf("TMUX_TMPDIR=%q is not a private dir under %s", tmpdir, run)
	}
	if OriginalTMUXTMPDIR() != filepath.Join(run, "orig-tmpdir") || !strings.HasPrefix(OriginalTMUX(), filepath.Join(run, "no-such-dir")) {
		t.Fatalf("original environment not captured: TMUX_TMPDIR=%q TMUX=%q", OriginalTMUXTMPDIR(), OriginalTMUX())
	}
	if mode == "home" {
		childOpensTwoShells(t, tmpdir)
	}
	marker := os.Getenv(childMarkerEnv)
	if err := os.WriteFile(marker+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(marker+".tmp", marker); err != nil {
		t.Fatal(err)
	}
	if mode == "fake" {
		return
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
	switch mode {
	case "os_exit_in_test":
		os.Exit(0)
	case "panic":
		panic(childPanicSentinel)
	}
}

func shellQuoted(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func tmuxRun(args ...string) (string, error) {
	out, err := exec.Command("tmux", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// childOpensTwoShells opens session a, waits for every test session to have closed, then opens b.
// Each runs a non-login shell that records $HOME, so a regressed HOME can never run the operator's
// profile. The server pid must stay the same: a restarted server would carry the child's own HOME.
func childOpensTwoShells(t *testing.T, privateDir string) {
	out := os.Getenv(childHomeOutEnv)
	_, since, ok := procStat(os.Getpid())
	if !ok {
		t.Fatal("cannot read this process's start time from /proc")
	}
	serverPID := func() []procInfo { return servers(scanUnder(privateDir, since, nil)) }
	first := serverPID()
	if len(first) != 1 {
		t.Fatalf("want one private server before the first shell, got %v", first)
	}
	for _, name := range []string{"a", "b"} {
		script, file := filepath.Join(out, "sh-"+name), filepath.Join(out, name)
		if err := os.WriteFile(script, []byte(`printf '%s\n' "$HOME" > "$1.tmp" && mv "$1.tmp" "$1"`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		session := "tmi-home-" + name
		argv := []string{"new-session", "-d", "-s", session, "exec /bin/sh " + shellQuoted(script) + " " + shellQuoted(file)}
		if out, err := tmuxRun(argv...); err != nil {
			t.Fatalf("opening shell %s: %v\n%s", name, err, out)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, statErr := os.Stat(file)
			_, hasErr := tmuxRun("has-session", "-t", "="+session)
			if statErr == nil && hasErr != nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("shell %s did not record HOME and close within 5s", name)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if now := serverPID(); len(now) != 1 || now[0].pid != first[0].pid {
			t.Fatalf("after shell %s the private server is %v, want the original %v: it restarted", name, now, first)
		}
	}
	if opt, err := tmuxRun("show-options", "-s", "exit-empty"); err != nil || opt != "exit-empty off" {
		t.Fatalf("exit-empty = %q (err %v), want off", opt, err)
	}
}
