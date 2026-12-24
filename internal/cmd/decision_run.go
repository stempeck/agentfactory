package cmd

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/worktree"
)

type decisionTenant struct {
	Agent    string
	Worktree string
	Creator  bool
	RunLive  bool
	Instance string
}

// errDecisionTenancyUnknown marks a failure to read which agents work on a branch (RL-14), so a
// caller can tell "tenancy is not known yet" apart from a store that could not be read.
var errDecisionTenancyUnknown = errors.New("branch tenancy unknown")

// decisionRunCurrent finds the raiser's directory from the worktree id on the record and never
// through resolveAgentDir, which takes the first worktree naming the agent and can pick the wrong
// one when agents share a pipeline worktree (DD:226-242).
func decisionRunCurrent(ctx context.Context, store decisionRecordStore, root, agent string, run decision.Run) (bool, error) {
	if run.Instance == "" {
		return false, nil
	}
	dir := config.AgentDir(root, agent)
	if run.Worktree != "" {
		meta, err := worktree.ReadMeta(root, run.Worktree)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("worktree %s of decision run %s: %w", run.Worktree, run.Instance, err)
		}
		dir = config.AgentDir(worktree.AbsWorktreePath(root, meta), agent)
	}
	if readHookedFormulaID(dir) != run.Instance {
		return false, nil
	}
	return decisionRecordOpen(ctx, store, run.Instance)
}

func decisionHolding(ctx context.Context, store decisionRecordStore, root, agent string, run decision.Run) (bool, error) {
	current, err := decisionRunCurrent(ctx, store, root, agent, run)
	if err != nil || !current {
		return false, err
	}
	return decisionRecordOpen(ctx, store, run.Step)
}

