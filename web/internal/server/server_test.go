package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/stempeck/agentfactory-web/internal/config"
	"github.com/stempeck/agentfactory-web/internal/dispatch"
	"github.com/stempeck/agentfactory-web/internal/exec"
	"github.com/stempeck/agentfactory-web/internal/formschema"
	"github.com/stempeck/agentfactory-web/internal/formulas"
	"github.com/stempeck/agentfactory-web/internal/genjob"
	"github.com/stempeck/agentfactory-web/internal/proto"
	"github.com/stempeck/agentfactory-web/internal/readmodel"
)

// fakeMutator records mutating calls; never execs.
type fakeMutator struct {
	mu    sync.Mutex
	calls []string
	err   error
}

func (f *fakeMutator) record(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}
func (f *fakeMutator) count() int { f.mu.Lock(); defer f.mu.Unlock(); return len(f.calls) }

func (f *fakeMutator) Up(ctx context.Context) (exec.Result, error) {
	f.record("up")
	return exec.Result{}, f.err
}
func (f *fakeMutator) DownFactory(ctx context.Context, reset bool) (exec.Result, error) {
	f.record("downFactory")
	return exec.Result{}, f.err
}
func (f *fakeMutator) DownAgent(ctx context.Context, name string, reset bool) (exec.Result, error) {
	f.record("downAgent:" + name)
	return exec.Result{}, f.err
}
func (f *fakeMutator) UpAgent(ctx context.Context, name string) (exec.Result, error) {
	f.record("upAgent:" + name)
	return exec.Result{}, f.err
}
func (f *fakeMutator) Sling(ctx context.Context, name, task string, vars map[string]string) (exec.Result, error) {
	f.record("sling:" + name)
	return exec.Result{}, f.err
}

// fakeAssembler returns canned views.
type fakeAssembler struct {
	views []readmodel.AgentView
	err   error
}

func (f fakeAssembler) Assemble(ctx context.Context) ([]readmodel.AgentView, error) {
	return f.views, f.err
}

var _ Mutator = (*fakeMutator)(nil)
var _ Assembler = fakeAssembler{}

// fakeRunner implements exec.Runner so a test can drive the REAL exec.Wrapper hermetically.
// It records the full argv of every call and can return a canned Result per verb (e.g. the
// `af formula show --json` payload the form/sling key-validation path needs).
type fakeRunner struct {
	mu    sync.Mutex
	verbs []string
	args  [][]string
	resp  map[string]exec.Result // canned stdout keyed by VERB; default {Stdout:"[]"} when absent
	// respByName is an optional per-formula-NAME table for the `formula` verb (argv =
	// ["show", <name>, "--json"], so the name is args[1]). When set it takes precedence over
	// resp["formula"], letting a two-agent test return DISTINCT schemas per resolved formula
	// (resp alone is keyed by VERB, so it cannot — Gap 4). nil ⇒ unchanged verb-keyed behaviour.
	respByName map[string]exec.Result
}

func (f *fakeRunner) Run(ctx context.Context, verb string, args ...string) (exec.Result, error) {
	return f.RunStdin(ctx, nil, verb, args...)
}

func (f *fakeRunner) RunStdin(ctx context.Context, stdin []byte, verb string, args ...string) (exec.Result, error) {
	f.mu.Lock()
	f.verbs = append(f.verbs, verb)
	f.args = append(f.args, append([]string(nil), args...))
	if verb == "formula" && f.respByName != nil && len(args) >= 2 {
		if r, ok := f.respByName[args[1]]; ok { // per-formula payload keyed by the resolved NAME
			f.mu.Unlock()
			return r, nil
		}
	}
	r, ok := f.resp[verb]
	f.mu.Unlock()
	if !ok {
		return exec.Result{Stdout: "[]"}, nil
	}
	return r, nil
}

// RunStream satisfies the extended Runner seam. This phase adds no server routes that stream; a minimal
// recorder (mirroring RunStdin's verb/argv capture) is enough to keep the fake compiling.
func (f *fakeRunner) RunStream(ctx context.Context, onChunk func([]byte), verb string, args ...string) (exec.Result, error) {
	f.mu.Lock()
	f.verbs = append(f.verbs, verb)
	f.args = append(f.args, append([]string(nil), args...))
	r, ok := f.resp[verb]
	f.mu.Unlock()
	if !ok {
		return exec.Result{Stdout: "[]"}, nil
	}
	return r, nil
}

// argsFor returns the argv recorded for the first call to the given verb.
func (f *fakeRunner) argsFor(verb string) ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, v := range f.verbs {
		if v == verb {
			return f.args[i], true
		}
	}
	return nil, false
}

// formulaNames returns, in call order, the resolved formula NAME (args[1]) of every
// `af formula show <name> --json` call. argsFor returns only the FIRST `formula` call, so the
// two-agent AC-1 test reads each per-agent resolution here. A wrong name reaching the form (e.g.
// the read-model's running formula, were the Phase-1 fix reverted) shows up as the wrong args[1].
func (f *fakeRunner) formulaNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for i, v := range f.verbs {
		if v == "formula" && len(f.args[i]) >= 2 {
			names = append(names, f.args[i][1])
		}
	}
	return names
}

var _ exec.Runner = (*fakeRunner)(nil)

// minimalworker: one required input `task`, one hidden deferred var `orchestrator`. The
// user-providable field set is exactly {task}.
const minimalworkerFormulaJSON = `{"name":"minimalworker","description":"d","type":"workflow","inputs":[{"name":"task","description":"the task","type":"string","required":true,"required_unless":null,"default":"","source":""}],"vars":[{"name":"orchestrator","description":"o","type":"","required":false,"required_unless":null,"default":"","source":"deferred"}]}`

// multi: two user-providable fields — required input `task` + cli var `k`.
const multiFormulaJSON = `{"name":"multi","description":"d","type":"workflow","inputs":[{"name":"task","description":"the task","type":"string","required":true,"required_unless":null,"default":"","source":""}],"vars":[{"name":"k","description":"k","type":"","required":false,"required_unless":null,"default":"","source":"cli"}]}`

func loopbackPOST(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Origin", "http://127.0.0.1:0")
	return r
}

// loopbackPUT is the PUT analogue of loopbackPOST: PUT is state-changing, so it must carry a
// loopback Origin to pass the CSRF gate.
func loopbackPUT(path, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	r.Header.Set("Origin", "http://127.0.0.1:0")
	return r
}

// fakeSettings is a hermetic SettingsService double: it returns a canned curated read and records
// the (file, payload) of every write without ever touching disk or spawning af.
type fakeSettings struct {
	view      config.Settings
	readErr   error
	writeErr  error
	writeRes  exec.Result // lets a test simulate af's exit code (non-zero ⇒ validation rejection)
	lastFile  string
	lastBytes []byte
	lastHash  string // the X-AF-If-Content-Hash the handler forwarded ("" when the client sent none)
	writes    int    // #620 Phase 2: a rejected request must reach the service ZERO times
}

func (f *fakeSettings) Read(ctx context.Context) (config.Settings, error) {
	return f.view, f.readErr
}
func (f *fakeSettings) Write(ctx context.Context, file string, payload []byte, ifContentHash string) (exec.Result, error) {
	f.writes++
	f.lastFile = file
	f.lastBytes = append([]byte(nil), payload...)
	f.lastHash = ifContentHash
	return f.writeRes, f.writeErr
}

var _ SettingsService = (*fakeSettings)(nil)

// AC5 — Server binds loopback on an ephemeral port.
func TestServer_BindsLoopback(t *testing.T) {
	s := New(&fakeMutator{}, fakeAssembler{}, nil)
	ln, err := s.Listen("")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("addr is not TCP: %v", ln.Addr())
	}
	if !addr.IP.IsLoopback() {
		t.Fatalf("bind IP %s is not loopback", addr.IP)
	}
	if addr.IP.String() == "0.0.0.0" {
		t.Fatalf("must never bind 0.0.0.0")
	}
	if addr.Port == 0 {
		t.Fatalf("ephemeral port was not assigned")
	}
}

// AC2 — Auth required when not loopback; loopback Origin still enforced on POST.
func TestAuthRequiredWhenNotLoopback(t *testing.T) {
	const tok = "0123456789abcdef0123456789abcdef"

	// --- non-loopback bind: token mandatory ---
	exposed := New(&fakeMutator{}, fakeAssembler{}, nil, WithBind("0.0.0.0:8080"), WithToken(tok))

	// no token → 401
	rec := httptest.NewRecorder()
	exposed.Handler().ServeHTTP(rec, loopbackPOST("/api/factory/up", ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-loopback, no token: code = %d, want 401", rec.Code)
	}

	// wrong token of equal length → 401 (exercises constant-time compare, not mere presence)
	rec = httptest.NewRecorder()
	req := loopbackPOST("/api/factory/up", "")
	req.Header.Set("Authorization", "Bearer "+strings.Repeat("f", len(tok)))
	exposed.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("non-loopback, wrong token: code = %d, want 401", rec.Code)
	}

	// valid token → not 401 (the verb path runs)
	rec = httptest.NewRecorder()
	req = loopbackPOST("/api/factory/up", "")
	req.Header.Set("Authorization", "Bearer "+tok)
	exposed.Handler().ServeHTTP(rec, req)
	if rec.Code == http.StatusUnauthorized {
		t.Fatalf("non-loopback, valid token should be accepted, got 401")
	}

	// --- loopback bind: token optional, but Origin still enforced on POST ---
	local := New(&fakeMutator{}, fakeAssembler{}, nil, WithBind("127.0.0.1:0"))

	// bad Origin → 403 even though token is optional
	rec = httptest.NewRecorder()
	bad := httptest.NewRequest(http.MethodPost, "/api/factory/up", nil)
	bad.Header.Set("Origin", "http://evil.example.com")
	local.Handler().ServeHTTP(rec, bad)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("loopback, bad Origin: code = %d, want 403", rec.Code)
	}

	// good loopback Origin, no token → allowed
	rec = httptest.NewRecorder()
	local.Handler().ServeHTTP(rec, loopbackPOST("/api/factory/up", ""))
	if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
		t.Fatalf("loopback, good Origin, no token should be allowed, got %d", rec.Code)
	}
}

