package cmd

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const decisionIntakeNoRepoError = "origin names no GitHub repository"

// readPRs lists the open same-repository pull requests; ByHead feeds the branches source and the
// located proposals, Open the stale pass.
func (r *decisionIntakeRound) readPRs() (decisionIntakePRsJSON, decisionIntakePRsCursor) {
	prev := r.prevPRsThrough()
	src := decisionIntakePRsJSON{State: decision.SourceStateError, Items: []decisionIntakePRJSON{}}
	cur := decisionIntakePRsCursor{PRsThrough: prev}
	if r.repo == "" {
		src.Error = decisionIntakeNoRepoError
		return src, cur
	}
	listing, err := ghOpenPRs(r.v.ctx, r.repo, decisionIntakePRLimit)
	if err != nil {
		src.Error = err.Error()
		return src, cur
	}
	var since time.Time
	if prev != "" {
		if since, err = time.Parse(time.RFC3339, prev); err != nil {
			src.Error = fmt.Sprintf("the previous prs_through %q does not parse: %v", prev, err)
			return src, cur
		}
	}

	// GitHub stamps whole seconds and prs_through is written in whole seconds, so comparing at that
	// precision keeps a PR from reading as updated again on every round.
	var newest time.Time
	byHead := map[string][]int{}
	open := map[int]bool{}
	for _, pr := range listing {
		open[pr.Number] = true
		if pr.IsCrossRepository {
			continue
		}
		at := pr.UpdatedAt.UTC().Truncate(time.Second)
		src.Items = append(src.Items, decisionIntakePRJSON{Number: pr.Number, Head: pr.HeadRefName,
			UpdatedAt: at.Format(time.RFC3339), Updated: prev == "" || at.After(since)})
		byHead[pr.HeadRefName] = append(byHead[pr.HeadRefName], pr.Number)
		if at.After(newest) {
			newest = at
		}
	}
	cur.ByHead, cur.Open = byHead, open

	// The limit is judged on gh's own count: fork PRs fill the listing as much as ours do.
	if len(listing) >= decisionIntakePRLimit {
		src.Truncated = true
		src.Error = fmt.Sprintf("the pull request listing reached its limit of %d", decisionIntakePRLimit)
		return src, cur
	}
	src.State = decision.SourceStateOK
	cur.Complete = true
	if !newest.IsZero() && (prev == "" || newest.After(since)) {
		cur.PRsThrough = newest.Format(time.RFC3339)
	}
	return src, cur
}

type decisionIntakeDiscussions struct {
	replies  []decisionIntakePRReplyJSON
	unlinked []decisionIntakeUnlinkedJSON
	resolved []decisionIntakeResolvedJSON
	deferred map[string]bool // decision ids readStale must not list this round
	err      string
}

