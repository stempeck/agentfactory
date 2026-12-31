package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/session"
)

var decisionListNow = time.Now

const decisionSweepInterval = 15 * time.Minute

const decisionListVersion = 1

type decisionListJSON struct {
	State       string                  `json:"state"`
	V           int                     `json:"v"`
	GeneratedAt string                  `json:"generated_at"`
	Repo        string                  `json:"repo"`
	Caller      decisionCallerJSON      `json:"caller"`
	Supervisor  decisionSupervisorJSON  `json:"supervisor"`
	Integrity   []decisionIntegrityJSON `json:"integrity"`
	Open        []decisionJSON          `json:"open"`
	Decided     []decisionJSON          `json:"decided"`
}

type decisionListErrorJSON struct {
	State string `json:"state"`
	V     int    `json:"v"`
	Error string `json:"error"`
}

type decisionCallerJSON struct {
	Authority string `json:"authority"`
	Session   string `json:"session"`
}

type decisionSupervisorJSON struct {
	Agent    string            `json:"agent"`
	Running  bool              `json:"running"`
	Recovery string            `json:"recovery"`
	Sweep    decisionSweepJSON `json:"sweep"`
}

type decisionSweepJSON struct {
	At       *string                  `json:"at"`
	Stale    bool                     `json:"stale"`
	Complete bool                     `json:"complete"`
	Backlog  decisionBacklogJSON      `json:"backlog"`
	Sources  decisionSweepSourcesJSON `json:"sources"`
}

type decisionBacklogJSON struct {
	Mail     int `json:"mail"`
	Branches int `json:"branches"`
	Bytes    int `json:"bytes"`
}

type decisionSweepSourcesJSON struct {
	Mail     string `json:"mail"`
	Branches string `json:"branches"`
	PRs      string `json:"prs"`
	Agents   string `json:"agents"`
}

type decisionIntegrityJSON struct {
	ID          string `json:"id"`
	CloseReason string `json:"close_reason"`
}

type decisionJSON struct {
	ID          string                  `json:"id"`
	Kind        string                  `json:"kind"`
	Detected    string                  `json:"detected"`
	Blocking    bool                    `json:"blocking"`
	Status      string                  `json:"status"`
	RaisedAt    string                  `json:"raised_at"`
	Title       string                  `json:"title"`
	Question    string                  `json:"question"`
	Original    *decisionOriginalJSON   `json:"original"`
	RaisedBy    decisionRaisedByJSON    `json:"raised_by"`
	Issue       *decisionIssueJSON      `json:"issue"`
	PR          *decisionPRJSON         `json:"pr"`
	Branch      string                  `json:"branch"`
	Source      decisionSourceJSON      `json:"source"`
	Excerpt     string                  `json:"excerpt"`
	Options     []decisionOptionJSON    `json:"options"`
	Rephrase    *decisionRephraseJSON   `json:"rephrase"`
	Destination decisionDestinationJSON `json:"destination"`
	Thread      []decisionThreadJSON    `json:"thread"`
	Answer      *decisionAnswerJSON     `json:"answer"`
	Delivery    *decisionDeliveryJSON   `json:"delivery"`
	Settlement  *decisionSettlementJSON `json:"settlement,omitempty"`
}

type decisionOriginalJSON struct {
	Title    string `json:"title"`
	Question string `json:"question"`
}

type decisionRaisedByJSON struct {
	Agent      string `json:"agent"`
	Running    bool   `json:"running"`
	RunCurrent bool   `json:"run_current"`
	Holding    bool   `json:"holding"`
}

type decisionIssueJSON struct {
	Num   int    `json:"num"`
	Title string `json:"title"`
}

type decisionPRJSON struct {
	Num     int    `json:"num"`
	State   string `json:"state"`
	Comment int64  `json:"comment,omitempty"`
}

// decisionSettlementJSON carries no actor and no via: a settlement is a reading of the pull request,
// not an answer given through a door.
type decisionSettlementJSON struct {
	Ref            string `json:"ref"`
	Comment        int64  `json:"comment"`
	Matched        string `json:"matched"`
	Text           string `json:"text"`
	Basis          string `json:"basis"`
	ByFactoryLogin bool   `json:"by_factory_login"`
	At             string `json:"at"`
}

type decisionSourceJSON struct {
	Label   string `json:"label"`
	Subject string `json:"subject"`
	File    string `json:"file"`
	Section string `json:"section"`
	MailID  string `json:"mail_id"`
}

type decisionOptionJSON struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Implication string `json:"implication"`
}