// CSRF Origin allowlist as a standalone control.
func TestPostRejectsBadOrigin(t *testing.T) {
	fm := &fakeMutator{}
	s := New(fm, fakeAssembler{}, nil)
	for _, path := range []string{"/api/factory/up", "/api/agents/alpha/up"} {
		for _, origin := range []string{"http://evil.example.com", "https://attacker.test", "http://10.0.0.5"} {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, path, nil)
			req.Header.Set("Origin", origin)
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("POST %s, Origin %q: code = %d, want 403", path, origin, rec.Code)
			}
		}
	}
	if fm.count() != 0 {
		t.Errorf("a foreign Origin reached the mutator: %v", fm.calls)
	}
}

// Destructive ops require confirm:true server-side — the mutator is NEVER invoked otherwise.
func TestDownReset_RequiresConfirm(t *testing.T) {
	// agent reset without confirm
	fm := &fakeMutator{}
	s := New(fm, fakeAssembler{}, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/alpha/down", `{"reset":true,"confirm":false}`))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("agent reset w/o confirm: code = %d, want 422", rec.Code)
	}
	if fm.count() != 0 {
		t.Fatalf("reset w/o confirm must not invoke the mutator (got %d calls)", fm.count())
	}

	// factory reset without confirm
	fm2 := &fakeMutator{}
	s2 := New(fm2, fakeAssembler{}, nil)
	rec = httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec, loopbackPOST("/api/factory/down", `{"reset":true,"confirm":false}`))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("factory reset w/o confirm: code = %d, want 422", rec.Code)
	}
	if fm2.count() != 0 {
		t.Fatalf("factory reset w/o confirm must not invoke the mutator (got %d calls)", fm2.count())
	}

	// agent reset WITH confirm → proceeds
	fm3 := &fakeMutator{}
	s3 := New(fm3, fakeAssembler{}, nil)
	rec = httptest.NewRecorder()
	s3.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/alpha/down", `{"reset":true,"confirm":true}`))
	if fm3.count() != 1 {
		t.Fatalf("reset WITH confirm should invoke the mutator once (got %d)", fm3.count())
	}
}

// Uniform {ok,message,data} envelope on success and error.
func TestEnvelope_UniformShape(t *testing.T) {
	// success read
	s := New(&fakeMutator{}, fakeAssembler{views: []readmodel.AgentView{{Name: "x", Status: "idle"}}}, nil)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents", nil))
	var env map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("agents response not JSON: %v", err)
	}
	if ok, present := env["ok"]; !present || ok != true {
		t.Fatalf("success envelope ok = %v (present=%v), want true", ok, present)
	}

	// error read
	s2 := New(&fakeMutator{}, fakeAssembler{err: context.DeadlineExceeded}, nil)
	rec = httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("error response not JSON: %v", err)
	}
	if env["ok"] != false {
		t.Fatalf("error envelope ok = %v, want false", env["ok"])
	}
	if _, present := env["message"]; !present {
		t.Fatalf("error envelope must carry a message")
	}
}

// Handlers run against the REAL exec.Wrapper backed by a fake Runner — proving the handler uses
// the injectable seam (never exec.Command directly) and the suite stays hermetic.
func TestServer_HandlerUsesFakeRunner(t *testing.T) {
	fr := &fakeRunner{}
	wrapper := exec.NewWrapper(fr, "")
	rm := readmodel.New(wrapper, stubLiveness{})
	s := New(wrapper, rm, nil)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/factory/up", ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("up: code = %d, want 200", rec.Code)
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if len(fr.verbs) != 1 || fr.verbs[0] != "up" {
		t.Fatalf("expected the handler to reach the Runner with verb 'up', got %v", fr.verbs)
	}
}

type stubLiveness struct{}

func (stubLiveness) Sessions(ctx context.Context) ([]string, error) { return nil, nil }

// writeAgentsJSON writes agentsJSON to <root>/.agentfactory/agents.json, creating the
// .agentfactory dir first (os.WriteFile does not create parents). The config package's mustWrite
// is not importable from package server, so the server test package has its own local helper.
func writeAgentsJSON(t *testing.T, root, agentsJSON string) {
	t.Helper()
	dir := filepath.Join(root, ".agentfactory") // matches config.dotDir
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agents.json"), []byte(agentsJSON), 0o644); err != nil {
		t.Fatal(err)
	}
}

// slingServer builds a server whose sling/form path resolves each agent's DECLARED formula from a
// temp <root>/.agentfactory/agents.json through the real FormulaResolver seam (config.Service),
// and runs `af formula show`/`af sling` against the REAL exec.Wrapper backed by a fakeRunner — so
// the assertion proves the FINAL argv. agentsJSON maps each agent name to its formula; formulaJSON
// is the verb-keyed `af formula show --json` payload (override per-name via fr.respByName when a
// test needs two agents to return distinct schemas). views seed the read-model ONLY for tests that
// inject a bogus runtime state (AC-2/AC-3) — the form path no longer reads AgentView.Formula (#455).
func slingServer(t *testing.T, agentsJSON, formulaJSON string, views ...readmodel.AgentView) (*Server, *fakeRunner) {
	t.Helper()
	root := t.TempDir()
	writeAgentsJSON(t, root, agentsJSON)
	fr := &fakeRunner{resp: map[string]exec.Result{"formula": {Stdout: formulaJSON}}}
	w := exec.NewWrapper(fr, "")
	cfg := config.New(root, w) // *config.Service implements server.FormulaResolver via AgentFormula
	s := New(w, fakeAssembler{views: views}, nil,
		WithFormReader(formschema.New(w)),
		WithFormulaResolver(cfg))
	return s, fr
}

// serveForm GETs /api/agents/<name>/form, asserts 200, and returns the response body. The form
// route is a GET, so no loopback Origin is required.
func serveForm(t *testing.T, s *Server, name string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents/"+name+"/form", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("form %s: code = %d, want 200; body=%s", name, rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// AC-2/AC-4 — a form submit threads the operator's task to the af-sling POSITIONAL argument (after
// a `--` terminator), never as a --var. minimalworker's only user-providable field IS the task, so
// the emitted argv carries no --var at all: `af sling --agent alpha --reset -- "do the thing"`.
func TestSling_ArgvPerVar(t *testing.T) {
	s, fr := slingServer(t, `{"agents":{"alpha":{"formula":"minimalworker"}}}`, minimalworkerFormulaJSON)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/alpha/sling", `{"task":"do the thing","vars":{}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("sling: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	args, ok := fr.argsFor("sling")
	if !ok {
		t.Fatalf("expected the handler to reach the Runner with verb 'sling', got verbs=%v", fr.verbs)
	}
	want := []string{"--agent", "alpha", "--reset", "--", "do the thing"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("sling argv = %v, want %v", args, want)
	}
	// the task is the positional after `--`, NOT a --var.
	if containsArg(args, "--var") {
		t.Errorf("the task must not be emitted as a --var: %v", args)
	}
	if !containsArg(args, "--reset") {
		t.Errorf("argv missing --reset: %v", args)
	}
	if args[len(args)-2] != "--" || args[len(args)-1] != "do the thing" {
		t.Errorf("task must be the single positional after `--`, got tail %v", args[len(args)-2:])
	}
}

// Multiple submitted fields: each non-task var gets its own --var (sorted, never comma-joined), and
// the task is still the positional after `--`: `af sling --agent alpha --reset --var k=v -- "do it"`.
func TestSling_MultipleVarsSortedNotJoined(t *testing.T) {
	s, fr := slingServer(t, `{"agents":{"alpha":{"formula":"multi"}}}`, multiFormulaJSON)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/alpha/sling", `{"task":"do it","vars":{"k":"v"}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("sling: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	args, _ := fr.argsFor("sling")
	want := []string{"--agent", "alpha", "--reset", "--var", "k=v", "--", "do it"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("sling argv = %v, want %v (sorted vars, task positional after --)", args, want)
	}
	// the only --var value must not be comma-joined (the StringSliceVar footgun guard).
	for i, a := range args {
		if a == "--var" && i+1 < len(args) && strings.Contains(args[i+1], ",") {
			t.Errorf("comma-joined --var value %q — the StringSliceVar footgun", args[i+1])
		}
	}
}

// INV-2 — the sling handler rejects any VARS key that is not a user-providable field of the agent's
// formula (here an auto-sourced `orchestrator`): 400, and Sling is NEVER invoked. The task is the
// positional and is excluded from this key check.
func TestSling_RejectsUnknownKey(t *testing.T) {
	s, fr := slingServer(t, `{"agents":{"alpha":{"formula":"minimalworker"}}}`, minimalworkerFormulaJSON)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/alpha/sling", `{"task":"do it","vars":{"orchestrator":"impersonated"}}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown vars key: code = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := fr.argsFor("sling"); ok {
		t.Fatalf("INV-2 violated: Sling ran with an unknown (auto-sourced) vars key")
	}
}

