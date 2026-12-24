//go:build !integration

package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/worktree"
)

const (
	ddcBranch     = "feat/doc"
	ddcBase       = "# Design\n\n## Open questions\n\nWhich store?\n"
	ddcLabel      = "Per profile"
	ddcNote       = "go with a"
	ddcLater      = "2026-12-01T10:00:00Z"
	ddcValidSha   = "0123456789abcdef0123456789abcdef01234567"
	ddcMethodLine = "af decision deliver needs exactly one of --mail, --commit <sha>, --review <url> or --failed --note <text>"
	ddcGateLine   = "gate forms are written by af decision form"
)

// ddcAnswerAt has a sub-second part so a commit stamped in the same whole second (git's %ct
// resolution) separates a whole-second comparison from a nanosecond one (Gotcha 38).
var ddcAnswerAt = time.Date(2026, 12, 1, 9, 30, 0, 500_000_000, time.UTC)

// ddcRaiseDoc raises a DOC decision on branch whose raiser (alice) has finished its run, and
// answers it with option a ("Per profile", note "go with a") at ddcAnswerAt.
func ddcRaiseDoc(f *dlFix, title, branch string) string {
	f.t.Helper()
	run := f.formulaRun("alice", "dp2", "")
	f.close(run.Instance, config.CloseReasonFormulaComplete)
	spec := dlSpec(decision.KindDoc, title, "alice", run, false)
	spec.Description.Branch = branch
	id := f.raise(spec)
	f.at(ddcAnswerAt)
	f.answer(id, "a")
	return id
}

// ddcRepo is the real-git DOC fixture: feat/doc on origin carries docs/design.md.
func ddcRepo(t *testing.T) (*dlFix, *dp2Repo) {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	r := dp2NewRepo(t, f)
	r.branch(ddcBranch, map[string]string{dlDocFile: ddcBase})
	return f, r
}

func ddcDeliver(t *testing.T, id string, args ...string) dp2Envelope {
	t.Helper()
	out, err := execDecision(t, "", append([]string{"deliver", id, "--json"}, args...)...)
	if err != nil {
		t.Fatalf("af decision deliver %s --json %v: %v\n%s", id, args, err, out)
	}
	env, _ := dp2JSON[dp2Envelope](t, out)
	return env
}

func ddcRefused(t *testing.T, env dp2Envelope, line string) {
	t.Helper()
	if env.State != "refused" || env.Reason != line {
		t.Errorf("envelope = %+v, want state refused with reason\n  %q", env, line)
	}
}

func ddcAccepted(t *testing.T, env dp2Envelope, id string) {
	t.Helper()
	if env.State != "ok" || env.ID != id {
		t.Errorf("envelope = %+v, want state ok for %s", env, id)
	}
}

func ddcNoEvents(t *testing.T, f *dlFix, id string) {
	t.Helper()
	if evs := dp2DeliveryEvents(t, f, id); len(evs) != 0 {
		t.Errorf("decision %s has %d delivery events, want none: %+v", id, len(evs), evs)
	}
}

// ddcOneEvent requires exactly one delivery event and the event's key shape: rule always present,
// run only on a mail.
func ddcOneEvent(t *testing.T, f *dlFix, id string) dp2DeliveryPayload {
	t.Helper()
	evs := dp2DeliveryEvents(t, f, id)
	if len(evs) != 1 {
		t.Fatalf("decision %s has %d delivery events, want exactly 1: %+v", id, len(evs), evs)
	}
	ev := evs[0]
	if !slices.Contains(ev.Keys, "rule") {
		t.Errorf("delivery payload keys %v lack \"rule\" (always present)\n%s", ev.Keys, ev.Raw)
	}
	if ev.Payload.Method != decision.MethodMail && slices.Contains(ev.Keys, "run") {
		t.Errorf("a %s delivery carries \"run\" (omitempty, mail only)\n%s", ev.Payload.Method, ev.Raw)
	}
	return ev.Payload
}

func ddcWritten(t *testing.T, f *dlFix, id, fullSha string) {
	t.Helper()
	p := ddcOneEvent(t, f, id)
	if p.Method != decision.MethodDoc || p.State != decision.DeliveryWritten || p.Ref != fullSha || p.Note != "" || p.Rule != "" {
		t.Errorf("delivery = %+v, want method doc, state written, ref %s (the full sha), no note, rule \"\"", p, fullSha)
	}
}

func ddcCommitted(r *dp2Repo, branch, content, date string) string {
	r.t.Helper()
	return r.commit(branch, map[string]string{dlDocFile: content}, "record the answer", "GIT_COMMITTER_DATE="+date)
}

func ddcFirstGitArgv(t *testing.T, log *dp2GitLog) string {
	t.Helper()
	argvs := log.argvs()
	if len(argvs) == 0 {
		t.Fatalf("decisionGit was never called; the check before git did not let the commit through")
	}
	return argvs[0]
}

