package cmd

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/mail"
	"github.com/stempeck/agentfactory/internal/session"
)

const (
	decisionDeliverMethodLine = "af decision deliver needs exactly one of --mail, --commit <sha>, --review <url> or --failed --note <text>"
	decisionDeliverNoNoteLine = "af decision deliver --failed needs --note <text>"
	decisionDeliverNoteLine   = "--note is taken only with --failed"
)

type decisionDeliverMethod int

const (
	decisionDeliverMail decisionDeliverMethod = iota + 1
	decisionDeliverCommit
	decisionDeliverReview
	decisionDeliverFailed
)

type decisionDeliverArgs struct {
	method decisionDeliverMethod
	sha    string
	url    string
	note   string
}

func newDecisionDeliverCmd() *cobra.Command {
	c := newDecisionIDCmd("deliver <id> --mail | --commit <sha> | --review <url> | --failed --note <text>",
		"Deliver an answered decision, or record that it cannot be delivered (supervisor or operator)", runDecisionDeliver)
	c.Flags().Bool("mail", false, "mail the answer to the run that asked, or to the live run on its branch")
	c.Flags().String("commit", "", "record the commit that wrote the answer into the decision's document")
	c.Flags().String("review", "", "record the pull request comment that carries the answer")
	c.Flags().Bool("failed", false, "record that the answer cannot be delivered (needs --note)")
	c.Flags().String("note", "", "with --failed, why the answer cannot be delivered")
	return c
}

func init() {
	decisionCmd.AddCommand(newDecisionDeliverCmd())
}

func runDecisionDeliver(cmd *cobra.Command, args []string) error {
	return runDecisionVerb(cmd, decisionArgID(args), func() (decisionResult, error) {
		v, err := openDecisionVerb(cmd, "deliver")
		if err != nil {
			return decisionResult{}, err
		}
		a, err := decisionDeliverFlags(cmd)
		if err != nil {
			return decisionResult{}, err
		}
		id := args[0]
		switch a.method {
		case decisionDeliverMail:
			return v.deliverMail(id)
		case decisionDeliverCommit:
			return v.deliverCommit(id, a.sha)
		case decisionDeliverReview:
			return v.deliverReview(id, a.url)
		default:
			return v.deliverFailed(id, a.note)
		}
	})
}

// decisionDeliverFlags settles the flag shape before any method runs, so a malformed call reads
// nothing and writes nothing.
func decisionDeliverFlags(cmd *cobra.Command) (decisionDeliverArgs, error) {
	var a decisionDeliverArgs
	count := 0
	if mail, _ := cmd.Flags().GetBool("mail"); mail {
		a.method, count = decisionDeliverMail, count+1
	}
	if cmd.Flags().Changed("commit") {
		a.sha, _ = cmd.Flags().GetString("commit")
		a.method, count = decisionDeliverCommit, count+1
	}
	if cmd.Flags().Changed("review") {
		a.url, _ = cmd.Flags().GetString("review")
		a.method, count = decisionDeliverReview, count+1
	}
	failed, _ := cmd.Flags().GetBool("failed")
	if failed {
		a.method, count = decisionDeliverFailed, count+1
	}
	if count != 1 {
		return decisionDeliverArgs{}, decisionRefused(decisionDeliverMethodLine)
	}
	hasNote := cmd.Flags().Changed("note")
	switch {
	case failed && !hasNote:
		return decisionDeliverArgs{}, decisionRefused(decisionDeliverNoNoteLine)
	case !failed && hasNote:
		return decisionDeliverArgs{}, decisionRefused(decisionDeliverNoteLine)
	case failed:
		a.note, _ = cmd.Flags().GetString("note")
		if err := decisionField("--note", validateDecisionText, a.note); err != nil {
			return decisionDeliverArgs{}, err
		}
	}
	return a, nil
}

var decisionCommitPattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

var decisionFullCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

const decisionCommitGateLine = "gate forms are written by af decision form"

