package decision

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	Version         = 1
	ExcerptMaxRunes = 4000
	Assignee        = "operator"
)

const (
	LabelDecision        = "decision:true"
	LabelEvent           = "decision-event:true"
	LabelSweep           = "decision-sweep:true"
	LabelKindPrefix      = "kind:"
	LabelDetectedPrefix  = "detected:"
	LabelRaisedByPrefix  = "raised-by:"
	LabelSourcePrefix    = "src:"
	LabelEventTypePrefix = "ev:"
	LabelViaPrefix       = "via:"
)

type Kind string

const (
	KindMail   Kind = "mail"
	KindDoc    Kind = "doc"
	KindGate   Kind = "gate"
	KindReview Kind = "review"
)

type Detected string

const (
	DetectedAgent Detected = "agent"
	DetectedScan  Detected = "scan"
)

type EventType string

const (
	EventRaised            EventType = "raised"
	EventLocated           EventType = "located"
	EventObserved          EventType = "observed"
	EventRephraseRequested EventType = "rephrase-requested"
	EventRestated          EventType = "restated"
	EventAnswered          EventType = "answered"
	EventDelivery          EventType = "delivery"
	EventWithdrawn         EventType = "withdrawn"
	EventReopened          EventType = "reopened"
	EventNote              EventType = "note"
	EventSettled           EventType = "settled"
	EventSetAside          EventType = "set-aside"
)

type Status string

const (
	StatusOpen         Status = "open"
	StatusRephrasing   Status = "rephrasing"
	StatusAnswered     Status = "answered"
	StatusDelivered    Status = "delivered"
	StatusWritten      Status = "written"
	StatusPosted       Status = "posted"
	StatusAcknowledged Status = "acknowledged"
	StatusFailed       Status = "failed"
	StatusWithdrawn    Status = "withdrawn"
	StatusSettled      Status = "settled"
)

const (
	DeliveryPending      = "pending"
	DeliveryDelivered    = "delivered"
	DeliveryAcknowledged = "acknowledged"
	DeliveryWritten      = "written"
	DeliveryPosted       = "posted"
	DeliveryFailed       = "failed"
)

const (
	MethodMail   = "mail"
	MethodDoc    = "doc"
	MethodGate   = "gate"
	MethodReview = "review"
)

const (
	BasisFirstEligibleReply = "first-eligible-reply"
	BasisNamedComment       = "named-comment"
)

type Option struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Implication string `json:"implication"`
}

type Source struct {
	Label   string `json:"label"`
	Subject string `json:"subject"`
	File    string `json:"file"`
	Section string `json:"section"`
	Anchor  string `json:"anchor"`
	MailID  string `json:"mail_id"`
}

type Run struct {
	Instance string `json:"instance"`
	Step     string `json:"step"`
	Worktree string `json:"worktree"`
	Formula  string `json:"formula"`
}

type Issue struct {
	Num   int    `json:"num"`
	Title string `json:"title"`
}

type PR struct {
	Num     int   `json:"num"`
	Comment int64 `json:"comment,omitempty"`
}

type Destination struct {
	Method  string `json:"method"`
	Target  string `json:"target"`
	File    string `json:"file"`
	Section string `json:"section"`
}

type RootDescription struct {
	V           int         `json:"v"`
	Question    string      `json:"question"`
	Options     []Option    `json:"options"`
	Excerpt     string      `json:"excerpt"`
	Source      Source      `json:"source"`
	RaisedBy    string      `json:"raised_by"`
	Run         Run         `json:"run"`
	Issue       *Issue      `json:"issue"`
	PR          *PR         `json:"pr"`
	Branch      string      `json:"branch"`
	Blocking    bool        `json:"blocking"`
	Destination Destination `json:"destination"`
}

type RootSpec struct {
	Title       string
	Kind        Kind
	Detected    Detected
	SourceKey   string
	Actor       string
	Description RootDescription
}

type Payload interface {
	EventType() EventType
	Attribution() (actor, via string)
}

type RaisedEvent struct {
	Actor string `json:"actor"`
	Via   string `json:"via"`
}

type LocatedEvent struct {
	Actor  string `json:"actor"`
	Via    string `json:"via"`
	Issue  *Issue `json:"issue"`
	PR     *PR    `json:"pr"`
	Branch string `json:"branch"`
}

type ObservedEvent struct {
	Actor    string `json:"actor"`
	Via      string `json:"via"`
	Blocking bool   `json:"blocking"`
	Evidence string `json:"evidence"`
}

type RephraseRequestedEvent struct {
	Actor    string `json:"actor"`
	Via      string `json:"via"`
	Asked    string `json:"asked"`
	Guidance string `json:"guidance"`
}