// AC-4 — the task is the POSITIONAL, not a key-checked field. A task whose text equals an
// auto-sourced (hidden) field name — which as a VARS key would be rejected 400 by INV-2 — must
// still thread through untouched as the positional after `--`. This proves the task is excluded
// from the schema.FieldNames() key check.
func TestSling_TaskNotKeyChecked(t *testing.T) {
	s, fr := slingServer(t, `{"agents":{"alpha":{"formula":"minimalworker"}}}`, minimalworkerFormulaJSON)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/alpha/sling", `{"task":"orchestrator","vars":{}}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("task must not be key-checked: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	args, ok := fr.argsFor("sling")
	if !ok {
		t.Fatalf("Sling should have run (task is not key-checked)")
	}
	if args[len(args)-2] != "--" || args[len(args)-1] != "orchestrator" {
		t.Fatalf("task must thread to the positional after `--`, got %v", args)
	}
}

// The form handler resolves the agent's formula and returns the user-providable schema; the
// deferred var never leaks into the form.
func TestForm_HandlerReturnsSchema(t *testing.T) {
	s, _ := slingServer(t, `{"agents":{"alpha":{"formula":"minimalworker"}}}`, minimalworkerFormulaJSON)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/agents/alpha/form", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("form: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Name    string `json:"name"`
			Primary string `json:"primary"`
			Fields  []struct {
				Name     string `json:"name"`
				Required bool   `json:"required"`
			} `json:"fields"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("form response not JSON: %v", err)
	}
	if !env.OK {
		t.Fatalf("form envelope ok=false")
	}
	// Schema.Primary is serialized in the form response (Phase 3 consumes it). minimalworker's only
	// required input is `task`, so the effective bind target is "task" (input-bridge mechanism).
	if env.Data.Primary != "task" {
		t.Errorf("form response primary = %q, want \"task\" (Schema.Primary must serialize)", env.Data.Primary)
	}
	var hasTask, leakedOrch bool
	for _, f := range env.Data.Fields {
		switch f.Name {
		case "task":
			hasTask = true
			if !f.Required {
				t.Errorf("'task' should be Required in the form schema")
			}
		case "orchestrator":
			leakedOrch = true
		}
	}
	if !hasTask {
		t.Errorf("form schema missing 'task'")
	}
	if leakedOrch {
		t.Errorf("INV-2: form schema leaked 'orchestrator' (source=deferred)")
	}
}

// A sling to an unknown agent (absent from agents.json) is a 404, and Sling never runs.
func TestSling_UnknownAgent_NotFound(t *testing.T) {
	// agents.json OMITS ghost ⇒ Option-B resolver returns found=false ⇒ 404 (no read-model lookup).
	s, fr := slingServer(t, `{"agents":{}}`, minimalworkerFormulaJSON)

	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPOST("/api/agents/ghost/sling", `{"task":"x"}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown agent: code = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
	if _, ok := fr.argsFor("sling"); ok {
		t.Fatalf("Sling must not run for an unknown agent")
	}
}

// AC-5 / AC-1 — per-agent resolution. Two agents with DISTINCT declared formulas resolve to two
// distinct, source-discriminated schemas: GET /api/agents/alpha/form runs `af formula show
// minimalworker` and GET /api/agents/beta/form runs `af formula show multi`. The NAME on the argv
// (args[1]) is asserted — a response-only check would be vacuous since fakeRunner.resp is keyed by
// VERB (Gap 4). Source-discriminating seed: each agent's READ-MODEL (running) formula is the OTHER
// agent's declared formula, so reverting the Phase-1 fix (read-model resolution) would resolve the
// WRONG-but-PRESENT name — failing this test for the right reason (wrong source), not empty→422.
func TestForm_PerAgentFormulaResolution(t *testing.T) {
	const agentsJSON = `{"agents":{"alpha":{"formula":"minimalworker"},"beta":{"formula":"multi"}}}`
	s, fr := slingServer(t, agentsJSON, minimalworkerFormulaJSON,
		readmodel.AgentView{Name: "alpha", Formula: "multi", Running: true},        // running ≠ declared (minimalworker)
		readmodel.AgentView{Name: "beta", Formula: "minimalworker", Running: true}) // running ≠ declared (multi)
	// Distinct per-formula payloads so the two forms return DIFFERENT schemas (resp is verb-keyed
	// and cannot distinguish; respByName branches on the resolved NAME at args[1]).
	fr.respByName = map[string]exec.Result{
		"minimalworker": {Stdout: minimalworkerFormulaJSON},
		"multi":         {Stdout: multiFormulaJSON},
	}

	bodyAlpha := serveForm(t, s, "alpha")
	bodyBeta := serveForm(t, s, "beta")

	// NAME assertion: each agent's DECLARED formula reached the `af formula show` argv, in order.
	names := fr.formulaNames()
	want := []string{"minimalworker", "multi"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("resolved formula names = %v, want %v (per-agent DECLARED resolution, not the running formula)", names, want)
	}
	// The two schemas are source-discriminated: multi exposes the extra cli var `k`; minimalworker
	// does not. (Belt-and-suspenders over the byte inequality, in case both names ever collide.)
	if bodyAlpha == bodyBeta {
		t.Fatalf("alpha and beta forms must differ (distinct formulas); both =\n%s", bodyAlpha)
	}
	if !strings.Contains(bodyBeta, `"k"`) {
		t.Errorf("beta (multi) form should expose field k: %s", bodyBeta)
	}
	if strings.Contains(bodyAlpha, `"k"`) {
		t.Errorf("alpha (minimalworker) form must NOT expose field k: %s", bodyAlpha)
	}
}