func (v *decisionVerb) deliverable(id string) (decision.Decision, error) {
	d, err := v.load(id)
	if err != nil {
		return decision.Decision{}, err
	}
	switch {
	case d.Withdrawal != nil:
		return decision.Decision{}, decisionWithdrawnLine(d)
	case d.Answer == nil:
		return decision.Decision{}, decisionRefusedf("decision %s has no answer to deliver", id)
	}
	return d, nil
}

type decisionDeliverRoute struct {
	runCurrent bool
	holding    bool
	tenants    []decisionTenant
	tenancyErr error
	dest       decision.Destination
}

func (v *decisionVerb) route(d decision.Decision) (decisionDeliverRoute, error) {
	var r decisionDeliverRoute
	var err error
	if r.runCurrent, err = decisionRunCurrent(v.ctx, v.dstore, v.root, d.RaisedBy, d.Run); err != nil {
		return r, fmt.Errorf("decision %s: %w", d.ID, err)
	}
	if r.runCurrent {
		if r.holding, err = decisionRecordOpen(v.ctx, v.dstore, d.Run.Step); err != nil {
			return r, fmt.Errorf("decision %s: reading step %s: %w", d.ID, d.Run.Step, err)
		}
	}
	r.tenants, err = decisionBranchTenants(v.ctx, v.dstore, v.root, d.Branch)
	if err != nil && !errors.Is(err, errDecisionTenancyUnknown) {
		return r, fmt.Errorf("decision %s: %w", d.ID, err)
	}
	r.tenancyErr = err
	r.dest = decisionDestination(d, r.runCurrent, r.holding, r.tenants, err == nil)
	return r, nil
}

func decisionTenancyRefusal(branch string, err error) error {
	return decisionRefusedf("cannot tell which runs are live on branch %s: %v", branch, err)
}

func (v *decisionVerb) deliverMail(id string) (decisionResult, error) {
	d, err := v.deliverable(id)
	if err != nil {
		return decisionResult{}, err
	}
	r, err := v.route(d)
	if err != nil {
		return decisionResult{}, err
	}
	var recipient decision.Run
	rule := decisionRuleLabel(r.dest, r.runCurrent)
	switch {
	case rule == "1":
		return decisionResult{}, decisionRefusedf("decision %s is delivered through its gate form %s; mail never releases a gate", id, d.Destination.File)
	case rule == "5" && r.tenancyErr != nil:
		return decisionResult{}, decisionTenancyRefusal(d.Branch, r.tenancyErr)
	case rule == "2":
		recipient = decision.Run{Instance: d.Run.Instance, Worktree: d.Run.Worktree}
	case rule == decisionRule2b:
		tn := decisionCoTenant(d, r)
		recipient = decision.Run{Instance: tn.Instance, Worktree: tn.Worktree}
	default:
		return decisionResult{}, decisionRefusedf("the run that raised decision %s has ended; a mail would reach a different run", id)
	}
	if err := v.refuseRepeatMail(d, r.dest.Target, recipient); err != nil {
		return decisionResult{}, err
	}

	subject := decisionAnswerSubject(d)
	delivery, err := v.sendAnswerMail(r.dest.Target, subject, decisionAnswerBody(d))
	if err != nil {
		return decisionResult{}, err
	}
	ev := decision.DeliveryEvent{
		Actor: v.caller.actor, Via: v.caller.via,
		Method: decision.MethodMail, Target: r.dest.Target, State: decision.DeliveryDelivered,
		Ref: delivery.ID, Notified: delivery.Notified, Run: &recipient,
	}
	if rule == decisionRule2b {
		ev.Rule = decisionRule2b
	}
	if _, err := v.appendEvent(id, ev); err != nil {
		// The mail cannot be taken back, so name it: the supervisor must not mail the answer twice blindly.
		return decisionResult{}, fmt.Errorf("%w; the answer mail %s was filed for %s but is not recorded on decision %s", err, delivery.ID, r.dest.Target, id)
	}
	return decisionResult{id: id, lines: []string{id, strings.TrimSuffix(deliveryLine(r.dest.Target, subject, delivery), "\n")}}, nil
}

