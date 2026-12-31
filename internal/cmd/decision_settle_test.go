package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/decision"
	"github.com/stempeck/agentfactory/internal/issuestore"
)

const (
	dseRepo   = "stempeck/agentfactory-pro"
	dseOrigin = "git@github.com:stempeck/agentfactory-pro.git"
	dsePR     = 877
)

// The three filed threads of PR #877: the thread root an agent opened, and the operator's reply to it.
const (
	dseF5Root, dseF5Reply int64 = 5034099958, 5034343819
	dseF1Root, dseF1Reply int64 = 5040530807, 5040805826
	dseF3Root, dseF3Reply int64 = 5040530813, 5040819728
)

func dseURL(id int64) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d#discussion_r%d", dseRepo, dsePR, id)
}

func dseTopURL(id int64) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d#issuecomment-%d", dseRepo, dsePR, id)
}

// dsePR877 maps 1a's joined fixture into what ghPRDiscussion answers. The fresh capture is not used here,
// because PR #877 may have gained comments since the probe the verdicts were derived from.
func dsePR877(t *testing.T) prDiscussion {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(moduleRoot(t), "internal", "decision", "testdata", "pr877", "threads.json"))
	if err != nil {
		t.Fatalf("reading 1a's PR #877 fixture: %v", err)
	}
	var fx struct {
		State   string `json:"state"`
		Threads []struct {
			ID         string `json:"id"`
			IsResolved bool   `json:"isResolved"`
			Comments   []struct {
				DatabaseID      int64     `json:"databaseId"`
				URL             string    `json:"url"`
				CreatedAt       time.Time `json:"createdAt"`
				ViewerDidAuthor bool      `json:"viewerDidAuthor"`
				Author          *struct {
					Typename string `json:"__typename"`
				} `json:"author"`
				ReplyTo *struct {
					DatabaseID int64 `json:"databaseId"`
				} `json:"replyTo"`
				Body string `json:"body"`
			} `json:"comments"`
		} `json:"threads"`
	}
	if err := json.Unmarshal(b, &fx); err != nil {
		t.Fatalf("decoding 1a's PR #877 fixture: %v", err)
	}
	d := prDiscussion{State: fx.State}
	for _, th := range fx.Threads {
		pt := prThread{NodeID: th.ID, Resolved: th.IsResolved}
		for _, c := range th.Comments {
			dc := decision.Comment{ID: c.DatabaseID, URL: c.URL, CreatedAt: c.CreatedAt, ViewerDidAuthor: c.ViewerDidAuthor, Body: c.Body}
			if c.Author != nil {
				dc.AuthorType = c.Author.Typename
			}
			if c.ReplyTo != nil {
				dc.ReplyTo = c.ReplyTo.DatabaseID
			}
			pt.Comments = append(pt.Comments, dc)
		}
		d.Threads = append(d.Threads, pt)
	}
	return d
}

