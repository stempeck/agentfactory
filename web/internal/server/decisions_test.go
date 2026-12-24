package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stempeck/agentfactory-web/internal/exec"
)

// fakeDecisions is a hermetic Decisions seam double: canned list bytes and verb results, with every
// call and its arguments recorded. Nothing is spawned. listHangs makes List wait for its context, as
// an af that never answers would until the runner kills it.
type fakeDecisions struct {
	listRaw   json.RawMessage
	listErr   error
	listHangs bool
	res       exec.Result
	err       error

	listCalls     int
	answerCalls   int
	rephraseCalls int
	gotID         string
	gotChoice     string
	gotNote       string
	gotAsked      string
	gotGuidance   string
}

func (f *fakeDecisions) List(ctx context.Context) (json.RawMessage, error) {
	f.listCalls++
	if f.listHangs {
		<-ctx.Done()
	}
	return f.listRaw, f.listErr
}

func (f *fakeDecisions) Answer(ctx context.Context, id, choice, note string) (exec.Result, error) {
	f.answerCalls++
	f.gotID, f.gotChoice, f.gotNote = id, choice, note
	return f.res, f.err
}

func (f *fakeDecisions) Rephrase(ctx context.Context, id, asked, guidance string) (exec.Result, error) {
	f.rephraseCalls++
	f.gotID, f.gotAsked, f.gotGuidance = id, asked, guidance
	return f.res, f.err
}

var _ Decisions = (*fakeDecisions)(nil)

func (f *fakeDecisions) verbCalls() int { return f.answerCalls + f.rephraseCalls }

// decisionsServer branches on nil so an unwired seam stays a nil interface rather than a typed nil.
func decisionsServer(seam Decisions, opts ...Option) *Server {
	opts = append([]Option{WithToken(wtoken)}, opts...)
	if seam == nil {
		return New(&fakeMutator{}, fakeAssembler{}, nil, opts...)
	}
	return New(&fakeMutator{}, fakeAssembler{}, nil, append(opts, WithDecisions(seam))...)
}

