package decision

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/issuestore"
)

type Original struct {
	Title    string
	Question string
	Options  []Option
}

type Rephrase struct {
	Asked    string
	Guidance string
	At       time.Time
}

type Answer struct {
	EventID         string
	Actor           string
	Via             string
	Choice          string
	Text            string
	AttachedClients *int
	At              time.Time
}

type Delivery struct {
	EventID  string
	Actor    string
	Via      string
	Method   string
	Target   string
	State    string
	Ref      string
	Note     string
	Notified bool
	Rule     string
	Run      *Run
	At       time.Time
}

type Withdrawal struct {
	EventID           string
	Actor             string
	Reason            string
	AnswerUndelivered bool
	At                time.Time
}

type Settlement struct {
	EventID        string
	Actor          string
	Via            string
	Ref            string
	Asked          int64
	Matched        string
	Text           string
	Basis          string
	ByFactoryLogin bool
	CommentAt      string
	PRState        string
	At             time.Time
}

type ThreadEntry struct {
	EventID    string
	Type       EventType
	At         time.Time
	Payload    Payload
	Superseded bool
}

type Decision struct {
	ID       string
	Kind     Kind
	Detected Detected
	RaisedBy string
	RaisedAt time.Time

	Title    string
	Question string
	Options  []Option
	Original *Original

	Excerpt     string
	Source      Source
	Run         Run
	Issue       *Issue
	PR          *PR
	StoredPR    *PR
	Branch      string
	Blocking    bool
	Destination Destination

	Status     Status
	Rephrase   *Rephrase
	Answer     *Answer
	Superseded []Answer
	Delivery   *Delivery
	Withdrawal *Withdrawal
	Settlement *Settlement
	SetAside   []string
	Thread     []ThreadEntry
}

var deliveryStatus = map[string]Status{
	DeliveryDelivered: StatusDelivered,
	DeliveryWritten:   StatusWritten,
	DeliveryPosted:    StatusPosted,
	DeliveryFailed:    StatusFailed,
}

// Fold is a pure function of the records: it takes no clock, so nothing changes with time. It sorts the events
// itself by (parsed CreatedAt, ID) because neither adapter's List order is chronological (RL-7).
func Fold(root issuestore.Issue, events []issuestore.Issue) (Decision, error) {
	desc, err := DecodeRoot(root)
	if err != nil {
		return Decision{}, err
	}
	kind, detected, err := rootKindAndDetected(root)
	if err != nil {
		return Decision{}, err
	}
	d := Decision{
		ID:          root.ID,
		Kind:        kind,
		Detected:    detected,
		RaisedBy:    desc.RaisedBy,
		RaisedAt:    root.CreatedAt,
		Title:       root.Title,
		Question:    desc.Question,
		Options:     desc.Options,
		Excerpt:     desc.Excerpt,
		Source:      desc.Source,
		Run:         desc.Run,
		Issue:       desc.Issue,
		PR:          desc.PR,
		Branch:      desc.Branch,
		Blocking:    desc.Blocking,
		Destination: desc.Destination,
		Thread:      make([]ThreadEntry, 0, len(events)),
	}

	sorted := append([]issuestore.Issue(nil), events...)
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Before(b.CreatedAt)
		}
		return a.ID < b.ID
	})

	lastReopen := -1
	for _, ev := range sorted {
		if ev.Parent != root.ID {
			return Decision{}, fmt.Errorf("decision %s: event %s belongs to %q", root.ID, ev.ID, ev.Parent)
		}
		p, err := DecodeEvent(ev)
		if errors.Is(err, errUnknownEventType) {
			d.Thread = append(d.Thread, ThreadEntry{EventID: ev.ID, Type: EventType(ev.Title), At: ev.CreatedAt})
			continue
		}
		if err != nil {
			return Decision{}, fmt.Errorf("decision %s: %w", root.ID, err)
		}
		if p.EventType() == EventReopened {
			lastReopen = len(d.Thread)
		}
		d.Thread = append(d.Thread, ThreadEntry{EventID: ev.ID, Type: p.EventType(), At: ev.CreatedAt, Payload: p})
	}

	lastRephrase, lastRestate := -1, -1
	settledAt := -1
	for i := range d.Thread {
		e := &d.Thread[i]
		voided := i < lastReopen
		switch p := e.Payload.(type) {
		case LocatedEvent:
			d.Issue, d.PR, d.Branch = p.Issue, p.PR, p.Branch
		case ObservedEvent:
			d.Blocking = p.Blocking
		case RephraseRequestedEvent:
			lastRephrase = i
			d.Rephrase = &Rephrase{Asked: p.Asked, Guidance: p.Guidance, At: e.At}
		case RestatedEvent:
			lastRestate = i
			if !p.Unable {
				if d.Original == nil {
					d.Original = &Original{Title: root.Title, Question: desc.Question, Options: desc.Options}
				}
				d.Title, d.Question, d.Options = p.Title, p.Question, p.Options
			}
		case AnsweredEvent:
			a := Answer{EventID: e.EventID, Actor: p.Actor, Via: p.Via, Choice: p.Choice, Text: p.Text, AttachedClients: p.AttachedClients, At: e.At}
			switch {
			case voided:
				e.Superseded = true
			case d.Answer == nil:
				d.Answer = &a
			default:
				e.Superseded = true
				d.Superseded = append(d.Superseded, a)
			}
		case DeliveryEvent:
			if _, ok := deliveryStatus[p.State]; !ok {
				return Decision{}, fmt.Errorf("decision %s: delivery event %s has unknown state %q", root.ID, e.EventID, p.State)
			}
			if !voided {
				d.Delivery = &Delivery{EventID: e.EventID, Actor: p.Actor, Via: p.Via, Method: p.Method, Target: p.Target,
					State: p.State, Ref: p.Ref, Note: p.Note, Notified: p.Notified, Rule: p.Rule, Run: p.Run, At: e.At}
			}
		case WithdrawnEvent:
			if d.Withdrawal == nil {
				d.Withdrawal = &Withdrawal{EventID: e.EventID, Actor: p.Actor, Reason: p.Reason, AnswerUndelivered: p.AnswerUndelivered, At: e.At}
			}
		case SettledEvent:
			switch {
			case voided:
				e.Superseded = true
				d.SetAside = appendComment(d.SetAside, p.Ref)
			case d.Settlement != nil, hasComment(d.SetAside, p.Ref):
				e.Superseded = true
			default:
				d.Settlement = &Settlement{EventID: e.EventID, Actor: p.Actor, Via: p.Via, Ref: p.Ref, Asked: p.Asked,
					Matched: p.Matched, Text: p.Text, Basis: p.Basis, ByFactoryLogin: p.ByFactoryLogin,
					CommentAt: p.CommentAt, PRState: p.PRState, At: e.At}
				settledAt = i
			}
		case SetAsideEvent:
			for _, ref := range p.Refs {
				d.SetAside = appendComment(d.SetAside, ref)
			}
			if d.Settlement != nil && hasComment(p.Refs, d.Settlement.Ref) {
				d.Thread[settledAt].Superseded = true
				d.Settlement = nil
			}
		}
	}

	d.StoredPR = d.PR
	if d.PR != nil && d.PR.Comment == 0 {
		link := reviewLabelLink(root.Labels, d.PR.Num)
		if link == 0 && d.Settlement != nil {
			link = d.Settlement.Asked
		}
		if link != 0 {
			pr := *d.PR
			pr.Comment = link
			d.PR = &pr
		}
	}

	switch {
	case d.Withdrawal != nil:
		d.Status = StatusWithdrawn
	case d.Delivery != nil:
		d.Status = deliveryStatus[d.Delivery.State]
	case d.Answer != nil:
		d.Status = StatusAnswered
	case d.Settlement != nil:
		d.Status = StatusSettled
	case lastRephrase > lastRestate:
		d.Status = StatusRephrasing
	default:
		d.Status = StatusOpen
	}
	return d, nil
}

