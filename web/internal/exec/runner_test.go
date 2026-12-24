package exec

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
)

// compile-time proof the fake satisfies the seam (mirrors af-core seam_test.go).
var _ Runner = (*fakeRunner)(nil)

// call records one invocation of the fake Runner.
type call struct {
	Verb  string
	Args  []string
	Stdin []byte // the payload piped to the child (nil for plain Run calls)
	Ctx   context.Context
}

// fakeRunner is a hermetic, recording Runner double. It NEVER shells out, sleeps,
// or touches the filesystem. Modeled on af-core internal/cmd/hermetic_test.go's fakeTmux.
type fakeRunner struct {
	mu    sync.Mutex
	calls []call
	resp  map[string]Result // canned stdout keyed by verb
	err   map[string]error  // canned error keyed by verb

	chunks [][]byte // canned stream replayed to RunStream's onChunk, in order

	// serialization-window hooks (used only by TestSling_SerializedPerAgent).
	entered chan string   // receives the verb when a call enters Run
	block   chan struct{} // Run blocks until this is closed
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{resp: map[string]Result{}, err: map[string]error{}}
}

func (f *fakeRunner) Run(ctx context.Context, verb string, args ...string) (Result, error) {
	return f.RunStdin(ctx, nil, verb, args...)
}

// RunStdin records the call (including any piped stdin payload) and returns the canned result for
// the verb. Both seam methods funnel through here so a test can assert argv AND stdin uniformly.
func (f *fakeRunner) RunStdin(ctx context.Context, stdin []byte, verb string, args ...string) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{Verb: verb, Args: append([]string(nil), args...), Stdin: append([]byte(nil), stdin...), Ctx: ctx})
	entered, block := f.entered, f.block
	r, e := f.resp[verb], f.err[verb]
	f.mu.Unlock()

	if entered != nil {
		entered <- verb
	}
	if block != nil {
		<-block
	}
	return r, e
}

// RunStream records the call (verb + argv, like RunStdin — a stream has no piped stdin) into the SAME
// calls slice so lastCall/lastArgs assert it uniformly, then replays the canned chunks to onChunk in
// order so a chunking test can assert delivery.
func (f *fakeRunner) RunStream(ctx context.Context, onChunk func([]byte), verb string, args ...string) (Result, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{Verb: verb, Args: append([]string(nil), args...)})
	chunks := f.chunks
	r, e := f.resp[verb], f.err[verb]
	f.mu.Unlock()

	for _, c := range chunks {
		if onChunk != nil {
			onChunk(c)
		}
	}
	return r, e
}

// lastCall returns the most recently recorded call (for argv/stdin assertions).
func (f *fakeRunner) lastCall() call {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return call{}
	}
	return f.calls[len(f.calls)-1]
}

func (f *fakeRunner) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func (f *fakeRunner) lastArgs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.calls) == 0 {
		return nil
	}
	return f.calls[len(f.calls)-1].Args
}