type decisionsReply struct {
	OK      bool            `json:"ok"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

func decodeDecisionsReply(t *testing.T, rec *httptest.ResponseRecorder) decisionsReply {
	t.Helper()
	var r decisionsReply
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatalf("response is not an Envelope (code %d): %v\n%s", rec.Code, err, rec.Body.String())
	}
	return r
}

func decisionsGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "cmd", "testdata", "decision-list", name))
	if err != nil {
		t.Fatalf("read golden %s: %v", name, err)
	}
	return b
}

// decisionsWireForm is what encoding/json emits for a json.RawMessage field: compacted, with the
// HTML-sensitive bytes escaped. Comparing against it makes "byte-equal" exact rather than semantic.
func decisionsWireForm(t *testing.T, raw []byte) []byte {
	t.Helper()
	var compact, escaped bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		t.Fatalf("compact: %v", err)
	}
	json.HTMLEscape(&escaped, compact.Bytes())
	return escaped.Bytes()
}

const (
	decisionsAnswerShape   = `invalid body: expected {"choice":"…","note":"…"}`
	decisionsRephraseShape = `invalid body: expected {"asked":"…","guidance":"…"}`
	decisionsBusyMessage   = "another answer for this decision is being sent"

	decisionsOKEnvelope         = `{"state":"ok","reason":"","id":"mem-6"}`
	decisionsRefusedReason      = "decision mem-6 is already answered"
	decisionsSupersededReason   = "decision mem-6 was superseded by mem-9"
	decisionsErrorReason        = "recording the answer: store unavailable"
	decisionsRefusedEnvelope    = `{"state":"refused","reason":"decision mem-6 is already answered","id":"mem-6"}`
	decisionsSupersededEnvelope = `{"state":"superseded","reason":"decision mem-6 was superseded by mem-9","id":"mem-6"}`
	decisionsErrorEnvelope      = `{"state":"error","reason":"recording the answer: store unavailable","id":"mem-6"}`
	decisionsErrorEmptyEnvelope = `{"state":"error","reason":"","id":"mem-6"}`
	decisionsUnknownEnvelope    = `{"state":"pending","reason":"","id":"mem-6"}`
)

func TestDecisionsRoutes_WritesNeedNoTokenOnLoopback(t *testing.T) {
	f := &fakeDecisions{listRaw: json.RawMessage(decisionsGolden(t, "wall.json")), res: exec.Result{Stdout: decisionsOKEnvelope}}
	s := decisionsServer(f)

	if rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/decisions", nil)); rec.Code != http.StatusOK {
		t.Errorf("GET /api/decisions on loopback without a token: got %d, want 200 (read tier)", rec.Code)
	}

	posts := []struct{ path, body string }{
		{"/api/decisions/mem-6/answer", `{"choice":"approve"}`},
		{"/api/decisions/mem-6/rephrase", `{"asked":"which branch?"}`},
	}
	for _, p := range posts {
		// 200, not merely "not 401": a route that was never registered is not 401 either.
		if rec := serve(s, loopbackPOST(p.path, p.body)); rec.Code != http.StatusOK {
			t.Errorf("POST %s with no token: got %d, want 200 (Send mail's check)\n%s", p.path, rec.Code, rec.Body.String())
		}
		stale := loopbackPOST(p.path, p.body)
		stale.Header.Set("Authorization", "Bearer not-the-session-token")
		if rec := serve(s, stale); rec.Code != http.StatusOK {
			t.Errorf("POST %s with a stale token from an old tab: got %d, want 200\n%s", p.path, rec.Code, rec.Body.String())
		}
	}
	if f.verbCalls() != 4 {
		t.Errorf("seam verb calls = %d, want 4 (every loopback POST reaches it)", f.verbCalls())
	}

	// The read's guard refuses only on auth, and auth always passes on loopback, so only an exposed
	// bind shows the guard standing in front of the relay.
	t.Run("off loopback the read needs the session token", func(t *testing.T) {
		off := &fakeDecisions{listRaw: json.RawMessage(decisionsGolden(t, "wall.json"))}
		exposed := decisionsServer(off, WithBind("0.0.0.0:8080"))

		if rec := serve(exposed, httptest.NewRequest(http.MethodGet, "/api/decisions", nil)); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET /api/decisions off loopback without a token: got %d, want 401", rec.Code)
		}
		if off.listCalls != 0 {
			t.Errorf("relay List calls after the tokenless read = %d, want 0: the guard runs before the relay", off.listCalls)
		}

		wrong := httptest.NewRequest(http.MethodGet, "/api/decisions", nil)
		wrong.Header.Set("Authorization", "Bearer not-the-session-token")
		if rec := serve(exposed, wrong); rec.Code != http.StatusUnauthorized {
			t.Errorf("GET /api/decisions off loopback with a wrong token: got %d, want 401", rec.Code)
		}
		if off.listCalls != 0 {
			t.Errorf("relay List calls after the wrong-token read = %d, want 0: the guard runs before the relay", off.listCalls)
		}

		valid := httptest.NewRequest(http.MethodGet, "/api/decisions", nil)
		valid.Header.Set("Authorization", "Bearer "+wtoken)
		if rec := serve(exposed, valid); rec.Code != http.StatusOK {
			t.Errorf("GET /api/decisions off loopback with the session token: got %d, want 200\n%s", rec.Code, rec.Body.String())
		}
		if off.listCalls != 1 {
			t.Errorf("relay List calls = %d, want 1 (only the token-bearing read reaches it)", off.listCalls)
		}
	})
}

func TestDecisionsList_StatusMapping(t *testing.T) {
	wall := decisionsGolden(t, "wall.json")
	errState := decisionsGolden(t, "error.json")
	listErrText := `af decision: exit 1: Error: unknown command "decision" for "af"`

	cases := []struct {
		name     string
		raw      []byte
		err      error
		wantCode int
	}{
		{"ok_golden", wall, nil, http.StatusOK},
		{"error_state_golden", errState, nil, http.StatusOK},
		{"list_error", nil, fmt.Errorf("decision list: %w", errors.New(listErrText)), http.StatusBadGateway},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeDecisions{listRaw: json.RawMessage(c.raw), listErr: c.err}
			rec := serve(decisionsServer(f), httptest.NewRequest(http.MethodGet, "/api/decisions", nil))
			if rec.Code != c.wantCode {
				t.Fatalf("code = %d, want %d\n%s", rec.Code, c.wantCode, rec.Body.String())
			}
			if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", cc)
			}
			if f.listCalls != 1 {
				t.Errorf("List calls = %d, want 1", f.listCalls)
			}
			r := decodeDecisionsReply(t, rec)
			if c.err != nil {
				if r.OK || !strings.Contains(r.Message, `unknown command "decision"`) {
					t.Errorf("relay failure: ok=%v message=%q, want ok:false carrying af's text", r.OK, r.Message)
				}
				return
			}
			if !r.OK {
				t.Errorf("ok = false, want true (a state:error payload is data, relayed at 200)")
			}
			if want := decisionsWireForm(t, c.raw); !bytes.Equal(r.Data, want) {
				t.Errorf("data is not the seam's bytes verbatim\n got: %.300s\nwant: %.300s", r.Data, want)
			}
		})
	}
}

// decisionsArm is one RL-21 arm driven through a POST route. wantMsg is an exact match; wantIn is a
// substring for the validator texts, which must also differ from the shape message.
type decisionsArm struct {
	name      string
	id        string
	body      string
	res       exec.Result
	err       error
	wantCode  int
	wantCalls int
	wantMsg   string
	wantIn    string
	check     func(t *testing.T, f *fakeDecisions, r decisionsReply)
}

func runDecisionsArms(t *testing.T, verb, shape string, arms []decisionsArm) {
	t.Helper()
	for _, a := range arms {
		t.Run(a.name, func(t *testing.T) {
			f := &fakeDecisions{res: a.res, err: a.err}
			id := a.id
			if id == "" {
				id = "mem-6"
			}
			rec := serve(decisionsServer(f), tokPOST("/api/decisions/"+id+"/"+verb, a.body))
			if rec.Code != a.wantCode {
				t.Fatalf("code = %d, want %d\n%.400s", rec.Code, a.wantCode, rec.Body.String())
			}
			if f.verbCalls() != a.wantCalls {
				t.Errorf("seam calls = %d, want %d", f.verbCalls(), a.wantCalls)
			}
			r := decodeDecisionsReply(t, rec)
			if a.wantCode != http.StatusOK && r.OK {
				t.Errorf("ok = true on a %d", a.wantCode)
			}
			if a.wantMsg != "" && r.Message != a.wantMsg {
				t.Errorf("message = %q, want %q", r.Message, a.wantMsg)
			}
			if a.wantIn != "" {
				if !strings.Contains(r.Message, a.wantIn) {
					t.Errorf("message = %q, want it to contain %q", r.Message, a.wantIn)
				}
				if r.Message == shape {
					t.Errorf("a validation refusal answered with the shape message %q", shape)
				}
			}
			if a.check != nil {
				a.check(t, f, r)
			}
		})
	}
}

func decisionsDataIs(state string) func(t *testing.T, f *fakeDecisions, r decisionsReply) {
	return func(t *testing.T, f *fakeDecisions, r decisionsReply) {
		t.Helper()
		var env struct {
			State string `json:"state"`
			ID    string `json:"id"`
		}
		if err := json.Unmarshal(r.Data, &env); err != nil || env.State != state || env.ID != "mem-6" {
			t.Errorf("data = %s (err %v), want the verb's envelope with state %q and id mem-6", r.Data, err, state)
		}
		if !r.OK {
			t.Error("ok = false on the ok arm")
		}
	}
}

// decisionsSeamArms are RL-21 arms 2-7, which every POST verb maps identically.
func decisionsSeamArms(verb, okBody string) []decisionsArm {
	return []decisionsArm{
		{name: "busy", body: okBody, err: fmt.Errorf("decision %s: %w", verb, exec.ErrAgentBusy),
			wantCode: http.StatusConflict, wantCalls: 1, wantMsg: decisionsBusyMessage},
		{name: "exec_error", body: okBody, err: errors.New("af decision: exit 2: Error: unknown flag: --via"),
			wantCode: http.StatusBadGateway, wantCalls: 1},
		{name: "stdout_not_json", body: okBody, res: exec.Result{Stdout: "not json"},
			wantCode: http.StatusBadGateway, wantCalls: 1, wantMsg: "af decision " + verb + " returned output this console cannot read"},
		{name: "stdout_empty", body: okBody, res: exec.Result{Stdout: ""},
			wantCode: http.StatusBadGateway, wantCalls: 1, wantMsg: "af decision " + verb + " returned output this console cannot read"},
		{name: "unknown_state", body: okBody, res: exec.Result{Stdout: decisionsUnknownEnvelope},
			wantCode: http.StatusBadGateway, wantCalls: 1},
		{name: "ok", body: okBody, res: exec.Result{Stdout: decisionsOKEnvelope},
			wantCode: http.StatusOK, wantCalls: 1, check: decisionsDataIs("ok")},
		{name: "refused", body: okBody, res: exec.Result{Stdout: decisionsRefusedEnvelope},
			wantCode: http.StatusConflict, wantCalls: 1, wantMsg: decisionsRefusedReason},
		{name: "superseded", body: okBody, res: exec.Result{Stdout: decisionsSupersededEnvelope},
			wantCode: http.StatusConflict, wantCalls: 1, wantMsg: decisionsSupersededReason},
		{name: "error_with_reason", body: okBody, res: exec.Result{Stdout: decisionsErrorEnvelope},
			wantCode: http.StatusBadGateway, wantCalls: 1, wantMsg: decisionsErrorReason},
		{name: "error_empty_reason", body: okBody, res: exec.Result{Stdout: decisionsErrorEmptyEnvelope},
			wantCode: http.StatusBadGateway, wantCalls: 1, wantMsg: "af decision " + verb + " failed"},
	}
}

func decisionsShapeArms(firstKey, shape string) []decisionsArm {
	overCap := `{"` + firstKey + `":"` + strings.Repeat("x", maxWriteBody) + `"}`
	return []decisionsArm{
		{name: "unknown_key", body: `{"` + firstKey + `":"a","x":1}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "non_string_value", body: `{"` + firstKey + `":1}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "trailing_object", body: `{"` + firstKey + `":"a"}{}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "trailing_garbage", body: `{"` + firstKey + `":"a"} x`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "empty_body", body: ``, wantCode: http.StatusBadRequest, wantMsg: shape},
		// Over the cap the decode must fail; were the cap missing, the text-length validator would
		// still 400 but with its own message, so the exact shape message is what proves the cap.
		{name: "over_cap_body", body: overCap, wantCode: http.StatusBadRequest, wantMsg: shape},
	}
}

