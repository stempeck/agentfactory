//go:build !integration

package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
	"github.com/stempeck/agentfactory/internal/mail"
)

const (
	dsgCreateRefusal = "decision records are created only by af decision verbs"
	dsgCloseRefusal  = "decision records are closed only by af decision verbs"
	dsgPatchRefusal  = "decision records are never patched"
)

// dsgSeedDecision writes a decision root and two events straight into the inner store, past the
// guard. The records are built by hand to the RootParams/EventParams contract (labels, operator
// assignee, task type, normal priority, JSON descriptions of the decision package's own types), so
// the seed does not depend on the builders under test elsewhere.
func dsgSeedDecision(t *testing.T, s *memstore.Store, raisedBy string) (issuestore.Issue, []issuestore.Issue) {
	t.Helper()
	ctx := context.Background()
	desc, err := json.Marshal(decision.RootDescription{
		V:           decision.Version,
		Question:    "Which way?",
		Options:     []decision.Option{{Key: "a", Label: "Left"}, {Key: "b", Label: "Right"}},
		Source:      decision.Source{Label: "mail"},
		RaisedBy:    raisedBy,
		Destination: decision.Destination{Method: decision.MethodMail, Target: raisedBy},
	})
	if err != nil {
		t.Fatal(err)
	}
	root, err := s.Create(ctx, issuestore.CreateParams{
		Title:       "Pick a direction",
		Description: string(desc),
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Assignee:    decision.Assignee,
		Actor:       raisedBy,
		Labels: []string{
			decision.LabelDecision,
			decision.LabelKindPrefix + string(decision.KindMail),
			decision.LabelDetectedPrefix + string(decision.DetectedAgent),
			decision.LabelRaisedByPrefix + raisedBy,
		},
	})
	if err != nil {
		t.Fatalf("seeding decision root: %v", err)
	}
	var events []issuestore.Issue
	for _, p := range []decision.Payload{
		decision.RaisedEvent{Actor: raisedBy, Via: "agent"},
		decision.NoteEvent{Actor: "supervisor", Via: "chat", Text: "seen"},
	} {
		body, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		actor, via := p.Attribution()
		ev, err := s.Create(ctx, issuestore.CreateParams{
			Title:       string(p.EventType()),
			Description: string(body),
			Type:        issuestore.TypeTask,
			Priority:    issuestore.PriorityNormal,
			Parent:      root.ID,
			Assignee:    decision.Assignee,
			Actor:       actor,
			Labels: []string{
				decision.LabelEvent,
				decision.LabelEventTypePrefix + string(p.EventType()),
				decision.LabelViaPrefix + via,
			},
		})
		if err != nil {
			t.Fatalf("seeding %s event: %v", p.EventType(), err)
		}
		events = append(events, ev)
	}
	return root, events
}

func dsgSeedSweep(t *testing.T, s *memstore.Store) issuestore.Issue {
	t.Helper()
	sw, err := s.Create(context.Background(), issuestore.CreateParams{
		Title:       "sweep",
		Description: "{}",
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Assignee:    decision.Assignee,
		Labels:      []string{decision.LabelSweep},
	})
	if err != nil {
		t.Fatalf("seeding sweep record: %v", err)
	}
	return sw
}

// dsgSeedAll returns one record per guarded label: a root, an event and a sweep record.
func dsgSeedAll(t *testing.T, s *memstore.Store) map[string]issuestore.Issue {
	t.Helper()
	root, events := dsgSeedDecision(t, s, "alice")
	return map[string]issuestore.Issue{
		decision.LabelDecision: root,
		decision.LabelEvent:    events[0],
		decision.LabelSweep:    dsgSeedSweep(t, s),
	}
}

