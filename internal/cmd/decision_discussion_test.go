//go:build !integration

package cmd

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const ddsCapture = "internal/cmd/testdata/decision-discussion/pr877.json"

// ddsFakeGh answers the discussion query by prefix with the recorded PR #877 response, and the two review
// comment reads track's confirmation needs: a 404 GitHub reports as not found, and a 503 that is an outage.
func ddsFakeGh(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if !tempDirAllowsExec(t, dir) {
		t.Skip("temp dir does not allow exec; run with TMPDIR on an exec-allowing filesystem")
	}
	argv := filepath.Join(dir, "argv")
	capture := filepath.Join(moduleRoot(t), filepath.FromSlash(ddsCapture))
	script := `#!/bin/sh
printf '%s\n' "$@" > '` + argv + `'
case "$*" in
"api graphql "*"-F owner=acme -F repo=broken "*)
	echo 'gh: Could not resolve to a Repository with the name acme/broken.' >&2
	exit 1
	;;
"api graphql "*)
	cat '` + capture + `'
	;;
"api repos/acme/widgets/pulls/comments/404")
	echo 'gh: Not Found (HTTP 404)' >&2
	exit 1
	;;
"api repos/acme/widgets/pulls/comments/503")
	echo 'gh: HTTP 503' >&2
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

func TestParsePRDiscussion(t *testing.T) {
	t.Run("recorded response", func(t *testing.T) {
		out, err := os.ReadFile(filepath.Join(moduleRoot(t), filepath.FromSlash(ddsCapture)))
		if err != nil {
			t.Fatalf("reading the recorded response: %v", err)
		}
		d, err := parsePRDiscussion(out)
		if err != nil {
			t.Fatalf("parsePRDiscussion(recorded PR #877) = %v, want it read", err)
		}
		if d.State != "merged" {
			t.Errorf("state = %q, want merged (GitHub's MERGED, lower-cased)", d.State)
		}
		if len(d.Threads) < 13 {
			t.Errorf("threads = %d, want at least the 13 of the probe", len(d.Threads))
		}
		found := false
		for _, th := range d.Threads {
			for _, c := range th.Comments {
				if c.ID == dseF5Root {
					found = true
					if c.ReplyTo != 0 || c.URL != dseURL(dseF5Root) || c.CreatedAt.IsZero() {
						t.Errorf("thread root %d = %+v, want no replyTo, its URL and its createdAt", dseF5Root, c)
					}
				}
			}
		}
		if !found {
			t.Errorf("comment %d (above 2^31) is not in the read: ids must be kept as int64", dseF5Root)
		}
	})

	t.Run("replyTo only on thread comments", func(t *testing.T) {
		d, err := parsePRDiscussion(dseWire(t, dseWireOpts{}))
		if err != nil {
			t.Fatalf("parsePRDiscussion = %v, want it read", err)
		}
		if d.State != "open" || len(d.Threads) != 1 || len(d.Threads[0].Comments) != 2 || len(d.TopLevel) != 1 {
			t.Fatalf("read %+v, want an open pull request with one two-comment thread and one top-level comment", d)
		}
		th := d.Threads[0]
		if th.NodeID != "PRRT_root" || th.Resolved {
			t.Errorf("thread = %q resolved %v, want PRRT_root unresolved", th.NodeID, th.Resolved)
		}
		root, reply, top := th.Comments[0], th.Comments[1], d.TopLevel[0]
		if root.ID != 101 || root.ReplyTo != 0 {
			t.Errorf("thread root = id %d replyTo %d, want 101 and 0", root.ID, root.ReplyTo)
		}
		if reply.ID != 102 || reply.ReplyTo != 101 || reply.Body != "Go with a." || reply.ViewerDidAuthor ||
			reply.URL != "https://github.com/acme/widgets/pull/877#discussion_r102" || reply.CreatedAt.UTC().Format("2006-01-02T15:04:05Z") != "2026-12-23T15:02:27Z" {
			t.Errorf("reply = %+v, want 102 replying to 101 with its body, URL and createdAt", reply)
		}
		if top.ID != 301 || top.ReplyTo != 0 {
			t.Errorf("top-level comment = id %d replyTo %d, want 301 and 0", top.ID, top.ReplyTo)
		}
	})

	t.Run("null author", func(t *testing.T) {
		d, err := parsePRDiscussion(dseWire(t, dseWireOpts{replyAuthor: "null"}))
		if err != nil {
			t.Fatalf("parsePRDiscussion with a deleted author = %v, want it read", err)
		}
		if got := d.Threads[0].Comments[1].AuthorType; got != "" {
			t.Errorf("a null author reads as author type %q, want none: a deleted account is not a bot", got)
		}
	})

	t.Run("Bot author", func(t *testing.T) {
		d, err := parsePRDiscussion(dseWire(t, dseWireOpts{replyAuthor: "Bot"}))
		if err != nil {
			t.Fatalf("parsePRDiscussion = %v, want it read", err)
		}
		if got := d.Threads[0].Comments[1].AuthorType; got != "Bot" {
			t.Errorf("author type = %q, want Bot", got)
		}
	})

	t.Run("errors array is unread", func(t *testing.T) {
		if _, err := parsePRDiscussion(dseWire(t, dseWireOpts{})); err != nil {
			t.Fatalf("the same response without errors = %v, want it read", err)
		}
		d, err := parsePRDiscussion(dseWire(t, dseWireOpts{errors: []string{"Could not resolve to a PullRequest with the number of 877."}}))
		if err == nil || !strings.Contains(err.Error(), "Could not resolve to a PullRequest with the number of 877.") {
			t.Errorf("parsePRDiscussion with an errors array = %v, want an error carrying GitHub's message", err)
		}
		if d.State != "" || d.Threads != nil || d.TopLevel != nil {
			t.Errorf("an errors array still produced %+v, want nothing read", d)
		}
	})

	for _, row := range []struct {
		name string
		opts dseWireOpts
	}{
		{"hasNextPage reviewThreads", dseWireOpts{threadsNext: true}},
		{"hasNextPage thread comments", dseWireOpts{threadCommentsNext: true}},
		{"hasNextPage top-level comments", dseWireOpts{topLevelNext: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			d, err := parsePRDiscussion(dseWire(t, row.opts))
			if !errors.Is(err, errPRDiscussionTruncated) {
				t.Errorf("parsePRDiscussion with a further page = %v, want errPRDiscussionTruncated: a partial thread can skip its earliest reply", err)
			}
			if d.State != "" || d.Threads != nil || d.TopLevel != nil {
				t.Errorf("a truncated read still produced %+v, want nothing read", d)
			}
		})
	}

	t.Run("no pullRequest is unread", func(t *testing.T) {
		if _, err := parsePRDiscussion(dseWire(t, dseWireOpts{})); err != nil {
			t.Fatalf("the same response with its pull request = %v, want it read", err)
		}
		_, err := parsePRDiscussion(dseWire(t, dseWireOpts{noPR: true}))
		if err == nil || errors.Is(err, errPRDiscussionTruncated) {
			t.Errorf("parsePRDiscussion with pullRequest null = %v, want an error that is not truncation", err)
		}
	})
}

func TestDecisionSeams_GhPRDiscussion(t *testing.T) {
	argv := ddsFakeGh(t)

	d, err := dstRealGhPRDiscussion(t.Context(), "acme/widgets", 877)
	if err != nil {
		t.Fatalf("ghPRDiscussion(acme/widgets, 877) = %v, want the recorded response read", err)
	}
	if d.State != "merged" || len(d.Threads) < 13 {
		t.Errorf("read state %q with %d threads, want merged and at least 13", d.State, len(d.Threads))
	}
	b, err := os.ReadFile(argv)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	want := []string{"api", "graphql", "-f", "query=" + prDiscussionGraphQL, "-F", "owner=acme", "-F", "repo=widgets", "-F", "number=877"}
	if !slices.Equal(got, want) {
		t.Errorf("gh argv (one argument per line) =\n%q\nwant\n%q\n(a query with a newline would split across lines)", got, want)
	}

	if _, err := dstRealGhPRDiscussion(t.Context(), "acme/broken", 877); err == nil {
		t.Error("ghPRDiscussion over a gh exit 1 = nil error, want the read to fail")
	}
	if _, err := dstRealGhPRDiscussion(t.Context(), "", 877); err == nil {
		t.Error("ghPRDiscussion with no repository = nil error, want a refusal before any exec")
	}
}

func TestDecisionTrack_ThreadIDNotFoundIsRefused(t *testing.T) {
	setup := func(t *testing.T) *dlFix {
		t.Helper()
		ddsFakeGh(t)
		f := dlSetup(t)
		dp2Seams(t)
		ghCommentPR = dstRealGhCommentPR
		dvAsSupervisor(t, f.root, f.fake, 1)
		return f
	}

	t.Run("HTTP 404 refuses", func(t *testing.T) {
		f := setup(t)
		out, err := execDecision(t, dtrInput(t, dtrQuestion, "404", 0), "track")
		want := "thread_id 404 is not a review comment on acme/widgets pull request #808"
		if err == nil || err.Error() != want {
			t.Errorf("track with thread_id 404 = %q, %v; want the refusal %q (DX-7: GitHub says it is not a comment)", out, err, want)
		}
		if n := len(dvRoots(t, f.store)); n != 0 {
			t.Errorf("a refused track left %d decision root(s), want none", n)
		}
	})

	t.Run("HTTP 503 is unconfirmed", func(t *testing.T) {
		f := setup(t)
		out, err := execDecision(t, dtrInput(t, dtrQuestion, "503", 0), "track")
		if err != nil {
			t.Fatalf("track with thread_id 503: %v\n%s", err, out)
		}
		lines := dvLines(out)
		if len(lines) != 2 || lines[1] != "link unconfirmed" {
			t.Fatalf("track printed %q, want the id then link unconfirmed: an outage is not a refusal", lines)
		}
		iss, err := f.store.Get(t.Context(), lines[0])
		if err != nil {
			t.Fatal(err)
		}
		if !dvHasLabel(iss.Labels, dtrPRLabel) {
			t.Errorf("root labels = %v, want %s", iss.Labels, dtrPRLabel)
		}
	})
}
