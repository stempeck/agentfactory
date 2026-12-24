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
