// Package server is the loopback HTTP server for the web module.
//
// It binds 127.0.0.1:0 (ephemeral, stdlib net/http + Go 1.22 ServeMux), answers a uniform
// {ok, message, data} JSON envelope on every response, and exposes ONLY the allowlisted verbs
// through the exec wrapper — there is no generic command passthrough.
//
// Two security gates on every state-changing request:
//   - CSRF: an Origin/Host allowlist (loopback only) is enforced on every POST/PUT.
//   - Auth: a session token (crypto/rand mint, crypto/subtle constant-time verify) is
//     MANDATORY whenever the effective bind is not pure loopback — pure loopback matches the
//     established same-machine trust model (any local process running as the same user can
//     connect), but the moment an operator widens the bind beyond loopback that trust model no
//     longer holds, so a token is required. On pure loopback the token is optional but the
//     Origin check still applies on POST.
//
// Destructive ops (--reset) require confirm:true in the request body, refused otherwise — a
// server-side guard, not merely a client affordance.
package server

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/stempeck/agentfactory-web/internal/config"
	"github.com/stempeck/agentfactory-web/internal/dispatch"
	"github.com/stempeck/agentfactory-web/internal/exec"
	"github.com/stempeck/agentfactory-web/internal/feedback"
	"github.com/stempeck/agentfactory-web/internal/formschema"
	"github.com/stempeck/agentfactory-web/internal/formulas"
	"github.com/stempeck/agentfactory-web/internal/genjob"
	"github.com/stempeck/agentfactory-web/internal/proto"
	"github.com/stempeck/agentfactory-web/internal/readmodel"
	"github.com/stempeck/agentfactory-web/internal/telemetryview"
)

// Mutator is the mutating surface (the exec wrapper). exec.Wrapper satisfies it.
type Mutator interface {
	Up(ctx context.Context) (exec.Result, error)
	DownFactory(ctx context.Context, reset bool) (exec.Result, error)
	DownAgent(ctx context.Context, name string, reset bool) (exec.Result, error)
	UpAgent(ctx context.Context, name string) (exec.Result, error)
	// Sling carries the operator's task as the af-sling positional argument (after a `--`
	// terminator) plus the remaining user-providable fields as vars (#440).
	Sling(ctx context.Context, name, task string, vars map[string]string) (exec.Result, error)
}

// Assembler is the read surface (the read-model). readmodel.ReadModel satisfies it.
type Assembler interface {
	Assemble(ctx context.Context) ([]readmodel.AgentView, error)
}

// FormReader yields the user-providable form schema for a formula by name.
// formschema.Reader satisfies it.
type FormReader interface {
	Read(ctx context.Context, formula string) (formschema.Schema, error)
}

// DispatchReader yields the read-only dispatch status view. dispatch.Reader satisfies it.
type DispatchReader interface {
	Status(ctx context.Context) (dispatch.View, error)
}

// SettingsService is the tier-gated config read + the af-routed write. config.Service satisfies it.
// Read returns every file's disposition alongside its document — opaque bytes for the secret-free
// raw tier, secret-free projections for the rest — so this layer never learns a config schema. An
// error from Read means the READ failed (unreadable or malformed file); a document the console is
// not allowed to see is data, not an error, and travels at 200 with the reason why.
//
// Write routes a complete edited document through `af config <file> set` (atomic + cross-file
// validated inside af-core). ifContentHash is the fingerprint the console read, forwarded as a
// compare-and-set precondition; empty means an unconditional write.
type SettingsService interface {
	Read(ctx context.Context) (config.Settings, error)
	Write(ctx context.Context, file string, payload []byte, ifContentHash string) (exec.Result, error)
}

// FormulaResolver answers "what formula is agent <name> configured to run" from static
// config (agents.json) ONLY — never from runtime/instance/bead state. config.Service
// satisfies it via AgentFormula. The /form and /sling routes resolve through it (#455),
// so the Sling form is built from the DECLARED formula, not the RUNNING one.
type FormulaResolver interface {
	AgentFormula(ctx context.Context, name string) (formula string, found bool, err error)
}

// Prototypes is the static/prototype server: it enumerates the servable prototype dirs and
// serves their on-disk assets, traversal-contained. proto.Server satisfies it.
type Prototypes interface {
	List() []proto.Prototype
	http.Handler // ServeHTTP serves GET /proto/{id}/{asset...}
}

// Tailer is the honest per-agent session-snapshot reader (#500). readmodel.TmuxCapture
// satisfies it via Tail. It is probe-first and never reports a false live; an absent session is
// an honest zero TailView, not an error. The detail handler passes tail output through WITHOUT
// logging it (sessions print secrets).
type Tailer interface {
	Tail(ctx context.Context, name string, lines int) (readmodel.TailView, error)
}

// MailSender is the operator-mail write surface (#500). exec.Wrapper satisfies it via MailSend,
// which pins the sender to `operator`, fixes the subcommand to `send`, and bypasses the
// dispatched-marker pre-flight (mail's primary recipients ARE dispatched agents).
type MailSender interface {
	MailSend(ctx context.Context, name, subject, body string) (exec.Result, error)
}

// FormulaStore is the live formula read/write boundary at <root>/.agentfactory/store/formulas
// (#502). *formulas.Store satisfies it: List/Read/Write carry the containment ladder, sha256 CAS,
// and atomic write. The seam references formulas.Entry (Name + ReadOnly), so a nil store 500s the
// /api/formulas routes rather than serving an empty list that would read as "no formulas".
type FormulaStore interface {
	List() ([]formulas.Entry, error)
	Read(name string) ([]byte, error)
	Write(name string, content []byte, baseHash string) error
}

// Generator is the detached singleton Generate-All job runner (#502 Phase 2). *genjob.Job satisfies
// it. Only Start takes a context (it gates the synchronous setup; the child is detached); Status/
// Progress/Confirm are context-free reads. A nil generator 500s the /api/factory/generate routes.
type Generator interface {
	Start(ctx context.Context) error
	Status() (genjob.State, error)
	Progress(from int64) (genjob.Progress, error)
	Confirm() (genjob.ConfirmPayload, error)
}

// Validator is the save-time engine-of-record verdict (#502 Decision 8). *exec.Wrapper satisfies it
// via FormulaValidate, which pipes the formula text to `af formula validate --json` and returns the
// composed {ok, findings} verdict with ALWAYS exit 0 — so the PUT handler branches on the body's ok,
// never the exit code. It is a SEPARATE seam from Mutator so a fake validator can be injected without
// every fake mutator in the suite growing the method.
type Validator interface {
	FormulaValidate(ctx context.Context, text []byte) (exec.Result, error)
}

// Telemetry is the #580 read projection of the `af telemetry` JSON surface. Each method returns the
// CLI's own payload bytes, or an error when the RELAY failed — never when the telemetry surface
// merely reported a degraded state, which is data and travels at HTTP 200.
type Telemetry interface {
	Status(ctx context.Context) (json.RawMessage, error)
	Report(ctx context.Context, f exec.TelemetryFilter) (json.RawMessage, error)
	Usage(ctx context.Context, agent, instance string) (json.RawMessage, error)
}

// Decisions is the #822 relay of `af decision`. List returns the ledger payload, a `state:"error"`
// one included, or an error only when the relay itself failed. Answer and Rephrase return af's own
// result; the verdict is in the stdout envelope, because under --json a refused, superseded or failed
// verb still exits 0.
type Decisions interface {
	List(ctx context.Context) (json.RawMessage, error)
	Answer(ctx context.Context, id, choice, note string) (exec.Result, error)
	Rephrase(ctx context.Context, id, asked, guidance string) (exec.Result, error)
}

// Envelope is the uniform response shape on every endpoint.
type Envelope struct {
	OK      bool        `json:"ok"`
	Message string      `json:"message,omitempty"`
	Data    interface{} `json:"data,omitempty"`
}

