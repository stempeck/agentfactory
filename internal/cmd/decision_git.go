package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
)

const decisionExecTimeout = 30 * time.Second

type openPR struct {
	Number            int       `json:"number"`
	HeadRefName       string    `json:"headRefName"`
	UpdatedAt         time.Time `json:"updatedAt"`
	IsCrossRepository bool      `json:"isCrossRepository"`
}

// decisionGit is the one way the decision verbs run git. It returns stdout untrimmed because
// callers parse NUL-separated and byte-exact output, and it returns the exit code because
// callers must tell exit 1 from exit 128. exit is -1 when git did not run or timed out; err is
// non-nil whenever exit is not 0.
var decisionGit = func(ctx context.Context, dir string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(ctx, decisionExecTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = decisionGitEnv()
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0, nil
	case ctx.Err() != nil:
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), ctx.Err())
	case errors.As(err, &exitErr) && exitErr.ExitCode() > 0:
		return string(out), exitErr.ExitCode(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	default:
		return "", -1, fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
}

// decisionGitEnv drops the variables that would repoint git at another repository than dir.
func decisionGitEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		if !slices.ContainsFunc(gitOutScrubbedEnv, func(k string) bool { return strings.HasPrefix(kv, k+"=") }) {
			env = append(env, kv)
		}
	}
	return env
}

// ghOpenPRs names the repository with --repo rather than a working directory, so the listing
// and the per-item state check (ghItemState) cannot answer for two different repositories.
var ghOpenPRs = func(ctx context.Context, repo string, limit int) ([]openPR, error) {
	if repo == "" {
		return nil, errors.New("gh pr list: no GitHub repository")
	}
	ctx, cancel := context.WithTimeout(ctx, decisionExecTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "pr", "list",
		"--repo", repo,
		"--state", "open",
		"--limit", strconv.Itoa(limit),
		"--json", "number,headRefName,updatedAt,isCrossRepository",
	).Output()
	if err != nil {
		return nil, fmt.Errorf("gh pr list --repo %s: %w", repo, err)
	}
	var prs []openPR
	if err := json.Unmarshal(out, &prs); err != nil {
		return nil, fmt.Errorf("parsing gh pr list --repo %s: %w", repo, err)
	}
	return prs, nil
}

const prDiscussionGraphQL = `query($owner:String!,$repo:String!,$number:Int!){repository(owner:$owner,name:$repo){pullRequest(number:$number){` +
	`state ` +
	`reviewThreads(first:100){pageInfo{hasNextPage} nodes{id isResolved comments(first:50){pageInfo{hasNextPage} ` +
	`nodes{databaseId url createdAt viewerDidAuthor author{__typename} replyTo{databaseId} body}}}} ` +
	`comments(first:100){pageInfo{hasNextPage} nodes{databaseId url createdAt viewerDidAuthor author{__typename} body}}}}}`

type prThread struct {
	NodeID   string
	Resolved bool
	Comments []decision.Comment
}

type prDiscussion struct {
	State    string // lower-cased: open, merged, closed
	Threads  []prThread
	TopLevel []decision.Comment
}

var errPRDiscussionTruncated = errors.New("the discussion has more than one page, so it is not read")

var ghPRDiscussion = func(ctx context.Context, repo string, pr int) (prDiscussion, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return prDiscussion{}, errors.New("gh api graphql: no GitHub repository")
	}
	ctx, cancel := context.WithTimeout(ctx, decisionExecTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", "graphql",
		"-f", "query="+prDiscussionGraphQL,
		"-F", "owner="+owner, "-F", "repo="+name, "-F", fmt.Sprintf("number=%d", pr),
	).Output()
	if err != nil {
		return prDiscussion{}, fmt.Errorf("gh api graphql (pull request #%d): %w", pr, err)
	}
	d, err := parsePRDiscussion(out)
	if err != nil {
		return prDiscussion{}, fmt.Errorf("pull request #%d: %w", pr, err)
	}
	return d, nil
}

