package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/mail"
	"github.com/stempeck/agentfactory/internal/worktree"
)

const decisionRaiseCap = 20

const decisionRaiseIncompleteReason = "decision-raise-incomplete"

const (
	decisionStateOK         = "ok"
	decisionStateRefused    = "refused"
	decisionStateSuperseded = "superseded"
	decisionStateError      = "error"
)

type decisionVerbJSON struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	ID     string `json:"id"`
}

type decisionTrackInput struct {
	Kind        string                   `json:"kind"`
	Title       string                   `json:"title"`
	Question    string                   `json:"question"`
	Options     []decision.Option        `json:"options"`
	Excerpt     string                   `json:"excerpt"`
	Source      decisionTrackSourceInput `json:"source"`
	RaisedBy    string                   `json:"raised_by"`
	Issue       *decision.Issue          `json:"issue"`
	PR          *decision.PR             `json:"pr"`
	Branch      string                   `json:"branch"`
	Blocking    bool                     `json:"blocking"`
	Destination decisionTrackDestInput   `json:"destination"`
	Evidence    string                   `json:"evidence"`
	ThreadID    string                   `json:"thread_id"`
}

type decisionTrackSourceInput struct {
	Label   string `json:"label"`
	Subject string `json:"subject"`
	File    string `json:"file"`
	Section string `json:"section"`
	MailID  string `json:"mail_id"`
}

type decisionTrackDestInput struct {
	File    string `json:"file"`
	Section string `json:"section"`
}

type decisionRestateInput struct {
	Title    string            `json:"title"`
	Question string            `json:"question"`
	Options  []decision.Option `json:"options"`
}

const (
	decisionIDMaxLen        = 64
	decisionTextMaxRunes    = 10000
	decisionIDRefusal       = "decision id is not valid"
	decisionExistingLine    = "existing"
	decisionUnconfirmedLine = "link unconfirmed"
	decisionNoRunPrefix     = "no formula run recorded: "
	decisionGateNoFormula   = "decision kind gate needs the raising run's formula: "
)

