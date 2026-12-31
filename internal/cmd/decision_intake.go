package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	decisionIntakeBudget       = 64 << 10
	decisionIntakeDetailBudget = 16 << 10
	decisionIntakeMailMax      = 50
	decisionIntakePRLimit      = 1000
	decisionIntakeCutError     = "cut by the 64 KB budget"
	decisionIntakeUsage        = "af decision intake needs --json, --outline <branch> <path> or --section <branch> <path> <n>"
	decisionIntakeUnlinkedMax  = 20
)

// A var, not a const: it is the only way a test can let a pull request go unreached before the
// deadline without waiting the full minute.
var decisionIntakeDiscussionDeadline = 60 * time.Second

// decisionIntakeJSON has exactly the six source keys; a refusal or an error prints the write
// verbs' envelope instead, which a consumer tells apart by its top-level state.
type decisionIntakeJSON struct {
	Mail     decisionIntakeMailJSON     `json:"mail"`
	Branches decisionIntakeBranchesJSON `json:"branches"`
	PRs      decisionIntakePRsJSON      `json:"prs"`
	Agents   decisionIntakeAgentsJSON   `json:"agents"`
	Stale    decisionIntakeStaleJSON    `json:"stale"`
	Cursor   decision.Cursor            `json:"cursor"`
}

type decisionIntakeMailJSON struct {
	State   string                       `json:"state"`
	Error   string                       `json:"error,omitempty"`
	Items   []decisionIntakeMailItemJSON `json:"items"`
	Replies []decisionIntakeReplyJSON    `json:"replies"`
}

type decisionIntakeMailItemJSON struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Subject string `json:"subject"`
}

type decisionIntakeReplyJSON struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Subject  string `json:"subject"`
	Decision string `json:"decision"`
}

type decisionIntakeBranchesJSON struct {
	State   string                     `json:"state"`
	Error   string                     `json:"error,omitempty"`
	Items   []decisionIntakeBranchJSON `json:"items"`
	Refused []string                   `json:"refused"`
}

type decisionIntakeBranchJSON struct {
	Name         string                   `json:"name"`
	Head         string                   `json:"head"`
	PRs          []int                    `json:"prs"`
	Paths        []decisionIntakePathJSON `json:"paths"`
	Truncated    bool                     `json:"truncated,omitempty"`
	OmittedPaths int                      `json:"omitted_paths,omitempty"`
	OmittedBytes int                      `json:"omitted_bytes,omitempty"`
	Orphan       bool                     `json:"orphan,omitempty"`
}

type decisionIntakePathJSON struct {
	Path       string `json:"path"`
	AddedBytes int    `json:"added_bytes"`
}

type decisionIntakePRsJSON struct {
	State     string                       `json:"state"`
	Error     string                       `json:"error,omitempty"`
	Truncated bool                         `json:"truncated"`
	Items     []decisionIntakePRJSON       `json:"items"`
	Replies   []decisionIntakePRReplyJSON  `json:"replies"`
	Unlinked  []decisionIntakeUnlinkedJSON `json:"unlinked"`
	Resolved  []decisionIntakeResolvedJSON `json:"resolved"`
}

type decisionIntakePRReplyJSON struct {
	Decision       string `json:"decision"`
	PR             int    `json:"pr"`
	Comment        int64  `json:"comment"`
	ID             int64  `json:"id"`
	URL            string `json:"url"`
	CreatedAt      string `json:"created_at"`
	ByFactoryLogin bool   `json:"by_factory_login"`
	Resolved       bool   `json:"resolved"`
	After          string `json:"after,omitempty"`
}

type decisionIntakeUnlinkedJSON struct {
	Decision string   `json:"decision"`
	PR       int      `json:"pr"`
	Comments []string `json:"comments"`
	More     int      `json:"more"`
	Reason   string   `json:"reason"`
}

type decisionIntakeResolvedJSON struct {
	Decision string `json:"decision"`
	PR       int    `json:"pr"`
	Comment  int64  `json:"comment"`
}

type decisionIntakePRJSON struct {
	Number    int    `json:"number"`
	Head      string `json:"head"`
	UpdatedAt string `json:"updated_at"`
	Updated   bool   `json:"updated"`
}

type decisionIntakeAgentsJSON struct {
	State     string                            `json:"state"`
	Error     string                            `json:"error,omitempty"`
	Decisions []decisionIntakeAgentDecisionJSON `json:"decisions"`
	ToDeliver []decisionIntakeToDeliverJSON     `json:"to_deliver"`
}

