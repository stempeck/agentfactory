package cmd

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/decision"
)

const (
	decisionSettleNeedsReviewLine = "af decision settle needs --review <url>"
	decisionSettleOneReviewLine   = "af decision settle takes one --review unless --set-aside is given"
	decisionSettleNoNoteLine      = "af decision settle --set-aside needs --note <text>"
	decisionSettleNoteLine        = "--note is taken only with --set-aside"
	decisionSettleMatchesLine     = "--matches is not taken with --set-aside"
	decisionSettleKindLine        = "af decision settle is for a review decision on a pull request"
	decisionSettleNoneLeftLine    = "no reply left to read"
	decisionSettleOpensLine       = "that comment opens its thread; a settling comment is a reply"
	decisionSettleSetAsideOnLine  = "a set-aside names a reply in a review thread, or the comment the decision is settled on"
)

func init() { decisionCmd.AddCommand(newDecisionSettleCmd()) }

// No --via and no identity flag: decisionCallerDetail then refuses every agent but the supervisor
// without decision_authority.go knowing this verb exists.
func newDecisionSettleCmd() *cobra.Command {
	c := newDecisionIDCmd("settle <id> --review <url> [--matches KEY] | --review <url>... --set-aside --note TEXT",
		"Record the pull request comment that carries the answer, or replies that are not the answer (supervisor or operator)",
		runDecisionSettle)
	c.Flags().StringArray("review", nil, "record the pull request comment that carries the answer")
	c.Flags().String("matches", "", "the option key the reply picks")
	c.Flags().Bool("set-aside", false, "record that the named replies are not the answer (needs --note)")
	c.Flags().String("note", "", "with --set-aside, why the replies are not the answer")
	return c
}

type decisionSettleArgs struct {
	urls     []string
	matches  string
	setAside bool
	note     string
}

func runDecisionSettle(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "settle")
		if err != nil {
			return decisionResult{}, err
		}
		a, err := decisionSettleFlags(cmd)
		if err != nil {
			return decisionResult{}, err
		}
		return v.settle(args[0], a)
	})
}

// decisionSettleFlags settles the flag shape before any read, so a malformed call reads nothing and
// writes nothing.
func decisionSettleFlags(cmd *cobra.Command) (decisionSettleArgs, error) {
	var a decisionSettleArgs
	a.urls, _ = cmd.Flags().GetStringArray("review")
	a.setAside, _ = cmd.Flags().GetBool("set-aside")
	a.matches, _ = cmd.Flags().GetString("matches")
	hasNote := cmd.Flags().Changed("note")
	switch {
	case len(a.urls) == 0:
		return decisionSettleArgs{}, decisionRefused(decisionSettleNeedsReviewLine)
	case len(a.urls) > 1 && !a.setAside:
		return decisionSettleArgs{}, decisionRefused(decisionSettleOneReviewLine)
	case hasNote && !a.setAside:
		return decisionSettleArgs{}, decisionRefused(decisionSettleNoteLine)
	case a.setAside && !hasNote:
		return decisionSettleArgs{}, decisionRefused(decisionSettleNoNoteLine)
	case a.setAside && cmd.Flags().Changed("matches"):
		return decisionSettleArgs{}, decisionRefused(decisionSettleMatchesLine)
	}
	if a.setAside {
		a.note, _ = cmd.Flags().GetString("note")
		if err := decisionField("--note", validateDecisionText, a.note); err != nil {
			return decisionSettleArgs{}, err
		}
	}
	return a, nil
}

// decisionSettleSite is where a --review URL sits in the read discussion: thread is nil for a
// top-level comment.
type decisionSettleSite struct {
	c      decision.Comment
	thread *prThread
}