// AC1 — No shell-string exec: a malicious field value is ONE literal argv element.
func TestExec_NoShellString(t *testing.T) {
	got := afArgv("down", "; rm -rf")
	want := []string{"af", "down", "; rm -rf"}
	if len(got) != len(want) {
		t.Fatalf("afArgv length = %d, want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("afArgv[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
	// And through the wrapper: the value reaches the Runner as one literal element.
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.DownAgent(context.Background(), "victim", false); err != nil {
		t.Fatalf("DownAgent: %v", err)
	}
	// argv tail must be exactly the agent name (no shell, no splitting).
	if a := fr.lastArgs(); len(a) != 1 || a[0] != "victim" {
		t.Fatalf("down args = %v, want [victim]", a)
	}
}

// AC6 — Injectable fake: the wrapper runs entirely against the fake; canned stdout flows back.
func TestRunner_InjectableFake(t *testing.T) {
	fr := newFakeRunner()
	fr.resp["agents"] = Result{Stdout: "[]", ExitCode: 0}
	w := NewWrapper(fr, "")

	out, err := w.AgentsListJSON(context.Background())
	if err != nil {
		t.Fatalf("AgentsListJSON: %v", err)
	}
	if out != "[]" {
		t.Fatalf("stdout = %q, want []", out)
	}
	if fr.callCount() != 1 {
		t.Fatalf("fake recorded %d calls, want 1 (handler must use the seam, not exec.Command)", fr.callCount())
	}
}

// AC3 — Per-agent serialization: two near-simultaneous mutations for the SAME agent;
// the second sees busy. Two DIFFERENT agents proceed concurrently.
func TestSling_SerializedPerAgent(t *testing.T) {
	fr := newFakeRunner()
	fr.entered = make(chan string, 1)
	fr.block = make(chan struct{})
	w := NewWrapper(fr, "")

	var wg sync.WaitGroup
	var firstErr, secondErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, firstErr = w.Sling(context.Background(), "alpha", "t", nil)
	}()

	// Wait until the first call is INSIDE Run (holding alpha's lock).
	<-fr.entered

	// Second mutation for the same agent must be rejected as busy (try-lock fails).
	_, secondErr = w.Sling(context.Background(), "alpha", "t", nil)
	if secondErr != ErrAgentBusy {
		t.Fatalf("second concurrent Sling(alpha) err = %v, want ErrAgentBusy", secondErr)
	}

	// A DIFFERENT agent is not blocked by alpha's lock (per-agent, not global).
	frBeta := newFakeRunner()
	wBeta := NewWrapper(frBeta, "")
	if _, err := wBeta.Sling(context.Background(), "beta", "t", nil); err != nil {
		t.Fatalf("Sling(beta) on its own wrapper should proceed, got %v", err)
	}

	close(fr.block) // release the first call
	wg.Wait()
	if firstErr != nil {
		t.Fatalf("first Sling(alpha) err = %v, want nil", firstErr)
	}
}

// AC3 corollary — different agents on the SAME wrapper run concurrently.
func TestMutate_DifferentAgentsConcurrent(t *testing.T) {
	fr := newFakeRunner()
	fr.entered = make(chan string, 2)
	fr.block = make(chan struct{})
	w := NewWrapper(fr, "")

	var wg sync.WaitGroup
	for _, name := range []string{"alpha", "beta"} {
		wg.Add(1)
		go func(n string) {
			defer wg.Done()
			_, _ = w.Sling(context.Background(), n, "t", nil)
		}(name)
	}
	// Both should enter Run concurrently (neither blocks the other).
	<-fr.entered
	<-fr.entered
	close(fr.block)
	wg.Wait()
	if fr.callCount() != 2 {
		t.Fatalf("expected 2 concurrent calls, got %d", fr.callCount())
	}
}

// Verb allowlist — the Runner refuses any verb outside the allowlist and never execs.
func TestRun_RejectsUnknownVerb(t *testing.T) {
	er := NewExecRunner("")
	execed := false
	er.execCommand = func(ctx context.Context, name string, args ...string) *osCmd {
		execed = true
		return nil
	}
	if _, err := er.Run(context.Background(), "rm", "-rf", "/"); err == nil {
		t.Fatalf("Run(rm) should be rejected by the verb allowlist")
	}
	if execed {
		t.Fatalf("an unknown verb must NEVER reach exec.Command")
	}
}

// Agent-name allowlist — injection-shaped names are refused at the wrapper, never exec'd.
func TestRun_RejectsBadAgentName(t *testing.T) {
	for _, bad := range []string{"a;rm", "../x", "agent name", "123start", "dispatch", ""} {
		fr := newFakeRunner()
		w := NewWrapper(fr, "")
		if _, err := w.DownAgent(context.Background(), bad, false); err == nil {
			t.Fatalf("DownAgent(%q) should be rejected", bad)
		}
		if fr.callCount() != 0 {
			t.Fatalf("DownAgent(%q) must not exec (recorded %d calls)", bad, fr.callCount())
		}
	}
}

// --var validation — bad keys/values rejected; an injection-shaped value passes as one literal arg.
func TestSling_VarValidation(t *testing.T) {
	// Bad key: not ^[A-Za-z0-9_]+$.
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.Sling(context.Background(), "alpha", "t", map[string]string{"bad-key": "v"}); err == nil {
		t.Fatalf("var key with a hyphen should be rejected")
	}
	if fr.callCount() != 0 {
		t.Fatalf("rejected var must not exec")
	}

	// Control char in value rejected.
	fr2 := newFakeRunner()
	w2 := NewWrapper(fr2, "")
	if _, err := w2.Sling(context.Background(), "alpha", "t", map[string]string{"k": "line1\nline2"}); err == nil {
		t.Fatalf("var value with a newline should be rejected")
	}

	// A shell-looking value is fine — it travels as one literal argv element.
	fr3 := newFakeRunner()
	w3 := NewWrapper(fr3, "")
	if _, err := w3.Sling(context.Background(), "alpha", "t", map[string]string{"k": "; rm -rf"}); err != nil {
		t.Fatalf("a literal shell-looking value should be accepted as one arg, got %v", err)
	}
	args := fr3.lastArgs()
	joined := ""
	for _, a := range args {
		if a == "k=; rm -rf" {
			joined = a
		}
	}
	if joined == "" {
		t.Fatalf("expected one literal var arg 'k=; rm -rf' in %v", args)
	}
}

// H-P3 — best-effort cross-actor pre-flight: an agent with .runtime/dispatched present is
// refused for sling/down/--reset. Bounded-TOCTOU mitigation only (no full-closure claim).
func TestRun_RefusesDispatchedAgent(t *testing.T) {
	root := t.TempDir()
	agentRuntime := filepath.Join(root, ".agentfactory", "agents", "alpha", ".runtime")
	if err := os.MkdirAll(agentRuntime, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agentRuntime, "dispatched"), []byte("@cli"), 0o644); err != nil {
		t.Fatal(err)
	}

	fr := newFakeRunner()
	w := NewWrapper(fr, root)

	if _, err := w.DownAgent(context.Background(), "alpha", false); err != ErrAgentOrchestrated {
		t.Fatalf("DownAgent(orchestrated) err = %v, want ErrAgentOrchestrated", err)
	}
	if _, err := w.Sling(context.Background(), "alpha", "t", nil); err != ErrAgentOrchestrated {
		t.Fatalf("Sling(orchestrated) err = %v, want ErrAgentOrchestrated", err)
	}
	if fr.callCount() != 0 {
		t.Fatalf("orchestrated agent must not be exec'd (recorded %d calls)", fr.callCount())
	}

	// A NON-dispatched agent under the same root proceeds.
	if _, err := w.DownAgent(context.Background(), "beta", false); err != nil {
		t.Fatalf("DownAgent(beta, not dispatched) err = %v, want nil", err)
	}
}

// Destructive --reset is wired through the down verb only when reset==true.
func TestDownAgent_ResetFlag(t *testing.T) {
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.DownAgent(context.Background(), "alpha", true); err != nil {
		t.Fatalf("DownAgent reset: %v", err)
	}
	args := fr.lastArgs()
	hasReset := false
	for _, a := range args {
		if a == "--reset" {
			hasReset = true
		}
	}
	if !hasReset {
		t.Fatalf("reset=true must append --reset, got %v", args)
	}
}

// Sling always force-resets, emits one --var per non-task field (sorted), and carries the
// operator's task as the POSITIONAL argument after a `--` terminator (#440 K1/H1). The UI sling
// argv must be byte-identical to `af sling --agent <name> --reset --var k=v -- "<task>"`.
func TestSling_ResetAndVarArgv(t *testing.T) {
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.Sling(context.Background(), "alpha", "do it", map[string]string{"k": "v"}); err != nil {
		t.Fatalf("Sling: %v", err)
	}
	got := fr.lastArgs()
	// vars sorted by varArgs (only k here); the task is the positional after the `--` terminator.
	want := []string{"--agent", "alpha", "--reset", "--var", "k=v", "--", "do it"}
	if len(got) != len(want) {
		t.Fatalf("sling argv = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("sling argv[%d] = %q, want %q (full: %v)", i, got[i], want[i], got)
		}
	}
}

// H1 — a dash-prefixed task is carried as the positional AFTER the `--` terminator, never parsed as
// a flag. Under af-core's cobra.MaximumNArgs(1) + default pflag, an unterminated "-n …" task would
// be misparsed as a flag and re-trigger the `task description required` error (AC-2). The `--`
// terminator (one literal argv element before the task) makes it safe; the argv-array exec (no
// shell) makes `--` zero-risk.
func TestSling_DashPrefixedTaskAfterTerminator(t *testing.T) {
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.Sling(context.Background(), "alpha", "-n drop tables", nil); err != nil {
		t.Fatalf("Sling(dash task): %v", err)
	}
	got := fr.lastArgs()
	want := []string{"--agent", "alpha", "--reset", "--", "-n drop tables"}
	if len(got) != len(want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("argv[%d] = %q, want %q (full=%v)", i, got[i], want[i], got)
		}
	}
	// the `--` must be immediately before the task, and the task is exactly one element.
	if got[len(got)-2] != "--" || got[len(got)-1] != "-n drop tables" {
		t.Fatalf("task must be the single positional after `--`, got tail %v", got[len(got)-2:])
	}
}

// A shell-looking task stays ONE literal argv element after `--` — no shell, no splitting (C2).
func TestSling_ShellLookingTaskIsOneArg(t *testing.T) {
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.Sling(context.Background(), "alpha", "; rm -rf /", nil); err != nil {
		t.Fatalf("a shell-looking task should be accepted as one literal positional, got %v", err)
	}
	got := fr.lastArgs()
	if len(got) < 2 || got[len(got)-2] != "--" || got[len(got)-1] != "; rm -rf /" {
		t.Fatalf("shell-looking task must be one literal positional after `--`, got %v", got)
	}
}

// A task with a control char is rejected by validateTask BEFORE any exec (no process is spawned).
func TestSling_RejectsControlCharTask(t *testing.T) {
	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.Sling(context.Background(), "alpha", "bad\ntask", nil); err == nil {
		t.Fatalf("a task with a newline must be rejected")
	}
	if fr.callCount() != 0 {
		t.Fatalf("a rejected task must never exec (recorded %d calls)", fr.callCount())
	}
}

// TestValidateTask — AC-3. The task is a free-text VALUE rule: reject control chars / newlines /
// 0x7f (the same rune predicate as validateVar's value loop), but ALLOW tab, commas, and a leading
// dash (the `--` terminator makes a dash-prefixed task safe). The `--var` key identifier regex
// (validVarKey) must NOT be applied — the task is free text, not an identifier.
func TestValidateTask(t *testing.T) {
	good := []string{
		"do the thing",
		"fix the bug, then verify", // comma allowed
		"-n drop tables",           // leading dash allowed (`--` terminator protects it)
		"--reset everything",       // double-dash prefix allowed
		"; rm -rf /",               // shell metacharacters are harmless (one literal argv element)
		"tab\there",                // tab (0x09) allowed
		"unicode café ☃ 日本語",       // arbitrary printable unicode allowed
		"",                         // empty has no control chars; arity is af-core's concern, not this value rule
	}
	for _, tk := range good {
		if err := validateTask(tk); err != nil {
			t.Errorf("validateTask(%q) = %v, want nil (must accept commas, leading dash, shell text)", tk, err)
		}
	}
	bad := []string{
		"line1\nline2",     // newline
		"carriage\rreturn", // carriage return
		"null\x00byte",     // C0 control
		"bell\x07now",      // C0 control
		"del\x7fhere",      // 0x7f DEL
	}
	for _, tk := range bad {
		if err := validateTask(tk); err == nil {
			t.Errorf("validateTask(%q) = nil, want error (control characters must be rejected)", tk)
		}
	}
}