// Server holds the routing + security configuration.
type Server struct {
	mut       Mutator
	reader    Assembler
	form      FormReader      // form-schema reader (nil ⇒ the /form and /sling routes 500)
	formula   FormulaResolver // #455 static-config (agents.json) formula resolver (nil ⇒ /form and /sling routes 500)
	dispatch  DispatchReader  // dispatch reader (nil ⇒ GET /api/dispatch 500)
	settings  SettingsService // settings read/write (nil ⇒ /api/settings routes 500)
	proto     Prototypes      // prototype server (nil ⇒ the /api/prototypes and /proto routes are unregistered)
	tailer    Tailer          // #500 session-snapshot reader (nil ⇒ the agent-detail route 500s)
	mailer    MailSender      // #500 operator-mail sender (nil ⇒ the agent-mail route 500s)
	fstore    FormulaStore    // #502 live formula store (nil ⇒ the /api/formulas routes 500)
	generator Generator       // #502 Generate-All job runner (nil ⇒ the /api/factory/generate routes 500)
	validator Validator       // #502 save-time af-validate gate (nil ⇒ PUT /api/formulas/{name} 500s)
	// #580 telemetry read projection. Note the nil behaviour is the OPPOSITE of every seam above:
	// nil ⇒ the three routes render a designed not-installed payload at 200, never a 500. An unwired
	// reader is a state the operator needs to see, and an error wall would report it as a fault of
	// the console rather than a fact about the factory.
	telemetry Telemetry
	decisions Decisions // #822 decisions relay (nil ⇒ all three /api/decisions routes 500)
	static    http.Handler

	root string // the resolved factory root this console serves; surfaced via GET /healthz so a
	// wrong-but-valid root is visible, not silent

	bindAddr string
	loopback bool   // true ⇒ token optional (Origin still enforced on POST)
	token    string // session token; required when !loopback
	build    string

	mux *http.ServeMux
}

// Option configures a Server.
type Option func(*Server)

// WithBind sets the bind address and recomputes the loopback flag from its host.
func WithBind(addr string) Option {
	return func(s *Server) {
		s.bindAddr = addr
		s.loopback = hostIsLoopback(addr)
	}
}

// WithBuild sets the console's build identity.
func WithBuild(build string) Option {
	return func(s *Server) { s.build = build }
}

// WithToken pins the session token (tests). Production mints one with crypto/rand.
func WithToken(tok string) Option {
	return func(s *Server) { s.token = tok }
}

// WithFormReader wires the form-schema reader used by the /form and /sling routes.
func WithFormReader(fr FormReader) Option {
	return func(s *Server) { s.form = fr }
}

// WithDispatchReader wires the dispatch reader used by GET /api/dispatch.
func WithDispatchReader(dr DispatchReader) Option {
	return func(s *Server) { s.dispatch = dr }
}

// WithSettings wires the settings service used by GET /api/settings and PUT /api/settings/{file}.
func WithSettings(ss SettingsService) Option {
	return func(s *Server) { s.settings = ss }
}

// WithFormulaResolver wires the static-config (agents.json) formula resolver used by the
// /form and /sling routes (nil ⇒ those routes 500 — never a read-model fallback). #455.
func WithFormulaResolver(fr FormulaResolver) Option {
	return func(s *Server) { s.formula = fr }
}

// WithPrototypes wires the prototype server used by GET /api/prototypes and GET /proto/{id}/...
func WithPrototypes(p Prototypes) Option {
	return func(s *Server) { s.proto = p }
}

// WithTailer wires the #500 session-snapshot reader used by the agent-detail route.
func WithTailer(t Tailer) Option {
	return func(s *Server) { s.tailer = t }
}

// WithMailer wires the #500 operator-mail sender used by the agent-mail route.
func WithMailer(m MailSender) Option {
	return func(s *Server) { s.mailer = m }
}

// WithFormulaStore wires the #502 live formula store used by the /api/formulas routes.
func WithFormulaStore(fs FormulaStore) Option {
	return func(s *Server) { s.fstore = fs }
}

// WithGenerator wires the #502 Generate-All job runner used by the /api/factory/generate routes.
func WithGenerator(g Generator) Option {
	return func(s *Server) { s.generator = g }
}

// WithValidator wires the #502 save-time af-validate gate used by PUT /api/formulas/{name}.
func WithValidator(v Validator) Option {
	return func(s *Server) { s.validator = v }
}

// WithTelemetry wires the #580 telemetry read projection used by the three GET /api/telemetry routes.
func WithTelemetry(t Telemetry) Option {
	return func(s *Server) { s.telemetry = t }
}

// WithDecisions wires the #822 decisions relay used by GET /api/decisions and its two POSTs.
func WithDecisions(d Decisions) Option {
	return func(s *Server) { s.decisions = d }
}

// WithRoot records the resolved factory root this console serves. It is surfaced via GET /healthz
// so an operator — or an automated probe — can see WHICH factory the console resolved to, making
// a wrong-but-valid root visible rather than silent.
func WithRoot(root string) Option {
	return func(s *Server) { s.root = root }
}

// New builds a Server. mut/reader are the exec wrapper + read-model (or fakes in tests);
// static is the embedded Floor view handler (may be nil in API-only tests).
func New(mut Mutator, reader Assembler, static http.Handler, opts ...Option) *Server {
	s := &Server{
		mut:      mut,
		reader:   reader,
		static:   static,
		bindAddr: "127.0.0.1:0",
		loopback: true,
		token:    mintToken(),
	}
	for _, o := range opts {
		o(s)
	}
	s.routes()
	return s
}

// Token returns the session token (printed at startup so an operator can authenticate when
// the surface is reached over a non-loopback forward).
func (s *Server) Token() string { return s.token }

// Handler exposes the mux for httptest-based tests.
func (s *Server) Handler() http.Handler { return s.mux }

func (s *Server) routes() {
	s.mux = http.NewServeMux()
	s.mux.HandleFunc("GET /healthz", s.handleHealthz)
	s.mux.HandleFunc("GET /api/agents", s.handleAgents)
	s.mux.HandleFunc("GET /api/agents/{name}/form", s.handleAgentForm)
	s.mux.HandleFunc("POST /api/factory/up", s.handleFactoryUp)
	s.mux.HandleFunc("POST /api/factory/down", s.handleFactoryDown)
	s.mux.HandleFunc("POST /api/agents/{name}/down", s.handleAgentDown)
	s.mux.HandleFunc("POST /api/agents/{name}/up", s.handleAgentUp)
	s.mux.HandleFunc("POST /api/agents/{name}/sling", s.handleAgentSling)
	s.mux.HandleFunc("GET /api/agents/{name}/detail", s.handleAgentDetail)
	s.mux.HandleFunc("POST /api/agents/{name}/mail", s.handleAgentMail)
	s.mux.HandleFunc("GET /api/dispatch", s.handleDispatch)
	s.mux.HandleFunc("GET /api/settings", s.handleSettings)
	s.mux.HandleFunc("PUT /api/settings/{file}", s.handleSettingsWrite)
	// #502 Phase 3 — formula store + Generate-All, registered with Convention A (always registered;
	// each handler nil-checks its seam and 500s when unwired). Convention A — not the proto
	// Convention B below — keeps an unwired seam a named 500: a Convention-B route would be ABSENT
	// when its seam is nil, and the request would get an unnamed error instead.
	s.mux.HandleFunc("GET /api/formulas", s.handleFormulasList)
	s.mux.HandleFunc("GET /api/formulas/{name}", s.handleFormulaGet)
	s.mux.HandleFunc("PUT /api/formulas/{name}", s.handleFormulaPut)
	s.mux.HandleFunc("POST /api/factory/generate", s.handleGeneratePost)
	s.mux.HandleFunc("GET /api/factory/generate", s.handleGenerateGet)
	// #580 — the telemetry read surface, registered with Convention A for the same reason.
	// This surface has the strongest seam-nil temptation yet ("telemetry is not
	// installed, so don't mount the routes"), and yielding to it would 404 the not-installed state —
	// indistinguishable from a typo'd URL, which is exactly the blank failure this feature exists to
	// replace with a named one.
	s.mux.HandleFunc("GET /api/telemetry", s.handleTelemetry)
	s.mux.HandleFunc("GET /api/telemetry/report", s.handleTelemetryReport)
	s.mux.HandleFunc("GET /api/telemetry/usage", s.handleTelemetryUsage)
	s.mux.HandleFunc("GET /api/decisions", s.handleDecisions)
	s.mux.HandleFunc("POST /api/decisions/{id}/answer", s.handleDecisionAnswer)
	s.mux.HandleFunc("POST /api/decisions/{id}/rephrase", s.handleDecisionRephrase)
	s.mux.HandleFunc("POST /api/prototypes/{id}/feedback", s.handleFeedback)
	if s.proto != nil {
		// Enumeration (read) + traversal-contained on-disk static serving. The static subtree
		// is mounted under StripPrefix so the proto handler receives "{id}/{asset}".
		s.mux.HandleFunc("GET /api/prototypes", s.handlePrototypes)
		s.mux.Handle("GET /proto/", http.StripPrefix("/proto/", s.proto))
	}
	if s.static != nil {
		// The CSP lands on the served HTML document ONLY — never on the API JSON responses
		// (write() sets no CSP). The /proto/ mount is deliberately NOT wrapped: prototype
		// HTML is operator-authored local content already neutralised by the iframe `sandbox`
		// attribute — a recorded exclusion, not an oversight.
		s.mux.Handle("/", withDocumentCSP(s.static))
	}
}