func dseComment(t *testing.T, d prDiscussion, id int64) decision.Comment {
	t.Helper()
	for _, th := range d.Threads {
		for _, c := range th.Comments {
			if c.ID == id {
				return c
			}
		}
	}
	for _, c := range d.TopLevel {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("comment %d is not in the discussion", id)
	return decision.Comment{}
}

type dseWireOpts struct {
	threadsNext, threadCommentsNext, topLevelNext bool
	replyAuthor                                   string // "" is a User, "null" a deleted account, else the __typename
	errors                                        []string
	noPR                                          bool
}

// dseWire is a GraphQL answer to prDiscussionGraphQL: one thread (root 101, reply 102) and one top-level
// comment 301, on an OPEN pull request, unless opts says otherwise.
func dseWire(t *testing.T, opts dseWireOpts) []byte {
	t.Helper()
	page := func(next bool) map[string]any { return map[string]any{"hasNextPage": next} }
	var replyAuthor any = map[string]any{"__typename": "User"}
	switch opts.replyAuthor {
	case "":
	case "null":
		replyAuthor = nil
	default:
		replyAuthor = map[string]any{"__typename": opts.replyAuthor}
	}
	root := map[string]any{"databaseId": 101, "url": "https://github.com/acme/widgets/pull/877#discussion_r101",
		"createdAt": "2026-12-23T14:43:38Z", "viewerDidAuthor": true, "author": map[string]any{"__typename": "User"},
		"replyTo": nil, "body": "Which flag name?\n\n[agent: fable-review]"}
	reply := map[string]any{"databaseId": 102, "url": "https://github.com/acme/widgets/pull/877#discussion_r102",
		"createdAt": "2026-12-23T15:02:27Z", "viewerDidAuthor": false, "author": replyAuthor,
		"replyTo": map[string]any{"databaseId": 101}, "body": "Go with a."}
	top := map[string]any{"databaseId": 301, "url": "https://github.com/acme/widgets/pull/877#issuecomment-301",
		"createdAt": "2026-12-23T16:00:00Z", "viewerDidAuthor": false, "author": map[string]any{"__typename": "User"},
		"body": "Thanks."}
	var pr any = map[string]any{
		"state": "OPEN",
		"reviewThreads": map[string]any{"pageInfo": page(opts.threadsNext), "nodes": []any{map[string]any{
			"id": "PRRT_root", "isResolved": false,
			"comments": map[string]any{"pageInfo": page(opts.threadCommentsNext), "nodes": []any{root, reply}},
		}}},
		"comments": map[string]any{"pageInfo": page(opts.topLevelNext), "nodes": []any{top}},
	}
	if opts.noPR {
		pr = nil
	}
	resp := map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": pr}}}
	if len(opts.errors) > 0 {
		var errs []any
		for _, m := range opts.errors {
			errs = append(errs, map[string]any{"message": m})
		}
		resp = map[string]any{"data": nil, "errors": errs}
	}
	b, err := json.Marshal(resp)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type dseFix struct {
	*dlFix
	disc  prDiscussion
	err   error
	calls *dp2Log[dp2DiscussionCall]
}

// dseSetup runs as the operator on origin stempeck/agentfactory-pro (dlSetup's acme/widgets would fail
// check 4's prefix), with every other seam failing the test and PR #877 answering 1a's fixture.
func dseSetup(t *testing.T) *dseFix {
	t.Helper()
	disc := dsePR877(t) // before dlSetup's chdir: moduleRoot walks up from the working directory
	f := dlSetup(t)
	f.git.origin = dseOrigin
	dp2Seams(t)
	x := &dseFix{dlFix: f, disc: disc}
	x.calls = dp2StubPRDiscussion(t, func(repo string, pr int) (prDiscussion, error) {
		if repo != dseRepo || pr != dsePR {
			t.Errorf("ghPRDiscussion(%q, %d), want (%s, %d)", repo, pr, dseRepo, dsePR)
			return prDiscussion{}, fmt.Errorf("no discussion stubbed for %s #%d", repo, pr)
		}
		return x.disc, x.err
	})
	return x
}

func dseSpec(title string) decision.RootSpec {
	spec := dlSpec(decision.KindReview, title, "supervisor", decision.Run{}, false)
	spec.Description.Source.Subject = "Review thread on #877"
	spec.Description.PR = &decision.PR{Num: dsePR}
	return spec
}

// filed raises the shape the supervisor filed on PR #877: keyed src:pr, with no link to a comment.
func (x *dseFix) filed(title string) string {
	x.t.Helper()
	spec := dseSpec(title)
	spec.SourceKey = decision.PRSourceKey(dsePR, spec.Description.Question)
	return x.raise(spec)
}

// linked raises a decision whose asking comment is asked, as a confirmed track stores it.
func (x *dseFix) linked(title string, asked int64) string {
	x.t.Helper()
	spec := dseSpec(title)
	spec.Description.PR = &decision.PR{Num: dsePR, Comment: asked}
	spec.SourceKey = decision.ReviewSourceKey(dsePR, fmt.Sprint(asked))
	return x.raise(spec)
}

// settledOn seeds the settlement event a settle verb writes, so a test of a reader does not depend on the verb.
func (x *dseFix) settledOn(id string, asked, reply int64, prState string) string {
	x.t.Helper()
	c := dseComment(x.t, dsePR877(x.t), reply)
	return x.ev(id, decision.SettledEvent{Actor: "supervisor", Via: decisionViaChat, Ref: dseURL(reply), Asked: asked,
		Text: decision.CapExcerpt(c.Body), Basis: decision.BasisFirstEligibleReply, ByFactoryLogin: c.ViewerDidAuthor,
		CommentAt: decisionWireTime(c.CreatedAt), PRState: prState})
}

func (x *dseFix) topLevel(id int64, body, authorType string) {
	x.disc.TopLevel = append(x.disc.TopLevel, decision.Comment{ID: id, URL: dseTopURL(id),
		CreatedAt: time.Date(2026, 12, 24, 3, 0, 0, 0, time.UTC), AuthorType: authorType, Body: body})
}

type dseSettledJSON struct {
	Actor          string `json:"actor"`
	Via            string `json:"via"`
	Ref            string `json:"ref"`
	Asked          int64  `json:"asked"`
	Matched        string `json:"matched"`
	Text           string `json:"text"`
	Basis          string `json:"basis"`
	ByFactoryLogin bool   `json:"by_factory_login"`
	CommentAt      string `json:"comment_at"`
	PRState        string `json:"pr_state"`
}

func (x *dseFix) settled(t *testing.T, id string) []dseSettledJSON {
	t.Helper()
	var out []dseSettledJSON
	for _, ev := range dvEvents(t, x.store, id, string(decision.EventSettled)) {
		p, _ := dp2JSON[dseSettledJSON](t, ev.Description)
		out = append(out, p)
	}
	return out
}

func (x *dseFix) noVerdict(t *testing.T, id string) {
	t.Helper()
	for _, typ := range []decision.EventType{decision.EventSettled, decision.EventSetAside} {
		if n := len(dvEvents(t, x.store, id, string(typ))); n != 0 {
			t.Errorf("decision %s gained %d %s event(s), want none", id, n, typ)
		}
	}
}

// dseRun runs `af decision settle <args…> --json`, which always exits 0 with one {state, reason, id} envelope.
func dseRun(t *testing.T, args ...string) decisionVerbJSON {
	t.Helper()
	out, err := execDecision(t, "", append(append([]string{"settle"}, args...), "--json")...)
	if err != nil {
		t.Fatalf("af decision settle %s --json: %v, want exit 0 with one envelope\n%s", strings.Join(args, " "), err, out)
	}
	return dvEnvelope(t, out)
}

func dseOK(t *testing.T, id string, args ...string) {
	t.Helper()
	if env := dseRun(t, append([]string{id}, args...)...); env.State != decisionStateOK || env.ID != id {
		t.Fatalf("settle %s %v = %+v, want state ok for %s", id, args, env, id)
	}
}

func dseRefused(t *testing.T, want string, args ...string) {
	t.Helper()
	env := dseRun(t, args...)
	if env.State != decisionStateRefused || env.Reason != want {
		t.Errorf("settle %v = state %q reason %q\nwant refused %q", args, env.State, env.Reason, want)
	}
}

func dseBehind(earlier int64) string {
	return "an earlier reply has not been read: " + dseURL(earlier) + "; settle on it or set it aside"
}

const dseOpensThread = "that comment opens its thread; a settling comment is a reply"

func TestDecisionSettle_FiledShapeOperatorReplies(t *testing.T) {
	for _, row := range []struct {
		name         string
		root, answer int64
	}{
		{"F-5", dseF5Root, dseF5Reply},
		{"F-1", dseF1Root, dseF1Reply},
		{"F-3", dseF3Root, dseF3Reply},
	} {
		t.Run(row.name, func(t *testing.T) {
			x := dseSetup(t)
			id := x.filed("Filed question " + row.name)
			dseOK(t, id, "--review", dseURL(row.answer))

			got := x.settled(t, id)
			if len(got) != 1 {
				t.Fatalf("settled events = %d, want 1", len(got))
			}
			c := dseComment(t, x.disc, row.answer)
			want := dseSettledJSON{Actor: "operator", Via: decisionViaCLI, Ref: dseURL(row.answer), Asked: row.root,
				Text: decision.CapExcerpt(c.Body), Basis: "first-eligible-reply", ByFactoryLogin: true,
				CommentAt: decisionWireTime(c.CreatedAt), PRState: "merged"}
			if got[0] != want {
				t.Errorf("settled event =\n%+v\nwant\n%+v\n(asked is the thread root; the text is the body as fetched)", got[0], want)
			}
			if n := len(x.calls.all()); n != 1 {
				t.Errorf("ghPRDiscussion called %d times, want one read per verb", n)
			}
			l, _ := x.list("--id", id)
			if it, where, _ := l.find(id); where != "decided" || it.Status != "settled" {
				t.Errorf("after settle, list has %s in %q with status %q, want decided and settled", id, where, it.Status)
			}
		})
	}
}

func TestDecisionSettle_AgentCommentsRefused(t *testing.T) {
	for _, row := range []struct {
		id   int64
		want string
	}{
		{dseF5Root, dseOpensThread},
		{dseF1Root, dseOpensThread},
		{dseF3Root, dseOpensThread},
		{5035401657, dseBehind(dseF5Reply)},
		{5035420061, dseBehind(dseF5Reply)},
		{5035932536, dseBehind(dseF5Reply)},
		{5041243791, dseBehind(dseF1Reply)},
		{5041243920, dseBehind(dseF3Reply)},
	} {
		t.Run(fmt.Sprint(row.id), func(t *testing.T) {
			x := dseSetup(t)
			id := x.filed("Filed question")
			dseRefused(t, row.want, id, "--review", dseURL(row.id))
			x.noVerdict(t, id)
		})
	}

	t.Run("5035932536 delivery ref under set-aside", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		poster := x.filed("A question answered on the review thread")
		x.answer(poster, "a")
		x.ev(poster, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodReview,
			Target: "877", State: decision.DeliveryPosted, Ref: dseURL(5035932536)})
		dseRefused(t, "that comment was posted by the factory (delivery ref of "+poster+")",
			id, "--review", dseURL(5035932536), "--set-aside", "--note", "a report of work done")
		x.noVerdict(t, id)
	})
}

