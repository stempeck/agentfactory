package cmd

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// decisionIntakeGrace re-reads the last seconds before the cursor because the store stamps a record
// before it commits it, so a later commit can carry an earlier stamp.
const decisionIntakeGrace = 10 * time.Second

// decisionIntakeMailRead holds one round's mail and thread replies, read once, so the budget can
// cut the listing from its tail without reading the store again.
type decisionIntakeMailRead struct {
	r       *decisionIntakeRound
	err     string
	mail    decisionIntakeStream
	threads decisionIntakeStream
}

// decisionIntakeStream is one cursor pair's read: every record the round READ in (CreatedAt, ID)
// order, and which of them may be listed.
type decisionIntakeStream struct {
	prev     string
	prevAt   time.Time
	read     []decisionIntakeReadMail
	listable []int
}

type decisionIntakeReadMail struct {
	iss      issuestore.Issue
	at       time.Time
	decision string
}

func (r *decisionIntakeRound) readMail() *decisionIntakeMailRead {
	m := &decisionIntakeMailRead{r: r}
	if r.prevErr != "" {
		m.err = r.prevErr
		return m
	}
	err := m.readMailboxes()
	if err == nil {
		err = m.readThreads()
	}
	if err != nil {
		m.err = err.Error()
	}
	return m
}

func (m *decisionIntakeMailRead) readMailboxes() error {
	var prev string
	var held []string
	if p := m.r.prev; p != nil {
		prev, held = p.MailThrough, p.MailAtCursor
	}
	s, err := newDecisionIntakeStream("mail_through", prev)
	if err != nil {
		return err
	}
	bound := ""
	if prev != "" {
		bound = decisionIntakeBound(s.prevAt.Add(-decisionIntakeGrace))
	} else {
		oldest, found, err := m.oldestOpenMail()
		if err != nil || !found {
			m.mail = s
			return err
		}
		bound = decisionIntakeBound(oldest)
	}
	var read []decisionIntakeReadMail
	for _, target := range escalationTargets() {
		got, err := m.r.v.dstore.List(m.r.v.ctx, issuestore.Filter{Assignee: target, Labels: []string{"mail:true"},
			IncludeClosed: true, CreatedAfter: bound})
		if err != nil {
			return fmt.Errorf("reading the %s mailbox: %w", target, err)
		}
		for _, iss := range got {
			read = append(read, decisionIntakeReadMail{iss: iss})
		}
	}
	s.admit(read, held, m.leftOut)
	m.mail = s
	return nil
}

// oldestOpenMail floors the first round: with no cursor, history starts at the oldest mail nobody
// has acknowledged yet, whatever its kind.
func (m *decisionIntakeMailRead) oldestOpenMail() (oldest time.Time, found bool, err error) {
	for _, target := range escalationTargets() {
		open, err := m.r.v.dstore.List(m.r.v.ctx, issuestore.Filter{Assignee: target, Labels: []string{"mail:true"}})
		if err != nil {
			return time.Time{}, false, fmt.Errorf("reading the open mail of %s: %w", target, err)
		}
		for _, iss := range open {
			if !found || iss.CreatedAt.Before(oldest) {
				oldest, found = iss.CreatedAt, true
			}
		}
	}
	return oldest, found, nil
}

