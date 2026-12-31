// Package tmuxisolation provides test-support process-env isolation for the
// default unit suites, applied once per test-binary startup inside Setup before
// m.Run(). It has two members:
//
//   - The TMUX family: it redirects a test binary's entire process tree to a
//     private, throwaway tmux server (TMUX_TMPDIR) and unsets $TMUX, so that a
//     default-suite test — or any child it execs (a spawned `af`, or a raw
//     `tmux`) — can never reach the operator's real tmux server. This exists for
//     issue #317 (incident #316: a default-suite test killed a live af-manager
//     session).
//   - The AF_*/CLAUDE_* family: NeutralizeAFEnv prefix-wipes every AF_/CLAUDE_-
//     prefixed env var (keeping the AF_TEST_* test-infra set) so an ambient
//     AF_SOURCE_ROOT (etc.) cannot outrank a test's own compiledSourceRoot and
//     leak agent-gen template writes into the operator's real checkout. This
//     exists for issue #327.
//
// It is wired from each package's TestMain:
//
//	//go:build !integration
//	func TestMain(m *testing.M) { os.Exit(tmuxisolation.Setup(m)) }
//
// # Lifetime: the private server ends with the process that owns it (#938)
//
// Setup starts the private server itself, with the private HOME, and keeps it from ever
// running sessionless while its owner lives, because test panes are login shells and a server
// restarted lazily would carry the operator's real HOME. No statement after m.Run() can bound
// that server's life: a test that panics, times out, calls os.Exit (every re-exec'd helper copy
// ends that way) or is killed runs none of them. So the server's first session is a holder
// whose shell reads a FIFO that only the owner holds open. The kernel closes that descriptor
// however the owner ends; the holder then removes the private dirs and sends SIGTERM to its
// own server, but only when the explicit socket and the pane's own $TMUX name the same pid.
// Residuals: an owner SIGKILLed inside Setup, before the holder has opened the FIFO, leaves the
// holder blocked on that open and its server running. And once the private dir is removed, a
// process that outlives its owner, is not in a pane and still runs raw tmux with
// TMUX_TMPDIR=<that dir> reaches the default socket, which tmux falls back to for a missing dir.
// And without tmux on PATH there is no holder, so the private dir and the alsoRemove dirs are
// removed only when m.Run returns; an os.Exit, panic, timeout or signal leaves them behind.
//
// Every tmux command Setup issues names the server by an explicit -S socket under the private
// dir, never through TMUX or TMUX_TMPDIR: tmux silently falls back to the factory's socket when
// TMUX_TMPDIR names a missing dir, and $TMUX outranks TMUX_TMPDIR.
//
// # Load-bearing: os.Unsetenv("TMUX")
//
// The tmux client execs `exec.Command("tmux", …)` with no -L/-S socket flag
// (internal/tmux/tmux.go), so tmux selects its server from the ambient
// environment. Setting TMUX_TMPDIR alone is NOT sufficient: when the suite runs
// inside a tmux session — the actual #316 environment, since agents run in tmux
// panes — $TMUX encodes the operator's real server socket and TAKES PRECEDENCE
// over TMUX_TMPDIR, pointing a child tmux back at the operator's real server.
// $TMUX MUST therefore also be unset, or the out-of-process backstop is
// ineffective in exactly the #316 scenario. Do not "optimize away" the
// Unsetenv("TMUX").
//
// # Load-bearing: NeutralizeAFEnv (AF_*/CLAUDE_* prefix wipe)
//
// resolveAFSource (internal/cmd/formula.go) ranks an ambient AF_SOURCE_ROOT env
// value ABOVE a test's compiledSourceRoot, so a suite running inside a live agent
// (where AF_SOURCE_ROOT is set) would resolve the operator's real checkout and
// land agent-gen template writes there (#327). NeutralizeAFEnv wipes the whole
// AF_*/CLAUDE_* family by PREFIX (keeping AF_TEST_*) before m.Run(), so each test
// falls back to its own setup. It is a prefix wipe — not a named-member loop — so
// it also covers dynamic ${AF_*} formula-variable reads and any future family
// member; see AFEnvFamily for the documented (assertion-target) inventory. The
// call MUST sit before m.Run(); one placed after never takes effect.
//
// # Cross-phase contract: OriginalTMUXTMPDIR
//
// Setup captures the operator's original TMUX_TMPDIR/TMUX BEFORE redirecting,
// and exposes the socket dir via OriginalTMUXTMPDIR(). It is the ONLY mechanism
// by which a test can reach the operator's real socket after the redirect (a raw
// exec carrying TMUX_TMPDIR=<original>). The Phase 5 SENTINEL consumes this; do
// not drop or rename it.
//
// # Why this is not a library env read
//
// This is a test-support package, not library code. The env it writes
// (TMUX_TMPDIR/TMUX) is consumed only by spawned `tmux` subprocesses, never read
// by any internal/* library package, so it is exempt from ADR-004's no-env rule
// (see internal/cmd/env_hermetic_test.go's directory exemption and ADR-004's
// "Sanctioned Exemption" note). It imports only stdlib so the four packages' main_test.go can import it with no cycle, and
// the testing import is dead-code-eliminated from the production `af` binary.
package tmuxisolation

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// AFEnvFamily is the documented inventory of AF_*/CLAUDE_* env vars the
// command layer (internal/cmd + cmd/af) reads today. It is the assertion
// target for the coverage tests and the drift target for the structural
// scan — it is NOT the runtime neutralization set (NeutralizeAFEnv wipes by
// prefix, which also covers dynamic ${AF_*} formula-variable reads and any
// future family member). If you added a new literal AF_*/CLAUDE_* read and a
// drift-scan test sent you here: the prefix wipe ALREADY neutralizes it at
// runtime — add it to this list only to keep the documented inventory
// accurate. See #327 (H-1).
var AFEnvFamily = []string{
	"AF_ACTOR",
	"AF_CODEX_INSTALL_CONSENT",
	"AF_DONE_VELOCITY_THRESHOLD",
	"AF_DONE_VELOCITY_WINDOW",
	"AF_IMPROVEMENT_REAP_AFTER",
	"AF_LITELLM_AUTH",
	"AF_ROLE",
	"AF_ROOT",
	"AF_SOURCE_ROOT",
	"AF_WORKTREE",
	"AF_WORKTREE_ID",
	"CLAUDE_SESSION_ID",
}