// ValidateAgentName — the copied af-core rule (config.go:57,62-64,294-309).
func TestValidateAgentName(t *testing.T) {
	valid := []string{"a", "agent", "agent-1", "Agent_2", "x-y-z"}
	for _, v := range valid {
		if err := ValidateAgentName(v); err != nil {
			t.Errorf("ValidateAgentName(%q) = %v, want nil", v, err)
		}
	}
	invalid := []string{"", "agent;rm", "../../etc", "agent name", "123start", "dispatch", "operator", "watchdog", "af"}
	for _, v := range invalid {
		if err := ValidateAgentName(v); err == nil {
			t.Errorf("ValidateAgentName(%q) = nil, want error", v)
		}
	}
	// length cap (>64)
	long := ""
	for i := 0; i < 65; i++ {
		long += "a"
	}
	if err := ValidateAgentName(long); err == nil {
		t.Errorf("ValidateAgentName(65 chars) = nil, want error")
	}
}

// DispatchStatusJSON is a plain read of `af dispatch status --json` (no lock, no pre-flight).
func TestDispatchStatusJSON_Argv(t *testing.T) {
	fr := newFakeRunner()
	fr.resp["dispatch"] = Result{Stdout: `{"dispatcher_running":true,"entries":[]}`}
	w := NewWrapper(fr, "")

	out, err := w.DispatchStatusJSON(context.Background())
	if err != nil {
		t.Fatalf("DispatchStatusJSON: %v", err)
	}
	if out != `{"dispatcher_running":true,"entries":[]}` {
		t.Fatalf("stdout = %q", out)
	}
	c := fr.lastCall()
	if c.Verb != "dispatch" {
		t.Fatalf("verb = %q, want dispatch", c.Verb)
	}
	want := []string{"status", "--json"}
	if len(c.Args) != 2 || c.Args[0] != want[0] || c.Args[1] != want[1] {
		t.Fatalf("argv = %v, want %v", c.Args, want)
	}
	if c.Stdin != nil {
		t.Fatalf("a read must not pipe stdin, got %q", c.Stdin)
	}
}