// TestDecisionsList_ReadBudget: nothing else bounds a read, so an af that never answers would hold
// the page's one read forever. synctest runs the handler's real budget on a fake clock.
func TestDecisionsList_ReadBudget(t *testing.T) {
	if decisionsListBudget != 45*time.Second {
		t.Fatalf("decisionsListBudget = %v, want 45s: af's own store bounds are 30s, and its error beats the console's", decisionsListBudget)
	}
	synctest.Test(t, func(t *testing.T) {
		killed := `af decision: exit -1: signal: killed`
		f := &fakeDecisions{listHangs: true, listErr: errors.New(killed)}
		began := time.Now()
		rec := serve(decisionsServer(f), httptest.NewRequest(http.MethodGet, "/api/decisions", nil))
		if waited := time.Since(began); waited != decisionsListBudget {
			t.Errorf("the read was stopped after %v, want the budget %v", waited, decisionsListBudget)
		}
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("code = %d, want 502 (a relay failure)\n%s", rec.Code, rec.Body.String())
		}
		r := decodeDecisionsReply(t, rec)
		if r.OK || !strings.HasPrefix(r.Message, "af decision list: stopped after 45s, the console's read budget") {
			t.Errorf("reply ok=%v message=%q, want ok:false naming the budget", r.OK, r.Message)
		}
		if !strings.Contains(r.Message, killed) {
			t.Errorf("message %q dropped the error's own text", r.Message)
		}
	})

	f := &fakeDecisions{listErr: errors.New(`af decision: exit 1: Error: unknown command "decision" for "af"`)}
	r := decodeDecisionsReply(t, serve(decisionsServer(f), httptest.NewRequest(http.MethodGet, "/api/decisions", nil)))
	if strings.Contains(r.Message, "budget") {
		t.Errorf("a failure before the budget %q must not be reported as the budget", r.Message)
	}
}

