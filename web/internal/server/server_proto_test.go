package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory-web/internal/exec"
	"github.com/stempeck/agentfactory-web/internal/proto"
)

const protoWebUIForm = ".designs/web-ui/prototype-v1/feedback-form.md"

// protoRoot lays out servable prototypes: each id gets prototype-v<version>/index.html.
func protoRoot(t *testing.T, versions map[string]int) string {
	t.Helper()
	root := t.TempDir()
	for id, v := range versions {
		dir := filepath.Join(root, ".designs", id, fmt.Sprintf("prototype-v%d", v))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("INDEX_MARKER"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// protoGateList is a decisions list whose one open GATE is rule 1 for file.
func protoGateList(id, file string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"state":"ok","v":1,"open":[{"id":%q,"kind":"GATE","status":"open",`+
		`"destination":{"method":"gate","target":%q,"file":%q,"section":""}}],"decided":[]}`, id, file, file))
}

func protoServer(root string, seam Decisions) *Server {
	opts := []Option{WithToken(wtoken), WithPrototypes(proto.New(root))}
	if seam != nil {
		opts = append(opts, WithDecisions(seam))
	}
	return New(&fakeMutator{}, fakeAssembler{}, nil, opts...)
}

func protoList(t *testing.T, s *Server) map[string]bool {
	t.Helper()
	rec := serve(s, httptest.NewRequest(http.MethodGet, "/api/prototypes", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/prototypes code=%d body=%q", rec.Code, rec.Body.String())
	}
	var env struct {
		OK   bool
		Data []proto.Prototype
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || !env.OK {
		t.Fatalf("decode prototypes: %v %s", err, rec.Body.String())
	}
	open := map[string]bool{}
	for _, p := range env.Data {
		open[p.ID] = p.FeedbackOpen
	}
	return open
}

func TestPrototypes_RoutesWired(t *testing.T) {
	root := protoRoot(t, map[string]int{"web-ui": 1})
	f := &fakeDecisions{listRaw: protoGateList("mem-6", protoWebUIForm), res: exec.Result{Stdout: decisionsOKEnvelope}}
	s := protoServer(root, f)

	if open := protoList(t, s); !open["web-ui"] {
		t.Fatalf("prototypes = %v, want web-ui with feedback_open=true", open)
	}

	rec := serve(s, httptest.NewRequest(http.MethodGet, "/proto/web-ui/index.html", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "INDEX_MARKER") {
		t.Fatalf("GET /proto/web-ui/index.html code=%d body=%q", rec.Code, rec.Body.String())
	}

	rec = serve(s, tokPOST("/api/prototypes/web-ui/feedback", `{"decision":"APPROVED","notes":"looks great"}`))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST feedback code=%d body=%q", rec.Code, rec.Body.String())
	}
	if f.answerCalls != 1 || f.gotID != "mem-6" || f.gotChoice != "approve" || f.gotNote != "looks great" {
		t.Errorf("Answer calls=%d (%s, %q, %q), want one answer approve on mem-6 with the notes", f.answerCalls, f.gotID, f.gotChoice, f.gotNote)
	}
	if _, err := os.Stat(filepath.Join(root, protoWebUIForm)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the console wrote %s (stat err %v); the supervisor writes the form on the agent's branch", protoWebUIForm, err)
	}

	bad := httptest.NewRequest(http.MethodPost, "/api/prototypes/web-ui/feedback", strings.NewReader(`{}`))
	bad.Header.Set("Origin", "http://evil.example.com")
	bad.Header.Set("Authorization", "Bearer "+wtoken)
	if rec := serve(s, bad); rec.Code != http.StatusForbidden || f.answerCalls != 1 {
		t.Fatalf("cross-origin feedback POST code=%d answer calls=%d, want 403 and no answer", rec.Code, f.answerCalls)
	}
}

func TestPrototypes_FeedbackOpenFromGateDecision(t *testing.T) {
	root := protoRoot(t, map[string]int{"web-ui": 1, "other-ui": 2})
	f := &fakeDecisions{listRaw: protoGateList("mem-6", protoWebUIForm)}
	open := protoList(t, protoServer(root, f))
	if !open["web-ui"] || open["other-ui"] {
		t.Errorf("feedback_open = %v, want only web-ui open", open)
	}
	if f.listCalls != 1 {
		t.Errorf("one GET read the decisions list %d times, want once for every prototype", f.listCalls)
	}

	closedAll := map[string]*fakeDecisions{
		"a list read failure":       {listErr: errors.New("af decision list: exit 1")},
		"an error payload":          {listRaw: json.RawMessage(decisionsGolden(t, "error.json"))},
		"a gate on another version": {listRaw: protoGateList("mem-6", ".designs/other-ui/prototype-v1/feedback-form.md")},
	}
	for name, seam := range closedAll {
		if open := protoList(t, protoServer(root, seam)); open["web-ui"] || open["other-ui"] {
			t.Errorf("%s: feedback_open = %v, want every prototype closed", name, open)
		}
	}
	if open := protoList(t, protoServer(root, nil)); open["web-ui"] || open["other-ui"] {
		t.Errorf("no decisions seam: feedback_open = %v, want every prototype closed", open)
	}

	unservable := protoRoot(t, map[string]int{"web-ui": 1})
	if err := os.MkdirAll(filepath.Join(unservable, ".designs", "web-ui", "prototype-v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	v2 := &fakeDecisions{listRaw: protoGateList("mem-6", ".designs/web-ui/prototype-v2/feedback-form.md")}
	if open := protoList(t, protoServer(unservable, v2)); open["web-ui"] {
		t.Error("a gate on prototype-v2 opened the panel while the tab lists v1 (v2 has no index.html)")
	}
}

func TestFeedback_StatusMapping(t *testing.T) {
	const ok = `{"decision":"APPROVED","notes":"x"}`
	const shape = `invalid body: expected {"decision":"APPROVED" or "","notes":"…"}`
	type arm struct {
		name      string
		path      string
		body      string
		seam      fakeDecisions
		wantCode  int
		wantMsg   string
		wantIn    string
		wantList  int
		wantCalls int
		check     func(t *testing.T, f *fakeDecisions)
	}
	gate := protoGateList("mem-6", protoWebUIForm)
	arms := []arm{
		{name: "unknown key", body: `{"decision":"APPROVED","checks":["x"]}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "non-string notes", body: `{"notes":1}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "trailing data", body: ok + `{}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "empty body", body: ``, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "over the cap", body: `{"notes":"` + strings.Repeat("x", maxWriteBody) + `"}`, wantCode: http.StatusBadRequest, wantMsg: shape},
		{name: "a verdict the panel never sends", body: `{"decision":"REJECTED","notes":"x"}`, wantCode: http.StatusBadRequest, wantIn: "decision"},
		{name: "notes with a control character", body: `{"notes":"a\u0007b"}`, wantCode: http.StatusBadRequest, wantIn: "note"},
		{name: "an unknown prototype", path: "/api/prototypes/nope/feedback", body: ok, seam: fakeDecisions{listRaw: gate},
			wantCode: http.StatusConflict, wantMsg: "feedback not currently open for this prototype"},
		{name: "a malformed prototype id", path: "/api/prototypes/..%2Fx/feedback", body: ok, seam: fakeDecisions{listRaw: gate},
			wantCode: http.StatusConflict, wantMsg: "feedback not currently open for this prototype"},
		{name: "a list read failure", body: ok, seam: fakeDecisions{listErr: errors.New("af decision list: exit 1: store unavailable")},
			wantCode: http.StatusBadGateway, wantIn: "store unavailable", wantList: 1},
		{name: "no open gate", body: ok, seam: fakeDecisions{listRaw: protoGateList("mem-6", ".designs/web-ui/prototype-v3/feedback-form.md")},
			wantCode: http.StatusConflict, wantMsg: "feedback not currently open for this prototype", wantList: 1},
		{name: "notes only is a changes answer", body: `{"notes":"tighten the spacing"}`, seam: fakeDecisions{listRaw: gate, res: exec.Result{Stdout: decisionsOKEnvelope}},
			wantCode: http.StatusOK, wantList: 1, wantCalls: 1, check: func(t *testing.T, f *fakeDecisions) {
				if f.gotID != "mem-6" || f.gotChoice != "changes" || f.gotNote != "tighten the spacing" {
					t.Errorf("Answer(%s, %q, %q), want mem-6 changes with the notes", f.gotID, f.gotChoice, f.gotNote)
				}
			}},
		{name: "approve with no notes", body: `{"decision":"APPROVED","notes":""}`, seam: fakeDecisions{listRaw: gate, res: exec.Result{Stdout: decisionsOKEnvelope}},
			wantCode: http.StatusOK, wantList: 1, wantCalls: 1, check: func(t *testing.T, f *fakeDecisions) {
				if f.gotChoice != "approve" || f.gotNote != "" {
					t.Errorf("Answer(%q, %q), want approve with no note", f.gotChoice, f.gotNote)
				}
			}},
	}
	for _, a := range decisionsSeamArms("answer", ok) {
		a := a
		arms = append(arms, arm{name: "seam " + a.name, body: a.body, seam: fakeDecisions{listRaw: gate, res: a.res, err: a.err},
			wantCode: a.wantCode, wantMsg: a.wantMsg, wantList: 1, wantCalls: 1})
	}
	refusal := `{"state":"refused","reason":"this answer would not release the gate: choose approve or reject, or give a note with changes","id":"mem-6"}`
	arms = append(arms, arm{name: "af refuses a non-releasing answer", body: `{"notes":"[tbd]"}`,
		seam: fakeDecisions{listRaw: gate, res: exec.Result{Stdout: refusal}}, wantCode: http.StatusConflict,
		wantMsg: "this answer would not release the gate: choose approve or reject, or give a note with changes", wantList: 1, wantCalls: 1})

	for _, a := range arms {
		t.Run(a.name, func(t *testing.T) {
			root := protoRoot(t, map[string]int{"web-ui": 1})
			f := a.seam
			path := a.path
			if path == "" {
				path = "/api/prototypes/web-ui/feedback"
			}
			rec := serve(protoServer(root, &f), loopbackPOST(path, a.body))
			if rec.Code != a.wantCode {
				t.Fatalf("code = %d, want %d\n%.400s", rec.Code, a.wantCode, rec.Body.String())
			}
			r := decodeDecisionsReply(t, rec)
			if a.wantCode != http.StatusOK && r.OK {
				t.Errorf("ok = true on a %d", a.wantCode)
			}
			if a.wantMsg != "" && r.Message != a.wantMsg {
				t.Errorf("message = %q, want %q", r.Message, a.wantMsg)
			}
			if a.wantIn != "" && (!strings.Contains(r.Message, a.wantIn) || r.Message == shape) {
				t.Errorf("message = %q, want it to name %q", r.Message, a.wantIn)
			}
			if f.listCalls != a.wantList || f.answerCalls != a.wantCalls {
				t.Errorf("list calls = %d, answer calls = %d; want %d, %d", f.listCalls, f.answerCalls, a.wantList, a.wantCalls)
			}
			if a.check != nil {
				a.check(t, &f)
			}
		})
	}

	t.Run("an unwired seam is 500", func(t *testing.T) {
		root := protoRoot(t, map[string]int{"web-ui": 1})
		if rec := serve(protoServer(root, nil), loopbackPOST("/api/prototypes/web-ui/feedback", ok)); rec.Code != http.StatusInternalServerError {
			t.Errorf("no decisions seam: code = %d, want 500", rec.Code)
		}
		noProto := New(&fakeMutator{}, fakeAssembler{}, nil, WithToken(wtoken), WithDecisions(&fakeDecisions{listRaw: protoGateList("mem-6", protoWebUIForm)}))
		if rec := serve(noProto, loopbackPOST("/api/prototypes/web-ui/feedback", ok)); rec.Code != http.StatusInternalServerError {
			t.Errorf("no prototype server: code = %d, want 500", rec.Code)
		}
	})

	t.Run("the audit line carries ids, never the notes", func(t *testing.T) {
		logs := captureLog(t)
		root := protoRoot(t, map[string]int{"web-ui": 1})
		f := &fakeDecisions{listRaw: protoGateList("mem-6", protoWebUIForm), res: exec.Result{Stdout: decisionsOKEnvelope}}
		serve(protoServer(root, f), loopbackPOST("/api/prototypes/web-ui/feedback", `{"decision":"APPROVED","notes":"ZQX-NOTE"}`))
		out := logs()
		if strings.Contains(out, "ZQX") || !strings.Contains(out, "audit: decision answer id=mem-6") {
			t.Errorf("log = %q, want the answer audit line for mem-6 and no notes", out)
		}
	})
}