// AFEnvKeepPrefixes are AF_-family prefixes preserved by NeutralizeAFEnv
// (reserved for test-infra, e.g. AF_TEST_TMPDIR from the Makefile).
var AFEnvKeepPrefixes = []string{"AF_TEST_"}

// NeutralizeAFEnv unsets every AF_/CLAUDE_-prefixed env var except the
// AF_TEST_* keep-set, so default-suite tests cannot inherit an ambient
// AF_SOURCE_ROOT (etc.) that overrides their own setup and leaks writes into
// the operator's real checkout (#327/AC-2). Prefix wipe, not a named loop:
// it also covers dynamic ${AF_*} formula-variable reads (sling.go EnvLookup)
// and any future family member. PATH/TMUX*/GOTMPDIR/TMPDIR do not match the
// prefixes and survive by construction. Do not optimize away — see #327 H-1.
func NeutralizeAFEnv() {
	for _, kv := range os.Environ() {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue // malformed entry with no '=' — skip, never slice-panic
		}
		if !strings.HasPrefix(key, "AF_") && !strings.HasPrefix(key, "CLAUDE_") {
			continue
		}
		keep := false
		for _, p := range AFEnvKeepPrefixes {
			if strings.HasPrefix(key, p) {
				keep = true
				break
			}
		}
		if !keep {
			os.Unsetenv(key)
		}
	}
}

// originalTMUXTMPDIR and originalTMUX hold the operator's environment as captured
// by Setup BEFORE any redirect, so the real socket remains reachable afterwards.
var (
	originalTMUXTMPDIR string
	originalTMUX       string
)

const (
	privateDirPrefix = "af-tmux-isolation-"
	holderSession    = "tmuxisolation-holder"
	lifelineName     = "owner.fifo"
	// The smallest sun_path among supported platforms (darwin) is 104 bytes.
	maxSocketPath = 104
	pollInterval  = 10 * time.Millisecond
	readyBound    = 5 * time.Second
	endBound      = 5 * time.Second
)

// lifeline is package-level so it stays reachable until after m.Run(): an unreachable *os.File is
// closed by its finalizer, which would end the private server mid-run.
var lifeline *os.File

