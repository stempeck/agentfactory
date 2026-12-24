//go:build !integration

package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
)

const ddgBranch = "feat/ui"

func TestDecisionDestination_RuleOneOnlyForRenderedForms(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	disNoRepo(t)
	disPRList(t)
	disStates(t, func(int) (string, error) { return "OPEN", nil })
	ddgAgents(t, f, "carol", "dave", "erin", "frank", "grace", "henry", "ivan")

	gate := func(raiser string, run decision.Run, file, branch string) string {
		spec := dlSpec(decision.KindGate, "Gate of "+raiser, raiser, run, false)
		spec.Description.Options = decision.GateOptions()
		spec.Description.Source.File = "src/" + raiser + ".md"
		spec.Description.Destination.File = file
		spec.Description.Branch = branch
		id := f.raise(spec)
		f.answer(id, "approve")
		return id
	}

	rendered := gate("alice", f.formulaRun("alice", "web-design", ""), dlGateForm, "feat/a")
	iosDesign := gate("ivan", f.formulaRun("ivan", "ios-design", ""), dlGateForm, "feat/i")
	gherkin := gate("bob", f.formulaRun("bob", "gherkin-design", ""), dlGateForm, "feat/b")
	iosPath := gate("carol", f.formulaRun("carol", "web-design", ""), ".designs/x/feedback-form-v1.md", "feat/c")
	noFile := gate("dave", f.formulaRun("dave", "web-design", ""), "", "feat/d")
	erinRun := f.formulaRun("erin", "web-design", "")
	f.close(erinRun.Step, "")
	stepClosed := gate("erin", erinRun, dlGateForm, "feat/e")
	frankRun := f.formulaRun("frank", "web-design", "")
	f.close(frankRun.Instance, config.CloseReasonFormulaComplete)
	runEnded := gate("frank", frankRun, dlGateForm, "feat/f")
	f.worktree("wt-g", "henry", "feat/g")
	f.tenant("henry", "wt-g", "wt-g")
	f.formulaRun("henry", "fable-implement", "wt-g")
	coTenant := gate("grace", f.formulaRun("grace", "web-design", ""), dlGateForm, "feat/g")

	type want struct {
		name, rule, method, target string
	}
	rows := map[string]want{
		rendered:   {"web-design form, raiser holding", "1", decision.MethodGate, dlGateForm},
		iosDesign:  {"ios-design form, raiser holding", "1", decision.MethodGate, dlGateForm},
		gherkin:    {"gherkin-design run on the same path", "2", decision.MethodMail, "bob"},
		iosPath:    {"a feedback-form-v<N>.md path", "2", decision.MethodMail, "carol"},
		noFile:     {"no destination file", "2", decision.MethodMail, "dave"},
		stepClosed: {"raiser current but its step closed", "2", decision.MethodMail, "erin"},
		runEnded:   {"raiser's run ended, nobody on the branch", "5", decision.MethodGate, ""},
		coTenant:   {"raiser holding with a live co-tenant (Gotcha 23)", "2", decision.MethodMail, "grace"},
	}

	l, _ := f.list()
	for id, w := range rows {
		item := l.mustFind(t, id)
		if item.Destination.Method != w.method || item.Destination.Target != w.target {
			t.Errorf("list, %s: destination %s/%q, want %s/%q", w.name, item.Destination.Method, item.Destination.Target, w.method, w.target)
		}
	}

	_, doc := dp2Intake(t, f)
	got := map[string]dp2ToDeliver{}
	for _, e := range doc.Agents.ToDeliver {
		got[e.ID] = e
	}
	for id, w := range rows {
		if e, ok := got[id]; !ok || e.Rule != w.rule || e.Target != w.target {
			t.Errorf("intake to_deliver, %s: %+v (listed %v), want rule %s target %q", w.name, e, ok, w.rule, w.target)
		}
	}

	for _, id := range []string{rendered, iosDesign} {
		env, out := ddmDeliver(t, id, "--mail")
		ddmWantRefused(t, "rule 1, "+rows[id].name, env, out, ddmGateLine(id, dlGateForm))
	}
	env, out := ddmDeliver(t, runEnded, "--mail")
	ddmWantRefused(t, "rule 5", env, out, ddmRunEndedLine(runEnded))
	for _, id := range []string{gherkin, iosPath, noFile, stepClosed, coTenant} {
		env, out := ddmDeliver(t, id, "--mail")
		ddmWantOK(t, "deliver --mail, "+rows[id].name, env, out, id)
	}
}

