package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

// rdcT0 is every K13 fixture's instance CreatedAt. Whole seconds, so an events line written at
// exactly this instant compares equal to it after the RFC3339Nano round trip.
var rdcT0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

const rdcPRCommand = "gh pr create --fill"

func rdcFence(info, body string) string {
	return "```" + info + "\n" + body + "\n```"
}

type rdcStep struct {
	desc   string
	closed bool
}

type rdcOpts struct {
	state      string // "" leaves the state file absent
	noWorktree bool
	noOrigin   bool
}

type rdcMail struct {
	caller, instanceID, formulaName string
	stepCount                       int
	sentence                        string
}

type rdcRig struct {
	fx        lifecycleFixture
	epic      issuestore.Issue
	steps     []issuestore.Issue
	primed    issuestore.Issue
	oldMails  *[]rdcMail
	delivered *[]rdcMail
}

// rdcFixture builds a temporary factory whose root is a git repository with a bare origin that
// already holds the initial commit, so only the commits a test makes are "not on origin".
func rdcFixture(t *testing.T, steps []rdcStep, opts rdcOpts) rdcRig {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not on PATH")
	}
	t.Setenv("AF_ROOT", "")
	t.Setenv("AF_DONE_VELOCITY_THRESHOLD", "")
	t.Setenv("AF_DONE_VELOCITY_WINDOW", "")
	fx := newLifecycleFixture(t)
	if want := filepath.Join(fx.root, ".agentfactory", "agents", fx.agent); fx.workDir != want {
		t.Fatalf("fixture resolved root %q, which does not enclose the temp agent dir %q; refusing to touch it", fx.root, fx.workDir)
	}

	if !opts.noOrigin {
		bare := t.TempDir()
		gitTestCmd(t, bare, "init", "-q", "--bare", ".")
		gitTestCmd(t, fx.root, "remote", "add", "origin", bare)
		gitTestCmd(t, fx.root, "push", "-q", "-u", "origin", "HEAD")
	}

	fx.mem.SetClock(func() time.Time { return rdcT0 })
	ctx := t.Context()
	epic, err := fx.mem.Create(ctx, issuestore.CreateParams{
		Title: "Formula: offpath", Type: issuestore.TypeEpic,
		Labels: []string{"formula-instance"}, Assignee: fx.agent,
	})
	if err != nil {
		t.Fatalf("seed epic: %v", err)
	}
	var seeded []issuestore.Issue
	for i, s := range steps {
		st, err := fx.mem.Create(ctx, issuestore.CreateParams{
			Title: fmt.Sprintf("Step %d", i+1), Parent: epic.ID, Type: issuestore.TypeTask,
			Labels:      []string{"formula-step", stepIDLabelPrefix + fmt.Sprintf("step-%d", i+1)},
			Assignee:    fx.agent,
			Description: s.desc,
		})
		if err != nil {
			t.Fatalf("seed step %d: %v", i+1, err)
		}
		if s.closed {
			if err := fx.mem.Close(ctx, st.ID, ""); err != nil {
				t.Fatalf("close seeded step %d: %v", i+1, err)
			}
		}
		seeded = append(seeded, st)
	}
	if got, err := fx.mem.Get(ctx, epic.ID); err != nil || !got.CreatedAt.Equal(rdcT0) {
		t.Fatalf("instance CreatedAt = %v (err %v), want %v", got.CreatedAt, err, rdcT0)
	}

	ready, err := fx.mem.Ready(ctx, issuestore.Filter{MoleculeID: epic.ID})
	if err != nil || len(ready.Steps) == 0 {
		t.Fatalf("fixture has no ready step (err %v)", err)
	}
	primed := ready.Steps[0]

	writeRuntimeFile(t, fx.workDir, "hooked_formula", epic.ID)
	writeRuntimeFile(t, fx.workDir, "step_primed", primed.ID)
	writeRuntimeFile(t, fx.workDir, "formula_caller", "manager")
	if !opts.noWorktree {
		writeRuntimeFile(t, fx.workDir, "worktree_id", "wt-k13")
	}

	var oldMails, delivered []rdcMail
	origOld, origDelivered := sendWorkDoneMail, sendDeliveredWorkDoneMail
	sendWorkDoneMail = func(caller, instanceID, formulaName string, stepCount int) error {
		oldMails = append(oldMails, rdcMail{caller, instanceID, formulaName, stepCount, ""})
		return nil
	}
	sendDeliveredWorkDoneMail = func(caller, instanceID, formulaName string, stepCount int, sentence string) error {
		delivered = append(delivered, rdcMail{caller, instanceID, formulaName, stepCount, sentence})
		return nil
	}
	origDetect := detectDefaultBranch
	detectDefaultBranch = func(string) string {
		t.Error("K13 called detectDefaultBranch, which falls back to git ls-remote and gh")
		return ""
	}
	t.Cleanup(func() {
		sendWorkDoneMail, sendDeliveredWorkDoneMail = origOld, origDelivered
		detectDefaultBranch = origDetect
	})

	if opts.state != "" {
		roWriteState(t, fx.root, opts.state)
	}

	return rdcRig{fx: fx, epic: epic, steps: seeded, primed: primed, oldMails: &oldMails, delivered: &delivered}
}