type RestatedEvent struct {
	Actor    string   `json:"actor"`
	Via      string   `json:"via"`
	Title    string   `json:"title"`
	Question string   `json:"question"`
	Options  []Option `json:"options"`
	Unable   bool     `json:"unable"`
	Note     string   `json:"note"`
}

type AnsweredEvent struct {
	Actor           string `json:"actor"`
	Via             string `json:"via"`
	Choice          string `json:"choice"`
	Text            string `json:"text"`
	AttachedClients *int   `json:"attached_clients,omitempty"`
}

type DeliveryEvent struct {
	Actor    string `json:"actor"`
	Via      string `json:"via"`
	Method   string `json:"method"`
	Target   string `json:"target"`
	State    string `json:"state"`
	Ref      string `json:"ref"`
	Note     string `json:"note"`
	Notified bool   `json:"notified"`
	Rule     string `json:"rule"`
	Run      *Run   `json:"run,omitempty"`
}

type WithdrawnEvent struct {
	Actor             string `json:"actor"`
	Via               string `json:"via"`
	Reason            string `json:"reason"`
	AnswerUndelivered bool   `json:"answer_undelivered"`
}

type ReopenedEvent struct {
	Actor  string `json:"actor"`
	Via    string `json:"via"`
	Reason string `json:"reason"`
}

type NoteEvent struct {
	Actor string `json:"actor"`
	Via   string `json:"via"`
	Text  string `json:"text"`
}

type SettledEvent struct {
	Actor          string `json:"actor"`
	Via            string `json:"via"`
	Ref            string `json:"ref"`
	Asked          int64  `json:"asked"`
	Matched        string `json:"matched"`
	Text           string `json:"text"`
	Basis          string `json:"basis"`
	ByFactoryLogin bool   `json:"by_factory_login"`
	CommentAt      string `json:"comment_at"`
	PRState        string `json:"pr_state"`
}

type SetAsideEvent struct {
	Actor  string   `json:"actor"`
	Via    string   `json:"via"`
	Refs   []string `json:"refs"`
	Reason string   `json:"reason"`
}

func (RaisedEvent) EventType() EventType            { return EventRaised }
func (LocatedEvent) EventType() EventType           { return EventLocated }
func (ObservedEvent) EventType() EventType          { return EventObserved }
func (RephraseRequestedEvent) EventType() EventType { return EventRephraseRequested }
func (RestatedEvent) EventType() EventType          { return EventRestated }
func (AnsweredEvent) EventType() EventType          { return EventAnswered }
func (DeliveryEvent) EventType() EventType          { return EventDelivery }
func (WithdrawnEvent) EventType() EventType         { return EventWithdrawn }
func (ReopenedEvent) EventType() EventType          { return EventReopened }
func (NoteEvent) EventType() EventType              { return EventNote }
func (SettledEvent) EventType() EventType           { return EventSettled }
func (SetAsideEvent) EventType() EventType          { return EventSetAside }

func (e RaisedEvent) Attribution() (actor, via string)            { return e.Actor, e.Via }
func (e LocatedEvent) Attribution() (actor, via string)           { return e.Actor, e.Via }
func (e ObservedEvent) Attribution() (actor, via string)          { return e.Actor, e.Via }
func (e RephraseRequestedEvent) Attribution() (actor, via string) { return e.Actor, e.Via }
func (e RestatedEvent) Attribution() (actor, via string)          { return e.Actor, e.Via }
func (e AnsweredEvent) Attribution() (actor, via string)          { return e.Actor, e.Via }
func (e DeliveryEvent) Attribution() (actor, via string)          { return e.Actor, e.Via }
func (e WithdrawnEvent) Attribution() (actor, via string)         { return e.Actor, e.Via }
func (e ReopenedEvent) Attribution() (actor, via string)          { return e.Actor, e.Via }
func (e NoteEvent) Attribution() (actor, via string)              { return e.Actor, e.Via }
func (e SettledEvent) Attribution() (actor, via string)           { return e.Actor, e.Via }
func (e SetAsideEvent) Attribution() (actor, via string)          { return e.Actor, e.Via }

func CapExcerpt(s string) string {
	if utf8.RuneCountInString(s) <= ExcerptMaxRunes {
		return s
	}
	return string([]rune(s)[:ExcerptMaxRunes])
}