// AC-5 / AC-2 (+ AC-4) — the form ignores the read-model's most-recent RUNNING formula. agents.json
// declares alpha→minimalworker; the read-model carries a BOGUS unrelated running value
// (test-dispatch). The form must resolve the DECLARED formula: `af formula show minimalworker`, never
// `af formula show test-dispatch`. This is the source-discriminating RED-check anchor — reverting the
// Phase-1 fix makes args[1] become "test-dispatch" and this test goes red for the right reason. The
// same test re-asserts AC-4 (INV-2): the deferred var `orchestrator` never leaks into the schema.
func TestForm_IgnoresRuntimeFormula(t *testing.T) {
	const agentsJSON = `{"agents":{"alpha":{"formula":"minimalworker"}}}`
	s, fr := slingServer(t, agentsJSON, minimalworkerFormulaJSON,
		readmodel.AgentView{Name: "alpha", Formula: "test-dispatch", Running: true}) // bogus most-recent value

	body := serveForm(t, s, "alpha")

	// NAME on the argv carries the DECLARED formula; the bogus runtime value never reaches it.
	args, ok := fr.argsFor("formula")
	if !ok {
		t.Fatalf("expected an `af formula show` call; verbs=%v", fr.verbs)
	}
	if len(args) < 2 || args[1] != "minimalworker" {
		t.Fatalf("resolved formula argv = %v, want args[1]==\"minimalworker\" (the bogus test-dispatch must be ignored)", args)
	}
	if containsArg(args, "test-dispatch") {
		t.Fatalf("INV: the bogus runtime formula test-dispatch reached the formula argv: %v", args)
	}

	// AC-4 (INV-2): the resolved schema exposes `task` and HIDES the deferred var `orchestrator`.
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Fields []struct {
				Name string `json:"name"`
			} `json:"fields"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("form response not JSON: %v", err)
	}
	if !env.OK {
		t.Fatalf("form envelope ok=false: %s", body)
	}
	var hasTask, leakedOrch bool
	for _, f := range env.Data.Fields {
		switch f.Name {
		case "task":
			hasTask = true
		case "orchestrator":
			leakedOrch = true
		}
	}
	if !hasTask {
		t.Errorf("resolved schema missing 'task': %s", body)
	}
	if leakedOrch {
		t.Errorf("AC-4/INV-2: deferred var 'orchestrator' leaked into the schema: %s", body)
	}
}

// AC-5 / AC-3 — runtime-state immunity. The SAME declared formula resolved under two DIFFERENT
// read-model runtime states yields a BYTE-IDENTICAL form body (the form is a pure function of the
// declared formula, never of the running one).
func TestForm_ByteIdenticalAcrossRuntimeStates(t *testing.T) {
	const agentsJSON = `{"agents":{"alpha":{"formula":"minimalworker"}}}`
	s1, _ := slingServer(t, agentsJSON, minimalworkerFormulaJSON,
		readmodel.AgentView{Name: "alpha", Formula: "test-dispatch", Running: true})
	s2, _ := slingServer(t, agentsJSON, minimalworkerFormulaJSON,
		readmodel.AgentView{Name: "alpha", Formula: "somethingelse", Running: false})

	if b1, b2 := serveForm(t, s1, "alpha"), serveForm(t, s2, "alpha"); b1 != b2 {
		t.Fatalf("form body must be byte-identical across runtime states:\n s1=%s\n s2=%s", b1, b2)
	}
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

// dispatchServer builds a server whose /api/dispatch route runs against the REAL dispatch.Reader
// backed by a fakeRunner returning the given `af dispatch status --json` payload — so the assertion
// proves the FINAL argv and that the view reflects the contract.
func dispatchServer(statusJSON string) (*Server, *fakeRunner) {
	fr := &fakeRunner{resp: map[string]exec.Result{"dispatch": {Stdout: statusJSON}}}
	w := exec.NewWrapper(fr, "")
	s := New(&fakeMutator{}, fakeAssembler{}, nil, WithDispatchReader(dispatch.New(w)))
	return s, fr
}

// AC-1 — GET /api/dispatch reflects `af dispatch status --json`: the table shows every entry and
// the dispatcher-running flag, and updates on a re-fetch.
func TestDispatchView_MatchesJSON(t *testing.T) {
	const payload1 = `{"dispatcher_running":true,"entries":[` +
		`{"issue":"o/r#407","agent":"soldesign-plan","agent_running":true,"item_url":"https://x/407","source":"issue","dispatched_at":"2026-06-20T00:00:00Z"},` +
		`{"issue":"o/r#392","agent":"rootcause","agent_running":false,"item_url":"https://x/392","source":"issue","dispatched_at":"2026-06-20T01:00:00Z"}` +
		`]}`
	s, fr := dispatchServer(payload1)

	type resp struct {
		OK   bool          `json:"ok"`
		Data dispatch.View `json:"data"`
	}
	get := func() resp {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dispatch", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/dispatch: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
		}
		var out resp
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("dispatch response not JSON: %v", err)
		}
		return out
	}

	out := get()
	if !out.OK || !out.Data.DispatcherRunning {
		t.Fatalf("expected ok + dispatcher_running true, got %+v", out)
	}
	if len(out.Data.Entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(out.Data.Entries))
	}
	e0 := out.Data.Entries[0]
	if e0.Issue != "o/r#407" || e0.Source != "issue" || e0.Agent != "soldesign-plan" || !e0.AgentRunning {
		t.Fatalf("entry[0] mismatch: %+v", e0)
	}
	if out.Data.Entries[1].AgentRunning {
		t.Fatalf("entry[1] agent_running should be false")
	}

	// The handler reached the seam with EXACTLY `af dispatch status --json`.
	args, ok := fr.argsFor("dispatch")
	if !ok {
		t.Fatalf("handler did not reach the Runner with verb 'dispatch'; verbs=%v", fr.verbs)
	}
	if want := []string{"status", "--json"}; !reflect.DeepEqual(args, want) {
		t.Fatalf("dispatch argv = %v, want %v", args, want)
	}

	// Updates on re-fetch: a different upstream payload yields a different view.
	fr.mu.Lock()
	fr.resp["dispatch"] = exec.Result{Stdout: `{"dispatcher_running":false,"entries":[]}`}
	fr.mu.Unlock()
	out2 := get()
	if out2.Data.DispatcherRunning {
		t.Fatalf("re-fetch should reflect dispatcher_running=false")
	}
	if len(out2.Data.Entries) != 0 {
		t.Fatalf("re-fetch entries = %d, want 0", len(out2.Data.Entries))
	}
}

// The dispatch read failing upstream (the {"state":"error"} envelope) surfaces as a 502 error envelope.
func TestDispatchView_ErrorEnvelope(t *testing.T) {
	s, _ := dispatchServer(`{"state":"error","error":"state file unreadable"}`)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/dispatch", nil))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("error envelope: code = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
}

// GET /api/settings returns the curated read; PUT /api/settings/{file} routes the RAW body to the
// settings service; factory.json is read-only (no write path).
func TestSettings_HandlerRoutes(t *testing.T) {
	// #620 Phase 2: the payload is the tier table plus opaque documents. The doc for dispatch carries
	// a key NO web-side type declares — that is the whole point of the raw tier, and asserting it
	// survives to the wire is what makes this a frame-lift test rather than a shape test.
	fs := &fakeSettings{view: config.Settings{
		Files: map[string]config.FileView{
			"dispatch": {
				Doc:           json.RawMessage(`{"repos":["o/r"],"trigger_label":"go","a_key_no_web_type_declares":42}`),
				Tier:          "raw",
				Writable:      true,
				Reason:        "editable — routed through `af config dispatch set`",
				EffectiveWhen: "next dispatcher cycle",
				Fingerprint:   "4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c",
			},
			"factory": {Doc: json.RawMessage(`{"type":"factory","name":"demo","version":1}`), Tier: "raw", Reason: "read-only"},
			"agents":  {Tier: "projected", Reason: "secret-free summary only"},
		},
		Agents:            []config.AgentSummary{{Name: "rootcause", Type: "specialist"}},
		Profiles:          []string{"loopback"},
		SchemaFingerprint: "ec6c06c4912bfc7fb482c2771295cd0433dc386f1313294967982b6d53d26281",
	}}
	s := New(&fakeMutator{}, fakeAssembler{}, nil, WithSettings(fs))

	// GET read
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/settings: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "auth_token") || strings.Contains(rec.Body.String(), "base_url") {
		t.Fatalf("settings response must never contain a secret field: %s", rec.Body.String())
	}
	for _, want := range []string{"schema_fingerprint", "ec6c06c4912bfc", "a_key_no_web_type_declares", `"tier":"raw"`, "effective_when"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("GET /api/settings body is missing %q — the handler is re-shaping the payload it was given:\n%s", want, rec.Body.String())
		}
	}

	// PUT dispatch — the RAW body is handed straight to Write (no in-UI typed decode), along with the
	// fingerprint the client echoed back.
	body := `{"repos":["o/r"],"trigger_label":"go","mappings":[{"labels":["bug"],"agent":"rootcause"}]}`
	const clientHash = "4d5e6f708192a3b4c5d6e7f8091a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c"
	rec = httptest.NewRecorder()
	req := loopbackPUT("/api/settings/dispatch", body)
	req.Header.Set(settingsIfContentHashHeader, clientHash)
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/dispatch: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fs.lastFile != "dispatch" {
		t.Fatalf("Write file = %q, want dispatch", fs.lastFile)
	}
	if string(fs.lastBytes) != body {
		t.Fatalf("Write payload = %q, want the raw body %q", fs.lastBytes, body)
	}
	if fs.lastHash != clientHash {
		t.Fatalf("Write if-content-hash = %q, want the %s header verbatim %q", fs.lastHash, settingsIfContentHashHeader, clientHash)
	}

	// No header ⇒ an unconditional write, not a fabricated precondition.
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPUT("/api/settings/dispatch", body))
	if rec.Code != http.StatusOK || fs.lastHash != "" {
		t.Fatalf("headerless PUT: code=%d hash=%q, want 200 and an empty precondition", rec.Code, fs.lastHash)
	}

	// af RAN and rejected the config (non-zero child exit) → 422 with the friendly message surfaced.
	fs.writeErr = errors.New(`dispatch mapping references unknown agent "ghost"`)
	fs.writeRes = exec.Result{ExitCode: 1}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPUT("/api/settings/dispatch", body))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("rejected write: code = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "unknown agent") {
		t.Fatalf("friendly validation message not surfaced: %s", rec.Body.String())
	}

	// af could not RUN at all (zero exit code, error set) → 502 (infrastructure failure, not validation).
	fs.writeErr = errors.New(`af config: exec: "af": executable file not found in $PATH`)
	fs.writeRes = exec.Result{}
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, loopbackPUT("/api/settings/dispatch", body))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("infra failure: code = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}

	// factory.json is read-only: ErrNotWritable → 400, and Write was not asked to persist it.
	fs.writeErr = nil
	fs2 := &fakeSettings{writeErr: config.ErrNotWritable}
	s2 := New(&fakeMutator{}, fakeAssembler{}, nil, WithSettings(fs2))
	rec = httptest.NewRecorder()
	s2.Handler().ServeHTTP(rec, loopbackPUT("/api/settings/factory", `{}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("PUT factory: code = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
}

// The new routes 500 cleanly when their dependency is not wired (nil-guard parity with /form).
func TestDispatchAndSettings_NilDeps500(t *testing.T) {
	s := New(&fakeMutator{}, fakeAssembler{}, nil) // no dispatch reader, no settings service
	for _, path := range []string{"/api/dispatch", "/api/settings"} {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("GET %s with nil dep: code = %d, want 500", path, rec.Code)
		}
	}
}

// ============================================================================
// #502 Phase 3 — Formula/Generate routes, 409/422/503 matrix.
// Tests here are named Formula*/Generate* so a -run "Formula|Generate" filter selects them.
// ============================================================================

// fakeFormulaStore is a hermetic FormulaStore double: canned List/Read returns, injectable store
// sentinels on Write, and it records the Write args so a test can assert the CAS threading.
type fakeFormulaStore struct {
	entries  []formulas.Entry
	readBody []byte
	listErr  error
	readErr  error
	writeErr error // inject formulas.ErrConflict/ErrExists/ErrInvalidName/ErrNotFound

	lastName string
	lastBody []byte
	lastBase string
	writes   int
}

func (f *fakeFormulaStore) List() ([]formulas.Entry, error) { return f.entries, f.listErr }