// ConfigSet pipes the full config payload to `af config <file> set` on stdin and validates the
// file allowlist (factory.json is read-only).
//
// #620 Phase 2 widened the allowlist from two files to four. The loop is driven by
// configWritableFiles — the allowlist ITSELF — rather than by a hand-typed list, so adding a fifth
// file cannot land with this test still covering only the original two.
func TestConfigSet_RoutesStdinThroughAfConfigSet(t *testing.T) {
	payload := []byte(`{"repos":["o/r"],"trigger_label":"go","mappings":[{"labels":["bug"],"agent":"rootcause"}]}`)

	files := make([]string, 0, len(configWritableFiles))
	for f, ok := range configWritableFiles {
		if ok {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	if want := []string{"dispatch", "messaging", "startup", "statusline"}; len(files) != len(want) {
		t.Fatalf("the write allowlist is %v, want the four files af-core ships a console setter for (%v)", files, want)
	}

	for _, file := range files {
		fr := newFakeRunner()
		w := NewWrapper(fr, "")
		if _, err := w.ConfigSet(context.Background(), file, payload, ""); err != nil {
			t.Fatalf("ConfigSet(%s): %v", file, err)
		}
		c := fr.lastCall()
		if c.Verb != "config" {
			t.Fatalf("verb = %q, want config", c.Verb)
		}
		want := []string{file, "set"}
		if len(c.Args) != 2 || c.Args[0] != want[0] || c.Args[1] != want[1] {
			t.Fatalf("argv = %v, want %v", c.Args, want)
		}
		if string(c.Stdin) != string(payload) {
			t.Fatalf("stdin = %q, want %q", c.Stdin, payload)
		}
	}

	// factory.json (and any other file) is rejected BEFORE exec — there is no `af config factory set`.
	// models is in the same class for a different reason: af-core registers no --if-content-hash on
	// its setter, and the console never sends a profile body back.
	for _, file := range []string{"factory", "agents", "models", "telemetry", "build-host", "", "../dispatch", "dispatch set"} {
		fr := newFakeRunner()
		w := NewWrapper(fr, "")
		if _, err := w.ConfigSet(context.Background(), file, payload, ""); err == nil {
			t.Fatalf("ConfigSet(%q) must be rejected", file)
		}
		if fr.callCount() != 0 {
			t.Fatalf("a non-writable file (%q) must never reach exec (recorded %d calls)", file, fr.callCount())
		}
	}
}

// #620 Phase 2 — the compare-and-set precondition reaches af as ONE argv token. The single-token `=`
// form is what makes the value unable to re-parse as a flag no matter what it contains, and the
// digest is shape-checked here so a caller-supplied string can never become an argv element at all.
func TestConfigSet_ForwardsIfContentHash(t *testing.T) {
	const digest = "9f2c1b4e5a6d7c8f90a1b2c3d4e5f60718293a4b5c6d7e8f9012a3b4c5d6e7f8"
	payload := []byte(`{}`)

	fr := newFakeRunner()
	if _, err := NewWrapper(fr, "").ConfigSet(context.Background(), "dispatch", payload, digest); err != nil {
		t.Fatalf("ConfigSet with a precondition: %v", err)
	}
	c := fr.lastCall()
	want := []string{"dispatch", "set", "--if-content-hash=" + digest}
	if len(c.Args) != 3 || c.Args[0] != want[0] || c.Args[1] != want[1] || c.Args[2] != want[2] {
		t.Fatalf("argv = %v, want %v", c.Args, want)
	}

	// Omitted: the argv must not grow a flag at all, so an af without the flag still works.
	fr = newFakeRunner()
	if _, err := NewWrapper(fr, "").ConfigSet(context.Background(), "dispatch", payload, ""); err != nil {
		t.Fatal(err)
	}
	if len(fr.lastCall().Args) != 2 {
		t.Fatalf("argv = %v, want exactly [dispatch set]", fr.lastCall().Args)
	}

	// Anything that is not a sha256 hex digest is refused BEFORE exec. The shape rule is the whole
	// defence: a value that reached argv could otherwise carry `--force`, a newline, or a quote.
	for _, bad := range []string{
		"not-a-hash",
		digest + "0",             // too long
		digest[:63],              // too short
		"ZZ" + digest[2:],        // non-hex
		"--force",                // a flag
		digest + " --something",  // a smuggled second token
		digest + "\n--something", // a smuggled newline
	} {
		fr := newFakeRunner()
		if _, err := NewWrapper(fr, "").ConfigSet(context.Background(), "dispatch", payload, bad); err == nil {
			t.Errorf("ConfigSet accepted the malformed precondition %q", bad)
		}
		if fr.callCount() != 0 {
			t.Errorf("the malformed precondition %q reached exec (%d calls)", bad, fr.callCount())
		}
	}
}

// ConfigFingerprintJSON is a pure read: no stdin, and the argv is three literal tokens with nothing
// caller-supplied in it.
func TestConfigFingerprint_RoutesThroughAfConfigFingerprint(t *testing.T) {
	fr := newFakeRunner()
	fr.resp["config"] = Result{Stdout: `{"state":"ok","fingerprint":"abc"}`}
	got, err := NewWrapper(fr, "").ConfigFingerprintJSON(context.Background())
	if err != nil {
		t.Fatalf("ConfigFingerprintJSON: %v", err)
	}
	if got != `{"state":"ok","fingerprint":"abc"}` {
		t.Fatalf("stdout = %q, want the envelope verbatim", got)
	}
	c := fr.lastCall()
	want := []string{"fingerprint", "--json"}
	if c.Verb != "config" || len(c.Args) != 2 || c.Args[0] != want[0] || c.Args[1] != want[1] {
		t.Fatalf("argv = %s %v, want config %v", c.Verb, c.Args, want)
	}
	if c.Stdin != nil {
		t.Fatalf("a read must not pipe stdin, got %q", c.Stdin)
	}
}

// ConfigSet surfaces a non-zero `af` exit (the friendly per-field validation error) as an error.
func TestConfigSet_SurfacesValidationError(t *testing.T) {
	fr := newFakeRunner()
	fr.err["config"] = errFakeReject
	w := NewWrapper(fr, "")
	if _, err := w.ConfigSet(context.Background(), "dispatch", []byte(`{}`), ""); err == nil {
		t.Fatalf("ConfigSet must surface the af validation error")
	}
}

var errFakeReject = errFake("dispatch mapping references unknown agent \"ghost\"")

type errFake string

func (e errFake) Error() string { return string(e) }

// config is now on the allowlist (Phase 3) so the real runner permits the verb (it would otherwise
// fail closed before exec).
func TestValidateVerb_AllowsConfig(t *testing.T) {
	if err := ValidateVerb("config"); err != nil {
		t.Fatalf("config must be allowlisted: %v", err)
	}
}

// ---- #432 Phase 4: cmd.Dir regression coverage (K6 + K6′) ----
//
// These tests lock the Phase-2 fix (runner.go: `if e.root != "" { cmd.Dir = e.root }`) against
// silent regression. They reassign the internal execCommand seam to CAPTURE the constructed *osCmd,
// the same pattern as TestRun_RejectsUnknownVerb above — but for a VALID verb, so run() proceeds to
// set cmd.Dir and call cmd.Run(). The fake therefore returns a REAL *osCmd (not nil): run() sets its
// .Dir BEFORE cmd.Run(), and pointing the command at a guaranteed-nonexistent program makes cmd.Run()
// fail at LookPath WITHOUT forking — so the assertion reads .Dir with no real process spawned.

// nonexistentBinary is a guaranteed-absent program name. It must NEVER be "af": the real af IS on this
// host's PATH (e.g. ~/.local/bin/af), so naming the fake's command "af" would spawn a live af against
// the captured argv. An absent name makes cmd.Run() fail at LookPath instead of forking.
const nonexistentBinary = "af-cmddir-test-no-such-binary"

// captureCmdDir reassigns er.execCommand to record the *osCmd run() constructs (so the test can read
// the .Dir field the fix sets) without ever spawning a process.
func captureCmdDir(er *ExecRunner, captured **osCmd) {
	er.execCommand = func(ctx context.Context, name string, args ...string) *osCmd {
		c := osexec.CommandContext(ctx, nonexistentBinary, args...)
		*captured = c
		return c
	}
}

// K6 — the fix proper: with the process cwd in a NON-factory directory, NewExecRunner(factoryRoot)
// must pin the spawned af child's cmd.Dir to factoryRoot (the channel is cmd.Dir, NOT AF_ROOT), so the
// af child reads the intended factory instead of inheriting the console's cwd (#432).
func TestExecRunner_SetsCmdDir(t *testing.T) {
	t.Chdir(t.TempDir()) // process cwd is a non-factory dir: an inherited-cwd regression would read the wrong place

	factoryRoot := t.TempDir()
	er := NewExecRunner(factoryRoot)

	var captured *osCmd
	captureCmdDir(er, &captured)

	_, _ = er.Run(context.Background(), "agents", "list", "--json") // run() sets captured.Dir, then cmd.Run() fails at LookPath (no fork)

	if captured == nil {
		t.Fatalf("execCommand seam was never reached for a valid verb")
	}
	if captured.Dir != factoryRoot {
		t.Fatalf("cmd.Dir = %q, want factory root %q (the af child must run IN the resolved factory, not inherit the console cwd)", captured.Dir, factoryRoot)
	}
}

// K6 companion — NewExecRunner("") is the documented opt-out (used by unit tests that reject the verb
// before exec). It must leave cmd.Dir empty so the child inherits the caller's cwd.
func TestExecRunner_EmptyRoot_InheritsCwd(t *testing.T) {
	er := NewExecRunner("")

	var captured *osCmd
	captureCmdDir(er, &captured)

	_, _ = er.Run(context.Background(), "agents", "list", "--json")

	if captured == nil {
		t.Fatalf("execCommand seam was never reached for a valid verb")
	}
	if captured.Dir != "" {
		t.Fatalf("cmd.Dir = %q, want empty (NewExecRunner(%q) must inherit the caller's cwd)", captured.Dir, "")
	}
}

// K6′ — the shared-seam invariant: because cmd.Dir is set ONCE in the shared run core, EVERY
// allowlisted verb must carry it. This proves the fix is systemic (not just present for the one verb
// K6 tests) and closes the sibling-bug class where a newly added verb silently bypasses the pin. The
// mutating verbs (down/sling/config) are driven ONLY through the execCommand seam — never a live af —
// so the source-lint (server/lint_test.go: TestExec_NoLiveTreeMutation) stays green.
func TestRun_AllVerbs_CarryCmdDir(t *testing.T) {
	factoryRoot := t.TempDir()
	// The exact allowlist from validate.go (allowedVerbs). A new verb added there without being added
	// here is itself a prompt to re-confirm this invariant.
	verbs := []string{"up", "down", "sling", "agents", "formula", "dispatch", "step", "config", "mail", "install", "telemetry", "decision"}
	for _, verb := range verbs {
		t.Run(verb, func(t *testing.T) {
			er := NewExecRunner(factoryRoot)
			var captured *osCmd
			captureCmdDir(er, &captured)

			_, _ = er.Run(context.Background(), verb)

			if captured == nil {
				t.Fatalf("verb %q never reached the execCommand seam", verb)
			}
			if captured.Dir == "" {
				t.Fatalf("verb %q: cmd.Dir is empty — the fix must pin cmd.Dir for EVERY allowlisted verb", verb)
			}
			if captured.Dir != factoryRoot {
				t.Fatalf("verb %q: cmd.Dir = %q, want %q", verb, captured.Dir, factoryRoot)
			}
		})
	}
}

// ---- #500 Phase 1: MailSend (the web mail composer's write path) ----

// mail is now on the allowlist (#500 Phase 1) so the real runner permits the verb (the wrapper
// fixes the subcommand to `send`).
func TestValidateVerb_AllowsMail(t *testing.T) {
	if err := ValidateVerb("mail"); err != nil {
		t.Fatalf("mail must be allowlisted: %v", err)
	}
}

// MailSend's argv is byte-pinned: single-token `=` flag forms (a dash-leading value can never
// re-parse as a flag — design-doc "Mail argv form"), the wrapper-pinned constant sender, and
// the fixed reply-blackhole footer inside the --message element. A shell-hostile body travels
// as ONE literal argv element (C2 argv-array exec — no shell, no splitting).
func TestWrapper_MailSend_ArgvExact(t *testing.T) {
	const footer = "\n\n(sent from the web console; replies to 'operator' are not monitored)"

	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	body := "status: green\nnext: verify" // multi-line is legal mail (validateMailBody allows \n)
	if _, err := w.MailSend(context.Background(), "designer", "Build status", body); err != nil {
		t.Fatalf("MailSend: %v", err)
	}
	c := fr.lastCall()
	if c.Verb != "mail" {
		t.Fatalf("verb = %q, want mail", c.Verb)
	}
	want := []string{"send", "designer", "--subject=Build status", "--message=" + body + footer, "--from=operator"}
	if len(c.Args) != len(want) {
		t.Fatalf("mail argv = %v, want %v", c.Args, want)
	}
	for i := range want {
		if c.Args[i] != want[i] {
			t.Fatalf("mail argv[%d] = %q, want %q (full: %v)", i, c.Args[i], want[i], c.Args)
		}
	}
	if c.Stdin != nil {
		t.Fatalf("MailSend is a plain Run — it must not pipe stdin, got %q", c.Stdin)
	}

	// A shell-looking body stays ONE literal --message element (plus the footer).
	fr2 := newFakeRunner()
	w2 := NewWrapper(fr2, "")
	if _, err := w2.MailSend(context.Background(), "designer", "s", "; rm -rf /"); err != nil {
		t.Fatalf("a shell-looking body should be accepted as one literal element, got %v", err)
	}
	got := fr2.lastArgs()
	if len(got) != 5 || got[3] != "--message=; rm -rf /"+footer {
		t.Fatalf("shell-looking body must be one literal --message element, got %v", got)
	}
}

// MailSend is DIRECT exec (design-doc "Mail concurrency class"): no per-agent lock and no
// .runtime/dispatched pre-flight, because mail's primary recipients ARE dispatched agents —
// mail targets the mailbox, not the running session. Proven both ways: (a) while the SAME
// agent's mutate-lock is held by a parked Sling, MailSend must not see ErrAgentBusy; (b) while
// the dispatched marker exists, MailSend must not see ErrAgentOrchestrated — while DownAgent
// on the same wrapper still must, proving the marker is real and only MailSend bypasses it.
func TestWrapper_MailSend_NoLock(t *testing.T) {
	// (a) same-agent mutate-lock held by a parked Sling.
	fr := newFakeRunner()
	fr.entered = make(chan string, 1)
	fr.block = make(chan struct{})
	w := NewWrapper(fr, "")

	var wg sync.WaitGroup
	var slingErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, slingErr = w.Sling(context.Background(), "alpha", "t", nil)
	}()
	<-fr.entered // the Sling is now parked INSIDE Run, holding alpha's mutate-lock

	// Unhook the park for subsequent calls so MailSend itself is not blocked by the fake.
	fr.mu.Lock()
	blockCh := fr.block
	fr.entered, fr.block = nil, nil
	fr.mu.Unlock()

	if _, err := w.MailSend(context.Background(), "alpha", "subject", "body"); err != nil {
		t.Fatalf("MailSend while alpha's mutate-lock is held = %v, want nil (must not be ErrAgentBusy)", err)
	}
	if c := fr.lastCall(); c.Verb != "mail" {
		t.Fatalf("MailSend must exec while the lock is held; last verb = %q", c.Verb)
	}
	close(blockCh)
	wg.Wait()
	if slingErr != nil {
		t.Fatalf("parked Sling err = %v, want nil", slingErr)
	}

	// (b) dispatched marker present.
	root := t.TempDir()
	runtimeDir := filepath.Join(root, ".agentfactory", "agents", "alpha", ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runtimeDir, "dispatched"), []byte("@dispatch"), 0o644); err != nil {
		t.Fatal(err)
	}
	fr2 := newFakeRunner()
	w2 := NewWrapper(fr2, root)
	if _, err := w2.DownAgent(context.Background(), "alpha", false); err != ErrAgentOrchestrated {
		t.Fatalf("DownAgent(dispatched) err = %v, want ErrAgentOrchestrated (the marker must be effective)", err)
	}
	if _, err := w2.MailSend(context.Background(), "alpha", "subject", "body"); err != nil {
		t.Fatalf("MailSend(dispatched agent) err = %v, want nil (mail must reach dispatched agents)", err)
	}
	if c := fr2.lastCall(); c.Verb != "mail" {
		t.Fatalf("MailSend(dispatched) must exec; last verb = %q", c.Verb)
	}
}

