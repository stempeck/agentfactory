//go:build !integration

package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

// Taken at package initialisation, before any test can install a fake over the package vars, so
// these always run the real gh exec path.
var dstRealGhOpenPRs, dstRealGhCommentPR, dstRealGhPRDiscussion = ghOpenPRs, ghCommentPR, ghPRDiscussion

const dstPRListArgv = "pr list --repo acme/widgets --state open --limit 7 --json number,headRefName,updatedAt,isCrossRepository"

// dstFakeGh puts a gh on PATH that records its argv, one argument per line, and answers by argv.
// It returns the argv file's path.
func dstFakeGh(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if !tempDirAllowsExec(t, dir) {
		t.Skip("temp dir does not allow exec; run with TMPDIR on an exec-allowing filesystem")
	}
	argv := filepath.Join(dir, "argv")
	script := `#!/bin/sh
printf '%s\n' "$@" > '` + argv + `'
case "$*" in
"` + dstPRListArgv + `")
	printf '%s' '[{"headRefName":"feat/a","isCrossRepository":false,"number":41,"updatedAt":"2026-12-01T09:15:42Z"},{"headRefName":"patch-1","isCrossRepository":true,"number":40,"updatedAt":"2026-11-30T17:02:03Z"}]'
	;;
"pr list --repo acme/broken "*)
	echo 'GraphQL: Could not resolve to a Repository' >&2
	exit 1
	;;
"api repos/acme/widgets/issues/comments/345")
	printf '%s' '{"id":345,"html_url":"https://github.com/acme/widgets/pull/12#issuecomment-345","issue_url":"https://api.github.com/repos/acme/widgets/issues/12","body":"go with a"}'
	;;
"api repos/acme/widgets/pulls/comments/678")
	printf '%s' '{"id":678,"html_url":"https://github.com/acme/widgets/pull/12#discussion_r678","pull_request_url":"https://api.github.com/repos/acme/widgets/pulls/12","path":"docs/design.md","body":"go with a"}'
	;;
"api repos/acme/widgets/issues/comments/999")
	printf '%s' '{"id":999,"issue_url":"https://api.github.com/repos/acme/widgets/issues/"}'
	;;
"pr list --repo acme/garbled "*)
	printf '%s' '<html>rate limited</html>'
	;;
"api repos/acme/widgets/issues/comments/500")
	printf '%s' '<html>rate limited</html>'
	;;
"api repos/acme/widgets/issues/comments/404")
	echo 'gh: Not Found (HTTP 404)' >&2
	exit 1
	;;
*)
	echo "fake gh: unexpected argv: $*" >&2
	exit 3
	;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return argv
}

// dstArgv returns the argv the fake gh last recorded and removes the record; ran is false when gh
// did not run since the previous call.
func dstArgv(t *testing.T, path string) (argv string, ran bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	return strings.Join(strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"), " "), true
}

func TestDecisionSeams_GhOpenPRs(t *testing.T) {
	argvFile := dstFakeGh(t)
	ctx := context.Background()

	t.Run("lists open PRs of the named repository", func(t *testing.T) {
		prs, err := dstRealGhOpenPRs(ctx, "acme/widgets", 7)
		if err != nil {
			t.Fatalf("ghOpenPRs: %v", err)
		}
		if argv, ran := dstArgv(t, argvFile); !ran || argv != dstPRListArgv {
			t.Errorf("gh argv = %q (ran %v), want %q", argv, ran, dstPRListArgv)
		}
		want := []openPR{
			{Number: 41, HeadRefName: "feat/a", UpdatedAt: time.Date(2026, 12, 1, 9, 15, 42, 0, time.UTC)},
			{Number: 40, HeadRefName: "patch-1", UpdatedAt: time.Date(2026, 11, 30, 17, 2, 3, 0, time.UTC), IsCrossRepository: true},
		}
		if len(prs) != len(want) {
			t.Fatalf("prs = %+v, want %+v", prs, want)
		}
		for i := range want {
			got := prs[i]
			if got.Number != want[i].Number || got.HeadRefName != want[i].HeadRefName ||
				!got.UpdatedAt.Equal(want[i].UpdatedAt) || got.IsCrossRepository != want[i].IsCrossRepository {
				t.Errorf("prs[%d] = %+v, want %+v", i, got, want[i])
			}
		}
	})

	t.Run("a non-zero gh exit is an error", func(t *testing.T) {
		prs, err := dstRealGhOpenPRs(ctx, "acme/broken", 7)
		if err == nil || !strings.HasPrefix(err.Error(), "gh pr list --repo acme/broken: ") || prs != nil {
			t.Errorf("ghOpenPRs = %+v, %v; want nil and an error naming gh pr list --repo acme/broken", prs, err)
		}
		if _, ran := dstArgv(t, argvFile); !ran {
			t.Errorf("gh did not run")
		}
	})

	t.Run("an answer that is not JSON is an error", func(t *testing.T) {
		prs, err := dstRealGhOpenPRs(ctx, "acme/garbled", 7)
		if err == nil || !strings.HasPrefix(err.Error(), "parsing gh pr list --repo acme/garbled: ") || prs != nil {
			t.Errorf("ghOpenPRs = %+v, %v; want nil and a parse error", prs, err)
		}
		if _, ran := dstArgv(t, argvFile); !ran {
			t.Errorf("gh did not run")
		}
	})

	t.Run("no repository is an error without running gh", func(t *testing.T) {
		prs, err := dstRealGhOpenPRs(ctx, "", 7)
		if err == nil || err.Error() != "gh pr list: no GitHub repository" || prs != nil {
			t.Errorf("ghOpenPRs = %+v, %v; want nil and \"gh pr list: no GitHub repository\"", prs, err)
		}
		if argv, ran := dstArgv(t, argvFile); ran {
			t.Errorf("gh ran with %q; an empty repository must not reach gh", argv)
		}
	})
}

func TestDecisionSeams_GhCommentPR(t *testing.T) {
	argvFile := dstFakeGh(t)
	ctx := context.Background()

	for _, tc := range []struct {
		name, url, argv string
	}{
		{"issue comment", "https://github.com/acme/widgets/pull/12#issuecomment-345", "api repos/acme/widgets/issues/comments/345"},
		{"review comment", "https://github.com/acme/widgets/pull/12#discussion_r678", "api repos/acme/widgets/pulls/comments/678"},
	} {
		t.Run(tc.name+" resolves to its pull request", func(t *testing.T) {
			n, err := dstRealGhCommentPR(ctx, "acme/widgets", tc.url)
			if err != nil || n != 12 {
				t.Errorf("ghCommentPR(%s) = %d, %v; want 12", tc.url, n, err)
			}
			if argv, ran := dstArgv(t, argvFile); !ran || argv != tc.argv {
				t.Errorf("gh argv = %q (ran %v), want %q", argv, ran, tc.argv)
			}
		})
	}

	for _, tc := range []struct {
		name, repo, url, err string
	}{
		{"non-digit comment id", "acme/widgets", "https://github.com/acme/widgets/pull/12#issuecomment-12a",
			"https://github.com/acme/widgets/pull/12#issuecomment-12a names no pull request comment"},
		{"unknown fragment", "acme/widgets", "https://github.com/acme/widgets/pull/12#pullrequestreview-9",
			"https://github.com/acme/widgets/pull/12#pullrequestreview-9 names no pull request comment"},
		{"no fragment", "acme/widgets", "https://github.com/acme/widgets/pull/12",
			"https://github.com/acme/widgets/pull/12 names no pull request comment"},
		{"no repository", "", "https://github.com/acme/widgets/pull/12#issuecomment-345", "gh api: no GitHub repository"},
	} {
		t.Run(tc.name+" is an error without running gh", func(t *testing.T) {
			n, err := dstRealGhCommentPR(ctx, tc.repo, tc.url)
			if err == nil || err.Error() != tc.err || n != 0 {
				t.Errorf("ghCommentPR = %d, %v; want 0 and %q", n, err, tc.err)
			}
			if argv, ran := dstArgv(t, argvFile); ran {
				t.Errorf("gh ran with %q", argv)
			}
		})
	}

	t.Run("a comment whose url has no numeric tail is an error", func(t *testing.T) {
		n, err := dstRealGhCommentPR(ctx, "acme/widgets", "https://github.com/acme/widgets/pull/12#issuecomment-999")
		const want = "gh api repos/acme/widgets/issues/comments/999 answered no pull request number"
		if err == nil || err.Error() != want || n != 0 {
			t.Errorf("ghCommentPR = %d, %v; want 0 and %q", n, err, want)
		}
		if argv, ran := dstArgv(t, argvFile); !ran || argv != "api repos/acme/widgets/issues/comments/999" {
			t.Errorf("gh argv = %q (ran %v)", argv, ran)
		}
	})

	t.Run("an answer that is not JSON is an error", func(t *testing.T) {
		n, err := dstRealGhCommentPR(ctx, "acme/widgets", "https://github.com/acme/widgets/pull/12#issuecomment-500")
		if err == nil || !strings.HasPrefix(err.Error(), "parsing gh api repos/acme/widgets/issues/comments/500: ") || n != 0 {
			t.Errorf("ghCommentPR = %d, %v; want 0 and a parse error", n, err)
		}
		if _, ran := dstArgv(t, argvFile); !ran {
			t.Errorf("gh did not run")
		}
	})

	t.Run("a non-zero gh exit is an error", func(t *testing.T) {
		n, err := dstRealGhCommentPR(ctx, "acme/widgets", "https://github.com/acme/widgets/pull/12#issuecomment-404")
		if err == nil || !strings.HasPrefix(err.Error(), "gh api repos/acme/widgets/issues/comments/404: ") || n != 0 {
			t.Errorf("ghCommentPR = %d, %v; want 0 and an error naming the gh api path", n, err)
		}
		if _, ran := dstArgv(t, argvFile); !ran {
			t.Errorf("gh did not run")
		}
	})
}

func TestDecisionDeliverCommit_FetchFailure(t *testing.T) {
	const (
		revParse = "rev-parse --verify --end-of-options " + ddcValidSha + "^{commit}"
		fetch    = "fetch --quiet --end-of-options origin " + ddcBranch
	)
	for _, tc := range []struct {
		name   string
		exit   int
		reason string
	}{
		{"git exits non-zero", 128, "fetching origin " + ddcBranch + ": git exited 128"},
		{"git does not run", -1, "fetching origin " + ddcBranch + ": git fetch: signal: killed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := dlSetup(t)
			dp2Seams(t)
			dp2StubDefaultBranch(t, "main")
			id := ddcRaiseDoc(f, "Fetch fails", ddcBranch)
			gitLog := dp2FakeGit(t, func(_ string, args []string) (string, int, error) {
				switch argv := strings.Join(args, " "); argv {
				case revParse:
					return ddcValidSha + "\n", 0, nil
				case fetch:
					// The real decisionGit returns an error with every non-zero exit; commitChecks
					// keeps it only when git did not run (-1).
					if tc.exit == -1 {
						return "", -1, errors.New("git fetch: signal: killed")
					}
					return "", tc.exit, fmt.Errorf("git %s: exit status %d", argv, tc.exit)
				default:
					t.Errorf("unexpected git call after the failed fetch: %q", argv)
					return "", -1, fmt.Errorf("unexpected git %s", argv)
				}
			})

			env := ddcDeliver(t, id, "--commit", ddcValidSha)
			if env.State != decisionStateError || env.Reason != tc.reason || env.ID != "" {
				t.Errorf("envelope = %+v, want state error, reason %q, no id (a failed fetch is a verb error, not a refusal)", env, tc.reason)
			}
			ddcNoEvents(t, f, id)

			out, err := execDecision(t, "", "deliver", id, "--commit", ddcValidSha)
			if err == nil || err.Error() != tc.reason {
				t.Errorf("without --json: err = %v, want %q\n%s", err, tc.reason, out)
			}
			var refusal decisionRefusal
			if errors.As(err, &refusal) {
				t.Errorf("without --json: err %v is a refusal; a failed fetch is a verb error", err)
			}
			ddcNoEvents(t, f, id)

			if got, want := gitLog.argvs(), []string{revParse, fetch, revParse, fetch}; !slices.Equal(got, want) {
				t.Errorf("git calls = %q, want %q", got, want)
			}
		})
	}
}

// dstGetFailStore fails Get for the ids in fail, as a store that cannot read a record would.
type dstGetFailStore struct {
	issuestore.Store
	fail map[string]error
}

func (s *dstGetFailStore) Get(ctx context.Context, id string) (issuestore.Issue, error) {
	if err, ok := s.fail[id]; ok {
		return issuestore.Issue{}, err
	}
	return s.Store.Get(ctx, id)
}

// dstUnaffected requires the sources the failing read does not feed to come out exactly as they
// did before the read started failing.
func dstUnaffected(t *testing.T, before, after dp2IntakeDoc) {
	t.Helper()
	if after.Mail.State != before.Mail.State || !slices.Equal(disMailIDs(after.Mail), disMailIDs(before.Mail)) {
		t.Errorf("mail = %+v, want it unchanged from %+v", after.Mail, before.Mail)
	}
	if after.Branches.State != before.Branches.State || after.Branches.Error != before.Branches.Error || len(after.Branches.Items) != len(before.Branches.Items) {
		t.Errorf("branches = %+v, want it unchanged from %+v", after.Branches, before.Branches)
	}
	if after.PRs.State != decision.SourceStateOK || after.PRs.State != before.PRs.State {
		t.Errorf("prs state = %q (%s), want ok as before", after.PRs.State, after.PRs.Error)
	}
}

func dstStaleError(t *testing.T, raw []byte, doc dp2IntakeDoc, want string) {
	t.Helper()
	if doc.Stale.State != decision.SourceStateError || doc.Stale.Error != want {
		t.Errorf("stale state=%q error=%q, want error %q", doc.Stale.State, doc.Stale.Error, want)
	}
	if got := string(dlRawSub(t, raw, "stale", "items")); got != "[]" {
		t.Errorf("stale.items = %s, want []", got)
	}
}

func TestDecisionIntake_StaleReadError(t *testing.T) {
	errBoom := errors.New("store unavailable")

	t.Run("the answer mail of a delivered decision cannot be read", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		disNoRepo(t)
		disPRList(t)
		run := f.formulaRun("alice", "fable-implement", "")
		id := disRaise(f, decision.KindMail, "Delivered by mail", "alice", run, "", 0)
		f.answer(id, "a")
		mailID := f.mailTo("alice")
		f.deliverMail(id, "alice", mailID)
		m := disMail(f, "supervisor", "alice", "Alice asks")

		_, before := dp2Intake(t, f)
		if before.Stale.State != decision.SourceStateOK {
			t.Fatalf("control: stale state=%q error=%q, want ok", before.Stale.State, before.Stale.Error)
		}
		if !slices.Equal(disMailIDs(before.Mail), []string{m}) {
			t.Fatalf("control: mail items = %v, want [%s]", disMailIDs(before.Mail), m)
		}

		dp2InstallStore(f, &dstGetFailStore{Store: f.store, fail: map[string]error{mailID: errBoom}})
		raw, after := dp2Intake(t, f)

		readErr := fmt.Sprintf("decision %s: reading answer mail %s: %v", id, mailID, errBoom)
		dstStaleError(t, raw, after, readErr)
		dstUnaffected(t, before, after)
		// agents derives to_deliver from the same delivery state, so it cannot be read either.
		if after.Agents.State != decision.SourceStateError || after.Agents.Error != readErr {
			t.Errorf("agents state=%q error=%q, want error %q", after.Agents.State, after.Agents.Error, readErr)
		}
	})

	t.Run("the run of a tenant on a deleted branch cannot be read", func(t *testing.T) {
		f := dlSetup(t)
		dp2Seams(t)
		r := dp2NewRepo(t, f)
		disPRList(t)
		gone := r.branch("feat/gone", nil)
		r.fetch()
		dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: map[string]string{"feat/gone": gone}}))
		id := disRaise(f, decision.KindDoc, "On feat/gone", "supervisor", decision.Run{}, "feat/gone", 0)
		r.worktreeOn("wt-g", "bob", "feat/gone")
		f.tenant("bob", "wt-g", "wt-g")
		bobRun := f.formulaRun("bob", "fable-implement", "wt-g")
		f.close(bobRun.Instance, config.CloseReasonFormulaComplete)
		r.deleteRemote("feat/gone")
		m := disMail(f, "supervisor", "alice", "Alice asks")

		_, before := dp2Intake(t, f)
		if ids := disStaleIDs(before.Stale); before.Stale.State != decision.SourceStateOK || !slices.Equal(ids, []string{id}) {
			t.Fatalf("control: stale state=%q ids=%v, want ok and [%s] (seen, fetched, gone, bob's run ended)", before.Stale.State, ids, id)
		}
		if before.Branches.State != decision.SourceStateOK || !slices.Equal(disMailIDs(before.Mail), []string{m}) {
			t.Fatalf("control: branches state=%q, mail items=%v; want ok and [%s]", before.Branches.State, disMailIDs(before.Mail), m)
		}

		dp2InstallStore(f, &dstGetFailStore{Store: f.store, fail: map[string]error{bobRun.Instance: errBoom}})
		raw, after := dp2Intake(t, f)

		readErr := fmt.Sprintf("decision %s: %v", id, errBoom)
		dstStaleError(t, raw, after, readErr)
		dstUnaffected(t, before, after)
		// agents reads the same branch tenancy for the open decision, so it cannot be read either.
		if after.Agents.State != decision.SourceStateError || after.Agents.Error != readErr {
			t.Errorf("agents state=%q error=%q, want error %q", after.Agents.State, after.Agents.Error, readErr)
		}
	})
}