func TestDecisionSettle_AnswerOutranksSettlement(t *testing.T) {
	x := dseSetup(t)
	dp2NewRepo(t, x.dlFix)
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return nil, nil })
	stubItemStates(t, func(string, int, string) (string, error) { return "MERGED", nil })
	id := x.filed("Filed question")
	dseOK(t, id, "--review", dseURL(dseF5Reply))

	out, err := execDecision(t, "", "answer", id, "--choice", "a", "--json")
	if err != nil {
		t.Fatalf("answer --json: %v\n%s", err, out)
	}
	if env := dvEnvelope(t, out); env.State != decisionStateOK {
		t.Fatalf("answer on a settled decision = %+v, want ok: an answer outranks a settlement", env)
	}
	l, _ := x.list("--id", id)
	if it, where, _ := l.find(id); where != "decided" || it.Status != "answered" || it.Answer == nil {
		t.Errorf("after the answer, list has %s in %q status %q answer %v, want decided and answered", id, where, it.Status, it.Answer)
	}

	_, doc := dp2Intake(t, x.dlFix)
	var owed []dp2ToDeliver
	for _, e := range doc.Agents.ToDeliver {
		if e.ID == id {
			owed = append(owed, e)
		}
	}
	if len(owed) != 1 || owed[0].Rule != "4" || owed[0].Method != decision.MethodReview || owed[0].Target != "877" {
		t.Errorf("intake to_deliver for %s = %+v, want one rule-4 review delivery to 877: the answer is still owed", id, owed)
	}

	answered := dvEvents(t, x.store, id, string(decision.EventAnswered))
	if len(answered) != 1 {
		t.Fatalf("answered events = %d, want 1", len(answered))
	}
	dseRefused(t, fmt.Sprintf("decision %s is already answered (cli, %s)", id, dvAt(answered[0])),
		id, "--review", dseURL(5035401657))
	if n := len(x.settled(t, id)); n != 1 {
		t.Errorf("settled events = %d after the refused settle, want the first one only", n)
	}
}