func (v *decisionVerb) settle(id string, a decisionSettleArgs) (decisionResult, error) {
	d, err := v.load(id)
	if err != nil {
		return decisionResult{}, err
	}
	if d.Kind != decision.KindReview || d.PR == nil {
		return decisionResult{}, decisionRefused(decisionSettleKindLine)
	}
	switch {
	case d.Withdrawal != nil:
		return decisionResult{}, decisionWithdrawnLine(d)
	case d.Answer != nil:
		return decisionResult{}, decisionAnsweredLine(d)
	case !a.setAside && d.Settlement != nil:
		return decisionResult{}, decisionRefusedf("decision %s is already settled on %s; set that reply aside first if it is not the answer", id, d.Settlement.Ref)
	}

	repo := decisionRepo(v.root)
	if repo == "" {
		return decisionResult{}, errors.New("origin is not a GitHub repository, so --review cannot confirm the comment")
	}
	prefix := "https://github.com/" + repo + "/pull/" + strconv.Itoa(d.PR.Num) + "#"
	for _, url := range a.urls {
		if fragment, ok := strings.CutPrefix(url, prefix); !ok || !decisionCommentFragment(fragment) {
			return decisionResult{}, decisionRefusedf("--review takes a comment on %s pull request #%d", repo, d.PR.Num)
		}
	}

	_, ledger, err := readDecisionLedger(v.ctx, v.dstore)
	if err != nil {
		return decisionResult{}, err
	}
	disc, err := ghPRDiscussion(v.ctx, repo, d.PR.Num)
	if err != nil {
		return decisionResult{}, fmt.Errorf("could not read pull request #%d: %v", d.PR.Num, err)
	}
	sites := make([]decisionSettleSite, 0, len(a.urls))
	for _, url := range a.urls {
		site, ok := disc.site(url)
		if !ok {
			return decisionResult{}, decisionRefusedf("comment %s is not on pull request #%d", decisionCommentDigits(url), d.PR.Num)
		}
		sites = append(sites, site)
	}
	f := decisionReviewInputs(ledger, d.ID, d.PR.Num)

	if a.setAside {
		for i, site := range sites {
			if err := f.checkSetAside(d, disc, a.urls[i], site); err != nil {
				return decisionResult{}, err
			}
		}
		return v.setAside(d, a, disc, f)
	}

	site := sites[0]
	basis, asked, err := f.checkSettlement(d, disc, site)
	if err != nil {
		return decisionResult{}, err
	}
	if a.matches != "" && !decisionHasOption(d.Options, a.matches) {
		keys := make([]string, 0, len(d.Options))
		for _, o := range d.Options {
			keys = append(keys, o.Key)
		}
		return decisionResult{}, decisionRefusedf("--matches %q is not one of this decision's options (%s)", a.matches, strings.Join(keys, ", "))
	}
	c := site.c
	ev, err := v.appendEvent(id, decision.SettledEvent{
		Actor: v.caller.actor, Via: v.caller.via, Ref: a.urls[0], Asked: asked, Matched: a.matches,
		Text: decision.CapExcerpt(c.Body), Basis: basis, ByFactoryLogin: c.ViewerDidAuthor,
		CommentAt: decisionWireTime(c.CreatedAt), PRState: disc.State,
	})
	if err != nil {
		return decisionResult{}, err
	}
	after, err := v.load(id)
	if err != nil {
		return decisionResult{}, err
	}
	switch {
	case after.Withdrawal != nil:
		return decisionResult{}, decisionWithdrawnLine(after)
	case after.Answer != nil:
		return decisionResult{}, decisionSupersededError(fmt.Sprintf(
			"decision %s was answered (%s, %s) while it was being settled; the answer stands", id, after.Answer.Via, decisionAt(after.Answer)))
	case after.Settlement == nil:
		return decisionResult{}, fmt.Errorf("decision %s: the settlement %s was written but does not fold as a settlement", id, ev.ID)
	case after.Settlement.EventID != ev.ID:
		return decisionResult{}, decisionSupersededError(fmt.Sprintf(
			"decision %s was settled first on %s; this settlement is kept as superseded", id, after.Settlement.Ref))
	}
	return decisionResult{id: id, lines: []string{id}}, nil
}