var (
	decisionIDRule        = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
	decisionOptionKeyRule = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

// decisionRefusal is a refusal the caller can act on: --json reports it as state "refused", and text mode
// prints it as the one error line.
type decisionRefusal string

func (r decisionRefusal) Error() string { return string(r) }

func decisionRefused(line string) error { return decisionRefusal(line) }

func decisionRefusedf(format string, a ...any) error {
	return decisionRefusal(fmt.Sprintf(format, a...))
}

type decisionSupersededError string

func (s decisionSupersededError) Error() string { return string(s) }

func validateDecisionID(id string) error {
	if len(id) > decisionIDMaxLen || !decisionIDRule.MatchString(id) {
		return errors.New(decisionIDRefusal)
	}
	return nil
}

func validateDecisionOptionKey(key string) error {
	if !decisionOptionKeyRule.MatchString(key) {
		return fmt.Errorf("option key %q must match ^[A-Za-z0-9_-]{1,32}$", key)
	}
	return nil
}

// validateDecisionText is the mail-body rule: every free-text field may end up in a mail.
func validateDecisionText(text string) error {
	if text == "" {
		return errors.New("must not be empty")
	}
	if utf8.RuneCountInString(text) > decisionTextMaxRunes {
		return fmt.Errorf("must be at most %d characters", decisionTextMaxRunes)
	}
	for _, r := range text {
		if r == '\r' || (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f {
			return errors.New("control characters other than newline and tab are not allowed")
		}
	}
	return nil
}

// validateDecisionLine adds the single-line rule for text that becomes a mail subject or a label.
func validateDecisionLine(text string) error {
	if err := validateDecisionText(text); err != nil {
		return err
	}
	if strings.Contains(text, "\n") {
		return errors.New("must be one line")
	}
	return nil
}

func decisionField(name string, check func(string) error, value string) error {
	if err := check(value); err != nil {
		return decisionRefusedf("%s %v", name, err)
	}
	return nil
}

func validateDecisionOptions(field string, opts []decision.Option) error {
	seen := map[string]bool{}
	for _, o := range opts {
		if err := validateDecisionOptionKey(o.Key); err != nil {
			return decisionRefused(err.Error())
		}
		if seen[o.Key] {
			return decisionRefusedf("option key %q is given twice", o.Key)
		}
		seen[o.Key] = true
		if err := decisionField(field+" "+o.Key+" label", validateDecisionLine, o.Label); err != nil {
			return err
		}
		if o.Implication != "" {
			if err := decisionField(field+" "+o.Key+" implication", validateDecisionText, o.Implication); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateDecisionExcerpt caps before checking, because an excerpt is truncated at 4,000 runes rather than
// refused for its length.
func validateDecisionExcerpt(excerpt string) (string, error) {
	capped := decision.CapExcerpt(excerpt)
	if capped == "" {
		return "", nil
	}
	return capped, decisionField("excerpt", validateDecisionText, capped)
}

type decisionResult struct {
	id     string
	reason string
	lines  []string
}

// runDecisionVerb owns the output contract: with --json exactly one envelope on stdout and exit 0, without it
// the result's lines, or the error as the one refusal line with exit 1.
func runDecisionVerb(cmd *cobra.Command, envID string, run func() (decisionResult, error)) error {
	asJSON, _ := cmd.Flags().GetBool("json")
	res, err := run()
	if !asJSON {
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		for _, l := range res.lines {
			fmt.Fprintln(out, l)
		}
		return nil
	}
	env := decisionVerbJSON{State: decisionStateOK, Reason: res.reason, ID: res.id}
	if err != nil {
		var refusal decisionRefusal
		var superseded decisionSupersededError
		switch {
		case errors.As(err, &refusal):
			env.State = decisionStateRefused
		case errors.As(err, &superseded):
			env.State = decisionStateSuperseded
		default:
			env.State = decisionStateError
		}
		env.Reason = err.Error()
	}
	if env.ID == "" && env.State != decisionStateError {
		env.ID = envID
	}
	return json.NewEncoder(cmd.OutOrStdout()).Encode(env)
}

// decisionVerb holds a write verb's two handles (Lift A): the narrow decision handle for every decision
// record, and the guarded generic store it was opened as for what the handle cannot do (Ready, the wake).
type decisionVerb struct {
	cmd    *cobra.Command
	ctx    context.Context
	wd     string
	root   string
	store  issuestore.Store
	dstore decisionRecordStore
	caller decisionCallerInfo
}

// openDecisionVerb resolves without downgrading a root mismatch: a write to the wrong factory cannot be
// taken back.
func openDecisionVerb(cmd *cobra.Command, verb string) (*decisionVerb, error) {
	wd, err := getWd()
	if err != nil {
		return nil, err
	}
	warn := cmd.ErrOrStderr()
	if asJSON, _ := cmd.Flags().GetBool("json"); asJSON {
		warn = io.Discard
	}
	root, err := resolveInvokerRootWarn(wd, warn)
	if err != nil {
		return nil, err
	}
	store, err := newIssueStoreAt(root, os.Getenv("AF_ACTOR"))
	if err != nil {
		return nil, fmt.Errorf("opening the issue store: %w", err)
	}
	caller, err := decisionCallerDetail(cmd, verb)
	if err != nil {
		return nil, err
	}
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	return &decisionVerb{cmd: cmd, ctx: ctx, wd: wd, root: root, store: store, dstore: unguardedDecisionStore(store), caller: caller}, nil
}

func decisionArgID(args []string) string {
	if len(args) == 1 && validateDecisionID(args[0]) == nil {
		return args[0]
	}
	return ""
}

func isDecisionRoot(iss issuestore.Issue) bool {
	return iss.Assignee == decision.Assignee && iss.Parent == "" && !iss.Status.IsTerminal() &&
		hasLabel(iss.Labels, decision.LabelDecision)
}

func hasLabel(labels []string, want string) bool {
	for _, l := range labels {
		if l == want {
			return true
		}
	}
	return false
}

func (v *decisionVerb) events(id string) ([]issuestore.Issue, error) {
	evs, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Parent: id, Labels: []string{decision.LabelEvent}})
	if err != nil {
		return nil, fmt.Errorf("reading the events of decision %s: %w", id, err)
	}
	return evs, nil
}

// load applies RL-12.8: any record that is not a listed decision root reads as not found, so an event, a
// mail or a forged record cannot be acted on as a decision.
func (v *decisionVerb) load(id string) (decision.Decision, error) {
	if err := validateDecisionID(id); err != nil {
		return decision.Decision{}, decisionRefused(err.Error())
	}
	root, err := v.dstore.Get(v.ctx, id)
	if errors.Is(err, issuestore.ErrNotFound) {
		return decision.Decision{}, decisionRefusedf("decision %s not found", id)
	}
	if err != nil {
		return decision.Decision{}, fmt.Errorf("reading decision %s: %w", id, err)
	}
	if !isDecisionRoot(root) {
		return decision.Decision{}, decisionRefusedf("decision %s not found", id)
	}
	evs, err := v.events(id)
	if err != nil {
		return decision.Decision{}, err
	}
	return decision.Fold(root, evs)
}

func (v *decisionVerb) appendEvent(rootID string, p decision.Payload) (issuestore.Issue, error) {
	params, err := decision.EventParams(rootID, p)
	if err != nil {
		return issuestore.Issue{}, err
	}
	ev, err := v.dstore.Create(v.ctx, params)
	if err != nil {
		return issuestore.Issue{}, fmt.Errorf("recording the %s event on decision %s: %w", p.EventType(), rootID, err)
	}
	return ev, nil
}

// createDecision writes the root and its raised event. A root left without that event would break the read's
// integrity check, so a failed event write closes the root again and the verb fails (RL-13).
func (v *decisionVerb) createDecision(spec decision.RootSpec, raised decision.RaisedEvent) (string, error) {
	params, err := decision.RootParams(spec)
	if err != nil {
		return "", err
	}
	root, err := v.dstore.Create(v.ctx, params)
	if err != nil {
		return "", fmt.Errorf("recording the decision: %w", err)
	}
	if _, err := v.appendEvent(root.ID, raised); err != nil {
		if cerr := v.dstore.Close(v.ctx, root.ID, decisionRaiseIncompleteReason); cerr != nil {
			return "", fmt.Errorf("%w; closing the incomplete decision %s also failed: %v", err, root.ID, cerr)
		}
		return "", fmt.Errorf("%w; decision %s was closed as %s", err, root.ID, decisionRaiseIncompleteReason)
	}
	return root.ID, nil
}

func decisionAt(d *decision.Answer) string {
	return d.At.UTC().Format(time.RFC3339)
}

func decisionWithdrawnLine(d decision.Decision) error {
	return decisionRefusedf("decision %s was withdrawn (%s)", d.ID, d.Withdrawal.Reason)
}

func decisionAnsweredLine(d decision.Decision) error {
	return decisionRefusedf("decision %s is already answered (%s, %s)", d.ID, d.Answer.Via, decisionAt(d.Answer))
}

// wake files the supervisor's wake and returns the line that says what it achieved. The supervisor's own
// session is never woken by itself (RL-15), and a failed wake never fails the verb.
func (v *decisionVerb) wake(id, what, title string) string {
	subject := decisionWakeSubject(id, what, title)
	d := mail.Delivery{Reason: decisionWakeSkippedReason}
	if v.caller.door != decisionDoorSupervisorSession {
		d, _ = decisionWake(v.ctx, v.store, v.root, subject)
	}
	return strings.TrimSuffix(deliveryLine(escalationTarget, subject, d), "\n")
}

func init() {
	decisionCmd.AddCommand(
		newDecisionRaiseCmd(),
		newDecisionTrackCmd(),
		newDecisionAnswerCmd(),
		newDecisionRephraseCmd(),
		newDecisionRestateCmd(),
		newDecisionNoteCmd(),
		newDecisionWithdrawCmd(),
		newDecisionReopenCmd(),
		newDecisionFormCmd(),
	)
}

func newDecisionRaiseCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "raise --title T --question Q [--option KEY=LABEL]... [--implication KEY=TEXT]...",
		Short: "Raise a decision for the operator (agents only)",
		Args:  cobra.NoArgs,
		RunE:  runDecisionRaise,
	}
	c.Flags().String("title", "", "decision title")
	c.Flags().String("question", "", "the question the operator answers")
	c.Flags().StringArray("option", nil, "an option as KEY=LABEL (repeatable, kept in order)")
	c.Flags().StringArray("implication", nil, "an option's implication as KEY=TEXT (repeatable)")
	c.Flags().Bool("blocking", false, "the raising run waits on the answer")
	c.Flags().String("issue", "", "the GitHub issue number")
	c.Flags().String("file", "", "the document the question comes from")
	c.Flags().String("section", "", "the section of --file")
	c.Flags().String("excerpt", "", "the text the question comes from (kept to 4,000 characters)")
	c.Flags().Bool("json", false, "print {state, reason, id} and exit 0")
	return c
}

func runDecisionRaise(cmd *cobra.Command, _ []string) error {
	return runDecisionVerb(cmd, "", func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "raise")
		if err != nil {
			return decisionResult{}, err
		}
		f := cmd.Flags()
		title, _ := f.GetString("title")
		question, _ := f.GetString("question")
		optionArgs, _ := f.GetStringArray("option")
		implicationArgs, _ := f.GetStringArray("implication")
		blocking, _ := f.GetBool("blocking")
		issueArg, _ := f.GetString("issue")
		file, _ := f.GetString("file")
		section, _ := f.GetString("section")
		excerpt, _ := f.GetString("excerpt")

		if err := decisionField("--title", validateDecisionLine, title); err != nil {
			return decisionResult{}, err
		}
		if err := decisionField("--question", validateDecisionText, question); err != nil {
			return decisionResult{}, err
		}
		options, err := parseDecisionRaiseOptions(optionArgs, implicationArgs)
		if err != nil {
			return decisionResult{}, err
		}
		var issue *decision.Issue
		if f.Changed("issue") {
			n, err := strconv.Atoi(issueArg)
			if err != nil || n <= 0 {
				return decisionResult{}, decisionRefused("--issue takes a positive issue number")
			}
			issue = &decision.Issue{Num: n}
		}
		for name, value := range map[string]string{"--file": file, "--section": section} {
			if value != "" {
				if err := decisionField(name, validateDecisionLine, value); err != nil {
					return decisionResult{}, err
				}
			}
		}
		if excerpt, err = validateDecisionExcerpt(excerpt); err != nil {
			return decisionResult{}, err
		}

		agent := v.caller.actor
		open, err := v.openRaisedBy(agent)
		if err != nil {
			return decisionResult{}, err
		}
		if open >= decisionRaiseCap {
			return decisionResult{}, decisionRefusedf("%s already has %d open decisions; the operator must answer or withdraw one first", agent, decisionRaiseCap)
		}

		run, noRun, err := resolveDecisionRaiseRun(v.ctx, v.store, v.wd, v.root, agent)
		if err != nil {
			return decisionResult{}, err
		}
		id, err := v.createDecision(decision.RootSpec{
			Title:    title,
			Kind:     decision.KindMail,
			Detected: decision.DetectedAgent,
			Actor:    agent,
			Description: decision.RootDescription{
				Question:    question,
				Options:     options,
				Excerpt:     excerpt,
				Source:      decision.Source{Label: decision.MethodMail, File: file, Section: section},
				RaisedBy:    agent,
				Run:         run,
				Issue:       issue,
				Branch:      decisionRaiseBranch(v.wd, v.root, run.Worktree),
				Blocking:    blocking,
				Destination: decision.Destination{Method: decision.MethodMail, Target: agent},
			},
		}, decision.RaisedEvent{Actor: agent, Via: v.caller.via})
		if err != nil {
			return decisionResult{}, err
		}

		res := decisionResult{id: id, lines: []string{id, v.wake(id, "raised", title)}}
		if noRun != "" {
			res.reason = decisionNoRunPrefix + noRun
			res.lines = append(res.lines, res.reason)
		}
		return res, nil
	})
}

