package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stempeck/agentfactory-web/internal/exec"
)

// fakeStarter is a Mutator whose UpAgent returns a configured outcome and can hold the start open,
// so a test can see the context the start received.
type fakeStarter struct {
	*fakeMutator
	res     exec.Result
	err     error
	block   bool
	entered chan context.Context
	release chan struct{}
	name    string
	calls   int
}

var _ Mutator = (*fakeStarter)(nil)

func (f *fakeStarter) UpAgent(ctx context.Context, name string) (exec.Result, error) {
	f.name = name
	f.calls++
	if f.entered != nil {
		f.entered <- ctx
	}
	if f.release != nil {
		<-f.release
	}
	if f.block {
		<-ctx.Done()
	}
	return f.res, f.err
}

func newStarter(res exec.Result, err error) *fakeStarter {
	return &fakeStarter{fakeMutator: &fakeMutator{}, res: res, err: err}
}

type startReply struct {
	status  int
	keys    map[string]json.RawMessage
	ok      bool
	message string
}

func decodeStart(t *testing.T, rec *httptest.ResponseRecorder) startReply {
	t.Helper()
	r := startReply{status: rec.Code}
	if err := json.Unmarshal(rec.Body.Bytes(), &r.keys); err != nil {
		t.Fatalf("reply is not a JSON envelope: %q (%v)", rec.Body.String(), err)
	}
	_ = json.Unmarshal(r.keys["ok"], &r.ok)
	_ = json.Unmarshal(r.keys["message"], &r.message)
	return r
}

func postUp(s *Server, name string) *httptest.ResponseRecorder {
	return serve(s, loopbackPOST("/api/agents/"+name+"/up", ""))
}