func (r rdcRig) done(t *testing.T) error {
	t.Helper()
	var err error
	captureStdout(t, func() { err = runDoneCore(t.Context(), r.fx.workDir, false, "") })
	return err
}

func (r rdcRig) phaseComplete(t *testing.T, gate string) error {
	t.Helper()
	var err error
	captureStdout(t, func() { err = runDoneCore(t.Context(), r.fx.workDir, true, gate) })
	return err
}

func (r rdcRig) commit(t *testing.T, msg string) {
	t.Helper()
	gitTestCmd(t, r.fx.root, "commit", "-q", "--allow-empty", "-m", msg)
}

func (r rdcRig) push(t *testing.T) {
	t.Helper()
	gitTestCmd(t, r.fx.root, "push", "-q", "origin", "HEAD")
}

func (r rdcRig) status(t *testing.T, id string) issuestore.Status {
	t.Helper()
	iss, err := r.fx.mem.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return iss.Status
}

func (r rdcRig) events() []string { return rdcEvents(r.fx.root) }

// rdcEvents renders every events-log record as "<kind> <fields...>".
func rdcEvents(root string) []string {
	var out []string
	for _, e := range remoteonlyEventsSince(root, time.Time{}) {
		out = append(out, strings.Join(append([]string{string(e.Kind)}, e.Fields...), " "))
	}
	return out
}