func parseDecisionRaiseOptions(optionArgs, implicationArgs []string) ([]decision.Option, error) {
	options := make([]decision.Option, 0, len(optionArgs))
	index := map[string]int{}
	for _, arg := range optionArgs {
		key, label, ok := strings.Cut(arg, "=")
		if !ok {
			return nil, decisionRefusedf("--option %q is not KEY=LABEL", arg)
		}
		if _, dup := index[key]; dup {
			return nil, decisionRefusedf("--option key %q is given twice", key)
		}
		index[key] = len(options)
		options = append(options, decision.Option{Key: key, Label: label})
	}
	implied := map[string]bool{}
	for _, arg := range implicationArgs {
		key, text, ok := strings.Cut(arg, "=")
		if !ok {
			return nil, decisionRefusedf("--implication %q is not KEY=TEXT", arg)
		}
		i, known := index[key]
		if !known {
			return nil, decisionRefusedf("--implication key %q has no matching --option", key)
		}
		if implied[key] {
			return nil, decisionRefusedf("--implication key %q is given twice", key)
		}
		implied[key] = true
		options[i].Implication = text
	}
	if err := validateDecisionOptions("--option", options); err != nil {
		return nil, err
	}
	return options, nil
}

// openRaisedBy counts RL-12.1's open decisions: raised by the agent itself (detected:agent) and folding to
// open or rephrasing.
func (v *decisionVerb) openRaisedBy(agent string) (int, error) {
	roots, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{
		decision.LabelDecision,
		decision.LabelRaisedByPrefix + agent,
		decision.LabelDetectedPrefix + string(decision.DetectedAgent),
	}})
	if err != nil {
		return 0, fmt.Errorf("counting %s's open decisions: %w", agent, err)
	}
	if len(roots) == 0 {
		return 0, nil
	}
	evs, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelEvent}})
	if err != nil {
		return 0, fmt.Errorf("counting %s's open decisions: %w", agent, err)
	}
	byParent := map[string][]issuestore.Issue{}
	for _, ev := range evs {
		byParent[ev.Parent] = append(byParent[ev.Parent], ev)
	}
	open := 0
	for _, root := range roots {
		if root.Parent != "" {
			continue
		}
		d, err := decision.Fold(root, byParent[root.ID])
		if err != nil {
			return 0, err
		}
		if d.Status == decision.StatusOpen || d.Status == decision.StatusRephrasing {
			open++
		}
	}
	return open, nil
}