func dsgCount(t *testing.T, s *memstore.Store) int {
	t.Helper()
	all, err := s.List(context.Background(), issuestore.Filter{IncludeAllAgents: true, IncludeClosed: true})
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

func dsgGet(t *testing.T, s *memstore.Store, id string) issuestore.Issue {
	t.Helper()
	iss, err := s.Get(context.Background(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return iss
}

// dsgAliceFactory builds the decision factory, installs the guarded store and stands in alice's
// directory as a plain process (no AF_ROLE, no tmux), which is the operator for callerAuthority.
func dsgAliceFactory(t *testing.T) (string, *memstore.Store) {
	t.Helper()
	root := setupDecisionFactory(t)
	inner := installGuardedMemStore(t)
	t.Setenv("AF_ROLE", "")
	t.Setenv("AF_ACTOR", "")
	t.Setenv("TMUX", "")
	t.Chdir(filepath.Join(root, ".agentfactory", "agents", "alice"))
	return root, inner
}

func dsgBeadClose(t *testing.T, id string) error {
	t.Helper()
	c := &cobra.Command{Use: "close", RunE: runBeadClose}
	c.Flags().String("reason", "", "")
	c.SetContext(context.Background())
	return runBeadClose(c, []string{id})
}

func dsgBeadUpdate(t *testing.T, id, notes string) error {
	t.Helper()
	c := &cobra.Command{Use: "update", RunE: runBeadUpdate}
	c.Flags().String("notes", "", "")
	c.SetContext(context.Background())
	if err := c.Flags().Set("notes", notes); err != nil {
		t.Fatal(err)
	}
	return runBeadUpdate(c, []string{id})
}

// dsgProbeStore fails Get with a chosen error and counts the calls that reach Close and Patch, so a
// test can prove the guard never forwards a write it could not classify.
type dsgProbeStore struct {
	issuestore.Store
	getErr      error
	closeCalls  int
	patchCalls  int
	failEventCr bool
}

func (p *dsgProbeStore) Get(ctx context.Context, id string) (issuestore.Issue, error) {
	if p.getErr != nil {
		return issuestore.Issue{}, p.getErr
	}
	return p.Store.Get(ctx, id)
}

func (p *dsgProbeStore) Create(ctx context.Context, params issuestore.CreateParams) (issuestore.Issue, error) {
	if p.failEventCr {
		for _, l := range params.Labels {
			if l == decision.LabelEvent {
				return issuestore.Issue{}, errors.New("event write failed")
			}
		}
	}
	return p.Store.Create(ctx, params)
}

func (p *dsgProbeStore) Close(ctx context.Context, id, reason string) error {
	p.closeCalls++
	return p.Store.Close(ctx, id, reason)
}

func (p *dsgProbeStore) Patch(ctx context.Context, id string, patch issuestore.Patch) error {
	p.patchCalls++
	return p.Store.Patch(ctx, id, patch)
}

func dsgGuardLayers(s issuestore.Store) (int, issuestore.Store) {
	n := 0
	for {
		switch g := s.(type) {
		case decisionRecordGuard:
			s = g.Store
		case *decisionRecordGuard:
			s = g.Store
		default:
			return n, s
		}
		n++
	}
}

func TestDecisionStoreGuard_RefusesGenericCreateAndClose(t *testing.T) {
	_, inner := dsgAliceFactory(t)
	seeded := dsgSeedAll(t, inner)
	ctx := context.Background()

	for _, role := range []string{"", "operator"} {
		t.Setenv("AF_ROLE", role)
		for _, labels := range []string{decision.LabelDecision, decision.LabelEvent, decision.LabelSweep, "foo," + decision.LabelDecision} {
			before := dsgCount(t, inner)
			c := newBeadCreateCmd(t)
			_ = c.Flags().Set("title", "forged")
			_ = c.Flags().Set("type", "task")
			_ = c.Flags().Set("labels", labels)
			err := runBeadCreate(c, nil)
			if err == nil || !strings.Contains(err.Error(), dsgCreateRefusal) {
				t.Errorf("AF_ROLE=%q bead create --labels %s: err = %v, want it to carry %q", role, labels, err, dsgCreateRefusal)
			}
			if after := dsgCount(t, inner); after != before {
				t.Errorf("AF_ROLE=%q bead create --labels %s: store grew from %d to %d records", role, labels, before, after)
			}
		}
	}
	t.Setenv("AF_ROLE", "")

	for label, rec := range seeded {
		err := dsgBeadClose(t, rec.ID)
		if err == nil || !strings.Contains(err.Error(), dsgCloseRefusal) {
			t.Errorf("bead close on a %s record: err = %v, want it to carry %q", label, err, dsgCloseRefusal)
		}
		if got := dsgGet(t, inner, rec.ID); got.Status != issuestore.StatusOpen {
			t.Errorf("bead close on a %s record: status = %q, want it still open", label, got.Status)
		}
	}

	before := dsgCount(t, inner)
	c := newBeadCreateCmd(t)
	_ = c.Flags().Set("title", "ordinary")
	_ = c.Flags().Set("type", "task")
	_ = c.Flags().Set("labels", "dsg-plain")
	if err := runBeadCreate(c, nil); err != nil {
		t.Fatalf("an ordinary bead create must still work: %v", err)
	}
	if after := dsgCount(t, inner); after != before+1 {
		t.Fatalf("an ordinary bead create must add one record: %d -> %d", before, after)
	}
	plain, err := inner.List(ctx, issuestore.Filter{Labels: []string{"dsg-plain"}, IncludeAllAgents: true})
	if err != nil || len(plain) != 1 {
		t.Fatalf("listing the ordinary bead: %v (%d found)", err, len(plain))
	}
	if err := dsgBeadClose(t, plain[0].ID); err != nil {
		t.Errorf("an ordinary bead close must still work: %v", err)
	}
	if got := dsgGet(t, inner, plain[0].ID); got.Status != issuestore.StatusClosed {
		t.Errorf("ordinary bead status = %q, want closed", got.Status)
	}

	if err := dsgBeadClose(t, "mem-nope"); !errors.Is(err, issuestore.ErrNotFound) {
		t.Errorf("closing an unknown id: err = %v, want ErrNotFound passed through from the inner store", err)
	}

	errBoom := errors.New("store unreadable")
	probe := &dsgProbeStore{Store: inner, getErr: errBoom}
	err = decisionRecordGuard{probe}.Close(ctx, seeded[decision.LabelDecision].ID, "")
	if !errors.Is(err, errBoom) {
		t.Errorf("Close when Get fails: err = %v, want the Get error %v", err, errBoom)
	}
	if probe.closeCalls != 0 {
		t.Errorf("Close when Get fails reached the inner Close %d time(s), want 0", probe.closeCalls)
	}
}

func TestDecisionStoreGuard_RefusesGenericPatch(t *testing.T) {
	_, inner := dsgAliceFactory(t)
	seeded := dsgSeedAll(t, inner)
	ctx := context.Background()

	handle := reflect.TypeOf((*decisionRecordStore)(nil)).Elem()
	if _, ok := handle.MethodByName("Patch"); ok {
		t.Error("decisionRecordStore must not carry Patch: decision records are append-only")
	}
	var names []string
	for i := 0; i < handle.NumMethod(); i++ {
		names = append(names, handle.Method(i).Name)
	}
	sort.Strings(names)
	if want := []string{"Close", "Create", "Get", "List"}; !reflect.DeepEqual(names, want) {
		t.Errorf("decisionRecordStore methods = %v, want exactly %v", names, want)
	}

	for label, rec := range seeded {
		err := dsgBeadUpdate(t, rec.ID, "x")
		if err == nil || !strings.Contains(err.Error(), dsgPatchRefusal) {
			t.Errorf("bead update on a %s record: err = %v, want it to carry %q", label, err, dsgPatchRefusal)
		}
		if got := dsgGet(t, inner, rec.ID); got.Notes != rec.Notes {
			t.Errorf("bead update on a %s record changed Notes from %q to %q", label, rec.Notes, got.Notes)
		}
	}

	plain, err := inner.Create(ctx, issuestore.CreateParams{Title: "ordinary", Type: issuestore.TypeTask, Priority: issuestore.PriorityNormal})
	if err != nil {
		t.Fatal(err)
	}
	if err := dsgBeadUpdate(t, plain.ID, "x"); err != nil {
		t.Errorf("an ordinary bead update must still work: %v", err)
	}
	if got := dsgGet(t, inner, plain.ID); got.Notes != "x" {
		t.Errorf("ordinary bead Notes = %q, want %q", got.Notes, "x")
	}

	if err := dsgBeadUpdate(t, "mem-nope", "x"); !errors.Is(err, issuestore.ErrNotFound) {
		t.Errorf("updating an unknown id: err = %v, want ErrNotFound passed through from the inner store", err)
	}

	errBoom := errors.New("store unreadable")
	probe := &dsgProbeStore{Store: inner, getErr: errBoom}
	notes := "x"
	err = decisionRecordGuard{probe}.Patch(ctx, seeded[decision.LabelDecision].ID, issuestore.Patch{Notes: &notes})
	if !errors.Is(err, errBoom) {
		t.Errorf("Patch when Get fails: err = %v, want the Get error %v", err, errBoom)
	}
	if probe.patchCalls != 0 {
		t.Errorf("Patch when Get fails reached the inner Patch %d time(s), want 0", probe.patchCalls)
	}
}

func TestDecisionStoreGuard_MailDeleteRefused(t *testing.T) {
	_, inner := dsgAliceFactory(t)
	root, events := dsgSeedDecision(t, inner, "alice")

	for _, id := range []string{root.ID, events[0].ID} {
		_, err := invokeMailDelete(t, id)
		want := "marking read " + id + ": " + dsgCloseRefusal
		if err == nil || err.Error() != want {
			t.Errorf("mail delete %s: err = %v, want exactly %q", id, err, want)
		}
		if errors.Is(err, mail.ErrMessageNotFound) {
			t.Errorf("mail delete %s: the refusal must not read as message-not-found", id)
		}
		if errors.Is(err, issuestore.ErrNotFound) {
			t.Errorf("mail delete %s: the refusal must not wrap ErrNotFound", id)
		}
		if got := dsgGet(t, inner, id); got.Status != issuestore.StatusOpen {
			t.Errorf("mail delete %s: status = %q, want it still open", id, got.Status)
		}
	}

	msg := seedMailFor(t, inner, "alice", "bob", "hello", "body", issuestore.PriorityNormal)
	if _, err := invokeMailDelete(t, msg); err != nil {
		t.Errorf("deleting a real mail must still work: %v", err)
	}
	if got := dsgGet(t, inner, msg); got.Status != issuestore.StatusClosed {
		t.Errorf("real mail status = %q, want closed", got.Status)
	}
}

func TestDecisionStoreGuard_DoneGateRefusedBeforeStepClose(t *testing.T) {
	type fixture struct {
		workDir  string
		inner    *memstore.Store
		instance issuestore.Issue
		step     issuestore.Issue
		root     issuestore.Issue
		events   []issuestore.Issue
	}
	setup := func(t *testing.T, stepAlreadyClosed bool) fixture {
		t.Helper()
		dir := setupTestFactoryForDone(t, "manager")
		f := fixture{workDir: filepath.Join(dir, ".agentfactory", "agents", "manager")}
		f.inner = installGuardedMemStore(t)
		ctx := context.Background()
		var err error
		f.instance, err = f.inner.Create(ctx, issuestore.CreateParams{
			Title:  "Formula: decision-gate-test",
			Type:   issuestore.TypeEpic,
			Labels: []string{"formula-instance"},
		})
		if err != nil {
			t.Fatal(err)
		}
		f.step, err = f.inner.Create(ctx, issuestore.CreateParams{
			Title:    "Step: GATE approval",
			Parent:   f.instance.ID,
			Type:     issuestore.TypeTask,
			Labels:   []string{"formula-step"},
			Assignee: "manager",
		})
		if err != nil {
			t.Fatal(err)
		}
		if stepAlreadyClosed {
			if err := f.inner.Close(ctx, f.step.ID, ""); err != nil {
				t.Fatal(err)
			}
		}
		f.root, f.events = dsgSeedDecision(t, f.inner, "manager")
		writeRuntimeFile(t, f.workDir, "hooked_formula", f.instance.ID)
		writeStepPrimed(f.workDir, f.step.ID, "")
		return f
	}
	runGate := func(t *testing.T, f fixture, gate string) (string, error) {
		t.Helper()
		var err error
		out := captureStdout(t, func() { err = runDoneCore(context.Background(), f.workDir, true, gate) })
		return out, err
	}

	t.Run("gate is a decision root", func(t *testing.T) {
		f := setup(t, false)
		out, err := runGate(t, f, f.root.ID)
		if err == nil || !strings.Contains(err.Error(), dsgCloseRefusal) {
			t.Errorf("af done --phase-complete --gate <decision>: err = %v, want it to carry %q", err, dsgCloseRefusal)
		}
		if got := dsgGet(t, f.inner, f.step.ID); got.Status != issuestore.StatusOpen {
			t.Errorf("step status = %q, want it still open: the refusal must come before the step close", got.Status)
		}
		if _, statErr := os.Stat(filepath.Join(f.workDir, ".runtime", "last_closed_step")); !os.IsNotExist(statErr) {
			t.Errorf(".runtime/last_closed_step was written for a refused af done (stat err: %v)", statErr)
		}
		if strings.Contains(out, "Phase complete") {
			t.Errorf("a refused gate must not report the phase complete; stdout:\n%s", out)
		}
		if got := dsgGet(t, f.inner, f.root.ID); got.Status != issuestore.StatusOpen {
			t.Errorf("decision root status = %q, want it still open", got.Status)
		}
	})

	t.Run("gate is a decision event", func(t *testing.T) {
		f := setup(t, false)
		_, err := runGate(t, f, f.events[0].ID)
		if err == nil || !strings.Contains(err.Error(), dsgCloseRefusal) {
			t.Errorf("af done --phase-complete --gate <event>: err = %v, want it to carry %q", err, dsgCloseRefusal)
		}
		if got := dsgGet(t, f.inner, f.step.ID); got.Status != issuestore.StatusOpen {
			t.Errorf("step status = %q, want it still open", got.Status)
		}
		if _, statErr := os.Stat(filepath.Join(f.workDir, ".runtime", "last_closed_step")); !os.IsNotExist(statErr) {
			t.Errorf(".runtime/last_closed_step was written for a refused af done (stat err: %v)", statErr)
		}
	})

	t.Run("all steps complete and the gate is a decision root", func(t *testing.T) {
		f := setup(t, true)
		_, err := runGate(t, f, f.root.ID)
		if err == nil || !strings.Contains(err.Error(), dsgCloseRefusal) {
			t.Errorf("af done on a finished run with a decision gate: err = %v, want it to carry %q", err, dsgCloseRefusal)
		}
		if got := dsgGet(t, f.inner, f.instance.ID); got.Status.IsTerminal() {
			t.Errorf("formula instance status = %q, want it not closed by a refused af done", got.Status)
		}
		if _, statErr := os.Stat(filepath.Join(f.workDir, ".runtime", "hooked_formula")); statErr != nil {
			t.Errorf(".runtime/hooked_formula must survive a refused af done: %v", statErr)
		}
	})
}

func TestDecisionStoreGuard_ProductionConstructorsWrap(t *testing.T) {
	ctx := context.Background()

	mem := memstore.New()
	if h := unguardedDecisionStore(decisionRecordGuard{decisionRecordGuard{mem}}); h != decisionRecordStore(mem) {
		t.Errorf("unguardedDecisionStore over two guard layers = %T, want the inner *memstore.Store (unwrap in a loop)", h)
	}

	origActive := storeGuardActive
	t.Cleanup(func() { storeGuardActive = origActive })

	storeGuardActive = true
	for name, open := range map[string]func() (issuestore.Store, error){
		"newIssueStore":   func() (issuestore.Store, error) { return newIssueStore(t.TempDir(), "a") },
		"newIssueStoreAt": func() (issuestore.Store, error) { return newIssueStoreAt(t.TempDir(), "a") },
	} {
		s, err := open()
		if err != nil {
			t.Fatalf("%s (storeGuardActive=true): %v", name, err)
		}
		if n, in := dsgGuardLayers(s); n != 1 {
			t.Errorf("%s (storeGuardActive=true): %d decisionRecordGuard layer(s) over %T, want exactly 1", name, n, in)
		}
	}

	dsgRequireOpenerSeam(t)

	root := setupDecisionFactory(t)
	type openCall struct{ root, actor string }
	var calls []openCall
	origOpen := openMCPStore
	t.Cleanup(func() { openMCPStore = origOpen })
	openMCPStore = func(r, actor string) (issuestore.Store, error) {
		calls = append(calls, openCall{r, actor})
		return memstore.NewWithActor(actor), nil
	}
	storeGuardActive = false

	for name, open := range map[string]func() (issuestore.Store, error){
		"newIssueStore":   func() (issuestore.Store, error) { return newIssueStore(root, "a") },
		"newIssueStoreAt": func() (issuestore.Store, error) { return newIssueStoreAt(root, "a") },
	} {
		calls = nil
		s, err := open()
		if err != nil {
			t.Fatalf("%s (storeGuardActive=false): %v", name, err)
		}
		n, in := dsgGuardLayers(s)
		if n != 1 {
			t.Errorf("%s (storeGuardActive=false): %d decisionRecordGuard layer(s) over %T, want exactly 1", name, n, in)
		}
		if len(calls) != 1 || !dsgSamePath(calls[0].root, root) || calls[0].actor != "a" {
			t.Errorf("%s (storeGuardActive=false): openMCPStore calls = %+v, want one call with (%s, a)", name, calls, root)
		}
		if _, err := s.Create(ctx, issuestore.CreateParams{Title: "forged", Type: issuestore.TypeTask, Labels: []string{decision.LabelDecision}}); err == nil || !strings.Contains(err.Error(), dsgCreateRefusal) {
			t.Errorf("%s (storeGuardActive=false): a generic decision:true Create gave %v, want the refusal", name, err)
		}
		handle := unguardedDecisionStore(s)
		if _, isGuard := handle.(decisionRecordGuard); isGuard {
			t.Errorf("%s: unguardedDecisionStore still returned a guard", name)
		}
		if _, err := handle.Create(ctx, issuestore.CreateParams{
			Title: "via the bypass", Type: issuestore.TypeTask, Priority: issuestore.PriorityNormal,
			Assignee: decision.Assignee, Labels: []string{decision.LabelDecision},
		}); err != nil {
			t.Errorf("%s: unguardedDecisionStore(result).Create(decision:true) = %v, want success", name, err)
		}
	}

	errBoom := errors.New("server would not start")
	openMCPStore = func(string, string) (issuestore.Store, error) { return nil, errBoom }
	s, err := newIssueStoreAt(root, "a")
	if !errors.Is(err, errBoom) {
		t.Errorf("newIssueStoreAt when the opener fails: err = %v, want %v", err, errBoom)
	}
	if s != nil {
		t.Errorf("newIssueStoreAt when the opener fails returned a non-nil %T; a wrapped nil store is a non-nil interface", s)
	}
}

// dsgRequireOpenerSeam stops the test before storeGuardActive is switched off unless
// newIssueStoreAt reaches the real store only through openMCPStore: with the switch off, a direct
// mcpstore.New call would spawn the operator's Python store server from a unit test (#317).
func dsgRequireOpenerSeam(t *testing.T) {
	t.Helper()
	path := filepath.Join(moduleRoot(t), "internal", "cmd", "helpers.go")
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var lit ast.Node
	for _, d := range file.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Names) != 1 || vs.Names[0].Name != "newIssueStoreAt" || len(vs.Values) != 1 {
				continue
			}
			lit = vs.Values[0]
		}
	}
	if lit == nil {
		t.Fatal("var newIssueStoreAt not found in helpers.go")
	}
	viaSeam, direct := false, false
	ast.Inspect(lit, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.Ident:
			if x.Name == "openMCPStore" {
				viaSeam = true
			}
		case *ast.SelectorExpr:
			if pkg, ok := x.X.(*ast.Ident); ok && pkg.Name == "mcpstore" && x.Sel.Name == "New" {
				direct = true
			}
		}
		return true
	})
	if !viaSeam || direct {
		t.Fatalf("newIssueStoreAt must open the real store through openMCPStore and never call mcpstore.New directly (File 9, B2-12): calls openMCPStore=%v, calls mcpstore.New=%v; not switching storeGuardActive off", viaSeam, direct)
	}
}