func (r rdcRig) eventsOfKind(kind remoteonlyEventKind) []remoteonlyEvent {
	var out []remoteonlyEvent
	for _, e := range remoteonlyEventsSince(r.fx.root, time.Time{}) {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func (r rdcRig) assertNoEventsFile(t *testing.T) {
	t.Helper()
	if _, err := os.Stat(roEventsPath(r.fx.root)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the events log exists (stat err %v), want none: %v", err, r.events())
	}
}

// assertOldSeamOnly pins the close to today's WORK_DONE path: one send through sendWorkDoneMail,
// none through the delivered sibling.
func (r rdcRig) assertOldSeamOnly(t *testing.T) {
	t.Helper()
	if len(*r.oldMails) != 1 {
		t.Errorf("sendWorkDoneMail calls = %+v, want exactly one", *r.oldMails)
	}
	if len(*r.delivered) != 0 {
		t.Errorf("sendDeliveredWorkDoneMail calls = %+v, want none for a close that did not deliver", *r.delivered)
	}
}

func (r rdcRig) assertAccepted(t *testing.T, err error, stepID string) {
	t.Helper()
	if err != nil {
		t.Fatalf("af done = %v, want the close accepted", err)
	}
	if s := r.status(t, stepID); s == issuestore.StatusOpen {
		t.Errorf("step %s still open after an accepted af done", stepID)
	}
}

func (r rdcRig) assertRejected(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("af done = nil, want the remote-only delivery rejection")
	}
	if remoteonlyDeliveryRejection == "" {
		t.Errorf("remoteonlyDeliveryRejection is empty")
	}
	msg := err.Error()
	if !strings.Contains(msg, remoteonlyDeliveryRejection) {
		t.Errorf("af done error %q does not carry remoteonlyDeliveryRejection %q", msg, remoteonlyDeliveryRejection)
	}
	existing := strings.Index(msg, "git push origin HEAD:")
	fresh := strings.Index(msg, "git push -u origin HEAD")
	if existing < 0 || fresh < 0 || fresh < existing {
		t.Errorf("rejection must name `git push origin HEAD:` before `git push -u origin HEAD`: %q", msg)
	} else if !strings.Contains(msg[fresh:], "af done") {
		t.Errorf("rejection must say to run `af done` again after the pushes: %q", msg)
	}
	if s := r.status(t, r.primed.ID); s != issuestore.StatusOpen {
		t.Errorf("step %s status = %s after a rejection, want open", r.primed.ID, s)
	}
	if d := r.eventsOfKind(remoteonlyEventDelivered); len(d) != 0 {
		t.Errorf("a rejected close recorded delivered: %+v", d)
	}
	if len(*r.oldMails)+len(*r.delivered) != 0 {
		t.Errorf("a rejected close sent WORK_DONE: old %+v delivered %+v", *r.oldMails, *r.delivered)
	}
}

type rdcGitCall struct{ args []string }

// rdcRecordGit wraps runGitDetect so the real git still answers; override, when non-nil and
// returning ok, replaces the answer for one call.
func rdcRecordGit(t *testing.T, override func(args []string) (string, bool)) *[]rdcGitCall {
	t.Helper()
	var calls []rdcGitCall
	orig := runGitDetect
	runGitDetect = func(workDir, name string, args ...string) string {
		if name == "git" {
			calls = append(calls, rdcGitCall{append([]string(nil), args...)})
		}
		if override != nil {
			if out, ok := override(args); ok {
				return out
			}
		}
		return orig(workDir, name, args...)
	}
	t.Cleanup(func() { runGitDetect = orig })
	return &calls
}

func rdcK13GitCalls(calls []rdcGitCall) []string {
	var out []string
	for _, c := range calls {
		if len(c.args) > 0 && slices.Contains([]string{"remote", "rev-list", "symbolic-ref"}, c.args[0]) {
			out = append(out, strings.Join(c.args, " "))
		}
	}
	return out
}

func rdcGitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

func TestDoneRemoteonly_RejectsUnpushedLastStepThenAcceptsAfterPush(t *testing.T) {
	for _, info := range []string{"bash", "sh", "shell", "", "text", "console"} {
		name := info
		if name == "" {
			name = "no-info-string"
		}
		t.Run(name, func(t *testing.T) {
			rig := rdcFixture(t, []rdcStep{{desc: "Open the pull request.\n\n" + rdcFence(info, rdcPRCommand)}}, rdcOpts{state: "on"})
			rig.commit(t, "work")

			rig.assertRejected(t, rig.done(t))

			rig.push(t)
			rig.assertAccepted(t, rig.done(t), rig.primed.ID)
		})
	}

	t.Run("an earlier closed step holds the command", func(t *testing.T) {
		rig := rdcFixture(t, []rdcStep{
			{desc: rdcFence("bash", rdcPRCommand), closed: true},
			{desc: "Wrap up."},
		}, rdcOpts{state: "on"})
		if rig.primed.ID != rig.steps[1].ID {
			t.Fatalf("fixture primed %s, want the last open step %s", rig.primed.ID, rig.steps[1].ID)
		}
		rig.commit(t, "work")

		rig.assertRejected(t, rig.done(t))

		rig.push(t)
		rig.assertAccepted(t, rig.done(t), rig.primed.ID)
	})
}

func TestDoneRemoteonly_AcceptsNonLastStep(t *testing.T) {
	block := rdcFence("bash", rdcPRCommand)
	rig := rdcFixture(t, []rdcStep{{desc: block}, {desc: block}}, rdcOpts{state: "on"})
	rig.commit(t, "work")
	calls := rdcRecordGit(t, nil)

	rig.assertAccepted(t, rig.done(t), rig.primed.ID)

	open := 0
	for _, s := range rig.steps {
		if rig.status(t, s.ID) == issuestore.StatusOpen {
			open++
		}
	}
	if open != 1 {
		t.Errorf("open steps after closing the first = %d, want 1", open)
	}
	rig.assertNoEventsFile(t)
	if k := rdcK13GitCalls(*calls); len(k) != 0 {
		t.Errorf("a non-last close ran K13's git calls: %v", k)
	}
	if len(*rig.oldMails)+len(*rig.delivered) != 0 {
		t.Errorf("a non-last close sent WORK_DONE: old %+v delivered %+v", *rig.oldMails, *rig.delivered)
	}
}

func TestDoneRemoteonly_AcceptsWithModeOff(t *testing.T) {
	for _, tc := range []struct{ name, state string }{
		{"state off", "off"},
		{"state absent", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := rdcFixture(t, []rdcStep{{desc: rdcFence("bash", rdcPRCommand)}}, rdcOpts{state: tc.state})
			rig.commit(t, "work")
			calls := rdcRecordGit(t, nil)

			rig.assertAccepted(t, rig.done(t), rig.primed.ID)

			rig.assertNoEventsFile(t)
			rig.assertOldSeamOnly(t)
			if len(*rig.oldMails) == 1 {
				want := rdcMail{"manager", rig.epic.ID, rig.epic.Title, 1, ""}
				if got := (*rig.oldMails)[0]; got != want {
					t.Errorf("sendWorkDoneMail got %+v, want %+v", got, want)
				}
			}
			if k := rdcK13GitCalls(*calls); len(k) != 0 {
				t.Errorf("mode %s: af done ran K13's git calls: %v", tc.name, k)
			}
		})
	}
}