// ddgAgents configures more agents than setupDecisionFactory's four, so each raiser is a real
// mail recipient.
func ddgAgents(t *testing.T, f *dlFix, names ...string) {
	t.Helper()
	agents := map[string]any{}
	for _, n := range append([]string{"supervisor", "manager", "alice", "bob"}, names...) {
		agents[n] = map[string]string{"type": "autonomous", "description": "test"}
		if err := os.MkdirAll(f.agentDir(n, ""), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	body, err := json.Marshal(map[string]any{"agents": agents})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(config.AgentsConfigPath(f.root), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

type ddgFix struct {
	f   *dlFix
	r   *dp2Repo
	id  string
	run decision.Run
}

// ddgBlankForm stands for the blank form a rendered formula pushes before its gate; it differs from
// every rendering, so the form commit changes the file.
const ddgBlankForm = "# Design Feedback - Iteration 2\n\n- Decision: ______\n"

// ddgGate is T7's fixture for a gate: feat/ui on origin tracks .agentfactory/factory.json (as a real
// checkout of this repository does) and the blank form, alice runs web-design in wt-a on feat/ui and
// is parked at its step, and the gate is answered approve at ddcAnswerAt.
func ddgGate(t *testing.T) *ddgFix {
	t.Helper()
	return ddgGateOf(t, "web-design")
}

func ddgGateOf(t *testing.T, formula string) *ddgFix {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)
	r.git(r.work, "fetch", "origin")
	r.git(r.work, "checkout", "-q", "-B", ddgBranch, "origin/main")
	r.write(r.work, map[string]string{".agentfactory/factory.json": "{}\n"})
	r.git(r.work, "add", "-f", ".agentfactory/factory.json")
	r.git(r.work, "commit", "-q", "-m", "track the factory marker")
	r.write(r.work, map[string]string{dlGateForm: ddgBlankForm})
	r.git(r.work, "add", dlGateForm)
	r.git(r.work, "commit", "-q", "-m", "push the blank feedback form")
	r.git(r.work, "push", "-q", "-u", "origin", ddgBranch)
	r.git(r.work, "ls-files", "--error-unmatch", ".agentfactory/factory.json", dlGateForm)

	r.worktreeOn("wt-a", "alice", ddgBranch)
	f.tenant("alice", "wt-a", "wt-a")
	run := f.formulaRun("alice", formula, "wt-a")
	spec := dlSpec(decision.KindGate, "Approve the prototype?", "alice", run, true)
	spec.Description.Options = decision.GateOptions()
	spec.Description.Branch = ddgBranch
	id := f.raise(spec)
	f.at(ddcAnswerAt)
	f.answer(id, "approve")
	return &ddgFix{f: f, r: r, id: id, run: run}
}

func (g *ddgFix) rendering() string {
	return decision.RenderGateForm(2, decision.GateAnswer{Verdict: "APPROVED", Note: "go with approve", Via: decisionViaCLI})
}

func (g *ddgFix) commitForm(t *testing.T, files map[string]string, date string) string {
	t.Helper()
	sha := g.r.commit(ddgBranch, files, "write the gate form", "GIT_COMMITTER_DATE="+date)
	g.r.push(ddgBranch)
	g.r.fetch()
	return sha
}

func ddgRefused(t *testing.T, g *ddgFix, env dp2Envelope, line string) {
	t.Helper()
	ddcRefused(t, env, line)
	ddcNoEvents(t, g.f, g.id)
}

func (g *ddgFix) notRenderingLine(sha string) string {
	return "commit " + sha + " does not hold af decision form " + g.id + "'s rendering at " + dlGateForm
}

func TestDecisionDeliverCommit_GateFormMustEqualRendering(t *testing.T) {
	t.Run("the exact rendering is written with method gate", func(t *testing.T) {
		g := ddgGate(t)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		ddcSingleParentOn(t, g.r, g.r.work, sha, dlGateForm)
		rec := g.f.recorder()
		log := dp2RecordGit(t)
		ddcAccepted(t, ddcDeliver(t, g.id, "--commit", sha), g.id)
		p := ddcOneEvent(t, g.f, g.id)
		if p.Method != decision.MethodGate || p.State != decision.DeliveryWritten || p.Ref != sha || p.Note != "" || p.Rule != "" {
			t.Errorf("delivery = %+v, want method gate, state written, ref %s", p, sha)
		}
		argvs := log.argvs()
		if !slices.Contains(argvs, "show "+sha+":"+dlGateForm) {
			t.Errorf("git calls %q lack the content read show %s:%s", argvs, sha, dlGateForm)
		}
		for _, a := range argvs {
			if strings.HasPrefix(a, "diff-tree -p") {
				t.Errorf("the added-text check still ran for a gate form: %q", a)
			}
		}
		if rec.patches != 0 {
			t.Errorf("deliver --commit patched %d record(s)", rec.patches)
		}
	})

	t.Run("one extra newline is refused", func(t *testing.T) {
		g := ddgGate(t)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering() + "\n"}, ddcLater)
		ddgRefused(t, g, ddcDeliver(t, g.id, "--commit", sha), g.notRenderingLine(sha))
	})

	differs := map[string]func(string) string{
		"the final newline dropped": func(s string) string { return strings.TrimSuffix(s, "\n") },
		"a reworded note":           func(s string) string { return strings.Replace(s, "go with approve", "go with approval", 1) },
		"CRLF line ends":            func(s string) string { return strings.ReplaceAll(s, "\n", "\r\n") },
		"another iteration":         func(s string) string { return strings.Replace(s, "Iteration 2", "Iteration 1", 1) },
		"another verdict":           func(s string) string { return strings.Replace(s, "APPROVED", "REJECTED", 1) },
		"another door":              func(s string) string { return strings.Replace(s, "the af command line", "web", 1) },
	}
	for name, mutate := range differs {
		t.Run(name+" is refused", func(t *testing.T) {
			g := ddgGate(t)
			sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
			orig := decisionGit
			dp2InstallGit(t, func(ctx context.Context, dir string, args ...string) (string, int, error) {
				out, code, err := orig(ctx, dir, args...)
				if len(args) > 0 && args[0] == "show" {
					out = mutate(out)
				}
				return out, code, err
			})
			ddgRefused(t, g, ddcDeliver(t, g.id, "--commit", sha), g.notRenderingLine(sha))
		})
	}

	t.Run("a commit that deletes the form is refused", func(t *testing.T) {
		g := ddgGate(t)
		g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		g.r.git(g.r.work, "rm", "-q", dlGateForm)
		g.r.gitEnv(g.r.work, []string{"GIT_COMMITTER_DATE=" + ddcLater}, "commit", "-q", "-m", "drop the form")
		g.r.push(ddgBranch)
		g.r.fetch()
		sha := g.r.head("HEAD")
		ddgRefused(t, g, ddcDeliver(t, g.id, "--commit", sha), "commit "+sha+" holds no "+dlGateForm)
	})

	t.Run("protective: the form and another path", func(t *testing.T) {
		g := ddgGate(t)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering(), "notes.md": "x\n"}, ddcLater)
		ddcRefused(t, ddcDeliver(t, g.id, "--commit", sha), "commit "+sha+" must change exactly "+dlGateForm)
	})

	t.Run("protective: a commit older than the answer", func(t *testing.T) {
		g := ddgGate(t)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, "2026-12-01T09:00:00Z")
		ddcRefused(t, ddcDeliver(t, g.id, "--commit", sha), "commit "+sha+" is older than the answer to decision "+g.id)
	})

	t.Run("protective: another agent live on the branch", func(t *testing.T) {
		g := ddgGate(t)
		g.r.worktreeOn("wt-b", "bob", ddgBranch)
		g.f.tenant("bob", "wt-b", "wt-b")
		g.f.formulaRun("bob", "fable-implement", "wt-b")
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		ddcRefused(t, ddcDeliver(t, g.id, "--commit", sha), "bob is working on branch "+ddgBranch+"; a commit there would break its next push")
	})

	t.Run("protective: the raiser live in a second worktree on another run", func(t *testing.T) {
		g := ddgGate(t)
		g.r.worktreeOn("wt-a2", "alice", ddgBranch)
		g.f.tenant("alice", "wt-a2", "wt-a2")
		g.f.formulaRun("alice", "web-design", "wt-a2")
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		ddcRefused(t, ddcDeliver(t, g.id, "--commit", sha), "alice is working on branch "+ddgBranch+"; a commit there would break its next push")
	})
}