type decisionRephraseJSON struct {
	Asked    string `json:"asked"`
	Guidance string `json:"guidance"`
	At       string `json:"at"`
}

type decisionDestinationJSON struct {
	Method  string `json:"method"`
	Target  string `json:"target"`
	File    string `json:"file"`
	Section string `json:"section"`
}

type decisionThreadJSON struct {
	Who  string `json:"who"`
	At   string `json:"at"`
	Text string `json:"text"`
}

type decisionAnswerJSON struct {
	Choice string `json:"choice"`
	Text   string `json:"text"`
	Via    string `json:"via"`
	At     string `json:"at"`
}

type decisionDeliveryJSON struct {
	Method string  `json:"method"`
	Target string  `json:"target"`
	State  string  `json:"state"`
	Ref    string  `json:"ref"`
	At     *string `json:"at"`
	Note   string  `json:"note"`
}

var decisionListCmd = &cobra.Command{
	Use:   "list",
	Short: "List the decisions waiting on the operator and those already decided",
	Long: `List every decision in the ledger: open ones first (blocking, then open, then rephrasing),
then decided ones. --json prints one document and always exits 0; branch on .state.`,
	Args: cobra.NoArgs,
	RunE: runDecisionList,
}

func init() {
	decisionListCmd.Flags().Bool("json", false, "print one JSON document; always exits 0, branch on .state")
	decisionListCmd.Flags().String("id", "", "narrow the read to one decision")
	decisionCmd.AddCommand(decisionListCmd)
}

func runDecisionList(cmd *cobra.Command, _ []string) error {
	jsonOut, _ := cmd.Flags().GetBool("json")
	id, _ := cmd.Flags().GetString("id")
	list, err := readDecisionList(cmd.Context(), id)
	if err != nil {
		if jsonOut {
			return emitDecisionListJSON(cmd, decisionListErrorJSON{State: "error", V: decisionListVersion, Error: err.Error()})
		}
		return err
	}
	if jsonOut {
		return emitDecisionListJSON(cmd, list)
	}
	w := cmd.OutOrStdout()
	for _, section := range []struct {
		name  string
		items []decisionJSON
	}{{"Open", list.Open}, {"Decided", list.Decided}} {
		fmt.Fprintln(w, section.name)
		for _, it := range section.items {
			fmt.Fprintf(w, "%s  %s  %s\n", it.ID, it.Status, it.Title)
		}
	}
	return nil
}

func emitDecisionListJSON(cmd *cobra.Command, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		fmt.Fprintln(cmd.OutOrStdout(), `{"state":"error","v":1,"error":"json marshal failed"}`)
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return nil
}

func readDecisionList(ctx context.Context, id string) (decisionListJSON, error) {
	wd, err := getWd()
	if err != nil {
		return decisionListJSON{}, err
	}
	root, err := resolveInvokerRoot(wd)
	if err != nil {
		r, downgraded := downgradeRootMismatch(err)
		if !downgraded {
			return decisionListJSON{}, err
		}
		root = r
	}
	store, err := newIssueStoreAt(root, os.Getenv("AF_ACTOR"))
	if err != nil {
		return decisionListJSON{}, err
	}
	r := &decisionListRead{
		ctx:     ctx,
		store:   unguardedDecisionStore(store),
		root:    root,
		now:     decisionListNow(),
		tmux:    newCmdTmux(),
		running: map[string]bool{},
	}
	r.tenancy = newDecisionTenancy(r.store, root)
	return r.build(id)
}

// decisionListRead is one call's read. It memoises the tmux and worktree probes, so one call
// asks each agent's session and each worktree's HEAD at most once (m-1.7).
type decisionListRead struct {
	ctx     context.Context
	store   decisionRecordStore
	root    string
	now     time.Time
	tmux    cmdTmux
	running map[string]bool
	tenancy *decisionTenancy
}

// decisionListEntry carries the parsed times the wire order is computed on, never the
// formatted strings.
type decisionListEntry struct {
	item      decisionJSON
	group     int
	raisedAt  time.Time
	decidedAt time.Time
}

const (
	decisionResetDeliveryNote    = "the answer mail was closed by a reset before it was acknowledged"
	decisionRunEndedDeliveryNote = "the run that asked has ended before reading the answer"
)