func TestDecisionSettle_TruncatedReadIsUnread(t *testing.T) {
	for _, row := range []struct {
		name string
		opts dseWireOpts
	}{
		{"hasNextPage reviewThreads", dseWireOpts{threadsNext: true}},
		{"hasNextPage thread comments", dseWireOpts{threadCommentsNext: true}},
		{"hasNextPage top-level comments", dseWireOpts{topLevelNext: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			x := dseSetup(t)
			id := x.filed("Filed question")
			_, perr := parsePRDiscussion(dseWire(t, row.opts))
			if !errors.Is(perr, errPRDiscussionTruncated) {
				t.Errorf("parsePRDiscussion over a further page = %v, want errPRDiscussionTruncated", perr)
			}
			x.disc, x.err = prDiscussion{}, perr
			dseUnread(t, x, id)
		})
	}

	t.Run("seam error", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		x.disc, x.err = prDiscussion{}, errors.New("gh api graphql (pull request #877): exit status 1")
		dseUnread(t, x, id)
	})
}

func dseUnread(t *testing.T, x *dseFix, id string) {
	t.Helper()
	before := len(dvEvents(t, x.store, id, ""))
	env := dseRun(t, id, "--review", dseURL(dseF5Reply))
	want := "could not read pull request #877: "
	if x.err != nil {
		want += x.err.Error()
	}
	if env.State != decisionStateError || env.Reason != want {
		t.Errorf("settle over an unread discussion = state %q reason %q\nwant error %q", env.State, env.Reason, want)
	}
	if n := len(dvEvents(t, x.store, id, "")); n != before {
		t.Errorf("settle over an unread discussion wrote %d event(s), want 0", n-before)
	}
}