type decisionIntakeAgentDecisionJSON struct {
	ID         string                        `json:"id"`
	Agent      string                        `json:"agent"`
	RunCurrent bool                          `json:"run_current"`
	Holding    bool                          `json:"holding"`
	Running    bool                          `json:"running"`
	Step       string                        `json:"step"`
	BranchRuns []decisionIntakeBranchRunJSON `json:"branch_runs"`
}

type decisionIntakeBranchRunJSON struct {
	Agent    string `json:"agent"`
	Worktree string `json:"worktree"`
	Instance string `json:"instance"`
	Creator  bool   `json:"creator"`
	RunLive  bool   `json:"run_live"`
}

type decisionIntakeToDeliverJSON struct {
	ID       string `json:"id"`
	Rule     string `json:"rule"`
	Method   string `json:"method"`
	Target   string `json:"target"`
	File     string `json:"file"`
	Section  string `json:"section"`
	Delivery string `json:"delivery"`
}

type decisionIntakeStaleJSON struct {
	State string                        `json:"state"`
	Error string                        `json:"error,omitempty"`
	Items []decisionIntakeStaleItemJSON `json:"items"`
}

type decisionIntakeStaleItemJSON struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type decisionIntakeOutlineJSON struct {
	Branch   string                      `json:"branch"`
	Path     string                      `json:"path"`
	Head     string                      `json:"head"`
	Headings []decisionIntakeHeadingJSON `json:"headings"`
}

type decisionIntakeHeadingJSON struct {
	N          int    `json:"n"`
	Heading    string `json:"heading"`
	AddedBytes int    `json:"added_bytes"`
	Preview    string `json:"preview"`
}

type decisionIntakeSectionJSON struct {
	Branch     string `json:"branch"`
	Path       string `json:"path"`
	Head       string `json:"head"`
	N          int    `json:"n"`
	Offset     int    `json:"offset"`
	Text       string `json:"text"`
	NextOffset *int   `json:"next_offset,omitempty"`
}

// The cursor parts each source advances. A source in error returns the previous record's values,
// so a failed read never moves the cursor past what it did not see.
type decisionIntakeMailCursor struct {
	MailThrough     string
	MailAtCursor    []string
	ThreadsThrough  string
	ThreadsAtCursor []string
	Backlog         int
}

// Open keeps the forks' numbers ByHead drops, because the stale pass asks about any pull request;
// it is nil when no listing can be trusted. Only a Complete listing shows that a head has exactly
// one pull request.
type decisionIntakePRsCursor struct {
	PRsThrough string
	ByHead     map[string][]int
	Open       map[int]bool
	Complete   bool
	Located    []decision.LocatedProposal
}

type decisionIntakeBranchesCursor struct {
	Heads   map[string]string
	Backlog int
	Bytes   int
}

// decisionIntakeRound is what every source of one round reads, each read once: the previous sweep
// record, the open decision roots folded with their events, and list's clock, tenancy and session
// probe, so the round and the page derive the same states.
// prevErr is set when the newest sweep record does not decode: the cursor sources then read error
// over no previous values, and the next sweep supersedes the record.
type decisionIntakeRound struct {
	v       *decisionVerb
	read    *decisionListRead
	prev    *decision.SweepRecord
	prevErr string
	roots   []issuestore.Issue
	ledger  []decision.Decision
	repo    string
}

func newDecisionIntakeCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "intake --json | --outline <branch> <path> | --section <branch> <path> <n> [--offset <bytes>] [--head <sha>]",
		Short: "Read what changed since the last sweep (supervisor or operator)",
		Long: `Read one round of new mail, moved branches, pull requests and decision runs as one JSON document.
--outline and --section read the Markdown a branch added. With --json a refusal or an error is the
{state, reason, id} envelope and the exit is 0.`,
		RunE: runDecisionIntake,
	}
	c.Flags().Bool("json", false, "print the round as one JSON document; a refusal is the {state, reason, id} envelope, exit 0")
	c.Flags().Bool("outline", false, "list the headings under which <branch> added text to <path>")
	c.Flags().Bool("section", false, "print the text <branch> added to <path> under heading <n>")
	c.Flags().Int("offset", 0, "with --section, the byte offset to continue from")
	c.Flags().String("head", "", "with --section, the commit --outline echoed")
	return c
}

func init() {
	decisionCmd.AddCommand(newDecisionIntakeCmd())
}

// runDecisionIntake prints its own document on success; only a refusal or an error goes through
// the write verbs' envelope, so intake --json keeps "always exits 0".
func runDecisionIntake(cmd *cobra.Command, args []string) error {
	doc, err := decisionIntake(cmd, args)
	if err == nil {
		var data []byte
		if data, err = decisionIntakeEncode(doc); err == nil {
			_, err = cmd.OutOrStdout().Write(data)
			return err
		}
	}
	return runDecisionVerb(cmd, "", func() (decisionResult, error) { return decisionResult{}, err })
}