func TestDecisionDeliverCommit_GateParentMustHoldForm(t *testing.T) {
	parentHolds := func(g *ddgFix, sha string) bool {
		_, code := g.r.gitExit(g.r.work, nil, "cat-file", "-e", sha+"^:"+dlGateForm)
		return code == 0
	}

	t.Run("a form added on a parent that lacks it is refused", func(t *testing.T) {
		g := ddgGate(t)
		g.r.git(g.r.work, "checkout", "-q", ddgBranch)
		g.r.git(g.r.work, "rm", "-q", dlGateForm)
		g.r.gitEnv(g.r.work, []string{"GIT_COMMITTER_DATE=" + ddcLater}, "commit", "-q", "-m", "drop the blank form")
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		ddcSingleParentOn(t, g.r, g.r.work, sha, dlGateForm)
		if parentHolds(g, sha) {
			t.Fatalf("fixture: %s's parent holds %s", sha, dlGateForm)
		}
		ddgRefused(t, g, ddcDeliver(t, g.id, "--commit", sha),
			"commit "+sha+"'s parent holds no "+dlGateForm+"; the form must be the one the agent pushed")
	})

	t.Run("control: a parent holding the blank form is delivered", func(t *testing.T) {
		g := ddgGate(t)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		if !parentHolds(g, sha) {
			t.Fatalf("fixture: %s's parent lacks %s", sha, dlGateForm)
		}
		ddcAccepted(t, ddcDeliver(t, g.id, "--commit", sha), g.id)
		if p := ddcOneEvent(t, g.f, g.id); p.Method != decision.MethodGate || p.State != decision.DeliveryWritten || p.Ref != sha {
			t.Errorf("delivery = %+v, want method gate, state written, ref %s", p, sha)
		}
	})
}