func (f decisionReviewFacts) checkSettlement(d decision.Decision, disc prDiscussion, site decisionSettleSite) (string, int64, error) {
	c := site.c
	if site.thread == nil {
		if decisionLink(d) != 0 {
			return "", 0, decisionRefusedf("decision %s is tied to a review thread; settle on a reply in it", d.ID)
		}
		if r, refused := decision.FactoryWrite(c, f.refs, f.linked); refused {
			return "", 0, f.factoryLine(r, c)
		}
		// No thread means K4 never sees this comment, so its set-aside is checked here, before the write.
		if d.IsSetAside(c.URL) {
			return "", 0, decisionRefusedf("that comment was set aside on decision %s; it is not the answer", d.ID)
		}
		return decision.BasisNamedComment, 0, nil
	}
	thread, asked, err := f.askingThread(d, disc, site)
	if err != nil {
		return "", 0, err
	}
	res := decision.SettlementCandidate(decision.CandidateInput{Thread: thread.Comments, Asked: asked,
		DeliveryRefs: f.refs, Linked: f.linked, SetAside: d.SetAside})
	switch r := res.Refused[c.ID]; r {
	case "":
	case decision.RefusedOpensThread:
		return "", 0, decisionRefused(decisionSettleOpensLine)
	case decision.RefusedSetAside:
		return "", 0, decisionRefusedf("that comment was set aside on decision %s; it is not the answer", d.ID)
	case decision.RefusedNotAfterAsked, decision.RefusedNotAfterSettled:
		return "", 0, decisionRefusedf("that comment was posted before decision %s's question", d.ID)
	case decision.RefusedBehind:
		return "", 0, decisionRefusedf("an earlier reply has not been read: %s; settle on it or set it aside", res.Candidate.URL)
	default:
		return "", 0, f.factoryLine(r, c)
	}
	// An empty verdict map is K4's answer to an asking comment outside the thread, never an acceptance.
	if res.Candidate == nil || res.Candidate.ID != c.ID {
		return "", 0, fmt.Errorf("decision %s: comment %d has no verdict in the thread of comment %d", d.ID, c.ID, asked)
	}
	return decision.BasisFirstEligibleReply, asked, nil
}

// checkSetAside admits the standing settlement's comment, or a reply in the decision's own thread
// (linked) or in a thread no other decision owns (unlinked). Position does not apply.
func (f decisionReviewFacts) checkSetAside(d decision.Decision, disc prDiscussion, url string, site decisionSettleSite) error {
	c := site.c
	if site.thread == nil {
		if d.Settlement == nil || !decision.SameComment(url, d.Settlement.Ref) {
			return decisionRefused(decisionSettleSetAsideOnLine)
		}
		if r, refused := decision.FactoryWrite(c, f.refs, f.linked); refused {
			return f.factoryLine(r, c)
		}
		return nil
	}
	if c.ReplyTo == 0 {
		return decisionRefused(decisionSettleOpensLine)
	}
	if r, refused := decision.FactoryWrite(c, f.refs, f.linked); refused {
		return f.factoryLine(r, c)
	}
	_, _, err := f.askingThread(d, disc, site)
	return err
}

func (f decisionReviewFacts) askingThread(d decision.Decision, disc prDiscussion, site decisionSettleSite) (*prThread, int64, error) {
	if a := decisionLink(d); a != 0 {
		th := disc.threadHolding(a)
		if th == nil || !th.holds(site.c.ID) {
			return nil, 0, decisionRefusedf("that comment is in another thread than decision %s's question", d.ID)
		}
		return th, a, nil
	}
	if owner := f.threadOwner(*site.thread); owner != "" {
		return nil, 0, decisionRefusedf("that comment is in decision %s's thread", owner)
	}
	root, _ := site.thread.root()
	return site.thread, root.ID, nil
}

func (f decisionReviewFacts) factoryLine(r decision.Refusal, c decision.Comment) error {
	exclusion := string(r)
	switch r {
	case decision.RefusedDeliveryRef:
		exclusion = "delivery ref of " + f.deliveredBy[decision.CommentFragment(c.URL)]
	case decision.RefusedLinked:
		exclusion = "linked to decision " + f.owners[c.ID]
	}
	return decisionRefusedf("that comment was posted by the factory (%s)", exclusion)
}

func (f decisionReviewFacts) threadOwner(th prThread) string {
	for _, c := range th.Comments {
		if owner, ok := f.owners[c.ID]; ok {
			return owner
		}
	}
	return ""
}

func (v *decisionVerb) setAside(d decision.Decision, a decisionSettleArgs, disc prDiscussion, f decisionReviewFacts) (decisionResult, error) {
	if _, err := v.appendEvent(d.ID, decision.SetAsideEvent{Actor: v.caller.actor, Via: v.caller.via, Refs: a.urls, Reason: a.note}); err != nil {
		return decisionResult{}, err
	}
	after, err := v.load(d.ID)
	if err != nil {
		return decisionResult{}, err
	}
	next := decisionLinkedCandidate(after, disc, f)
	if decisionLink(after) == 0 {
		next = decision.EarliestComment(decisionUnlinkedCandidates(after, disc, f))
	}
	if next == nil {
		return decisionResult{id: d.ID, lines: []string{d.ID, decisionSettleNoneLeftLine}}, nil
	}
	return decisionResult{id: d.ID, lines: []string{d.ID, "next reply to read: " + next.URL}}, nil
}