func TestDecisionSettle_Refusals(t *testing.T) {
	t.Run("the flag shape is settled before any read", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		url := dseURL(dseF5Reply)
		rec := x.recorder()
		for _, row := range []struct {
			args []string
			want string
		}{
			{nil, "af decision settle needs --review <url>"},
			{[]string{"--review", url, "--review", dseURL(5035401657)}, "af decision settle takes one --review unless --set-aside is given"},
			{[]string{"--review", url, "--note", "x"}, "--note is taken only with --set-aside"},
			{[]string{"--review", url, "--set-aside"}, "af decision settle --set-aside needs --note <text>"},
			{[]string{"--review", url, "--set-aside", "--note", "x", "--matches", "a"}, "--matches is not taken with --set-aside"},
		} {
			dseRefused(t, row.want, append([]string{id}, row.args...)...)
		}
		env := dseRun(t, id, "--review", url, "--set-aside", "--note", "bell\x07here")
		if env.State != decisionStateRefused || !strings.Contains(env.Reason, "control characters other than newline and tab are not allowed") {
			t.Errorf("--set-aside --note with a control character = %+v, want refused by validateDecisionText", env)
		}
		if n := len(x.calls.all()); n != 0 {
			t.Errorf("ghPRDiscussion called %d times by a flag refusal, want 0", n)
		}
		if len(rec.gets) != 0 || len(rec.lists) != 0 {
			t.Errorf("a flag refusal read the store (gets %v, lists %+v), want no read beyond the authority check", rec.gets, rec.lists)
		}
		x.noVerdict(t, id)
	})

	t.Run("check 1: a review decision on a pull request", func(t *testing.T) {
		x := dseSetup(t)
		mail := x.raise(dlSpec(decision.KindMail, "A mail question", "alice", decision.Run{}, false))
		spec := dseSpec("A review question with no pull request")
		spec.Description.PR = nil
		noPR := x.raise(spec)
		for _, id := range []string{mail, noPR} {
			dseRefused(t, "af decision settle is for a review decision on a pull request", id, "--review", dseURL(dseF5Reply))
			x.noVerdict(t, id)
		}
	})

	// D21: check 2 refuses with or without --set-aside (DX-33).
	t.Run("check 2: withdrawn", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		x.ev(id, decision.WithdrawnEvent{Actor: "supervisor", Via: decisionViaChat, Reason: "pull request merged"})
		want := "decision " + id + " was withdrawn (pull request merged)"
		dseRefused(t, want, id, "--review", dseURL(dseF5Reply))
		dseRefused(t, want, id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "not the answer")
		x.noVerdict(t, id)
	})

	t.Run("check 3: already settled", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		x.settledOn(id, dseF5Root, dseF5Reply, "merged")
		dseRefused(t, "decision "+id+" is already settled on "+dseURL(dseF5Reply)+"; set that reply aside first if it is not the answer",
			id, "--review", dseURL(5035401657))
	})

	t.Run("check 4: a comment on the decision's own pull request", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		line := "--review takes a comment on stempeck/agentfactory-pro pull request #877"
		for _, url := range []string{
			"https://github.com/stempeck/agentfactory-pro/pull/878#issuecomment-1",
			"https://github.com/stempeck/agentfactory-pro/pull/8770#issuecomment-1",
			"https://github.com/other/agentfactory-pro/pull/877#issuecomment-1",
			"https://github.com/stempeck/agentfactory-pro/pull/877",
		} {
			dseRefused(t, line, id, "--review", url)
		}
		if n := len(x.calls.all()); n != 0 {
			t.Errorf("ghPRDiscussion called %d times for URLs refused by their prefix, want 0 (checked before any exec)", n)
		}
		x.noVerdict(t, id)

		answered := x.filed("An answered question")
		x.answer(answered, "a")
		bad := "https://github.com/stempeck/agentfactory-pro/pull/878#issuecomment-1"
		out, err := execDecision(t, "", "deliver", answered, "--review", bad, "--json")
		if err != nil {
			t.Fatalf("deliver --json: %v\n%s", err, out)
		}
		deliver := dvEnvelope(t, out)
		if settle := dseRun(t, id, "--review", bad); settle.Reason != deliver.Reason || settle.Reason != line {
			t.Errorf("settle refuses %q and deliver %q for one repository and pull request, want both %q", settle.Reason, deliver.Reason, line)
		}

		x.git.origin = ""
		env := dseRun(t, id, "--review", dseURL(dseF5Reply))
		if env.State != decisionStateError || env.Reason != "origin is not a GitHub repository, so --review cannot confirm the comment" {
			t.Errorf("settle with no GitHub origin = %+v, want state error with deliver's sentence", env)
		}
	})

	t.Run("a comment the read does not hold", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		dseRefused(t, "comment 999 is not on pull request #877", id, "--review", dseURL(999))
		x.noVerdict(t, id)
	})

	t.Run("check 6: another thread than a linked decision's question", func(t *testing.T) {
		x := dseSetup(t)
		id := x.linked("Linked question", dseF5Root)
		dseRefused(t, "that comment is in another thread than decision "+id+"'s question", id, "--review", dseURL(dseF1Reply))
	})

	t.Run("check 6: a thread another decision owns", func(t *testing.T) {
		x := dseSetup(t)
		owner := x.linked("Linked question", dseF1Root)
		id := x.filed("Filed question")
		dseRefused(t, "that comment is in decision "+owner+"'s thread", id, "--review", dseURL(dseF1Reply))
	})

	t.Run("check 6: a top-level comment on a linked decision", func(t *testing.T) {
		x := dseSetup(t)
		x.topLevel(7000000001, "Go with a.", "User")
		id := x.linked("Linked question", dseF5Root)
		dseRefused(t, "decision "+id+" is tied to a review thread; settle on a reply in it", id, "--review", dseTopURL(7000000001))
	})

	t.Run("check 6: a top-level comment the factory posted", func(t *testing.T) {
		x := dseSetup(t)
		x.topLevel(7000000002, "Done.\n\n[agent: fable-implement]\n", "User")
		x.topLevel(7000000003, "Go with a.", "Bot")
		id := x.filed("Filed question")
		dseRefused(t, "that comment was posted by the factory (agent signature)", id, "--review", dseTopURL(7000000002))
		dseRefused(t, "that comment was posted by the factory (bot author)", id, "--review", dseTopURL(7000000003))
		x.noVerdict(t, id)
	})

	t.Run("check 6: a reply posted before the question", func(t *testing.T) {
		x := dseSetup(t)
		id := x.linked("A follow-up question", 5035401657)
		dseRefused(t, "that comment was posted before decision "+id+"'s question", id, "--review", dseURL(dseF5Reply))
	})

	t.Run("check 6: a reply that is another decision's delivery", func(t *testing.T) {
		x := dseSetup(t)
		poster := x.filed("A question answered on the review thread")
		x.answer(poster, "a")
		x.ev(poster, decision.DeliveryEvent{Actor: "supervisor", Via: decisionViaChat, Method: decision.MethodReview,
			Target: "877", State: decision.DeliveryPosted, Ref: dseURL(dseF5Reply)})
		id := x.filed("Filed question")
		dseRefused(t, "that comment was posted by the factory (delivery ref of "+poster+")", id, "--review", dseURL(dseF5Reply))
	})

	t.Run("check 6: a reply another open decision is linked to", func(t *testing.T) {
		x := dseSetup(t)
		followUp := x.linked("A follow-up question", dseF5Reply)
		id := x.linked("Linked question", dseF5Root)
		dseRefused(t, "that comment was posted by the factory (linked to decision "+followUp+")", id, "--review", dseURL(dseF5Reply))
	})

	t.Run("check 7: --matches names an option", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		dseRefused(t, `--matches "z" is not one of this decision's options (a, b)`, id, "--review", dseURL(dseF5Reply), "--matches", "z")
		x.noVerdict(t, id)
	})
}

