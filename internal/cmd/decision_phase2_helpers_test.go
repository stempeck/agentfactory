package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// dp2Log is safe for concurrent appends because intake may fan its sources out.
type dp2Log[T any] struct {
	mu    sync.Mutex
	items []T
}

func (l *dp2Log[T]) add(v T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, v)
}

func (l *dp2Log[T]) all() []T {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.items)
}

// dp2Unexpected reports with Errorf, never Fatalf: a seam runs inside execDecision, and a Goexit
// there skips captureStdout's restore of os.Stdout and resetDecisionFlags.
func dp2Unexpected(t *testing.T, seam string, args ...any) error {
	t.Helper()
	t.Errorf("unexpected call to %s%v: install a stub for this test", seam, args)
	return fmt.Errorf("unexpected call to %s", seam)
}

// dp2Seams makes every network-reaching seam fail the test unless the test overrides it.
func dp2Seams(t *testing.T) {
	t.Helper()
	origOpen, origComment, origState, origDefault, origDiscussion := ghOpenPRs, ghCommentPR, ghItemState, detectDefaultBranch, ghPRDiscussion
	ghOpenPRs = func(_ context.Context, repo string, limit int) ([]openPR, error) {
		return nil, dp2Unexpected(t, "ghOpenPRs", repo, limit)
	}
	ghCommentPR = func(_ context.Context, repo, url string) (int, error) {
		return 0, dp2Unexpected(t, "ghCommentPR", repo, url)
	}
	ghPRDiscussion = func(_ context.Context, repo string, pr int) (prDiscussion, error) {
		return prDiscussion{}, dp2Unexpected(t, "ghPRDiscussion", repo, pr)
	}
	ghItemState = func(repo string, number int, source string) (string, error) {
		return "", dp2Unexpected(t, "ghItemState", repo, number, source)
	}
	detectDefaultBranch = func(workDir string) string {
		_ = dp2Unexpected(t, "detectDefaultBranch", workDir)
		return ""
	}
	t.Cleanup(func() {
		ghOpenPRs, ghCommentPR, ghItemState, detectDefaultBranch, ghPRDiscussion = origOpen, origComment, origState, origDefault, origDiscussion
	})
}

type dp2OpenPRsCall struct {
	Repo  string
	Limit int
}

type dp2CommentCall struct {
	Repo string
	URL  string
}

func dp2StubOpenPRs(t *testing.T, fn func(repo string, limit int) ([]openPR, error)) *dp2Log[dp2OpenPRsCall] {
	t.Helper()
	calls := &dp2Log[dp2OpenPRsCall]{}
	orig := ghOpenPRs
	ghOpenPRs = func(_ context.Context, repo string, limit int) ([]openPR, error) {
		calls.add(dp2OpenPRsCall{Repo: repo, Limit: limit})
		return fn(repo, limit)
	}
	t.Cleanup(func() { ghOpenPRs = orig })
	return calls
}

func dp2StubCommentPR(t *testing.T, fn func(repo, url string) (int, error)) *dp2Log[dp2CommentCall] {
	t.Helper()
	calls := &dp2Log[dp2CommentCall]{}
	orig := ghCommentPR
	ghCommentPR = func(_ context.Context, repo, url string) (int, error) {
		calls.add(dp2CommentCall{Repo: repo, URL: url})
		return fn(repo, url)
	}
	t.Cleanup(func() { ghCommentPR = orig })
	return calls
}

type dp2DiscussionCall struct {
	Repo        string
	PR          int
	HasDeadline bool
	Remaining   time.Duration
}

// dp2StubPRDiscussion records each call's deadline, because an intake round's reads share one.
func dp2StubPRDiscussion(t *testing.T, fn func(repo string, pr int) (prDiscussion, error)) *dp2Log[dp2DiscussionCall] {
	t.Helper()
	calls := &dp2Log[dp2DiscussionCall]{}
	orig := ghPRDiscussion
	ghPRDiscussion = func(ctx context.Context, repo string, pr int) (prDiscussion, error) {
		call := dp2DiscussionCall{Repo: repo, PR: pr}
		if deadline, ok := ctx.Deadline(); ok {
			call.HasDeadline, call.Remaining = true, time.Until(deadline)
		}
		calls.add(call)
		return fn(repo, pr)
	}
	t.Cleanup(func() { ghPRDiscussion = orig })
	return calls
}

// dp2EmptyDiscussions is the default for a test that seeds open review decisions but is not about
// their replies: every pull request reads as an open one with no comments.
func dp2EmptyDiscussions(t *testing.T) *dp2Log[dp2DiscussionCall] {
	t.Helper()
	return dp2StubPRDiscussion(t, func(string, int) (prDiscussion, error) { return prDiscussion{State: "open"}, nil })
}

func dp2StubDefaultBranch(t *testing.T, branch string) *dp2Log[string] {
	t.Helper()
	calls := &dp2Log[string]{}
	orig := detectDefaultBranch
	detectDefaultBranch = func(workDir string) string {
		calls.add(workDir)
		return branch
	}
	t.Cleanup(func() { detectDefaultBranch = orig })
	return calls
}

