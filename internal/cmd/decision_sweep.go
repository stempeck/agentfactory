package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// decisionSweepRefusal never names the check that failed: the remedy is the same for every one,
// and naming it would teach a hand-editor which field to fix next.
const decisionSweepRefusal = "this is not the cursor of an intake; run af decision intake again"

const decisionArchiveAge = 14 * 24 * time.Hour

const decisionOriginPrefix = "refs/remotes/origin/"

func newDecisionSweepCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "sweep",
		Short: "Record the cursor of an intake read on stdin, and archive quiet decisions (supervisor or operator)",
		Args:  cobra.NoArgs,
		RunE:  runDecisionSweep,
	}
	c.Flags().Bool("json", false, "print {state, reason, id} and exit 0")
	return c
}

func init() {
	decisionCmd.AddCommand(newDecisionSweepCmd())
}

func runDecisionSweep(cmd *cobra.Command, _ []string) error {
	return runDecisionVerb(cmd, "", func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "sweep")
		if err != nil {
			return decisionResult{}, err
		}
		return v.sweep()
	})
}

func (v *decisionVerb) sweep() (decisionResult, error) {
	cur, ok := decodeDecisionCursor(v.cmd.InOrStdin())
	if !ok || !decisionCursorWellFormed(cur) || cur.ComputeDigest() != cur.Digest {
		return decisionResult{}, decisionRefused(decisionSweepRefusal)
	}
	prev, err := v.previousSweep()
	if err != nil {
		return decisionResult{}, err
	}
	if err := v.checkCursorOrigin(cur, prev); err != nil {
		return decisionResult{}, err
	}
	// Checked after the digest and origin checks: the git half of the name check would otherwise
	// run for every refused cursor that carries a head.
	for branch := range cur.Heads {
		if !decisionBranchNameOK(branch) {
			return decisionResult{}, decisionRefused(decisionSweepRefusal)
		}
	}

	heads, listErr := v.mergeHeads(prev.Heads, v.verifiedHeads(cur.Heads))
	params, err := decision.SweepParams(decision.SweepRecord{
		MailThrough:     cur.MailThrough,
		MailAtCursor:    cur.MailAtCursor,
		ThreadsThrough:  cur.ThreadsThrough,
		ThreadsAtCursor: cur.ThreadsAtCursor,
		Heads:           heads,
		PRsThrough:      cur.PRsThrough,
		Sources:         cur.Sources,
		Backlog:         cur.Backlog,
	})
	if err != nil {
		return decisionResult{}, err
	}
	rec, err := v.dstore.Create(v.ctx, params)
	if err != nil {
		return decisionResult{}, fmt.Errorf("recording the sweep record: %w", err)
	}

	var errs []error
	if listErr != nil {
		errs = append(errs, fmt.Errorf("recorded sweep record %s, but could not list origin's branches: %w; no gone branch was dropped", rec.ID, listErr))
	}
	if err := v.locate(cur.Located); err != nil {
		errs = append(errs, fmt.Errorf("recorded sweep record %s, then recording a located pull request failed: %w", rec.ID, err))
	}
	if err := v.closeOlderSweeps(rec); err != nil {
		errs = append(errs, fmt.Errorf("recorded sweep record %s, then closing the older sweep records failed: %w", rec.ID, err))
	} else if err := v.archive(); err != nil {
		errs = append(errs, fmt.Errorf("recorded sweep record %s, then the archive failed: %w", rec.ID, err))
	}
	if len(errs) > 0 {
		return decisionResult{}, errors.Join(errs...)
	}
	return decisionResult{id: rec.ID, lines: []string{rec.ID}}, nil
}

// decodeDecisionCursor is decodeJSONStdin's strict decode plus a refusal of anything after the
// object, which decodeJSONStdin cannot see once its decoder has buffered the input.
func decodeDecisionCursor(r io.Reader) (decision.Cursor, bool) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var cur decision.Cursor
	if err := dec.Decode(&cur); err != nil {
		return decision.Cursor{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return decision.Cursor{}, false
	}
	return cur, true
}