func reviewLabelLink(labels []string, num int) int64 {
	for _, l := range labels {
		if pr, comment, ok := ReviewThreadOf(l); ok && pr == num {
			return comment
		}
	}
	return 0
}

func appendComment(refs []string, ref string) []string {
	if CommentFragment(ref) == "" || hasComment(refs, ref) {
		return refs
	}
	return append(refs, ref)
}

// IsSetAside reports whether ref names a comment set aside on d: the fold never settles d on it.
func (d Decision) IsSetAside(ref string) bool { return hasComment(d.SetAside, ref) }

func hasComment(refs []string, ref string) bool {
	for _, r := range refs {
		if SameComment(r, ref) {
			return true
		}
	}
	return false
}

func rootKindAndDetected(root issuestore.Issue) (Kind, Detected, error) {
	var kind Kind
	var detected Detected
	for _, l := range root.Labels {
		if v, ok := strings.CutPrefix(l, LabelKindPrefix); ok {
			kind = Kind(v)
		}
		if v, ok := strings.CutPrefix(l, LabelDetectedPrefix); ok {
			detected = Detected(v)
		}
	}
	switch kind {
	case KindMail, KindDoc, KindGate, KindReview:
	default:
		return "", "", fmt.Errorf("decision %s: kind label %q is not one of mail, doc, gate, review", root.ID, kind)
	}
	switch detected {
	case DetectedAgent, DetectedScan:
	default:
		return "", "", fmt.Errorf("decision %s: detected label %q is not one of agent, scan", root.ID, detected)
	}
	return kind, detected, nil
}

// Sentence is the thread line for an entry. A note shows its own text and a set-aside its recorded reason; every
// other event is a fixed sentence, so the wire carries no other prose composed from free-text fields.
func (e ThreadEntry) Sentence() string {
	switch p := e.Payload.(type) {
	case RaisedEvent:
		return "Raised."
	case LocatedEvent:
		return "Location updated."
	case ObservedEvent:
		return "Blocking or evidence updated."
	case RephraseRequestedEvent:
		return "Asked to rephrase."
	case RestatedEvent:
		if p.Unable {
			return "Could not be restated."
		}
		return "Restated."
	case AnsweredEvent:
		if e.Superseded {
			return "Answer superseded."
		}
		return "Answered."
	case SettledEvent:
		if e.Superseded {
			return "Settlement superseded."
		}
		return "Settled on the pull request."
	case DeliveryEvent:
		return "Delivery recorded: " + p.State + "."
	case WithdrawnEvent:
		return "Withdrawn."
	case ReopenedEvent:
		return "Reopened."
	case NoteEvent:
		return p.Text
	case SetAsideEvent:
		return p.Reason
	}
	return "Recorded " + string(e.Type) + "."
}