func TestDoneRemoteonly_AcceptsWithoutWorktree(t *testing.T) {
	rig := rdcFixture(t, []rdcStep{{desc: rdcFence("bash", rdcPRCommand)}}, rdcOpts{state: "on", noWorktree: true})
	rig.commit(t, "work")
	calls := rdcRecordGit(t, nil)

	rig.assertAccepted(t, rig.done(t), rig.primed.ID)

	rig.assertNoEventsFile(t)
	rig.assertOldSeamOnly(t)
	if k := rdcK13GitCalls(*calls); len(k) != 0 {
		t.Errorf("a session outside an af worktree ran K13's git calls: %v", k)
	}
}

func TestDoneRemoteonly_GitFailureAndNoOriginAdmitWithGuardError(t *testing.T) {
	for _, tc := range []struct {
		name     string
		opts     rdcOpts
		override func(args []string) (string, bool)
		code     string
	}{
		{
			name: "count cannot be read",
			opts: rdcOpts{state: "on"},
			override: func(args []string) (string, bool) {
				if len(args) > 1 && args[0] == "rev-list" && slices.Contains(args, "--count") {
					return "", true
				}
				return "", false
			},
			code: "git",
		},
		{
			name: "no origin remote",
			opts: rdcOpts{state: "on", noOrigin: true},
			code: "no-origin",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := rdcFixture(t, []rdcStep{{desc: rdcFence("bash", rdcPRCommand)}}, tc.opts)
			rig.commit(t, "work")
			mails := rrCaptureDegradedMail(t, nil)
			rdcRecordGit(t, tc.override)

			rig.assertAccepted(t, rig.done(t), rig.primed.ID)

			want := "guard-error manager " + tc.code
			if got := rig.events(); !slices.Equal(got, []string{want}) {
				t.Errorf("events = %q, want exactly [%q] (no delivered: the push was never verified, D23)", got, want)
			}
			rig.assertOldSeamOnly(t)
			if len(*mails) != 1 {
				t.Errorf("degraded mails = %d, want 1", len(*mails))
			}
		})
	}
}