// decisionCursorWellFormed holds every stdin check that needs neither the store nor git.
func decisionCursorWellFormed(cur decision.Cursor) bool {
	for name, state := range cur.Sources {
		switch name {
		case decision.SourceMail, decision.SourceBranches, decision.SourcePRs, decision.SourceAgents:
		default:
			return false
		}
		if state != decision.SourceStateOK && state != decision.SourceStateError {
			return false
		}
	}
	if cur.Backlog.Mail < 0 || cur.Backlog.Branches < 0 || cur.Backlog.Bytes < 0 {
		return false
	}
	for _, s := range []string{cur.MailThrough, cur.ThreadsThrough, cur.PRsThrough} {
		if _, err := parseDecisionCursorTime(s); err != nil {
			return false
		}
	}
	for branch, sha := range cur.Heads {
		if !isValidBranchName(branch) || !commitPattern.MatchString(sha) {
			return false
		}
	}
	for _, id := range slices.Concat(cur.MailAtCursor, cur.ThreadsAtCursor) {
		if validateDecisionID(id) != nil {
			return false
		}
	}
	for _, p := range cur.Located {
		if validateDecisionID(p.ID) != nil || p.PR <= 0 || !isValidBranchName(p.Branch) {
			return false
		}
	}
	return true
}

func parseDecisionCursorTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	return time.Parse(time.RFC3339Nano, s)
}

// previousSweep reads the newest open sweep record. One that does not decode is read as no record:
// intake has already reported it, and this sweep's record supersedes it and closes it.
func (v *decisionVerb) previousSweep() (decision.SweepRecord, error) {
	sweeps, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelSweep}})
	if err != nil {
		return decision.SweepRecord{}, fmt.Errorf("listing decision sweep records: %w", err)
	}
	newest, ok := decisionNewestSweep(sweeps)
	if !ok {
		return decision.SweepRecord{}, nil
	}
	rec, err := decision.DecodeSweep(newest.Description)
	if err != nil {
		return decision.SweepRecord{}, nil
	}
	return rec, nil
}

// checkCursorOrigin ties the cursor to the store: its mail ids are escalation mail and its thread
// ids are replies in a cited thread, each "through" is the newest of its ids at the microsecond
// the store's nanoseconds are cut to, and neither moves back.
func (v *decisionVerb) checkCursorOrigin(cur decision.Cursor, prev decision.SweepRecord) error {
	refused := decisionRefused(decisionSweepRefusal)
	var mails []issuestore.Issue
	for _, id := range cur.MailAtCursor {
		m, _, err := v.escalationMail(id)
		var refusal decisionRefusal
		if errors.As(err, &refusal) {
			return refused
		}
		if err != nil {
			return err
		}
		mails = append(mails, m)
	}
	replies, err := v.threadReplies(cur.ThreadsAtCursor)
	if err != nil {
		return err
	}
	if replies == nil {
		return refused
	}
	for _, pair := range []struct {
		through, prevThrough string
		records              []issuestore.Issue
	}{
		{cur.MailThrough, prev.MailThrough, mails},
		{cur.ThreadsThrough, prev.ThreadsThrough, replies},
	} {
		ok, err := decisionThroughHolds(pair.through, pair.prevThrough, pair.records)
		if err != nil {
			return err
		}
		if !ok {
			return refused
		}
	}
	return nil
}

func decisionThroughHolds(through, prevThrough string, records []issuestore.Issue) (bool, error) {
	at, err := parseDecisionCursorTime(through)
	if err != nil {
		return false, nil
	}
	floor, err := parseDecisionCursorTime(prevThrough)
	if err != nil {
		return false, fmt.Errorf("the newest sweep record's time %q does not parse: %w", prevThrough, err)
	}
	if at.Before(floor) {
		return false, nil
	}
	// The bound never moves back, so when the record at the previous bound has left the read set (its
	// thread's root was archived) the bound stays the previous one while the window holds older records.
	want := floor
	for _, r := range records {
		if t := r.CreatedAt.Truncate(time.Microsecond); t.After(want) {
			want = t
		}
	}
	return at.Equal(want), nil
}

// threadReplies reads each id as a reply in the thread of a mail an open root cites, filed to that
// mail's sender. A nil result with a nil error means some id is not such a reply.
func (v *decisionVerb) threadReplies(ids []string) ([]issuestore.Issue, error) {
	if len(ids) == 0 {
		return []issuestore.Issue{}, nil
	}
	type thread struct{ label, raiser string }
	threads := map[thread]bool{}
	cited := map[string]bool{}
	roots, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelDecision}})
	if err != nil {
		return nil, fmt.Errorf("listing decision records: %w", err)
	}
	for _, root := range roots {
		if !isDecisionRoot(root) {
			continue
		}
		desc, err := decision.DecodeRoot(root)
		if err != nil || desc.Source.MailID == "" {
			continue
		}
		m, err := v.dstore.Get(v.ctx, desc.Source.MailID)
		if errors.Is(err, issuestore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading mail %s: %w", desc.Source.MailID, err)
		}
		cited[m.ID] = true
		label, raiser := decisionLabelValue(m.Labels, "thread:"), decisionLabelValue(m.Labels, "from:")
		if label != "" && raiser != "" {
			threads[thread{label, raiser}] = true
		}
	}
	replies := make([]issuestore.Issue, 0, len(ids))
	for _, id := range ids {
		m, err := v.dstore.Get(v.ctx, id)
		if errors.Is(err, issuestore.ErrNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("reading mail %s: %w", id, err)
		}
		if cited[m.ID] || !hasLabel(m.Labels, "mail:true") || !threads[thread{decisionLabelValue(m.Labels, "thread:"), m.Assignee}] {
			return nil, nil
		}
		replies = append(replies, m)
	}
	return replies, nil
}