func TestDecisionDeliverCommit_GateWrittenForEveryRenderedFormula(t *testing.T) {
	for _, formula := range []string{"ios-design", "web-design"} {
		t.Run(formula, func(t *testing.T) {
			g := ddgGateOf(t, formula)
			sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
			ddcAccepted(t, ddcDeliver(t, g.id, "--commit", sha), g.id)
			if p := ddcOneEvent(t, g.f, g.id); p.Method != decision.MethodGate || p.State != decision.DeliveryWritten || p.Ref != sha {
				t.Errorf("delivery = %+v, want method gate, state written, ref %s", p, sha)
			}
		})
	}
}

// ddgFailMail fails every mail create, so the "written" notice cannot be filed while the decision's
// own events still are.
type ddgFailMail struct{ issuestore.Store }

func (s *ddgFailMail) Create(ctx context.Context, p issuestore.CreateParams) (issuestore.Issue, error) {
	if slices.Contains(p.Labels, "mail:true") {
		return issuestore.Issue{}, errors.New("mail store unavailable")
	}
	return s.Store.Create(ctx, p)
}

func (g *ddgFix) live(root string) {
	name := session.SessionName("alice")
	g.f.fake.present[name] = true
	if g.f.fake.env == nil {
		g.f.fake.env = map[string]map[string]string{}
	}
	g.f.fake.env[name] = map[string]string{"AF_ROOT": root}
}