func RootParams(spec RootSpec) (issuestore.CreateParams, error) {
	desc := spec.Description
	switch {
	case spec.Kind == "":
		return issuestore.CreateParams{}, errors.New("decision root has no kind")
	case spec.Detected == "":
		return issuestore.CreateParams{}, errors.New("decision root has no detected value")
	case desc.RaisedBy == "":
		return issuestore.CreateParams{}, errors.New("decision root has no raised_by")
	case spec.SourceKey != "" && !strings.HasPrefix(spec.SourceKey, LabelSourcePrefix):
		return issuestore.CreateParams{}, fmt.Errorf("source key %q does not start with %q", spec.SourceKey, LabelSourcePrefix)
	}
	desc.V = Version
	desc.Excerpt = CapExcerpt(desc.Excerpt)
	b, err := json.Marshal(desc)
	if err != nil {
		return issuestore.CreateParams{}, fmt.Errorf("encoding decision root: %w", err)
	}
	labels := []string{
		LabelDecision,
		LabelKindPrefix + string(spec.Kind),
		LabelDetectedPrefix + string(spec.Detected),
		LabelRaisedByPrefix + desc.RaisedBy,
	}
	if spec.SourceKey != "" {
		labels = append(labels, spec.SourceKey)
	}
	return issuestore.CreateParams{
		Title:       spec.Title,
		Description: string(b),
		Assignee:    Assignee,
		Type:        issuestore.TypeTask,
		Priority:    issuestore.PriorityNormal,
		Labels:      labels,
		Actor:       spec.Actor,
	}, nil
}

func EventParams(rootID string, p Payload) (issuestore.CreateParams, error) {
	if rootID == "" {
		return issuestore.CreateParams{}, errors.New("decision event has no root id")
	}
	if p == nil {
		return issuestore.CreateParams{}, errors.New("decision event has no payload")
	}
	typ := string(p.EventType())
	actor, via := p.Attribution()
	if actor == "" || via == "" {
		return issuestore.CreateParams{}, fmt.Errorf("%s event must carry both actor and via (got %q/%q)", typ, actor, via)
	}
	b, err := json.Marshal(p)
	if err != nil {
		return issuestore.CreateParams{}, fmt.Errorf("encoding %s event: %w", typ, err)
	}
	return issuestore.CreateParams{
		Title:       typ,
		Description: string(b),
		Assignee:    Assignee,
		Type:        issuestore.TypeTask,
		Parent:      rootID,
		Priority:    issuestore.PriorityNormal,
		Labels:      []string{LabelEvent, LabelEventTypePrefix + typ, LabelViaPrefix + via},
		Actor:       actor,
	}, nil
}

func DecodeRoot(root issuestore.Issue) (RootDescription, error) {
	var desc RootDescription
	if err := json.Unmarshal([]byte(root.Description), &desc); err != nil {
		return RootDescription{}, fmt.Errorf("decision %s: undecodable description: %w", root.ID, err)
	}
	if desc.V != Version {
		return RootDescription{}, fmt.Errorf("decision %s: description version %d, want %d", root.ID, desc.V, Version)
	}
	return desc, nil
}

var errUnknownEventType = errors.New("unknown decision event type")

func DecodeEvent(ev issuestore.Issue) (Payload, error) {
	var (
		p   Payload
		err error
	)
	switch EventType(ev.Title) {
	case EventRaised:
		p, err = decodePayload[RaisedEvent](ev.Description)
	case EventLocated:
		p, err = decodePayload[LocatedEvent](ev.Description)
	case EventObserved:
		p, err = decodePayload[ObservedEvent](ev.Description)
	case EventRephraseRequested:
		p, err = decodePayload[RephraseRequestedEvent](ev.Description)
	case EventRestated:
		p, err = decodePayload[RestatedEvent](ev.Description)
	case EventAnswered:
		p, err = decodePayload[AnsweredEvent](ev.Description)
	case EventDelivery:
		p, err = decodePayload[DeliveryEvent](ev.Description)
	case EventWithdrawn:
		p, err = decodePayload[WithdrawnEvent](ev.Description)
	case EventReopened:
		p, err = decodePayload[ReopenedEvent](ev.Description)
	case EventNote:
		p, err = decodePayload[NoteEvent](ev.Description)
	case EventSettled:
		p, err = decodePayload[SettledEvent](ev.Description)
	case EventSetAside:
		p, err = decodePayload[SetAsideEvent](ev.Description)
	default:
		return nil, fmt.Errorf("decision event %s: %w %q", ev.ID, errUnknownEventType, ev.Title)
	}
	if err != nil {
		return nil, fmt.Errorf("decision event %s (%s): undecodable description: %w", ev.ID, ev.Title, err)
	}
	return p, nil
}

func decodePayload[T Payload](description string) (Payload, error) {
	var p T
	if err := json.Unmarshal([]byte(description), &p); err != nil {
		return nil, err
	}
	return p, nil
}