func decisionRecordOpen(ctx context.Context, store decisionRecordStore, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	iss, err := store.Get(ctx, id)
	if errors.Is(err, issuestore.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !iss.Status.IsTerminal(), nil
}

func decisionBranchTenants(ctx context.Context, store decisionRecordStore, root, branch string) ([]decisionTenant, error) {
	return newDecisionTenancy(store, root).tenants(ctx, branch)
}

// decisionTenancy answers decisionBranchTenants for several branches in one read, listing the
// worktrees once and reading each worktree's live HEAD at most once (m-1.7).
type decisionTenancy struct {
	store    decisionRecordStore
	root     string
	listed   bool
	metas    []*worktree.Meta
	metasErr error
	heads    map[string]string
	byBranch map[string][]decisionTenant
}

func newDecisionTenancy(store decisionRecordStore, root string) *decisionTenancy {
	return &decisionTenancy{store: store, root: root, heads: map[string]string{}, byBranch: map[string][]decisionTenant{}}
}

func (t *decisionTenancy) tenants(ctx context.Context, branch string) ([]decisionTenant, error) {
	if branch == "" {
		return nil, nil
	}
	if got, ok := t.byBranch[branch]; ok {
		return got, nil
	}
	if !t.listed {
		t.metas, t.metasErr = worktree.ListMetas(t.root)
		t.listed = true
	}
	if t.metasErr != nil {
		return nil, fmt.Errorf("%w: %v", errDecisionTenancyUnknown, t.metasErr)
	}
	var tenants []decisionTenant
	for _, meta := range t.metas {
		wtPath := worktree.AbsWorktreePath(t.root, meta)
		if meta.Branch != branch && t.liveHead(wtPath) != branch {
			continue
		}
		names, err := worktree.ScanTenants(wtPath, meta.ID)
		if err != nil {
			return nil, fmt.Errorf("%w: worktree %s: %v", errDecisionTenancyUnknown, meta.ID, err)
		}
		for _, name := range names {
			instance, live, err := t.runLive(ctx, config.AgentDir(wtPath, name))
			if err != nil {
				return nil, err
			}
			tenants = append(tenants, decisionTenant{Agent: name, Worktree: meta.ID, Creator: name == meta.Owner, RunLive: live, Instance: instance})
		}
	}
	t.byBranch[branch] = tenants
	return tenants, nil
}

// liveHead is "" when HEAD is detached or git fails, which leaves Meta.Branch as the only match.
func (t *decisionTenancy) liveHead(wtPath string) string {
	if head, ok := t.heads[wtPath]; ok {
		return head
	}
	head := runGitDetect(wtPath, "git", "symbolic-ref", "--short", "-q", "HEAD")
	t.heads[wtPath] = head
	return head
}

func (t *decisionTenancy) runLive(ctx context.Context, agentDir string) (instance string, live bool, err error) {
	instance = readHookedFormulaID(agentDir)
	live, err = decisionRecordOpen(ctx, t.store, instance)
	return instance, live, err
}

var decisionRenderedFormulas = []string{"ios-design", "web-design"}

// decisionGateRendered is the one test of which GATE decisions af renders a form for: af decision form,
// rule 1, answer's release check and deliver --commit all ask it. Its error is the refusal line.
func decisionGateRendered(d decision.Decision) (int, error) {
	if d.Kind != decision.KindGate {
		return 0, decisionRefusedf("decision %s is a %s decision; af decision form renders only gate decisions", d.ID, d.Kind)
	}
	if !slices.Contains(decisionRenderedFormulas, d.Run.Formula) {
		formula := d.Run.Formula
		if formula == "" {
			formula = "no formula"
		}
		return 0, decisionRefusedf("decision %s was raised by a %s run; feedback forms are rendered only for %s runs", d.ID, formula, strings.Join(decisionRenderedFormulas, " and "))
	}
	n, err := decision.GateIteration(d.Destination.File)
	if err != nil {
		return 0, decisionRefusedf("decision %s's destination %q is not a prototype-v<N>/feedback-form.md; feedback forms are rendered only at that path", d.ID, d.Destination.File)
	}
	return n, nil
}

// decisionDestination applies the delivery rule (DD:254-262) to the current state. An empty
// target is the encoding of "nothing can receive it now" and of "not known yet".
func decisionDestination(d decision.Decision, runCurrent, holding bool, tenants []decisionTenant, tenancyKnown bool) decision.Destination {
	dest := decision.Destination{Method: d.Destination.Method, File: d.Destination.File, Section: d.Destination.Section}
	_, notRendered := decisionGateRendered(d)
	ruleOne := notRendered == nil && holding
	toDocument := d.Destination.File != ""

	needsTenancy := ruleOne || (!runCurrent && (toDocument || d.Kind == decision.KindDoc))
	if needsTenancy && !tenancyKnown {
		return dest
	}
	var others []decisionTenant
	for _, tn := range tenants {
		raisersOwnRun := runCurrent && tn.Agent == d.RaisedBy && tn.Worktree == d.Run.Worktree
		if tn.RunLive && !raisersOwnRun {
			others = append(others, tn)
		}
	}

	switch {
	case ruleOne && len(others) == 0:
		dest.Method, dest.Target = decision.MethodGate, d.Destination.File
	case runCurrent:
		dest.Method, dest.Target = decision.MethodMail, d.RaisedBy
	case toDocument && len(others) > 0:
		dest.Method, dest.Target = decision.MethodMail, decisionBranchRecipient(others)
	case d.Kind == decision.KindDoc && d.Branch != "" && len(others) == 0:
		dest.Method, dest.Target = decision.MethodDoc, d.Destination.File
	case d.Kind == decision.KindReview || d.PR != nil:
		dest.Method = decision.MethodReview
		if d.PR != nil {
			dest.Target = strconv.Itoa(d.PR.Num)
		}
	}
	return dest
}

// decisionBranchRecipient is the worktree's creator when it is one of the live tenants (DD:258),
// else the first by name so the choice does not depend on directory order.
func decisionBranchRecipient(live []decisionTenant) string {
	sorted := append([]decisionTenant(nil), live...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].Creator != sorted[j].Creator {
			return sorted[i].Creator
		}
		return sorted[i].Agent < sorted[j].Agent
	})
	return sorted[0].Agent
}