// ddcShape is the fixture's own proof of what a row's commit is, independent of the code under
// test, so a refusal can only be attributed to the one check the row targets.
func ddcShape(r *dp2Repo, dir, sha string) (parents int, paths []string, committed int64) {
	r.t.Helper()
	parents = len(strings.Fields(r.git(dir, "rev-list", "--parents", "-n1", sha))) - 1
	paths = strings.Fields(r.git(dir, "diff-tree", "--no-commit-id", "-r", "--name-only", sha))
	ct, err := strconv.ParseInt(strings.TrimSpace(r.git(dir, "log", "-1", "--format=%ct", sha)), 10, 64)
	if err != nil {
		r.t.Fatal(err)
	}
	return parents, paths, ct
}

func ddcSingleParentOn(t *testing.T, r *dp2Repo, dir, sha string, want ...string) {
	t.Helper()
	parents, paths, ct := ddcShape(r, dir, sha)
	if parents != 1 || !slices.Equal(paths, want) || ct < ddcAnswerAt.Unix() {
		t.Fatalf("fixture: commit %s has %d parents, paths %v, committer time %d; want 1 parent, paths %v, not before %d",
			sha, parents, paths, ct, want, ddcAnswerAt.Unix())
	}
}

func TestDecisionDeliverCommit_RefusesDefaultBranchOtherPathUnreachableMerge(t *testing.T) {
	labelled := ddcBase + "\n" + ddcLabel + "\n"

	t.Run("control: a correct commit on the decision's own branch is written", func(t *testing.T) {
		f, r := ddcRepo(t)
		id := ddcRaiseDoc(f, "Control", ddcBranch)
		sha := ddcCommitted(r, ddcBranch, labelled, ddcLater)
		r.push(ddcBranch)
		r.fetch()
		ddcSingleParentOn(t, r, r.root, sha, dlDocFile)
		ddcAccepted(t, ddcDeliver(t, id, "--commit", sha), id)
		ddcWritten(t, f, id, sha)
	})

	t.Run("the decision's branch is the default branch", func(t *testing.T) {
		f, r := ddcRepo(t)
		id := ddcRaiseDoc(f, "On main", "main")
		sha := ddcCommitted(r, "main", labelled, ddcLater)
		r.push("main")
		r.fetch()
		ddcSingleParentOn(t, r, r.root, sha, dlDocFile)
		ddcRefused(t, ddcDeliver(t, id, "--commit", sha),
			"decision "+id+" is on the default branch main; deliver --commit writes only to a decision's own branch")
		ddcNoEvents(t, f, id)
	})

	t.Run("the commit changes only another path", func(t *testing.T) {
		f, r := ddcRepo(t)
		id := ddcRaiseDoc(f, "Other path", ddcBranch)
		sha := r.commit(ddcBranch, map[string]string{"docs/other.md": ddcLabel + "\n"}, "other", "GIT_COMMITTER_DATE="+ddcLater)
		r.push(ddcBranch)
		r.fetch()
		ddcSingleParentOn(t, r, r.root, sha, "docs/other.md")
		ddcRefused(t, ddcDeliver(t, id, "--commit", sha), "commit "+sha+" must change exactly "+dlDocFile)
		ddcNoEvents(t, f, id)
	})

	t.Run("the commit changes the file and another path", func(t *testing.T) {
		f, r := ddcRepo(t)
		id := ddcRaiseDoc(f, "Two paths", ddcBranch)
		sha := r.commit(ddcBranch, map[string]string{dlDocFile: labelled, "docs/other.md": "x\n"}, "two", "GIT_COMMITTER_DATE="+ddcLater)
		r.push(ddcBranch)
		r.fetch()
		ddcSingleParentOn(t, r, r.root, sha, dlDocFile, "docs/other.md")
		ddcRefused(t, ddcDeliver(t, id, "--commit", sha), "commit "+sha+" must change exactly "+dlDocFile)
		ddcNoEvents(t, f, id)
	})

	t.Run("a commit made locally and never pushed", func(t *testing.T) {
		f, r := ddcRepo(t)
		id := ddcRaiseDoc(f, "Unpushed", ddcBranch)
		r.fetch()
		r.git(r.root, "checkout", "-q", "-b", "local-doc", "origin/"+ddcBranch)
		r.write(r.root, map[string]string{dlDocFile: labelled})
		r.git(r.root, "add", dlDocFile)
		r.gitEnv(r.root, []string{"GIT_COMMITTER_DATE=" + ddcLater}, "commit", "-q", "-m", "local only")
		sha := strings.TrimSpace(r.git(r.root, "rev-parse", "HEAD"))
		r.git(r.root, "checkout", "-q", "main")
		if r.remoteHead(ddcBranch) == sha {
			t.Fatalf("fixture: the local commit reached origin")
		}
		ddcSingleParentOn(t, r, r.root, sha, dlDocFile)
		ddcRefused(t, ddcDeliver(t, id, "--commit", sha), "commit "+sha+" is not on origin/"+ddcBranch)
		ddcNoEvents(t, f, id)
	})

	t.Run("a merge commit", func(t *testing.T) {
		f, r := ddcRepo(t)
		id := ddcRaiseDoc(f, "Merge", ddcBranch)
		r.commit("main", map[string]string{"README": "moved\n"}, "advance main")
		r.push("main")
		ddcCommitted(r, ddcBranch, labelled, ddcLater)
		merge := r.mergeDefaultInto(ddcBranch)
		r.push(ddcBranch)
		r.fetch()
		if parents, _, _ := ddcShape(r, r.root, merge); parents != 2 {
			t.Fatalf("fixture: %s has %d parents, want a merge", merge, parents)
		}
		ddcRefused(t, ddcDeliver(t, id, "--commit", merge),
			"commit "+merge+" has more than one parent; deliver --commit takes a single-parent commit")
		ddcNoEvents(t, f, id)
	})

	t.Run("origin's default branch cannot be resolved", func(t *testing.T) {
		f, r := ddcRepo(t)
		dp2StubDefaultBranch(t, "")
		id := ddcRaiseDoc(f, "No default", ddcBranch)
		sha := ddcCommitted(r, ddcBranch, labelled, ddcLater)
		r.push(ddcBranch)
		r.fetch()
		ddcSingleParentOn(t, r, r.root, sha, dlDocFile)
		ddcRefused(t, ddcDeliver(t, id, "--commit", sha), "cannot resolve origin's default branch")
		ddcNoEvents(t, f, id)
	})
}