// decisionRaiseBranch reads the caller's live branch; a detached HEAD falls back to the worktree's recorded
// branch (RL-13). An unreadable meta leaves the branch unknown rather than guessing one.
func decisionRaiseBranch(wd, root, worktreeID string) string {
	if b := runGitDetect(wd, "git", "symbolic-ref", "--short", "-q", "HEAD"); b != "" {
		return b
	}
	if worktreeID == "" {
		return ""
	}
	meta, err := worktree.ReadMeta(root, worktreeID)
	if err != nil {
		return ""
	}
	return meta.Branch
}

func newDecisionTrackCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "track",
		Short: "Record a decision found in mail, a document, a pull request or a gate (JSON on stdin)",
		Args:  cobra.NoArgs,
		RunE:  runDecisionTrack,
	}
	c.Flags().Bool("json", false, "print {state, reason, id} and exit 0")
	return c
}

func runDecisionTrack(cmd *cobra.Command, _ []string) error {
	return runDecisionVerb(cmd, "", func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "track")
		if err != nil {
			return decisionResult{}, err
		}
		var in decisionTrackInput
		if err := decodeJSONStdin(cmd, &in); err != nil {
			return decisionResult{}, decisionRefused(err.Error())
		}
		if err := validateDecisionTrackInput(in); err != nil {
			return decisionResult{}, err
		}
		excerpt, err := validateDecisionExcerpt(in.Excerpt)
		if err != nil {
			return decisionResult{}, err
		}
		kind := decision.Kind(in.Kind)

		raiser := in.RaisedBy
		var mailRecord *issuestore.Issue
		if in.Source.MailID != "" {
			if in.RaisedBy != "" {
				return decisionResult{}, decisionRefused("raised_by is the cited mail's sender; leave it out when source.mail_id is given")
			}
			m, sender, err := v.escalationMail(in.Source.MailID)
			if err != nil {
				return decisionResult{}, err
			}
			mailRecord, raiser = &m, sender
		} else if raiser == "" {
			return decisionResult{}, decisionRefused("raised_by is required when no source.mail_id is cited")
		}

		key, err := decisionTrackKey(kind, in, raiser)
		if err != nil {
			return decisionResult{}, err
		}
		existing, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelDecision, key}})
		if err != nil {
			return decisionResult{}, fmt.Errorf("looking up %s: %w", key, err)
		}
		var run decision.Run
		runResolved := false
		if kind == decision.KindGate {
			keyed := existing
			existing = gateRootsMatching(keyed, func(d decision.RootDescription) bool {
				return in.Source.MailID != "" && d.Source.MailID == in.Source.MailID
			})
			if len(existing) == 0 && mailRecord != nil {
				if run, err = decisionMailRun(v.ctx, v.store, v.root, raiser, in.Branch, *mailRecord); err != nil {
					return decisionResult{}, err
				}
				runResolved = true
				existing = gateRootsMatching(keyed, func(d decision.RootDescription) bool {
					return run.Instance != "" && d.Run.Instance == run.Instance
				})
			}
		}
		if root, ok := oldestDecisionRoot(existing); ok {
			return v.trackExisting(root, in)
		}
		if kind == decision.KindReview {
			root, ok, err := v.adoptableReviewRoot(in)
			if err != nil {
				return decisionResult{}, err
			}
			if ok {
				return v.trackExisting(root, in)
			}
		}
		if kind == decision.KindDoc && in.Destination.File == "" {
			return decisionResult{}, decisionRefused("decision kind doc needs destination.file; it is usually source.file")
		}

		detected := decision.DetectedScan
		if mailRecord != nil {
			detected = decision.DetectedAgent
			if !runResolved {
				if run, err = decisionMailRun(v.ctx, v.store, v.root, raiser, in.Branch, *mailRecord); err != nil {
					return decisionResult{}, err
				}
			}
		}
		if kind == decision.KindGate {
			switch {
			case mailRecord == nil:
				return decisionResult{}, decisionRefused(decisionGateNoFormula + "no source.mail_id is cited, so there is no raising run to read")
			case run.Instance == "":
				return decisionResult{}, decisionRefusedf(decisionGateNoFormula+"%s has no open formula run created before mail %s", raiser, mailRecord.ID)
			case run.Formula == "":
				return decisionResult{}, decisionRefusedf(decisionGateNoFormula+"formula instance %s names no formula", run.Instance)
			}
		}

		dest := decision.Destination{Method: string(kind), File: in.Destination.File, Section: in.Destination.Section}
		if kind == decision.KindMail {
			dest.Target = raiser
		}
		options := in.Options
		if kind == decision.KindGate {
			options = decision.GateOptions()
		}
		pr, unconfirmed := in.PR, false
		if want := decisionTrackWant(in); kind == decision.KindReview && want != 0 {
			confirmed, err := v.confirmComment(in.PR.Num, want)
			if err != nil {
				return decisionResult{}, err
			}
			pr = &decision.PR{Num: in.PR.Num, Comment: want}
			if !confirmed {
				// A src:review: key would let the fold derive the very link GitHub did not confirm.
				key, pr.Comment, unconfirmed = decision.PRSourceKey(in.PR.Num, in.Question), 0, true
			}
		}
		id, err := v.createDecision(decision.RootSpec{
			Title:     in.Title,
			Kind:      kind,
			Detected:  detected,
			SourceKey: key,
			Actor:     v.caller.actor,
			Description: decision.RootDescription{
				Question: in.Question,
				Options:  options,
				Excerpt:  excerpt,
				Source: decision.Source{
					Label: in.Source.Label, Subject: in.Source.Subject, File: in.Source.File,
					Section: in.Source.Section, Anchor: decision.Anchor(in.Question), MailID: in.Source.MailID,
				},
				RaisedBy:    raiser,
				Run:         run,
				Issue:       in.Issue,
				PR:          pr,
				Branch:      in.Branch,
				Blocking:    in.Blocking,
				Destination: dest,
			},
		}, decision.RaisedEvent{Actor: v.caller.actor, Via: v.caller.via})
		if err != nil {
			return decisionResult{}, err
		}
		if unconfirmed {
			return decisionResult{id: id, reason: decisionUnconfirmedLine, lines: []string{id, decisionUnconfirmedLine}}, nil
		}
		return decisionResult{id: id, lines: []string{id}}, nil
	})
}