func (r *decisionListRead) build(id string) (decisionListJSON, error) {
	byLabel := func(label string) issuestore.Filter {
		return issuestore.Filter{Assignee: decision.Assignee, Labels: []string{label}}
	}
	roots, err := r.store.List(r.ctx, byLabel(decision.LabelDecision))
	if err != nil {
		return decisionListJSON{}, fmt.Errorf("listing decision records: %w", err)
	}
	events, err := r.store.List(r.ctx, byLabel(decision.LabelEvent))
	if err != nil {
		return decisionListJSON{}, fmt.Errorf("listing decision events: %w", err)
	}
	sweeps, err := r.store.List(r.ctx, byLabel(decision.LabelSweep))
	if err != nil {
		return decisionListJSON{}, fmt.Errorf("listing decision sweep records: %w", err)
	}

	byParent := map[string][]issuestore.Issue{}
	for _, ev := range events {
		byParent[ev.Parent] = append(byParent[ev.Parent], ev)
	}
	listed := make(map[string]bool, len(roots))
	for _, root := range roots {
		listed[root.ID] = true
	}
	integrity, err := r.integrity(byParent, listed)
	if err != nil {
		return decisionListJSON{}, err
	}

	var open, decided []decisionListEntry
	for _, root := range roots {
		if id != "" && root.ID != id {
			continue
		}
		d, err := decision.Fold(root, byParent[root.ID])
		if err != nil {
			return decisionListJSON{}, err
		}
		e, err := r.entry(d)
		if err != nil {
			return decisionListJSON{}, err
		}
		switch decision.Status(e.item.Status) {
		case decision.StatusOpen, decision.StatusRephrasing:
			open = append(open, e)
		default:
			decided = append(decided, e)
		}
	}
	sortDecisionEntries(open, func(a, b decisionListEntry) bool { return a.raisedAt.Before(b.raisedAt) })
	sortDecisionEntries(decided, func(a, b decisionListEntry) bool { return a.decidedAt.After(b.decidedAt) })

	return decisionListJSON{
		State:       "ok",
		V:           decisionListVersion,
		GeneratedAt: decisionWireTime(r.now),
		Repo:        decisionRepo(r.root),
		Caller:      r.caller(),
		Supervisor: decisionSupervisorJSON{
			Agent:    escalationTarget,
			Running:  r.agentRunning(escalationTarget),
			Recovery: agentRecoveryStatus(r.root, escalationTarget, r.now),
			Sweep:    decisionSweepBlock(sweeps, r.now),
		},
		Integrity: integrity,
		Open:      decisionEntryItems(open),
		Decided:   decisionEntryItems(decided),
	}, nil
}

// integrity reports each open event whose parent is not a listed root. Archive closes the root
// before its events, so an open event under an archived root is an archive in progress; any
// other closed parent means the root was closed outside af decision.
func (r *decisionListRead) integrity(byParent map[string][]issuestore.Issue, listed map[string]bool) ([]decisionIntegrityJSON, error) {
	var parents []string
	for parent := range byParent {
		if !listed[parent] {
			parents = append(parents, parent)
		}
	}
	sort.Strings(parents)
	out := make([]decisionIntegrityJSON, 0, len(parents))
	for _, parent := range parents {
		entry := decisionIntegrityJSON{ID: parent}
		iss, err := r.store.Get(r.ctx, parent)
		switch {
		case errors.Is(err, issuestore.ErrNotFound):
		case err != nil:
			return nil, fmt.Errorf("reading decision %s for the integrity check: %w", parent, err)
		case iss.Status.IsTerminal() && iss.CloseReason == config.CloseReasonDecisionArchived:
			continue
		default:
			entry.CloseReason = iss.CloseReason
		}
		out = append(out, entry)
	}
	return out, nil
}

