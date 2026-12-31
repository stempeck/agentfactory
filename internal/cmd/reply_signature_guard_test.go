package cmd

import (
	"strings"
	"testing"
)

const rsgWantReason = "this posts a reply in a pull-request review thread whose body does not end with the agent signature, " +
	"so it was refused and nothing in this command ran. End the body with the line [agent: solver] on its own last line and run it again."

// rsgAgent is the agent session of design-doc.md:790: a factory with agent solver and AF_ROLE set.
func rsgAgent(t *testing.T) (string, string) {
	t.Helper()
	root, agentDir := rogFactory(t)
	t.Setenv("AF_ROLE", "solver")
	return root, agentDir
}

func rsgWantDeny(t *testing.T, command, out string) {
	t.Helper()
	reason, err := rogDecodeDeny(out)
	if err != nil {
		t.Errorf("%s: %v; want the reply-signature refusal", command, err)
		return
	}
	if reason != rsgWantReason {
		t.Errorf("%s: refusal = %q\nwant %q", command, reason, rsgWantReason)
	}
}

func rsgWantAdmit(t *testing.T, command, out string) {
	t.Helper()
	if strings.Contains(out, `"permissionDecision":"deny"`) {
		t.Errorf("%s: stdout %q is a deny, want the command admitted", command, out)
	}
}

const (
	rsgReplies = "gh api repos/o/r/pulls/1/comments/2/replies"
	rsgSigned  = "'x\n[agent: solver]'"
)

func TestReplySignatureGuard_AcceptanceCriterion(t *testing.T) {
	_, agentDir := rsgAgent(t)
	run := func(command string) string { return rogCore(t, bashPayload(command, agentDir)) }

	rsgWantDeny(t, "unsigned literal reply", run(rsgReplies+" -f body=x"))
	for _, command := range []string{
		rsgReplies + " -f body=" + rsgSigned,
		"gh pr comment 1 -b x",
		rsgReplies + " -F body=@f",
		rsgReplies + " --input f",
		rsgReplies + ` -f body="$X"`,
		rsgReplies + ` -f body="$(cat f)"`,
	} {
		rsgWantAdmit(t, command, run(command))
	}
}

func TestReplySignatureGuard_RefusedRoutesAndForms(t *testing.T) {
	_, agentDir := rsgAgent(t)
	for _, command := range []string{
		"gh api repos/o/r/pulls/1/comments -f body=x -F in_reply_to=2",
		"gh api repos/o/r/pulls/1/comments -F in_reply_to=2 -f body=x",
		"gh api -X POST " + strings.TrimPrefix(rsgReplies, "gh api ") + " -f body=x",
		"gh api https://api.github.com/repos/o/r/pulls/1/comments/2/replies -f body=x",
		"gh api https://ghe.example.com/api/v3/repos/o/r/pulls/1/comments/2/replies -f body=x",
		rsgReplies + " --raw-field body=x",
		rsgReplies + " --raw-field=body=x",
		rsgReplies + " -fbody=x",
		rsgReplies + " --field body=x",
		rsgReplies + " -F body=x",
		rsgReplies + " -f body='[agent: solver]\nmore'",
		rsgReplies + " -f body='done [agent: solver]'",
		rsgReplies + " -f body=" + rsgSigned + " -f body=y",
		"bash -c '" + rsgReplies + " -f body=x'",
		"eval '" + rsgReplies + " -f body=x'",
		"cd x && " + rsgReplies + " -f body=x",
		"env FOO=1 " + rsgReplies + " -f body=x",
		"timeout 30 " + rsgReplies + " -f body=x",
		"/usr/bin/" + rsgReplies + " -f body=x",
		"echo $(" + rsgReplies + " -f body=x)",
		"(" + rsgReplies + " -f body=x)",
		`gh api graphql -f query='mutation{addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:"x"}){comment{id}}}'`,
		`gh api graphql -f query='mutation{addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:"""x"""}){comment{id}}}'`,
		`gh api graphql -f query='mutation($b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:$b}){comment{id}}}' -f b=x`,
		`gh api graphql -f query='mutation{addPullRequestReviewComment(input:{pullRequestReviewId:"R",inReplyTo:"C",body:"x"}){comment{id}}}'`,
	} {
		rsgWantDeny(t, command, rogCore(t, bashPayload(command, agentDir)))
	}
}

func TestReplySignatureGuard_AdmittedForms(t *testing.T) {
	_, agentDir := rsgAgent(t)
	for _, command := range []string{
		rsgReplies + " -f body='x\n[agent: solver]\n\n'",
		rsgReplies + " -f body='x\n[agent: solver]   '",
		rsgReplies + " -f body='x\n[agent: other-role]'",
		rsgReplies + " -f body=@f",
		rsgReplies + " --field body=@-",
		rsgReplies + " -f body=`cat f`",
		rsgReplies + ` -f body=x -f body="$X"`,
		rsgReplies + " --input -",
		"gh api -X POST " + strings.TrimPrefix(rsgReplies, "gh api "),
		"gh api -X GET " + strings.TrimPrefix(rsgReplies, "gh api "),
		"gh api repos/o/r/pulls/1/comments --paginate --jq '.[]'",
		"gh api repos/o/r/pulls/1/comments/2",
		"gh api repos/o/r/pulls/1/comments -f body=x -f commit_id=abc -f path=a.go -F line=1",
		"gh api -X PATCH repos/o/r/pulls/comments/5 -f body=x",
		"gh api repos/o/r/issues/1/comments -f body=x",
		"gh api repos/o/r/pulls/1/reviews --input p.json",
		"gh pr comment 1 --body x",
		`gh api graphql -f query='mutation{addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:"x\n[agent: solver]"}){comment{id}}}'`,
		`gh api graphql -f query='mutation($b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:$b}){comment{id}}}' -f b=` + rsgSigned,
		`gh api graphql -f query='mutation($b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:$b}){comment{id}}}' -f b="$X"`,
		`gh api graphql -f query='mutation{addPullRequestReviewComment(input:{pullRequestReviewId:"R",body:"x",path:"a.go"}){comment{id}}}'`,
		`gh api graphql -f query=@reply.graphql`,
		`gh api graphql -F id=T -f query='mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}'`,
		rsgReplies + " -f body='x",
	} {
		rsgWantAdmit(t, command, rogCore(t, bashPayload(command, agentDir)))
	}
}