func TestHandleAgentUp_Statuses(t *testing.T) {
	t.Run("ok_with_output", func(t *testing.T) {
		st := newStarter(exec.Result{Stdout: "Created worktree wt-1 for alpha\nStarted alpha\n", Stderr: "warning: x\n"}, nil)
		r := decodeStart(t, postUp(New(st, fakeAssembler{}, nil), "alpha"))
		if r.status != http.StatusOK || !r.ok {
			t.Fatalf("status=%d ok=%v, want 200 true", r.status, r.ok)
		}
		if want := "Created worktree wt-1 for alpha\nStarted alpha\nwarning: x"; r.message != want {
			t.Errorf("message = %q, want what af up printed, %q", r.message, want)
		}
		if st.name != "alpha" || st.calls != 1 {
			t.Errorf("UpAgent got name=%q calls=%d, want alpha once", st.name, st.calls)
		}
		var data map[string]int
		if err := json.Unmarshal(r.keys["data"], &data); err != nil || data["exit_code"] != 0 {
			t.Errorf("data = %s, want {\"exit_code\":0}", r.keys["data"])
		}
	})

	t.Run("ok_empty", func(t *testing.T) {
		r := decodeStart(t, postUp(New(newStarter(exec.Result{}, nil), fakeAssembler{}, nil), "alpha"))
		if r.status != http.StatusOK {
			t.Fatalf("status = %d, want 200", r.status)
		}
		if _, has := r.keys["message"]; has {
			t.Errorf("an empty start sent message %s; nothing was printed, so there is nothing to say", r.keys["message"])
		}
	})

	t.Run("invalid_name", func(t *testing.T) {
		fr := &fakeRunner{}
		r := decodeStart(t, postUp(New(exec.NewWrapper(fr, ""), fakeAssembler{}, nil), "dispatch"))
		if r.status != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", r.status)
		}
		if want := exec.ValidateAgentName("dispatch").Error(); r.message != want {
			t.Errorf("message = %q, want the validation error %q", r.message, want)
		}
		if len(fr.verbs) != 0 {
			t.Errorf("an invalid name reached the runner: %v", fr.verbs)
		}
	})

	t.Run("busy", func(t *testing.T) {
		r := decodeStart(t, postUp(New(newStarter(exec.Result{}, exec.ErrAgentBusy), fakeAssembler{}, nil), "alpha"))
		if r.status != http.StatusConflict || r.message != exec.ErrAgentBusy.Error() {
			t.Errorf("reply = %d %q, want 409 %q", r.status, r.message, exec.ErrAgentBusy)
		}
	})

	t.Run("exit_nonzero_stderr_not_allowed", func(t *testing.T) {
		res := exec.Result{Stdout: "checking alpha\n", Stderr: "refusing: --accept-window is not allowed here\n", ExitCode: 3}
		st := newStarter(res, errors.New("af up: exit 3: "+res.Stderr))
		r := decodeStart(t, postUp(New(st, fakeAssembler{}, nil), "alpha"))
		if r.status != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502: a refusal by af is not the caller's error, whatever its text says", r.status)
		}
		if want := "af up alpha: exit 3\nchecking alpha\nrefusing: --accept-window is not allowed here"; r.message != want {
			t.Errorf("message = %q, want %q", r.message, want)
		}
		if st.calls != 1 {
			t.Errorf("UpAgent calls = %d, want 1: a refusal is never retried", st.calls)
		}
	})

	t.Run("exit_nonzero_nothing_printed", func(t *testing.T) {
		st := newStarter(exec.Result{ExitCode: 2}, errors.New("af up: exit 2: "))
		r := decodeStart(t, postUp(New(st, fakeAssembler{}, nil), "alpha"))
		if want := "af up alpha: exit 2"; r.status != http.StatusBadGateway || r.message != want {
			t.Errorf("reply = %d %q, want 502 %q with no trailing line", r.status, r.message, want)
		}
	})

	t.Run("not_run", func(t *testing.T) {
		st := newStarter(exec.Result{}, errors.New(`af up: exec: "af": executable file not found in $PATH`))
		r := decodeStart(t, postUp(New(st, fakeAssembler{}, nil), "alpha"))
		if want := `af up alpha: exec: "af": executable file not found in $PATH`; r.status != http.StatusBadGateway || r.message != want {
			t.Errorf("reply = %d %q, want 502 %q", r.status, r.message, want)
		}
	})

	t.Run("budget_ran_out", func(t *testing.T) {
		if agentStartBudget != 5*time.Minute || agentStartBudget < 70*time.Second {
			t.Fatalf("agentStartBudget = %v, want 5m, which is more than the 70 s of timed waits in a start", agentStartBudget)
		}
		s := New(&fakeMutator{}, fakeAssembler{}, nil)
		killed := exec.Result{Stdout: "Created worktree wt-1 for alpha\n", Stderr: "signal: killed\n", ExitCode: -1}
		for _, err := range []error{errors.New("af up: exit -1: signal: killed"), errors.New("af up: context deadline exceeded")} {
			rec := httptest.NewRecorder()
			s.writeStart(rec, "alpha", killed, err, context.DeadlineExceeded)
			r := decodeStart(t, rec)
			if r.status != http.StatusBadGateway || !strings.HasPrefix(r.message, "af up alpha: stopped after 5m0s, the console's start budget") {
				t.Errorf("err %q: reply = %d %q, want 502 naming the budget", err, r.status, r.message)
			}
			if !strings.Contains(r.message, "Created worktree wt-1 for alpha") {
				t.Errorf("err %q: message %q dropped what af up printed before it was stopped", err, r.message)
			}
		}
	})

	// synctest runs the handler's own five-minute deadline on a fake clock, so the test proves the
	// real constant and the handler's routing of its context's error without waiting five minutes.
	t.Run("budget_through_the_mux", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			st := newStarter(exec.Result{Stderr: "signal: killed", ExitCode: -1}, errors.New("af up: exit -1: signal: killed"))
			st.block = true
			s := New(st, fakeAssembler{}, nil)
			began := time.Now()
			r := decodeStart(t, postUp(s, "alpha"))
			if waited := time.Since(began); waited != agentStartBudget {
				t.Errorf("the start was stopped after %v, want the budget %v", waited, agentStartBudget)
			}
			if r.status != http.StatusBadGateway || !strings.HasPrefix(r.message, "af up alpha: stopped after 5m0s, the console's start budget") {
				t.Errorf("reply = %d %q, want 502 naming the budget", r.status, r.message)
			}
		})
	})
}

// TestHandleAgentUp_OutlivesTheRequest: a closed page must not kill af up between creating the
// session and telling the agent to resume, so the start's context is not the request's.
func TestHandleAgentUp_OutlivesTheRequest(t *testing.T) {
	st := newStarter(exec.Result{}, nil)
	st.entered = make(chan context.Context, 1)
	st.release = make(chan struct{})
	s := New(st, fakeAssembler{}, nil)

	reqCtx, cancelReq := context.WithCancel(context.Background())
	req := loopbackPOST("/api/agents/alpha/up", "").WithContext(reqCtx)
	began := time.Now()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- serve(s, req) }()

	var got context.Context
	select {
	case got = <-st.entered:
	case <-time.After(10 * time.Second):
		cancelReq()
		t.Fatalf("POST /api/agents/alpha/up never reached UpAgent")
	}
	cancelReq()
	if got.Err() != nil {
		t.Errorf("the start's context is done (%v) once the request is cancelled; the start must outlive it", got.Err())
	}
	deadline, ok := got.Deadline()
	if !ok {
		t.Errorf("the start's context has no deadline, so a hung start would hold the agent's lock forever")
	} else if left := deadline.Sub(began); left <= agentStartBudget-time.Second || left > agentStartBudget+time.Second {
		t.Errorf("the start's deadline is %v after the request, want about %v", left, agentStartBudget)
	}
	close(st.release)
	if rec := <-done; rec.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rec.Code)
	}
}