func (r *decisionListRead) entry(d decision.Decision) (decisionListEntry, error) {
	current, err := decisionRunCurrent(r.ctx, r.store, r.root, d.RaisedBy, d.Run)
	if err != nil {
		return decisionListEntry{}, fmt.Errorf("decision %s: %w", d.ID, err)
	}
	holding := false
	if current {
		if holding, err = decisionRecordOpen(r.ctx, r.store, d.Run.Step); err != nil {
			return decisionListEntry{}, fmt.Errorf("decision %s: reading step %s: %w", d.ID, d.Run.Step, err)
		}
	}
	tenants, err := r.tenancy.tenants(r.ctx, d.Branch)
	tenancyKnown := !errors.Is(err, errDecisionTenancyUnknown)
	if err != nil && tenancyKnown {
		return decisionListEntry{}, fmt.Errorf("decision %s: %w", d.ID, err)
	}
	dest := decisionDestination(d, current, holding, tenants, tenancyKnown)

	derived, err := decisionDeliveryState(r.ctx, r.store, r.root, d)
	if err != nil {
		return decisionListEntry{}, fmt.Errorf("decision %s: %w", d.ID, err)
	}
	status := derived.Status
	var delivery *decisionDeliveryJSON
	switch {
	case d.Delivery != nil:
		at := decisionWireTime(d.Delivery.At)
		delivery = &decisionDeliveryJSON{Method: d.Delivery.Method, Target: d.Delivery.Target, State: derived.State,
			Ref: d.Delivery.Ref, At: &at, Note: derived.Note}
	case d.Answer != nil:
		delivery = &decisionDeliveryJSON{Method: dest.Method, Target: dest.Target, State: decision.DeliveryPending}
	}

	item := decisionJSON{
		ID:       d.ID,
		Kind:     strings.ToUpper(string(d.Kind)),
		Detected: string(d.Detected),
		Blocking: d.Blocking && holding,
		Status:   string(status),
		RaisedAt: decisionWireTime(d.RaisedAt),
		Title:    d.Title,
		Question: d.Question,
		RaisedBy: decisionRaisedByJSON{Agent: d.RaisedBy, Running: r.agentRunning(d.RaisedBy), RunCurrent: current, Holding: holding},
		Branch:   d.Branch,
		Source: decisionSourceJSON{Label: d.Source.Label, Subject: d.Source.Subject, File: d.Source.File,
			Section: d.Source.Section, MailID: d.Source.MailID},
		Excerpt:     d.Excerpt,
		Options:     make([]decisionOptionJSON, 0, len(d.Options)),
		Destination: decisionDestinationJSON{Method: dest.Method, Target: dest.Target, File: dest.File, Section: dest.Section},
		Thread:      make([]decisionThreadJSON, 0, len(d.Thread)),
		Delivery:    delivery,
	}
	if d.Original != nil {
		item.Original = &decisionOriginalJSON{Title: d.Original.Title, Question: d.Original.Question}
	}
	if d.Issue != nil {
		item.Issue = &decisionIssueJSON{Num: d.Issue.Num, Title: d.Issue.Title}
	}
	if d.PR != nil {
		// Only a settlement read the pull request's state; for every other decision "open" is a constant kept for the list's readers (D-9), not a statement that the pull request is open.
		item.PR = &decisionPRJSON{Num: d.PR.Num, State: "open", Comment: decisionLink(d)}
		if d.Status == decision.StatusSettled {
			item.PR.State = d.Settlement.PRState
		}
	}
	for _, o := range d.Options {
		item.Options = append(item.Options, decisionOptionJSON{Key: o.Key, Label: o.Label, Implication: o.Implication})
	}
	if d.Rephrase != nil {
		item.Rephrase = &decisionRephraseJSON{Asked: d.Rephrase.Asked, Guidance: d.Rephrase.Guidance, At: decisionWireTime(d.Rephrase.At)}
	}
	for _, e := range d.Thread {
		var who string
		if e.Payload != nil {
			who, _ = e.Payload.Attribution()
		}
		item.Thread = append(item.Thread, decisionThreadJSON{Who: who, At: decisionWireTime(e.At), Text: e.Sentence()})
	}
	if d.Answer != nil {
		item.Answer = &decisionAnswerJSON{Choice: d.Answer.Choice, Text: d.Answer.Text, Via: d.Answer.Via, At: decisionWireTime(d.Answer.At)}
	}
	if status == decision.StatusSettled {
		st := d.Settlement
		item.Settlement = &decisionSettlementJSON{Ref: st.Ref, Comment: st.Asked, Matched: st.Matched, Text: st.Text,
			Basis: st.Basis, ByFactoryLogin: st.ByFactoryLogin, At: decisionWireTime(st.At)}
	}

	e := decisionListEntry{item: item, raisedAt: d.RaisedAt, decidedAt: d.RaisedAt}
	switch {
	case d.Answer != nil:
		e.decidedAt = d.Answer.At
	case d.Withdrawal != nil:
		e.decidedAt = d.Withdrawal.At
	case d.Settlement != nil:
		e.decidedAt = d.Settlement.At
	}
	switch status {
	case decision.StatusOpen:
		e.group = 1
	case decision.StatusRephrasing:
		e.group = 2
	case decision.StatusAnswered, decision.StatusFailed:
		e.group = 0
	default:
		e.group = 1
	}
	if item.Blocking && (status == decision.StatusOpen || status == decision.StatusRephrasing) {
		e.group = 0
	}
	return e, nil
}