// Invalid recipient/subject/body is rejected BEFORE any exec (the ConfigSet precedent):
// the fake records zero calls. A multi-line body is ACCEPTED — mail is legitimately
// multi-line, which is exactly why validateMailBody is a NEW rule and not validateVar reuse.
func TestWrapper_MailSend_ValidationRejectsBeforeExec(t *testing.T) {
	cases := []struct {
		label, name, subject, body string
	}{
		{"empty subject", "alpha", "", "body"},
		{"empty body", "alpha", "subject", ""},
		{"oversize subject >200", "alpha", strings.Repeat("a", 201), "body"},
		{"oversize body >10000", "alpha", "subject", strings.Repeat("b", 10001)},
		{"ESC in subject", "alpha", "esc\x1bhere", "body"},
		{"ESC in body", "alpha", "subject", "esc\x1bhere"},
		{"carriage return in body", "alpha", "subject", "line1\r\nline2"},
		{"newline in subject", "alpha", "two\nlines", "body"},
		{"bad agent name", "a;rm", "subject", "body"},
		{"reserved agent name", "dispatch", "subject", "body"},
	}
	for _, tc := range cases {
		fr := newFakeRunner()
		w := NewWrapper(fr, "")
		if _, err := w.MailSend(context.Background(), tc.name, tc.subject, tc.body); err == nil {
			t.Errorf("%s: MailSend returned nil error, want rejection", tc.label)
		}
		if fr.callCount() != 0 {
			t.Errorf("%s: rejected mail must never exec (recorded %d calls)", tc.label, fr.callCount())
		}
	}

	fr := newFakeRunner()
	w := NewWrapper(fr, "")
	if _, err := w.MailSend(context.Background(), "alpha", "subject", "line1\nline2\n\ttabbed"); err != nil {
		t.Fatalf("a multi-line body must be accepted, got %v", err)
	}
	if fr.callCount() != 1 {
		t.Fatalf("accepted mail must exec exactly once, got %d", fr.callCount())
	}
}

// validateMailSubject — non-empty, ≤200 RUNES, and the validateVar value predicate. Tab is
// allowed (the predicate is copied verbatim — IMPLREADME Gotcha 9) and the cap counts runes,
// not bytes (Gotcha 10), so a 200-rune multibyte subject is legal.
func TestValidateMailSubject(t *testing.T) {
	good := []string{
		"Build status",
		"unicode café ☃ 日本語",
		"tab\there", // predicate copied verbatim from validateVar: tab allowed (Gotcha 9)
		strings.Repeat("a", 200),
		strings.Repeat("é", 200), // 200 runes / 400 bytes — the cap is runes (Gotcha 10)
	}
	for _, s := range good {
		if err := validateMailSubject(s); err != nil {
			t.Errorf("validateMailSubject(%q) = %v, want nil", s, err)
		}
	}
	bad := []string{
		"",
		strings.Repeat("a", 201),
		"two\nlines",
		"carriage\rreturn",
		"esc\x1bseq",
		"null\x00byte",
		"del\x7fhere",
	}
	for _, s := range bad {
		if err := validateMailSubject(s); err == nil {
			t.Errorf("validateMailSubject(%q) = nil, want error", s)
		}
	}
}

// validateMailBody — non-empty, ≤10000 RUNES; \n and \t allowed (mail is multi-line), \r,
// the other C0 controls, and 0x7f rejected. A deliberately NEW rule: validateVar rejects \n.
func TestValidateMailBody(t *testing.T) {
	good := []string{
		"one line",
		"line1\nline2\nline3",
		"tab\there",
		"unicode café ☃ 日本語",
		strings.Repeat("b", 10000),
	}
	for _, b := range good {
		if err := validateMailBody(b); err != nil {
			t.Errorf("validateMailBody(%q) = %v, want nil", b, err)
		}
	}
	bad := []string{
		"",
		strings.Repeat("b", 10001),
		"carriage\rreturn",
		"esc\x1bseq",
		"null\x00byte",
		"bell\x07now",
		"del\x7fhere",
	}
	for _, b := range bad {
		if err := validateMailBody(b); err == nil {
			t.Errorf("validateMailBody(%q) = nil, want error", b)
		}
	}
}

// ---- #580 Phase 3: the telemetry read surface (status | report | usage) ----