// dp2GitEnv isolates every git the test runs, the verb's own decisionGit calls included, from the
// session's hooks (GIT_CONFIG_COUNT) and from the user's and system's config (Gotcha 28).
func dp2GitEnv(t *testing.T) {
	t.Helper()
	for k, v := range map[string]string{
		"GIT_CONFIG_COUNT":        "0",
		"GIT_CONFIG_GLOBAL":       os.DevNull,
		"GIT_CONFIG_NOSYSTEM":     "1",
		"GIT_AUTHOR_NAME":         "dp2 author",
		"GIT_AUTHOR_EMAIL":        "dp2-author@example.com",
		"GIT_COMMITTER_NAME":      "dp2 committer",
		"GIT_COMMITTER_EMAIL":     "dp2-committer@example.com",
		"GIT_CEILING_DIRECTORIES": filepath.Dir(t.TempDir()),
		"GIT_TERMINAL_PROMPT":     "0",
	} {
		t.Setenv(k, v)
	}
	// A test run from inside a git hook inherits these, and each redirects git away from the temp repo.
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE",
		"GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_CONFIG_KEY_0", "GIT_CONFIG_VALUE_0"} {
		t.Setenv(k, "")
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
}

// dp2Repo turns a dlSetup root into a real repository on main with a bare origin. Branch work
// happens in a second clone (work), so the root's refs/remotes/origin/* lag until fetch, as they
// would for a supervisor whose agents push from their own worktrees.
type dp2Repo struct {
	t      *testing.T
	f      *dlFix
	root   string
	origin string
	work   string
}

func dp2NewRepo(t *testing.T, f *dlFix) *dp2Repo {
	t.Helper()
	dp2GitEnv(t)
	base := t.TempDir()
	r := &dp2Repo{t: t, f: f, root: f.root, origin: filepath.Join(base, "origin.git"), work: filepath.Join(base, "work")}
	initTestGitRepo(t, r.root)
	r.git(r.root, "branch", "-M", "main")
	r.git(base, "init", "--bare", "-b", "main", r.origin)
	r.git(r.root, "remote", "add", "origin", r.origin)
	r.git(r.root, "push", "-u", "origin", "main")
	r.git(r.root, "remote", "set-head", "origin", "main")
	r.git(base, "clone", r.origin, r.work)
	dp2StubDefaultBranch(t, "main")
	return r
}

func (r *dp2Repo) gitExit(dir string, env []string, args ...string) (string, int) {
	r.t.Helper()
	c := exec.Command("git", args...)
	c.Dir = dir
	c.Env = append(os.Environ(), env...)
	var out bytes.Buffer
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0
	case errors.As(err, &exitErr):
		return out.String(), exitErr.ExitCode()
	}
	r.t.Fatalf("git %s in %s did not run: %v", strings.Join(args, " "), dir, err)
	return "", -1
}

func (r *dp2Repo) gitEnv(dir string, env []string, args ...string) string {
	r.t.Helper()
	out, code := r.gitExit(dir, env, args...)
	if code != 0 {
		r.t.Fatalf("git %s in %s: exit %d\n%s", strings.Join(args, " "), dir, code, out)
	}
	return out
}

func (r *dp2Repo) git(dir string, args ...string) string {
	r.t.Helper()
	return r.gitEnv(dir, nil, args...)
}

func (r *dp2Repo) write(dir string, files map[string]string) {
	r.t.Helper()
	for path, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *dp2Repo) branch(name string, files map[string]string) string {
	r.t.Helper()
	r.git(r.work, "fetch", "origin")
	r.git(r.work, "checkout", "-q", "-B", name, "origin/main")
	sha := r.commit(name, files, "add "+name)
	r.git(r.work, "push", "-q", "-u", "origin", name)
	return sha
}

func (r *dp2Repo) commit(branch string, files map[string]string, msg string, env ...string) string {
	r.t.Helper()
	r.git(r.work, "checkout", "-q", branch)
	r.write(r.work, files)
	r.git(r.work, "add", "-A")
	r.gitEnv(r.work, env, "commit", "-q", "--allow-empty", "-m", msg)
	return r.head("HEAD")
}

func (r *dp2Repo) push(branch string) {
	r.t.Helper()
	r.git(r.work, "push", "-q", "origin", branch)
}

func (r *dp2Repo) forcePush(branch string) {
	r.t.Helper()
	r.git(r.work, "push", "-q", "--force", "origin", branch)
}

func (r *dp2Repo) deleteRemote(branch string) {
	r.t.Helper()
	r.git(r.work, "push", "-q", "origin", "--delete", branch)
}

func (r *dp2Repo) mergeDefaultInto(branch string) string {
	r.t.Helper()
	r.git(r.work, "fetch", "origin")
	r.git(r.work, "checkout", "-q", branch)
	r.git(r.work, "merge", "-q", "--no-ff", "--no-edit", "origin/main")
	return r.head("HEAD")
}