// parsePRDiscussion treats a partial answer as no answer: a candidate computed over part of a
// thread could skip the earliest reply. A comment without an id or a URL is a partial answer too.
func parsePRDiscussion(out []byte) (prDiscussion, error) {
	type page struct {
		HasNextPage bool `json:"hasNextPage"`
	}
	type comment struct {
		DatabaseID      int64  `json:"databaseId"`
		URL             string `json:"url"`
		CreatedAt       string `json:"createdAt"`
		ViewerDidAuthor bool   `json:"viewerDidAuthor"`
		Author          *struct {
			Typename string `json:"__typename"`
		} `json:"author"`
		ReplyTo *struct {
			DatabaseID int64 `json:"databaseId"`
		} `json:"replyTo"`
		Body string `json:"body"`
	}
	type comments struct {
		PageInfo page      `json:"pageInfo"`
		Nodes    []comment `json:"nodes"`
	}
	var resp struct {
		Data struct {
			Repository struct {
				PullRequest *struct {
					State         string `json:"state"`
					ReviewThreads struct {
						PageInfo page `json:"pageInfo"`
						Nodes    []struct {
							ID         string   `json:"id"`
							IsResolved bool     `json:"isResolved"`
							Comments   comments `json:"comments"`
						} `json:"nodes"`
					} `json:"reviewThreads"`
					Comments comments `json:"comments"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return prDiscussion{}, err
	}
	if len(resp.Errors) > 0 {
		return prDiscussion{}, fmt.Errorf("GraphQL: %s", resp.Errors[0].Message)
	}
	pr := resp.Data.Repository.PullRequest
	if pr == nil {
		return prDiscussion{}, errors.New("GraphQL answered no pull request")
	}
	if pr.ReviewThreads.PageInfo.HasNextPage || pr.Comments.PageInfo.HasNextPage {
		return prDiscussion{}, errPRDiscussionTruncated
	}
	conv := func(c comment) (decision.Comment, error) {
		if c.DatabaseID <= 0 || c.URL == "" {
			return decision.Comment{}, fmt.Errorf("a comment has no id or no URL (id %d, url %q)", c.DatabaseID, c.URL)
		}
		at, err := time.Parse(time.RFC3339, c.CreatedAt)
		if err != nil {
			return decision.Comment{}, fmt.Errorf("comment %d: createdAt %q: %w", c.DatabaseID, c.CreatedAt, err)
		}
		rc := decision.Comment{ID: c.DatabaseID, URL: c.URL, CreatedAt: at, ViewerDidAuthor: c.ViewerDidAuthor, Body: c.Body}
		if c.Author != nil {
			rc.AuthorType = c.Author.Typename
		}
		if c.ReplyTo != nil {
			rc.ReplyTo = c.ReplyTo.DatabaseID
		}
		return rc, nil
	}
	d := prDiscussion{State: strings.ToLower(pr.State)}
	for _, t := range pr.ReviewThreads.Nodes {
		if t.Comments.PageInfo.HasNextPage {
			return prDiscussion{}, errPRDiscussionTruncated
		}
		th := prThread{NodeID: t.ID, Resolved: t.IsResolved}
		for _, c := range t.Comments.Nodes {
			rc, err := conv(c)
			if err != nil {
				return prDiscussion{}, err
			}
			th.Comments = append(th.Comments, rc)
		}
		d.Threads = append(d.Threads, th)
	}
	for _, c := range pr.Comments.Nodes {
		rc, err := conv(c)
		if err != nil {
			return prDiscussion{}, err
		}
		d.TopLevel = append(d.TopLevel, rc)
	}
	return d, nil
}

var ghCommentPR = func(ctx context.Context, repo, url string) (int, error) {
	if repo == "" {
		return 0, errors.New("gh api: no GitHub repository")
	}
	_, fragment, _ := strings.Cut(url, "#")
	var endpoint, id string
	var pulls bool
	switch {
	case strings.HasPrefix(fragment, "issuecomment-"):
		id = strings.TrimPrefix(fragment, "issuecomment-")
		endpoint = "repos/%s/issues/comments/%s"
	case strings.HasPrefix(fragment, "discussion_r"):
		id = strings.TrimPrefix(fragment, "discussion_r")
		endpoint, pulls = "repos/%s/pulls/comments/%s", true
	default:
		return 0, fmt.Errorf("%s names no pull request comment", url)
	}
	if !decisionAllDigits(id) {
		return 0, fmt.Errorf("%s names no pull request comment", url)
	}
	path := fmt.Sprintf(endpoint, repo, id)
	ctx, cancel := context.WithTimeout(ctx, decisionExecTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "gh", "api", path).Output()
	if err != nil {
		return 0, fmt.Errorf("gh api %s: %w", path, err)
	}
	var comment struct {
		IssueURL       string `json:"issue_url"`
		PullRequestURL string `json:"pull_request_url"`
	}
	if err := json.Unmarshal(out, &comment); err != nil {
		return 0, fmt.Errorf("parsing gh api %s: %w", path, err)
	}
	owner := comment.IssueURL
	if pulls {
		owner = comment.PullRequestURL
	}
	num := owner[strings.LastIndex(owner, "/")+1:]
	n, err := strconv.Atoi(num)
	if !decisionAllDigits(num) || err != nil || n <= 0 {
		return 0, fmt.Errorf("gh api %s answered no pull request number", path)
	}
	return n, nil
}

func decisionAllDigits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

// decisionBranchNameOK refuses a name before git sees it when the allowlist already rules it
// out, so a hostile name never reaches a git argument list.
func decisionBranchNameOK(name string) bool {
	if !isValidBranchName(name) || strings.Contains(name, "..") || strings.Contains(name, "@{") {
		return false
	}
	_, exit, _ := decisionGit(context.Background(), "", "check-ref-format", "--branch", name)
	return exit == 0
}