// cspPolicy is the restrictive document Content-Security-Policy. The 'unsafe-inline' in
// style-src is LOAD-BEARING: index.html carries inline style="" attributes. The Google-Fonts
// @import in variables.css is intentionally left to fall back to the declared offline stacks
// rather than allowlisting a font CDN, matching variables.css's own offline-fallback comment.
const cspPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'"

// editorCSPPolicy is the document policy for the /formula-editor/ subtree ONLY (#534). The
// transplanted formula editor is the APPROVED prototype verbatim, and the approved screens carry
// their behavior in inline <script> blocks — the shell policy's bare script-src 'self' would leave
// them rendered but dead. Enabling inline execution is CONTAINED here the way the /proto/ mount's
// exclusion is recorded: the subtree holds nothing but the signed artifact plus its one declared
// data seam, and web/internal/web/reconstruct_test.go byte-pins all of it in CI, so "inline scripts
// in this subtree" and "the approved bytes" are the same set. The shell document keeps cspPolicy.
const editorCSPPolicy = "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'"

// maxWriteBody caps a write request body AT THE HANDLER, mirroring the formula store's
// 1 MiB maxBodyLen (web/internal/formulas/store.go). Wrapping r.Body in http.MaxBytesReader
// before decode makes an oversized PUT/POST fail during Read — refused before it is buffered
// into memory — rather than only after the store's post-decode cap.
const maxWriteBody = 1 << 20

// withDocumentCSP wraps the HTML document handler so the CSP header is set on document responses
// (set before the wrapped handler writes its status, so it sticks). Documents under
// /formula-editor/ carry editorCSPPolicy (the transplanted prototype's inline scripts must run —
// see the policy's containment note); every other document keeps the strict shell policy.
func withDocumentCSP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/formula-editor/") {
			w.Header().Set("Content-Security-Policy", editorCSPPolicy)
		} else {
			w.Header().Set("Content-Security-Policy", cspPolicy)
		}
		next.ServeHTTP(w, r)
	})
}

// Listen binds addr, or the configured address (127.0.0.1:0 by default) when addr is empty, starts
// serving in a goroutine, and returns the listener so callers can read the ephemeral Addr(). A given
// addr is applied through WithBind first so the token requirement follows the address actually bound.
func (s *Server) Listen(addr string) (net.Listener, error) {
	if addr != "" {
		WithBind(addr)(s)
	}
	ln, err := net.Listen("tcp", s.bindAddr)
	if err != nil {
		return nil, err
	}
	srv := &http.Server{Handler: s.mux}
	go func() { _ = srv.Serve(ln) }()
	return ln, nil
}

// ---- security gates ----

// guard enforces auth (always when !loopback) and, for state-changing requests, the CSRF
// Origin allowlist. It writes the rejection envelope and returns false when the request is denied.
func (s *Server) guard(w http.ResponseWriter, r *http.Request, stateChanging bool) bool {
	if !s.authOK(r) {
		s.write(w, http.StatusUnauthorized, Envelope{OK: false, Message: "authentication required"})
		return false
	}
	if stateChanging && !originOK(r) {
		s.write(w, http.StatusForbidden, Envelope{OK: false, Message: "forbidden origin"})
		return false
	}
	return true
}

// authOK is satisfied automatically on pure loopback (token optional). When the effective bind
// is not loopback, a valid session token is mandatory (verified in constant time).
func (s *Server) authOK(r *http.Request) bool {
	if s.loopback {
		return true
	}
	tok := bearerToken(r)
	if tok == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.token)) == 1
}

// originOK is the loopback CSRF allowlist: the request's Origin (or, if absent, its Host) must
// resolve to a loopback hostname. A cross-site attacker's Origin (their own domain) is rejected.
func originOK(r *http.Request) bool {
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil {
			return false
		}
		return hostnameIsLoopback(u.Hostname())
	}
	// No Origin header (e.g. a non-browser client): fall back to the Host header.
	return hostIsLoopback(r.Host)
}

func bearerToken(r *http.Request) string {
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		return strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
	}
	return r.Header.Get("X-AF-Token")
}

func hostIsLoopback(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	return hostnameIsLoopback(host)
}

func hostnameIsLoopback(host string) bool {
	switch host {
	case "127.0.0.1", "localhost", "::1":
		return true
	}
	if ip := net.ParseIP(host); ip != nil {
		return ip.IsLoopback()
	}
	return false
}

// ---- handlers ----

// handleHealthz is the unauthenticated loopback liveness probe used by the web module's rendezvous
// (web/internal/rendezvous) to decide whether an already-running server may be reused instead of
// starting a duplicate. It is deliberately NOT behind guard: it reveals nothing sensitive and must
// answer even when the bind is non-loopback so the loopback probe never blocks on auth — mirroring
// mcpstore's unauthenticated /health (lifecycle.go:268-277).
//
// It also carries the resolved factory root and the build under data: an operator (or an automated
// check) can see WHICH factory the console resolved to, and a newer launcher reads both from the body
// to decide whether this console is an older build of the same factory that it may replace. They
// sit under Data (json:"data,omitempty") so the bare {ok:true} liveness contract is preserved.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	s.write(w, http.StatusOK, Envelope{OK: true, Data: map[string]string{"root": s.root, "build": s.build}})
}

func (s *Server) handleAgents(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	views, err := s.reader.Assemble(r.Context())
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: views})
}

// handleDispatch (read) returns the dispatcher's running state and the dispatched issues/PRs from
// `af dispatch status --json`. af-core already computes dispatcher + per-agent liveness, so
// the view surfaces those directly. A read failure (e.g. the {"state":"error"} envelope) is a 502.
func (s *Server) handleDispatch(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.dispatch == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "dispatch reader not configured"})
		return
	}
	view, err := s.dispatch.Status(r.Context())
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: view})
}

// handleSettings (read) returns every config file's disposition and, where the tier allows it, its
// document: raw bytes for the secret-free files (dispatch/startup/messaging/statusline, plus
// read-only factory), a secret-free summary of the agent roster, model-profile NAMES for the picker,
// and the running af binary's schema fingerprint. Nothing is redacted here — the config package
// chooses one pipeline per file so a secret has no path to this layer to be redacted from.
func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.settings == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "settings service not configured"})
		return
	}
	view, err := s.settings.Read(r.Context())
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: view})
}

// settingsIfContentHashHeader carries the fingerprint the console read for {file}, turning the PUT
// into a compare-and-set. A HEADER rather than a wrapper field around the document, because the
// request body is contractually the complete config document, byte for byte, all the way to af's
// stdin — wrapping it would reintroduce a web-module-declared shape on the exact path this phase
// exists to keep opaque.
const settingsIfContentHashHeader = "X-AF-If-Content-Hash"