// TestValidateTelemetryInstance mirrors the root-side rule authored in Phase 2
// (internal/cmd/telemetry_where.go): shape, length bound, empty rejection — and, load-bearing for a
// value that reaches a browser, that the rejected input is never quoted back.
func TestValidateTelemetryInstance(t *testing.T) {
	valid := []string{
		"af-1234abcd", // the real formula-instance shape: the hyphen is why validVarKey is unusable
		"wt-dff0c4",
		"a",
		"Agent_9",
		strings.Repeat("a", 64), // exactly at the bound
	}
	for _, id := range valid {
		if err := ValidateTelemetryInstance(id); err != nil {
			t.Errorf("ValidateTelemetryInstance(%q) = %v, want nil", id, err)
		}
	}

	invalid := []string{
		"",                      // empty
		strings.Repeat("a", 65), // one past the bound
		"1leading-digit",
		"-leading-hyphen",
		"has space",
		"has;semicolon",
		"has'quote",
		"has\"doublequote",
		"has/slash",
		"has.dot",
		"has\nnewline",
		"has\x00null",
	}
	for _, id := range invalid {
		if err := ValidateTelemetryInstance(id); err == nil {
			t.Errorf("ValidateTelemetryInstance(%q) = nil, want error", id)
		}
	}

	// The root rule's reason applies here with more force: this text becomes a field of a JSON
	// payload delivered to a browser, so echoing a hostile value would give an injection attempt a
	// second delivery route.
	hostile := "<script>alert(1)</script>"
	err := ValidateTelemetryInstance(hostile)
	if err == nil {
		t.Fatalf("ValidateTelemetryInstance(%q) = nil, want error", hostile)
	}
	if strings.Contains(err.Error(), hostile) || strings.Contains(err.Error(), "script") {
		t.Errorf("error echoes the rejected value: %q", err.Error())
	}
}

// TestWrapper_TelemetryArgvExact byte-pins the argv of all three read methods. The subcommand is a
// bare literal in each, so no caller input can displace it. The two original filters ride as
// two-element flag pairs; the four #780 filters ride as ONE `--flag=value` element each, so a value
// can never occupy an argv slot of its own and be read as a flag or a positional.
func TestWrapper_TelemetryArgvExact(t *testing.T) {
	report := func(f TelemetryFilter) func(*Wrapper) error {
		return func(w *Wrapper) error { _, err := w.TelemetryReport(context.Background(), f); return err }
	}
	cases := []struct {
		name string
		call func(*Wrapper) error
		want []string
	}{
		{
			name: "status takes no filters",
			call: func(w *Wrapper) error { _, err := w.TelemetryStatus(context.Background()); return err },
			want: []string{"status", "--json"},
		},
		{name: "report unfiltered", call: report(TelemetryFilter{}), want: []string{"report", "--json"}},
		{name: "report agent only", call: report(TelemetryFilter{Agent: "solver"}), want: []string{"report", "--json", "--agent", "solver"}},
		{name: "report instance only", call: report(TelemetryFilter{Instance: "af-1234abcd"}), want: []string{"report", "--json", "--instance", "af-1234abcd"}},
		{
			name: "report both filters",
			call: report(TelemetryFilter{Agent: "solver", Instance: "af-1234abcd"}),
			want: []string{"report", "--json", "--agent", "solver", "--instance", "af-1234abcd"},
		},
		{name: "report model only", call: report(TelemetryFilter{Model: "qwen/qwen3.8-27b"}), want: []string{"report", "--json", "--model=qwen/qwen3.8-27b"}},
		{name: "report step only", call: report(TelemetryFilter{Step: "fable-implement/load-context"}), want: []string{"report", "--json", "--step=fable-implement/load-context"}},
		{name: "report run-line step", call: report(TelemetryFilter{Step: "between_steps"}), want: []string{"report", "--json", "--step=between_steps"}},
		{name: "report since only", call: report(TelemetryFilter{Since: "2026-11-20T00:00:00.000Z"}), want: []string{"report", "--json", "--since=2026-11-20T00:00:00.000Z"}},
		{name: "report until only", call: report(TelemetryFilter{Until: "2026-11-21T00:00:00+05:30"}), want: []string{"report", "--json", "--until=2026-11-21T00:00:00+05:30"}},
		{
			name: "report all six filters",
			call: report(TelemetryFilter{
				Agent: "solver", Instance: "af-1234abcd", Model: "claude-opus-5-5",
				Step: "fable-implement/load-context", Since: "2026-11-20T00:00:00.000Z", Until: "2026-11-21T00:00:00.000Z",
			}),
			want: []string{"report", "--json", "--agent", "solver", "--instance", "af-1234abcd",
				"--model=claude-opus-5-5", "--step=fable-implement/load-context",
				"--since=2026-11-20T00:00:00.000Z", "--until=2026-11-21T00:00:00.000Z"},
		},
		{
			name: "usage unfiltered",
			call: func(w *Wrapper) error { _, err := w.TelemetryUsage(context.Background(), "", ""); return err },
			want: []string{"usage", "--json"},
		},
		{
			name: "usage both filters",
			call: func(w *Wrapper) error {
				_, err := w.TelemetryUsage(context.Background(), "solver", "af-1234abcd")
				return err
			},
			want: []string{"usage", "--json", "--agent", "solver", "--instance", "af-1234abcd"},
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fr := newFakeRunner()
			w := NewWrapper(fr, "")
			if err := c.call(w); err != nil {
				t.Fatalf("call: %v", err)
			}
			got := fr.lastCall()
			if got.Verb != "telemetry" {
				t.Fatalf("verb = %q, want telemetry", got.Verb)
			}
			if len(got.Args) != len(c.want) {
				t.Fatalf("argv = %v, want %v", got.Args, c.want)
			}
			for i := range c.want {
				if got.Args[i] != c.want[i] {
					t.Fatalf("argv[%d] = %q, want %q (full=%v)", i, got.Args[i], c.want[i], got.Args)
				}
			}
		})
	}

	// A rejected value of a new filter reaches no runner, and its message does not carry it: the
	// message becomes a field of a JSON payload delivered to a browser.
	for _, f := range []TelemetryFilter{
		{Model: "<script>x"}, {Model: "-x"}, {Step: "a b/c"}, {Step: "--requests"},
		{Since: "yesterday<script>"}, {Until: "2026-11-21 00:00:00"},
	} {
		fr := newFakeRunner()
		_, err := NewWrapper(fr, "").TelemetryReport(context.Background(), f)
		if err == nil {
			t.Errorf("TelemetryReport(%+v) = nil, want a refusal", f)
			continue
		}
		if fr.callCount() != 0 {
			t.Errorf("TelemetryReport(%+v) reached the runner despite an invalid value", f)
		}
		for _, v := range []string{f.Model, f.Step, f.Since, f.Until} {
			if v != "" && strings.Contains(err.Error(), v) {
				t.Errorf("refusal echoes the rejected value %q: %q", v, err.Error())
			}
		}
	}
}