func decisionLabelValue(labels []string, prefix string) string {
	for _, l := range labels {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v
		}
	}
	return ""
}

// verifiedHeads keeps a head only when git confirms it is on its branch's remote history. Any other
// answer, an unknown object included, drops that one head so a branch problem never blocks the
// rest of the cursor.
func (v *decisionVerb) verifiedHeads(heads map[string]string) map[string]string {
	branches := make([]string, 0, len(heads))
	for b := range heads {
		branches = append(branches, b)
	}
	sort.Strings(branches)
	verified := map[string]string{}
	for _, b := range branches {
		_, exit, _ := decisionGit(v.ctx, v.root, "merge-base", "--is-ancestor", "--end-of-options", heads[b], "origin/"+b)
		if exit == 0 {
			verified[b] = heads[b]
		}
	}
	return verified
}

// mergeHeads drops the previous heads of branches gone from origin, then lays the verified heads
// over them. When origin's branches cannot be listed nothing is dropped, and the error is returned
// for the caller to report after the record is written.
func (v *decisionVerb) mergeHeads(prev, verified map[string]string) (map[string]string, error) {
	merged := map[string]string{}
	out, exit, err := decisionGit(v.ctx, v.root, "for-each-ref", "--format=%(refname)", "refs/remotes/origin")
	var listErr error
	if exit != 0 {
		listErr = fmt.Errorf("git for-each-ref exited %d: %v", exit, err)
		maps.Copy(merged, prev)
	} else {
		onOrigin := map[string]bool{}
		for _, ref := range strings.Split(out, "\n") {
			if name, ok := strings.CutPrefix(ref, decisionOriginPrefix); ok {
				onOrigin[name] = true
			}
		}
		for b, sha := range prev {
			if onOrigin[b] {
				merged[b] = sha
			}
		}
	}
	maps.Copy(merged, verified)
	return merged, listErr
}

// locate records the pull request of each proposal that still applies. One that no longer does lost
// a race with a withdrawal, a delivery or another sweep since the intake, which is not a fault of
// the cursor, so it is skipped rather than refused; the next round derives it afresh.
func (v *decisionVerb) locate(proposals []decision.LocatedProposal) error {
	for _, p := range proposals {
		root, err := v.dstore.Get(v.ctx, p.ID)
		if errors.Is(err, issuestore.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading decision %s: %w", p.ID, err)
		}
		if !isDecisionRoot(root) {
			continue
		}
		evs, err := v.events(p.ID)
		if err != nil {
			return err
		}
		d, err := decision.Fold(root, evs)
		if err != nil {
			return err
		}
		ok, err := decisionLocatable(v.ctx, v.dstore, v.root, root, d)
		if err != nil {
			return err
		}
		if !ok || d.Branch != p.Branch {
			continue
		}
		// located replaces the issue, pull request and branch together: keep the issue and branch.
		if _, err := v.appendEvent(p.ID, decision.LocatedEvent{
			Actor: v.caller.actor, Via: v.caller.via, Issue: d.Issue, PR: &decision.PR{Num: p.PR}, Branch: d.Branch,
		}); err != nil {
			return err
		}
	}
	return nil
}

// closeOlderSweeps closes only the records created before rec, by (CreatedAt, ID), so two sweeps
// running at once can each close the other's predecessor but never both of themselves.
func (v *decisionVerb) closeOlderSweeps(rec issuestore.Issue) error {
	sweeps, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelSweep}})
	if err != nil {
		return fmt.Errorf("listing decision sweep records: %w", err)
	}
	for _, s := range sweeps {
		older := s.CreatedAt.Before(rec.CreatedAt) || (s.CreatedAt.Equal(rec.CreatedAt) && s.ID < rec.ID)
		if s.ID == rec.ID || !older {
			continue
		}
		if err := v.dstore.Close(v.ctx, s.ID, ""); err != nil {
			return fmt.Errorf("closing sweep record %s: %w", s.ID, err)
		}
	}
	return nil
}