func decisionIntake(cmd *cobra.Command, args []string) (any, error) {
	asJSON, _ := cmd.Flags().GetBool("json")
	outline, _ := cmd.Flags().GetBool("outline")
	section, _ := cmd.Flags().GetBool("section")
	offset, _ := cmd.Flags().GetInt("offset")
	head, _ := cmd.Flags().GetString("head")
	detailFlags := cmd.Flags().Changed("offset") || cmd.Flags().Changed("head")

	var n int
	switch {
	case outline && !section && !detailFlags && len(args) == 2:
	case section && !outline && len(args) == 3:
		var err error
		if n, err = strconv.Atoi(args[2]); err != nil || n < 0 {
			return nil, decisionRefused(decisionIntakeUsage)
		}
	case asJSON && !outline && !section && !detailFlags && len(args) == 0:
	default:
		return nil, decisionRefused(decisionIntakeUsage)
	}

	v, err := openDecisionVerb(cmd, "intake")
	if err != nil {
		return nil, err
	}
	switch {
	case outline:
		return decisionIntakeOutline(v, args[0], args[1])
	case section:
		return decisionIntakeSection(v, args[0], args[1], n, offset, head)
	}
	r, err := newDecisionIntakeRound(v)
	if err != nil {
		return nil, err
	}
	return buildDecisionIntake(r)
}

// newDecisionIntakeRound reads the store as list does: open records only, through the narrow
// handle, three Lists in all.
func newDecisionIntakeRound(v *decisionVerb) (*decisionIntakeRound, error) {
	read := &decisionListRead{
		ctx:     v.ctx,
		store:   v.dstore,
		root:    v.root,
		now:     decisionListNow(),
		tmux:    newCmdTmux(),
		running: map[string]bool{},
	}
	read.tenancy = newDecisionTenancy(v.dstore, v.root)
	r := &decisionIntakeRound{v: v, read: read, repo: decisionRepo(v.root)}

	var err error
	if r.roots, r.ledger, err = readDecisionLedger(v.ctx, v.dstore); err != nil {
		return nil, err
	}
	sweeps, err := v.dstore.List(v.ctx, issuestore.Filter{Assignee: decision.Assignee, Labels: []string{decision.LabelSweep}})
	if err != nil {
		return nil, fmt.Errorf("listing decision sweep records: %w", err)
	}

	if newest, ok := decisionNewestSweep(sweeps); ok {
		if rec, err := decision.DecodeSweep(newest.Description); err != nil {
			r.prevErr = fmt.Sprintf("sweep record %s does not decode: %v", newest.ID, err)
		} else {
			r.prev = &rec
		}
	}
	return r, nil
}