func (r *dp2Repo) head(ref string) string {
	r.t.Helper()
	return strings.TrimSpace(r.git(r.work, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}"))
}

func (r *dp2Repo) remoteHead(branch string) string {
	r.t.Helper()
	out, code := r.gitExit(r.origin, nil, "rev-parse", "--verify", "-q", "refs/heads/"+branch)
	if code != 0 {
		return ""
	}
	return strings.TrimSpace(out)
}

func (r *dp2Repo) fetch() {
	r.t.Helper()
	r.git(r.root, "fetch", "-q", "--prune", "origin")
}

// worktreeOn keeps dlSetup's runGitDetect stub and the real repository telling one story
// (Gotcha 27): tenancy matches on Meta.Branch or the stubbed live HEAD, so both name a branch
// origin actually has.
func (r *dp2Repo) worktreeOn(id, owner, branch string, agents ...string) {
	r.t.Helper()
	if r.remoteHead(branch) == "" {
		r.t.Fatalf("worktreeOn(%s): origin has no branch %q; create it with branch() first", id, branch)
	}
	r.f.worktree(id, owner, branch, agents...)
	r.f.git.setHead(r.f.wtPath(id), branch)
}

type dp2GitCall struct {
	Dir  string
	Args []string
	Out  string
	Exit int
	Err  error
}

func (c dp2GitCall) argv() string { return strings.Join(c.Args, " ") }

type dp2GitLog struct{ dp2Log[dp2GitCall] }

func (l *dp2GitLog) argvs() []string {
	var out []string
	for _, c := range l.all() {
		out = append(out, c.argv())
	}
	return out
}

func dp2InstallGit(t *testing.T, fn func(ctx context.Context, dir string, args ...string) (string, int, error)) *dp2GitLog {
	t.Helper()
	log := &dp2GitLog{}
	orig := decisionGit
	decisionGit = func(ctx context.Context, dir string, args ...string) (string, int, error) {
		out, code, err := fn(ctx, dir, args...)
		log.add(dp2GitCall{Dir: dir, Args: slices.Clone(args), Out: out, Exit: code, Err: err})
		return out, code, err
	}
	t.Cleanup(func() { decisionGit = orig })
	return log
}

func dp2RecordGit(t *testing.T) *dp2GitLog {
	t.Helper()
	return dp2InstallGit(t, decisionGit)
}

func dp2FakeGit(t *testing.T, fn func(dir string, args []string) (string, int, error)) *dp2GitLog {
	t.Helper()
	return dp2InstallGit(t, func(_ context.Context, dir string, args ...string) (string, int, error) {
		return fn(dir, args)
	})
}

func dp2NoGit(t *testing.T) *dp2GitLog {
	t.Helper()
	return dp2InstallGit(t, func(_ context.Context, dir string, args ...string) (string, int, error) {
		return "", -1, dp2Unexpected(t, "decisionGit", dir, args)
	})
}

// The intake wire, decoded with tags written here, so a renamed production tag fails a test
// instead of silently decoding to a zero value.
type dp2IntakeDoc struct {
	Mail     dp2IntakeMail     `json:"mail"`
	Branches dp2IntakeBranches `json:"branches"`
	PRs      dp2IntakePRs      `json:"prs"`
	Agents   dp2IntakeAgents   `json:"agents"`
	Stale    dp2IntakeStale    `json:"stale"`
	Cursor   dp2IntakeCursor   `json:"cursor"`
}

type dp2IntakeMail struct {
	State   string         `json:"state"`
	Error   string         `json:"error"`
	Items   []dp2MailItem  `json:"items"`
	Replies []dp2ReplyItem `json:"replies"`
}

type dp2MailItem struct {
	ID      string `json:"id"`
	From    string `json:"from"`
	To      string `json:"to"`
	Subject string `json:"subject"`
}

type dp2ReplyItem struct {
	ID       string `json:"id"`
	From     string `json:"from"`
	To       string `json:"to"`
	Subject  string `json:"subject"`
	Decision string `json:"decision"`
}

type dp2IntakeBranches struct {
	State   string          `json:"state"`
	Error   string          `json:"error"`
	Items   []dp2BranchItem `json:"items"`
	Refused []string        `json:"refused"`
}

type dp2BranchItem struct {
	Name         string          `json:"name"`
	Head         string          `json:"head"`
	PRs          []int           `json:"prs"`
	Paths        []dp2BranchPath `json:"paths"`
	Truncated    bool            `json:"truncated"`
	OmittedPaths int             `json:"omitted_paths"`
	OmittedBytes int             `json:"omitted_bytes"`
	Orphan       bool            `json:"orphan"`
}

type dp2BranchPath struct {
	Path       string `json:"path"`
	AddedBytes int    `json:"added_bytes"`
}

type dp2IntakePRs struct {
	State     string          `json:"state"`
	Error     string          `json:"error"`
	Truncated bool            `json:"truncated"`
	Items     []dp2PRItem     `json:"items"`
	Replies   []dp2PRReply    `json:"replies"`
	Unlinked  []dp2PRUnlinked `json:"unlinked"`
	Resolved  []dp2PRResolved `json:"resolved"`
}

type dp2PRReply struct {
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

type dp2PRUnlinked struct {
	Decision string   `json:"decision"`
	PR       int      `json:"pr"`
	Comments []string `json:"comments"`
	More     int      `json:"more"`
	Reason   string   `json:"reason"`
}

type dp2PRResolved struct {
	Decision string `json:"decision"`
	PR       int    `json:"pr"`
	Comment  int64  `json:"comment"`
}

type dp2PRItem struct {
	Number    int    `json:"number"`
	Head      string `json:"head"`
	UpdatedAt string `json:"updated_at"`
	Updated   bool   `json:"updated"`
}

type dp2IntakeAgents struct {
	State     string             `json:"state"`
	Error     string             `json:"error"`
	Decisions []dp2AgentDecision `json:"decisions"`
	ToDeliver []dp2ToDeliver     `json:"to_deliver"`
}

type dp2AgentDecision struct {
	ID         string         `json:"id"`
	Agent      string         `json:"agent"`
	RunCurrent bool           `json:"run_current"`
	Holding    bool           `json:"holding"`
	Running    bool           `json:"running"`
	Step       string         `json:"step"`
	BranchRuns []dp2BranchRun `json:"branch_runs"`
}

type dp2BranchRun struct {
	Agent    string `json:"agent"`
	Worktree string `json:"worktree"`
	Instance string `json:"instance"`
	Creator  bool   `json:"creator"`
	RunLive  bool   `json:"run_live"`
}

type dp2ToDeliver struct {
	ID       string `json:"id"`
	Rule     string `json:"rule"`
	Method   string `json:"method"`
	Target   string `json:"target"`
	File     string `json:"file"`
	Section  string `json:"section"`
	Delivery string `json:"delivery"`
}

type dp2IntakeStale struct {
	State string         `json:"state"`
	Error string         `json:"error"`
	Items []dp2StaleItem `json:"items"`
}

type dp2StaleItem struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

type dp2IntakeCursor struct {
	MailThrough     string            `json:"mail_through"`
	MailAtCursor    []string          `json:"mail_at_cursor"`
	ThreadsThrough  string            `json:"threads_through"`
	ThreadsAtCursor []string          `json:"threads_at_cursor"`
	Heads           map[string]string `json:"heads"`
	PRsThrough      string            `json:"prs_through"`
	Sources         map[string]string `json:"sources"`
	Backlog         dp2Backlog        `json:"backlog"`
	Digest          string            `json:"digest"`
}

type dp2Backlog struct {
	Mail     int `json:"mail"`
	Branches int `json:"branches"`
	Bytes    int `json:"bytes"`
}

func (c dp2IntakeCursor) decision() decision.Cursor {
	return decision.Cursor{
		MailThrough:     c.MailThrough,
		MailAtCursor:    c.MailAtCursor,
		ThreadsThrough:  c.ThreadsThrough,
		ThreadsAtCursor: c.ThreadsAtCursor,
		Heads:           c.Heads,
		PRsThrough:      c.PRsThrough,
		Sources:         c.Sources,
		Backlog:         decision.Backlog{Mail: c.Backlog.Mail, Branches: c.Backlog.Branches, Bytes: c.Backlog.Bytes},
		Digest:          c.Digest,
	}
}

func dp2CursorOf(c decision.Cursor) dp2IntakeCursor {
	return dp2IntakeCursor{
		MailThrough:     c.MailThrough,
		MailAtCursor:    c.MailAtCursor,
		ThreadsThrough:  c.ThreadsThrough,
		ThreadsAtCursor: c.ThreadsAtCursor,
		Heads:           c.Heads,
		PRsThrough:      c.PRsThrough,
		Sources:         c.Sources,
		Backlog:         dp2Backlog{Mail: c.Backlog.Mail, Branches: c.Backlog.Branches, Bytes: c.Backlog.Bytes},
		Digest:          c.Digest,
	}
}

type dp2OutlineDoc struct {
	Branch   string       `json:"branch"`
	Path     string       `json:"path"`
	Head     string       `json:"head"`
	Headings []dp2Heading `json:"headings"`
}

type dp2Heading struct {
	N          int    `json:"n"`
	Heading    string `json:"heading"`
	AddedBytes int    `json:"added_bytes"`
	Preview    string `json:"preview"`
}

type dp2SectionDoc struct {
	Branch     string `json:"branch"`
	Path       string `json:"path"`
	Head       string `json:"head"`
	N          int    `json:"n"`
	Offset     int    `json:"offset"`
	Text       string `json:"text"`
	NextOffset *int   `json:"next_offset"`
}

// dp2Envelope is the verbs' refusal/error envelope (Gotcha 37); a data document has no top-level state.
type dp2Envelope struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
	Error  string `json:"error"`
	ID     string `json:"id"`
}

// dp2JSON decodes out as exactly one JSON object into T and returns its top-level keys, sorted.
func dp2JSON[T any](t *testing.T, out string) (T, []string) {
	t.Helper()
	var v T
	var raw map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&raw); err != nil {
		t.Fatalf("output is not a JSON object: %v\n%s", err, out)
	}
	if dec.More() {
		t.Fatalf("output holds more than one JSON value:\n%s", out)
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &v); err != nil {
		t.Fatalf("decoding %T: %v\n%s", v, err, out)
	}
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return v, keys
}