// archive closes each root before its events, so a crash between the two leaves closed roots with
// open events (which the next sweep finishes first) and never an open root whose fold has lost
// its delivery and could be delivered again.
func (v *decisionVerb) archive() error {
	roots, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelDecision}})
	if err != nil {
		return fmt.Errorf("listing decision records: %w", err)
	}
	events, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelEvent}})
	if err != nil {
		return fmt.Errorf("listing decision events: %w", err)
	}
	byParent := map[string][]issuestore.Issue{}
	for _, ev := range events {
		byParent[ev.Parent] = append(byParent[ev.Parent], ev)
	}
	open := map[string]bool{}
	for _, root := range roots {
		open[root.ID] = true
	}

	parents := make([]string, 0, len(byParent))
	for parent := range byParent {
		if !open[parent] {
			parents = append(parents, parent)
		}
	}
	sort.Strings(parents)
	for _, parent := range parents {
		iss, err := v.dstore.Get(v.ctx, parent)
		if errors.Is(err, issuestore.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading decision %s: %w", parent, err)
		}
		if iss.Status.IsTerminal() && iss.CloseReason == config.CloseReasonDecisionArchived {
			if err := v.closeArchived(byParent[parent]); err != nil {
				return err
			}
		}
	}

	var ledger []decision.Decision
	for _, root := range roots {
		if !isDecisionRoot(root) {
			continue
		}
		d, err := decision.Fold(root, byParent[root.ID])
		if err != nil {
			return err
		}
		ledger = append(ledger, d)
	}
	asking := decisionPRsAsking(ledger)

	now := decisionListNow()
	for _, d := range ledger {
		evs := byParent[d.ID]
		archivable, err := v.archivable(d)
		if err != nil {
			return err
		}
		if d.Status == decision.StatusSettled && d.Kind == decision.KindReview && d.PR != nil && asking[d.PR.Num] {
			archivable = false
		}
		last := d.RaisedAt
		for _, ev := range evs {
			if ev.CreatedAt.After(last) {
				last = ev.CreatedAt
			}
		}
		if !archivable || now.Sub(last) <= decisionArchiveAge {
			continue
		}
		if err := v.dstore.Close(v.ctx, d.ID, config.CloseReasonDecisionArchived); err != nil {
			return fmt.Errorf("archiving decision %s: %w", d.ID, err)
		}
		if err := v.closeArchived(evs); err != nil {
			return err
		}
	}
	return nil
}

// decisionPRsAsking is the pull requests with an open or rephrasing review question. A settled review
// decision on one of them stays unarchived: settle and intake read only the unarchived ledger, so archiving it
// would free the reply that settled it to settle that question too.
func decisionPRsAsking(ledger []decision.Decision) map[int]bool {
	asking := map[int]bool{}
	for _, d := range ledger {
		if d.Kind == decision.KindReview && d.PR != nil && (d.Status == decision.StatusOpen || d.Status == decision.StatusRephrasing) {
			asking[d.PR.Num] = true
		}
	}
	return asking
}

// archivable reads the status as list derives it, so an answer mail a reset closed (failed) stays
// owed. A rule-2b mail stays owed too until a commit or a withdrawal is recorded, because the
// recipient was only a co-tenant of the branch and nothing has written the answer down.
func (v *decisionVerb) archivable(d decision.Decision) (bool, error) {
	derived, err := decisionDeliveryState(v.ctx, v.dstore, v.root, d)
	if err != nil {
		return false, err
	}
	switch derived.Status {
	case decision.StatusWithdrawn, decision.StatusWritten, decision.StatusPosted, decision.StatusSettled:
		return true, nil
	case decision.StatusDelivered, decision.StatusAcknowledged:
		return d.Delivery == nil || d.Delivery.Method != decision.MethodMail || d.Delivery.Rule != decisionRule2b, nil
	}
	return false, nil
}

func (v *decisionVerb) closeArchived(events []issuestore.Issue) error {
	for _, ev := range events {
		if err := v.dstore.Close(v.ctx, ev.ID, config.CloseReasonDecisionArchived); err != nil {
			return fmt.Errorf("archiving decision event %s: %w", ev.ID, err)
		}
	}
	return nil
}
