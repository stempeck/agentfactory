package cmd

import (
	"reflect"
	"testing"
)

type rclRow struct{ tool, cmd, want string }

var rclRefuseRows = []rclRow{
	{"Bash", "gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "gh pr new", remoteonlyRoutePRCreate},
	{"Bash", "gh -R o/r pr create", remoteonlyRoutePRCreate},
	{"Bash", "gh --repo o/r pr create", remoteonlyRoutePRCreate},
	{"Bash", "gh --repo=o/r pr create", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --fill --base main", remoteonlyRoutePRCreate},
	{"Bash", "X=1 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "X=1 Y=2 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "PR=$(gh pr create --fill)", remoteonlyRoutePRCreate},
	{"Bash", "a || gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "if true; then gh pr create; fi", remoteonlyRoutePRCreate},
	{"Bash", "if false; then :; elif true; then gh pr create; else :; fi", remoteonlyRoutePRCreate},
	{"Bash", "if false; then :; else gh pr create; fi", remoteonlyRoutePRCreate},
	{"Bash", "bash -c 'gh pr create'", remoteonlyRoutePRCreate},

	// gh flag decoding: value flags hide nothing (D9), and a false or unparsable bool is not a dry run.
	{"Bash", "gh pr create --title --dry-run", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --body --help", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --dry-run=false", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --help=false", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --dry-run=maybe", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create -- --dry-run", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --frob --dry-run", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --dry-run=0", remoteonlyRoutePRCreate},
	{"Bash", "gh pr revert 1 --dry-run", remoteonlyRoutePRRevert},
	{"Bash", "gh agent-task create --dry-run", remoteonlyRouteAgentTask},
	{"Bash", "gh pr create --title <title>", remoteonlyRoutePRCreate},

	// Prefixes and their options (S:962-963, D7).
	{"Bash", "env gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "env -i X=1 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "env -u NAME gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "env --unset=NAME gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "env --ignore-environment gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "env -- gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "nice -n 10 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "nice --adjustment=5 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "sudo -u x gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout -s KILL 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout -k 5 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout --signal=KILL 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout --kill-after=5 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout --preserve-status 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "timeout --foreground 60 gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "command gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "exec gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "nohup gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "time gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "! gh pr create", remoteonlyRoutePRCreate},

	// Command positions (DD:174-181).
	{"Bash", "true; gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "true & gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "true && gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "echo x | gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "true\ngh pr create", remoteonlyRoutePRCreate},
	{"Bash", "X=`gh pr create`", remoteonlyRoutePRCreate},
	{"Bash", "echo \"$(gh pr create)\"", remoteonlyRoutePRCreate},
	{"Bash", "( gh pr create )", remoteonlyRoutePRCreate},
	{"Bash", "{ gh pr create; }", remoteonlyRoutePRCreate},
	{"Bash", "while true; do gh pr create; done", remoteonlyRoutePRCreate},
	{"Bash", "until false; do gh pr create; done", remoteonlyRoutePRCreate},
	{"Bash", "for x in a; do gh pr create; done", remoteonlyRoutePRCreate},
	{"Bash", "diff <(gh pr create) x", remoteonlyRoutePRCreate},
	{"Bash", "echo x | tee >(gh pr create)", remoteonlyRoutePRCreate},

	// Rescanned strings, to a depth of three (DD:180, D3, D4).
	{"Bash", "sh -c 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", "zsh -c 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", "dash -c 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", "bash -lc 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", "bash -ec 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", "bash -o pipefail -c 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", "eval 'gh pr create'", remoteonlyRoutePRCreate},
	{"Bash", `eval "gh pr create"`, remoteonlyRoutePRCreate},
	{"Bash", `bash -c "bash -c 'gh pr create'"`, remoteonlyRoutePRCreate},
	{"Bash", `bash -c "bash -c \"bash -c 'gh pr create'\""`, remoteonlyRoutePRCreate},

	// The command word after quote removal (S:963-964, D8).
	{"Bash", "/usr/bin/gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "~/bin/gh pr create", remoteonlyRoutePRCreate},
	{"Bash", `\gh pr create`, remoteonlyRoutePRCreate},
	{"Bash", `"gh" pr create`, remoteonlyRoutePRCreate},
	{"Bash", "g''h pr create", remoteonlyRoutePRCreate},
	{"Bash", "$'gh' pr create", remoteonlyRoutePRCreate},
	// Inside double quotes $' is plain text; read as an ANSI-C quote it would swallow the create that follows.
	{"Bash", "echo \"$'\"; gh pr create; echo \"'\"", remoteonlyRoutePRCreate},

	// An undecidable command word skips only its own simple command (D11).
	{"Bash", "$G pr list; gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "$(echo gh) pr list && gh pr create", remoteonlyRoutePRCreate},

	// Shapes the shipped blocks contain (P3 §4 items 1-6, D5, D6).
	{"Bash", "case \"$x\" in *) PR_URL=$(gh pr create --draft) ;; esac", remoteonlyRoutePRCreate},
	{"Bash", "case \"$x\" in a) echo a ;; b|c) echo b ;& *) gh pr create ;; esac", remoteonlyRoutePRCreate},
	{"Bash", "case x in a) echo a ;;& *) gh pr create ;; esac", remoteonlyRoutePRCreate},
	{"Bash", "# it's a comment\ngh pr create", remoteonlyRoutePRCreate},
	{"Bash", "echo \"${x:-$(gh issue view 1)}\"\ngh pr create", remoteonlyRoutePRCreate},
	{"Bash", "echo $(( 1+2 )); gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "[[ $a =~ b ]] && gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "[[ -n $(gh pr create) ]]", remoteonlyRoutePRCreate},
	{"Bash", "cat <<< \"x\"; gh pr create", remoteonlyRoutePRCreate},
	{"Bash", "cat <<'GATE'\nit's only text\nGATE\ngh pr create", remoteonlyRoutePRCreate},
	{"Bash", "cat <<'EOF'\nuse ` once\nEOF\ngh pr create", remoteonlyRoutePRCreate},
	{"Bash", "cat <<EOF\n$(gh pr create)\nEOF", remoteonlyRoutePRCreate},
	{"Bash", "cat <<EOF\n`gh pr create`\nEOF", remoteonlyRoutePRCreate},
	{"Bash", "cat <<-EOF\n\tit's text\n\tEOF\ngh pr create", remoteonlyRoutePRCreate},
	{"Bash", "cat <<EOF && gh pr create\nbody\nEOF", remoteonlyRoutePRCreate},
	{"Bash", "gh pr \\\ncreate", remoteonlyRoutePRCreate},
	{"Bash", "gh pr create --title t \\\n  --body b", remoteonlyRoutePRCreate},
	{"Bash", "echo a\\;b; gh pr create", remoteonlyRoutePRCreate},

	{"Bash", "gh pr revert 1", remoteonlyRoutePRRevert},
	{"Bash", "gh -R o/r pr revert 1", remoteonlyRoutePRRevert},

	{"Bash", "gh agent-task create", remoteonlyRouteAgentTask},
	{"Bash", "gh agent-tasks create", remoteonlyRouteAgentTask},
	{"Bash", "gh agent create", remoteonlyRouteAgentTask},
	{"Bash", "gh agents create", remoteonlyRouteAgentTask},

	{"Bash", "gh api repos/o/r/pulls -f title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api /repos/o/r/pulls -f title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls?x=1 -f title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls/ -f title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/{owner}/{repo}/pulls -f title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api -X POST repos/o/r/pulls", remoteonlyRouteAPIPulls},
	{"Bash", "gh api -X post repos/o/r/pulls", remoteonlyRouteAPIPulls},
	{"Bash", "gh api -XPOST repos/o/r/pulls", remoteonlyRouteAPIPulls},
	{"Bash", "gh api --method=POST repos/o/r/pulls", remoteonlyRouteAPIPulls},
	{"Bash", "gh api --method POST repos/o/r/pulls", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls -F draft=true", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls --field title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls --raw-field title=t", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls --input f", remoteonlyRouteAPIPulls},
	{"Bash", "gh api repos/o/r/pulls -ftitle=t", remoteonlyRouteAPIPulls},
	// gh sends an absolute endpoint as written, so a full URL to the collection creates on any host.
	{"Bash", "gh api https://api.github.com/repos/o/r/pulls -f title=t -f head=b -f base=main", remoteonlyRouteAPIPulls},
	{"Bash", "gh api https://ghe.example.com/api/v3/repos/o/r/pulls -f title=t -f head=b -f base=main", remoteonlyRouteAPIPulls},
	{"Bash", "gh api http://ghe.example.com/repos/o/r/pulls --method POST -f title=t", remoteonlyRouteAPIPulls},

	{"Bash", "gh api graphql -f query='mutation { createPullRequest(input:{}) { clientMutationId } }'", remoteonlyRouteGraphQLCreate},
	{"Bash", "gh api graphql -f query='mutation { revertPullRequest(input:{}) { clientMutationId } }'", remoteonlyRouteGraphQLCreate},
	{"Bash", "gh api /graphql --raw-field query='mutation { createPullRequest(input:{}) { clientMutationId } }'", remoteonlyRouteGraphQLCreate},

	{"mcp__github__create_pull_request", "", remoteonlyRouteMCPCreate},
	{"mcp__gh__create_pull_request", `{"title":"t"}`, remoteonlyRouteMCPCreate},
	{"mcp__create_pull_request", "", remoteonlyRouteMCPCreate},
}

var rclAdmitRows = []rclRow{
	// DD:762 forms.
	{"Bash", "gh pr create --help", ""},
	{"Bash", "gh pr create --dry-run", ""},
	{"Bash", `gh pr comment 1 --body "run gh pr create"`, ""},
	{"Bash", "gh pr review 1", ""},
	{"Bash", "gh pr edit 1", ""},
	{"Bash", "gh pr ready 1", ""},
	{"Bash", "gh pr merge 1", ""},
	{"Bash", "gh pr close 1", ""},
	{"Bash", "gh pr reopen 1", ""},
	{"Bash", "gh api repos/o/r/pulls/1/reviews --input f", ""},
	{"Bash", "gh api repos/o/r/pulls", ""},
	{"Bash", "git push", ""},
	{"Bash", "grep -n 'gh pr create' f", ""},
	{"Bash", `af mail send supervisor -s "HELP: gh pr create printed no PR URL" -m "no PR to self-check"`, ""},
	{"Bash", `af mail send x -s "ESCALATE: PR creation failed" -m "gh pr create did not return a URL: $PR_URL $PR_ERR"`, ""},
	{"Bash", `[ -n "$PR_NUM" ] || { af mail send x -m "gh pr create returned no PR number"; exit 1; }`, ""},

	// The help and dry-run decoding (S:965-967, D9).
	{"Bash", "gh pr create -h", ""},
	{"Bash", "gh pr create --help=true", ""},
	{"Bash", "gh pr create --dry-run=true", ""},
	{"Bash", "gh pr create --dry-run=1", ""},
	{"Bash", "gh pr create --title t --dry-run", ""},
	{"Bash", "gh -R o/r pr create --dry-run", ""},
	{"Bash", "gh pr revert 1 --help", ""},
	{"Bash", "gh agent-task create --help", ""},

	{"Bash", "gh pr checkout 1", ""},
	{"Bash", "gh pr view 1", ""},
	{"Bash", "gh pr list", ""},
	{"Bash", "gh pr diff 1", ""},
	{"Bash", "gh pr checks 1", ""},
	{"Bash", "gh pr lock 1", ""},
	{"Bash", "gh pr comment <existing-pr-number>", ""},
	{"Bash", "gh issue create --title t", ""},
	{"Bash", "gh repo view", ""},

	{"Bash", "gh api repos/o/r/pulls/1/comments -f body=b -F line=3", ""},
	{"Bash", "gh api -X PATCH repos/o/r/pulls/comments/1 -f body=x", ""},
	{"Bash", "gh api --method GET -f x=y repos/o/r/pulls", ""},
	{"Bash", "gh api repos/o/r/issues -f title=t", ""},
	{"Bash", "gh api repos/o/r/pulls/1/merge -X PUT", ""},
	{"Bash", "gh api https://api.github.com/repos/o/r/pulls", ""},
	{"Bash", "gh api https://api.github.com/repos/o/r/pulls/1/comments -f body=x", ""},
	// gh puts its own prefix in front of a relative endpoint, so this api/v3/ is part of a path that is not the collection.
	{"Bash", "gh api api/v3/repos/o/r/pulls -f title=t", ""},
	{"Bash", "gh api graphql -f query='mutation { resolveReviewThread(input:{threadId:\"x\"}) { thread { id } } }'", ""},
	{"Bash", "gh api graphql -f query=@q.graphql", ""},
	// The guard reads a file's name, never its contents, so a query from a file stays an uncovered route (ADR-031)
	// even when the name spells the mutation.
	{"Bash", "gh api graphql -F query=@createPullRequest.graphql", ""},
	{"Bash", "gh api graphql --input q.json", ""},
	{"Bash", "gh api graphql -f query='mutation { createpullrequest(input:{}) { clientMutationId } }'", ""},

	// Mentions that are not invocations.
	{"Bash", `echo "gh pr create"`, ""},
	{"Bash", "echo gh pr create", ""},
	{"Bash", "printf '%s\\n' 'gh pr create'", ""},
	{"Bash", "cat <<'EOF'\ngh pr create\nEOF", ""},
	{"Bash", "cat <<\"EOF\"\ngh pr create\nEOF", ""},
	{"Bash", "cat <<\\EOF\ngh pr create\nEOF", ""},
	// A quoted delimiter keeps the body from expanding; its unquoted twin is a refuse row.
	{"Bash", "cat <<'EOF'\n$(gh pr create)\nEOF", ""},
	{"Bash", "# don't run gh pr create", ""},
	{"Bash", "true # gh pr create", ""},
	{"Bash", "git commit -m \"$(cat <<'EOF'\nfeat: add the guard\n\nIt's done; gh pr create is not run here.\nEOF\n)\"", ""},
	{"Bash", "command -v gh", ""},
	{"Bash", "command -V gh", ""},
	{"Bash", "GH pr create", ""},
	{"Bash", "ghx pr create", ""},

	// Undecidable command words admit with no record (DD:192, D4, D7, D8).
	{"Bash", "$G pr create", ""},
	{"Bash", `"$G" pr create`, ""},
	{"Bash", `eval "$cmd"`, ""},
	{"Bash", "$(echo gh) pr create", ""},
	// The text after the last slash is gh, but a non-literal command word is an uncovered route (ADR-031)
	// whatever it names.
	{"Bash", "$HOME/bin/gh pr create", ""},
	{"Bash", "g[h] pr create", ""},
	{"Bash", "gh* pr create", ""},
	{"Bash", `bash -c "$CMD"`, ""},
	{"Bash", "env -S 'gh pr create'", ""},
	{"Bash", "echo | xargs gh pr create", ""},
	// Another program runs this create, not the shell, so no command position holds it: an uncovered route.
	{"Bash", `find . -exec gh pr create --fill \;`, ""},

	// Tool names: only Bash is lexed and only the exact MCP suffix refuses.
	{"BashOutput", "gh pr create", ""},
	{"bash", "gh pr create", ""},
	{"Read", "gh pr create", ""},
	{"mcp__github__create_pull_request_review", "", ""},
	{"github__create_pull_request", "", ""},
	{"mcp__github__list_pull_requests", "", ""},
}

func TestRemoteonlyClassify_RefusesCreationRoutes(t *testing.T) {
	ids := map[string]string{
		remoteonlyRoutePRCreate:      "pr-create",
		remoteonlyRoutePRRevert:      "pr-revert",
		remoteonlyRouteAgentTask:     "agent-task",
		remoteonlyRouteAPIPulls:      "api-pulls",
		remoteonlyRouteGraphQLCreate: "graphql-create",
		remoteonlyRouteMCPCreate:     "mcp-create",
	}
	for got, want := range ids {
		if got != want {
			t.Errorf("route id %q, want %q: the refusal record's route set is closed", got, want)
		}
	}
	covered := map[string]bool{}
	for _, r := range rclRefuseRows {
		covered[r.want] = true
		route, err := classifyRemoteonly(r.tool, r.cmd)
		if route != r.want || err != nil {
			t.Errorf("classifyRemoteonly(%q, %q) = (%q, %v), want (%q, nil)", r.tool, r.cmd, route, err, r.want)
		}
	}
	if len(covered) != len(ids) {
		t.Errorf("refuse table covers %d routes, want all %d", len(covered), len(ids))
	}
}

func TestRemoteonlyClassify_AdmitsEverythingElse(t *testing.T) {
	for _, r := range rclAdmitRows {
		route, err := classifyRemoteonly(r.tool, r.cmd)
		if route != "" || err != nil {
			t.Errorf("classifyRemoteonly(%q, %q) = (%q, %v), want (\"\", nil)", r.tool, r.cmd, route, err)
		}
	}
}

// D1: a lexer failure reports no route even when a refusable invocation came first, so the
// hook's contract stays "error means admit and record guard-error". Each broken form has a closed twin
// that must lex cleanly, so the error is pinned to the defect and a lexer that errors on everything fails.
func TestRemoteonlyClassify_LexerFailuresReturnAnError(t *testing.T) {
	for _, c := range []struct{ broken, closed, closedRoute string }{
		{"gh pr create 'oops", "gh pr create 'oops'", remoteonlyRoutePRCreate},
		{`gh pr create "oops`, `gh pr create "oops"`, remoteonlyRoutePRCreate},
		{"X=$(gh pr create", "X=$(gh pr create)", remoteonlyRoutePRCreate},
		{"X=`gh pr create", "X=`gh pr create`", remoteonlyRoutePRCreate},
		// A fourth rescan is past the depth limit: an error is recorded, a silent admit is not (D4).
		{`bash -c "bash -c \"bash -c \\\"bash -c 'gh pr create'\\\"\""`, `bash -c "bash -c \"bash -c 'gh pr create'\""`, remoteonlyRoutePRCreate},
		{"echo 'unbalanced", "echo 'unbalanced'", ""},
		{"gh pr create; echo 'oops", "gh pr create; echo 'oops'", remoteonlyRoutePRCreate},
		{"cat <<EOF\nbody that never ends", "cat <<EOF\nbody that never ends\nEOF", ""},
	} {
		if route, err := classifyRemoteonly("Bash", c.broken); err == nil || route != "" {
			t.Errorf("classifyRemoteonly(\"Bash\", %q) = (%q, %v), want (\"\", error)", c.broken, route, err)
		}
		if route, err := classifyRemoteonly("Bash", c.closed); err != nil || route != c.closedRoute {
			t.Errorf("closed twin classifyRemoteonly(\"Bash\", %q) = (%q, %v), want (%q, nil)", c.closed, route, err, c.closedRoute)
		}
	}
}

func TestRemoteonlyFencedBlocks_EveryInfoStringDedented(t *testing.T) {
	cases := []struct {
		name, desc string
		want       []string
	}{
		{"bash", "Run:\n```bash\ngh pr create\n```\nDone.", []string{"gh pr create"}},
		{"sh", "```sh\necho a\necho b\n```", []string{"echo a\necho b"}},
		{"no info string", "```\ngh pr create\n```", []string{"gh pr create"}},
		{"non-shell info string", "```text\ngh pr create\n```\n```toml\nx = 1\n```", []string{"gh pr create", "x = 1"}},
		{"info string with trailing words", "```bash title=x\necho a\n```", []string{"echo a"}},
		{"prose outside fences is not returned", "Use `gh pr create` here.\n```bash\necho a\n```\nthen gh pr create", []string{"echo a"}},
		{"indented opener dedents its body", "1. Step:\n   ```bash\n   cat <<'EOF'\n     kept two\n   EOF\n ragged\n   ```", []string{"cat <<'EOF'\n  kept two\nEOF\nragged"}},
		{"closer needs at least the opener's ticks", "````bash\n```\nx\n````", []string{"```\nx"}},
		{"longer closer closes", "```bash\nx\n`````", []string{"x"}},
		{"unclosed fence runs to the end", "```bash\na\nb", []string{"a\nb"}},
		{"tilde fence", "~~~bash\ngh pr create\n~~~", []string{"gh pr create"}},
		{"no fence", "plain gh pr create", nil},
	}
	for _, c := range cases {
		got := remoteonlyFencedBlocks(c.desc)
		if len(got) == 0 && len(c.want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: remoteonlyFencedBlocks(%q) = %q, want %q", c.name, c.desc, got, c.want)
		}
	}
}