const decisionGateHoldsLine = "this answer would not release the gate: choose approve or reject, or give a note with changes"

func decisionGateOptionsLine() string {
	var parts []string
	for _, o := range decision.GateOptions() {
		parts = append(parts, o.Key+" ("+o.Label+")")
	}
	return strings.Join(parts, ", ")
}

func validateDecisionTrackInput(in decisionTrackInput) error {
	switch decision.Kind(in.Kind) {
	case decision.KindMail, decision.KindDoc, decision.KindGate, decision.KindReview:
	default:
		return decisionRefusedf("kind %q is not one of mail, doc, gate, review", in.Kind)
	}
	if err := decisionField("title", validateDecisionLine, in.Title); err != nil {
		return err
	}
	if err := decisionField("question", validateDecisionText, in.Question); err != nil {
		return err
	}
	if err := validateDecisionOptions("option", in.Options); err != nil {
		return err
	}
	if decision.Kind(in.Kind) == decision.KindGate && len(in.Options) > 0 {
		return decisionRefused("decision kind gate takes no options; its options are fixed: " + decisionGateOptionsLine())
	}
	optional := []struct {
		name, value string
		check       func(string) error
	}{
		{"source.label", in.Source.Label, validateDecisionLine},
		{"source.subject", in.Source.Subject, validateDecisionLine},
		{"source.file", in.Source.File, validateDecisionLine},
		{"source.section", in.Source.Section, validateDecisionLine},
		{"source.mail_id", in.Source.MailID, validateDecisionLine},
		{"raised_by", in.RaisedBy, validateDecisionLine},
		{"branch", in.Branch, validateDecisionLine},
		{"destination.file", in.Destination.File, validateDecisionLine},
		{"destination.section", in.Destination.Section, validateDecisionLine},
		{"evidence", in.Evidence, validateDecisionText},
	}
	for _, o := range optional {
		if o.value != "" {
			if err := decisionField(o.name, o.check, o.value); err != nil {
				return err
			}
		}
	}
	if in.Issue != nil {
		if in.Issue.Title != "" {
			if err := decisionField("issue.title", validateDecisionLine, in.Issue.Title); err != nil {
				return err
			}
		}
		if in.Issue.Num <= 0 {
			return decisionRefused("issue.num must be a positive issue number")
		}
	}
	if in.ThreadID != "" && decisionThreadComment(in.ThreadID) == 0 {
		return decisionRefused("thread_id must be the review comment's numeric id")
	}
	if in.PR != nil && in.PR.Num <= 0 {
		return decisionRefused("pr.num must be a positive pull request number")
	}
	if in.PR != nil && in.PR.Comment < 0 {
		return decisionRefused("pr.comment must be a positive review comment id")
	}
	if in.PR != nil && in.ThreadID != "" && in.PR.Comment != 0 && in.PR.Comment != decisionThreadComment(in.ThreadID) {
		return decisionRefusedf("thread_id %s and pr.comment %d name different comments", in.ThreadID, in.PR.Comment)
	}
	if f := in.Destination.File; f != "" {
		if path.IsAbs(f) || strings.Contains(f, "..") || !strings.HasSuffix(f, ".md") {
			return decisionRefusedf("destination.file %q must be a relative path without .. that ends in .md", f)
		}
	}
	return nil
}

// decisionTrackKey keys by kind. A document or form path must already be clean, so two spellings of one
// file cannot split one decision in two.
func decisionTrackKey(kind decision.Kind, in decisionTrackInput, raiser string) (string, error) {
	cleanFile := func() error {
		f := in.Source.File
		if f == "" {
			return decisionRefusedf("decision kind %s needs source.file", kind)
		}
		if path.Clean(f) != f || path.IsAbs(f) {
			return decisionRefusedf("source.file %q must be a clean relative path", f)
		}
		return nil
	}
	switch kind {
	case decision.KindMail:
		if in.Source.MailID == "" {
			return "", decisionRefused("decision kind mail needs source.mail_id")
		}
		return decision.MailSourceKey(in.Source.MailID), nil
	case decision.KindDoc:
		if err := cleanFile(); err != nil {
			return "", err
		}
		return decision.DocSourceKey(in.Source.File, in.Question), nil
	case decision.KindGate:
		if err := cleanFile(); err != nil {
			return "", err
		}
		return decision.GateSourceKey(raiser, in.Source.File), nil
	default:
		if in.PR == nil {
			return "", decisionRefused("decision kind review needs pr")
		}
		if in.ThreadID != "" {
			return decision.ReviewSourceKey(in.PR.Num, in.ThreadID), nil
		}
		return decision.PRSourceKey(in.PR.Num, in.Question), nil
	}
}

// escalationMail checks that a cited mail is escalation mail (P2:F-23): a mail record in a mailbox of
// escalationTargets(). Its sender is the raiser.
func (v *decisionVerb) escalationMail(id string) (issuestore.Issue, string, error) {
	m, err := v.dstore.Get(v.ctx, id)
	if errors.Is(err, issuestore.ErrNotFound) {
		return issuestore.Issue{}, "", decisionRefusedf("mail %s not found", id)
	}
	if err != nil {
		return issuestore.Issue{}, "", fmt.Errorf("reading mail %s: %w", id, err)
	}
	if !hasLabel(m.Labels, "mail:true") {
		return issuestore.Issue{}, "", decisionRefusedf("record %s is not mail", id)
	}
	inbox := false
	for _, target := range escalationTargets() {
		if m.Assignee == target {
			inbox = true
		}
	}
	if !inbox {
		return issuestore.Issue{}, "", decisionRefusedf("mail %s is not in an escalation mailbox (%s)", id, strings.Join(escalationTargets(), ", "))
	}
	sender := ""
	for _, l := range m.Labels {
		if s, ok := strings.CutPrefix(l, "from:"); ok {
			sender = s
		}
	}
	if sender == "" {
		return issuestore.Issue{}, "", decisionRefusedf("mail %s names no sender", id)
	}
	return m, sender, nil
}