var dp2IntakeTopKeys = []string{"agents", "branches", "cursor", "mail", "prs", "stale"}

func dp2DecodeIntake(t *testing.T, raw []byte) dp2IntakeDoc {
	t.Helper()
	doc, keys := dp2JSON[dp2IntakeDoc](t, string(raw))
	if !slices.Equal(keys, dp2IntakeTopKeys) {
		t.Fatalf("intake top-level keys = %v, want exactly %v\n%s", keys, dp2IntakeTopKeys, raw)
	}
	return doc
}

// dp2Intake runs `af decision intake --json <args…>` and requires a data document.
func dp2Intake(t *testing.T, f *dlFix, args ...string) ([]byte, dp2IntakeDoc) {
	t.Helper()
	out, err := execDecision(t, "", append([]string{"intake", "--json"}, args...)...)
	if err != nil {
		t.Fatalf("af decision intake --json %v: %v\n%s", args, err, out)
	}
	raw := []byte(strings.TrimSpace(out))
	return raw, dp2DecodeIntake(t, raw)
}

func dp2CursorRaw(t *testing.T, intake []byte) string {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(intake, &top); err != nil {
		t.Fatalf("intake is not a JSON object: %v\n%s", err, intake)
	}
	c, ok := top["cursor"]
	if !ok {
		t.Fatalf("intake has no cursor:\n%s", intake)
	}
	return string(c)
}