// TestWrapper_TelemetryCannotConstructOnOff proves a NEGATIVE mechanically rather than by
// inspection: every telemetry method is driven with inputs chosen to smuggle a gate verb, the
// backlog-drain flag or the per-request flag through a filter, and NO recorded argv element may be
// one of them.
//
// The gate file stays operator/CLI-owned. --export is a flag on the same command whose output no
// parser accepts, and --requests computes a per-request table the console has no pane for; both are
// reachable only by the CLI's own operator.
func TestWrapper_TelemetryCannotConstructOnOff(t *testing.T) {
	forbidden := map[string]bool{"on": true, "off": true, "--export": true, "export": true, "--requests": true}

	// Values a caller might use to try to reach a forbidden argv element.
	hostile := []string{
		"on", "off", "--export", "--requests",
		"-on", "--on", "on ", " on", "-x",
		"x --export", "x --requests", "a;on", "a\non",
		"", "solver",
	}

	fr := newFakeRunner()
	w := NewWrapper(fr, "")

	// Status takes no caller input at all — the strongest form of containment.
	if _, err := w.TelemetryStatus(context.Background()); err != nil {
		t.Fatalf("TelemetryStatus: %v", err)
	}

	for _, h := range hostile {
		// Errors are expected and irrelevant here: a rejected call records nothing, and a recorded
		// call is what this test inspects. Both outcomes are safe; neither may produce a forbidden
		// argv element.
		for _, f := range []TelemetryFilter{
			{Agent: h}, {Instance: h}, {Model: h}, {Step: h}, {Since: h}, {Until: h},
		} {
			_, _ = w.TelemetryReport(context.Background(), f)
		}
		_, _ = w.TelemetryUsage(context.Background(), h, "")
		_, _ = w.TelemetryUsage(context.Background(), "", h)
	}

	if fr.callCount() == 0 {
		t.Fatal("no calls recorded — the test would pass vacuously")
	}
	for i, c := range fr.calls {
		if c.Verb != "telemetry" {
			t.Errorf("call %d: verb = %q, want telemetry", i, c.Verb)
		}
		if len(c.Args) == 0 {
			t.Errorf("call %d: empty argv", i)
			continue
		}

		// The property that actually matters. `af telemetry` takes its verb as a POSITIONAL
		// (Args: cobra.MaximumNArgs(1)) and everything else as flags, so a gate verb can only be
		// reached by occupying the positional slot. argv[0] is that slot, and it is a literal in
		// every wrapper method.
		//
		// Note this is deliberately NOT "the string `on` appears nowhere in argv": `--agent on`
		// is a harmless, well-formed filter whose value happens to spell a verb, and rejecting it
		// would be theatre. The argv-array exec (no shell, no re-splitting) is what guarantees a
		// flag VALUE can never be re-read as a positional.
		switch c.Args[0] {
		case "status", "report", "usage":
		default:
			t.Errorf("call %d: subcommand = %q, want one of status|report|usage (full=%v)", i, c.Args[0], c.Args)
		}

		// Beyond the subcommand, every element is either a known read-only flag, the value bound
		// to the one before it, or one `--flag=value` element of a #780 filter. A BARE positional
		// here is the vulnerability: it is the only shape cobra could read as a second verb.
		for j := 1; j < len(c.Args); j++ {
			a := c.Args[j]
			switch {
			case a == "--json":
			case a == "--agent", a == "--instance":
				if j+1 >= len(c.Args) {
					t.Errorf("call %d: flag %q has no value (full=%v)", i, a, c.Args)
					continue
				}
				j++ // consume the value; it is data, not a verb
			case strings.HasPrefix(a, "--model="), strings.HasPrefix(a, "--step="),
				strings.HasPrefix(a, "--since="), strings.HasPrefix(a, "--until="):
			default:
				t.Errorf("call %d argv[%d] = %q is a bare positional — only the subcommand may be one (full=%v)", i, j, a, c.Args)
			}
		}

		for j, a := range c.Args {
			if forbidden[a] && j == 0 {
				t.Errorf("call %d: subcommand = %q — a gate verb is constructible from web code", i, a)
			}
			if a == "--export" || a == "-e" || a == "--requests" {
				t.Errorf("call %d argv[%d] = %q — a CLI-only flag is constructible from web code (full=%v)", i, j, a, c.Args)
			}
		}
	}
}

// TestWrapper_TelemetryFilterValidation pins that filters are validated BEFORE exec, that an empty
// filter is a legal "no filter" rather than a rejection, and that no rejection message echoes the
// value it rejected.
func TestWrapper_TelemetryFilterValidation(t *testing.T) {
	t.Run("empty filters are legal and reach the runner unfiltered", func(t *testing.T) {
		fr := newFakeRunner()
		w := NewWrapper(fr, "")
		if _, err := w.TelemetryReport(context.Background(), TelemetryFilter{}); err != nil {
			t.Fatalf("empty filters must not be an error, got %v", err)
		}
		if got := fr.lastArgs(); len(got) != 2 {
			t.Fatalf("argv = %v, want exactly [report --json]", got)
		}
	})

	t.Run("invalid filters are refused before exec", func(t *testing.T) {
		bad := []TelemetryFilter{
			{Agent: "has space"},
			{Agent: "-leading-dash"},
			{Agent: "a;rm -rf /"},
			{Instance: "has space"},
			{Instance: "1leading-digit"},
			{Instance: "a'quote"},
			{Model: "has space"},
			{Model: "-leading-dash"},
			{Model: "claude\"quote"},
			{Step: "no-slash-and-not-a-run-line"},
			{Step: "a/b/c"},
			{Step: "1digit/step"},
			{Since: "not-an-instant"},
			{Since: "2026-11-20"},
			{Until: "2026-11-21T00:00:00z"},
			{Until: "2026-11-21T00:00:00.000000000000000000000000Z"},
		}
		for _, b := range bad {
			fr := newFakeRunner()
			w := NewWrapper(fr, "")
			_, err := w.TelemetryReport(context.Background(), b)
			if err == nil {
				t.Errorf("TelemetryReport(%+v) = nil, want error", b)
				continue
			}
			if fr.callCount() != 0 {
				t.Errorf("TelemetryReport(%+v): reached the runner despite invalid input", b)
			}
			for _, needle := range []string{b.Agent, b.Instance, b.Model, b.Step, b.Since, b.Until} {
				if needle != "" && strings.Contains(err.Error(), needle) {
					t.Errorf("error echoes the rejected value %q: %q", needle, err.Error())
				}
			}
		}
	})
}

// ---- #822 Phase 3: the decision verbs ----

func TestDecisionListJSON_Argv(t *testing.T) {
	const payload = `{"state":"ok","v":1,"generated_at":"2026-12-14T00:00:00Z","items":[]}`
	fr := newFakeRunner()
	fr.resp["decision"] = Result{Stdout: payload}
	w := NewWrapper(fr, "")

	out, err := w.DecisionListJSON(context.Background())
	if err != nil {
		t.Fatalf("DecisionListJSON: %v", err)
	}
	if fr.callCount() != 1 {
		t.Fatalf("runner calls = %d, want 1", fr.callCount())
	}
	c := fr.lastCall()
	if c.Verb != "decision" || !slices.Equal(c.Args, []string{"list", "--json"}) {
		t.Fatalf("argv = %s %v, want decision [list --json]", c.Verb, c.Args)
	}
	if c.Stdin != nil {
		t.Fatalf("a read must not pipe stdin, got %q", c.Stdin)
	}
	if out != payload {
		t.Fatalf("stdout = %q, want it unchanged: %q", out, payload)
	}

	fr.err["decision"] = errFakeReject
	if _, err := w.DecisionListJSON(context.Background()); !errors.Is(err, errFakeReject) {
		t.Fatalf("DecisionListJSON err = %v, want the runner's error unchanged", err)
	}
}

const decisionHostileText = "it's \"q\" $(rm -rf /) `id` ; | &\nline two"

// mustNotEcho is a rejected value the refusal must not repeat back to the browser (D9).
type decisionRefusal struct {
	name, id, a, b string
	wantErr        string
	mustNotEcho    string
}

func decisionIDRefusals(a string) []decisionRefusal {
	var out []decisionRefusal
	for _, r := range []struct{ name, id string }{
		{"empty id", ""},
		{"digit-leading id", "1abc"},
		{"dash-leading id", "-abc"},
		{"flag-shaped id", "--json"},
		{"65-byte id", "a" + strings.Repeat("b", 64)},
		{"id with a space", "mem 6"},
	} {
		out = append(out, decisionRefusal{name: r.name, id: r.id, a: a, wantErr: "decision id is not valid", mustNotEcho: r.id})
	}
	return out
}