// readDiscussions is its own step, outside readPRs' early returns, so a failed or truncated listing
// still reads the replies of every open question. One deadline bounds all the reads of a round.
func (r *decisionIntakeRound) readDiscussions(open map[int]bool) decisionIntakeDiscussions {
	out := decisionIntakeDiscussions{replies: []decisionIntakePRReplyJSON{}, unlinked: []decisionIntakeUnlinkedJSON{},
		resolved: []decisionIntakeResolvedJSON{}, deferred: map[string]bool{}}
	want := map[int]bool{}
	for _, d := range r.ledger {
		if d.Kind != decision.KindReview || d.PR == nil {
			continue
		}
		switch {
		case d.Status == decision.StatusOpen || d.Status == decision.StatusRephrasing:
			want[d.PR.Num] = true
		case d.Status == decision.StatusSettled && open[d.PR.Num]:
			want[d.PR.Num] = true
		}
	}
	ctx, cancel := context.WithTimeout(r.v.ctx, decisionIntakeDiscussionDeadline)
	defer cancel()
	read := map[int]prDiscussion{}
	var unread []string
	var firstErr error
	for _, n := range slices.Sorted(maps.Keys(want)) {
		var err error = errors.New(decisionIntakeNoRepoError)
		if r.repo != "" {
			if err = ctx.Err(); err == nil {
				var disc prDiscussion
				if disc, err = ghPRDiscussion(ctx, r.repo, n); err == nil {
					read[n] = disc
				}
			}
		}
		if err != nil {
			unread = append(unread, fmt.Sprintf("#%d", n))
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	for _, d := range r.ledger {
		if d.Kind != decision.KindReview || d.PR == nil {
			continue
		}
		n := d.PR.Num
		disc, ok := read[n]
		switch {
		case d.Status == decision.StatusOpen || d.Status == decision.StatusRephrasing:
			if !ok {
				out.deferred[d.ID] = true
				continue
			}
			r.projectOpen(&out, d, disc)
		case d.Status == decision.StatusSettled && ok && open[n]:
			r.projectSettled(&out, d, disc)
		}
	}
	// With no repository prs already carries decisionIntakeNoRepoError; a second line would repeat it.
	if len(unread) > 0 && r.repo != "" {
		out.err = fmt.Sprintf("could not read the replies on pull request %s: %v", strings.Join(unread, ", "), firstErr)
	}
	return out
}

func (r *decisionIntakeRound) projectOpen(out *decisionIntakeDiscussions, d decision.Decision, disc prDiscussion) {
	n := d.PR.Num
	f := decisionReviewInputs(r.ledger, d.ID, n)
	if a := decisionLink(d); a != 0 {
		th := disc.threadHolding(a)
		if th == nil {
			// The verb refuses every reply of a decision whose asking comment is gone, so none is offered.
			out.unlinked = append(out.unlinked, decisionIntakeUnlinkedJSON{Decision: d.ID, PR: n, Comments: []string{},
				Reason: fmt.Sprintf("comment %d is not on pull request #%d", a, n)})
			return
		}
		if c := decisionLinkedCandidate(d, disc, f); c != nil {
			out.replies = append(out.replies, decisionIntakeReply(d, a, *c, th.Resolved, ""))
			out.deferred[d.ID] = true
		} else if th.Resolved {
			out.resolved = append(out.resolved, decisionIntakeResolvedJSON{Decision: d.ID, PR: n, Comment: a})
		}
		return
	}
	entry := decisionIntakeUnlinkedJSON{Decision: d.ID, PR: n, Comments: []string{}}
	for _, c := range decisionUnlinkedCandidates(d, disc, f) {
		if len(entry.Comments) == decisionIntakeUnlinkedMax {
			entry.More++
			continue
		}
		entry.Comments = append(entry.Comments, c.URL)
	}
	if len(entry.Comments) > 0 {
		out.deferred[d.ID] = true
	}
	out.unlinked = append(out.unlinked, entry)
}

// projectSettled lists the first eligible reply after the settling comment, which may be the answer
// the settlement missed. A named-comment settlement has no thread to read on.
func (r *decisionIntakeRound) projectSettled(out *decisionIntakeDiscussions, d decision.Decision, disc prDiscussion) {
	a := decisionLink(d)
	th := disc.threadHolding(a)
	if th == nil {
		return
	}
	if c := decisionLinkedCandidate(d, disc, decisionReviewInputs(r.ledger, d.ID, d.PR.Num)); c != nil {
		out.replies = append(out.replies, decisionIntakeReply(d, a, *c, th.Resolved, d.Settlement.Ref))
	}
}

func decisionIntakeReply(d decision.Decision, asked int64, c decision.Comment, resolved bool, after string) decisionIntakePRReplyJSON {
	return decisionIntakePRReplyJSON{Decision: d.ID, PR: d.PR.Num, Comment: asked, ID: c.ID, URL: c.URL,
		CreatedAt: decisionWireTime(c.CreatedAt), ByFactoryLogin: c.ViewerDidAuthor, Resolved: resolved, After: after}
}

func (r *decisionIntakeRound) readAgents() decisionIntakeAgentsJSON {
	src := decisionIntakeAgentsJSON{State: decision.SourceStateOK,
		Decisions: []decisionIntakeAgentDecisionJSON{}, ToDeliver: []decisionIntakeToDeliverJSON{}}
	for _, d := range r.ledger {
		if d.Status == decision.StatusOpen || d.Status == decision.StatusRephrasing {
			entry, err := r.agentDecision(d)
			if err != nil {
				return decisionIntakeAgentsError(d.ID, err)
			}
			src.Decisions = append(src.Decisions, entry)
		}
		entry, listed, err := r.toDeliverEntry(d)
		if err != nil {
			return decisionIntakeAgentsError(d.ID, err)
		}
		if listed {
			src.ToDeliver = append(src.ToDeliver, entry)
		}
	}
	return src
}

// locatedProposals reads only a complete listing: a truncated one can hide a second pull request
// on the same head, and with two, which one the answer belongs on would be a guess. A decision whose
// delivery state cannot be read is left out; the agents and stale sources report that read.
func (r *decisionIntakeRound) locatedProposals(p decisionIntakePRsCursor) []decision.LocatedProposal {
	proposals := []decision.LocatedProposal{}
	if !p.Complete {
		return proposals
	}
	for i, d := range r.ledger {
		prs := p.ByHead[d.Branch]
		if len(prs) != 1 {
			continue
		}
		if ok, err := decisionLocatable(r.v.ctx, r.read.store, r.v.root, r.roots[i], d); err != nil || !ok {
			continue
		}
		proposals = append(proposals, decision.LocatedProposal{ID: d.ID, PR: prs[0], Branch: d.Branch})
	}
	sort.Slice(proposals, func(a, b int) bool { return proposals[a].ID < proposals[b].ID })
	return proposals
}

// decisionLocatable admits only a raised decision. A tracked one has a source key, and every
// re-track records the pull request it names, so one the sweep recorded would be cleared again.
func decisionLocatable(ctx context.Context, store decisionRecordStore, root string, rec issuestore.Issue, d decision.Decision) (bool, error) {
	if decisionLabelValue(rec.Labels, decision.LabelSourcePrefix) != "" || d.PR != nil || d.Branch == "" {
		return false, nil
	}
	derived, err := decisionDeliveryState(ctx, store, root, d)
	if err != nil {
		return false, err
	}
	switch derived.Status {
	case decision.StatusOpen, decision.StatusRephrasing, decision.StatusAnswered, decision.StatusFailed:
		return true, nil
	}
	return false, nil
}

func decisionIntakeAgentsError(id string, err error) decisionIntakeAgentsJSON {
	return decisionIntakeAgentsJSON{State: decision.SourceStateError, Error: fmt.Sprintf("decision %s: %v", id, err),
		Decisions: []decisionIntakeAgentDecisionJSON{}, ToDeliver: []decisionIntakeToDeliverJSON{}}
}

// agentDecision reads the raiser's run as list does, so the round and the page agree on it.
func (r *decisionIntakeRound) agentDecision(d decision.Decision) (decisionIntakeAgentDecisionJSON, error) {
	ctx, store, root := r.v.ctx, r.read.store, r.v.root
	current, err := decisionRunCurrent(ctx, store, root, d.RaisedBy, d.Run)
	if err != nil {
		return decisionIntakeAgentDecisionJSON{}, err
	}
	holding := false
	if current {
		if holding, err = decisionRecordOpen(ctx, store, d.Run.Step); err != nil {
			return decisionIntakeAgentDecisionJSON{}, fmt.Errorf("reading step %s: %w", d.Run.Step, err)
		}
	}
	tenants, err := r.read.tenancy.tenants(ctx, d.Branch)
	if err != nil {
		return decisionIntakeAgentDecisionJSON{}, err
	}
	entry := decisionIntakeAgentDecisionJSON{ID: d.ID, Agent: d.RaisedBy, RunCurrent: current, Holding: holding,
		Running: r.read.agentRunning(d.RaisedBy), BranchRuns: []decisionIntakeBranchRunJSON{}}
	if holding {
		entry.Step = d.Run.Step
	}
	for _, tn := range tenants {
		entry.BranchRuns = append(entry.BranchRuns, decisionIntakeBranchRunJSON{Agent: tn.Agent, Worktree: tn.Worktree,
			Instance: tn.Instance, Creator: tn.Creator, RunLive: tn.RunLive})
	}
	return entry, nil
}

// toDeliverEntry carries the rule and recipient that apply now, from the one delivery rule.
func (r *decisionIntakeRound) toDeliverEntry(d decision.Decision) (decisionIntakeToDeliverJSON, bool, error) {
	ctx, store, root := r.v.ctx, r.read.store, r.v.root
	derived, err := decisionDeliveryState(ctx, store, root, d)
	if err != nil {
		return decisionIntakeToDeliverJSON{}, false, err
	}
	listed, err := decisionToDeliver(ctx, store, root, d, derived)
	if err != nil || !listed {
		return decisionIntakeToDeliverJSON{}, false, err
	}
	current, err := decisionRunCurrent(ctx, store, root, d.RaisedBy, d.Run)
	if err != nil {
		return decisionIntakeToDeliverJSON{}, false, err
	}
	holding := false
	if current {
		if holding, err = decisionRecordOpen(ctx, store, d.Run.Step); err != nil {
			return decisionIntakeToDeliverJSON{}, false, fmt.Errorf("decision %s: reading step %s: %w", d.ID, d.Run.Step, err)
		}
	}
	tenants, err := r.read.tenancy.tenants(ctx, d.Branch)
	if err != nil {
		return decisionIntakeToDeliverJSON{}, false, err
	}
	dest := decisionDestination(d, current, holding, tenants, true)
	return decisionIntakeToDeliverJSON{ID: d.ID, Rule: decisionRuleLabel(dest, current), Method: dest.Method,
		Target: dest.Target, File: dest.File, Section: dest.Section, Delivery: derived.State}, true, nil
}

// readStale keeps what was confirmed when a pull request cannot be read: the source reads error,
// but one unreadable PR does not hide the others. A pull request in the round's open listing needs
// no call of its own; one absent from it is still asked about, because absence is no evidence that
// it merged or closed.
func (r *decisionIntakeRound) readStale(branches *decisionIntakeBranchRead, open map[int]bool, deferred map[string]bool) decisionIntakeStaleJSON {
	src := decisionIntakeStaleJSON{State: decision.SourceStateOK, Items: []decisionIntakeStaleItemJSON{}}
	onOrigin, fetched := branches.originBranches()
	var unread []string
	var unreadErr error
	for _, d := range r.ledger {
		derived, err := decisionDeliveryState(r.v.ctx, r.read.store, r.v.root, d)
		if err != nil {
			return decisionIntakeStaleError(d.ID, err)
		}
		switch derived.Status {
		case decision.StatusOpen, decision.StatusRephrasing, decision.StatusAnswered, decision.StatusFailed:
		default:
			continue
		}
		// A question with replies still to read, or on a pull request whose replies went unread, is not stale yet.
		if deferred[d.ID] {
			continue
		}
		if d.PR != nil && r.repo != "" && !open[d.PR.Num] {
			state, err := ghItemState(r.repo, d.PR.Num, "pr")
			switch {
			case err != nil:
				unread = append(unread, fmt.Sprintf("#%d", d.PR.Num))
				if unreadErr == nil {
					unreadErr = err
				}
			case state == "MERGED" || state == "CLOSED":
				src.Items = append(src.Items, decisionIntakeStaleItemJSON{ID: d.ID,
					Reason: fmt.Sprintf("pull request #%d is %s", d.PR.Num, strings.ToLower(state))})
				continue
			}
		}
		gone, err := r.branchGone(d.Branch, onOrigin, fetched)
		if err != nil {
			return decisionIntakeStaleError(d.ID, err)
		}
		if gone {
			src.Items = append(src.Items, decisionIntakeStaleItemJSON{ID: d.ID,
				Reason: fmt.Sprintf("branch %s is gone from origin", d.Branch)})
		}
	}
	if len(unread) > 0 {
		src.State = decision.SourceStateError
		src.Error = fmt.Sprintf("could not read pull request %s: %v", strings.Join(unread, ", "), unreadErr)
	}
	return src
}

func decisionIntakeStaleError(id string, err error) decisionIntakeStaleJSON {
	return decisionIntakeStaleJSON{State: decision.SourceStateError, Error: fmt.Sprintf("decision %s: %v", id, err),
		Items: []decisionIntakeStaleItemJSON{}}
}

// branchGone needs an earlier round to have seen the branch on origin, this round's fetch to have
// succeeded without it, and no run known to be live on it: a branch that was never pushed, or
// whose tenancy cannot be read, is never taken for a deleted one.
func (r *decisionIntakeRound) branchGone(branch string, onOrigin map[string]bool, fetched bool) (bool, error) {
	if branch == "" || r.prev == nil || !fetched || onOrigin[branch] {
		return false, nil
	}
	if _, seen := r.prev.Heads[branch]; !seen {
		return false, nil
	}
	tenants, err := r.read.tenancy.tenants(r.v.ctx, branch)
	if errors.Is(err, errDecisionTenancyUnknown) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, tn := range tenants {
		if tn.RunLive {
			return false, nil
		}
	}
	return true, nil
}