func TestDoneRemoteonly_LocalOnlyReviewBranchNotCheckedUntilRefused(t *testing.T) {
	reviewBlock := rdcFence("bash", "git checkout -b review/pr-1    # local only — never pushed")
	for _, tc := range []struct {
		name     string
		desc     string
		lines    []string
		rejected bool
	}{
		{name: "no events", desc: reviewBlock},
		{name: "refused before CreatedAt", desc: reviewBlock,
			lines: []string{roEventLine(rdcT0.Add(-time.Second), "refused manager pr-create")}},
		{name: "refused at CreatedAt", desc: reviewBlock, rejected: true,
			lines: []string{roEventLine(rdcT0, "refused manager pr-create")}},
		{name: "refused after CreatedAt", desc: reviewBlock, rejected: true,
			lines: []string{
				roEventLine(rdcT0.Add(-time.Second), "refused manager pr-create"),
				roEventLine(rdcT0.Add(time.Minute), "refused manager pr-create"),
			}},
		{name: "refused for another agent", desc: reviewBlock,
			lines: []string{roEventLine(rdcT0.Add(time.Minute), "refused other pr-create")}},
		{name: "delivered for this agent after CreatedAt", desc: reviewBlock,
			lines: []string{roEventLine(rdcT0.Add(time.Minute), "delivered manager inst-0 review/pr-1 "+strings.Repeat("a", 40))}},
		{name: "guard-error for this agent after CreatedAt", desc: reviewBlock,
			lines: []string{roEventLine(rdcT0.Add(time.Minute), "guard-error manager git")}},
		{name: "create in a block that does not lex", desc: reviewBlock + "\n\n" + rdcFence("bash", "echo 'unbalanced\n"+rdcPRCommand)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := rdcFixture(t, []rdcStep{{desc: tc.desc}}, rdcOpts{state: "on"})
			gitTestCmd(t, rig.fx.root, "checkout", "-q", "-b", "review/pr-1")
			rig.commit(t, "local audit")
			if len(tc.lines) > 0 {
				roWriteLines(t, roEventsPath(rig.fx.root), tc.lines...)
			}
			// A planted line the parser drops would leave its row testing nothing.
			if got := rig.events(); len(got) != len(tc.lines) {
				t.Fatalf("the events log parses %q from the planted lines %q", got, tc.lines)
			}
			planted := len(rig.eventsOfKind(remoteonlyEventDelivered))

			err := rig.done(t)
			if tc.rejected {
				rig.assertRejected(t, err)
				return
			}
			rig.assertAccepted(t, err, rig.primed.ID)
			if d := rig.eventsOfKind(remoteonlyEventDelivered); len(d) != planted {
				t.Errorf("a run that does not deliver recorded delivered beyond the %d planted: %+v", planted, d)
			}
			rig.assertOldSeamOnly(t)
		})
	}
}

func TestDoneRemoteonly_PhaseCompleteGateIsNotAnOpenStep(t *testing.T) {
	rig := rdcFixture(t, []rdcStep{{desc: rdcFence("bash", rdcPRCommand)}, {desc: "Phase gate."}}, rdcOpts{state: "on"})
	if rig.primed.ID != rig.steps[0].ID {
		t.Fatalf("fixture primed %s, want the step holding the command %s", rig.primed.ID, rig.steps[0].ID)
	}
	gate := rig.steps[1].ID
	rig.commit(t, "work")

	rig.assertRejected(t, rig.phaseComplete(t, gate))
	if s := rig.status(t, gate); s != issuestore.StatusOpen {
		t.Errorf("gate %s status = %s after a rejected close, want open", gate, s)
	}

	rig.push(t)
	rig.assertAccepted(t, rig.phaseComplete(t, gate), rig.primed.ID)
	if s := rig.status(t, gate); s == issuestore.StatusOpen {
		t.Errorf("gate %s still open after an accepted phase-complete close", gate)
	}
	if len(*rig.delivered) != 1 {
		t.Errorf("WORK_DONE after the push: delivered %+v old %+v, want one delivered send", *rig.delivered, *rig.oldMails)
	}
}