func assertDecisionRefused(t *testing.T, fr *fakeRunner, r decisionRefusal, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("err = nil, want a refusal containing %q", r.wantErr)
	}
	if !strings.Contains(err.Error(), r.wantErr) {
		t.Errorf("err = %q, want it to contain %q", err, r.wantErr)
	}
	if r.mustNotEcho != "" && strings.Contains(err.Error(), r.mustNotEcho) {
		t.Errorf("err = %q echoes the rejected value %q", err, r.mustNotEcho)
	}
	if fr.callCount() != 0 {
		t.Errorf("reached the runner %d time(s); an invalid value must never reach af", fr.callCount())
	}
}

func TestDecisionAnswer_ArgvPresenceRules(t *testing.T) {
	for _, tc := range []struct {
		name, choice, note string
		want               []string
	}{
		{"choice only", "a", "", []string{"answer", "mem-6", "--choice=a", "--via=web", "--json"}},
		{"note only", "", "n", []string{"answer", "mem-6", "--note=n", "--via=web", "--json"}},
		{"choice and note", "a", "n", []string{"answer", "mem-6", "--choice=a", "--note=n", "--via=web", "--json"}},
		{"hostile note is one element", "", decisionHostileText, []string{"answer", "mem-6", "--note=" + decisionHostileText, "--via=web", "--json"}},
		{"flag-shaped note cannot override via", "approve", "--via=agent", []string{"answer", "mem-6", "--choice=approve", "--note=--via=agent", "--via=web", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := newFakeRunner()
			if _, err := NewWrapper(fr, "").DecisionAnswer(context.Background(), "mem-6", tc.choice, tc.note); err != nil {
				t.Fatalf("DecisionAnswer: %v", err)
			}
			if fr.callCount() != 1 {
				t.Fatalf("runner calls = %d, want 1", fr.callCount())
			}
			c := fr.lastCall()
			if c.Verb != "decision" || !slices.Equal(c.Args, tc.want) {
				t.Fatalf("argv = %s %q, want decision %q", c.Verb, c.Args, tc.want)
			}
		})
	}

	refusals := append(decisionIDRefusals("approve"),
		decisionRefusal{name: "neither choice nor note", id: "mem-6", wantErr: "answer needs a choice or a note"},
		decisionRefusal{name: "choice with a space", id: "mem-6", a: "bad key", wantErr: "choice must match", mustNotEcho: "bad key"},
		decisionRefusal{name: "33-char choice", id: "mem-6", a: strings.Repeat("k", 33), wantErr: "choice must match", mustNotEcho: strings.Repeat("k", 33)},
		decisionRefusal{name: "flag-shaped choice", id: "mem-6", a: "--note=x", wantErr: "choice must match", mustNotEcho: "--note=x"},
		decisionRefusal{name: "note with a carriage return", id: "mem-6", b: "a\rb", wantErr: "note"},
		decisionRefusal{name: "note with NUL", id: "mem-6", b: "a\x00b", wantErr: "note"},
		decisionRefusal{name: "note over the limit", id: "mem-6", b: strings.Repeat("x", 10001), wantErr: "note"},
		decisionRefusal{name: "valid choice, bad note", id: "mem-6", a: "approve", b: "bell\x07", wantErr: "note"},
	)
	for _, r := range refusals {
		t.Run(r.name, func(t *testing.T) {
			fr := newFakeRunner()
			_, err := NewWrapper(fr, "").DecisionAnswer(context.Background(), r.id, r.a, r.b)
			assertDecisionRefused(t, fr, r, err)
		})
	}
}

func TestDecisionRephrase_ArgvPresenceRules(t *testing.T) {
	for _, tc := range []struct {
		name, asked, guidance string
		want                  []string
	}{
		{"asked only", "q", "", []string{"rephrase", "mem-6", "--asked=q", "--via=web", "--json"}},
		{"asked and guidance", "q", "g", []string{"rephrase", "mem-6", "--asked=q", "--guidance=g", "--via=web", "--json"}},
		{"hostile asked is one element", decisionHostileText, "", []string{"rephrase", "mem-6", "--asked=" + decisionHostileText, "--via=web", "--json"}},
		{"hostile guidance is one element", "q", decisionHostileText, []string{"rephrase", "mem-6", "--asked=q", "--guidance=" + decisionHostileText, "--via=web", "--json"}},
		{"flag-shaped asked cannot override via", "--via=agent", "--json", []string{"rephrase", "mem-6", "--asked=--via=agent", "--guidance=--json", "--via=web", "--json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fr := newFakeRunner()
			if _, err := NewWrapper(fr, "").DecisionRephrase(context.Background(), "mem-6", tc.asked, tc.guidance); err != nil {
				t.Fatalf("DecisionRephrase: %v", err)
			}
			if fr.callCount() != 1 {
				t.Fatalf("runner calls = %d, want 1", fr.callCount())
			}
			c := fr.lastCall()
			if c.Verb != "decision" || !slices.Equal(c.Args, tc.want) {
				t.Fatalf("argv = %s %q, want decision %q", c.Verb, c.Args, tc.want)
			}
		})
	}

	refusals := append(decisionIDRefusals("q"),
		decisionRefusal{name: "guidance without asked", id: "mem-6", b: "g", wantErr: "asked must not be empty"},
		decisionRefusal{name: "neither asked nor guidance", id: "mem-6", wantErr: "asked must not be empty"},
		decisionRefusal{name: "asked with a carriage return", id: "mem-6", a: "a\rb", wantErr: "asked"},
		decisionRefusal{name: "asked over the limit", id: "mem-6", a: strings.Repeat("x", 10001), wantErr: "asked"},
		decisionRefusal{name: "guidance with NUL", id: "mem-6", a: "q", b: "a\x00b", wantErr: "guidance"},
		decisionRefusal{name: "guidance over the limit", id: "mem-6", a: "q", b: strings.Repeat("x", 10001), wantErr: "guidance"},
	)
	for _, r := range refusals {
		t.Run(r.name, func(t *testing.T) {
			fr := newFakeRunner()
			_, err := NewWrapper(fr, "").DecisionRephrase(context.Background(), r.id, r.a, r.b)
			assertDecisionRefused(t, fr, r, err)
		})
	}
}

// TestSling_SerializedPerAgent proves per-key locking with a second wrapper, which a single global
// lock would also pass; the other id here runs on the SAME wrapper.
func TestDecisionAnswer_DoubleSubmitBusy(t *testing.T) {
	fr := newFakeRunner()
	fr.entered = make(chan string, 2)
	fr.block = make(chan struct{})
	release := sync.OnceFunc(func() { close(fr.block) })
	t.Cleanup(release)
	w := NewWrapper(fr, "")
	ctx := context.Background()

	var wg sync.WaitGroup
	var firstErr, otherErr error
	wg.Add(1)
	go func() { defer wg.Done(); _, firstErr = w.DecisionAnswer(ctx, "mem-6", "approve", "") }()
	waitEntered(t, fr.entered, "the first answer for mem-6")

	if _, err := w.DecisionAnswer(ctx, "mem-6", "approve", ""); !errors.Is(err, ErrAgentBusy) {
		t.Errorf("second DecisionAnswer(mem-6) err = %v, want ErrAgentBusy", err)
	}
	if _, err := w.DecisionRephrase(ctx, "mem-6", "q", ""); !errors.Is(err, ErrAgentBusy) {
		t.Errorf("DecisionRephrase(mem-6) during an answer err = %v, want ErrAgentBusy", err)
	}

	wg.Add(1)
	go func() { defer wg.Done(); _, otherErr = w.DecisionAnswer(ctx, "mem-7", "approve", "") }()
	waitEntered(t, fr.entered, "the answer for mem-7")
	release()
	wg.Wait()

	if firstErr != nil || otherErr != nil {
		t.Fatalf("mem-6 err = %v, mem-7 err = %v, want both to run", firstErr, otherErr)
	}
	if fr.callCount() != 2 {
		t.Fatalf("runner calls = %d, want 2 (mem-6 once and mem-7); a busy call must not reach af", fr.callCount())
	}
}