// Read models the REAL store's name-dependent rejection: formulas.Store.Read runs the same
// name rung as Write (resolve→validateName), so it returns ErrInvalidName for exactly the
// entries List flags ReadOnly. A fake that ignored `name` let TestFormulaList_OK assert
// read_only:true while production silently dropped the row.
func (f *fakeFormulaStore) Read(name string) ([]byte, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	for _, e := range f.entries {
		if e.Name == name && e.ReadOnly {
			return nil, fmt.Errorf("%w: %q", formulas.ErrInvalidName, name)
		}
	}
	return f.readBody, nil
}
func (f *fakeFormulaStore) Write(name string, content []byte, baseHash string) error {
	f.writes++
	f.lastName, f.lastBody, f.lastBase = name, append([]byte(nil), content...), baseHash
	return f.writeErr
}

var _ FormulaStore = (*fakeFormulaStore)(nil)

// fakeGenerator is a hermetic Generator double: injectable Start error (drive genjob.ErrBusy) and a
// `running` flag surfaced through Status/Progress/Confirm so the 503/409 paths are steerable.
type fakeGenerator struct {
	startErr    error
	running     bool
	progress    genjob.Progress
	statusErr   error
	progressErr error
	starts      int
	lastFrom    int64
}

func (f *fakeGenerator) Start(ctx context.Context) error { f.starts++; return f.startErr }
func (f *fakeGenerator) Status() (genjob.State, error) {
	return genjob.State{Running: f.running}, f.statusErr
}
func (f *fakeGenerator) Progress(from int64) (genjob.Progress, error) {
	f.lastFrom = from
	p := f.progress
	p.State.Running = f.running
	return p, f.progressErr
}
func (f *fakeGenerator) Confirm() (genjob.ConfirmPayload, error) {
	return genjob.ConfirmPayload{Running: f.running}, nil
}

var _ Generator = (*fakeGenerator)(nil)

const wtoken = "0123456789abcdef0123456789abcdef"

// formulaServer wires the two write seams (so the Convention-A routes reach their nil checks) plus a
// validator over a fakeRunner returning verdictJSON. Loopback bind is New's default.
func formulaServer(t *testing.T, store FormulaStore, gen Generator, verdictJSON string) (*Server, *fakeRunner) {
	t.Helper()
	fr := &fakeRunner{resp: map[string]exec.Result{"formula": {Stdout: verdictJSON}}}
	w := exec.NewWrapper(fr, "")
	s := New(&fakeMutator{}, fakeAssembler{}, nil,
		WithToken(wtoken), WithFormulaStore(store), WithGenerator(gen), WithValidator(w))
	return s, fr
}

// tokPUT / tokPOST wrap the loopback helpers and add a valid bearer token (loopback Origin already set).
func tokPUT(path, body string) *http.Request {
	r := loopbackPUT(path, body)
	r.Header.Set("Authorization", "Bearer "+wtoken)
	return r
}
func tokPOST(path, body string) *http.Request {
	r := loopbackPOST(path, body)
	r.Header.Set("Authorization", "Bearer "+wtoken)
	return r
}

const okVerdict = `{"ok":true,"findings":[]}`
const rejectVerdict = `{"ok":false,"findings":[{"lamp":"red","message":"missing [meta] table"}]}`

// serve runs a request through the real mux and returns the recorder.
func serve(s *Server, req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

// ---- formula writes on loopback ----

// The formula writes carry Send mail's check: on loopback no token is needed, and a stale token left in
// a tab from an earlier console process is ignored rather than refused.
func TestFormulaWritesNeedNoTokenOnLoopback(t *testing.T) {
	fs := &fakeFormulaStore{}
	g := &fakeGenerator{}
	s, _ := formulaServer(t, fs, g, okVerdict)

	if rec := serve(s, loopbackPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`)); rec.Code != http.StatusOK {
		t.Fatalf("loopback token-less PUT: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fs.writes != 1 {
		t.Fatalf("store.Write calls = %d, want 1", fs.writes)
	}

	if rec := serve(s, loopbackPOST("/api/factory/generate", `{"confirm":true}`)); rec.Code != http.StatusAccepted && rec.Code != http.StatusOK {
		t.Fatalf("loopback token-less generate: code = %d, want 2xx; body=%s", rec.Code, rec.Body.String())
	}
	if g.starts != 1 {
		t.Fatalf("job.Start calls = %d, want 1", g.starts)
	}

	stale := loopbackPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`)
	stale.Header.Set("Authorization", "Bearer "+strings.Repeat("f", len(wtoken)))
	if rec := serve(s, stale); rec.Code != http.StatusOK {
		t.Fatalf("loopback stale-token PUT: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
}

// Dropping the token on loopback leaves the CSRF-Origin gate in front of the formula writes.
func TestFormulaWritesKeepOriginCheck(t *testing.T) {
	fs := &fakeFormulaStore{}
	g := &fakeGenerator{}
	s, _ := formulaServer(t, fs, g, okVerdict)

	put := httptest.NewRequest(http.MethodPut, "/api/formulas/foo", strings.NewReader(`{"text":"x","base_sha256":""}`))
	put.Header.Set("Origin", "http://evil.example.com")
	put.Header.Set("Authorization", "Bearer "+wtoken)
	if rec := serve(s, put); rec.Code != http.StatusForbidden {
		t.Fatalf("valid token + bad Origin PUT: code = %d, want 403", rec.Code)
	}
	gen := httptest.NewRequest(http.MethodPost, "/api/factory/generate", strings.NewReader(`{"confirm":true}`))
	gen.Header.Set("Origin", "http://evil.example.com")
	if rec := serve(s, gen); rec.Code != http.StatusForbidden {
		t.Fatalf("bad Origin generate: code = %d, want 403", rec.Code)
	}
	if fs.writes != 0 || g.starts != 0 {
		t.Fatalf("a foreign-Origin write reached its seam: store writes %d, generator starts %d", fs.writes, g.starts)
	}

	if rec := serve(s, loopbackPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`)); rec.Code != http.StatusOK {
		t.Fatalf("good Origin + no token: code = %d, want 200", rec.Code)
	}
}

// ---- formula list / read ----

func TestFormulaList_OK(t *testing.T) {
	fs := &fakeFormulaStore{
		entries:  []formulas.Entry{{Name: "good", ReadOnly: false}, {Name: "Bad_One", ReadOnly: true}},
		readBody: []byte("[meta]\nname='x'\n"),
	}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)

	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/formulas", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/formulas: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Formulas []struct {
				Name     string `json:"name"`
				Text     string `json:"text"`
				SHA256   string `json:"sha256"`
				ReadOnly bool   `json:"read_only"`
			} `json:"formulas"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("list response not JSON: %v", err)
	}
	if !env.OK || len(env.Data.Formulas) != 2 {
		t.Fatalf("expected ok + 2 formulas, got %+v", env)
	}
	if env.Data.Formulas[0].Text == "" || env.Data.Formulas[0].SHA256 == "" {
		t.Fatalf("list row must carry text + sha256: %+v", env.Data.Formulas[0])
	}
	if !env.Data.Formulas[1].ReadOnly {
		t.Fatalf("non-conforming entry must be read_only:true")
	}
	if env.Data.Formulas[1].Text != "" {
		t.Fatalf("read-only row must omit text (never editable), got %q", env.Data.Formulas[1].Text)
	}
}

// TestFormulaList_RealStore_ReadOnlyRowSurvives — T1 (PRRT_kwDORt0n_M6Pw23U). The load-bearing
// pinning test: it drives the handler over the REAL formulas.Store, so it cannot be satisfied by
// correcting a fake. store.List() flags `My_Formula` ReadOnly (the name fails nameRE), while
// store.Read() rejects that same name with ErrInvalidName — so a handler that treats any Read error
// as a "mid-list vanish" silently drops the row and the whole ReadOnly feature is dead.
// design-doc.md:171/:334 — "a non-conforming existing filename lists as an honest read-only fault card".
func TestFormulaList_RealStore_ReadOnlyRowSurvives(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".agentfactory", "store", "formulas")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"My_Formula": "name = \"legacy\"\n", // uppercase + underscore: fails nameRE ⇒ ReadOnly
		"good-one":   "name = \"good\"\n",   // conforming ⇒ editable
	} {
		if err := os.WriteFile(filepath.Join(dir, name+".formula.toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s, _ := formulaServer(t, formulas.New(root), &fakeGenerator{}, okVerdict)
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/formulas", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/formulas: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}

	var env struct {
		Data struct {
			Formulas []struct {
				Name     string `json:"name"`
				Text     string `json:"text"`
				ReadOnly bool   `json:"read_only"`
			} `json:"formulas"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("list response not JSON: %v", err)
	}
	if len(env.Data.Formulas) != 2 {
		t.Fatalf("got %d rows, want 2 — the read-only formula was silently dropped: %+v", len(env.Data.Formulas), env.Data.Formulas)
	}

	byName := map[string]struct {
		text     string
		readOnly bool
	}{}
	for _, f := range env.Data.Formulas {
		byName[f.Name] = struct {
			text     string
			readOnly bool
		}{f.Text, f.ReadOnly}
	}
	ro, ok := byName["My_Formula"]
	if !ok {
		t.Fatalf("non-conforming formula absent from the roster: %v", byName)
	}
	if !ro.readOnly {
		t.Errorf("My_Formula: read_only = false, want true")
	}
	if ro.text != "" {
		t.Errorf("My_Formula: text = %q, want \"\" (listed but never editable)", ro.text)
	}
	ed, ok := byName["good-one"]
	if !ok {
		t.Fatalf("conforming formula absent from the roster: %v", byName)
	}
	if ed.readOnly {
		t.Errorf("good-one: read_only = true, want false")
	}
	if ed.text == "" {
		t.Errorf("good-one: text is empty, want the file bytes")
	}
}

func TestFormulaRead_OK(t *testing.T) {
	fs := &fakeFormulaStore{readBody: []byte("[meta]\nname='x'\n")}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/formulas/good", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("read: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	var env struct {
		OK   bool `json:"ok"`
		Data struct {
			Name   string `json:"name"`
			Text   string `json:"text"`
			SHA256 string `json:"sha256"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("read response not JSON: %v", err)
	}
	if !env.OK || env.Data.Name != "good" || env.Data.Text == "" || env.Data.SHA256 == "" {
		t.Fatalf("read row = %+v, want name/text/sha256 populated", env.Data)
	}
}

func TestFormulaRead_NotFound(t *testing.T) {
	fs := &fakeFormulaStore{readErr: formulas.ErrNotFound}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/formulas/ghost", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("read absent: code = %d, want 404", rec.Code)
	}
}

// ---- save (PUT) flow ----

func TestFormulaSave_HappyPath(t *testing.T) {
	fs := &fakeFormulaStore{}
	s, fr := formulaServer(t, fs, &fakeGenerator{}, okVerdict)

	body := `{"text":"[meta]\nname='foo'\n","base_sha256":"abc123"}`
	rec := serve(s, tokPUT("/api/formulas/foo", body))
	if rec.Code != http.StatusOK {
		t.Fatalf("save: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if fs.writes != 1 || fs.lastName != "foo" {
		t.Fatalf("store.Write not called once for foo: writes=%d name=%q", fs.writes, fs.lastName)
	}
	if fs.lastBase != "abc123" {
		t.Fatalf("base_sha256 not threaded: got %q, want abc123", fs.lastBase)
	}
	if string(fs.lastBody) != "[meta]\nname='foo'\n" {
		t.Fatalf("text not threaded byte-transparent: got %q", string(fs.lastBody))
	}
	// validate ran (the formula verb reached the runner) with the validate argv.
	if args, ok := fr.argsFor("formula"); !ok || len(args) < 2 || args[0] != "validate" {
		t.Fatalf("expected `af formula validate` to run; args=%v ok=%v", args, ok)
	}
}

func TestFormulaSave_ValidateReject_422(t *testing.T) {
	fs := &fakeFormulaStore{}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, rejectVerdict)
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"broken","base_sha256":""}`))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("validate reject: code = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if fs.writes != 0 {
		t.Fatalf("store.Write must not run on a rejecting verdict (got %d)", fs.writes)
	}
	if !strings.Contains(rec.Body.String(), "missing [meta] table") {
		t.Fatalf("422 body must carry the engine findings: %s", rec.Body.String())
	}
}

func TestFormulaSave_StaleCAS_409(t *testing.T) {
	fs := &fakeFormulaStore{writeErr: formulas.ErrConflict}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":"deadbeef"}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale CAS: code = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "changed on disk") {
		t.Fatalf("409 must carry the store's verbatim conflict message: %s", rec.Body.String())
	}
}

func TestFormulaSave_CreateCollision_409(t *testing.T) {
	fs := &fakeFormulaStore{writeErr: formulas.ErrExists}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("create collision: code = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
}

func TestFormulaSave_InvalidName_400(t *testing.T) {
	fs := &fakeFormulaStore{writeErr: formulas.ErrInvalidName}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid name: code = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "invalid formula name") {
		t.Fatalf("400 must carry the store's verbatim name message: %s", rec.Body.String())
	}
}

func TestFormulaSave_NotFound_404(t *testing.T) {
	fs := &fakeFormulaStore{writeErr: formulas.ErrNotFound}
	s, _ := formulaServer(t, fs, &fakeGenerator{}, okVerdict)
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":"deadbeef"}`))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("overwrite vanished: code = %d, want 404; body=%s", rec.Code, rec.Body.String())
	}
}