// handleSettingsWrite (state-changing) persists an edited config file. {file} is a tier-table noun;
// which nouns are writable is the config package's decision, and a refusal carries that table's
// recorded reason. The raw request body IS the complete edited config document — it is fed straight
// to `af config <file> set` on stdin: the web module never decodes it into a typed struct nor
// re-implements validation. af-core validates (struct + cross-file) and writes atomically; on a
// non-zero exit its friendly per-field message is surfaced as the validation error.
func (s *Server) handleSettingsWrite(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.settings == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "settings service not configured"})
		return
	}
	file := r.PathValue("file")
	// Cap the body before it is buffered, exactly as the formula PUT and generate POST do. The
	// MaxBytesReader error surfaces through the io.ReadAll arm below as a 400 — it writes no status
	// of its own — which keeps this handler's "4xx, never 5xx" contract without inventing a 413 the
	// rest of this file does not use.
	r.Body = http.MaxBytesReader(w, r.Body, maxWriteBody)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: "could not read request body"})
		return
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: "empty settings body: send the complete edited config as JSON"})
		return
	}
	ifContentHash := r.Header.Get(settingsIfContentHashHeader)
	res, err := s.settings.Write(r.Context(), file, body, ifContentHash)
	switch {
	case err == nil:
		// Metadata-only audit breadcrumb, mirroring the formula-write handler: an operator surprised
		// by a settings change has only this line to attribute it, so it is emitted on the success
		// path ONLY — a line for a write that did not happen would make the trail worse than none.
		// No document bytes are logged.
		//
		// Two honesty notes, because both fields mean something narrower than a bare name would.
		// precondition= is the PRECONDITION THE REQUEST CARRIED ("-" when it carried none) — not the
		// file's previous content, which this layer never reads. The formula-write line at the bottom
		// of this file logs the ACTUAL prior content under sha256_before=, so the two lines carry
		// DISTINCT field names and a grep of `audit:` no longer conflates them. sha256_after digests
		// the SUBMITTED document, which is what this layer saw — af-core re-indents and injects
		// defaults, so the resulting file's digest is its own to report.
		log.Printf("audit: settings write file=%s bytes=%d precondition=%s sha256_after=%s",
			file, len(body), orDash(ifContentHash), hashHex(body))
		s.write(w, http.StatusOK, Envelope{OK: true, Message: "settings saved", Data: map[string]int{"exit_code": res.ExitCode}})
	case errors.Is(err, config.ErrNotWritable), errors.Is(err, config.ErrBadPrecondition):
		// A read-only / unknown file, or a precondition header that is not a digest: both are
		// malformed requests. ErrNotWritable's message carries the tier row's reason.
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
	case errors.Is(err, config.ErrHashMismatch):
		// The file changed between the read and this write. Nothing was written. It is checked BEFORE
		// the generic non-zero-exit arm below, because af signals a failed precondition with the same
		// exit code as a validation rejection — order is what makes this a 409 and not a 422.
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: err.Error()})
	case errors.Is(err, config.ErrAfTooOld):
		// The af binary on PATH is too old to process this write — it rejected the forwarded
		// --if-content-hash flag it does not register. The operator's document is fine; the local
		// binary is stale. Like the ErrHashMismatch arm, this MUST precede the non-zero-exit arm below:
		// an af-too-old failure also exits non-zero, so placing it after would mis-map it to a 422 "did
		// not validate" — a false statement about a fine document. 502 is the honest code: the same
		// infrastructure arm as an af that could not run at all.
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
	case res.ExitCode != 0:
		// af ran and rejected the config (struct/cross-file validation): a non-zero child exit. The
		// friendly per-field message af printed to stderr is embedded in err. 422 = did not validate.
		s.write(w, http.StatusUnprocessableEntity, Envelope{OK: false, Message: err.Error()})
	default:
		// The af command could not run at all (e.g. not on PATH) — an upstream/infrastructure
		// failure, not a validation failure. Still surface the message so the operator isn't blind.
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
	}
}

func (s *Server) handleFactoryUp(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	res, err := s.mut.Up(r.Context())
	s.writeMutation(w, "factory started", res, err)
}

func (s *Server) handleFactoryDown(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	body := decodeDownBody(r)
	if body.Reset && !body.Confirm {
		s.write(w, http.StatusUnprocessableEntity, Envelope{OK: false, Message: "reset requires confirm:true"})
		return
	}
	res, err := s.mut.DownFactory(r.Context(), body.Reset)
	s.writeMutation(w, "factory shutting down", res, err)
}

func (s *Server) handleAgentDown(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	name := r.PathValue("name")
	body := decodeDownBody(r)
	if body.Reset && !body.Confirm {
		s.write(w, http.StatusUnprocessableEntity, Envelope{OK: false, Message: "reset requires confirm:true"})
		return
	}
	res, err := s.mut.DownAgent(r.Context(), name, body.Reset)
	s.writeMutation(w, "agent stopping", res, err)
}

func (s *Server) handleAgentUp(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	name := r.PathValue("name")
	// The start outlives the request: a closed page must not kill af up between creating the
	// session and telling the agent to resume. The budget still frees the agent's lock if a start
	// hangs.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), agentStartBudget)
	defer cancel()
	res, err := s.mut.UpAgent(ctx, name)
	s.writeStart(w, name, res, err, ctx.Err())
}

type downBody struct {
	Reset   bool `json:"reset"`
	Confirm bool `json:"confirm"`
}

func decodeDownBody(r *http.Request) downBody {
	var b downBody
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&b) // empty/invalid body ⇒ zero value (no reset)
	}
	return b
}

// handleAgentForm (read) returns the user-providable form schema for an idle agent's configured
// formula. It resolves {name} → formula via the agent's DECLARED agents.json config (#455), then
// the form reader filters out the auto-sourced (identity-bearing) vars and orders required-first.
func (s *Server) handleAgentForm(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	name := r.PathValue("name")
	formula, ok := s.resolveFormula(r.Context(), w, name)
	if !ok {
		return
	}
	schema, err := s.form.Read(r.Context(), formula)
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: schema})
}

// handleAgentSling (state-changing) dispatches a task to an agent, emitting the byte-identical
// `af sling --agent <name> --reset --var k=v … -- <task>` argv (one --var per field, the task as
// the positional after a `--` terminator) through the exec wrapper. The body is the structured
// {task, vars} shape: `task` is the operator's primary text (value-validated in the wrapper, never
// key-checked), and every `vars` key is validated against the formula's user-providable field set
// first — an unknown vars key (e.g. an auto-sourced var) is refused with 400 and Sling is never invoked.
func (s *Server) handleAgentSling(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	name := r.PathValue("name")
	task, vars, ok := decodeSlingBody(r)
	if !ok {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: `invalid sling body: expected {"task":"…","vars":{field:value}} with string vars values`})
		return
	}
	formula, ok := s.resolveFormula(r.Context(), w, name)
	if !ok {
		return
	}
	schema, err := s.form.Read(r.Context(), formula)
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	// Reject any VARS key that is not a user-providable field of this formula. Written as a
	// direct 400 (writeMutation's isValidationErr would not recognise this message and would
	// mis-map it to 502). The task is the positional argument — value-validated by validateTask in
	// the wrapper, NEVER key-checked here (it does not appear in schema.FieldNames()).
	allowed := schema.FieldNames()
	for k := range vars {
		if !allowed[k] {
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: "field " + k + " is not a user-providable variable of formula " + formula})
			return
		}
	}
	res, err := s.mut.Sling(r.Context(), name, task, vars)
	// Honest success copy: sling is fire-and-forget — the agent appears on the Floor shortly.
	s.writeMutation(w, "sling dispatched — the agent will appear on the Floor shortly", res, err)
}

// resolveFormula finds the agent's DECLARED formula from static config (agents.json) via the
// FormulaResolver seam (#455). It must NEVER read the live-status read-model (s.reader): the
// read-model's AgentView.Formula is the RUNNING (bead-derived) formula, so resolving the Sling
// form from it leaked an unrelated agent's most-recent formula. It writes the appropriate error
// envelope (500 if no form reader / no resolver is configured, 502 on a read failure, 404 if the
// agent is unknown, 422 if it has no configured formula) and returns ok=false in those cases.
func (s *Server) resolveFormula(ctx context.Context, w http.ResponseWriter, name string) (string, bool) {
	if s.form == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "form reader not configured"})
		return "", false
	}
	if s.formula == nil { // #455: parity with handleSettings; MUST NOT fall back to the read-model (re-introduces the bug)
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "formula resolver not configured"})
		return "", false
	}
	formula, found, err := s.formula.AgentFormula(ctx, name) // declared agents.json formula; replaces the former read-model lookup + .Formula loop
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()}) // 502 — dynamic, same shape as before
		return "", false
	}
	if !found {
		s.write(w, http.StatusNotFound, Envelope{OK: false, Message: "agent " + name + " not found"}) // 404
		return "", false
	}
	if formula == "" {
		s.write(w, http.StatusUnprocessableEntity, Envelope{OK: false, Message: "agent " + name + " has no configured formula"}) // 422
		return "", false
	}
	return formula, true
}

// DetailView is the per-agent detail payload (#500). Agent embeds readmodel.AgentView VERBATIM
// — every key it declares, never a fork (#455). DeclaredFormula is the agents.json formula,
// carried as a SEPARATE, distinctly-labelled field from Agent.Formula (the RUNNING formula). Tail
// is the honest session snapshot.
type DetailView struct {
	Agent           readmodel.AgentView `json:"agent"`
	DeclaredFormula string              `json:"declared_formula"`
	Tail            readmodel.TailView  `json:"tail"`
}