func TestDoneRemoteonly_RejectionRecordsNoUnprimedClose(t *testing.T) {
	rig := rdcFixture(t, []rdcStep{{desc: rdcFence("bash", rdcPRCommand)}}, rdcOpts{state: "on"})
	rig.commit(t, "work")

	for i := 1; i <= 4; i++ {
		err := rig.done(t)
		if err == nil || remoteonlyDeliveryRejection == "" || !strings.Contains(err.Error(), remoteonlyDeliveryRejection) {
			t.Fatalf("af done attempt %d = %v, want the remote-only delivery rejection (not a velocity escalation)", i, err)
		}
	}

	if data, err := os.ReadFile(filepath.Join(rig.fx.workDir, ".runtime", "done_velocity")); err == nil {
		var rec doneVelocityRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatalf("done_velocity: %v", err)
		}
		for _, e := range rec.Closes {
			if !e.WasPrimed {
				t.Errorf("a rejection recorded an unprimed close: %+v", e)
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read done_velocity: %v", err)
	}

	rig.push(t)
	rig.assertAccepted(t, rig.done(t), rig.primed.ID)
	if len(*rig.delivered) != 1 {
		t.Errorf("WORK_DONE after the push: delivered %+v old %+v, want one delivered send", *rig.delivered, *rig.oldMails)
	}
}

func TestDoneRemoteonly_DeliveredEventAndWorkDoneSentence(t *testing.T) {
	desc := rdcFence("bash", rdcPRCommand)

	t.Run("pushed", func(t *testing.T) {
		rig := rdcFixture(t, []rdcStep{{desc: desc}}, rdcOpts{state: "on"})
		rig.commit(t, "work")
		rig.push(t)
		branch := rdcGitOut(t, rig.fx.root, "symbolic-ref", "--short", "HEAD")
		sha := rdcGitOut(t, rig.fx.root, "rev-parse", "HEAD")
		if len(sha) != 40 {
			t.Fatalf("fixture sha %q is not 40-hex", sha)
		}

		rig.assertAccepted(t, rig.done(t), rig.primed.ID)

		want := strings.Join([]string{"delivered", "manager", rig.epic.ID, branch, sha}, " ")
		if got := rig.events(); !slices.Equal(got, []string{want}) {
			t.Errorf("events = %q, want exactly [%q]", got, want)
		}
		sentence := "Delivered on branch " + branch + " at " + sha + "."
		wantMail := rdcMail{"manager", rig.epic.ID, rig.epic.Title, 1, sentence}
		if !slices.Equal(*rig.delivered, []rdcMail{wantMail}) {
			t.Errorf("sendDeliveredWorkDoneMail calls = %+v, want [%+v]", *rig.delivered, wantMail)
		}
		if len(*rig.oldMails) != 0 {
			t.Errorf("sendWorkDoneMail calls = %+v, want none for a delivered close", *rig.oldMails)
		}
	})

	t.Run("detached HEAD", func(t *testing.T) {
		rig := rdcFixture(t, []rdcStep{{desc: desc}}, rdcOpts{state: "on"})
		rig.commit(t, "work")
		rig.push(t)
		gitTestCmd(t, rig.fx.root, "checkout", "-q", "--detach")

		rig.assertAccepted(t, rig.done(t), rig.primed.ID)

		if got, want := rig.events(), []string{"guard-error manager detached"}; !slices.Equal(got, want) {
			t.Errorf("events = %q, want exactly %q", got, want)
		}
		rig.assertOldSeamOnly(t)
	})

	t.Run("head unreadable", func(t *testing.T) {
		rig := rdcFixture(t, []rdcStep{{desc: desc}}, rdcOpts{state: "on"})
		rig.commit(t, "work")
		rig.push(t)
		mails := rrCaptureDegradedMail(t, nil)
		rdcRecordGit(t, func(args []string) (string, bool) {
			return "", slices.Equal(args, []string{"rev-parse", "--verify", "HEAD"})
		})

		rig.assertAccepted(t, rig.done(t), rig.primed.ID)

		if got, want := rig.events(), []string{"guard-error manager git"}; !slices.Equal(got, want) {
			t.Errorf("events = %q, want exactly %q", got, want)
		}
		rig.assertOldSeamOnly(t)
		if len(*mails) != 1 {
			t.Errorf("degraded mails = %d, want 1", len(*mails))
		}
	})

	t.Run("completion guard refuses after the last close", func(t *testing.T) {
		rig := rdcFixture(t, []rdcStep{{desc: desc}}, rdcOpts{state: "on"})
		rig.commit(t, "work")
		rig.push(t)
		hourAgo := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
		var rec doneVelocityRecord
		for i := 0; i < 3; i++ {
			rec.Closes = append(rec.Closes, doneVelocityEntry{StepID: fmt.Sprintf("old-%d", i), ClosedAt: hourAgo})
		}
		data, _ := json.Marshal(rec)
		writeRuntimeFile(t, rig.fx.workDir, "done_velocity", string(data))

		err := rig.done(t)
		if err == nil || !strings.Contains(err.Error(), "formula completion guard triggered") {
			t.Fatalf("af done = %v, want the completion-velocity guard to refuse", err)
		}
		if s := rig.status(t, rig.primed.ID); s == issuestore.StatusOpen {
			t.Errorf("the last step should be closed before the completion guard runs")
		}
		if d := rig.eventsOfKind(remoteonlyEventDelivered); len(d) != 1 {
			t.Errorf("delivered events = %+v, want one: the last close succeeded before the guard refused", d)
		}
	})
}

func TestWorkDoneDeliveryFrom_NilContextCarriesNoSentence(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("workDoneDeliveryFrom(nil) panicked: %v", r)
		}
	}()
	var ctx context.Context
	if got := workDoneDeliveryFrom(ctx); got != "" {
		t.Errorf("workDoneDeliveryFrom(nil) = %q, want no sentence", got)
	}
}