func TestFeedback_ForeignOriginIs403AndNoSeamCall(t *testing.T) {
	root := protoRoot(t, map[string]int{"web-ui": 1})
	f := &fakeDecisions{listRaw: protoGateList("mem-6", protoWebUIForm), res: exec.Result{Stdout: decisionsOKEnvelope}}
	s := protoServer(root, f)

	nullOrigin := loopbackPOST("/api/prototypes/web-ui/feedback", `{"decision":"APPROVED"}`)
	nullOrigin.Header.Set("Origin", "null")
	for name, req := range map[string]*http.Request{
		"a valid body":    foreignPOST("/api/prototypes/web-ui/feedback", `{"decision":"APPROVED","notes":"x"}`),
		"an invalid body": foreignPOST("/api/prototypes/web-ui/feedback", `{"x":1}`),
		"an unknown id":   foreignPOST("/api/prototypes/nope/feedback", `{"decision":"APPROVED"}`),
		"a null Origin":   nullOrigin,
	} {
		if rec := serve(s, req); rec.Code != http.StatusForbidden {
			t.Errorf("%s: code = %d, want 403", name, rec.Code)
		}
	}
	if f.listCalls != 0 || f.answerCalls != 0 {
		t.Errorf("foreign-Origin requests reached the seam: list calls %d, answer calls %d", f.listCalls, f.answerCalls)
	}
}