func TestDecisionDeliverCommit_RecordsCorrectCommit(t *testing.T) {
	f, r := ddcRepo(t)
	stale := r.remoteHead(ddcBranch)
	r.fetch()
	id := ddcRaiseDoc(f, "Correct commit", ddcBranch)
	sha := ddcCommitted(r, ddcBranch, ddcBase+"\nChosen: "+ddcLabel+"\n", ddcLater)
	r.push(ddcBranch)

	// The object reaches the root as a supervisor's own commit would, but by URL, so
	// refs/remotes/origin/feat/doc keeps the older head: only a fresh fetch proves reachability.
	r.git(r.root, "fetch", "-q", r.origin, "refs/heads/"+ddcBranch)
	if err := os.Remove(filepath.Join(r.root, ".git", "FETCH_HEAD")); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(r.git(r.root, "rev-parse", "refs/remotes/origin/"+ddcBranch)); got != stale {
		t.Fatalf("fixture: root's origin/%s = %s, want the stale %s", ddcBranch, got, stale)
	}
	if _, code := r.gitExit(r.root, nil, "merge-base", "--is-ancestor", sha, "refs/remotes/origin/"+ddcBranch); code != 1 {
		t.Fatalf("fixture: the tracking ref already contains %s (exit %d)", sha, code)
	}

	rec := dp2RecordGit(t)
	abbrev := sha[:7]
	ddcAccepted(t, ddcDeliver(t, id, "--commit", abbrev), id)
	ddcWritten(t, f, id, sha)

	argvs := rec.argvs()
	resolve := slices.Index(argvs, "rev-parse --verify --end-of-options "+abbrev+"^{commit}")
	fetch := slices.IndexFunc(rec.all(), func(c dp2GitCall) bool {
		return len(c.Args) > 0 && c.Args[0] == "fetch" && slices.Contains(c.Args, "origin") && c.Args[len(c.Args)-1] == ddcBranch
	})
	proof := slices.Index(argvs, "merge-base --is-ancestor --end-of-options "+sha+" FETCH_HEAD")
	switch {
	case resolve < 0:
		t.Errorf("no `rev-parse --verify --end-of-options %s^{commit}` call: %q", abbrev, argvs)
	case fetch < 0:
		t.Errorf("no `fetch origin %s` call: %q", ddcBranch, argvs)
	case proof < 0:
		t.Errorf("no `merge-base --is-ancestor --end-of-options <full sha> FETCH_HEAD` call: %q", argvs)
	case !(resolve < fetch && fetch < proof):
		t.Errorf("order resolve %d, fetch %d, proof %d; want rev-parse, then fetch, then the FETCH_HEAD proof: %q", resolve, fetch, proof, argvs)
	default:
		for _, a := range argvs[fetch+1 : proof] {
			if strings.HasPrefix(a, "fetch") {
				t.Errorf("another fetch (%q) sits between the branch fetch and the FETCH_HEAD proof", a)
			}
		}
	}
	for _, c := range rec.all() {
		if dlCanon(c.Dir) != dlCanon(r.root) {
			t.Errorf("git %q ran in %s, want the factory root %s", c.argv(), c.Dir, r.root)
		}
		if c.Args[0] == "merge-base" && slices.Contains(c.Args, "origin/"+ddcBranch) {
			t.Errorf("reachability was read from the tracking ref: %q", c.argv())
		}
	}

	l, _ := f.list()
	if it := l.mustFind(t, id); it.Delivery == nil || it.Delivery.State != decision.DeliveryWritten || it.Delivery.Ref != sha {
		t.Errorf("list delivery = %+v, want written with ref %s", it.Delivery, sha)
	}
}