// handleAgentDetail (read) returns the honest per-agent detail projection: the read-model
// AgentView, the DECLARED (agents.json) formula, and a read-only tmux session snapshot. Membership
// is the read-model's decision (unknown ⇒ 404); the FormulaResolver only ANNOTATES declared_formula
// and never 404s (a race-window unresolved formula is carried honestly as ""). The tail output is
// passed through WITHOUT being logged anywhere (sessions print secrets), and the
// response is Cache-Control: no-store, since the snapshot is secret-bearing.
func (s *Server) handleAgentDetail(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.tailer == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "tailer not configured"})
		return
	}
	name := r.PathValue("name")
	views, err := s.reader.Assemble(r.Context())
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	agent, found := findAgentView(views, name)
	if !found {
		s.write(w, http.StatusNotFound, Envelope{OK: false, Message: "agent " + name + " not found"})
		return
	}

	// declared_formula annotates from static config; a nil resolver, an unknown agent, or an empty
	// formula all carry "" honestly (the 404 decision already belongs to read-model membership above).
	declared := ""
	if s.formula != nil {
		if f, ok, ferr := s.formula.AgentFormula(r.Context(), name); ferr == nil && ok {
			declared = f
		}
	}

	lines := clampLines(r.URL.Query().Get("lines"))
	tail, err := s.tailer.Tail(r.Context(), name, lines)
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	s.write(w, http.StatusOK, Envelope{OK: true, Data: DetailView{Agent: agent, DeclaredFormula: declared, Tail: tail}})
}

// handleAgentMail (state-changing) queues operator mail to an agent's mailbox. Flow:
// guard → nil-seam 500 → decode → name shape/membership 404 → content validation (direct 400 with
// the friendly copy) → MailSend (502 on failure) → 200 with the honest async copy. Content
// validation lives HERE (not only in the wrapper) because a fake MailSender never rejects, and
// writeMutation/isValidationErr would mis-map these messages to 502.
func (s *Server) handleAgentMail(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.mailer == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "mail sender not configured"})
		return
	}
	name := r.PathValue("name")
	subject, body, ok := decodeMailBody(r)
	if !ok {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: `invalid mail body: expected {"subject":"…","body":"…"}`})
		return
	}

	// Name shape + read-model membership both resolve to the same honest 404 (an invalid name can
	// never be a member). Trimming mirrors Wrapper.MailSend's trimAgent so the check agrees with exec.
	trimmed := strings.TrimRight(strings.TrimSpace(name), "/")
	if verr := exec.ValidateAgentName(trimmed); verr != nil {
		s.write(w, http.StatusNotFound, Envelope{OK: false, Message: "agent " + name + " not found"})
		return
	}
	views, err := s.reader.Assemble(r.Context())
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	if _, member := findAgentView(views, trimmed); !member {
		s.write(w, http.StatusNotFound, Envelope{OK: false, Message: "agent " + name + " not found"})
		return
	}

	if msg, valid := validateMailContent(subject, body); !valid {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: msg})
		return
	}

	res, err := s.mailer.MailSend(r.Context(), trimmed, subject, body)
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Message: "Mail queued for " + trimmed + " — delivery is asynchronous", Data: map[string]int{"exit_code": res.ExitCode}})
}

// findAgentView returns the AgentView whose Name matches name (exact), and whether it was found.
// It is the read-model membership oracle shared by the detail and mail handlers.
func findAgentView(views []readmodel.AgentView, name string) (readmodel.AgentView, bool) {
	for _, v := range views {
		if v.Name == name {
			return v, true
		}
	}
	return readmodel.AgentView{}, false
}

// clampLines maps the ?lines= query to a snapshot line count. It NEVER errors:
// absent/non-numeric ⇒ the default 120; out-of-range ⇒ clamped to [1,500]. The clamped value is
// what the handler passes to Tail and what the response's tail.lines reports.
func clampLines(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 120
	}
	if n < 1 {
		return 1
	}
	if n > 500 {
		return 500
	}
	return n
}

// mailBody is the composer POST shape.
type mailBody struct {
	Subject string `json:"subject"`
	Body    string `json:"body"`
}

// decodeMailBody decodes {subject, body}. A missing/empty body decodes to empty strings (the
// content validation then rejects them as required); a malformed body ⇒ ok=false for a 400.
func decodeMailBody(r *http.Request) (subject, body string, ok bool) {
	if r.Body == nil {
		return "", "", true
	}
	var b mailBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		if errors.Is(err, io.EOF) {
			return "", "", true
		}
		return "", "", false
	}
	return b.Subject, b.Body, true
}

// validateMailContent applies friendly error copy and the ≤200/≤10000 rune caps at the handler
// level. It is at least as strict as Wrapper.MailSend's
// pre-exec validation, so anything it accepts the wrapper also accepts (no content path can slip to
// a 502). Subject: single-line, no C0 controls except tab. Body: multi-line (newline + tab allowed).
func validateMailContent(subject, body string) (msg string, valid bool) {
	if strings.TrimSpace(subject) == "" {
		return "subject is required", false
	}
	if utf8.RuneCountInString(subject) > 200 {
		return "subject too long (max 200 characters)", false
	}
	for _, r := range subject {
		if r == '\n' || r == '\r' || (r < 0x20 && r != '\t') || r == 0x7f {
			return "subject cannot contain control characters", false
		}
	}
	if strings.TrimSpace(body) == "" {
		return "message body is required", false
	}
	if utf8.RuneCountInString(body) > 10000 {
		return "message body too long (max 10000 characters)", false
	}
	for _, r := range body {
		if r == '\r' || (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f {
			return "message body cannot contain control characters other than newline and tab", false
		}
	}
	return "", true
}

// slingBody is the structured POST body of a sling request: the operator's positional task plus the
// remaining user-providable fields as vars. `task` binds to the formula's effective field
// (Schema.Primary) as the af-sling positional; each `vars` entry travels as one --var (#440).
type slingBody struct {
	Task string            `json:"task"`
	Vars map[string]string `json:"vars"`
}

// decodeSlingBody decodes the {"task":"…","vars":{…}} JSON body of a sling request. A missing/empty
// body decodes to an empty task and no vars. A malformed body (not an object, or a vars value that
// is not a string) returns ok=false so the handler can answer 400.
func decodeSlingBody(r *http.Request) (task string, vars map[string]string, ok bool) {
	if r.Body == nil {
		return "", map[string]string{}, true
	}
	var body slingBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		if errors.Is(err, io.EOF) { // empty body ⇒ empty task, no vars
			return "", map[string]string{}, true
		}
		return "", nil, false
	}
	if body.Vars == nil { // {"task":"…"} with no vars key ⇒ empty map, not nil
		body.Vars = map[string]string{}
	}
	return body.Task, body.Vars, true
}

// handlePrototypes (read) returns the enumerated, servable prototype dirs. Each entry is
// annotated with feedback_open — whether an open GATE decision waits on that prototype's servable
// iteration — so the UI can disable the feedback panel honestly when feedback is not currently open.
// Enumeration is graceful: no .designs/ yet ⇒ an empty list, never a 502.
func (s *Server) handlePrototypes(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.proto == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "prototype server not configured"})
		return
	}
	list := s.proto.List()
	if s.decisions != nil && len(list) > 0 {
		// One ledger read, reused across every prototype. A read failure degrades honestly to "not
		// open" for all rather than failing the whole enumeration.
		ctx, cancel := context.WithTimeout(r.Context(), decisionsListBudget)
		raw, err := s.decisions.List(ctx)
		cancel()
		if err == nil {
			for i := range list {
				_, list[i].FeedbackOpen = feedback.OpenGate(raw, list[i].ID, list[i].Version)
			}
		}
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: list})
}

type feedbackBody struct {
	Decision string `json:"decision"`
	Notes    string `json:"notes"`
}

const feedbackNotOpen = "feedback not currently open for this prototype"

// handleFeedback (state-changing) records the panel's answer on the prototype's open GATE decision,
// exactly as the Decisions page's answer route does. It writes no file: the supervisor renders the
// form from the recorded answer and commits it on the design agent's branch.
func (s *Server) handleFeedback(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.decisions == nil || s.proto == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "decisions relay or prototype server not configured"})
		return
	}
	var body feedbackBody
	if !decodeStrict(w, r, &body) {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: `invalid body: expected {"decision":"APPROVED" or "","notes":"…"}`})
		return
	}
	// The panel has no Reject door; mapping a REJECTED onto "changes" would silently turn a halt
	// into an iteration.
	if body.Decision != "" && body.Decision != "APPROVED" {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: "decision must be APPROVED or empty"})
		return
	}
	if body.Notes != "" {
		if err := exec.ValidateDecisionText("notes", body.Notes); err != nil {
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
			return
		}
	}
	protoID := r.PathValue("id")
	version, listed := 0, false
	for _, p := range s.proto.List() {
		if p.ID == protoID {
			version, listed = p.Version, true
			break
		}
	}
	if !listed {
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: feedbackNotOpen})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), decisionsListBudget)
	raw, err := s.decisions.List(ctx)
	cancel()
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	id, open := feedback.OpenGate(raw, protoID, version)
	if !open {
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: feedbackNotOpen})
		return
	}
	choice, note := feedback.AnswerArgs(feedback.Input{Decision: body.Decision, Notes: body.Notes})
	res, err := s.decisions.Answer(r.Context(), id, choice, note)
	s.writeDecisionOutcome(w, "answer", res, err)
	log.Printf("audit: decision answer id=%s prototype=%s", id, protoID)
}