func TestDecisionsAnswer_StatusMapping(t *testing.T) {
	arms := decisionsShapeArms("choice", decisionsAnswerShape)
	arms = append(arms,
		decisionsArm{name: "invalid_id", id: "1abc", body: `{"choice":"approve"}`, wantCode: http.StatusBadRequest, wantIn: "decision id is not valid"},
		decisionsArm{name: "invalid_choice", body: `{"choice":"has space"}`, wantCode: http.StatusBadRequest, wantIn: "choice"},
		decisionsArm{name: "invalid_note_control", body: `{"note":"a\u0001b"}`, wantCode: http.StatusBadRequest, wantIn: "note"},
		decisionsArm{name: "note_too_long", body: `{"note":"` + strings.Repeat("n", 10001) + `"}`, wantCode: http.StatusBadRequest, wantIn: "note"},
		decisionsArm{name: "both_empty", body: `{"choice":"","note":""}`, wantCode: http.StatusBadRequest, wantIn: "answer needs a choice or a note"},
		decisionsArm{name: "note_only_reaches_seam", body: `{"note":"use the old branch"}`, res: exec.Result{Stdout: decisionsOKEnvelope},
			wantCode: http.StatusOK, wantCalls: 1, check: func(t *testing.T, f *fakeDecisions, r decisionsReply) {
				if f.gotID != "mem-6" || f.gotChoice != "" || f.gotNote != "use the old branch" {
					t.Errorf("seam got (%q,%q,%q), want (mem-6, \"\", use the old branch)", f.gotID, f.gotChoice, f.gotNote)
				}
			}},
		decisionsArm{name: "choice_and_note_reach_seam", body: `{"choice":"approve","note":"ship it"}`, res: exec.Result{Stdout: decisionsOKEnvelope},
			wantCode: http.StatusOK, wantCalls: 1, check: func(t *testing.T, f *fakeDecisions, r decisionsReply) {
				if f.answerCalls != 1 || f.gotID != "mem-6" || f.gotChoice != "approve" || f.gotNote != "ship it" {
					t.Errorf("Answer calls=%d got (%q,%q,%q), want one call with (mem-6, approve, ship it)", f.answerCalls, f.gotID, f.gotChoice, f.gotNote)
				}
			}},
	)
	arms = append(arms, decisionsSeamArms("answer", `{"choice":"approve"}`)...)
	runDecisionsArms(t, "answer", decisionsAnswerShape, arms)
}