// gateRootsMatching keeps the live decision roots whose description satisfies match. A root whose
// description cannot be read matches nothing rather than failing the track.
func gateRootsMatching(roots []issuestore.Issue, match func(decision.RootDescription) bool) []issuestore.Issue {
	var kept []issuestore.Issue
	for _, r := range roots {
		if !isDecisionRoot(r) {
			continue
		}
		if d, err := decision.DecodeRoot(r); err == nil && match(d) {
			kept = append(kept, r)
		}
	}
	return kept
}

// decisionThreadComment is thread_id's comment id, or 0 when it is not the canonical spelling of a
// positive int64: "0" would key a label the fold reads as unlinked, and "0077" a twin of "77".
func decisionThreadComment(threadID string) int64 {
	n, err := strconv.ParseInt(threadID, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != threadID {
		return 0
	}
	return n
}

func decisionTrackWant(in decisionTrackInput) int64 {
	if in.PR != nil && in.PR.Comment != 0 {
		return in.PR.Comment
	}
	return decisionThreadComment(in.ThreadID)
}

// adoptableReviewRoot finds the record a review track would otherwise duplicate: same first line on the
// same pull request. A record linked to another thread is a different finding with the same first line.
func (v *decisionVerb) adoptableReviewRoot(in decisionTrackInput) (issuestore.Issue, bool, error) {
	roots, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee,
		Labels: []string{decision.LabelDecision, decision.LabelKindPrefix + string(decision.KindReview)}})
	if err != nil {
		return issuestore.Issue{}, false, fmt.Errorf("looking up review decisions: %w", err)
	}
	anchor := decision.Anchor(in.Question)
	var same []issuestore.Issue
	folded := map[string]decision.Decision{}
	for _, root := range roots {
		if !isDecisionRoot(root) {
			continue
		}
		if desc, err := decision.DecodeRoot(root); err != nil || desc.Source.Anchor != anchor {
			continue
		}
		evs, err := v.events(root.ID)
		if err != nil {
			return issuestore.Issue{}, false, err
		}
		d, err := decision.Fold(root, evs)
		if err != nil {
			return issuestore.Issue{}, false, err
		}
		if d.PR != nil && d.PR.Num == in.PR.Num {
			same, folded[root.ID] = append(same, root), d
		}
	}
	root, ok := oldestDecisionRoot(same)
	if !ok {
		return issuestore.Issue{}, false, nil
	}
	link, want := decisionLink(folded[root.ID]), decisionTrackWant(in)
	return root, link == 0 || want == 0 || link == want, nil
}

// confirmComment tells "not a review comment" (refused) from "GitHub could not be read"
// (unconfirmed): ghCommentPR returns one error shape for both, but gh prints the status on stderr.
func (v *decisionVerb) confirmComment(pr int, id int64) (bool, error) {
	repo := decisionRepo(v.root)
	notReview := decisionRefusedf("thread_id %d is not a review comment on %s pull request #%d", id, repo, pr)
	num, err := ghCommentPR(v.ctx, repo, fmt.Sprintf("https://github.com/%s/pull/%d#discussion_r%d", repo, pr, id))
	var exitErr *exec.ExitError
	switch {
	case err == nil && num == pr:
		return true, nil
	case err == nil:
		return false, notReview
	case errors.As(err, &exitErr) && strings.Contains(string(exitErr.Stderr), "HTTP 404"):
		return false, notReview
	}
	return false, nil
}

func oldestDecisionRoot(roots []issuestore.Issue) (issuestore.Issue, bool) {
	var listed []issuestore.Issue
	for _, r := range roots {
		if isDecisionRoot(r) {
			listed = append(listed, r)
		}
	}
	if len(listed) == 0 {
		return issuestore.Issue{}, false
	}
	sort.Slice(listed, func(i, j int) bool {
		if !listed[i].CreatedAt.Equal(listed[j].CreatedAt) {
			return listed[i].CreatedAt.Before(listed[j].CreatedAt)
		}
		return listed[i].ID < listed[j].ID
	})
	return listed[0], true
}

// trackExisting appends only what changed: a sweep repeats slices, and an unchanged repeat must not grow
// the thread.
func (v *decisionVerb) trackExisting(root issuestore.Issue, in decisionTrackInput) (decisionResult, error) {
	evs, err := v.events(root.ID)
	if err != nil {
		return decisionResult{}, err
	}
	d, err := decision.Fold(root, evs)
	if err != nil {
		return decisionResult{}, err
	}
	// No event changes the destination recorded on the root, so a different file could only be
	// dropped silently, and the answer committed into a file this track did not name.
	if f := in.Destination.File; f != "" && f != d.Destination.File {
		return decisionResult{}, decisionRefusedf("the recorded destination is %q; withdraw this decision and track it anew", d.Destination.File)
	}
	pr, unconfirmed := in.PR, false
	if d.Kind == decision.KindReview && pr != nil && d.PR != nil && pr.Num == d.PR.Num {
		// A re-track never clears a link, and a derived link is never frozen into a stored one.
		stored, want := decisionStoredLink(d), decisionTrackWant(in)
		pr = &decision.PR{Num: pr.Num, Comment: stored}
		if want != 0 && want != stored && want != decisionLink(d) {
			confirmed, err := v.confirmComment(pr.Num, want)
			if err != nil {
				return decisionResult{}, err
			}
			if confirmed {
				pr.Comment = want
			}
			unconfirmed = !confirmed
		}
	}
	if !sameDecisionIssue(d.Issue, in.Issue) || !sameDecisionPR(d.StoredPR, pr) || d.Branch != in.Branch {
		if _, err := v.appendEvent(root.ID, decision.LocatedEvent{
			Actor: v.caller.actor, Via: v.caller.via, Issue: in.Issue, PR: pr, Branch: in.Branch,
		}); err != nil {
			return decisionResult{}, err
		}
	}
	if d.Blocking != in.Blocking || lastObservedEvidence(d) != in.Evidence {
		if _, err := v.appendEvent(root.ID, decision.ObservedEvent{
			Actor: v.caller.actor, Via: v.caller.via, Blocking: in.Blocking, Evidence: in.Evidence,
		}); err != nil {
			return decisionResult{}, err
		}
	}
	if unconfirmed {
		return decisionResult{id: root.ID, reason: decisionExistingLine + "; " + decisionUnconfirmedLine,
			lines: []string{root.ID, decisionExistingLine, decisionUnconfirmedLine}}, nil
	}
	return decisionResult{id: root.ID, reason: decisionExistingLine, lines: []string{root.ID, decisionExistingLine}}, nil
}