// Setup redirects the calling test binary's process tree to a private throwaway tmux server for
// the duration of m.Run(). When Setup finds tmux on PATH, the server, its dir and every
// alsoRemove dir end with this process however it ends; without tmux the dirs are removed only
// when m.Run returns (see the package doc's Lifetime section). It must be called from TestMain and
// its return value passed to os.Exit:
//
//	func TestMain(m *testing.M) { os.Exit(tmuxisolation.Setup(m)) }
//
// Order matters: the operator's original TMUX_TMPDIR/TMUX are captured FIRST (so
// OriginalTMUXTMPDIR can later reach the real socket), then TMUX_TMPDIR is pointed at a fresh
// private dir and TMUX is unset (load-bearing — see package doc), then the private server is
// started with its holder, then the tests run.
func Setup(m *testing.M, alsoRemove ...string) int {
	// 1. Capture the operator's original environment FIRST, before any mutation.
	originalTMUXTMPDIR = os.Getenv("TMUX_TMPDIR")
	originalTMUX = os.Getenv("TMUX")

	alsoRemove, err := removablePaths(alsoRemove)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tmuxisolation: %v\n", err)
		return 1
	}
	removeAll := func(paths []string) {
		for _, p := range paths {
			_ = os.RemoveAll(p)
		}
	}

	// 2. Create a private temp dir to host the throwaway server's socket. It is absolute because
	// tests change their working directory and a relative -S would follow them.
	dir, err := os.MkdirTemp("", privateDirPrefix)
	if err == nil {
		dir, err = filepath.Abs(dir)
	}
	if err != nil {
		removeAll(alsoRemove)
		// Fail closed: without isolation we must not run tests that could reach
		// the operator's real socket.
		panic("tmuxisolation: cannot create private TMUX_TMPDIR: " + err.Error())
	}
	owned := append([]string{dir}, alsoRemove...)

	// 3 + 4. Redirect the whole process tree to the private socket and remove the
	// inside-tmux fallback. Both are required (see package doc).
	os.Setenv("TMUX_TMPDIR", dir)
	os.Unsetenv("TMUX")

	// 4b. Load-bearing: NeutralizeAFEnv() — prefix-wipe the AF_*/CLAUDE_* family
	// (keeping AF_TEST_*) so an ambient AF_SOURCE_ROOT cannot outrank a test's
	// own compiledSourceRoot and leak agent-gen writes into the operator's real
	// checkout (#327/AC-2). MUST run before m.Run(); a call after it never takes
	// effect. Do not "optimize away" (mirrors the Unsetenv("TMUX") idiom above).
	NeutralizeAFEnv()

	// 4c. Test panes are login shells, and a server started lazily by the first pane would carry
	// the real HOME, so every pane would run the operator's ~/.bash_profile relaunch guards
	// against the live factory. Start the server here with a private HOME, set on its own
	// commands only (a process-wide HOME would move GOCACHE and the git identity for every test).
	// Without tmux there is no server and so no holder: this process removes its dirs itself, and
	// only when m.Run returns, so an os.Exit, panic, timeout or signal leaves them behind.
	tmuxPath, err := exec.LookPath("tmux")
	if err == nil {
		tmuxPath, err = filepath.Abs(tmuxPath)
	}
	if err != nil {
		code := m.Run()
		removeAll(owned)
		return code
	}
	srv, err := startPrivateServer(tmuxPath, dir, alsoRemove)
	if err != nil {
		fmt.Fprintf(os.Stderr, "tmuxisolation: %v\n", err)
		removeAll(owned)
		return 1
	}

	// 5. Run the package's tests against the private server.
	code := m.Run()

	// 6. End the server through its holder, and wait so that this process exiting means the
	// server is gone. Silent on success: some re-exec'd copies run with a stderr nobody reads.
	srv.end()
	removeAll(owned)
	return code
}

// privateServer is the running private server: the tmux binary that started it, its dir, its
// explicit socket and its pid.
type privateServer struct {
	tmux, dir, sock string
	pid             int
}

func sockPath(dir string) string {
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), "default")
}