// resolveDecisionRaiseRun reads the caller's own run as af done does. From a directory that is not
// the agent's own (a worktree root), it falls back to the resolved agent's directory under the local
// root, so a raise from there still records its run (M2).
func resolveDecisionRaiseRun(ctx context.Context, store issuestore.Store, cwd, root, agent string) (run decision.Run, noRunReason string, err error) {
	dir := cwd
	instance := readHookedFormulaID(dir)
	if instance == "" {
		base := root
		if local, lerr := config.FindLocalRoot(cwd); lerr == nil {
			base = local
		}
		dir = config.AgentDir(base, agent)
		instance = readHookedFormulaID(dir)
	}
	if instance == "" {
		return decision.Run{}, fmt.Sprintf("no .runtime/hooked_formula in %s or in agent directory %s", cwd, dir), nil
	}
	inst, err := store.Get(ctx, instance)
	if errors.Is(err, issuestore.ErrNotFound) {
		return decision.Run{}, fmt.Sprintf("formula instance %s not found", instance), nil
	}
	if err != nil {
		return decision.Run{}, "", fmt.Errorf("reading formula instance %s: %w", instance, err)
	}
	step, err := decisionReadyStep(ctx, store, instance)
	if err != nil {
		return decision.Run{}, "", err
	}
	return decision.Run{Instance: instance, Step: step, Worktree: readWorktreeID(dir), Formula: decisionRunFormula(inst)}, "", nil
}

// decisionMailRun derives the run a tracked mail came from (DD:776-780). Only an open instance
// created before the mail counts; anything else is an empty run, which reads as "the run has ended".
// A branch limits the candidates to checkouts on that branch, so two runs of one agent alive at once
// are told apart by the branch the mail was tracked with.
func decisionMailRun(ctx context.Context, store issuestore.Store, root, raiser, branch string, mailRecord issuestore.Issue) (decision.Run, error) {
	type candidate struct{ dir, worktree string }
	onBranch := func(dir string) bool {
		return runGitDetect(dir, "git", "symbolic-ref", "--short", "-q", "HEAD") == branch
	}
	var candidates []candidate
	if branch == "" || onBranch(root) {
		candidates = append(candidates, candidate{dir: config.AgentDir(root, raiser)})
	}
	metas, err := worktree.ListMetas(root)
	if err != nil {
		return decision.Run{}, fmt.Errorf("listing worktrees for %s's run: %w", raiser, err)
	}
	for _, meta := range metas {
		wtPath := worktree.AbsWorktreePath(root, meta)
		if branch != "" && meta.Branch != branch && !onBranch(wtPath) {
			continue
		}
		names, err := worktree.ScanTenants(wtPath, meta.ID)
		if err != nil {
			return decision.Run{}, fmt.Errorf("scanning worktree %s for %s's run: %w", meta.ID, raiser, err)
		}
		for _, name := range names {
			if name == raiser {
				candidates = append(candidates, candidate{dir: config.AgentDir(wtPath, name), worktree: meta.ID})
			}
		}
	}

	for _, c := range candidates {
		instance := readHookedFormulaID(c.dir)
		if instance == "" {
			continue
		}
		inst, err := store.Get(ctx, instance)
		if errors.Is(err, issuestore.ErrNotFound) {
			continue
		}
		if err != nil {
			return decision.Run{}, fmt.Errorf("reading formula instance %s: %w", instance, err)
		}
		if inst.Status.IsTerminal() || !inst.CreatedAt.Before(mailRecord.CreatedAt) {
			continue
		}
		step, err := decisionReadyStep(ctx, store, instance)
		if err != nil {
			return decision.Run{}, err
		}
		return decision.Run{Instance: instance, Step: step, Worktree: c.worktree, Formula: decisionRunFormula(inst)}, nil
	}
	return decision.Run{}, nil
}

// decisionReadyStep is RL-13's step lookup, Ready(...).Steps[0]; Ready needs the guarded generic store
// because the narrow decision handle cannot express it (Lift A).
func decisionReadyStep(ctx context.Context, store issuestore.Store, instance string) (string, error) {
	ready, err := store.Ready(ctx, issuestore.Filter{MoleculeID: instance, IncludeAllAgents: true})
	if err != nil {
		return "", fmt.Errorf("reading the open step of %s: %w", instance, err)
	}
	if len(ready.Steps) == 0 {
		return "", nil
	}
	return ready.Steps[0].ID, nil
}

func decisionRunFormula(inst issuestore.Issue) string {
	if f, ok := strings.CutPrefix(inst.Title, "Formula: "); ok {
		return f
	}
	return ""
}