func TestDecisionDeliverCommit_GateMailsLiveRaiser(t *testing.T) {
	subject := func(g *ddgFix) string { return "DECISION " + g.id + " written: Approve the prototype?" }

	t.Run("a live raiser is mailed after the delivery is recorded", func(t *testing.T) {
		g := ddgGate(t)
		g.live(g.f.root)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		before := ddmMails(t, g.f, "alice")
		out, err := execDecision(t, "", "deliver", g.id, "--commit", sha)
		if err != nil {
			t.Fatalf("deliver --commit: %v\n%s", err, out)
		}
		mails := ddmNewMails(t, g.f, "alice", before)
		if len(mails) != 1 {
			t.Fatalf("alice got %d new mails, want 1", len(mails))
		}
		m := mails[0]
		if m.Title != subject(g) || !slices.Contains(m.Labels, "from:supervisor") {
			t.Errorf("mail title %q labels %v, want %q from supervisor", m.Title, m.Labels, subject(g))
		}
		for _, part := range []string{dlGateForm, ddgBranch, sha, "pull and re-run the consensus check"} {
			if !strings.Contains(m.Description, part) {
				t.Errorf("mail body %q does not hold %q", m.Description, part)
			}
		}
		lines := dvLines(out)
		if len(lines) != 2 || lines[0] != g.id || !strings.Contains(lines[1], "alice: "+subject(g)) {
			t.Errorf("output lines = %q, want the id then the notified line for alice", lines)
		}
		evs := dp2DeliveryEvents(t, g.f, g.id)
		if len(evs) != 1 || evs[0].Payload.Method != decision.MethodGate {
			t.Fatalf("delivery events = %+v, want exactly the gate delivery (the mail is not a ledger fact)", evs)
		}
		if !evs[0].At.Before(m.CreatedAt) {
			t.Errorf("the delivery (%s) was not recorded before the mail (%s)", evs[0].At, m.CreatedAt)
		}
	})

	t.Run("--json carries the notified line in reason", func(t *testing.T) {
		g := ddgGate(t)
		g.live(g.f.root)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		env := ddcDeliver(t, g.id, "--commit", sha)
		if env.State != "ok" || !strings.Contains(env.Reason, "alice: "+subject(g)) {
			t.Errorf("envelope = %+v, want ok with the notified line in reason", env)
		}
	})

	for name, setup := range map[string]func(g *ddgFix){
		"a stopped raiser":             func(g *ddgFix) {},
		"a session of another factory": func(g *ddgFix) { g.live("/elsewhere") },
	} {
		t.Run(name+" gets no mail", func(t *testing.T) {
			g := ddgGate(t)
			setup(g)
			sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
			before := ddmMails(t, g.f, "alice")
			out, err := execDecision(t, "", "deliver", g.id, "--commit", sha)
			if err != nil {
				t.Fatalf("deliver --commit: %v\n%s", err, out)
			}
			if n := len(ddmNewMails(t, g.f, "alice", before)); n != 0 {
				t.Errorf("alice got %d mails, want none", n)
			}
			if lines := dvLines(out); len(lines) != 1 || lines[0] != g.id {
				t.Errorf("output = %q, want only the id", out)
			}
			if p := ddcOneEvent(t, g.f, g.id); p.Method != decision.MethodGate {
				t.Errorf("delivery = %+v, want method gate", p)
			}
		})
	}

	t.Run("an unreadable session is printed, not silently skipped", func(t *testing.T) {
		g := ddgGate(t)
		g.f.fake.hasSessionErr[session.SessionName("alice")] = errors.New("tmux server unreachable")
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		before := ddmMails(t, g.f, "alice")
		out, err := execDecision(t, "", "deliver", g.id, "--commit", sha)
		if err != nil {
			t.Fatalf("an unreadable session failed the verb: %v\n%s", err, out)
		}
		if n := len(ddmNewMails(t, g.f, "alice", before)); n != 0 {
			t.Errorf("alice got %d mails, want none", n)
		}
		lines := dvLines(out)
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "Not delivered to alice: "+subject(g)) || !strings.Contains(lines[1], "tmux server unreachable") {
			t.Errorf("output lines = %q, want the id then a not-delivered line naming the liveness error", lines)
		}
		if p := ddcOneEvent(t, g.f, g.id); p.Method != decision.MethodGate || p.State != decision.DeliveryWritten {
			t.Errorf("delivery = %+v, want gate/written", p)
		}
	})

	t.Run("a failed send is printed and the delivery stays recorded", func(t *testing.T) {
		g := ddgGate(t)
		g.live(g.f.root)
		sha := g.commitForm(t, map[string]string{dlGateForm: g.rendering()}, ddcLater)
		dp2InstallStore(g.f, &ddgFailMail{g.f.store})
		out, err := execDecision(t, "", "deliver", g.id, "--commit", sha)
		if err != nil {
			t.Fatalf("a failed notice failed the verb: %v\n%s", err, out)
		}
		lines := dvLines(out)
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "Not delivered to alice: "+subject(g)) || !strings.Contains(lines[1], "mail store unavailable") {
			t.Errorf("output lines = %q, want the id then the failed-send line", lines)
		}
		if p := ddcOneEvent(t, g.f, g.id); p.Method != decision.MethodGate || p.State != decision.DeliveryWritten {
			t.Errorf("delivery = %+v, want gate/written", p)
		}
	})
}