func sameDecisionIssue(a, b *decision.Issue) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func sameDecisionPR(a, b *decision.PR) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func lastObservedEvidence(d decision.Decision) string {
	evidence := ""
	for _, e := range d.Thread {
		if p, ok := e.Payload.(decision.ObservedEvent); ok {
			evidence = p.Evidence
		}
	}
	return evidence
}

func newDecisionIDCmd(use, short string, run func(*cobra.Command, []string) error) *cobra.Command {
	c := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(1), RunE: run}
	c.Flags().Bool("json", false, "print {state, reason, id} and exit 0")
	return c
}

func newDecisionAnswerCmd() *cobra.Command {
	c := newDecisionIDCmd("answer <id> [--choice KEY] [--note TEXT]", "Record the operator's answer", runDecisionAnswer)
	c.Flags().String("choice", "", "the chosen option's key")
	c.Flags().String("note", "", "the operator's note")
	c.Flags().String("via", decisionViaCLI, "the operator surface used (operator context only)")
	return c
}

func runDecisionAnswer(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "answer")
		if err != nil {
			return decisionResult{}, err
		}
		choice, _ := cmd.Flags().GetString("choice")
		note, _ := cmd.Flags().GetString("note")
		if choice == "" && note == "" {
			return decisionResult{}, decisionRefused("af decision answer needs --choice or --note")
		}
		if note != "" {
			if err := decisionField("--note", validateDecisionText, note); err != nil {
				return decisionResult{}, err
			}
		}
		id := args[0]
		d, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		switch {
		case d.Withdrawal != nil:
			return decisionResult{}, decisionWithdrawnLine(d)
		case d.Answer != nil:
			return decisionResult{}, decisionAnsweredLine(d)
		}
		if choice != "" && !decisionHasOption(d.Options, choice) {
			keys := make([]string, 0, len(d.Options))
			for _, o := range d.Options {
				keys = append(keys, o.Key)
			}
			return decisionResult{}, decisionRefusedf("--choice %q is not one of this decision's options (%s)", choice, strings.Join(keys, ", "))
		}
		if n, notRendered := decisionGateRendered(d); notRendered == nil {
			verdict, err := decision.GateVerdict(choice)
			if err != nil {
				return decisionResult{}, decisionRefusedf("decision %s: %v", id, err)
			}
			if !decision.ReleasesGate(decision.RenderGateForm(n, decision.GateAnswer{Verdict: verdict, Note: note, Via: v.caller.via})) {
				return decisionResult{}, decisionRefused(decisionGateHoldsLine)
			}
		}

		answered := decision.AnsweredEvent{Actor: v.caller.actor, Via: v.caller.via, Choice: choice, Text: note}
		if v.caller.via == decisionViaChat {
			clients := v.caller.clients
			answered.AttachedClients = &clients
		}
		ev, err := v.appendEvent(id, answered)
		if err != nil {
			return decisionResult{}, err
		}
		// First answer wins without a lock (D-4): only the re-read can tell whether another door got there first.
		after, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		// A withdrawal written between the check and the write must not let this answer report success (DD:821-823).
		if after.Withdrawal != nil {
			return decisionResult{}, decisionWithdrawnLine(after)
		}
		if after.Answer == nil {
			return decisionResult{}, fmt.Errorf("decision %s: the answer %s was written but does not fold as an answer", id, ev.ID)
		}
		if after.Answer.EventID != ev.ID {
			return decisionResult{}, decisionSupersededError(fmt.Sprintf(
				"decision %s was answered first (%s, %s); your answer is kept as superseded", id, after.Answer.Via, decisionAt(after.Answer)))
		}
		return decisionResult{id: id, lines: []string{id, v.wake(id, "answered", after.Title)}}, nil
	})
}

func decisionHasOption(opts []decision.Option, key string) bool {
	for _, o := range opts {
		if o.Key == key {
			return true
		}
	}
	return false
}

func newDecisionRephraseCmd() *cobra.Command {
	c := newDecisionIDCmd("rephrase <id> --asked TEXT [--guidance TEXT]", "Ask for the decision to be put more plainly", runDecisionRephrase)
	c.Flags().String("asked", "", "what the operator asks")
	c.Flags().String("guidance", "", "how the operator wants it put")
	c.Flags().String("via", decisionViaCLI, "the operator surface used (operator context only)")
	return c
}

func runDecisionRephrase(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "rephrase")
		if err != nil {
			return decisionResult{}, err
		}
		asked, _ := cmd.Flags().GetString("asked")
		guidance, _ := cmd.Flags().GetString("guidance")
		if asked == "" {
			return decisionResult{}, decisionRefused("af decision rephrase needs --asked")
		}
		if err := decisionField("--asked", validateDecisionText, asked); err != nil {
			return decisionResult{}, err
		}
		if guidance != "" {
			if err := decisionField("--guidance", validateDecisionText, guidance); err != nil {
				return decisionResult{}, err
			}
		}
		id := args[0]
		d, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		switch {
		case d.Withdrawal != nil:
			return decisionResult{}, decisionWithdrawnLine(d)
		case d.Answer != nil:
			return decisionResult{}, decisionAnsweredLine(d)
		case d.Settlement != nil:
			return decisionResult{}, decisionRefusedf("decision %s is settled on the pull request; reopen it first", id)
		}
		if _, err := v.appendEvent(id, decision.RephraseRequestedEvent{
			Actor: v.caller.actor, Via: v.caller.via, Asked: asked, Guidance: guidance,
		}); err != nil {
			return decisionResult{}, err
		}
		return decisionResult{id: id, lines: []string{id, v.wake(id, "rephrase requested", d.Title)}}, nil
	})
}

func newDecisionRestateCmd() *cobra.Command {
	c := newDecisionIDCmd("restate <id>", "Record the restated question (JSON on stdin), or --unable --note TEXT", runDecisionRestate)
	c.Flags().Bool("unable", false, "the question could not be restated")
	c.Flags().String("note", "", "why it could not be restated (with --unable)")
	return c
}

