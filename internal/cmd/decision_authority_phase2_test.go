//go:build !integration

package cmd

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const dapFailedNote = "the CI runner was down"

// dapSeams keeps every network seam failing except what intake legitimately reads; git answers
// for-each-ref with no branches and fails everything else, so no row depends on a real repository.
func dapSeams(t *testing.T, verb string) {
	t.Helper()
	dp2Seams(t)
	if verb == "intake" {
		dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return nil, nil })
		dp2StubDefaultBranch(t, "main")
	}
	dp2FakeGit(t, func(_ string, args []string) (string, int, error) {
		if len(args) > 0 && args[0] == "for-each-ref" {
			return "", 0, nil
		}
		return "fatal: no repository here", 128, nil
	})
}

func dapSweepStdin(t *testing.T) string {
	t.Helper()
	return dp2CursorStdin(t, dp2Cursor(decision.Cursor{}))
}

func (f *authzFixture) dapAcceptDeliver(t *testing.T, id string, want authzOutcome) {
	t.Helper()
	ev, _ := f.expectAccepted(t, "delivery", want.actor, want.via, "", "deliver", id, "--failed", "--note", dapFailedNote)
	if ev.ID == "" {
		return
	}
	if ev.Parent != id {
		t.Errorf("delivery event parent = %q, want the decision %q", ev.Parent, id)
	}
	var p struct {
		State string `json:"state"`
		Note  string `json:"note"`
	}
	if err := json.Unmarshal([]byte(ev.Description), &p); err != nil {
		t.Fatalf("delivery event description is not JSON: %v (%q)", err, ev.Description)
	}
	if p.State != "failed" || p.Note != dapFailedNote {
		t.Errorf("delivery event state/note = %q/%q, want failed/%q", p.State, p.Note, dapFailedNote)
	}
}

func (f *authzFixture) dapAcceptIntake(t *testing.T) {
	t.Helper()
	before := f.snapshot(t)
	out, err := execDecision(t, "", "intake", "--json")
	if err != nil {
		t.Errorf("af decision intake --json: refused with %q, want accepted\n%s", err.Error(), out)
		return
	}
	doc := dp2DecodeIntake(t, []byte(strings.TrimSpace(out)))
	if doc.Cursor.Sources == nil {
		t.Errorf("intake --json cursor carries no sources:\n%s", out)
	}
	if created := f.createdSince(t, before); len(created) != 0 {
		t.Errorf("intake is a pure read but wrote %d record(s): %+v", len(created), created)
	}
}

func (f *authzFixture) dapAcceptSweep(t *testing.T) {
	t.Helper()
	before := f.snapshot(t)
	out, err := execDecision(t, dapSweepStdin(t), "sweep")
	if err != nil {
		t.Errorf("af decision sweep: refused with %q, want accepted\n%s", err.Error(), out)
		return
	}
	created := f.createdSince(t, before)
	var sweeps []issuestore.Issue
	for _, iss := range created {
		if authzHasLabel(iss, decision.LabelSweep) {
			sweeps = append(sweeps, iss)
		}
	}
	if len(sweeps) != 1 || len(created) != 1 {
		t.Errorf("af decision sweep: wrote %d sweep record(s) among %d new record(s) %+v (output %q), want exactly 1 and nothing else",
			len(sweeps), len(created), created, out)
		return
	}
	if _, err := decision.DecodeSweep(sweeps[0].Description); err != nil {
		t.Errorf("the sweep record does not decode: %v", err)
	}
}

// dapRefuseIntakeJSON pins Gotcha 37: a refused intake --json keeps "always exits 0" by printing the
// write verbs' envelope rather than failing.
func (f *authzFixture) dapRefuseIntakeJSON(t *testing.T, want string) {
	t.Helper()
	before := f.snapshot(t)
	out, err := execDecision(t, "", "intake", "--json")
	if err != nil {
		t.Errorf("intake --json: err = %v, want nil (exit 0)\n%s", err, out)
		return
	}
	env, keys := dp2JSON[dp2Envelope](t, out)
	if !slices.Equal(keys, []string{"id", "reason", "state"}) {
		t.Errorf("intake --json refusal keys = %v, want exactly [id reason state]\n%s", keys, out)
	}
	if env.State != "refused" || env.Reason != want || env.ID != "" {
		t.Errorf("intake --json refusal = state %q reason %q id %q, want refused / %q / \"\"", env.State, env.Reason, env.ID, want)
	}
	if created := f.createdSince(t, before); len(created) != 0 {
		t.Errorf("a refused intake wrote %d record(s): %+v", len(created), created)
	}
}

func TestDecisionAuthority_DeliverIntakeSweepRows(t *testing.T) {
	// M1: deliver, intake, sweep and settle take the supervisor-session predicate with no client clause, so the
	// 0-client supervisor row must sit on the accepted side of the shared table.
	for _, c := range authzCallers() {
		if c.name != "sup-0" {
			continue
		}
		if c.clients != 0 || c.probeErr {
			t.Fatalf("authzCallers' sup-0 row = %+v, want 0 attached clients and no probe error", c)
		}
		for _, verb := range []string{"deliver", "intake", "sweep", "settle"} {
			if got := authzExpect(verb, c); got.refusal != "" || got.actor != "supervisor" || got.via != "chat" {
				t.Fatalf("authzExpect(%s, sup-0) = %+v, want accepted as supervisor/chat", verb, got)
			}
		}
	}

	for _, verb := range []string{"deliver", "intake", "sweep"} {
		for _, c := range authzCallers() {
			t.Run(verb+"/"+c.name, func(t *testing.T) {
				f := newAuthzFixture(t)
				dapSeams(t, verb)
				id := ""
				if verb == "deliver" {
					id = f.seedAnswered(t)
				}
				f.as(t, c)
				want := authzExpect(verb, c)

				if want.refusal != "" {
					switch verb {
					case "deliver":
						f.expectRefused(t, want.refusal, "", "deliver", id, "--failed", "--note", dapFailedNote)
					case "intake":
						f.expectRefused(t, want.refusal, "", "intake", "--outline", "main", "docs/cache.md")
					case "sweep":
						f.expectRefused(t, want.refusal, dapSweepStdin(t), "sweep")
					}
					return
				}
				switch verb {
				case "deliver":
					f.dapAcceptDeliver(t, id, want)
				case "intake":
					f.dapAcceptIntake(t)
				case "sweep":
					f.dapAcceptSweep(t)
				}
			})
		}
	}

	for _, c := range authzCallers() {
		want := authzExpect("intake", c)
		if want.refusal == "" {
			continue
		}
		t.Run("intake/"+c.name+"/json", func(t *testing.T) {
			f := newAuthzFixture(t)
			dapSeams(t, "intake")
			f.as(t, c)
			f.dapRefuseIntakeJSON(t, want.refusal)
		})
	}
}