// decisionDerivedDelivery is a decision's delivery as list shows it: the recorded state, or the
// state the answer mail and the recipient run say it has now (RL-18).
type decisionDerivedDelivery struct {
	State  string // "" when no delivery is recorded
	Note   string
	Status decision.Status
}

// decisionDeliveryState is the one derivation of a recorded delivery's current state. list, the
// intake round, the sweep's archive and deliver's repeat refusal all read it, so they cannot
// disagree on whether an answer still has to be delivered.
func decisionDeliveryState(ctx context.Context, store decisionRecordStore, root string, d decision.Decision) (decisionDerivedDelivery, error) {
	out := decisionDerivedDelivery{Status: d.Status}
	if d.Delivery == nil {
		return out, nil
	}
	out.State, out.Note = d.Delivery.State, d.Delivery.Note
	if d.Status != decision.StatusDelivered || d.Delivery.Method != decision.MethodMail || d.Delivery.Ref == "" {
		return out, nil
	}
	state, note, err := decisionAnswerMailState(ctx, store, d.Delivery.Ref, func() (bool, error) {
		return decisionRecipientRunEnded(ctx, store, root, d)
	})
	if err != nil {
		return decisionDerivedDelivery{}, err
	}
	if state != "" {
		out.State, out.Note, out.Status = state, note, decision.Status(state)
	}
	return out, nil
}

// decisionRecipientRun is the run a mail delivery was addressed to. A delivery recorded without
// one went to the decision's own run, which is rule 2's recipient.
func decisionRecipientRun(d decision.Decision) (agent string, run decision.Run) {
	run = d.Run
	if d.Delivery.Run != nil {
		run = *d.Delivery.Run
	}
	return d.Delivery.Target, run
}

// decisionRecipientRunEnded reads an ended run as one that stopped without completing: a
// completed run read the answer before it closed, while a reset, a re-sling or a missing instance
// record did not. A decision found by a scan has no run, and keeps its recorded state.
func decisionRecipientRunEnded(ctx context.Context, store decisionRecordStore, root string, d decision.Decision) (bool, error) {
	agent, run := decisionRecipientRun(d)
	if run.Instance == "" {
		return false, nil
	}
	current, err := decisionRunCurrent(ctx, store, root, agent, run)
	if err != nil || current {
		return false, err
	}
	iss, err := store.Get(ctx, run.Instance)
	if errors.Is(err, issuestore.ErrNotFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading run %s: %w", run.Instance, err)
	}
	return !instanceComplete(iss), nil
}

// decisionAnswerMailState derives the delivery state from the answer mail as it is now (RL-18).
// The store keeps only a mail's last close reason, so the test is "empty" or "not empty". A
// missing mail is neither, and keeps the recorded state. runEnded is asked only while the mail
// is open, so a closed mail costs no read of the run.
func decisionAnswerMailState(ctx context.Context, store decisionRecordStore, mailID string, runEnded func() (bool, error)) (state, note string, err error) {
	m, err := store.Get(ctx, mailID)
	if errors.Is(err, issuestore.ErrNotFound) {
		return "", "", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("reading answer mail %s: %w", mailID, err)
	}
	switch {
	case m.Status.IsTerminal() && m.CloseReason == "":
		return decision.DeliveryAcknowledged, "", nil
	case m.Status.IsTerminal():
		return decision.DeliveryFailed, decisionResetDeliveryNote, nil
	}
	ended, err := runEnded()
	if err != nil {
		return "", "", err
	}
	if ended {
		return decision.DeliveryFailed, decisionRunEndedDeliveryNote, nil
	}
	return "", "", nil
}

const decisionRule2b = "2b"

// decisionRuleLabel names the row of the delivery rule (DD:256-262) that decisionDestination
// applied, so the round shows the rule without deriving it a second time.
func decisionRuleLabel(dest decision.Destination, runCurrent bool) string {
	switch {
	case dest.Target == "" && dest.Method != decision.MethodReview:
		return "5"
	case dest.Method == decision.MethodGate:
		return "1"
	case dest.Method == decision.MethodMail && runCurrent:
		return "2"
	case dest.Method == decision.MethodMail:
		return decisionRule2b
	case dest.Method == decision.MethodDoc:
		return "3"
	case dest.Method == decision.MethodReview:
		return "4"
	}
	return ""
}