// decisionCoTenant picks the tenant record of the agent decisionDestination named under rule 2b.
// The agent can be live in two worktrees on one branch; the creator's worktree wins, as it does in
// decisionBranchRecipient, and the worktree id breaks any remaining tie.
func decisionCoTenant(d decision.Decision, r decisionDeliverRoute) decisionTenant {
	var live []decisionTenant
	for _, tn := range r.tenants {
		raisersOwnRun := r.runCurrent && tn.Agent == d.RaisedBy && tn.Worktree == d.Run.Worktree
		if tn.RunLive && !raisersOwnRun && tn.Agent == r.dest.Target {
			live = append(live, tn)
		}
	}
	sort.SliceStable(live, func(i, j int) bool {
		if live[i].Creator != live[j].Creator {
			return live[i].Creator
		}
		return live[i].Worktree < live[j].Worktree
	})
	return live[0]
}

// refuseRepeatMail stops a second mail to a run that already holds the answer and can still read it.
func (v *decisionVerb) refuseRepeatMail(d decision.Decision, target string, recipient decision.Run) error {
	if d.Delivery == nil || d.Delivery.Method != decision.MethodMail || d.Delivery.Target != target {
		return nil
	}
	agent, prev := decisionRecipientRun(d)
	if prev.Instance != recipient.Instance || prev.Worktree != recipient.Worktree {
		return nil
	}
	current, err := decisionRunCurrent(v.ctx, v.dstore, v.root, agent, prev)
	if err != nil || !current {
		return err
	}
	derived, err := decisionDeliveryState(v.ctx, v.dstore, v.root, d)
	if err != nil {
		return fmt.Errorf("decision %s: %w", d.ID, err)
	}
	if derived.State == decision.DeliveryFailed {
		return nil
	}
	return decisionRefusedf("decision %s was already mailed to %s (%s), whose run has not ended", d.ID, target, d.Delivery.Ref)
}

func decisionAnswerSubject(d decision.Decision) string {
	var parts []string
	if d.Issue != nil && d.Issue.Num != 0 {
		parts = append(parts, "#"+strconv.Itoa(d.Issue.Num))
	}
	if d.Branch != "" {
		parts = append(parts, d.Branch)
	}
	subject := decisionWakeSubject(d.ID, "answered", d.Title)
	if len(parts) > 0 {
		subject += " (" + strings.Join(parts, ", ") + ")"
	}
	return subject
}

func decisionAnswerBody(d decision.Decision) string {
	var parts []string
	if d.Answer.Choice != "" {
		line := "Answer: " + d.Answer.Choice
		if label := decisionOptionLabel(d.Options, d.Answer.Choice); label != "" {
			line += " — " + label
		}
		parts = append(parts, line)
	}
	if d.Answer.Text != "" {
		parts = append(parts, d.Answer.Text)
	}
	return strings.Join(parts, "\n\n")
}

func decisionOptionLabel(opts []decision.Option, key string) string {
	for _, o := range opts {
		if o.Key == key {
			return o.Label
		}
	}
	return ""
}

// sendAnswerMail files from the supervisor so the recipient's af mail reply reaches the supervisor.
// It goes through the guarded generic store because a mail carries no decision label.
func (v *decisionVerb) sendAnswerMail(to, subject, body string) (mail.Delivery, error) {
	router, err := mail.NewRouter(v.root, v.store)
	if err != nil {
		return mail.Delivery{}, err
	}
	d, err := router.SendReporting(v.ctx, mail.NewMessage(escalationTarget, to, subject, body))
	if err != nil {
		return mail.Delivery{}, fmt.Errorf("mailing the answer to %s: %w", to, err)
	}
	return d, nil
}