func rdcInstance(t *testing.T, createdAt time.Time) (*memstore.Store, issuestore.Issue) {
	t.Helper()
	mem := memstore.New()
	mem.SetClock(func() time.Time { return createdAt })
	inst, err := mem.Create(t.Context(), issuestore.CreateParams{
		Title: "Formula: offpath", Type: issuestore.TypeEpic,
		Labels: []string{"formula-instance"}, Assignee: "manager",
	})
	if err != nil {
		t.Fatalf("seed instance: %v", err)
	}
	return mem, inst
}

func TestRemoteonlyRunDelivers_MissingEventsLogIsReadable(t *testing.T) {
	root := roFactory(t)
	mails := rrCaptureDegradedMail(t, nil)
	mem, inst := rdcInstance(t, rdcT0)
	store := &errOnListStore{Store: mem, listErr: errors.New("steps unreadable")}

	if remoteonlyRunDelivers(t.Context(), store, root, "manager", inst.ID) {
		t.Error("a run whose steps cannot be read and whose events log is missing delivers, want not")
	}
	if _, err := os.Stat(roEventsPath(root)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the events log exists (stat err %v), want none: a missing log holds no refusal, it is not unreadable: %q", err, rdcEvents(root))
	}
	if len(*mails) != 0 {
		t.Errorf("degraded mails = %d, want 0", len(*mails))
	}
}