func runDecisionRestate(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "restate")
		if err != nil {
			return decisionResult{}, err
		}
		unable, _ := cmd.Flags().GetBool("unable")
		note, _ := cmd.Flags().GetString("note")
		restated := decision.RestatedEvent{Actor: v.caller.actor, Via: v.caller.via}
		if unable {
			if note == "" {
				return decisionResult{}, decisionRefused("af decision restate --unable needs --note")
			}
			if err := decisionField("--note", validateDecisionText, note); err != nil {
				return decisionResult{}, err
			}
			restated.Unable, restated.Note = true, note
		} else {
			if note != "" {
				return decisionResult{}, decisionRefused("--note is only accepted with --unable")
			}
			var in decisionRestateInput
			if err := decodeJSONStdin(cmd, &in); err != nil {
				return decisionResult{}, decisionRefused(err.Error())
			}
			if err := decisionField("title", validateDecisionLine, in.Title); err != nil {
				return decisionResult{}, err
			}
			if err := decisionField("question", validateDecisionText, in.Question); err != nil {
				return decisionResult{}, err
			}
			if err := validateDecisionOptions("option", in.Options); err != nil {
				return decisionResult{}, err
			}
			restated.Title, restated.Question, restated.Options = in.Title, in.Question, in.Options
		}
		id := args[0]
		d, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		switch {
		case d.Withdrawal != nil:
			return decisionResult{}, decisionWithdrawnLine(d)
		case d.Status != decision.StatusOpen && d.Status != decision.StatusRephrasing:
			return decisionResult{}, decisionRefusedf("decision %s is not open; restate needs an open or rephrasing decision", id)
		}
		// Fold replaces the options on every restate, so a gate's restate must carry the fixed set or clear it.
		if d.Kind == decision.KindGate && !unable {
			if len(restated.Options) > 0 {
				return decisionResult{}, decisionRefused("a gate decision's options are fixed (approve, changes, reject); restate it without options")
			}
			restated.Options = decision.GateOptions()
		}
		if _, err := v.appendEvent(id, restated); err != nil {
			return decisionResult{}, err
		}
		return decisionResult{id: id, lines: []string{id}}, nil
	})
}

func newDecisionNoteCmd() *cobra.Command {
	c := newDecisionIDCmd("note <id> --text TEXT", "Add a line to a decision's history", runDecisionNote)
	c.Flags().String("text", "", "the line to record")
	return c
}

func runDecisionNote(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "note")
		if err != nil {
			return decisionResult{}, err
		}
		text, _ := cmd.Flags().GetString("text")
		if text == "" {
			return decisionResult{}, decisionRefused("af decision note needs --text")
		}
		if err := decisionField("--text", validateDecisionText, text); err != nil {
			return decisionResult{}, err
		}
		id := args[0]
		if _, err := v.load(id); err != nil {
			return decisionResult{}, err
		}
		if _, err := v.appendEvent(id, decision.NoteEvent{Actor: v.caller.actor, Via: v.caller.via, Text: text}); err != nil {
			return decisionResult{}, err
		}
		return decisionResult{id: id, lines: []string{id}}, nil
	})
}

func newDecisionWithdrawCmd() *cobra.Command {
	c := newDecisionIDCmd("withdraw <id> --reason TEXT", "Withdraw a decision that no longer needs the operator", runDecisionWithdraw)
	c.Flags().String("reason", "", "why it no longer needs the operator")
	return c
}

func runDecisionWithdraw(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "withdraw")
		if err != nil {
			return decisionResult{}, err
		}
		reason, err := decisionReasonFlag(cmd, "withdraw")
		if err != nil {
			return decisionResult{}, err
		}
		id := args[0]
		d, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		if d.Withdrawal != nil {
			return decisionResult{}, decisionWithdrawnLine(d)
		}
		undelivered := d.Answer != nil && (d.Delivery == nil || d.Delivery.State == decision.DeliveryFailed)
		if _, err := v.appendEvent(id, decision.WithdrawnEvent{
			Actor: v.caller.actor, Via: v.caller.via, Reason: reason, AnswerUndelivered: undelivered,
		}); err != nil {
			return decisionResult{}, err
		}
		// An answer written between the check and the write is not flagged on this event, so say so (DD:821-823).
		after, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		if !undelivered && after.Answer != nil && (after.Delivery == nil || after.Delivery.State == decision.DeliveryFailed) {
			return decisionResult{}, decisionSupersededError(fmt.Sprintf(
				"decision %s was answered (%s, %s) while it was being withdrawn; the answer was not delivered", id, after.Answer.Via, decisionAt(after.Answer)))
		}
		return decisionResult{id: id, lines: []string{id}}, nil
	})
}

func newDecisionReopenCmd() *cobra.Command {
	c := newDecisionIDCmd("reopen <id> --reason TEXT", "Void the recorded answer and open the decision again (operator only)", runDecisionReopen)
	c.Flags().String("reason", "", "why the answer is voided")
	return c
}

func runDecisionReopen(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "reopen")
		if err != nil {
			return decisionResult{}, err
		}
		reason, err := decisionReasonFlag(cmd, "reopen")
		if err != nil {
			return decisionResult{}, err
		}
		id := args[0]
		d, err := v.load(id)
		if err != nil {
			return decisionResult{}, err
		}
		switch {
		case d.Withdrawal != nil:
			return decisionResult{}, decisionWithdrawnLine(d)
		case d.Answer == nil && d.Settlement == nil:
			return decisionResult{}, decisionRefusedf("decision %s has no answer to reopen", id)
		}
		if _, err := v.appendEvent(id, decision.ReopenedEvent{Actor: v.caller.actor, Via: v.caller.via, Reason: reason}); err != nil {
			return decisionResult{}, err
		}
		return decisionResult{id: id, lines: []string{id}}, nil
	})
}

func decisionReasonFlag(cmd *cobra.Command, verb string) (string, error) {
	reason, _ := cmd.Flags().GetString("reason")
	if reason == "" {
		return "", decisionRefusedf("af decision %s needs --reason", verb)
	}
	return reason, decisionField("--reason", validateDecisionText, reason)
}