func TestDecisionDeliverCommit_GateRaiserNotHoldingRefused(t *testing.T) {
	raise := func(t *testing.T) (*dlFix, string, decision.Run) {
		f := dlSetup(t)
		dp2Seams(t)
		id, run := dfGate(f, "web-design", dlGateForm)
		f.answer(id, "approve")
		return f, id, run
	}
	rows := map[string]func(f *dlFix, run decision.Run){
		"its step closed": func(f *dlFix, run decision.Run) { f.close(run.Step, "") },
		"its run closed":  func(f *dlFix, run decision.Run) { f.close(run.Instance, config.CloseReasonFormulaComplete) },
		"another run hooked": func(f *dlFix, run decision.Run) {
			writeRuntimeFile(t, f.agentDir("alice", ""), "hooked_formula", "mem-other")
		},
		"hooked_formula gone": func(f *dlFix, run decision.Run) {
			_ = os.Remove(filepath.Join(f.agentDir("alice", ""), ".runtime", "hooked_formula"))
		},
	}
	for name, unpark := range rows {
		t.Run(name, func(t *testing.T) {
			f, id, run := raise(t)
			unpark(f, run)
			gitLog := dp2NoGit(t)
			env := ddcDeliver(t, id, "--commit", ddcValidSha)
			if env.State != "refused" || env.Reason == ddcGateLine || !strings.Contains(env.Reason, "is not parked at its gate") {
				t.Errorf("envelope = %+v, want a refusal saying the raiser is not parked at its gate", env)
			}
			if calls := gitLog.argvs(); len(calls) != 0 {
				t.Errorf("git ran before the holding refusal: %q", calls)
			}
			ddcNoEvents(t, f, id)
		})
	}

	t.Run("control: a parked raiser's gate reaches git", func(t *testing.T) {
		_, id, _ := raise(t)
		dp2StubDefaultBranch(t, "main")
		fake := dp2FakeGit(t, func(string, []string) (string, int, error) { return "", 128, nil })
		ddcDeliver(t, id, "--commit", ddcValidSha)
		if got, want := ddcFirstGitArgv(t, fake), "rev-parse --verify --end-of-options "+ddcValidSha+"^{commit}"; got != want {
			t.Errorf("first git call = %q, want %q", got, want)
		}
	})
}