// decisionToDeliver says whether an answered decision still owes a delivery. A mail to a run
// that is still current has nothing to do until that run ends, and a rule-2b mail owes a commit
// once its recipient run is no longer current.
func decisionToDeliver(ctx context.Context, store decisionRecordStore, root string, d decision.Decision, derived decisionDerivedDelivery) (bool, error) {
	switch {
	case d.Answer == nil || d.Withdrawal != nil:
		return false, nil
	case d.Delivery == nil || derived.State == decision.DeliveryFailed:
		return true, nil
	case d.Delivery.Method != decision.MethodMail:
		return false, nil
	}
	agent, run := decisionRecipientRun(d)
	current, err := decisionRunCurrent(ctx, store, root, agent, run)
	if err != nil {
		return false, err
	}
	return !current && d.Delivery.Rule == decisionRule2b, nil
}

// agentRunning follows af agents list's liveness scope: a live session that belongs to another
// factory is not this factory's agent running (m-1.4).
func (r *decisionListRead) agentRunning(agent string) bool {
	if running, ok := r.running[agent]; ok {
		return running
	}
	name := session.SessionName(agent)
	live, err := r.tmux.HasSession(name)
	running := err == nil && live && !sessionForeignRoot(r.tmux, name, r.root)
	r.running[agent] = running
	return running
}

func (r *decisionListRead) caller() decisionCallerJSON {
	c := decisionCallerJSON{Authority: "operator"}
	if callerAuthority() == AuthorityAgent {
		c.Authority = "agent"
	}
	if os.Getenv("TMUX") != "" {
		if name, err := r.tmux.CurrentSessionName(); err == nil {
			c.Session = name
		}
	}
	return c
}

func sortDecisionEntries(entries []decisionListEntry, earlier func(a, b decisionListEntry) bool) {
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if a.group != b.group {
			return a.group < b.group
		}
		if earlier(a, b) {
			return true
		}
		if earlier(b, a) {
			return false
		}
		return a.item.ID < b.item.ID
	})
}

func decisionEntryItems(entries []decisionListEntry) []decisionJSON {
	items := make([]decisionJSON, 0, len(entries))
	for _, e := range entries {
		items = append(items, e.item)
	}
	return items
}

// decisionSweepBlock reads the newest open sweep record. With none, nothing has completed, so
// complete stays false next to a null at.
func decisionSweepBlock(sweeps []issuestore.Issue, now time.Time) decisionSweepJSON {
	const none = "none"
	sw := decisionSweepJSON{Stale: true, Sources: decisionSweepSourcesJSON{Mail: none, Branches: none, PRs: none, Agents: none}}
	newest, found := decisionNewestSweep(sweeps)
	if !found {
		return sw
	}
	at := decisionWireTime(newest.CreatedAt)
	sw.At = &at
	sw.Stale = now.Sub(newest.CreatedAt) > 3*decisionSweepInterval
	rec, err := decision.DecodeSweep(newest.Description)
	if err != nil {
		e := decision.SourceStateError
		sw.Sources = decisionSweepSourcesJSON{Mail: e, Branches: e, PRs: e, Agents: e}
		return sw
	}
	source := func(name string) string {
		if v := rec.Sources[name]; v != "" {
			return v
		}
		return none
	}
	sw.Sources = decisionSweepSourcesJSON{
		Mail:     source(decision.SourceMail),
		Branches: source(decision.SourceBranches),
		PRs:      source(decision.SourcePRs),
		Agents:   source(decision.SourceAgents),
	}
	sw.Backlog = decisionBacklogJSON{Mail: rec.Backlog.Mail, Branches: rec.Backlog.Branches, Bytes: rec.Backlog.Bytes}
	ok := decision.SourceStateOK
	sw.Complete = sw.Sources == decisionSweepSourcesJSON{Mail: ok, Branches: ok, PRs: ok, Agents: ok} &&
		sw.Backlog == decisionBacklogJSON{}
	return sw
}

func decisionNewestSweep(sweeps []issuestore.Issue) (newest issuestore.Issue, ok bool) {
	if len(sweeps) == 0 {
		return issuestore.Issue{}, false
	}
	newest = sweeps[0]
	for _, s := range sweeps[1:] {
		if s.CreatedAt.After(newest.CreatedAt) || (s.CreatedAt.Equal(newest.CreatedAt) && s.ID > newest.ID) {
			newest = s
		}
	}
	return newest, true
}

func decisionRepo(root string) string {
	return githubRepoFromRemote(runGitDetect(root, "git", "remote", "get-url", "origin"))
}

func decisionWireTime(t time.Time) string { return t.UTC().Format(time.RFC3339) }