func TestRemoteonlyRunDelivers_BothHalvesUnreadableRecordsGuardError(t *testing.T) {
	root := roFactory(t)
	mails := rrCaptureDegradedMail(t, nil)
	mem, inst := rdcInstance(t, rdcT0)
	// The log exists because a missing one is readable. The events half is still unreadable: with
	// the instance unreadable, nothing says which lines fall after its creation.
	roWriteLines(t, roEventsPath(root), roEventLine(rdcT0, "refused other pr-create"))
	unreadable := errors.New("store unreadable")
	store := &errOnListStore{Store: &errOnGetStore{Store: mem, getErr: unreadable}, listErr: unreadable}

	if remoteonlyRunDelivers(t.Context(), store, root, "manager", inst.ID) {
		t.Error("a run with neither half readable delivers, want not")
	}
	if got, want := rdcEvents(root), []string{"refused other pr-create", "guard-error manager unreadable"}; !slices.Equal(got, want) {
		t.Errorf("events = %q, want exactly %q", got, want)
	}
	if len(*mails) != 1 {
		t.Errorf("degraded mails = %d, want 1", len(*mails))
	}
}

func TestRemoteonlyRefusedSince_EmptyAgentIsUnreadable(t *testing.T) {
	// No events log, because a missing one is otherwise readable.
	root := roFactory(t)
	mem, inst := rdcInstance(t, rdcT0)

	if readable, refused := remoteonlyRefusedSince(t.Context(), mem, root, "", inst.ID); readable || refused {
		t.Errorf("remoteonlyRefusedSince for no agent = (readable %v, refused %v), want (false, false)", readable, refused)
	}
}

func TestRemoteonlyRefusedSince_IrregularEventsLogIsUnreadable(t *testing.T) {
	root := roFactory(t)
	mem, inst := rdcInstance(t, rdcT0)
	if err := os.MkdirAll(roEventsPath(root), 0o755); err != nil {
		t.Fatal(err)
	}

	if readable, refused := remoteonlyRefusedSince(t.Context(), mem, root, "manager", inst.ID); readable || refused {
		t.Errorf("remoteonlyRefusedSince with a directory at the events path = (readable %v, refused %v), want (false, false)", readable, refused)
	}
}

func TestRemoteonlyRefusedSince_ZeroCreatedAtIsUnreadable(t *testing.T) {
	root := roFactory(t)
	mem, inst := rdcInstance(t, time.Time{})
	if !inst.CreatedAt.IsZero() {
		t.Fatalf("seeded instance CreatedAt = %v, want zero", inst.CreatedAt)
	}
	roWriteLines(t, roEventsPath(root), roEventLine(rdcT0, "refused manager pr-create"))

	if readable, refused := remoteonlyRefusedSince(t.Context(), mem, root, "manager", inst.ID); readable || refused {
		t.Errorf("remoteonlyRefusedSince for an instance with no creation time = (readable %v, refused %v), want (false, false)", readable, refused)
	}
	if remoteonlyRunDelivers(t.Context(), mem, root, "manager", inst.ID) {
		t.Error("a refusal of unknown age made the run deliver, want not")
	}
}

func TestWorkDoneBody_ByteIdenticalWithModeOff(t *testing.T) {
	today := fmt.Sprintf("All %d steps complete for formula %s.", 3, "f")
	if today != "All 3 steps complete for formula f." {
		t.Fatalf("reference body drifted: %q", today)
	}
	if got := workDoneBody(3, "f", ""); got != today {
		t.Errorf("workDoneBody(3, \"f\", \"\") = %q, want today's body %q", got, today)
	}
	sentence := "Delivered on branch b at 0123456789abcdef0123456789abcdef01234567."
	if got, want := workDoneBody(3, "f", sentence), today+" "+sentence; got != want {
		t.Errorf("workDoneBody with a sentence = %q, want %q", got, want)
	}
}