// deliverCommit runs every check that needs no git before the first git call, so a malformed or
// misdirected request never reaches a git argument list.
func (v *decisionVerb) deliverCommit(id, sha string) (decisionResult, error) {
	d, err := v.deliverable(id)
	if err != nil {
		return decisionResult{}, err
	}
	_, notRendered := decisionGateRendered(d)
	rendered := notRendered == nil
	var form string
	if rendered {
		holding, err := decisionHolding(v.ctx, v.dstore, v.root, d.RaisedBy, d.Run)
		if err != nil {
			return decisionResult{}, fmt.Errorf("decision %s: %w", id, err)
		}
		if !holding {
			return decisionResult{}, decisionRefusedf("decision %s's raiser %s is not parked at its gate; its form is not written under a working run", id, d.RaisedBy)
		}
		if form, err = decisionGateRendering(d); err != nil {
			return decisionResult{}, err
		}
	}
	switch {
	case d.Kind == decision.KindGate && !rendered:
		return decisionResult{}, decisionRefused(decisionCommitGateLine)
	case !decisionCommitPattern.MatchString(sha):
		return decisionResult{}, decisionRefusedf("%q is not a commit id", sha)
	case d.Destination.File == "":
		return decisionResult{}, decisionRefusedf("decision %s records no destination file", id)
	case d.Branch == "":
		return decisionResult{}, decisionRefusedf("decision %s records no branch", id)
	case !isValidBranchName(d.Branch):
		// A tracked branch is free text; "a:b" or "+a:b" would make the fetch below write a local ref.
		return decisionResult{}, decisionRefusedf("decision %s records branch %q, which is not a branch name git can fetch", id, d.Branch)
	}
	switch def := detectDefaultBranch(v.root); def {
	case "":
		return decisionResult{}, decisionRefused("cannot resolve origin's default branch")
	case d.Branch:
		return decisionResult{}, decisionRefusedf("decision %s is on the default branch %s; deliver --commit writes only to a decision's own branch", id, def)
	}
	tenants, err := decisionBranchTenants(v.ctx, v.dstore, v.root, d.Branch)
	if errors.Is(err, errDecisionTenancyUnknown) {
		return decisionResult{}, decisionTenancyRefusal(d.Branch, err)
	}
	if err != nil {
		return decisionResult{}, fmt.Errorf("decision %s: %w", id, err)
	}
	var live []decisionTenant
	for _, tn := range tenants {
		// The gate's raiser is parked waiting for exactly this commit, so its own run does not count.
		raisersGateRun := rendered && tn.Agent == d.RaisedBy && tn.Instance == d.Run.Instance
		if tn.RunLive && !raisersGateRun {
			live = append(live, tn)
		}
	}
	if len(live) > 0 {
		return decisionResult{}, decisionRefusedf("%s is working on branch %s; a commit there would break its next push", decisionBranchRecipient(live), d.Branch)
	}

	full, err := v.commitChecks(d, sha, form)
	if err != nil {
		return decisionResult{}, err
	}
	method := decision.MethodDoc
	if rendered {
		method = decision.MethodGate
	}
	if _, err := v.appendEvent(id, decision.DeliveryEvent{
		Actor: v.caller.actor, Via: v.caller.via,
		Method: method, State: decision.DeliveryWritten, Ref: full,
	}); err != nil {
		return decisionResult{}, err
	}
	res := decisionResult{id: id, lines: []string{id}}
	if rendered {
		if line, mailed := v.mailWrittenForm(d, full); mailed {
			res.lines, res.reason = append(res.lines, line), line
		}
	}
	return res, nil
}

// mailWrittenForm tells a live raiser its form is on the branch: af up does nothing for a running agent,
// so without this a parked agent never re-reads it. The mail is a notice, not a ledger fact, and a failed
// send is reported without failing the recorded delivery.
func (v *decisionVerb) mailWrittenForm(d decision.Decision, full string) (string, bool) {
	subject := decisionWakeSubject(d.ID, "written", d.Title)
	tx := newCmdTmux()
	name := session.SessionName(d.RaisedBy)
	live, err := tx.HasSession(name)
	if err != nil {
		// Unknown liveness is reported, not read as stopped: a parked live agent that misses this notice never resumes.
		reason := mail.Delivery{Reason: "cannot tell whether its session is live: " + err.Error()}
		return strings.TrimSuffix(deliveryLine(d.RaisedBy, subject, reason), "\n"), true
	}
	if !live || sessionForeignRoot(tx, name, v.root) {
		return "", false
	}
	body := fmt.Sprintf("The feedback form %s is committed on %s at %s, so pull and re-run the consensus check.", d.Destination.File, d.Branch, full)
	delivery, err := v.sendWrittenMail(d.RaisedBy, subject, body)
	if err != nil {
		delivery = mail.Delivery{Reason: err.Error()}
	}
	return strings.TrimSuffix(deliveryLine(d.RaisedBy, subject, delivery), "\n"), true
}