func TestDecisionSettle_SetAside(t *testing.T) {
	t.Run("the next reply to read after a set-aside", func(t *testing.T) {
		x := dseSetup(t)
		id := x.linked("Linked question", dseF5Root)
		out, err := execDecision(t, "", "settle", id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "a report of work done")
		if err != nil {
			t.Fatalf("settle --set-aside: %v\n%s", err, out)
		}
		if got, want := dvLines(out), []string{id, "next reply to read: " + dseURL(5035401657)}; !slices.Equal(got, want) {
			t.Errorf("settle --set-aside printed %q, want %q", got, want)
		}
		if n := len(dvEvents(t, x.store, id, string(decision.EventSetAside))); n != 1 {
			t.Errorf("set-aside events = %d, want 1", n)
		}
		dseOK(t, id, "--review", dseURL(5035401657))
		if got := x.settled(t, id); len(got) != 1 || got[0].Ref != dseURL(5035401657) {
			t.Errorf("settled events = %+v, want one on %s", got, dseURL(5035401657))
		}
	})

	// PR-3: an unlinked decision's next reply comes from the per-thread candidates intake lists, the earliest of them.
	t.Run("an unlinked decision's next reply is the earliest over its unowned threads", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		out, err := execDecision(t, "", "settle", id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "a report of work done")
		if err != nil {
			t.Fatalf("settle --set-aside: %v\n%s", err, out)
		}
		if got, want := dvLines(out), []string{id, "next reply to read: " + dseURL(5034264175)}; !slices.Equal(got, want) {
			t.Errorf("settle --set-aside printed %q, want %q", got, want)
		}
	})

	t.Run("setting aside the standing settlement returns the decision to open", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		dseOK(t, id, "--review", dseURL(dseF5Reply))
		dseOK(t, id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "not the answer after all")
		l, _ := x.list("--id", id)
		if it, where, _ := l.find(id); where != "open" || it.Status != "open" || it.Settlement != nil {
			t.Errorf("after the set-aside, list has %s in %q status %q settlement %v, want open with no settlement", id, where, it.Status, it.Settlement)
		}
	})

	t.Run("--json keeps the verbs' envelope", func(t *testing.T) {
		x := dseSetup(t)
		id := x.linked("Linked question", dseF5Root)
		if env := dseRun(t, id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "a report of work done"); env.State != decisionStateOK || env.ID != id || env.Reason != "" {
			t.Errorf("settle --set-aside --json = %+v, want state ok, id %s, no reason (the next-reply line is text mode only)", env, id)
		}
	})

	t.Run("an unfoldable record in the ledger is an error", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		x.create(issuestore.CreateParams{Title: "Broken", Description: "{not json", Assignee: decision.Assignee,
			Type: issuestore.TypeTask, Priority: issuestore.PriorityNormal,
			Labels: []string{decision.LabelDecision, decision.LabelKindPrefix + string(decision.KindReview), decision.LabelDetectedPrefix + string(decision.DetectedScan)}})
		env := dseRun(t, id, "--review", dseURL(dseF5Reply), "--set-aside", "--note", "a report of work done")
		if env.State != decisionStateError || env.Reason == "" {
			t.Errorf("settle over a ledger with an unfoldable record = %+v, want state error: the exclusions cannot be computed", env)
		}
		x.noVerdict(t, id)
	})
}