// ---- #502 formula store + Generate-All handlers ----

// formulaRow is one entry of the GET /api/formulas list. formulas.Entry carries only Name+ReadOnly,
// so the list handler Reads each file to obtain the bytes and computes a content sha256 (the CAS
// base a subsequent save re-derives). Full-text list is a deliberate 29-file-scale choice (design L206).
type formulaRow struct {
	Name     string `json:"name"`
	Text     string `json:"text"`
	SHA256   string `json:"sha256"`
	ReadOnly bool   `json:"read_only"`
}

// handleFormulasList (read) returns every store formula with its text and content sha256. A store
// listing failure is a 502 honest error (never an empty "no formulas"); a per-file read that vanishes
// mid-list is skipped rather than failing the whole enumeration.
//
// A read-only entry is NOT a vanished one. List flags a filename that fails nameRE as ReadOnly, and
// Read applies the same name rung, so it returns ErrInvalidName for exactly those entries. Skipping
// them would omit the file from the roster entirely — the operator could not see it exists — and
// formulaRow.ReadOnly could never be true, making the whole read-only-listing path dead code. They are
// listed with the text omitted: "listed but never editable" (design-doc.md:171, :334).
func (s *Server) handleFormulasList(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.fstore == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "formula store not configured"})
		return
	}
	entries, err := s.fstore.List()
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	rows := make([]formulaRow, 0, len(entries))
	for _, e := range entries {
		text, rerr := s.fstore.Read(e.Name)
		switch {
		case rerr == nil:
			rows = append(rows, formulaRow{Name: e.Name, Text: string(text), SHA256: hashHex(text), ReadOnly: e.ReadOnly})
		case errors.Is(rerr, formulas.ErrInvalidName):
			// Never editable, so no text and no sha256: a hash the client could hand back as a CAS
			// base_sha256 would be a hash for a name Write refuses anyway.
			rows = append(rows, formulaRow{Name: e.Name, ReadOnly: true})
		default:
			continue // a mid-list vanish is skipped, not a 502 for the whole roster
		}
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: map[string]any{"formulas": rows}})
}

// handleFormulaGet (read) returns one formula's text and content sha256. It maps the store's
// name/containment rungs the same way the PUT path does: ErrNotFound→404, ErrInvalidName→400.
func (s *Server) handleFormulaGet(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.fstore == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "formula store not configured"})
		return
	}
	name := r.PathValue("name")
	text, err := s.fstore.Read(name)
	if err != nil {
		switch {
		case errors.Is(err, formulas.ErrNotFound):
			s.write(w, http.StatusNotFound, Envelope{OK: false, Message: err.Error()})
		case errors.Is(err, formulas.ErrInvalidName):
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
		default:
			s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		}
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: formulaRow{Name: name, Text: string(text), SHA256: hashHex(text)}})
}

// formulaPutBody is the PUT body: the complete edited formula text plus the CAS precondition. An empty
// base_sha256 means create-only (the file must not already exist).
type formulaPutBody struct {
	Text       string `json:"text"`
	BaseSHA256 string `json:"base_sha256"`
}

// handleFormulaPut is the save path: guard → nil-seam 500 → decode → 503 if a regeneration is in
// flight (validate can't run mid-rebuild) → save-time af-validate
// (422 on a rejecting verdict body — never the exit code; 502 on a process/parse failure) → store CAS
// write with the sentinel→status map → metadata-only audit line → 200. 422 and 503 are written
// directly via s.write (writeMutation has no such case).
func (s *Server) handleFormulaPut(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.fstore == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "formula store not configured"})
		return
	}
	if s.validator == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "validator not configured"})
		return
	}
	name := r.PathValue("name")
	r.Body = http.MaxBytesReader(w, r.Body, maxWriteBody)
	var body formulaPutBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: `invalid body: expected {"text":"…","base_sha256":"…"}`})
		return
	}

	// A regeneration reinstalls the af binary mid-flight, so save-validation cannot run reliably while
	// one is in progress (design Risk: af unavailable mid-generate → 503). The generator seam is
	// OPTIONAL for the PUT path — a nil generator is treated as "not running".
	if s.generator != nil {
		if st, err := s.generator.Status(); err == nil && st.Running {
			s.write(w, http.StatusServiceUnavailable, Envelope{OK: false, Message: "factory is regenerating — retry"})
			return
		}
	}

	// Save-time engine-of-record gate. A non-nil error or non-zero exit is a PROCESS failure (af could
	// not produce a verdict) → 502; a well-formed verdict with ok:false is a rejection → 422 carrying
	// the findings. The verdict decision is BODY-driven — `af formula validate` exits 0 even on reject.
	res, verr := s.validator.FormulaValidate(r.Context(), []byte(body.Text))
	if verr != nil || res.ExitCode != 0 {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: "formula validation could not run"})
		return
	}
	verdict, perr := parseVerdict(res.Stdout)
	if perr != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: "could not parse validation verdict"})
		return
	}
	if !verdict.OK {
		s.write(w, http.StatusUnprocessableEntity, Envelope{OK: false,
			Message: "formula did not validate", Data: map[string]any{"findings": verdict.Findings}})
		return
	}

	// CAS write. Read the current on-disk content first for the audit line's before-hash (best effort:
	// a missing/unreadable file yields "" — a create).
	beforeHash := ""
	if cur, rerr := s.fstore.Read(name); rerr == nil {
		beforeHash = hashHex(cur)
	}
	if err := s.fstore.Write(name, []byte(body.Text), body.BaseSHA256); err != nil {
		switch {
		case errors.Is(err, formulas.ErrConflict), errors.Is(err, formulas.ErrExists):
			s.write(w, http.StatusConflict, Envelope{OK: false, Message: err.Error()})
		case errors.Is(err, formulas.ErrNotFound):
			s.write(w, http.StatusNotFound, Envelope{OK: false, Message: err.Error()})
		default:
			// ErrInvalidName + the body-fault rungs (ErrTooLarge/ErrNotUTF8/ErrHasNUL/ErrSymlink/
			// ErrOutOfStore) are all client-side faults surfaced with the store's verbatim message.
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
		}
		return
	}
	afterHash := hashHex([]byte(body.Text))
	log.Printf("audit: formula write name=%s bytes=%d sha256_before=%s sha256_after=%s",
		name, len(body.Text), orDash(beforeHash), afterHash)
	s.write(w, http.StatusOK, Envelope{OK: true, Message: "formula saved", Data: map[string]string{"sha256": afterHash}})
}