// decisionLinkedCandidate is K4's candidate in the thread of d's link. While a settlement stands, only a
// reply after the settling comment can be the next one, as intake lists it.
func decisionLinkedCandidate(d decision.Decision, disc prDiscussion, f decisionReviewFacts) *decision.Comment {
	a := decisionLink(d)
	th := disc.threadHolding(a)
	if th == nil {
		return nil
	}
	in := decision.CandidateInput{Thread: th.Comments, Asked: a, DeliveryRefs: f.refs, Linked: f.linked, SetAside: d.SetAside}
	if d.Settlement != nil {
		floor, ok := decisionSettlementFloor(*d.Settlement)
		if !ok {
			return nil
		}
		in.After = floor
	}
	return decision.SettlementCandidate(in).Candidate
}

// decisionUnlinkedCandidates is, for an unlinked decision, the K4 candidate of every thread no other
// review decision owns, counted from the thread root. settle and intake both call it, so they cannot
// offer a reply the other refuses.
func decisionUnlinkedCandidates(d decision.Decision, disc prDiscussion, f decisionReviewFacts) []decision.Comment {
	var out []decision.Comment
	for _, th := range disc.Threads {
		root, ok := th.root()
		if !ok || f.threadOwner(th) != "" {
			continue
		}
		res := decision.SettlementCandidate(decision.CandidateInput{Thread: th.Comments, Asked: root.ID,
			DeliveryRefs: f.refs, Linked: f.linked, SetAside: d.SetAside})
		if res.Candidate != nil {
			out = append(out, *res.Candidate)
		}
	}
	return out
}

// decisionSettlementFloor orders by the settling comment's recorded time and id, so it needs no read of
// that comment, which may have been deleted. A hand-edited record without either has no floor.
func decisionSettlementFloor(s decision.Settlement) (decision.CommentPosition, bool) {
	at, err := time.Parse(time.RFC3339, s.CommentAt)
	if err != nil {
		return decision.CommentPosition{}, false
	}
	id, err := strconv.ParseInt(decisionCommentDigits(s.Ref), 10, 64)
	if err != nil || id <= 0 {
		return decision.CommentPosition{}, false
	}
	return decision.CommentPosition{At: at, ID: id}, true
}

func decisionCommentDigits(url string) string {
	fragment := decision.CommentFragment(url)
	for _, prefix := range []string{"issuecomment-", "discussion_r"} {
		if digits, ok := strings.CutPrefix(fragment, prefix); ok {
			return digits
		}
	}
	return ""
}

// site finds url's comment by id among the comments its fragment can name: an issuecomment- among
// the top-level comments, a discussion_r among the review threads.
func (disc prDiscussion) site(url string) (decisionSettleSite, bool) {
	id, err := strconv.ParseInt(decisionCommentDigits(url), 10, 64)
	if err != nil {
		return decisionSettleSite{}, false
	}
	if strings.HasPrefix(decision.CommentFragment(url), "issuecomment-") {
		for _, c := range disc.TopLevel {
			if c.ID == id {
				return decisionSettleSite{c: c}, true
			}
		}
		return decisionSettleSite{}, false
	}
	for i := range disc.Threads {
		for _, c := range disc.Threads[i].Comments {
			if c.ID == id {
				return decisionSettleSite{c: c, thread: &disc.Threads[i]}, true
			}
		}
	}
	return decisionSettleSite{}, false
}

func (disc prDiscussion) threadHolding(id int64) *prThread {
	if id == 0 {
		return nil
	}
	for i := range disc.Threads {
		if disc.Threads[i].holds(id) {
			return &disc.Threads[i]
		}
	}
	return nil
}

func (th prThread) holds(id int64) bool {
	for _, c := range th.Comments {
		if c.ID == id {
			return true
		}
	}
	return false
}

func (th prThread) root() (decision.Comment, bool) {
	for _, c := range th.Comments {
		if c.ReplyTo == 0 {
			return c, true
		}
	}
	return decision.Comment{}, false
}