func TestDecisionSettle_ReopenAndRephrase(t *testing.T) {
	t.Run("reopen sets the settling reply aside", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		dseOK(t, id, "--review", dseURL(dseF5Reply))
		out, err := execDecision(t, "", "reopen", id, "--reason", "that reply was not the answer", "--json")
		if err != nil {
			t.Fatalf("reopen --json: %v\n%s", err, out)
		}
		if env := dvEnvelope(t, out); env.State != decisionStateOK {
			t.Fatalf("reopen of a settled decision = %+v, want ok", env)
		}
		l, _ := x.list("--id", id)
		if it, where, _ := l.find(id); where != "open" || it.Status != "open" {
			t.Errorf("after reopen, list has %s in %q status %q, want open", id, where, it.Status)
		}
		dseRefused(t, "that comment was set aside on decision "+id+"; it is not the answer", id, "--review", dseURL(dseF5Reply))
	})

	t.Run("rephrase is refused while settled", func(t *testing.T) {
		x := dseSetup(t)
		id := x.filed("Filed question")
		dseOK(t, id, "--review", dseURL(dseF1Reply))
		out, err := execDecision(t, "", "rephrase", id, "--asked", "Which phase?", "--json")
		if err != nil {
			t.Fatalf("rephrase --json: %v\n%s", err, out)
		}
		if env := dvEnvelope(t, out); env.State != decisionStateRefused || env.Reason != "decision "+id+" is settled on the pull request; reopen it first" {
			t.Errorf("rephrase of a settled decision = %+v, want refused: reopen it first", env)
		}
	})
}