// handleGeneratePost starts the singleton Generate-All job. confirm:true is required
// (mirrors the reset-requires-confirm 422 precedent); a job already running is ErrBusy→409.
func (s *Server) handleGeneratePost(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.generator == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "generator not configured"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWriteBody)
	var body struct {
		Confirm bool `json:"confirm"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body) // empty/invalid/oversized ⇒ confirm:false ⇒ 422 below
	if !body.Confirm {
		s.write(w, http.StatusUnprocessableEntity, Envelope{OK: false, Message: "generate requires confirm:true"})
		return
	}
	if err := s.generator.Start(r.Context()); err != nil {
		if errors.Is(err, genjob.ErrBusy) {
			s.write(w, http.StatusConflict, Envelope{OK: false, Message: "a factory regeneration is already running"})
			return
		}
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	log.Printf("audit: factory generate started")
	s.write(w, http.StatusOK, Envelope{OK: true, Message: "factory regeneration started"})
}

// handleGenerateGet (read) is the delta-poll: it returns the job Progress from byte offset ?from=N
// (absent/garbled ⇒ 0; the job clamps an over-large offset to EOF). The Progress json tags ARE the
// {state, offset(next), data(log)} contract — it is serialized verbatim, never hand-reshaped.
func (s *Server) handleGenerateGet(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	if s.generator == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "generator not configured"})
		return
	}
	from := int64(0)
	if n, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("from")), 10, 64); err == nil && n > 0 {
		from = n
	}
	prog, err := s.generator.Progress(from)
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: prog})
}

// validateVerdict is the engine-of-record verdict emitted by `af formula validate --json`:
// {ok, findings:[{lamp, message}]}. findings is always a non-nil array; the 422 payload forwards it.
type validateVerdict struct {
	OK       bool `json:"ok"`
	Findings []struct {
		Lamp    string `json:"lamp"`
		Message string `json:"message"`
	} `json:"findings"`
}

func parseVerdict(stdout string) (validateVerdict, error) {
	var v validateVerdict
	err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &v)
	return v, err
}

// hashHex is the content sha256 the CAS base is derived from — the same formula the store uses
// internally (store.go hashHex), re-implemented here because that one is unexported.
func hashHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// ---- #580 telemetry read surface ----
//
// Three read-tier relays of the root CLI's telemetry JSON. The governing rule, and the reason this
// feature exists: degradation is DATA. Every state the CLI can express — recording on with nothing
// installed, a credential that cannot be read, a backend answering on one signal and 404ing on
// another — arrives as HTTP 200 with the verdict in the payload. The Envelope's ok:false form is
// reserved for a failure of the RELAY, where nothing was measured at all.
//
// Three deliberate departures from the neighbouring handlers, each of which would otherwise be
// copied by pattern-matching and each of which would defeat the feature:
//
//   - A nil seam renders a designed payload at 200. Every other Convention-A handler here 500s.
//   - A payload whose own state says "error" is relayed, not converted into a 502.
//   - The relay's failure message is a constant. The exec seam embeds the child's stderr in its
//     error text, and a credential failure names the header there; anything derived from it would
//     travel into a browser.
//
// Each handler sets no-store before any branch can write, because the response is only honest while
// it is fresh, and a header set after the body has begun is silently discarded.
//
// The nil-seam check deliberately precedes filter validation. With no reader wired, no query runs
// whatever the filters say, so the unwired console is the dominant fact and a 400 about a malformed
// filter would report a secondary problem while hiding the primary one.

// telemetryRelayFailed is the single message for every way the relay can fail — spawn error,
// non-zero exit, empty output, unreadable JSON, a deadline, or a state this console does not
// understand. It carries no detail from the underlying error on purpose.
const telemetryRelayFailed = "the telemetry command could not be read; see the console log"

// Per-handler deadlines. Each MUST be at least its backing CLI's own worst case, or a slow-but-
// working read is killed and reported as a transport failure on exactly the paths where a degraded
// verdict is the thing worth having.
//
//   - status: the CLI probes three signals SEQUENTIALLY, each bounded at a 10s ceiling, so its worst
//     case is 30s. (Note the design's scale dimension describes those probes as concurrent; the code
//     is a plain loop, and the code is what runs. Deriving this budget from the prose would give 10s
//     — a third of what is needed.) Plus margin for spawn, config load, and two file reads.
//   - report: a linear scan of local per-agent record files, with no network. The CLI bounds its own
//     read at 4s and then returns what it has as a degraded payload; the design's 5s leaves the
//     spawn margin on top of that.
//   - usage: the CLI holds ONE budget for the whole verb, ceilinged at 10s, and every request it
//     makes derives from that, so the total cannot exceed it. Plus spawn margin.
const (
	telemetryStatusBudget = 35 * time.Second
	telemetryReportBudget = 5 * time.Second
	telemetryUsageBudget  = 15 * time.Second
)

// agentStartBudget is about four times the 70 s of timed waits inside a start, leaving room for
// worktree and store work that has no timer.
const agentStartBudget = 5 * time.Minute

// decisionsListBudget is the only bound on a decisions read: the page keeps one in flight and waits
// for it. af's own issue-store waits are bounded at 30s (mcpstore startWaitTimeout and its HTTP
// client), so 45s lets af report its own failure first and leaves margin for spawn and git work.
const decisionsListBudget = 45 * time.Second

// telemetryFilters reads and validates the usage read's two optional filters.
//
// An empty value means "no filter" and is not validated: a query string cannot distinguish an absent
// parameter from a present-but-empty one, and both shape rules reject the empty string — so
// validating unconditionally would refuse the ordinary unfiltered request. A NON-empty value that
// fails its rule is a client error, and it is the one place on this surface where refusing is the
// honest answer, because nothing was measured and there is no state to report.
//
// The messages come from the validators, which do not quote the value they rejected. That is
// deliberate and it matters more here than at the CLI: this text becomes a field of a JSON payload
// delivered to a browser, so echoing a hostile value would hand an injection attempt a second
// delivery route.
func (s *Server) telemetryFilters(w http.ResponseWriter, r *http.Request) (agent, instance string, ok bool) {
	agent = strings.TrimSpace(r.URL.Query().Get("agent"))
	instance = strings.TrimSpace(r.URL.Query().Get("instance"))

	if agent != "" {
		if err := exec.ValidateTelemetryAgent(agent); err != nil {
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
			return "", "", false
		}
	}
	if instance != "" {
		if err := exec.ValidateTelemetryInstance(instance); err != nil {
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
			return "", "", false
		}
	}
	return agent, instance, true
}

// telemetryReportFilters reads the report's six optional filters under telemetryFilters' rules: an
// empty value is no filter, and a non-empty value that fails its rule is a 400 whose message does not
// quote it. Usage keeps telemetryFilters, so a model, step or range given to it is never read.
func (s *Server) telemetryReportFilters(w http.ResponseWriter, r *http.Request) (exec.TelemetryFilter, bool) {
	agent, instance, ok := s.telemetryFilters(w, r)
	if !ok {
		return exec.TelemetryFilter{}, false
	}
	q := r.URL.Query()
	f := exec.TelemetryFilter{
		Agent:    agent,
		Instance: instance,
		Model:    strings.TrimSpace(q.Get("model")),
		Step:     strings.TrimSpace(q.Get("step")),
		Since:    strings.TrimSpace(q.Get("since")),
		Until:    strings.TrimSpace(q.Get("until")),
	}
	for _, c := range []struct {
		name, value string
		check       func(string) error
	}{
		{"model", f.Model, exec.ValidateTelemetryModel},
		{"step", f.Step, exec.ValidateTelemetryStep},
		{"since", f.Since, exec.ValidateTelemetryInstant},
		{"until", f.Until, exec.ValidateTelemetryInstant},
	} {
		if c.value == "" {
			continue
		}
		if err := c.check(c.value); err != nil {
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: c.name + ": " + err.Error()})
			return exec.TelemetryFilter{}, false
		}
	}
	return f, true
}

const stalePageMessage = "This page is from an earlier build of the console. Reload the page."

// refuseStalePage answers 409 to a telemetry read from a page served by an earlier build: such a page
// sends no X-AF-Build, while the browser still marks the request same-origin. A script client sends
// neither signal and is served. 409 because the old page renders a 400 as a filter error and a 401 as
// the token prompt, but prints any other refusal's message.
func (s *Server) refuseStalePage(w http.ResponseWriter, r *http.Request) bool {
	if len(r.Header.Values("X-AF-Build")) > 0 || !sameOriginRequest(r) {
		return false
	}
	s.write(w, http.StatusConflict, Envelope{OK: false, Message: stalePageMessage})
	return true
}

// sameOriginRequest compares the Referer against Host, not the bind address, because behind an SSH
// forward only Host carries the origin the page was loaded from.
func sameOriginRequest(r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return true
	}
	ref := r.Header.Get("Referer")
	if ref == "" {
		return false
	}
	u, err := url.Parse(ref)
	return err == nil && u.Host != "" && strings.EqualFold(u.Host, r.Host)
}

// telemetryRelay writes the outcome of one relay: the CLI's own bytes at 200, or a transport error.
func (s *Server) telemetryRelay(w http.ResponseWriter, raw json.RawMessage, err error) {
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: telemetryRelayFailed})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: raw})
}

// handleTelemetry relays `af telemetry status --json`: the install / recording / backend axes, with
// a header COUNT and never a header identity.
func (s *Server) handleTelemetry(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.refuseStalePage(w, r) {
		return
	}
	if s.telemetry == nil {
		s.write(w, http.StatusOK, Envelope{OK: true, Data: telemetryview.NotInstalledStatus()})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), telemetryStatusBudget)
	defer cancel()
	raw, err := s.telemetry.Status(ctx)
	s.telemetryRelay(w, raw, err)
}

// handleTelemetryReport relays `af telemetry report --json` under the six filters: the step rows,
// run lines, breakdowns and totals from local records, plus the malformed/dropped counts that keep
// corruption from reading as "no records yet".
func (s *Server) handleTelemetryReport(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.refuseStalePage(w, r) {
		return
	}
	if s.telemetry == nil {
		s.write(w, http.StatusOK, Envelope{OK: true, Data: telemetryview.NotInstalledReport()})
		return
	}
	f, ok := s.telemetryReportFilters(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), telemetryReportBudget)
	defer cancel()
	raw, err := s.telemetry.Report(ctx, f)
	s.telemetryRelay(w, raw, err)
}

// handleTelemetryUsage relays `af telemetry usage --json`: token usage and session metrics from the
// backend. This is the one read that needs a reachable endpoint, so it is also the one whose
// degraded states carry the most information — all of it in the payload.
func (s *Server) handleTelemetryUsage(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.refuseStalePage(w, r) {
		return
	}
	if s.telemetry == nil {
		s.write(w, http.StatusOK, Envelope{OK: true, Data: telemetryview.NotInstalledUsage()})
		return
	}
	agent, instance, ok := s.telemetryFilters(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), telemetryUsageBudget)
	defer cancel()
	raw, err := s.telemetry.Usage(ctx, agent, instance)
	s.telemetryRelay(w, raw, err)
}

// ---- decisions (#822) ----

// handleDecisions relays `af decision list --json`. A relay failure is a 502 carrying the error's
// text, unlike telemetry's constant, because that text holds af's own stderr and the page's failure
// sign shows it.
func (s *Server) handleDecisions(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, false) {
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if s.decisions == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "decisions relay not configured"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), decisionsListBudget)
	defer cancel()
	raw, err := s.decisions.List(ctx)
	if err != nil {
		message := err.Error()
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			message = "af decision list: stopped after " + decisionsListBudget.String() + ", the console's read budget\n" + message
		}
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: message})
		return
	}
	s.write(w, http.StatusOK, Envelope{OK: true, Data: raw})
}

type decisionAnswerBody struct {
	Choice string `json:"choice"`
	Note   string `json:"note"`
}

type decisionRephraseBody struct {
	Asked    string `json:"asked"`
	Guidance string `json:"guidance"`
}

func (s *Server) handleDecisionAnswer(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.decisions == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "decisions relay not configured"})
		return
	}
	var body decisionAnswerBody
	if !decodeStrict(w, r, &body) {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: `invalid body: expected {"choice":"…","note":"…"}`})
		return
	}
	id := r.PathValue("id")
	if err := validateDecisionAnswer(id, body); err != nil {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
		return
	}
	res, err := s.decisions.Answer(r.Context(), id, body.Choice, body.Note)
	s.writeDecisionOutcome(w, "answer", res, err)
	log.Printf("audit: decision answer id=%s", id)
}

func (s *Server) handleDecisionRephrase(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r, true) {
		return
	}
	if s.decisions == nil {
		s.write(w, http.StatusInternalServerError, Envelope{OK: false, Message: "decisions relay not configured"})
		return
	}
	var body decisionRephraseBody
	if !decodeStrict(w, r, &body) {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: `invalid body: expected {"asked":"…","guidance":"…"}`})
		return
	}
	id := r.PathValue("id")
	if err := validateDecisionRephrase(id, body); err != nil {
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
		return
	}
	res, err := s.decisions.Rephrase(r.Context(), id, body.Asked, body.Guidance)
	s.writeDecisionOutcome(w, "rephrase", res, err)
	log.Printf("audit: decision rephrase id=%s", id)
}

// decodeStrict refuses unknown keys and anything after the one JSON value: a misspelt key would
// otherwise arrive at af as an empty field, and an empty note is a different answer.
func decodeStrict(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxWriteBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return false
	}
	var trailing json.RawMessage
	return errors.Is(dec.Decode(&trailing), io.EOF)
}

// The decisions validators run in the handler, before the seam: every error the seam returns is
// answered 502, so a bad request caught behind it would be reported as af's failure.
func validateDecisionAnswer(id string, b decisionAnswerBody) error {
	if err := exec.ValidateDecisionID(id); err != nil {
		return err
	}
	if b.Choice == "" && b.Note == "" {
		return errors.New("answer needs a choice or a note")
	}
	if b.Choice != "" {
		if err := exec.ValidateDecisionChoice(b.Choice); err != nil {
			return err
		}
	}
	if b.Note != "" {
		return exec.ValidateDecisionText("note", b.Note)
	}
	return nil
}

func validateDecisionRephrase(id string, b decisionRephraseBody) error {
	if err := exec.ValidateDecisionID(id); err != nil {
		return err
	}
	if err := exec.ValidateDecisionText("asked", b.Asked); err != nil {
		return err
	}
	if b.Guidance != "" {
		return exec.ValidateDecisionText("guidance", b.Guidance)
	}
	return nil
}

// writeDecisionOutcome maps an answer or rephrase to its reply. Under --json af exits 0 for refused,
// superseded and error alike, so the outcome is read from the stdout envelope, and a non-zero exit
// means af failed before the verb ran.
func (s *Server) writeDecisionOutcome(w http.ResponseWriter, verb string, res exec.Result, err error) {
	if errors.Is(err, exec.ErrAgentBusy) {
		// The sentinel's own text speaks of an agent; this lock is held per decision.
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: "another answer for this decision is being sent"})
		return
	}
	if err != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
		return
	}
	var env struct {
		State  string `json:"state"`
		Reason string `json:"reason"`
		ID     string `json:"id"`
	}
	if json.Unmarshal([]byte(res.Stdout), &env) != nil {
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: "af decision " + verb + " returned output this console cannot read"})
		return
	}
	switch env.State {
	case "ok":
		s.write(w, http.StatusOK, Envelope{OK: true, Data: json.RawMessage(res.Stdout)})
	case "refused", "superseded":
		msg := env.Reason
		if msg == "" {
			msg = "af decision " + verb + " was " + env.State
		}
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: msg})
	case "error":
		msg := env.Reason
		if msg == "" {
			msg = "af decision " + verb + " failed"
		}
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: msg})
	default:
		// An af newer than this console may add a state; it must never read as success.
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: "af decision " + verb + " returned an unknown state"})
	}
}

// ---- response helpers ----

func (s *Server) write(w http.ResponseWriter, status int, env Envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-AF-Build", s.build)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(env)
}

// writeMutation maps an exec outcome to the envelope: busy/orchestrated ⇒ 409, validation ⇒
// 400, other exec failure ⇒ 502, success ⇒ 200.
func (s *Server) writeMutation(w http.ResponseWriter, okMsg string, res exec.Result, err error) {
	switch {
	case err == nil:
		s.write(w, http.StatusOK, Envelope{OK: true, Message: okMsg, Data: map[string]int{"exit_code": res.ExitCode}})
	case errors.Is(err, exec.ErrAgentBusy), errors.Is(err, exec.ErrAgentOrchestrated):
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: err.Error()})
	default:
		// Validation failures (bad agent name, bad --var) and exec errors both land here; a bad
		// name is a client error (400), everything else an upstream failure (502).
		if isValidationErr(err) {
			s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: err.Error()})
			return
		}
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: err.Error()})
	}
}

// writeStart replies with what af up printed in every case, because exit 0 does not mean the agent
// started and a refusal says why only in its output. The budget is recognised by the handler's own
// context: the runner reports a command killed at its deadline as an exit like any other.
func (s *Server) writeStart(w http.ResponseWriter, name string, res exec.Result, err, ctxErr error) {
	printed := startOutput(res)
	switch {
	case err == nil:
		s.write(w, http.StatusOK, Envelope{OK: true, Message: printed, Data: map[string]int{"exit_code": res.ExitCode}})
	case errors.Is(err, exec.ErrInvalidAgentName):
		s.write(w, http.StatusBadRequest, Envelope{OK: false, Message: strings.TrimPrefix(err.Error(), exec.ErrInvalidAgentName.Error()+": ")})
	case errors.Is(err, exec.ErrAgentBusy):
		s.write(w, http.StatusConflict, Envelope{OK: false, Message: err.Error()})
	case errors.Is(ctxErr, context.DeadlineExceeded):
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: withPrinted("af up "+name+": stopped after "+agentStartBudget.String()+", the console's start budget", printed)})
	case res.ExitCode != 0:
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: withPrinted("af up "+name+": exit "+strconv.Itoa(res.ExitCode), printed)})
	default:
		s.write(w, http.StatusBadGateway, Envelope{OK: false, Message: "af up " + name + ": " + strings.TrimPrefix(err.Error(), "af up: ")})
	}
}

func startOutput(res exec.Result) string {
	var parts []string
	for _, p := range []string{strings.TrimSpace(res.Stdout), strings.TrimSpace(res.Stderr)} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "\n")
}

func withPrinted(head, printed string) string {
	if printed == "" {
		return head
	}
	return head + "\n" + printed
}

func isValidationErr(err error) bool {
	m := err.Error()
	return strings.Contains(m, "agent name") || strings.Contains(m, "--var") || strings.Contains(m, "not allowed")
}

func mintToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failure is catastrophic; fall back to an unusable token so auth fails closed.
		return ""
	}
	return hex.EncodeToString(b)
}