func startPrivateServer(tmuxPath, dir string, alsoRemove []string) (*privateServer, error) {
	s := &privateServer{tmux: tmuxPath, dir: dir, sock: sockPath(dir)}
	if len(s.sock) >= maxSocketPath {
		return nil, fmt.Errorf("private socket path %s is %d bytes; a unix socket path must stay under %d, so TMPDIR is too long", s.sock, len(s.sock), maxSocketPath)
	}
	// tmux does not create the socket's directory when given -S.
	if err := os.MkdirAll(filepath.Dir(s.sock), 0o700); err != nil {
		return nil, err
	}
	f, err := openLifeline(dir)
	if err != nil {
		return nil, fmt.Errorf("opening the private server's lifeline: %w", err)
	}
	lifeline = f
	holder := filepath.Join(dir, "holder.sh")
	if err := os.WriteFile(holder, []byte(s.holderScript(alsoRemove)), 0o600); err != nil {
		closeLifeline()
		return nil, err
	}
	// The pane execs /bin/sh on a file so the script never depends on the user's default-shell,
	// and exit-empty off stays as a second guard of the private HOME should the holder ever die
	// while its owner lives.
	out, err := s.command("new-session", "-d", "-s", holderSession, "exec /bin/sh "+shq(holder),
		";", "set-option", "-s", "exit-empty", "off").CombinedOutput()
	if err != nil {
		s.abandon()
		return nil, fmt.Errorf("starting the private tmux server: %v\n%s", err, out)
	}
	if err := s.awaitHolder(); err != nil {
		s.abandon()
		return nil, err
	}
	return s, nil
}

// holderScript is the holder pane's program. The dirs are removed and the server signalled only
// when the explicit socket and the pane's own $TMUX (<socket>,<pid>,<session>, read from the
// right so a comma in the path cannot shift it) name the same pid; otherwise the socket is left
// in place for the owner's guarded stop.
func (s *privateServer) holderScript(alsoRemove []string) string {
	return fmt.Sprintf(`FIFO=%s
READY=%s
SOCK=%s
TMUX_BIN=%s
exec 3<"$FIFO" || exit 1
: > "$READY"
while read -r _ <&3; do :; done
pid=$("$TMUX_BIN" -S "$SOCK" display-message -p '#{pid}' 2>&1)
own=${TMUX%%,*}
own=${own##*,}
if [ -n "$pid" ] && [ "$pid" = "$own" ]; then
	rm -rf -- %s
	kill -TERM "$pid"
fi
`, shq(filepath.Join(s.dir, lifelineName)), shq(s.readyPath()), shq(s.sock), shq(s.tmux),
		shqAll(append([]string{s.dir}, alsoRemove...)))
}

func (s *privateServer) readyPath() string { return filepath.Join(s.dir, "ready") }

// command addresses the private server only by its explicit socket. TMUX and TMUX_PANE never
// reach it; TMUX_TMPDIR and HOME are the private dir, which the server copies into every pane.
func (s *privateServer) command(args ...string) *exec.Cmd {
	cmd := exec.Command(s.tmux, append([]string{"-S", s.sock}, args...)...)
	env := make([]string, 0, len(os.Environ())+2)
	for _, kv := range os.Environ() {
		switch k, _, _ := strings.Cut(kv, "="); k {
		case "TMUX", "TMUX_PANE", "TMUX_TMPDIR", "HOME":
			continue
		}
		env = append(env, kv)
	}
	cmd.Env = append(env, "TMUX_TMPDIR="+s.dir, "HOME="+s.dir)
	return cmd
}

func (s *privateServer) awaitHolder() error {
	deadline := time.Now().Add(readyBound)
	for {
		if _, err := os.Stat(s.readyPath()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the private tmux server's holder did not start within %v", readyBound)
		}
		time.Sleep(pollInterval)
	}
	out, err := s.command("display-message", "-p", "#{pid}").Output()
	if err != nil {
		return fmt.Errorf("reading the private tmux server's pid: %v", err)
	}
	if s.pid, err = strconv.Atoi(strings.TrimSpace(string(out))); err != nil {
		return fmt.Errorf("reading the private tmux server's pid from %q: %v", out, err)
	}
	return nil
}

// abandon ends a server whose holder may not be armed. The stop comes before the lifeline closes:
// a holder that armed afterwards would block forever on a FIFO with no writer.
func (s *privateServer) abandon() {
	s.guardedStop()
	closeLifeline()
}