func TestFormulaSave_Regenerating_503(t *testing.T) {
	fs := &fakeFormulaStore{}
	s, fr := formulaServer(t, fs, &fakeGenerator{running: true}, okVerdict)
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("regenerating: code = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	if fs.writes != 0 {
		t.Fatalf("store.Write must not run while regenerating (got %d)", fs.writes)
	}
	if _, ran := fr.argsFor("formula"); ran {
		t.Fatalf("validate must not run while regenerating (503 pre-empts it)")
	}
}

func TestFormulaSave_ValidateProcessError_502(t *testing.T) {
	fs := &fakeFormulaStore{}
	// A non-zero exit with no verdict body = the validate process failed (NOT a rejecting verdict).
	fr := &fakeRunner{resp: map[string]exec.Result{"formula": {ExitCode: 1}}}
	w := exec.NewWrapper(fr, "")
	s := New(&fakeMutator{}, fakeAssembler{}, nil,
		WithToken(wtoken), WithFormulaStore(fs), WithGenerator(&fakeGenerator{}), WithValidator(w))
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`))
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("validate process error: code = %d, want 502; body=%s", rec.Code, rec.Body.String())
	}
	if fs.writes != 0 {
		t.Fatalf("store.Write must not run on a validate process error (got %d)", fs.writes)
	}
}

func TestFormulaSave_NilStore_500(t *testing.T) {
	// No WithFormulaStore/WithValidator, so the nil-check is reached.
	s := New(&fakeMutator{}, fakeAssembler{}, nil, WithToken(wtoken))
	rec := serve(s, tokPUT("/api/formulas/foo", `{"text":"x","base_sha256":""}`))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil store PUT: code = %d, want 500 (route registered under Convention A); body=%s", rec.Code, rec.Body.String())
	}
}

// ---- generate (POST/GET) ----

func TestGenerateStart_HappyPath(t *testing.T) {
	g := &fakeGenerator{}
	s, _ := formulaServer(t, &fakeFormulaStore{}, g, okVerdict)
	rec := serve(s, tokPOST("/api/factory/generate", `{"confirm":true}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("generate start: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if g.starts != 1 {
		t.Fatalf("job.Start should run once, got %d", g.starts)
	}
}

func TestGenerateStart_ConfirmMissing_422(t *testing.T) {
	g := &fakeGenerator{}
	s, _ := formulaServer(t, &fakeFormulaStore{}, g, okVerdict)
	rec := serve(s, tokPOST("/api/factory/generate", `{"confirm":false}`))
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("confirm missing: code = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	if g.starts != 0 {
		t.Fatalf("job.Start must not run without confirm (got %d)", g.starts)
	}
}

func TestGenerateStart_Busy_409(t *testing.T) {
	g := &fakeGenerator{startErr: genjob.ErrBusy}
	s, _ := formulaServer(t, &fakeFormulaStore{}, g, okVerdict)
	rec := serve(s, tokPOST("/api/factory/generate", `{"confirm":true}`))
	if rec.Code != http.StatusConflict {
		t.Fatalf("generate busy: code = %d, want 409; body=%s", rec.Code, rec.Body.String())
	}
}

func TestGeneratePoll_ReturnsProgress(t *testing.T) {
	g := &fakeGenerator{progress: genjob.Progress{Offset: 42, Data: "log-bytes"}}
	s, _ := formulaServer(t, &fakeFormulaStore{}, g, okVerdict)
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/factory/generate?from=7", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("poll: code = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if g.lastFrom != 7 {
		t.Fatalf("?from=7 not threaded to Progress(from): got %d", g.lastFrom)
	}
	if !strings.Contains(rec.Body.String(), "offset") || !strings.Contains(rec.Body.String(), "state") {
		t.Fatalf("progress payload must carry offset/state json keys: %s", rec.Body.String())
	}
	// absent from ⇒ 0
	_ = serve(s, httptest.NewRequest(http.MethodGet, "/api/factory/generate", nil))
	if g.lastFrom != 0 {
		t.Fatalf("absent from must default to 0, got %d", g.lastFrom)
	}
}

func TestGenerateStart_NilGenerator_500(t *testing.T) {
	s := New(&fakeMutator{}, fakeAssembler{}, nil, WithToken(wtoken))
	if rec := serve(s, tokPOST("/api/factory/generate", `{"confirm":true}`)); rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil generator POST: code = %d, want 500", rec.Code)
	}
	if rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/factory/generate", nil)); rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil generator GET: code = %d, want 500", rec.Code)
	}
}

// ---- every state-changing route shares Send mail's check ----

var stateChangingRegistration = regexp.MustCompile(`\.mux\.Handle(?:Func)?\(\s*"((?:POST|PUT|PATCH|DELETE) [^"]+)"`)