func TestDecisionDeliverCommit_RefusedUnderLiveCoTenant(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	dp2StubDefaultBranch(t, "main")
	gitLog := dp2NoGit(t)

	f.worktree("wt-x", "alice", "feat/x", "alice", "bob")
	f.tenant("alice", "wt-x", "wt-x")
	run := f.formulaRun("alice", "dp2", "wt-x")
	f.close(run.Instance, config.CloseReasonFormulaComplete)
	f.tenant("bob", "wt-x", "wt-x")
	bobRun := f.formulaRun("bob", "dp2", "wt-x")
	spec := dlSpec(decision.KindDoc, "Co-tenant", "alice", run, false)
	spec.Description.Branch = "feat/x"
	id := f.raise(spec)
	f.answer(id, "a")

	t.Run("a live co-tenant refuses before any git", func(t *testing.T) {
		l, _ := f.list()
		if it := l.mustFind(t, id); it.Destination.Method != decision.MethodMail || it.Destination.Target != "bob" {
			t.Errorf("list destination = %+v, want mail to bob (rule 2b)", it.Destination)
		}
		ddcRefused(t, ddcDeliver(t, id, "--commit", ddcValidSha),
			"bob is working on branch feat/x; a commit there would break its next push")
		ddcNoEvents(t, f, id)
		if calls := gitLog.argvs(); len(calls) != 0 {
			t.Errorf("decisionGit ran %q; tenancy is checked before the commit checks", calls)
		}
	})

	t.Run("unknown tenancy refuses", func(t *testing.T) {
		bad := filepath.Join(worktree.WorktreesDir(f.root), "wt-Z.meta.json")
		if err := os.WriteFile(bad, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		defer os.Remove(bad)
		env := ddcDeliver(t, id, "--commit", ddcValidSha)
		const prefix = "cannot tell which runs are live on branch feat/x: "
		if env.State != "refused" || !strings.HasPrefix(env.Reason, prefix) || len(env.Reason) == len(prefix) {
			t.Errorf("envelope = %+v, want refused with %q<err>", env, prefix)
		}
		ddcNoEvents(t, f, id)
		if calls := gitLog.argvs(); len(calls) != 0 {
			t.Errorf("decisionGit ran %q under unknown tenancy", calls)
		}
	})

	t.Run("control: once the co-tenant's run ends the commit checks run", func(t *testing.T) {
		f.close(bobRun.Instance, config.CloseReasonFormulaComplete)
		fake := dp2FakeGit(t, func(string, []string) (string, int, error) { return "", 128, nil })
		env := ddcDeliver(t, id, "--commit", ddcValidSha)
		if strings.Contains(env.Reason, "is working on branch") {
			t.Errorf("still refused for a co-tenant after its run ended: %+v", env)
		}
		if got, want := ddcFirstGitArgv(t, fake), "rev-parse --verify --end-of-options "+ddcValidSha+"^{commit}"; got != want {
			t.Errorf("first git call = %q, want %q", got, want)
		}
		l, _ := f.list()
		if it := l.mustFind(t, id); it.Destination.Method != decision.MethodDoc || it.Destination.Target != dlDocFile {
			t.Errorf("list destination = %+v, want doc %s once no run is live on the branch", it.Destination, dlDocFile)
		}
	})
}

func TestDecisionDeliverCommit_WriteProcedureAsSupervisorWithHooks(t *testing.T) {
	base := t.TempDir()
	if !tempDirAllowsExec(t, base) {
		t.Skip("temp dir is noexec; run via `make test` (TMPDIR=$HOME/.cache/af-test)")
	}
	repoRoot := findRepoRoot(t)

	f, r := ddcRepo(t)
	hooksDir := filepath.Join(base, "githooks")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for src, dst := range map[string]string{
		filepath.Join(repoRoot, "hooks", "protect-agent-scaffold.sh"): filepath.Join(r.root, ".git", "hooks", "pre-commit"),
		filepath.Join(repoRoot, "hooks", "pre-commit"):                filepath.Join(hooksDir, "pre-commit"),
		filepath.Join(repoRoot, "hooks", "prepare-commit-msg"):        filepath.Join(hooksDir, "prepare-commit-msg"),
	} {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	id := ddcRaiseDoc(f, "Write procedure", ddcBranch)
	supDir := f.agentDir("supervisor", "")
	if err := os.MkdirAll(supDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A supervisor session's git: hooks through core.hooksPath (as session.Manager exports it,
	// Gotcha 19), AF_ROLE set so the scaffold hook is armed.
	sessionEnv := []string{
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.hooksPath", "GIT_CONFIG_VALUE_0=" + hooksDir,
		"AF_ROLE=supervisor",
		"AF_COAUTHOR_NAME=" + config.DefaultGitUserName, "AF_COAUTHOR_EMAIL=" + config.DefaultGitUserEmail,
		"GIT_COMMITTER_DATE=" + ddcLater,
	}
	procEnv := append(os.Environ(), sessionEnv...)

	gitRun(t, supDir, procEnv, "fetch", "origin")
	scratch := filepath.Join(supDir, "scratch", "decision-"+id)
	gitRun(t, supDir, procEnv, "worktree", "add", "--detach", scratch, "origin/"+ddcBranch)

	probe := filepath.Join(supDir, "scratch", "probe-"+id)
	gitRun(t, supDir, procEnv, "worktree", "add", "--detach", probe, "origin/"+ddcBranch)
	r.write(probe, map[string]string{".agentfactory/agents/x/CLAUDE.md": "scaffold\n"})
	gitRun(t, probe, procEnv, "add", "-f", ".agentfactory/agents/x/CLAUDE.md")
	if out, code := r.gitExit(probe, sessionEnv, "commit", "-q", "-m", "probe"); code == 0 ||
		!strings.Contains(out, "attempted to modify agent-gen scaffold files") {
		t.Errorf("the scaffold hook did not block a scaffold commit in a nested worktree (exit %d):\n%s", code, out)
	}
	gitRun(t, supDir, procEnv, "worktree", "remove", "--force", probe)

	r.write(scratch, map[string]string{dlDocFile: ddcBase + "\nAnswer: " + ddcLabel + "\n"})
	gitRun(t, scratch, procEnv, "add", dlDocFile)
	gitRun(t, scratch, procEnv, "commit", "-q", "-m", "decision "+id+": record the answer")
	sha := strings.TrimSpace(gitRun(t, scratch, procEnv, "rev-parse", "HEAD"))
	gitRun(t, scratch, procEnv, "push", "-q", "origin", "HEAD:"+ddcBranch)
	gitRun(t, supDir, procEnv, "worktree", "remove", scratch)

	trailer := "Co-authored-by: " + config.DefaultGitUserName + " <" + config.DefaultGitUserEmail + ">"
	if body := gitRun(t, r.root, procEnv, "log", "-1", "--format=%B", sha); !strings.Contains(body, trailer) {
		t.Errorf("the commit lacks prepare-commit-msg's trailer, so the hooks did not run:\n%s", body)
	}
	if got := r.remoteHead(ddcBranch); got != sha {
		t.Errorf("origin %s = %s, want the pushed %s", ddcBranch, got, sha)
	}
	if _, err := os.Stat(scratch); !os.IsNotExist(err) {
		t.Errorf("the scratch worktree %s is still there: %v", scratch, err)
	}

	t.Setenv("AF_ROLE", "supervisor")
	t.Setenv("TMUX", dvTmuxEnv)
	f.fake.currentSession = session.SessionName("supervisor")
	t.Chdir(supDir)
	ddcAccepted(t, ddcDeliver(t, id, "--commit", sha), id)
	ddcWritten(t, f, id, sha)
	if p := ddcOneEvent(t, f, id); p.Actor != escalationTarget || p.Via != decisionViaChat {
		t.Errorf("delivery actor/via = %q/%q, want the supervisor's %q/%q", p.Actor, p.Via, escalationTarget, decisionViaChat)
	}
}

func TestDecisionDeliverCommit_RejectsInjectedSha(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	gitLog := dp2NoGit(t)
	id := ddcRaiseDoc(f, "Injected sha", ddcBranch)

	for _, sha := range []string{
		"--upload-pack=x", "HEAD", "abc", "zzzzzzz", ddcValidSha + "0", "-x",
		"abcdef1~1", "abcdef1^{commit}", "abcdef1 ", "0123456789abcdef0123456789abcdef0123456g",
	} {
		t.Run(sha, func(t *testing.T) {
			ddcRefused(t, ddcDeliver(t, id, "--commit="+sha), fmt.Sprintf("%q is not a commit id", sha))
		})
	}
	if calls := gitLog.argvs(); len(calls) != 0 {
		t.Errorf("decisionGit ran %q; the sha is checked before any git call", calls)
	}
	ddcNoEvents(t, f, id)

	for _, sha := range []string{"abcdef1", strings.ToUpper(ddcValidSha)} {
		t.Run("control: "+sha+" passes the format check", func(t *testing.T) {
			dp2StubDefaultBranch(t, "main")
			fake := dp2FakeGit(t, func(string, []string) (string, int, error) { return "", 128, nil })
			env := ddcDeliver(t, id, "--commit", sha)
			if env.Reason == fmt.Sprintf("%q is not a commit id", sha) {
				t.Errorf("a well-formed sha was refused for its format: %+v", env)
			}
			if got, want := ddcFirstGitArgv(t, fake), "rev-parse --verify --end-of-options "+sha+"^{commit}"; got != want {
				t.Errorf("first git call = %q, want %q", got, want)
			}
		})
	}
}

func TestDecisionDeliverReviewAndFailed(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	gitLog := dp2NoGit(t)

	var answerPR int
	var answerErr error
	comments := dp2StubCommentPR(t, func(string, string) (int, error) { return answerPR, answerErr })

	review := f.raise(dlSpec(decision.KindReview, "Review question", "supervisor", decision.Run{}, false))
	f.answer(review, "a")
	const good = "https://github.com/acme/widgets/pull/808#issuecomment-1"
	reviewLine := "--review takes a comment on acme/widgets pull request #808"

	t.Run("method count and --note shape", func(t *testing.T) {
		answerPR, answerErr = 808, nil
		for _, row := range []struct {
			args []string
			line string
		}{
			{nil, ddcMethodLine},
			{[]string{"--mail", "--commit", "abcdef1"}, ddcMethodLine},
			{[]string{"--commit", "abcdef1", "--review", good}, ddcMethodLine},
			{[]string{"--review", good, "--failed", "--note", "x"}, ddcMethodLine},
			{[]string{"--failed"}, "af decision deliver --failed needs --note <text>"},
			{[]string{"--review", good, "--note", "x"}, "--note is taken only with --failed"},
		} {
			ddcRefused(t, ddcDeliver(t, review, row.args...), row.line)
		}
		env := ddcDeliver(t, review, "--failed", "--note", "bell\x07here")
		if env.State != "refused" || !strings.Contains(env.Reason, "control characters other than newline and tab are not allowed") {
			t.Errorf("--failed --note with a control character: %+v, want refused by validateDecisionText", env)
		}
		ddcNoEvents(t, f, review)
	})

	t.Run("--review refuses what is not a confirmed comment on the decision's own pull request", func(t *testing.T) {
		for _, row := range []struct {
			name string
			url  string
			pr   int
			err  error
		}{
			{"another pull request", "https://github.com/acme/widgets/pull/809#issuecomment-1", 809, nil},
			{"a pull request number that only starts with 808", "https://github.com/acme/widgets/pull/8080#issuecomment-1", 8080, nil},
			{"another repository", "https://github.com/other/widgets/pull/808#issuecomment-1", 808, nil},
			{"a bare pull request URL", "https://github.com/acme/widgets/pull/808", 808, nil},
			{"a comment the seam places on 809", "https://github.com/acme/widgets/pull/808#discussion_r5", 809, nil},
			{"a seam error", good, 0, fmt.Errorf("gh api: HTTP 404")},
		} {
			t.Run(row.name, func(t *testing.T) {
				answerPR, answerErr = row.pr, row.err
				ddcRefused(t, ddcDeliver(t, review, "--review", row.url), reviewLine)
			})
		}
		ddcNoEvents(t, f, review)
	})

	t.Run("--review refuses a decision with no pull request", func(t *testing.T) {
		spec := dlSpec(decision.KindReview, "No PR", "supervisor", decision.Run{}, false)
		spec.Description.PR = nil
		noPR := f.raise(spec)
		f.answer(noPR, "a")
		before := len(comments.all())
		answerPR, answerErr = 808, nil
		ddcRefused(t, ddcDeliver(t, noPR, "--review", good), "decision "+noPR+" has no pull request")
		ddcNoEvents(t, f, noPR)
		if n := len(comments.all()); n != before {
			t.Errorf("ghCommentPR was called for a decision with no pull request")
		}
	})

	t.Run("--review records a confirmed comment as posted", func(t *testing.T) {
		for _, url := range []string{good, "https://github.com/acme/widgets/pull/808#discussion_r42"} {
			id := review
			if url != good {
				id = f.raise(dlSpec(decision.KindReview, "Discussion", "supervisor", decision.Run{}, false))
				f.answer(id, "a")
			}
			answerPR, answerErr = 808, nil
			ddcAccepted(t, ddcDeliver(t, id, "--review", url), id)
			p := ddcOneEvent(t, f, id)
			if p.Method != decision.MethodReview || p.Target != "808" || p.State != decision.DeliveryPosted || p.Ref != url {
				t.Errorf("delivery = %+v, want method review, target \"808\", state posted, ref %s", p, url)
			}
			calls := comments.all()
			if len(calls) == 0 || calls[len(calls)-1] != (dp2CommentCall{Repo: "acme/widgets", URL: url}) {
				t.Errorf("ghCommentPR calls = %+v, want the last to be {acme/widgets %s}", calls, url)
			}
		}
	})

	failedReview := f.raise(dlSpec(decision.KindReview, "Failed review", "supervisor", decision.Run{}, false))
	f.answer(failedReview, "a")
	failedDoc := ddcRaiseDoc(f, "Failed doc", ddcBranch)

	t.Run("--failed records the destination's method and target", func(t *testing.T) {
		for _, row := range []struct {
			id, method, target string
		}{
			{failedReview, decision.MethodReview, "808"},
			{failedDoc, decision.MethodDoc, dlDocFile},
		} {
			ddcAccepted(t, ddcDeliver(t, row.id, "--failed", "--note", "remote rejected"), row.id)
			p := ddcOneEvent(t, f, row.id)
			if p.Method != row.method || p.Target != row.target || p.State != decision.DeliveryFailed || p.Note != "remote rejected" {
				t.Errorf("delivery of %s = %+v, want method %s, target %q, state failed, note \"remote rejected\"", row.id, p, row.method, row.target)
			}
		}
		l, _ := f.list()
		if it := l.mustFind(t, failedReview); it.Delivery == nil || it.Delivery.State != decision.DeliveryFailed || it.Delivery.Note != "remote rejected" {
			t.Errorf("list delivery = %+v, want failed with the note", it.Delivery)
		}
	})

	if calls := gitLog.argvs(); len(calls) != 0 {
		t.Errorf("decisionGit ran %q; --review and --failed need no git", calls)
	}

	t.Run("a failed delivery is back in to_deliver", func(t *testing.T) {
		dp2StubDefaultBranch(t, "main")
		dp2FakeGit(t, func(string, []string) (string, int, error) { return "", 128, nil })
		dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return nil, nil })
		stubItemStates(t, func(string, int, string) (string, error) { return "OPEN", nil })
		_, doc := dp2Intake(t, f)
		var found *dp2ToDeliver
		for i := range doc.Agents.ToDeliver {
			if doc.Agents.ToDeliver[i].ID == failedReview {
				found = &doc.Agents.ToDeliver[i]
			}
		}
		if found == nil || found.Delivery != decision.DeliveryFailed {
			t.Errorf("to_deliver entry for %s = %+v, want one with delivery failed (all: %+v)", failedReview, found, doc.Agents.ToDeliver)
		}
	})
}

func TestDecisionDeliverCommit_RefusesKindGate(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	gitLog := dp2NoGit(t)

	run := f.formulaRun("alice", "dp2", "")
	f.close(run.Instance, config.CloseReasonFormulaComplete)
	spec := dlSpec(decision.KindGate, "Gate question", "alice", run, true)
	spec.Description.Branch = ddcBranch
	gate := f.raise(spec)
	f.answer(gate, "approve")

	for _, sha := range []string{ddcValidSha, "HEAD"} {
		t.Run(sha, func(t *testing.T) {
			ddcRefused(t, ddcDeliver(t, gate, "--commit="+sha), ddcGateLine)
		})
	}
	if calls := gitLog.argvs(); len(calls) != 0 {
		t.Errorf("decisionGit ran %q; kind GATE is refused before any git call", calls)
	}
	ddcNoEvents(t, f, gate)

	t.Run("control: a DOC decision on the same branch passes the kind check", func(t *testing.T) {
		doc := ddcRaiseDoc(f, "Doc beside the gate", ddcBranch)
		dp2StubDefaultBranch(t, "main")
		fake := dp2FakeGit(t, func(string, []string) (string, int, error) { return "", 128, nil })
		env := ddcDeliver(t, doc, "--commit", ddcValidSha)
		if env.Reason == ddcGateLine {
			t.Errorf("a DOC decision was refused as a gate form: %+v", env)
		}
		if got, want := ddcFirstGitArgv(t, fake), "rev-parse --verify --end-of-options "+ddcValidSha+"^{commit}"; got != want {
			t.Errorf("first git call = %q, want %q", got, want)
		}
	})
}

func TestDecisionDeliverCommit_RefusesOlderOrUnrelatedCommit(t *testing.T) {
	f, r := ddcRepo(t)
	content := ddcBase
	add := func(text, date string) string {
		content += text
		return ddcCommitted(r, ddcBranch, content, date)
	}
	older := add("\n"+ddcLabel+"\n", "2026-12-01T09:29:59Z")
	unrelated := add("Unrelated text\n", ddcLater)
	labelOnly := add("Chosen: "+ddcLabel+".\n", ddcLater)
	noteOnly := add("Decided: "+ddcNote+"\n", ddcLater)
	sameSecond := add(ddcLabel+" (same second)\n", "2026-12-01T09:30:00Z")
	r.push(ddcBranch)
	r.fetch()
	for sha, wantCT := range map[string]int64{older: ddcAnswerAt.Unix() - 1, sameSecond: ddcAnswerAt.Unix()} {
		if _, paths, ct := ddcShape(r, r.root, sha); ct != wantCT || !slices.Equal(paths, []string{dlDocFile}) {
			t.Fatalf("fixture: commit %s committer time %d paths %v, want %d and [%s]", sha, ct, paths, wantCT, dlDocFile)
		}
	}
	for _, sha := range []string{unrelated, labelOnly, noteOnly} {
		ddcSingleParentOn(t, r, r.root, sha, dlDocFile)
	}

	for _, row := range []struct {
		name string
		sha  string
		line string
	}{
		{"older than the answer", older, "commit %s is older than the answer to decision %s"},
		{"adds neither the label nor the note", unrelated, "commit %s adds neither the chosen option's label nor the note of decision %s"},
		{"control: the label only", labelOnly, ""},
		{"control: the note only", noteOnly, ""},
		{"control: committed in the answer's second", sameSecond, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := ddcRaiseDoc(f, row.name, ddcBranch)
			env := ddcDeliver(t, id, "--commit", row.sha)
			if row.line != "" {
				ddcRefused(t, env, fmt.Sprintf(row.line, row.sha, id))
				ddcNoEvents(t, f, id)
				return
			}
			ddcAccepted(t, env, id)
			ddcWritten(t, f, id, row.sha)
		})
	}
}