func (s *privateServer) end() {
	closeLifeline()
	deadline := time.Now().Add(endBound)
	for !serverGone(s.pid) {
		if time.Now().After(deadline) {
			s.guardedStop()
			fmt.Fprintf(os.Stderr, "tmuxisolation: the private tmux server (pid %d) did not end with its lifeline within %v\n", s.pid, endBound)
			return
		}
		time.Sleep(pollInterval)
	}
}

func closeLifeline() {
	if lifeline != nil {
		_ = lifeline.Close()
		lifeline = nil
	}
}

// guardedStop turns a wrong path into a leak, never a stop of a server this run does not own.
func (s *privateServer) guardedStop() {
	if err := stopRefusal(s.dir, s.sock); err != nil {
		fmt.Fprintf(os.Stderr, "tmuxisolation: not stopping the private tmux server: %v\n", err)
		return
	}
	_ = s.command("kill-server").Run()
}

// stopRefusal says why sock must not be stopped, or nil when it is this run's own private socket.
func stopRefusal(dir, sock string) error {
	switch {
	case !filepath.IsAbs(dir):
		return fmt.Errorf("private dir %q is not absolute", dir)
	case !strings.HasPrefix(filepath.Base(dir), privateDirPrefix):
		return fmt.Errorf("%q is not a private dir", dir)
	case sock != sockPath(dir):
		return fmt.Errorf("socket %q is not the one under %s", sock, dir)
	}
	foreign := []string{socketOfTMUX(originalTMUX), fmt.Sprintf("/tmp/tmux-%d/default", os.Getuid())}
	if originalTMUXTMPDIR != "" {
		foreign = append(foreign, sockPath(originalTMUXTMPDIR))
	}
	for _, f := range foreign {
		if f != "" && sock == f {
			return fmt.Errorf("socket %q belongs to the environment this run started in", sock)
		}
	}
	fi, err := os.Lstat(sock)
	if err != nil {
		return fmt.Errorf("socket %q: %w", sock, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%q is not a socket", sock)
	}
	return nil
}

// socketOfTMUX returns the socket part of a $TMUX value, <socket>,<pid>,<session>.
func socketOfTMUX(v string) string {
	for range 2 {
		i := strings.LastIndexByte(v, ',')
		if i < 0 {
			return ""
		}
		v = v[:i]
	}
	return v
}

// removablePaths returns the entries made absolute and clean, so an os.MkdirTemp result under a
// non-clean or relative TMPDIR is accepted and every later removal names it the same way whatever
// the cwd. "" is refused before filepath.Abs, which would turn it into the cwd.
func removablePaths(paths []string) ([]string, error) {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p == "" {
			return nil, checkRemovable(p)
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return nil, fmt.Errorf("refusing to remove %q at the end of the run: %w", p, err)
		}
		out = append(out, abs)
	}
	return out, checkRemovable(out...)
}

// checkRemovable refuses any path the detached holder must not hand to rm -rf.
func checkRemovable(paths ...string) error {
	for _, p := range paths {
		if p == "" || p == "/" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return fmt.Errorf("refusing to remove %q at the end of the run: want an absolute, clean path other than /", p)
		}
	}
	return nil
}

func shq(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func shqAll(paths []string) string {
	quoted := make([]string, len(paths))
	for i, p := range paths {
		quoted[i] = shq(p)
	}
	return strings.Join(quoted, " ")
}

// OriginalTMUXTMPDIR returns the operator's TMUX_TMPDIR as captured BEFORE Setup
// redirected it (empty string if the operator had none set). It is the
// cross-phase handle the Phase 5 SENTINEL uses to reach the operator's real tmux
// socket via a raw exec carrying TMUX_TMPDIR=<this value>. Valid only after
// Setup has run.
func OriginalTMUXTMPDIR() string {
	return originalTMUXTMPDIR
}

// OriginalTMUX returns the operator's $TMUX as captured BEFORE Setup unset it
// (empty string if the suite was not running inside tmux). Exposed alongside
// OriginalTMUXTMPDIR so a later phase can fully reconstruct the operator's
// pre-redirect tmux environment if needed. Valid only after Setup has run.
func OriginalTMUX() string {
	return originalTMUX
}
