package decision

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

type Comment struct {
	ID              int64
	URL             string
	CreatedAt       time.Time
	ReplyTo         int64
	AuthorType      string
	ViewerDidAuthor bool
	Body            string
}

const AgentSignaturePattern = `^\[agent: [a-z0-9][a-z0-9-]{0,63}\]$`

var agentSignature = regexp.MustCompile(AgentSignaturePattern)

func HasAgentSignature(body string) bool {
	lines := strings.Split(body, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimRight(lines[i], " \t\r"); line != "" {
			return agentSignature.MatchString(line)
		}
	}
	return false
}

func CommentFragment(url string) string { _, frag, _ := strings.Cut(url, "#"); return frag }

func SameComment(a, b string) bool {
	fa := CommentFragment(a)
	return fa != "" && fa == CommentFragment(b)
}

// Refusal names why a comment cannot settle a decision, listed in evaluation order: the five exclusions, then
// set-aside, then position. RefusedNotAfterSettled is the position refusal when an After floor, not the asking
// comment, is the later bound.
type Refusal string

const (
	RefusedOpensThread     Refusal = "opens its thread"
	RefusedDeliveryRef     Refusal = "delivery ref"
	RefusedAgentSignature  Refusal = "agent signature"
	RefusedLinked          Refusal = "linked to another decision"
	RefusedBotAuthor       Refusal = "bot author"
	RefusedSetAside        Refusal = "set aside"
	RefusedNotAfterAsked   Refusal = "at or before the asking comment"
	RefusedNotAfterSettled Refusal = "at or before the settling comment"
	RefusedBehind          Refusal = "behind the candidate"
)

// CommentPosition orders comments as SettlementCandidate does: by CreatedAt, then by ID as an int64.
type CommentPosition struct {
	At time.Time
	ID int64
}

func (p CommentPosition) before(q CommentPosition) bool {
	if !p.At.Equal(q.At) {
		return p.At.Before(q.At)
	}
	return p.ID < q.ID
}

type CandidateInput struct {
	Thread       []Comment      // every comment of the asking comment's review thread, any order
	Asked        int64          // the decision's link, d.PR.Comment
	DeliveryRefs []string       // LedgerDeliveryRefs(unarchived ledger)
	Linked       map[int64]bool // LedgerLinks(unarchived ledger, d.ID)
	SetAside     []string       // d.SetAside
	After        CommentPosition
}

type CandidateResult struct {
	Candidate *Comment
	Refused   map[int64]Refusal
}

func SettlementCandidate(in CandidateInput) CandidateResult {
	if in.Asked == 0 {
		return CandidateResult{}
	}
	thread := append([]Comment(nil), in.Thread...)
	sort.SliceStable(thread, func(i, j int) bool {
		return position(thread[i]).before(position(thread[j]))
	})
	asked := -1
	for i, c := range thread {
		if c.ID == in.Asked {
			asked = i
			break
		}
	}
	if asked < 0 {
		return CandidateResult{}
	}
	floor, floorRefusal := position(thread[asked]), RefusedNotAfterAsked
	if !in.After.At.IsZero() && floor.before(in.After) {
		floor, floorRefusal = in.After, RefusedNotAfterSettled
	}

	res := CandidateResult{Refused: map[int64]Refusal{}}
	for i := range thread {
		c := &thread[i]
		refusal, refused := RefusedOpensThread, c.ReplyTo == 0
		if !refused {
			refusal, refused = FactoryWrite(*c, in.DeliveryRefs, in.Linked)
		}
		switch {
		case refused:
		case hasComment(in.SetAside, c.URL):
			refusal, refused = RefusedSetAside, true
		case !floor.before(position(*c)):
			refusal, refused = floorRefusal, true
		case res.Candidate != nil:
			refusal, refused = RefusedBehind, true
		}
		if refused {
			res.Refused[c.ID] = refusal
			continue
		}
		res.Candidate = c
	}
	return res
}

func position(c Comment) CommentPosition { return CommentPosition{At: c.CreatedAt, ID: c.ID} }

// EarliestComment is the first of cs in K4's order, the order SettlementCandidate reads a thread in.
func EarliestComment(cs []Comment) *Comment {
	var first *Comment
	for i := range cs {
		if first == nil || position(cs[i]).before(position(*first)) {
			first = &cs[i]
		}
	}
	return first
}

// FactoryWrite is the one statement of the exclusions that mark a comment as written by the factory; settle calls
// it for top-level comments, and SettlementCandidate for thread replies.
func FactoryWrite(c Comment, refs []string, linked map[int64]bool) (Refusal, bool) {
	switch {
	case hasComment(refs, c.URL):
		return RefusedDeliveryRef, true
	case HasAgentSignature(c.Body):
		return RefusedAgentSignature, true
	case linked[c.ID]:
		return RefusedLinked, true
	case c.AuthorType == "Bot":
		return RefusedBotAuthor, true
	}
	return "", false
}

// LedgerDeliveryRefs reads every thread entry, voided ones included, because Decision.Delivery holds only the last
// unvoided delivery and a voided rule-4 post is still a factory write.
func LedgerDeliveryRefs(ledger []Decision) []string {
	var refs []string
	for _, d := range ledger {
		for _, e := range d.Thread {
			if p, ok := e.Payload.(DeliveryEvent); ok && p.Ref != "" {
				refs = append(refs, p.Ref)
			}
		}
	}
	return refs
}

func LedgerLinks(ledger []Decision, self string) map[int64]bool {
	links := map[int64]bool{}
	for _, d := range ledger {
		if d.ID == self || d.Kind != KindReview || (d.Status != StatusOpen && d.Status != StatusRephrasing) {
			continue
		}
		if d.PR != nil && d.PR.Comment != 0 {
			links[d.PR.Comment] = true
		}
	}
	return links
}