func TestDecisionsRephrase_StatusMapping(t *testing.T) {
	arms := decisionsShapeArms("asked", decisionsRephraseShape)
	arms = append(arms,
		decisionsArm{name: "invalid_id", id: "1abc", body: `{"asked":"which branch?"}`, wantCode: http.StatusBadRequest, wantIn: "decision id is not valid"},
		decisionsArm{name: "asked_empty", body: `{"guidance":"keep it short"}`, wantCode: http.StatusBadRequest, wantIn: "asked"},
		decisionsArm{name: "asked_control", body: `{"asked":"a\u0001b"}`, wantCode: http.StatusBadRequest, wantIn: "asked"},
		decisionsArm{name: "asked_too_long", body: `{"asked":"` + strings.Repeat("q", 10001) + `"}`, wantCode: http.StatusBadRequest, wantIn: "asked"},
		decisionsArm{name: "guidance_control", body: `{"asked":"which branch?","guidance":"a\rb"}`, wantCode: http.StatusBadRequest, wantIn: "guidance"},
		decisionsArm{name: "asked_and_guidance_reach_seam", body: `{"asked":"which branch?","guidance":"keep it short"}`, res: exec.Result{Stdout: decisionsOKEnvelope},
			wantCode: http.StatusOK, wantCalls: 1, check: func(t *testing.T, f *fakeDecisions, r decisionsReply) {
				if f.rephraseCalls != 1 || f.gotID != "mem-6" || f.gotAsked != "which branch?" || f.gotGuidance != "keep it short" {
					t.Errorf("Rephrase calls=%d got (%q,%q,%q), want one call with (mem-6, which branch?, keep it short)", f.rephraseCalls, f.gotID, f.gotAsked, f.gotGuidance)
				}
			}},
	)
	arms = append(arms, decisionsSeamArms("rephrase", `{"asked":"which branch?"}`)...)
	runDecisionsArms(t, "rephrase", decisionsRephraseShape, arms)
}