// readThreads reads the replies to every raise mail an open root tracks. Replies are filed to the
// raiser, so each thread is read in the raiser's own mailbox.
func (m *decisionIntakeMailRead) readThreads() error {
	var prev string
	var held []string
	if p := m.r.prev; p != nil {
		prev, held = p.ThreadsThrough, p.ThreadsAtCursor
	}
	s, err := newDecisionIntakeStream("threads_through", prev)
	if err != nil {
		return err
	}
	raises := map[string]bool{}
	readThread := map[string]bool{}
	var read []decisionIntakeReadMail
	for i, d := range m.r.ledger {
		mailID := d.Source.MailID
		if mailID == "" {
			continue
		}
		raise, err := m.r.v.dstore.Get(m.r.v.ctx, mailID)
		if errors.Is(err, issuestore.ErrNotFound) {
			continue
		}
		if err != nil {
			return fmt.Errorf("reading raise mail %s of decision %s: %w", mailID, m.r.roots[i].ID, err)
		}
		raises[raise.ID] = true
		thread, raiser := decisionIntakeLabel(raise.Labels, "thread:"), decisionIntakeLabel(raise.Labels, "from:")
		key := raiser + "\x00" + thread
		if thread == "" || raiser == "" || readThread[key] {
			continue
		}
		readThread[key] = true
		bound := decisionIntakeBound(raise.CreatedAt)
		if prev != "" {
			bound = decisionIntakeBound(s.prevAt.Add(-decisionIntakeGrace))
		}
		got, err := m.r.v.dstore.List(m.r.v.ctx, issuestore.Filter{Assignee: raiser, Labels: []string{"mail:true", "thread:" + thread},
			IncludeClosed: true, CreatedAfter: bound})
		if err != nil {
			return fmt.Errorf("reading thread %s in the %s mailbox: %w", thread, raiser, err)
		}
		for _, iss := range got {
			read = append(read, decisionIntakeReadMail{iss: iss, decision: m.r.roots[i].ID})
		}
	}
	read = slices.DeleteFunc(read, func(e decisionIntakeReadMail) bool { return raises[e.iss.ID] })
	s.admit(read, held, m.leftOut)
	m.threads = s
	return nil
}

// leftOut is judged on raw labels: the message-type parser maps a wake to an ordinary notification.
// The supervisor's own mail is its handoff self-mail or an answer it delivered, never new prose.
func (m *decisionIntakeMailRead) leftOut(iss issuestore.Issue) bool {
	if hasLabel(iss.Labels, "msg-type:"+decisionWakeType) || decisionIntakeLabel(iss.Labels, "from:") == escalationTarget {
		return true
	}
	key := decision.MailSourceKey(iss.ID)
	return slices.ContainsFunc(m.r.roots, func(root issuestore.Issue) bool { return hasLabel(root.Labels, key) })
}

func newDecisionIntakeStream(field, prev string) (decisionIntakeStream, error) {
	s := decisionIntakeStream{prev: prev}
	if prev == "" {
		return s, nil
	}
	at, err := time.Parse(time.RFC3339Nano, prev)
	if err != nil {
		return s, fmt.Errorf("the previous sweep record's %s %q does not parse: %w", field, prev, err)
	}
	s.prevAt = at.UTC().Truncate(time.Microsecond)
	return s, nil
}

// admit sorts the round's records and decides which are READ and which of those may be listed.
// A record exactly at the grace bound is still READ, and the carry window includes it, so an idle
// round never lists it twice.
func (s *decisionIntakeStream) admit(records []decisionIntakeReadMail, held []string, leftOut func(issuestore.Issue) bool) {
	slices.SortFunc(records, func(a, b decisionIntakeReadMail) int {
		return cmp.Or(a.iss.CreatedAt.Compare(b.iss.CreatedAt), strings.Compare(a.iss.ID, b.iss.ID))
	})
	seen := map[string]bool{}
	for _, rec := range records {
		if seen[rec.iss.ID] || (s.prev != "" && rec.iss.CreatedAt.Before(s.prevAt.Add(-decisionIntakeGrace))) {
			continue
		}
		seen[rec.iss.ID] = true
		rec.at = rec.iss.CreatedAt.UTC().Truncate(time.Microsecond)
		s.read = append(s.read, rec)
		if !slices.Contains(held, rec.iss.ID) && !leftOut(rec.iss) {
			s.listable = append(s.listable, len(s.read)-1)
		}
	}
}