func (v *decisionVerb) sendWrittenMail(to, subject, body string) (mail.Delivery, error) {
	router, err := mail.NewRouter(v.root, v.store)
	if err != nil {
		return mail.Delivery{}, err
	}
	return router.SendReporting(v.ctx, mail.NewMessage(escalationTarget, to, subject, body))
}

// commitChecks proves, from the factory root, that the commit is on origin's copy of the branch and
// writes the counted answer into the destination file and nothing else. A gate form must hold exactly
// form, the rendering af decision form prints, over a parent that already held the form the agent
// pushed. It returns the full sha.
func (v *decisionVerb) commitChecks(d decision.Decision, sha, form string) (string, error) {
	git := func(args ...string) (string, int, error) {
		out, exit, err := decisionGit(v.ctx, v.root, args...)
		if exit == -1 {
			return "", exit, err
		}
		return out, exit, nil
	}
	out, exit, err := git("rev-parse", "--verify", "--end-of-options", sha+"^{commit}")
	if err != nil {
		return "", err
	}
	full := strings.TrimSpace(out)
	if exit != 0 || !decisionFullCommitPattern.MatchString(full) {
		return "", decisionRefusedf("commit %s is not in this repository", sha)
	}

	if _, exit, err = git("fetch", "--quiet", "--end-of-options", "origin", d.Branch); err != nil || exit != 0 {
		return "", decisionGitFailed(err, exit, "fetching origin "+d.Branch)
	}
	switch _, exit, err = git("merge-base", "--is-ancestor", "--end-of-options", full, "FETCH_HEAD"); {
	case err != nil:
		return "", err
	case exit == 1:
		return "", decisionRefusedf("commit %s is not on origin/%s", full, d.Branch)
	case exit != 0:
		return "", decisionGitFailed(nil, exit, "reading whether "+full+" is on origin/"+d.Branch)
	}

	if out, exit, err = git("rev-list", "--parents", "-n1", full); err != nil || exit != 0 {
		return "", decisionGitFailed(err, exit, "reading the parents of "+full)
	}
	switch parents := len(strings.Fields(out)) - 1; {
	case parents > 1:
		return "", decisionRefusedf("commit %s has more than one parent; deliver --commit takes a single-parent commit", full)
	case parents < 1:
		return "", decisionRefusedf("commit %s has no parent; deliver --commit takes a single-parent commit", full)
	}

	if out, exit, err = git("diff-tree", "--no-color", "--no-ext-diff", "--no-textconv", "--no-commit-id", "-r", "--name-only", "-z", full); err != nil || exit != 0 {
		return "", decisionGitFailed(err, exit, "reading the paths "+full+" changes")
	}
	if paths := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00"); len(paths) != 1 || paths[0] != d.Destination.File {
		return "", decisionRefusedf("commit %s must change exactly %s", full, d.Destination.File)
	}

	if out, exit, err = git("log", "-1", "--no-show-signature", "--format=%ct", full); err != nil || exit != 0 {
		return "", decisionGitFailed(err, exit, "reading the committer time of "+full)
	}
	committed, perr := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if perr != nil {
		return "", fmt.Errorf("reading the committer time of %s: %w", full, perr)
	}
	// git's committer time has whole-second resolution, so a commit made in the answer's own second counts.
	if committed < d.Answer.At.Unix() {
		return "", decisionRefusedf("commit %s is older than the answer to decision %s", full, d.ID)
	}

	if form != "" {
		if _, exit, err = git("cat-file", "-e", full+"^:"+d.Destination.File); err != nil {
			return "", err
		}
		if exit != 0 {
			return "", decisionRefusedf("commit %s's parent holds no %s; the form must be the one the agent pushed", full, d.Destination.File)
		}
		if out, exit, err = git("show", full+":"+d.Destination.File); err != nil {
			return "", err
		}
		switch {
		case exit != 0:
			return "", decisionRefusedf("commit %s holds no %s", full, d.Destination.File)
		case out != form:
			return "", decisionRefusedf("commit %s does not hold af decision form %s's rendering at %s", full, d.ID, d.Destination.File)
		}
		return full, nil
	}

	if out, exit, err = git("diff-tree", "-p", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", "--no-commit-id", full); err != nil || exit != 0 {
		return "", decisionGitFailed(err, exit, "reading the text "+full+" adds")
	}
	added := decisionAddedText(out)
	label := decisionOptionLabel(d.Options, d.Answer.Choice)
	if !(label != "" && strings.Contains(added, label)) && !(d.Answer.Text != "" && strings.Contains(added, d.Answer.Text)) {
		return "", decisionRefusedf("commit %s adds neither the chosen option's label nor the note of decision %s", full, d.ID)
	}
	return full, nil
}