func TestDecisionsAnswer_ForeignOriginIs403AndNoSeamCall(t *testing.T) {
	f := &fakeDecisions{res: exec.Result{Stdout: decisionsOKEnvelope}}
	s := decisionsServer(f)

	// The invalid-body and invalid-id requests prove the Origin gate runs before decode and validation.
	reqs := []*http.Request{
		foreignPOST("/api/decisions/mem-6/answer", `{"choice":"approve","note":"ship it"}`),
		foreignPOST("/api/decisions/mem-6/answer", `{"choice":"approve","x":1}`),
		foreignPOST("/api/decisions/1abc/answer", `{"choice":"approve"}`),
		foreignPOST("/api/decisions/mem-6/rephrase", `{"asked":"which branch?"}`),
	}
	for _, req := range reqs {
		path := req.URL.Path
		rec := serve(s, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("POST %s from a foreign Origin: got %d, want 403", path, rec.Code)
		}
	}
	if f.verbCalls() != 0 {
		t.Errorf("seam calls = %d, want 0: a foreign-Origin POST must never reach af", f.verbCalls())
	}
}

// foreignPOST is a cross-site POST carrying the valid session token, so only the Origin check refuses it.
func foreignPOST(path, body string) *http.Request {
	r := tokPOST(path, body)
	r.Header.Set("Origin", "http://evil.example")
	return r
}

func TestDecisionsRoutes_NilSeamIs500(t *testing.T) {
	s := decisionsServer(nil)

	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/decisions", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("GET /api/decisions with no seam: got %d, want 500", rec.Code)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Errorf("GET /api/decisions with no seam: Cache-Control = %q, want no-store", cc)
	}

	posts := []struct{ path, body string }{
		{"/api/decisions/mem-6/answer", `{"choice":"approve"}`},
		{"/api/decisions/mem-6/rephrase", `{"asked":"which branch?"}`},
	}
	for _, p := range posts {
		if rec := serve(s, tokPOST(p.path, p.body)); rec.Code != http.StatusInternalServerError {
			t.Errorf("POST %s with the token and no seam: got %d, want 500", p.path, rec.Code)
		}
		if rec := serve(s, loopbackPOST(p.path, p.body)); rec.Code != http.StatusInternalServerError {
			t.Errorf("POST %s with no token and no seam: got %d, want 500", p.path, rec.Code)
		}
	}
}