// buildDecisionIntake assembles the document under the 64 KB budget. The fixed sources are placed
// first and branches last, so branches yield first, then mail from its tail; only those two keep a
// backlog that later rounds work off. A source without a backlog that still does not fit is cut to
// an error rather than reading ok over items nobody saw. The cursor is never cut.
func buildDecisionIntake(r *decisionIntakeRound) (decisionIntakeJSON, error) {
	branches := r.readBranches()
	prs, prsCur := r.readPRs()
	if r.prevErr != "" {
		prs.State, prs.Error, prs.Items = decision.SourceStateError, decisionIntakeJoinError(prs.Error, r.prevErr), []decisionIntakePRJSON{}
		prsCur = decisionIntakePRsCursor{}
	}
	disc := r.readDiscussions(prsCur.Open)
	prs.Replies, prs.Unlinked, prs.Resolved = disc.replies, disc.unlinked, disc.resolved
	if r.prevErr != "" {
		prs.Replies, prs.Unlinked, prs.Resolved = []decisionIntakePRReplyJSON{}, []decisionIntakeUnlinkedJSON{}, []decisionIntakeResolvedJSON{}
	}
	// A discussion error keeps the listing complete, so located proposals and the branch mapping still run.
	if disc.err != "" {
		prs.State, prs.Error = decision.SourceStateError, decisionIntakeJoinError(prs.Error, disc.err)
		prsCur.PRsThrough = r.prevPRsThrough()
	}
	prsCur.Located = r.locatedProposals(prsCur)
	doc := decisionIntakeJSON{
		Agents:   r.readAgents(),
		Stale:    r.readStale(branches, prsCur.Open, disc.deferred),
		PRs:      prs,
		Branches: branches.shell(),
	}
	if r.prevErr != "" {
		doc.Branches = decisionIntakeBranchesJSON{State: decision.SourceStateError, Error: r.prevErr,
			Items: []decisionIntakeBranchJSON{}, Refused: []string{}}
	}
	mail := r.readMail()
	var mailCur decisionIntakeMailCursor
	var brCur decisionIntakeBranchesCursor
	if r.prevErr == "" {
		brCur = branches.unlisted()
	}
	fits := func(d decisionIntakeJSON, b decisionIntakeBranchesCursor) bool {
		d.Cursor = decisionIntakeCursor(d, mailCur, prsCur, b)
		data, err := decisionIntakeEncode(d)
		return err == nil && len(data) <= decisionIntakeBudget
	}

	// Mail is refitted after every cut that frees room, or a large fixed source would leave it listing
	// nothing round after round.
	fitMail := func() {
		drop := 0
		doc.Mail, mailCur, _ = mail.project(drop)
		for more := true; more && !fits(doc, brCur); {
			drop++
			doc.Mail, mailCur, more = mail.project(drop)
		}
	}
	fitMail()
	if !fits(doc, brCur) {
		doc.PRs = decisionIntakeCutPRs(doc.PRs)
		prsCur.PRsThrough = r.prevPRsThrough()
		fitMail()
	}
	if !fits(doc, brCur) {
		doc.Stale = decisionIntakeStaleJSON{State: decision.SourceStateError, Error: decisionIntakeCutError, Items: []decisionIntakeStaleItemJSON{}}
		fitMail()
	}
	if !fits(doc, brCur) {
		doc.Agents = decisionIntakeAgentsJSON{State: decision.SourceStateError, Error: decisionIntakeCutError,
			Decisions: []decisionIntakeAgentDecisionJSON{}, ToDeliver: []decisionIntakeToDeliverJSON{}}
		fitMail()
	}

	if r.prevErr == "" {
		doc.Branches, brCur = branches.list(prsCur.ByHead, func(b decisionIntakeBranchesJSON, c decisionIntakeBranchesCursor) bool {
			d := doc
			d.Branches = b
			return fits(d, c)
		})
	}
	doc.Cursor = decisionIntakeCursor(doc, mailCur, prsCur, brCur)
	if data, err := decisionIntakeEncode(doc); err != nil || len(data) > decisionIntakeBudget {
		return decisionIntakeJSON{}, errors.New("the intake document does not fit the 64 KB budget")
	}
	return doc, nil
}

// decisionIntakeCutPRs keeps truncated, so a listing cut at its limit still says so next to the cut.
func decisionIntakeCutPRs(p decisionIntakePRsJSON) decisionIntakePRsJSON {
	p.Error = decisionIntakeJoinError(p.Error, decisionIntakeCutError)
	p.State = decision.SourceStateError
	p.Items = []decisionIntakePRJSON{}
	p.Replies, p.Unlinked, p.Resolved = []decisionIntakePRReplyJSON{}, []decisionIntakeUnlinkedJSON{}, []decisionIntakeResolvedJSON{}
	return p
}

func decisionIntakeJoinError(have, add string) string {
	if have == "" {
		return add
	}
	return have + "; " + add
}

func (r *decisionIntakeRound) prevPRsThrough() string {
	if r.prev == nil {
		return ""
	}
	return r.prev.PRsThrough
}

// decisionIntakeCursor makes nil slices and maps empty so the wire never carries null where sweep
// expects a list or an object.
func decisionIntakeCursor(doc decisionIntakeJSON, m decisionIntakeMailCursor, p decisionIntakePRsCursor, b decisionIntakeBranchesCursor) decision.Cursor {
	c := decision.Cursor{
		MailThrough:     m.MailThrough,
		MailAtCursor:    m.MailAtCursor,
		ThreadsThrough:  m.ThreadsThrough,
		ThreadsAtCursor: m.ThreadsAtCursor,
		Heads:           b.Heads,
		PRsThrough:      p.PRsThrough,
		Sources: map[string]string{
			decision.SourceMail:     doc.Mail.State,
			decision.SourceBranches: doc.Branches.State,
			decision.SourcePRs:      doc.PRs.State,
			decision.SourceAgents:   doc.Agents.State,
		},
		Backlog: decision.Backlog{Mail: m.Backlog, Branches: b.Backlog, Bytes: b.Bytes},
		Located: p.Located,
	}
	if c.MailAtCursor == nil {
		c.MailAtCursor = []string{}
	}
	if c.ThreadsAtCursor == nil {
		c.ThreadsAtCursor = []string{}
	}
	if c.Heads == nil {
		c.Heads = map[string]string{}
	}
	if c.Located == nil {
		c.Located = []decision.LocatedProposal{}
	}
	c.Digest = c.ComputeDigest()
	return c
}

// decisionIntakeEncode is the one encoding intake measures and writes, so the budget is checked
// against the bytes that are printed, trailing newline included.
func decisionIntakeEncode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