// stateChangingRegistrations reads the write routes from every .mux.Handle* call in the package's
// non-test files (only package server can reach the unexported mux), so a new write route registered
// that way fails TestStateChangingRoutesShareMailCheck until it is listed. The scan reads text, so a
// route registered through an alias of the mux, or a mux passed as a parameter, is invisible to it.
func stateChangingRegistrations(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatalf("list %s: %v", dir, err)
	}
	literal := regexp.MustCompile(`\.mux\.Handle(?:Func)?\(\s*"([^"]*)"`)
	var got []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		literals := literal.FindAllStringSubmatch(string(src), -1)
		if all := strings.Count(string(src), ".mux.Handle"); all != len(literals) {
			t.Fatalf("%s has %d .mux.Handle calls but only %d take a literal pattern; the route scan cannot see the rest", file, all, len(literals))
		}
		for _, m := range literals {
			// A pattern without a method also accepts POST, so an /api/ route like that is a write the scan would miss.
			if strings.HasPrefix(m[1], "/api/") {
				t.Fatalf("%s registers %q without a method; give every /api/ route one", file, m[1])
			}
		}
		for _, m := range stateChangingRegistration.FindAllStringSubmatch(string(src), -1) {
			got = append(got, m[1])
		}
	}
	sort.Strings(got)
	return got
}

// The reviewer's lane-C4 shape: a write registered by a helper in another file, under another
// receiver name. A write registered in a _test.go file is not a route the console serves.
func TestStateChangingRegistrations_ScansEveryNonTestFile(t *testing.T) {
	dir := t.TempDir()
	for name, src := range map[string]string{
		"server.go":       "package server\n\nfunc (s *Server) routes() {\n\ts.mux.HandleFunc(\"POST /api/agents/{name}/mail\", s.handleAgentMail)\n\ts.extraRoutes()\n}\n",
		"routes_extra.go": "package server\n\nfunc (srv *Server) extraRoutes() {\n\tsrv.mux.HandleFunc(\"POST /api/factory/extra\", srv.handleExtra)\n}\n",
		"extra_test.go":   "package server\n\nfunc (s *Server) testOnlyRoutes() {\n\ts.mux.HandleFunc(\"POST /api/test-only\", s.handleTestOnly)\n}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"POST /api/agents/{name}/mail", "POST /api/factory/extra"}
	if got := stateChangingRegistrations(t, dir); !reflect.DeepEqual(got, want) {
		t.Fatalf("write routes found = %q, want %q", got, want)
	}
}

type writeRoute struct {
	method, path, body string
	effects            func() int
}

// allWritesServer wires every seam the twelve write routes need, so each request reaches its handler
// and lands exactly one observable effect.
func allWritesServer(t *testing.T, opts ...Option) (*Server, map[string]writeRoute) {
	t.Helper()
	fm := &fakeMutator{}
	formRunner := &fakeRunner{resp: map[string]exec.Result{"formula": {Stdout: minimalworkerFormulaJSON}}}
	validateRunner := &fakeRunner{resp: map[string]exec.Result{"formula": {Stdout: okVerdict}}}
	mailer := &fakeMailSender{}
	settings := &fakeSettings{}
	store := &fakeFormulaStore{}
	gen := &fakeGenerator{}
	dec := &fakeDecisions{listRaw: protoGateList("mem-6", protoWebUIForm), res: exec.Result{Stdout: decisionsOKEnvelope}}

	base := []Option{
		WithToken(wtoken),
		WithFormReader(formschema.New(exec.NewWrapper(formRunner, ""))),
		WithFormulaResolver(fakeFormula{formula: "minimalworker", found: true}),
		WithMailer(mailer),
		WithSettings(settings),
		WithFormulaStore(store),
		WithGenerator(gen),
		WithValidator(exec.NewWrapper(validateRunner, "")),
		WithDecisions(dec),
		WithPrototypes(proto.New(protoRoot(t, map[string]int{"web-ui": 1}))),
	}
	s := New(fm, fakeAssembler{views: []readmodel.AgentView{{Name: "alpha"}}}, nil, append(base, opts...)...)

	return s, map[string]writeRoute{
		"POST /api/factory/up":               {http.MethodPost, "/api/factory/up", ``, fm.count},
		"POST /api/factory/down":             {http.MethodPost, "/api/factory/down", `{}`, fm.count},
		"POST /api/agents/{name}/down":       {http.MethodPost, "/api/agents/alpha/down", `{}`, fm.count},
		"POST /api/agents/{name}/up":         {http.MethodPost, "/api/agents/alpha/up", ``, fm.count},
		"POST /api/agents/{name}/sling":      {http.MethodPost, "/api/agents/alpha/sling", `{"task":"do the thing"}`, fm.count},
		"POST /api/agents/{name}/mail":       {http.MethodPost, "/api/agents/alpha/mail", `{"subject":"s","body":"b"}`, func() int { return mailer.calls }},
		"PUT /api/settings/{file}":           {http.MethodPut, "/api/settings/dispatch", `{"repos":["o/r"]}`, func() int { return settings.writes }},
		"PUT /api/formulas/{name}":           {http.MethodPut, "/api/formulas/foo", `{"text":"[meta]\nname='foo'\n","base_sha256":""}`, func() int { return store.writes }},
		"POST /api/factory/generate":         {http.MethodPost, "/api/factory/generate", `{"confirm":true}`, func() int { return gen.starts }},
		"POST /api/decisions/{id}/answer":    {http.MethodPost, "/api/decisions/mem-6/answer", `{"choice":"approve"}`, func() int { return dec.answerCalls }},
		"POST /api/decisions/{id}/rephrase":  {http.MethodPost, "/api/decisions/mem-6/rephrase", `{"asked":"which branch?"}`, func() int { return dec.rephraseCalls }},
		"POST /api/prototypes/{id}/feedback": {http.MethodPost, "/api/prototypes/web-ui/feedback", `{"decision":"APPROVED","notes":"x"}`, func() int { return dec.answerCalls }},
	}
}

func writeRequest(rt writeRoute, origin, token string) *http.Request {
	r := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
	r.Header.Set("Origin", origin)
	if token != "" {
		r.Header.Set("X-AF-Token", token)
	}
	return r
}

// Every write the console serves gets exactly the check Send mail has: on loopback the Origin
// allowlist alone (a token, present or stale, is ignored); off loopback the session token as well.
func TestStateChangingRoutesShareMailCheck(t *testing.T) {
	_, routes := allWritesServer(t)
	var table []string
	for pattern := range routes {
		table = append(table, pattern)
	}
	sort.Strings(table)
	if got := stateChangingRegistrations(t, "."); !reflect.DeepEqual(got, table) {
		t.Fatalf("state-changing routes registered in the server package:\n  %q\nroutes in this test's table:\n  %q\nlist every write route here", got, table)
	}

	for _, pattern := range table {
		t.Run(pattern, func(t *testing.T) {
			for _, tok := range []string{"", "stale-token-from-an-old-tab"} {
				s, rs := allWritesServer(t)
				rt := rs[pattern]
				rec := serve(s, writeRequest(rt, "http://127.0.0.1:8080", tok))
				if rec.Code < 200 || rec.Code > 299 || rt.effects() != 1 {
					t.Errorf("loopback, loopback Origin, token %q: code %d, effects %d, want 2xx and one effect; body=%s", tok, rec.Code, rt.effects(), rec.Body.String())
				}
			}

			s, rs := allWritesServer(t)
			rt := rs[pattern]
			if rec := serve(s, writeRequest(rt, "http://evil.example", wtoken)); rec.Code != http.StatusForbidden || rt.effects() != 0 {
				t.Errorf("foreign Origin with the valid token: code %d, effects %d, want 403 and none", rec.Code, rt.effects())
			}
			if rec := serve(s, writeRequest(rt, "null", "")); rec.Code != http.StatusForbidden || rt.effects() != 0 {
				t.Errorf("null Origin: code %d, effects %d, want 403 and none", rec.Code, rt.effects())
			}

			exposed, ers := allWritesServer(t, WithBind("0.0.0.0:8080"))
			ert := ers[pattern]
			if rec := serve(exposed, writeRequest(ert, "http://127.0.0.1:8080", "")); rec.Code != http.StatusUnauthorized || ert.effects() != 0 {
				t.Errorf("non-loopback bind, no token: code %d, effects %d, want 401 and none", rec.Code, ert.effects())
			}
			if rec := serve(exposed, writeRequest(ert, "http://127.0.0.1:8080", wtoken)); rec.Code < 200 || rec.Code > 299 || ert.effects() != 1 {
				t.Errorf("non-loopback bind, valid token: code %d, effects %d, want 2xx and one effect; body=%s", rec.Code, ert.effects(), rec.Body.String())
			}
		})
	}
}

// staleShellDoc stands in for the shell mount so a CSP header, if one leaked onto an API response,
// would have a source to leak from.
var staleShellDoc = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html")
	_, _ = w.Write([]byte("<!doctype html><title>x</title>"))
})

func buildServer(seam Telemetry, opts ...Option) *Server {
	opts = append([]Option{WithBuild("new"), WithTelemetry(seam)}, opts...)
	return New(&fakeMutator{}, fakeAssembler{}, staleShellDoc, opts...)
}

func telemetryRequest(path string, headers map[string]string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return req
}