// listing lists the first n listable records. The cursor moves to the newest listed instant and
// never back, and it holds every READ id in its window except the ones cut into the backlog, which
// the next round lists.
func (s *decisionIntakeStream) listing(n int) (listed []decisionIntakeReadMail, through string, atCursor []string, backlog int) {
	through, throughAt := "", s.prevAt
	if s.prev != "" {
		through = s.prevAt.Format(decision.CursorTimeLayout)
	}
	if n > 0 {
		if last := s.read[s.listable[n-1]].at; s.prev == "" || last.After(s.prevAt) {
			through, throughAt = last.Format(decision.CursorTimeLayout), last
		}
	}
	cut := map[string]bool{}
	for k, i := range s.listable {
		if k < n {
			listed = append(listed, s.read[i])
		} else {
			cut[s.read[i].iss.ID] = true
		}
	}
	atCursor = []string{}
	if through != "" {
		for _, rec := range s.read {
			if !cut[rec.iss.ID] && !rec.at.Before(throughAt.Add(-decisionIntakeGrace)) && !rec.at.After(throughAt) {
				atCursor = append(atCursor, rec.iss.ID)
			}
		}
	}
	return listed, through, atCursor, len(cut)
}

// project lists the round's mail with the last drop entries cut and the cursor part rebuilt over
// what stays listed. New mail is cut before thread replies, which answer decisions already tracked.
// more is false once a larger drop would list nothing less.
func (m *decisionIntakeMailRead) project(drop int) (src decisionIntakeMailJSON, cur decisionIntakeMailCursor, more bool) {
	src = decisionIntakeMailJSON{State: decision.SourceStateOK, Items: []decisionIntakeMailItemJSON{}, Replies: []decisionIntakeReplyJSON{}}
	if m.err != "" {
		src.State, src.Error = decision.SourceStateError, m.err
		if prev := m.r.prev; prev != nil {
			cur = decisionIntakeMailCursor{MailThrough: prev.MailThrough, MailAtCursor: prev.MailAtCursor,
				ThreadsThrough: prev.ThreadsThrough, ThreadsAtCursor: prev.ThreadsAtCursor, Backlog: prev.Backlog.Mail}
		}
		return src, cur, false
	}
	items := min(decisionIntakeMailMax, len(m.mail.listable))
	replies := min(decisionIntakeMailMax, len(m.threads.listable))
	keepItems := max(items-drop, 0)
	keepReplies := max(replies-max(drop-items, 0), 0)

	listed, mailThrough, mailAt, mailBacklog := m.mail.listing(keepItems)
	for _, rec := range listed {
		src.Items = append(src.Items, decisionIntakeMailItemJSON{ID: rec.iss.ID, From: decisionIntakeLabel(rec.iss.Labels, "from:"),
			To: rec.iss.Assignee, Subject: rec.iss.Title})
	}
	listed, threadsThrough, threadsAt, threadsBacklog := m.threads.listing(keepReplies)
	for _, rec := range listed {
		src.Replies = append(src.Replies, decisionIntakeReplyJSON{ID: rec.iss.ID, From: decisionIntakeLabel(rec.iss.Labels, "from:"),
			To: rec.iss.Assignee, Subject: rec.iss.Title, Decision: rec.decision})
	}
	cur = decisionIntakeMailCursor{MailThrough: mailThrough, MailAtCursor: mailAt, ThreadsThrough: threadsThrough,
		ThreadsAtCursor: threadsAt, Backlog: mailBacklog + threadsBacklog}
	return src, cur, keepItems+keepReplies > 0
}

// decisionIntakeBound only ever widens the store's read: the exact cut is made in Go on parsed
// times, so flooring to the second cannot lose a record however the backend compares the bound.
func decisionIntakeBound(t time.Time) string {
	return t.UTC().Truncate(time.Second).Format(decision.CursorTimeLayout)
}

func decisionIntakeLabel(labels []string, prefix string) string {
	for _, l := range labels {
		if v, ok := strings.CutPrefix(l, prefix); ok {
			return v
		}
	}
	return ""
}