func decisionGitFailed(err error, exit int, what string) error {
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return fmt.Errorf("%s: git exited %d", what, exit)
}

// decisionAddedText is a -U0 patch's added lines without their "+", joined by newlines. Lines
// before the first hunk are headers, and a header's "+++" must not read as added text.
func decisionAddedText(patch string) string {
	var added []string
	inHunk := false
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "@@"):
			inHunk = true
		case strings.HasPrefix(line, "diff "):
			inHunk = false
		case inHunk && strings.HasPrefix(line, "+"):
			added = append(added, line[1:])
		}
	}
	return strings.Join(added, "\n")
}

func (v *decisionVerb) deliverReview(id, url string) (decisionResult, error) {
	d, err := v.deliverable(id)
	if err != nil {
		return decisionResult{}, err
	}
	if d.PR == nil {
		return decisionResult{}, decisionRefusedf("decision %s has no pull request", id)
	}
	repo := decisionRepo(v.root)
	if repo == "" {
		return decisionResult{}, errors.New("origin is not a GitHub repository, so --review cannot confirm the comment")
	}
	notAccepted := decisionRefusedf("--review takes a comment on %s pull request #%d", repo, d.PR.Num)
	fragment, ok := strings.CutPrefix(url, "https://github.com/"+repo+"/pull/"+strconv.Itoa(d.PR.Num)+"#")
	if !ok || !decisionCommentFragment(fragment) {
		return decisionResult{}, notAccepted
	}
	// The seam's failure means the comment is unconfirmed, which the caller can fix by naming another.
	if num, err := ghCommentPR(v.ctx, repo, url); err != nil || num != d.PR.Num {
		return decisionResult{}, notAccepted
	}
	if _, err := v.appendEvent(id, decision.DeliveryEvent{
		Actor: v.caller.actor, Via: v.caller.via,
		Method: decision.MethodReview, Target: strconv.Itoa(d.PR.Num), State: decision.DeliveryPosted, Ref: url,
	}); err != nil {
		return decisionResult{}, err
	}
	return decisionResult{id: id, lines: []string{id}}, nil
}

func decisionCommentFragment(fragment string) bool {
	for _, prefix := range []string{"issuecomment-", "discussion_r"} {
		if digits, ok := strings.CutPrefix(fragment, prefix); ok {
			return digits != "" && strings.Trim(digits, "0123456789") == ""
		}
	}
	return false
}

func (v *decisionVerb) deliverFailed(id, note string) (decisionResult, error) {
	d, err := v.deliverable(id)
	if err != nil {
		return decisionResult{}, err
	}
	r, err := v.route(d)
	if err != nil {
		return decisionResult{}, err
	}
	if _, err := v.appendEvent(id, decision.DeliveryEvent{
		Actor: v.caller.actor, Via: v.caller.via,
		Method: r.dest.Method, Target: r.dest.Target, State: decision.DeliveryFailed, Note: note,
	}); err != nil {
		return decisionResult{}, err
	}
	return decisionResult{id: id, lines: []string{id}}, nil
}