// TestStalePageRefused pins RL-163: a page served before the running build cannot carry X-AF-Build,
// so a same-origin telemetry read without it is refused with a 409 whose text echoes nothing from the
// request. A 400 would render as a filter error and a 401 as the token prompt, so neither is allowed.
func TestStalePageRefused(t *testing.T) {
	const refusal = "This page is from an earlier build of the console. Reload the page."
	stale := []struct {
		name    string
		host    string
		headers map[string]string
	}{
		{name: "fetch metadata same-origin, no build", headers: map[string]string{"Sec-Fetch-Site": "same-origin"}},
		{name: "same-origin Referer, no build", headers: map[string]string{"Referer": "http://example.com/"}},
		{name: "same-origin Referer compares the host case-insensitively", headers: map[string]string{"Referer": "https://EXAMPLE.com/#telemetry"}},
		{name: "same-origin Referer includes the port", host: "127.0.0.1:8080", headers: map[string]string{"Referer": "http://127.0.0.1:8080/"}},
		{name: "the message echoes nothing", headers: map[string]string{"Referer": "http://example.com/<script>alert(1)</script>"}},
	}
	for _, rt := range telemetryRoutes {
		for _, c := range stale {
			t.Run(rt.name+"/"+c.name, func(t *testing.T) {
				fake := &fakeTelemetry{raw: json.RawMessage(`{"state":"ok"}`)}
				s := buildServer(fake)
				req := telemetryRequest(rt.path, c.headers)
				if c.host != "" {
					req.Host = c.host
				}
				rec := serve(s, req)

				if rec.Code == http.StatusBadRequest || rec.Code == http.StatusUnauthorized {
					t.Fatalf("%s: status %d — a stale page must not see a filter error or the token prompt", rt.path, rec.Code)
				}
				if rec.Code != http.StatusConflict {
					t.Fatalf("%s: status = %d, want 409; body=%s", rt.path, rec.Code, rec.Body.String())
				}
				var got map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
					t.Fatalf("409 body is not JSON: %v (%q)", err, rec.Body.String())
				}
				if want := map[string]any{"ok": false, "message": refusal}; !reflect.DeepEqual(got, want) {
					t.Errorf("409 body = %v, want exactly %v", got, want)
				}
				if fake.calls != 0 {
					t.Errorf("relay called %d times; the refusal must come before the relay", fake.calls)
				}
				if got := rec.Header().Get("X-AF-Build"); got != "new" {
					t.Errorf("409 X-AF-Build = %q, want %q (the stale page reloads on it)", got, "new")
				}
				if got := rec.Header().Get("Content-Security-Policy"); got != "" {
					t.Errorf("409 is API JSON and must not carry a CSP, got %q", got)
				}
			})
		}

		served := []struct {
			name    string
			headers map[string]string
		}{
			{name: "a current page is served", headers: map[string]string{"X-AF-Build": "new", "Sec-Fetch-Site": "same-origin"}},
			{name: "a page of a differing build is served", headers: map[string]string{"X-AF-Build": "older", "Sec-Fetch-Site": "same-origin", "Referer": "http://example.com/"}},
		}
		for _, c := range served {
			t.Run(rt.name+"/"+c.name, func(t *testing.T) {
				fake := &fakeTelemetry{raw: json.RawMessage(`{"state":"ok"}`)}
				rec := serve(buildServer(fake), telemetryRequest(rt.path, c.headers))
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: status = %d, want 200; body=%s", rt.path, rec.Code, rec.Body.String())
				}
				if fake.calls != 1 {
					t.Errorf("relay calls = %d, want 1", fake.calls)
				}
			})
		}

		t.Run(rt.name+"/the guard runs before the refusal", func(t *testing.T) {
			fake := &fakeTelemetry{raw: json.RawMessage(`{"state":"ok"}`)}
			s := buildServer(fake, WithBind("0.0.0.0:8080"), WithToken(wtoken))
			rec := serve(s, telemetryRequest(rt.path, map[string]string{"Sec-Fetch-Site": "same-origin"}))
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("%s: status = %d, want the guard's 401 ahead of any refusal", rt.path, rec.Code)
			}
			if fake.calls != 0 {
				t.Errorf("relay calls = %d, want 0", fake.calls)
			}
		})
	}

	t.Run("the refusal is on the telemetry routes only", func(t *testing.T) {
		s := buildServer(&fakeTelemetry{raw: json.RawMessage(`{"state":"ok"}`)})
		for _, path := range []string{"/api/agents", "/api/formulas", "/healthz", "/api/factory/generate"} {
			for _, h := range []map[string]string{
				{"Sec-Fetch-Site": "same-origin"},
				{"Referer": "http://example.com/"},
			} {
				if rec := serve(s, telemetryRequest(path, h)); rec.Code == http.StatusConflict {
					t.Errorf("%s with %v: 409 — only the three telemetry reads may refuse a stale page", path, h)
				}
			}
		}
	})
}

// TestScriptClientServed pins the other half of RL-163: a request with neither same-origin signal is a
// script client or another origin, never a stale page of this console, so it is served.
func TestScriptClientServed(t *testing.T) {
	cases := []struct {
		name    string
		host    string
		headers map[string]string
	}{
		{name: "curl-shaped", headers: map[string]string{"User-Agent": "curl/8.5.0", "Accept": "*/*"}},
		{name: "Sec-Fetch-Site none", headers: map[string]string{"Sec-Fetch-Site": "none"}},
		{name: "Sec-Fetch-Site same-site", headers: map[string]string{"Sec-Fetch-Site": "same-site"}},
		{name: "Sec-Fetch-Site cross-site", headers: map[string]string{"Sec-Fetch-Site": "cross-site"}},
		{name: "other-origin Referer", headers: map[string]string{"Referer": "http://evil.example/"}},
		{name: "other-port Referer", headers: map[string]string{"Referer": "http://example.com:9999/"}},
		{name: "other-port Referer against a ported Host", host: "127.0.0.1:8080", headers: map[string]string{"Referer": "http://127.0.0.1:9999/"}},
	}
	for _, rt := range telemetryRoutes {
		for _, c := range cases {
			t.Run(rt.name+"/"+c.name, func(t *testing.T) {
				fake := &fakeTelemetry{raw: json.RawMessage(`{"state":"ok"}`)}
				req := telemetryRequest(rt.path, c.headers)
				if c.host != "" {
					req.Host = c.host
				}
				rec := serve(buildServer(fake), req)
				if rec.Code != http.StatusOK {
					t.Fatalf("%s: status = %d, want 200; body=%s", rt.path, rec.Code, rec.Body.String())
				}
				if fake.calls != 1 {
					t.Errorf("relay calls = %d, want 1", fake.calls)
				}
			})
		}
	}
}

// pickLoopbackPort returns a port that was free on 127.0.0.1 a moment ago, so a test can tell whether
// Listen bound the address it was given or the configured :0 default.
func pickLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

// TestServerListenAppliesBind pins D1: Listen("") binds the configured address, and a non-empty
// address is applied through WithBind before binding, so the loopback flag follows the address
// actually bound.
func TestServerListenAppliesBind(t *testing.T) {
	t.Run("empty binds the configured address", func(t *testing.T) {
		port := pickLoopbackPort(t)
		s := New(&fakeMutator{}, fakeAssembler{}, nil, WithBind(fmt.Sprintf("127.0.0.1:%d", port)))
		ln, err := s.Listen("")
		if err != nil {
			t.Fatalf("Listen: %v", err)
		}
		t.Cleanup(func() { _ = ln.Close() })
		if got := ln.Addr().(*net.TCPAddr).Port; got != port {
			t.Errorf("bound port %d, want the configured %d", got, port)
		}
	})

	t.Run("a given loopback address is the one bound and stays tokenless", func(t *testing.T) {
		var ln net.Listener
		var port int
		for attempt := 0; attempt < 5 && ln == nil; attempt++ {
			port = pickLoopbackPort(t)
			s := New(&fakeMutator{}, fakeAssembler{}, nil)
			l, err := s.Listen(fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				continue
			}
			ln = l
		}
		if ln == nil {
			t.Fatalf("Listen on a freshly picked loopback port failed five times")
		}
		t.Cleanup(func() { _ = ln.Close() })
		addr := ln.Addr().(*net.TCPAddr)
		if addr.IP.String() != "127.0.0.1" {
			t.Errorf("bound IP %s, want 127.0.0.1", addr.IP)
		}
		if addr.Port != port {
			t.Fatalf("bound port %d, want the given %d — Listen ignored its address", addr.Port, port)
		}
		resp, err := http.Get("http://" + ln.Addr().String() + "/api/agents")
		if err != nil {
			t.Fatalf("GET /api/agents: %v", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("tokenless GET /api/agents on loopback = %d, want 200", resp.StatusCode)
		}
	})

	// 192.0.2.1 (TEST-NET-1) is assigned to no local interface, so the bind is refused rather than
	// exposing a socket; the loopback flag must already follow the address Listen was given.
	t.Run("a non-loopback address recomputes loopback", func(t *testing.T) {
		s := New(&fakeMutator{}, fakeAssembler{}, nil, WithToken(wtoken))
		if ln, err := s.Listen("192.0.2.1:0"); err == nil {
			t.Cleanup(func() { _ = ln.Close() })
		}
		if rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/agents", nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("tokenless GET /api/agents after Listen(non-loopback) = %d, want 401", rec.Code)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/agents", nil)
		req.Header.Set("Authorization", "Bearer "+wtoken)
		if rec := serve(s, req); rec.Code != http.StatusOK {
			t.Errorf("token-bearing GET /api/agents = %d, want 200", rec.Code)
		}
	})
}