// D26: a top-level comment has no thread for K4 to read its set-aside from, so the verb itself must
// refuse it before writing a settlement the fold would void.
func TestDecisionSettle_SetAsideTopLevelNotSettledAgain(t *testing.T) {
	x := dseSetup(t)
	x.topLevel(7000000004, "Go with a.", "User")
	id := x.filed("Filed question")
	dseOK(t, id, "--review", dseTopURL(7000000004))
	dseOK(t, id, "--review", dseTopURL(7000000004), "--set-aside", "--note", "not the answer after all")
	dseRefused(t, "that comment was set aside on decision "+id+"; it is not the answer", id, "--review", dseTopURL(7000000004))
	if n := len(x.settled(t, id)); n != 1 {
		t.Errorf("settled events = %d, want the first one only: a refused settle writes nothing", n)
	}
}

// D5: a hand-edited settlement whose time or comment id cannot be read has no floor, so nothing is
// offered after it rather than the settlement itself.
func TestDecisionSettlementFloor_UnbuildableHasNone(t *testing.T) {
	good := decision.Settlement{Ref: dseURL(dseF1Reply), CommentAt: "2026-12-23T15:02:27Z"}
	if p, ok := decisionSettlementFloor(good); !ok || p.ID != dseF1Reply || p.At.Format(time.RFC3339) != good.CommentAt {
		t.Fatalf("floor of %+v = %+v, %v; want (%s, %d)", good, p, ok, good.CommentAt, dseF1Reply)
	}
	for name, s := range map[string]decision.Settlement{
		"unparsable time": {Ref: good.Ref, CommentAt: "yesterday"},
		"no fragment":     {Ref: "https://github.com/stempeck/agentfactory-pro/pull/877", CommentAt: good.CommentAt},
		"zero id":         {Ref: "https://github.com/stempeck/agentfactory-pro/pull/877#discussion_r0", CommentAt: good.CommentAt},
	} {
		if _, ok := decisionSettlementFloor(s); ok {
			t.Errorf("%s: floor of %+v is ok, want none", name, s)
		}
	}
}