func dsgSamePath(a, b string) bool {
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	if errA != nil || errB != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	return ra == rb
}

func TestDecisionStoreGuard_DecisionVerbsBypass(t *testing.T) {
	ctx := context.Background()
	plain := memstore.New()
	if h := unguardedDecisionStore(plain); h != decisionRecordStore(plain) {
		t.Errorf("unguardedDecisionStore(unwrapped memstore) = %T, want the same store", h)
	}

	root, inner := dsgAliceFactory(t)
	aliceDir := filepath.Join(root, ".agentfactory", "agents", "alice")
	t.Setenv("AF_ROLE", "alice")
	out, err := execDecision(t, "", "raise", "--title", "Pick a direction", "--question", "Which way?", "--option", "a=Left", "--option", "b=Right")
	if err != nil {
		t.Fatalf("af decision raise through the guarded store: %v\n%s", err, out)
	}
	roots, err := inner.List(ctx, issuestore.Filter{Labels: []string{decision.LabelDecision}, IncludeAllAgents: true, IncludeClosed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(roots) != 1 {
		t.Fatalf("decision roots after raise = %d, want 1\n%s", len(roots), out)
	}
	raised, err := inner.List(ctx, issuestore.Filter{Parent: roots[0].ID, Labels: []string{decision.LabelEvent, decision.LabelEventTypePrefix + string(decision.EventRaised)}, IncludeAllAgents: true, IncludeClosed: true})
	if err != nil || len(raised) != 1 {
		t.Fatalf("raised events under %s = %d (%v), want 1", roots[0].ID, len(raised), err)
	}

	t.Setenv("AF_ROLE", "")
	t.Chdir(root)
	out, err = execDecision(t, "", "withdraw", roots[0].ID, "--reason", "no longer needed")
	if err != nil {
		t.Fatalf("af decision withdraw (operator) through the guarded store: %v\n%s", err, out)
	}
	withdrawn, err := inner.List(ctx, issuestore.Filter{Parent: roots[0].ID, Labels: []string{decision.LabelEvent, decision.LabelEventTypePrefix + string(decision.EventWithdrawn)}, IncludeAllAgents: true, IncludeClosed: true})
	if err != nil || len(withdrawn) != 1 {
		t.Errorf("withdrawn events under %s = %d (%v), want 1", roots[0].ID, len(withdrawn), err)
	}

	failing := memstore.New()
	guarded := decisionRecordGuard{&dsgProbeStore{Store: failing, failEventCr: true}}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(string, string) (issuestore.Store, error) { return guarded, nil }
	newIssueStoreAt = func(string, string) (issuestore.Store, error) { return guarded, nil }
	t.Cleanup(func() { newIssueStore = orig; newIssueStoreAt = origAt })
	t.Chdir(aliceDir)
	t.Setenv("AF_ROLE", "alice")
	if out, err := execDecision(t, "", "raise", "--title", "Second", "--question", "Again?"); err == nil {
		t.Errorf("a raise whose event write fails must exit non-zero\n%s", out)
	}
	compensated, err := failing.List(ctx, issuestore.Filter{Labels: []string{decision.LabelDecision}, IncludeAllAgents: true, IncludeClosed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(compensated) != 1 {
		t.Fatalf("decision roots after a failed raise = %d, want the 1 root its compensation closed", len(compensated))
	}
	if compensated[0].Status != issuestore.StatusClosed || compensated[0].CloseReason != decisionRaiseIncompleteReason {
		t.Errorf("compensated root: status %q reason %q, want closed with %q through the bypass", compensated[0].Status, compensated[0].CloseReason, decisionRaiseIncompleteReason)
	}
}

func TestDecisionStoreGuard_BypassOnlyInDecisionFiles(t *testing.T) {
	mod := moduleRoot(t)
	internalDir := filepath.Join(mod, "internal")
	var calls []string
	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(mod, path)
		ast.Inspect(file, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == "unguardedDecisionStore" {
					calls = append(calls, filepath.ToSlash(rel))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) == 0 {
		t.Fatal("no call of unguardedDecisionStore found under internal/: the af decision verbs must reach the store through the bypass")
	}
	verbCall := false
	for _, rel := range calls {
		base := filepath.Base(rel)
		if filepath.Dir(rel) != "internal/cmd" || !strings.HasPrefix(base, "decision") {
			t.Errorf("unguardedDecisionStore is called from %s; the bypass belongs to internal/cmd/decision*.go only", rel)
		}
		if filepath.Dir(rel) == "internal/cmd" && strings.HasPrefix(base, "decision") && base != "decision_storeguard.go" {
			verbCall = true
		}
	}
	if !verbCall {
		t.Errorf("unguardedDecisionStore calls %v: none is in an af decision verb file", calls)
	}
}

func TestDecisionStoreGuard_SlingResetOperatorLeavesDecisions(t *testing.T) {
	type seeded struct {
		root    issuestore.Issue
		records []issuestore.Issue
		mail    string
	}
	setup := func(t *testing.T) (string, *memstore.Store, seeded) {
		t.Helper()
		root := setupDecisionFactory(t)
		initTestGitRepo(t, root)
		formulaDir := config.FormulasDir(root)
		if err := os.MkdirAll(formulaDir, 0o755); err != nil {
			t.Fatal(err)
		}
		toml := "formula = \"dsg-reset\"\ntype = \"workflow\"\nversion = 1\n[[steps]]\nid = \"step1\"\ntitle = \"Step 1\"\n"
		if err := os.WriteFile(filepath.Join(formulaDir, "dsg-reset.formula.toml"), []byte(toml), 0o644); err != nil {
			t.Fatal(err)
		}
		setupHermeticSessions(t)
		inner := installGuardedMemStore(t)
		t.Setenv("AF_ROLE", "")
		t.Setenv("AF_ACTOR", "")
		t.Setenv("TMUX", "")
		t.Chdir(root)
		var s seeded
		var events []issuestore.Issue
		s.root, events = dsgSeedDecision(t, inner, "alice")
		s.records = append([]issuestore.Issue{s.root}, events...)
		s.mail = seedMailFor(t, inner, decision.Assignee, "alice", "for the operator", "body", issuestore.PriorityNormal)
		return root, inner, s
	}
	check := func(t *testing.T, inner *memstore.Store, s seeded, stderr string) {
		t.Helper()
		for _, rec := range s.records {
			if got := dsgGet(t, inner, rec.ID); got.Status != issuestore.StatusOpen {
				t.Errorf("decision record %s status = %q after the reset, want open", rec.ID, got.Status)
			}
			if !strings.Contains(stderr, "closing bead "+rec.ID+":") {
				t.Errorf("stderr has no `closing bead %s:` warning for the refused record:\n%s", rec.ID, stderr)
			}
		}
		if got := dsgGet(t, inner, s.mail); got.Status != issuestore.StatusClosed {
			t.Errorf("the ordinary operator mail status = %q, want closed: the guard is narrow", got.Status)
		}
		out, err := execDecision(t, "", "list", "--json")
		if err != nil {
			t.Fatalf("af decision list --json after the reset: %v\n%s", err, out)
		}
		var list struct {
			State string `json:"state"`
			Open  []struct {
				ID string `json:"id"`
			} `json:"open"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &list); err != nil {
			t.Fatalf("decoding af decision list --json: %v\n%s", err, out)
		}
		listed := false
		for _, d := range list.Open {
			listed = listed || d.ID == s.root.ID
		}
		if list.State != "ok" || !listed {
			t.Errorf("af decision list --json after the reset: state %q, open %+v; want ok with %s listed", list.State, list.Open, s.root.ID)
		}
	}

	t.Run("af sling --formula --reset --agent operator", func(t *testing.T) {
		root, inner, s := setup(t)
		saved := struct {
			reset, noLaunch bool
			agent, formula  string
		}{slingReset, slingNoLaunch, slingAgent, slingFormulaName}
		t.Cleanup(func() {
			slingReset, slingNoLaunch, slingAgent, slingFormulaName = saved.reset, saved.noLaunch, saved.agent, saved.formula
		})
		slingReset, slingNoLaunch, slingAgent, slingFormulaName = true, true, decision.Assignee, "dsg-reset"

		c := &cobra.Command{}
		c.SetContext(context.Background())
		var buf bytes.Buffer
		c.SetOut(&buf)
		c.SetErr(&buf)
		stderr := captureStderr(t, func() { _ = runFormulaInstantiation(c, root, root, nil) })
		check(t, inner, s, stderr+buf.String())
	})

	t.Run("resetAgentState operator", func(t *testing.T) {
		root, inner, s := setup(t)
		var buf bytes.Buffer
		stderr := captureStderr(t, func() {
			_ = resetAgentState(context.Background(), &buf, root, decision.Assignee, config.CloseReasonResetDown)
		})
		check(t, inner, s, stderr+buf.String())
	})
}