func TestDecisionDeliverCommit_TrackedDocIsDeliverable(t *testing.T) {
	f, r := ddcRepo(t)
	track := func(dest map[string]any) (string, error) {
		in := map[string]any{
			"kind": "doc", "title": "Which store?", "question": "Which store?",
			"options": []map[string]string{
				{"key": "a", "label": ddcLabel, "implication": ""},
				{"key": "b", "label": "Global", "implication": ""},
			},
			"source":    map[string]any{"label": "doc", "file": dlDocFile, "section": dlDocSection},
			"raised_by": "alice",
			"branch":    ddcBranch,
		}
		if dest != nil {
			in["destination"] = dest
		}
		return execDecision(t, dvJSON(t, in), "track")
	}

	before := dvAllRecords(t, f.store)
	if out, err := track(nil); err == nil || !strings.Contains(err.Error(), "destination.file") {
		t.Errorf("a doc track with no destination: err = %v, stdout %q; want a refusal naming destination.file (a doc decision needs one)", err, out)
	}
	if n := dvAllRecords(t, f.store); n != before {
		t.Errorf("the refused doc track wrote %d record(s), want none", n-before)
	}

	out, err := track(map[string]any{"file": dlDocFile, "section": dlDocSection})
	if err != nil {
		t.Fatalf("a doc track naming its destination: %v\n%s", err, out)
	}
	lines := dvLines(out)
	if len(lines) != 1 {
		t.Errorf("track stdout = %q, want one line with a new id: no record of this question may exist yet", out)
	}
	id := lines[0]
	if out, err := execDecision(t, "", "answer", id, "--choice", "a"); err != nil {
		t.Fatalf("af decision answer %s: %v\n%s", id, err, out)
	}

	l, _ := f.list("--id", id)
	if d := l.mustFind(t, id).Destination; d.Method != decision.MethodDoc || d.Target != dlDocFile || d.File != dlDocFile || d.Section != dlDocSection {
		t.Errorf("list destination = %+v, want method doc into %s under %q (rule 3)", d, dlDocFile, dlDocSection)
	}

	sha := ddcCommitted(r, ddcBranch, ddcBase+"\nChosen: "+ddcLabel+"\n", ddcLater)
	r.push(ddcBranch)
	r.fetch()
	ddcAccepted(t, ddcDeliver(t, id, "--commit", sha), id)
	ddcWritten(t, f, id, sha)
}

func TestDecisionDeliverCommit_DocRecordedWithoutDestinationGetsNoDefault(t *testing.T) {
	f := dlSetup(t)
	dp2Seams(t)
	gitLog := dp2NoGit(t)
	run := f.formulaRun("alice", "dp2", "")
	f.close(run.Instance, config.CloseReasonFormulaComplete)
	spec := dlSpec(decision.KindDoc, "Tracked with no destination", "alice", run, false)
	spec.Description.Branch = ddcBranch
	spec.Description.Destination = decision.Destination{Method: decision.MethodDoc}
	id := f.raise(spec)
	f.answer(id, "a")

	l, _ := f.list("--id", id)
	if d := l.mustFind(t, id).Destination; d.File != "" || d.Target != "" {
		t.Errorf("list destination = %+v, want no file and no target: a record without destination.file is not given its source.file at read time", d)
	}
	ddcRefused(t, ddcDeliver(t, id, "--commit", ddcValidSha), "decision "+id+" records no destination file")
	ddcNoEvents(t, f, id)
	if calls := gitLog.argvs(); len(calls) != 0 {
		t.Errorf("decisionGit ran %q; a record with no destination file is refused before any git call", calls)
	}
}