func TestReplySignatureGuard_GraphQLBodyIsReadOnlyAsAnArgument(t *testing.T) {
	_, agentDir := rsgAgent(t)
	const (
		reply      = `addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:$body}){comment{id}}`
		inlineX    = `addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:"x"})`
		gqlPrefix  = "gh api graphql -f query='"
		replyInput = gqlPrefix + "mutation{addPullRequestReviewThreadReply(input:{"
	)
	for _, command := range []string{
		`gh api graphql -f query='mutation($thread:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$thread,body:$body}){comment{id}}}' -F thread=T -f body='no signature'`,
		gqlPrefix + "mutation($body:String!){" + reply + "}' -f body=x",
		gqlPrefix + "mutation($body : String!){" + reply + "}' -f body=x",
		gqlPrefix + "mutation($ body:String!){" + reply + "}' -f body=x",
		gqlPrefix + `mutation($body:String!="d"){` + reply + "}' -f body=x",
		gqlPrefix + "mutation(\n  $body: String!\n){" + reply + "}' -f body=x",
		gqlPrefix + `mutation($body:String!){addPullRequestReviewComment(input:{pullRequestReviewId:"R",inReplyTo:"C",body:$body}){comment{id}}}' -f body=x`,
		gqlPrefix + "mutation{" + inlineX + "{comment{body:url}}}'",
		gqlPrefix + `mutation{addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:"fixed the request body: done"}){comment{id}}}'`,
		replyInput + "# body: note\npullRequestReviewThreadId:\"T\",body:\"x\"}){comment{id}}}'",
		replyInput + `pullRequestReviewThreadId:"say \"body: hi\"",body:"x"}){comment{id}}}'`,
		replyInput + `pullRequestReviewThreadId:"""say "body: hi" """,body:"x"}){comment{id}}}'`,
		replyInput + `pullRequestReviewThreadId:"T",body : "x"}){comment{id}}}'`,
		replyInput + `pullRequestReviewThreadId:"T\u{41}",body:"x"}){comment{id}}}'`,
		replyInput + `pullRequestReviewThreadId:"T",body:"\u{78}"}){comment{id}}}'`,
		replyInput + "pullRequestReviewThreadId:\"T\",body\uFEFF:\uFEFF\"x\"}){comment{id}}}'",
		gqlPrefix + `mutation($b:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:"T",body:$ b}){comment{id}}}' -f b=x`,
	} {
		rsgWantDeny(t, command, rogCore(t, bashPayload(command, agentDir)))
	}
	for _, command := range []string{
		`gh api graphql -f query='mutation($thread:ID!,$body:String!){addPullRequestReviewThreadReply(input:{pullRequestReviewThreadId:$thread,body:$body}){comment{id}}}' -F thread=T -f body=` + rsgSigned,
		gqlPrefix + "mutation($body:String!){" + reply + `}' -f body="$X"`,
		gqlPrefix + "mutation($body:String!){" + reply + "}' -F body=@reply.md",
		gqlPrefix + "mutation($body:String!){" + reply + "}'",
	} {
		rsgWantAdmit(t, command, rogCore(t, bashPayload(command, agentDir)))
	}
}

func TestReplySignatureGuard_OnlyInAnAgentSession(t *testing.T) {
	command := rsgReplies + " -f body=x"

	t.Run("no role set", func(t *testing.T) {
		_, agentDir := rogFactory(t)
		rsgWantAdmit(t, command, rogCore(t, bashPayload(command, agentDir)))
	})

	t.Run("a role that cannot form a signature", func(t *testing.T) {
		_, agentDir := rogFactory(t)
		t.Setenv("AF_ROLE", "My_Agent")
		rsgWantAdmit(t, command, rogCore(t, bashPayload(command, agentDir)))
	})

	t.Run("a role set outside every factory", func(t *testing.T) {
		rogFactory(t)
		dir := rogNoFactoryDir(t)
		t.Setenv("AF_ROLE", "solver")
		rsgWantDeny(t, command, rogCore(t, bashPayload(command, dir)))
	})

	t.Run("not a Bash call", func(t *testing.T) {
		_, agentDir := rsgAgent(t)
		rsgWantAdmit(t, "Write", rogCore(t, writePayload("Write", agentDir+"/notes.md", agentDir)))
	})
}

func TestReplySignatureGuard_RemoteonlyRefusalComesFirst(t *testing.T) {
	root, agentDir := rsgAgent(t)
	rogOn(t, root)
	if got := rogCore(t, bashPayload("gh pr create --title t --body b", agentDir)); got != rogWantDeny() {
		t.Errorf("gh pr create with remote-only on = %q, want exactly the remote-only refusal %q", got, rogWantDeny())
	}
	command := rsgReplies + " -f body=x"
	rsgWantDeny(t, command, rogCore(t, bashPayload(command, agentDir)))
}