func TestDecisionsAnswer_AuditLineHasNoText(t *testing.T) {
	logs := captureLog(t)
	f := &fakeDecisions{res: exec.Result{Stdout: decisionsOKEnvelope}}
	s := decisionsServer(f)

	if rec := serve(s, tokPOST("/api/decisions/mem-6/answer", `{"choice":"zqxchoice","note":"ZQX-NOTE"}`)); rec.Code != http.StatusOK {
		t.Fatalf("answer: got %d, want 200\n%s", rec.Code, rec.Body.String())
	}
	if rec := serve(s, tokPOST("/api/decisions/mem-6/rephrase", `{"asked":"ZQX-ASKED","guidance":"ZQX-GUIDE"}`)); rec.Code != http.StatusOK {
		t.Fatalf("rephrase: got %d, want 200\n%s", rec.Code, rec.Body.String())
	}

	// A refused or busy attempt reached af and is the security-relevant one, so it is audited too (D7).
	f.res = exec.Result{Stdout: decisionsRefusedEnvelope}
	serve(s, tokPOST("/api/decisions/mem-6/answer", `{"choice":"zqxchoice"}`))
	f.res, f.err = exec.Result{}, exec.ErrAgentBusy
	serve(s, tokPOST("/api/decisions/mem-6/answer", `{"note":"ZQX-NOTE"}`))

	// Requests refused before the seam never reached af and are not audited.
	serve(s, tokPOST("/api/decisions/1abc/answer", `{"choice":"zqxchoice"}`))
	serve(s, tokPOST("/api/decisions/mem-6/answer", `{"choice":"zqxchoice","x":1}`))
	serve(s, foreignPOST("/api/decisions/mem-6/rephrase", `{"asked":"ZQX-ASKED"}`))

	out := logs()
	if strings.Contains(strings.ToLower(out), "zqx") {
		t.Errorf("the log carries operator text (a zqx/ZQX value):\n%s", out)
	}

	var answerLines, rephraseLines int
	for _, line := range strings.Split(strings.TrimRight(out, "\n"), "\n") {
		if !strings.Contains(line, "audit: decision") {
			continue
		}
		switch {
		case strings.HasSuffix(line, "audit: decision answer id=mem-6"):
			answerLines++
		case strings.HasSuffix(line, "audit: decision rephrase id=mem-6"):
			rephraseLines++
		default:
			t.Errorf("unexpected audit line %q (want exactly `audit: decision <verb> id=<id>`, no suffix)", line)
		}
	}
	if answerLines != 3 {
		t.Errorf("answer audit lines = %d, want 3 (ok, refused, busy; never the 400s or the 403)\n%s", answerLines, out)
	}
	if rephraseLines != 1 {
		t.Errorf("rephrase audit lines = %d, want 1 (the 403 is not audited)\n%s", rephraseLines, out)
	}
}

// A refused or superseded verb whose envelope carries no reason must still say what happened: an
// empty 409 leaves the operator's dialog with no explanation at all (decision D35).
func TestDecisionsWrite_EmptyReasonStillNamesTheOutcome(t *testing.T) {
	for _, tc := range []struct{ verb, body, state, want string }{
		{"answer", `{"choice":"a"}`, "refused", "af decision answer was refused"},
		{"answer", `{"choice":"a"}`, "superseded", "af decision answer was superseded"},
		{"rephrase", `{"asked":"q"}`, "refused", "af decision rephrase was refused"},
	} {
		f := &fakeDecisions{res: exec.Result{Stdout: `{"state":"` + tc.state + `","reason":"","id":"mem-6"}` + "\n"}}
		rec := serve(decisionsServer(f), tokPOST("/api/decisions/mem-6/"+tc.verb, tc.body))
		r := decodeDecisionsReply(t, rec)
		if rec.Code != http.StatusConflict || r.Message != tc.want {
			t.Errorf("%s %s with an empty reason: %d %q, want 409 %q", tc.verb, tc.state, rec.Code, r.Message, tc.want)
		}
	}
}