// dp2Cursor completes c the way intake would emit it: nil slices and maps become empty, absent
// sources read ok, and the digest is c.ComputeDigest().
func dp2Cursor(c decision.Cursor) decision.Cursor {
	if c.MailAtCursor == nil {
		c.MailAtCursor = []string{}
	}
	if c.ThreadsAtCursor == nil {
		c.ThreadsAtCursor = []string{}
	}
	if c.Heads == nil {
		c.Heads = map[string]string{}
	}
	if c.Sources == nil {
		c.Sources = map[string]string{}
		for _, s := range []string{decision.SourceMail, decision.SourceBranches, decision.SourcePRs, decision.SourceAgents} {
			c.Sources[s] = decision.SourceStateOK
		}
	}
	c.Digest = ""
	c.Digest = c.ComputeDigest()
	return c
}

// dp2CursorStdin is the cursor as sweep reads it on stdin, encoded with the test-owned tags.
func dp2CursorStdin(t *testing.T, c decision.Cursor) string {
	t.Helper()
	b, err := json.Marshal(dp2CursorOf(c))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func dp2SeedCursor(t *testing.T, f *dlFix, c decision.Cursor) string {
	t.Helper()
	return f.sweep(decision.SweepRecord{
		MailThrough:     c.MailThrough,
		MailAtCursor:    c.MailAtCursor,
		ThreadsThrough:  c.ThreadsThrough,
		ThreadsAtCursor: c.ThreadsAtCursor,
		Heads:           c.Heads,
		PRsThrough:      c.PRsThrough,
		Sources:         c.Sources,
		Backlog:         c.Backlog,
	})
}

type dp2RunJSON struct {
	Instance string `json:"instance"`
	Step     string `json:"step"`
	Worktree string `json:"worktree"`
	Formula  string `json:"formula"`
}

type dp2DeliveryPayload struct {
	Actor    string      `json:"actor"`
	Via      string      `json:"via"`
	Method   string      `json:"method"`
	Target   string      `json:"target"`
	State    string      `json:"state"`
	Ref      string      `json:"ref"`
	Note     string      `json:"note"`
	Notified bool        `json:"notified"`
	Rule     string      `json:"rule"`
	Run      *dp2RunJSON `json:"run"`
}

type dp2Delivery struct {
	ID      string
	At      time.Time
	Payload dp2DeliveryPayload
	Keys    []string
	Raw     string
}

// dp2DeliveryEvents reads root id's delivery events straight from the inner store, oldest first
// by (CreatedAt, ID), the fold's order.
func dp2DeliveryEvents(t *testing.T, f *dlFix, id string) []dp2Delivery {
	t.Helper()
	evs, err := f.store.List(context.Background(), issuestore.Filter{
		Parent:        id,
		Assignee:      decision.Assignee,
		Labels:        []string{decision.LabelEvent, decision.LabelEventTypePrefix + string(decision.EventDelivery)},
		IncludeClosed: true,
	})
	if err != nil {
		t.Fatalf("listing delivery events of %s: %v", id, err)
	}
	sort.Slice(evs, func(i, j int) bool {
		if !evs[i].CreatedAt.Equal(evs[j].CreatedAt) {
			return evs[i].CreatedAt.Before(evs[j].CreatedAt)
		}
		return evs[i].ID < evs[j].ID
	})
	var out []dp2Delivery
	for _, ev := range evs {
		p, keys := dp2JSON[dp2DeliveryPayload](t, ev.Description)
		out = append(out, dp2Delivery{ID: ev.ID, At: ev.CreatedAt, Payload: p, Keys: keys, Raw: ev.Description})
	}
	return out
}

type dp2Close struct {
	ID     string
	Reason string
	Err    error
}

// dp2Store sits UNDER the guard, as dlRecStore does, so unguardedDecisionStore returns it and the
// archive's closes are observed. failClose, when it returns non-nil, fails that Close without
// forwarding it; onCreate runs after every forwarded Create.
type dp2Store struct {
	issuestore.Store
	closes    dp2Log[dp2Close]
	failClose func(id, reason string) error
	onCreate  func(created issuestore.Issue)
}

func (s *dp2Store) Close(ctx context.Context, id, reason string) error {
	if s.failClose != nil {
		if err := s.failClose(id, reason); err != nil {
			s.closes.add(dp2Close{ID: id, Reason: reason, Err: err})
			return err
		}
	}
	err := s.Store.Close(ctx, id, reason)
	s.closes.add(dp2Close{ID: id, Reason: reason, Err: err})
	return err
}

func (s *dp2Store) Create(ctx context.Context, p issuestore.CreateParams) (issuestore.Issue, error) {
	iss, err := s.Store.Create(ctx, p)
	if err == nil && s.onCreate != nil {
		s.onCreate(iss)
	}
	return iss, err
}

func (s *dp2Store) log() []dp2Close { return s.closes.all() }

// dp2InstallStore re-installs the guard over inner on both store seams, as f.recorder() does.
func dp2InstallStore(f *dlFix, inner issuestore.Store) {
	f.t.Helper()
	guarded := decisionRecordGuard{inner}
	orig, origAt := newIssueStore, newIssueStoreAt
	newIssueStore = func(wd, actor string) (issuestore.Store, error) { return guarded, nil }
	newIssueStoreAt = func(root, actor string) (issuestore.Store, error) { return guarded, nil }
	f.t.Cleanup(func() { newIssueStore, newIssueStoreAt = orig, origAt })
}

func dp2CloseLog(f *dlFix) *dp2Store {
	f.t.Helper()
	s := &dp2Store{Store: f.store}
	dp2InstallStore(f, s)
	return s
}

// dp2FailClose fails the nth (1-based) Close whose (id, reason) match accepts, and only that one.
func dp2FailClose(f *dlFix, n int, match func(id, reason string) bool) *dp2Store {
	f.t.Helper()
	seen := 0
	s := &dp2Store{Store: f.store}
	s.failClose = func(id, reason string) error {
		if !match(id, reason) {
			return nil
		}
		seen++
		if seen == n {
			return fmt.Errorf("dp2FailClose: injected failure closing %s", id)
		}
		return nil
	}
	dp2InstallStore(f, s)
	return s
}

// dp2RecorderOver layers Phase 1's recording store over inner (a dp2Store, say), so one test can
// observe both the reads and the closes.
func dp2RecorderOver(f *dlFix, inner issuestore.Store) *dlRecStore {
	f.t.Helper()
	rec := &dlRecStore{Store: inner}
	dp2InstallStore(f, rec)
	return rec
}

const dp2SlingFormula = "dp2-run"

type dp2SlingResult struct {
	Instance string
	Out      string
	Err      error
}

func dp2Sling(t *testing.T, f *dlFix, agent string, reset bool) dp2SlingResult {
	t.Helper()
	return dp2SlingAt(t, f, agent, f.agentDir(agent, ""), reset)
}

// dp2SlingAt drives the real `af sling --formula dp2-run --agent <agent> --no-launch [--reset]`
// with wd = dir, because sling persists hooked_formula in the caller's wd, not the agent's
// directory. The sling globals and detectDefaultBranch are restored before it returns.
func dp2SlingAt(t *testing.T, f *dlFix, agent, dir string, reset bool) dp2SlingResult {
	t.Helper()
	formulaDir := config.FormulasDir(f.root)
	if err := os.MkdirAll(formulaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	toml := "formula = \"" + dp2SlingFormula + "\"\ntype = \"workflow\"\nversion = 1\n[[steps]]\nid = \"step1\"\ntitle = \"Step 1\"\n"
	if err := os.WriteFile(filepath.Join(formulaDir, dp2SlingFormula+".formula.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	savedName, savedVars, savedAgent, savedNoLaunch, savedReset := slingFormulaName, slingVars, slingAgent, slingNoLaunch, slingReset
	savedCaller, savedModel, savedAccept, savedDigest := slingCaller, slingModel, slingAcceptWindow, slingInputDigest
	savedDefault := detectDefaultBranch
	defer func() {
		slingFormulaName, slingVars, slingAgent, slingNoLaunch, slingReset = savedName, savedVars, savedAgent, savedNoLaunch, savedReset
		slingCaller, slingModel, slingAcceptWindow, slingInputDigest = savedCaller, savedModel, savedAccept, savedDigest
		detectDefaultBranch = savedDefault
	}()
	slingFormulaName, slingVars, slingAgent, slingNoLaunch, slingReset = dp2SlingFormula, nil, agent, true, reset
	slingCaller, slingModel, slingAcceptWindow, slingInputDigest = "", "", false, ""
	detectDefaultBranch = func(string) string { return "main" }

	c := &cobra.Command{}
	c.SetContext(context.Background())
	var buf bytes.Buffer
	c.SetOut(&buf)
	c.SetErr(&buf)
	var err error
	stderr := captureStderr(t, func() { err = runFormulaInstantiation(c, f.root, dir, nil) })
	return dp2SlingResult{Instance: readHookedFormulaID(dir), Out: buf.String() + stderr, Err: err}
}

func TestDP2Helpers_Smoke(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)

	if got := strings.TrimSpace(r.git(r.root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")); got != "origin/main" {
		t.Errorf("origin/HEAD = %q, want origin/main", got)
	}
	if _, code := r.gitExit(r.root, nil, "config", "core.hooksPath"); code != 1 {
		t.Errorf("core.hooksPath is visible in the temp repo (exit %d): the session's GIT_CONFIG_* leaked", code)
	}

	sha := r.branch("feat/doc", map[string]string{"docs/design.md": "# Design\n\nbody\n"})
	if got := r.remoteHead("feat/doc"); got != sha {
		t.Fatalf("origin feat/doc = %q, want %q", got, sha)
	}
	if _, code := r.gitExit(r.root, nil, "rev-parse", "--verify", "-q", "refs/remotes/origin/feat/doc"); code == 0 {
		t.Errorf("the root saw feat/doc before fetch: branch work must stay in the work clone")
	}
	r.fetch()
	if got := strings.TrimSpace(r.git(r.root, "rev-parse", "refs/remotes/origin/feat/doc")); got != sha {
		t.Errorf("root origin/feat/doc after fetch = %q, want %q", got, sha)
	}

	next := r.commit("feat/doc", map[string]string{"docs/design.md": "# Design\n\nbody\nmore\n"}, "more",
		"GIT_COMMITTER_DATE=2026-12-01T09:00:00Z")
	if r.remoteHead("feat/doc") != sha {
		t.Errorf("commit() pushed; it must not")
	}
	r.push("feat/doc")
	if r.remoteHead("feat/doc") != next {
		t.Errorf("push() did not move origin feat/doc")
	}
	r.git(r.work, "reset", "-q", "--hard", sha)
	r.forcePush("feat/doc")
	if r.remoteHead("feat/doc") != sha {
		t.Errorf("forcePush() did not rewind origin feat/doc")
	}
	r.commit("main", map[string]string{"README": "moved\n"}, "advance main")
	r.push("main")
	merge := r.mergeDefaultInto("feat/doc")
	if parents := strings.Fields(r.git(r.work, "rev-list", "--parents", "-n", "1", merge)); len(parents) != 3 {
		t.Errorf("mergeDefaultInto made %v, want a two-parent merge", parents)
	}
	r.deleteRemote("feat/doc")
	if r.remoteHead("feat/doc") != "" {
		t.Errorf("deleteRemote() left feat/doc on origin")
	}
	r.branch("feat/x", nil)
	r.worktreeOn("wt-x", "bob", "feat/x")
	if got := f.git.heads[dlCanon(f.wtPath("wt-x"))]; got != "feat/x" {
		t.Errorf("worktreeOn did not set the stubbed live HEAD: %q", got)
	}

	rec := dp2RecordGit(t)
	_, _, _ = decisionGit(context.Background(), r.root, "rev-parse", "HEAD")
	if got := rec.argvs(); !slices.Equal(got, []string{"rev-parse HEAD"}) {
		t.Errorf("dp2RecordGit argv = %v", got)
	}
	fake := dp2FakeGit(t, func(dir string, args []string) (string, int, error) { return "ok\n", 0, nil })
	if out, code, err := decisionGit(context.Background(), r.root, "status"); out != "ok\n" || code != 0 || err != nil {
		t.Errorf("dp2FakeGit answered %q %d %v", out, code, err)
	}
	if len(fake.all()) != 1 || fake.all()[0].Dir != r.root {
		t.Errorf("dp2FakeGit log = %+v", fake.all())
	}
	dp2NoGit(t)

	opens := dp2StubOpenPRs(t, func(string, int) ([]openPR, error) {
		return []openPR{{Number: 7, HeadRefName: "feat/x"}}, nil
	})
	if prs, err := ghOpenPRs(context.Background(), "acme/widgets", 1000); err != nil || len(prs) != 1 {
		t.Errorf("stubbed ghOpenPRs = %v, %v", prs, err)
	}
	if got := opens.all(); len(got) != 1 || got[0] != (dp2OpenPRsCall{Repo: "acme/widgets", Limit: 1000}) {
		t.Errorf("ghOpenPRs calls = %+v", got)
	}
	comments := dp2StubCommentPR(t, func(string, string) (int, error) { return 808, nil })
	if n, err := ghCommentPR(context.Background(), "acme/widgets", "u"); n != 808 || err != nil {
		t.Errorf("stubbed ghCommentPR = %d, %v", n, err)
	}
	if got := comments.all(); len(got) != 1 || got[0].URL != "u" {
		t.Errorf("ghCommentPR calls = %+v", got)
	}

	doc := dp2DecodeIntake(t, []byte(`{"mail":{"state":"ok","items":[{"id":"mem-1","from":"alice","to":"supervisor","subject":"s"}],"replies":[]},`+
		`"branches":{"state":"ok","items":[],"refused":[]},"prs":{"state":"ok","truncated":false,"items":[]},`+
		`"agents":{"state":"ok","decisions":[],"to_deliver":[]},"stale":{"state":"ok","items":[]},`+
		`"cursor":{"mail_through":"2026-12-01T09:00:00.000000Z","mail_at_cursor":["mem-1"],"threads_through":"","threads_at_cursor":[],`+
		`"heads":{},"prs_through":"","sources":{"mail":"ok"},"backlog":{"mail":0,"branches":0,"bytes":0},"digest":"d"}}`))
	if doc.Mail.Items[0].ID != "mem-1" || doc.Cursor.decision().MailAtCursor[0] != "mem-1" {
		t.Errorf("intake DTO decode = %+v", doc)
	}

	cur := dp2Cursor(decision.Cursor{MailThrough: "2026-12-01T09:00:00.000000Z", MailAtCursor: []string{"mem-1"},
		ThreadsThrough: "2026-12-01T09:00:01.000000Z", ThreadsAtCursor: []string{"mem-2"}, Heads: map[string]string{"feat/x": sha}})
	if cur.Sources[decision.SourceMail] != decision.SourceStateOK {
		t.Errorf("dp2Cursor sources = %v", cur.Sources)
	}
	if _, keys := dp2JSON[dp2IntakeCursor](t, dp2CursorStdin(t, cur)); len(keys) != 9 {
		t.Errorf("cursor stdin keys = %v, want the nine cursor keys", keys)
	}
	swept := dp2SeedCursor(t, f, cur)
	got, err := f.store.Get(context.Background(), swept)
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := decision.DecodeSweep(got.Description); err != nil || rec.MailThrough != cur.MailThrough || rec.Heads["feat/x"] != sha {
		t.Errorf("seeded sweep record = %+v, %v", rec, err)
	}

	run := f.formulaRun("alice", "dp2", "")
	rootID := f.raise(dlSpec(decision.KindMail, "Smoke", "alice", run, false))
	f.answer(rootID, "a")
	f.deliverMail(rootID, "alice", f.mailTo("alice"))
	evs := dp2DeliveryEvents(t, f, rootID)
	if len(evs) != 1 || evs[0].Payload.Method != decision.MethodMail || evs[0].Payload.Target != "alice" {
		t.Errorf("dp2DeliveryEvents = %+v", evs)
	}

	closes := dp2FailClose(f, 1, func(id, _ string) bool { return id == rootID })
	recOver := dp2RecorderOver(f, closes)
	store, err := newIssueStoreAt(f.root, "")
	if err != nil {
		t.Fatal(err)
	}
	inner := unguardedDecisionStore(store)
	if inner != recOver {
		t.Fatalf("unguardedDecisionStore returned %T, want the dp2 recorder", inner)
	}
	if err := inner.Close(context.Background(), rootID, "x"); err == nil {
		t.Errorf("dp2FailClose did not fail the first matching close")
	}
	if err := inner.Close(context.Background(), rootID, "x"); err != nil {
		t.Errorf("dp2FailClose failed a second close: %v", err)
	}
	if log := closes.log(); len(log) != 2 || log[0].Err == nil || log[1].Err != nil || log[1].Reason != "x" {
		t.Errorf("close log = %+v", log)
	}
	if recOver.closes != 2 {
		t.Errorf("recorder over dp2Store saw %d closes, want 2", recOver.closes)
	}
	_ = dp2CloseLog(f)
}

func TestDP2Helpers_SlingSmoke(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	first := dp2Sling(t, f, "bob", false)
	if first.Err != nil || first.Instance == "" {
		t.Fatalf("dp2Sling bob: instance %q, err %v\n%s", first.Instance, first.Err, first.Out)
	}
	again := dp2Sling(t, f, "bob", false)
	if again.Err == nil {
		t.Errorf("a second sling without --reset succeeded; sling refuses while hooked_formula is set")
	}
	reset := dp2Sling(t, f, "bob", true)
	if reset.Err != nil || reset.Instance == "" || reset.Instance == first.Instance {
		t.Fatalf("dp2Sling bob --reset: instance %q (first %q), err %v\n%s", reset.Instance, first.Instance, reset.Err, reset.Out)
	}
	iss, err := f.store.Get(context.Background(), first.Instance)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Status != issuestore.StatusClosed || iss.CloseReason != config.CloseReasonResetFormulaSling {
		t.Errorf("first instance after --reset: status %q reason %q", iss.Status, iss.CloseReason)
	}
	if slingAgent != "" || slingReset || slingFormulaName != "" {
		t.Errorf("dp2Sling leaked sling globals: agent %q reset %v formula %q", slingAgent, slingReset, slingFormulaName)
	}
}
