//go:build !integration

package cmd

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stempeck/agentfactory/internal/decision"
)

const (
	dibBudget        = 64 << 10
	dibSectionBudget = 16 << 10
	// dibSlack absorbs the few digits a counter (omitted_paths, backlog.bytes) sheds when one
	// more entry is listed, so the "budget is full" check stays a true lower bound.
	dibSlack = 16
)

var dibHex40 = regexp.MustCompile(`^[0-9a-f]{40}$`)

var dibCursorKeys = []string{"backlog", "digest", "heads", "located", "mail_at_cursor", "mail_through", "prs_through",
	"sources", "threads_at_cursor", "threads_through"}

func dibSetup(t *testing.T, prs ...openPR) (*dlFix, *dp2Repo) {
	t.Helper()
	f := dlSetup(t)
	dp2Seams(t)
	dp2EmptyDiscussions(t)
	r := dp2NewRepo(t, f)
	dp2StubOpenPRs(t, func(string, int) ([]openPR, error) { return prs, nil })
	return f, r
}

func dibDate(day, hour int) string { return fmt.Sprintf("2026-11-%02dT%02d:00:00Z", day, hour) }

// dibCommitAt pins both dates: intake orders branches by commit time, and commits made in the
// same wall-clock second would tie.
func dibCommitAt(r *dp2Repo, branch string, files map[string]string, msg, date string) string {
	r.t.Helper()
	return r.commit(branch, files, msg, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
}

func dibBranchAt(r *dp2Repo, name string, files map[string]string, date string) string {
	r.t.Helper()
	r.git(r.work, "fetch", "-q", "origin")
	r.git(r.work, "checkout", "-q", "-B", name, "origin/main")
	sha := dibCommitAt(r, name, files, "add "+name, date)
	r.git(r.work, "push", "-q", "-u", "origin", name)
	return sha
}

// dibOrphanAt commits by hand: r.commit's checkout fails on an unborn branch.
func dibOrphanAt(r *dp2Repo, name string, files map[string]string, date string) string {
	r.t.Helper()
	r.git(r.work, "checkout", "-q", "--orphan", name)
	r.git(r.work, "rm", "-rfq", ".")
	r.write(r.work, files)
	r.git(r.work, "add", "-A")
	r.gitEnv(r.work, []string{"GIT_AUTHOR_DATE=" + date, "GIT_COMMITTER_DATE=" + date}, "commit", "-q", "-m", "orphan "+name)
	r.git(r.work, "push", "-q", "-u", "origin", name)
	return r.head("HEAD")
}

type dibRound struct {
	out string
	raw []byte
	doc dp2IntakeDoc
}

// dibIntake measures the whole stdout, trailing newline included, against the 64 KB budget.
func dibIntake(t *testing.T) dibRound {
	t.Helper()
	out, err := execDecision(t, "", "intake", "--json")
	if err != nil {
		t.Fatalf("af decision intake --json: %v\n%.2000s", err, out)
	}
	if len(out) > dibBudget {
		t.Errorf("intake stdout is %d bytes, over the %d-byte budget", len(out), dibBudget)
	}
	raw := []byte(strings.TrimSpace(out))
	doc := dp2DecodeIntake(t, raw)
	dibCheckCursor(t, raw, doc)
	return dibRound{out: out, raw: raw, doc: doc}
}

// dibCheckCursor: the cursor is never cut (Gotcha 33), so it is complete and its digest verifies.
func dibCheckCursor(t *testing.T, raw []byte, doc dp2IntakeDoc) {
	t.Helper()
	if _, keys := dp2JSON[dp2IntakeCursor](t, dp2CursorRaw(t, raw)); !slices.Equal(keys, dibCursorKeys) {
		t.Errorf("cursor keys = %v, want exactly %v", keys, dibCursorKeys)
	}
	c := doc.Cursor.decision()
	got := c.Digest
	c.Digest = ""
	if want := c.ComputeDigest(); got == "" || got != want {
		t.Errorf("cursor digest %q does not verify (recomputed %q)", got, want)
	}
	for name, sha := range doc.Cursor.Heads {
		if !dibHex40.MatchString(sha) {
			t.Errorf("cursor.heads[%q] = %q, want a full 40-hex id", name, sha)
		}
	}
}

func dibObjectKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("not a JSON object: %v\n%s", err, raw)
	}
	keys := slices.Collect(maps.Keys(m))
	sort.Strings(keys)
	return keys
}

func dibBranchesKeys(t *testing.T, raw []byte) []string {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	return dibObjectKeys(t, top["branches"])
}

// dibItemKeys maps each listed branch to its item's key set, so omitempty keys are pinned.
func dibItemKeys(t *testing.T, raw []byte) map[string][]string {
	t.Helper()
	var top struct {
		Branches struct {
			Items []json.RawMessage `json:"items"`
		} `json:"branches"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, item := range top.Branches.Items {
		var named struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(item, &named); err != nil {
			t.Fatal(err)
		}
		out[named.Name] = dibObjectKeys(t, item)
	}
	return out
}

func dibNames(items []dp2BranchItem) []string {
	names := []string{}
	for _, it := range items {
		names = append(names, it.Name)
	}
	return names
}

func dibItem(t *testing.T, items []dp2BranchItem, name string) dp2BranchItem {
	t.Helper()
	for _, it := range items {
		if it.Name == name {
			return it
		}
	}
	t.Fatalf("branch %q is not listed; listed: %v", name, dibNames(items))
	return dp2BranchItem{}
}

func dibPaths(t *testing.T, it dp2BranchItem) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, p := range it.Paths {
		if _, dup := out[p.Path]; dup {
			t.Errorf("branch %s lists %q twice", it.Name, p.Path)
		}
		out[p.Path] = p.AddedBytes
	}
	return out
}

func dibPathEntryLen(path string, n int) int {
	b, _ := json.Marshal(dp2BranchPath{Path: path, AddedBytes: n})
	return len(b)
}

// dibMode runs an --outline or --section call and holds it to the 16 KB encoded budget.
func dibMode(t *testing.T, args ...string) string {
	t.Helper()
	out, err := execDecision(t, "", append([]string{"intake"}, args...)...)
	if err != nil {
		t.Fatalf("af decision intake %v: %v\n%.2000s", args, err, out)
	}
	if len(out) > dibSectionBudget {
		t.Errorf("intake %v stdout is %d bytes, over the %d-byte budget", args, len(out), dibSectionBudget)
	}
	return out
}

func dibRuneCut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func dibSameDir(t *testing.T, a, b string) bool {
	t.Helper()
	ra, errA := filepath.EvalSymlinks(a)
	rb, errB := filepath.EvalSymlinks(b)
	return errA == nil && errB == nil && ra == rb
}

func TestDecisionIntake_MovedHeadsThreeDotDiff(t *testing.T) {
	f, r := dibSetup(t, openPR{Number: 41, HeadRefName: "feat/a", UpdatedAt: time.Date(2026, 11, 5, 9, 0, 0, 0, time.UTC)})

	aBody := "# A\n\nadded on feat/a\n"
	a := dibBranchAt(r, "feat/a", map[string]string{"docs/a.md": aBody}, dibDate(5, 0))
	dibCommitAt(r, "main", map[string]string{"docs/main.md": "# Main\n\nlanded after feat/a forked\n"}, "main moves", dibDate(4, 0))
	r.push("main")
	b := dibBranchAt(r, "feat/b", map[string]string{"docs/b.md": "# B\n"}, dibDate(2, 0))
	h1 := dibBranchAt(r, "feat/c", map[string]string{"docs/c1.md": "# C1\n\nalready read\n"}, dibDate(3, 0))
	c2Body := "# C2\n\nnew since the recorded head\n"
	c := dibCommitAt(r, "feat/c", map[string]string{"docs/c2.md": c2Body}, "c2", dibDate(10, 0))
	r.push("feat/c")
	e := dibBranchAt(r, "feat/e", map[string]string{"notes.txt": "no markdown here\n"}, dibDate(6, 0))
	orphan := dibOrphanAt(r, "gh-pages", map[string]string{"docs/orphan.md": "# Pages\n"}, dibDate(8, 0))

	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: map[string]string{"feat/b": b, "feat/c": h1}}))
	rec := dp2RecordGit(t)
	got := dibIntake(t)
	br := got.doc.Branches

	if br.State != decision.SourceStateOK || len(br.Refused) != 0 {
		t.Errorf("branches state %q refused %v error %q, want ok with nothing refused", br.State, br.Refused, br.Error)
	}
	if keys := dibBranchesKeys(t, got.raw); !slices.Equal(keys, []string{"items", "refused", "state"}) {
		t.Errorf("branches keys = %v, want [items refused state] (error only when state is error)", keys)
	}
	// Newest commit first; feat/b is unmoved; main and origin/HEAD are never listed.
	if names := dibNames(br.Items); !slices.Equal(names, []string{"feat/c", "gh-pages", "feat/e", "feat/a"}) {
		t.Errorf("listed branches = %v, want [feat/c gh-pages feat/e feat/a]", names)
	}
	wantKeys := map[string][]string{
		"feat/c":   {"head", "name", "paths", "prs"},
		"gh-pages": {"head", "name", "orphan", "paths", "prs"},
		"feat/e":   {"head", "name", "paths", "prs"},
		"feat/a":   {"head", "name", "paths", "prs"},
	}
	if keys := dibItemKeys(t, got.raw); !maps.EqualFunc(keys, wantKeys, slices.Equal) {
		t.Errorf("branch item keys = %v, want %v", keys, wantKeys)
	}

	itA := dibItem(t, br.Items, "feat/a")
	if p := dibPaths(t, itA); !maps.Equal(p, map[string]int{"docs/a.md": len(aBody)}) {
		t.Errorf("feat/a paths = %v, want only docs/a.md (three-dot leaves main's docs/main.md out)", p)
	}
	if !slices.Equal(itA.PRs, []int{41}) || itA.Head != a {
		t.Errorf("feat/a prs %v head %q, want [41] and %q", itA.PRs, itA.Head, a)
	}
	itC := dibItem(t, br.Items, "feat/c")
	if p := dibPaths(t, itC); !maps.Equal(p, map[string]int{"docs/c2.md": len(c2Body)}) {
		t.Errorf("feat/c paths = %v, want only docs/c2.md (changed since the recorded head)", p)
	}
	itO := dibItem(t, br.Items, "gh-pages")
	if !itO.Orphan || len(itO.Paths) != 0 || itO.Head != orphan {
		t.Errorf("gh-pages = %+v, want orphan:true, paths [], head %s (an orphan is listed by name only)", itO, orphan)
	}
	itE := dibItem(t, br.Items, "feat/e")
	if itE.Orphan || len(itE.Paths) != 0 || itE.Head != e {
		t.Errorf("feat/e = %+v, want paths [] and head %s (moved, no Markdown)", itE, e)
	}
	for _, it := range br.Items {
		if len(it.PRs) != 0 && it.Name != "feat/a" {
			t.Errorf("%s prs = %v, want []", it.Name, it.PRs)
		}
	}

	wantHeads := map[string]string{"feat/a": a, "feat/c": c, "feat/e": e, "gh-pages": orphan}
	if !maps.Equal(got.doc.Cursor.Heads, wantHeads) {
		t.Errorf("cursor.heads = %v, want exactly the listed heads %v", got.doc.Cursor.Heads, wantHeads)
	}
	wantSources := map[string]string{"mail": "ok", "branches": "ok", "prs": "ok", "agents": "ok"}
	if !maps.Equal(got.doc.Cursor.Sources, wantSources) {
		t.Errorf("cursor.sources = %v, want %v", got.doc.Cursor.Sources, wantSources)
	}
	if got.doc.Cursor.Backlog != (dp2Backlog{}) {
		t.Errorf("cursor.backlog = %+v, want zero", got.doc.Cursor.Backlog)
	}

	calls := rec.all()
	if len(calls) == 0 || calls[0].argv() != "fetch --prune origin" || !dibSameDir(t, calls[0].Dir, r.root) {
		t.Fatalf("first decisionGit call = %+v, want `fetch --prune origin` in the factory root", calls)
	}
	branchArg := regexp.MustCompile(`origin/(feat/[abce]|gh-pages)\b`)
	rawDiffs := 0
	for _, call := range calls {
		eoo := slices.Index(call.Args, "--end-of-options")
		for j, arg := range call.Args {
			if branchArg.MatchString(arg) && (eoo < 0 || j < eoo) {
				t.Errorf("git %s: revision %q is not behind --end-of-options", call.argv(), arg)
			}
		}
		if !slices.Contains(call.Args, "diff") {
			continue
		}
		required := []string{"--no-color", "--no-ext-diff", "--no-textconv"}
		if slices.Contains(call.Args, "--raw") {
			rawDiffs++
			required = append(required, "-z", "--no-abbrev", "--no-renames", "--diff-filter=d")
		}
		for _, flag := range required {
			if !slices.Contains(call.Args, flag) {
				t.Errorf("git %s lacks %s", call.argv(), flag)
			}
		}
	}
	if rawDiffs == 0 {
		t.Errorf("no `diff --raw` call; argv: %v", rec.argvs())
	}
}

func TestDecisionIntake_AddedBytesNotLines(t *testing.T) {
	_, r := dibSetup(t)
	oldBody := "# Old\n\nthis file is renamed unchanged\n"
	dibCommitAt(r, "main", map[string]string{
		"docs/mod.md":  "l1\nl2\nl3\nl4\nl5\n",
		"docs/del.md":  "# Deleted\n",
		"docs/old.md":  oldBody,
		"docs/tail.md": "a\n",
		"docs/bin.md":  "\x00bin\n",
	}, "main docs", dibDate(1, 0))
	r.push("main")

	r.git(r.work, "fetch", "-q", "origin")
	r.git(r.work, "checkout", "-q", "-B", "feat/bytes", "origin/main")
	r.git(r.work, "rm", "-q", "docs/del.md")
	r.git(r.work, "mv", "docs/old.md", "docs/renamed.md")
	newBody := "# New\n\nadded <&> bytes, zwölf\n"
	oddBody := "# Ü\n\nodd path\n"
	dibCommitAt(r, "feat/bytes", map[string]string{
		"docs/new.md":        newBody,
		"docs/my notes ü.md": oddBody,
		"notes.txt":          "not markdown\n",
		"docs/mod.md":        "l1\nNEW-a\nl3\nl4\nNEW-bb\nNEW-ccc\n",
		"docs/tail.md":       "a\nb",
		"docs/bin.md":        "\x00bin-changed\n",
	}, "bytes", dibDate(2, 0))
	r.push("feat/bytes")

	// User configuration that breaks porcelain parsing (Gotcha 1); the plumbing flags must neutralise it.
	for _, kv := range [][2]string{{"color.ui", "always"}, {"diff.renames", "true"}, {"core.quotePath", "true"},
		{"diff.external", "/nonexistent/af-ext-diff"}} {
		r.git(r.root, "config", kv[0], kv[1])
	}

	got := dibIntake(t)
	if got.doc.Branches.State != decision.SourceStateOK {
		t.Fatalf("branches state %q error %q, want ok", got.doc.Branches.State, got.doc.Branches.Error)
	}
	it := dibItem(t, got.doc.Branches.Items, "feat/bytes")
	want := map[string]int{
		"docs/new.md":        len(newBody),
		"docs/my notes ü.md": len(oddBody),
		"docs/renamed.md":    len(oldBody),
		"docs/mod.md":        len("NEW-a\n") + len("NEW-bb\n") + len("NEW-ccc\n"),
		"docs/tail.md":       len("b"),
		"docs/bin.md":        0,
	}
	if p := dibPaths(t, it); !maps.Equal(p, want) {
		t.Errorf("feat/bytes paths = %v\nwant %v\n(added = blob size; modified = -U0 added bytes, newline counted; "+
			"deleted, renamed-from and .txt absent; the odd path verbatim)", p, want)
	}
	if !strings.Contains(got.out, `"docs/my notes ü.md"`) {
		t.Errorf("the path with a space and ü is not printed verbatim:\n%.3000s", got.out)
	}
}

func TestDecisionIntake_ByteBudgetLargeBranch(t *testing.T) {
	f, r := dibSetup(t)

	const xBody = "x\n"
	xFiles := map[string]string{}
	var xPaths []string
	for i := range 1500 {
		p := fmt.Sprintf("docs/x/%s-%04d.md", strings.Repeat("long-path-segment-", 5), i)
		xFiles[p] = xBody
		xPaths = append(xPaths, p)
	}
	sort.Strings(xPaths)
	x := dibBranchAt(r, "feat/x", xFiles, dibDate(10, 0))

	big := strings.Repeat("a line of a very large markdown document\n", 30000)
	lFiles := map[string]string{"docs/big.md": big, "docs/a<b>&c.md": "odd\n"}
	for i := range 4 {
		lFiles[fmt.Sprintf("docs/l/%s-%d.md", strings.Repeat("large-branch-segment-", 5), i)] = "l\n"
	}
	l := dibBranchAt(r, "feat/l", lFiles, dibDate(9, 0))
	lBytes := 0
	for _, body := range lFiles {
		lBytes += len(body)
	}
	if lBytes <= 1<<20 {
		t.Fatalf("fixture: feat/l adds %d bytes, want more than 1 MB", lBytes)
	}
	yBody := "# Y\n\nsmall and older\n"
	y := dibBranchAt(r, "feat/y", map[string]string{"docs/y.md": yBody}, dibDate(1, 0))

	// Round 1: feat/x is first and its listing alone exceeds the budget, so it is listed
	// truncated with its head recorded, and everything after it is backlog.
	one := dibIntake(t)
	br := one.doc.Branches
	if br.State != decision.SourceStateOK {
		t.Errorf("round 1 branches state %q error %q, want ok (truncation is not an error)", br.State, br.Error)
	}
	if names := dibNames(br.Items); !slices.Equal(names, []string{"feat/x"}) {
		t.Fatalf("round 1 listed %v, want only feat/x", names)
	}
	it := br.Items[0]
	k := len(it.Paths)
	if !it.Truncated || k == 0 || k >= len(xPaths) || it.OmittedPaths != len(xPaths)-k || it.OmittedBytes != it.OmittedPaths*len(xBody) {
		t.Errorf("feat/x truncated %v, %d paths listed, omitted_paths %d, omitted_bytes %d; want truncated:true, "+
			"listed + omitted = %d, omitted_bytes = omitted_paths × %d", it.Truncated, k, it.OmittedPaths, it.OmittedBytes, len(xPaths), len(xBody))
	}
	for i, p := range it.Paths {
		if i >= len(xPaths) || p.Path != xPaths[i] || p.AddedBytes != len(xBody) {
			t.Errorf("feat/x path %d = %+v, want the lexical prefix of its paths (%q, %d bytes)", i, p, xPaths[min(i, len(xPaths)-1)], len(xBody))
			break
		}
	}
	wantKeys := []string{"head", "name", "omitted_bytes", "omitted_paths", "paths", "prs", "truncated"}
	if keys := dibItemKeys(t, one.raw)["feat/x"]; !slices.Equal(keys, wantKeys) {
		t.Errorf("feat/x item keys = %v, want %v", keys, wantKeys)
	}
	if k > 0 && k < len(xPaths) && len(one.out)+dibPathEntryLen(xPaths[k], len(xBody))+1-dibSlack <= dibBudget {
		t.Errorf("round 1 is %d bytes and stopped before %q although it fit: paths are listed until the budget is full",
			len(one.out), xPaths[k])
	}
	if !maps.Equal(one.doc.Cursor.Heads, map[string]string{"feat/x": x}) {
		t.Errorf("round 1 cursor.heads = %v, want only feat/x=%s", one.doc.Cursor.Heads, x)
	}
	wantBacklog := dp2Backlog{Branches: 2, Bytes: it.OmittedBytes + lBytes + len(yBody)}
	if one.doc.Cursor.Backlog != wantBacklog {
		t.Errorf("round 1 cursor.backlog = %+v, want %+v (omitted bytes of feat/x + feat/l + feat/y)", one.doc.Cursor.Backlog, wantBacklog)
	}

	// Round 2 starts from round 1's cursor: feat/x is recorded, so the next branches are listed.
	dp2SeedCursor(t, f, one.doc.Cursor.decision())
	two := dibIntake(t)
	if names := dibNames(two.doc.Branches.Items); !slices.Equal(names, []string{"feat/l", "feat/y"}) {
		t.Fatalf("round 2 listed %v, want [feat/l feat/y]: an oversize branch must not stall the backlog", names)
	}
	wantL := map[string]int{}
	for p, body := range lFiles {
		wantL[p] = len(body)
	}
	if p := dibPaths(t, dibItem(t, two.doc.Branches.Items, "feat/l")); !maps.Equal(p, wantL) {
		t.Errorf("feat/l paths = %v, want %v", p, wantL)
	}
	if p := dibPaths(t, dibItem(t, two.doc.Branches.Items, "feat/y")); !maps.Equal(p, map[string]int{"docs/y.md": len(yBody)}) {
		t.Errorf("feat/y paths = %v", p)
	}
	if !maps.Equal(two.doc.Cursor.Heads, map[string]string{"feat/l": l, "feat/y": y}) {
		t.Errorf("round 2 cursor.heads = %v, want feat/l and feat/y only", two.doc.Cursor.Heads)
	}
	if two.doc.Cursor.Backlog != (dp2Backlog{}) {
		t.Errorf("round 2 cursor.backlog = %+v, want zero", two.doc.Cursor.Backlog)
	}
	if !strings.Contains(two.out, `"docs/a<b>&c.md"`) || strings.Contains(two.out, `\u003c`) {
		t.Errorf("round 2 must print the path with literal <, & and > (SetEscapeHTML(false)):\n%.3000s", two.out)
	}

	// The rows below pin the order of yield: branches, then mail from its tail, then prs, stale and
	// agents. Each fixture is sized so the two sources it compares fit the budget one at a time but
	// not together, so the reverse order would list a different source whole.
	t.Run("branches yield before mail", func(t *testing.T) {
		f, r := dibSetup(t)
		var newestFirst []string
		pathsOf := map[string][]string{}
		for i := range 5 {
			name := fmt.Sprintf("feat/m%d", i)
			files := map[string]string{}
			for k := range 85 {
				p := fmt.Sprintf("docs/m%d/%s-%02d.md", i, strings.Repeat("mail-order-segment-", 4), k)
				files[p] = "m\n"
				pathsOf[name] = append(pathsOf[name], p)
			}
			dibBranchAt(r, name, files, dibDate(1+i, 0))
			newestFirst = append([]string{name}, newestFirst...)
		}

		alone := dibIntake(t)
		if names := dibNames(alone.doc.Branches.Items); !slices.Equal(names, newestFirst) || alone.doc.Cursor.Backlog != (dp2Backlog{}) {
			t.Fatalf("fixture: with no mail the round listed %v with backlog %+v; every branch must fit on its own", names, alone.doc.Cursor.Backlog)
		}

		mails := dyoMail(f, 25, 1200)
		got := dibIntake(t)
		if ids := disMailIDs(got.doc.Mail); got.doc.Mail.State != decision.SourceStateOK || !slices.Equal(ids, mails) {
			t.Errorf("mail state %q listed %d of %d mails, want ok and every one: mail is cut only after branches", got.doc.Mail.State, len(ids), len(mails))
		}
		if got.doc.Cursor.Backlog.Mail != 0 {
			t.Errorf("cursor.backlog.mail = %d, want 0", got.doc.Cursor.Backlog.Mail)
		}
		names := dibNames(got.doc.Branches.Items)
		k := len(names)
		if k == 0 || k >= len(newestFirst) || !slices.Equal(names, newestFirst[:k]) {
			t.Fatalf("listed branches %v, want a non-empty proper newest-first prefix of %v: the branches alone fit, so only mail can have pushed some out", names, newestFirst)
		}
		for _, it := range got.doc.Branches.Items {
			if it.Truncated || len(it.Paths) != len(pathsOf[it.Name]) {
				t.Errorf("%s listed truncated %v with %d of %d paths, want whole", it.Name, it.Truncated, len(it.Paths), len(pathsOf[it.Name]))
			}
		}
		if want := len(newestFirst) - k; got.doc.Cursor.Backlog.Branches != want {
			t.Errorf("cursor.backlog.branches = %d, want %d", got.doc.Cursor.Backlog.Branches, want)
		}
		next := 1
		for _, p := range pathsOf[newestFirst[k]] {
			next += dibPathEntryLen(p, 2) + 1
		}
		if len(got.out)+next-dibSlack <= dibBudget {
			t.Errorf("round is %d bytes and stopped before %s, whose listing needs at least %d more: it would have fit", len(got.out), newestFirst[k], next)
		}
	})

	t.Run("mail yields before prs", func(t *testing.T) {
		listing := drfLongPRListing(290)
		f, _ := dibSetup(t, listing...)
		prsLen := dyoLen(t, dyoPRItems(listing))
		mails := dyoMail(f, 30, 1000)
		mailLen := 0
		for _, id := range mails {
			mailLen += dyoMailItemLen(t, f, id) + 1
		}
		if prsLen+dyoMargin > dibBudget || mailLen+dyoMargin > dibBudget || prsLen+mailLen <= dibBudget {
			t.Fatalf("fixture: prs items %d bytes, mail items %d bytes; each must fit the %d-byte budget alone and not together", prsLen, mailLen, dibBudget)
		}

		got := dibIntake(t)
		if got.doc.PRs.State != decision.SourceStateOK || len(got.doc.PRs.Items) != len(listing) {
			t.Errorf("prs state %q error %q with %d of %d items, want ok and every item: mail yields first", got.doc.PRs.State, got.doc.PRs.Error, len(got.doc.PRs.Items), len(listing))
		}
		ids := disMailIDs(got.doc.Mail)
		k := len(ids)
		if got.doc.Mail.State != decision.SourceStateOK || k >= len(mails) || !slices.Equal(ids, mails[:k]) {
			t.Fatalf("mail state %q listed %d of %d, want ok and a proper oldest-first prefix: mail is cut from its tail", got.doc.Mail.State, k, len(mails))
		}
		if want := len(mails) - k; got.doc.Cursor.Backlog.Mail != want {
			t.Errorf("cursor.backlog.mail = %d, want %d (the cut mails)", got.doc.Cursor.Backlog.Mail, want)
		}
		if next := dyoMailItemLen(t, f, mails[k]) + 1; len(got.out)+next-dyoMargin <= dibBudget {
			t.Errorf("round is %d bytes and cut mail %s of %d bytes although it fit", len(got.out), mails[k], next)
		}
	})

	t.Run("prs yields before stale and agents", func(t *testing.T) {
		listing := drfLongPRListing(150)
		f, _ := dibSetup(t, listing...)
		ids := dyoMergedDecisions(t, f, 1001, 200)
		unlinked := make([]dp2PRUnlinked, 0, len(ids))
		for i, id := range ids {
			unlinked = append(unlinked, dp2PRUnlinked{Decision: id, PR: 1001 + i, Comments: []string{}})
		}
		prsLen := dyoLen(t, dyoPRItems(listing)) + dyoLen(t, unlinked)

		got := dibIntake(t)
		dyoAssertCut(t, "prs", got.doc.PRs.State, got.doc.PRs.Error, len(got.doc.PRs.Items))
		if got.doc.Stale.State != decision.SourceStateOK || !slices.Equal(disStaleIDs(got.doc.Stale), disSorted(ids...)) {
			t.Errorf("stale state %q error %q with %d of %d items, want ok and every one", got.doc.Stale.State, got.doc.Stale.Error, len(got.doc.Stale.Items), len(ids))
		}
		if got.doc.Agents.State != decision.SourceStateOK || len(got.doc.Agents.Decisions) != len(ids) {
			t.Errorf("agents state %q error %q with %d of %d decisions, want ok and every one", got.doc.Agents.State, got.doc.Agents.Error, len(got.doc.Agents.Decisions), len(ids))
		}
		staleLen, agentsLen := dyoSectionLen(t, got.raw, "stale"), dyoSectionLen(t, got.raw, "agents")
		if len(got.out)-staleLen+prsLen+dyoMargin > dibBudget || len(got.out)-agentsLen+prsLen+dyoMargin > dibBudget {
			t.Errorf("fixture: round %d bytes, prs items %d, stale %d, agents %d; prs must fit beside either one, or the order is not tested",
				len(got.out), prsLen, staleLen, agentsLen)
		}
	})

	t.Run("stale yields before agents", func(t *testing.T) {
		f, _ := dibSetup(t)
		ids := dyoMergedDecisions(t, f, 1, 450)
		stale := make([]dp2StaleItem, 0, len(ids))
		for i, id := range ids {
			stale = append(stale, dp2StaleItem{ID: id, Reason: fmt.Sprintf("pull request #%d is merged", i+1)})
		}
		staleLen := dyoLen(t, stale)

		got := dibIntake(t)
		// prs is cut first even with nothing listed, so its cut is part of reaching stale.
		dyoAssertCut(t, "prs", got.doc.PRs.State, got.doc.PRs.Error, len(got.doc.PRs.Items))
		dyoAssertCut(t, "stale", got.doc.Stale.State, got.doc.Stale.Error, len(got.doc.Stale.Items))
		if got.doc.Agents.State != decision.SourceStateOK || len(got.doc.Agents.Decisions) != len(ids) {
			t.Errorf("agents state %q error %q with %d of %d decisions, want ok and every one", got.doc.Agents.State, got.doc.Agents.Error, len(got.doc.Agents.Decisions), len(ids))
		}
		if agentsLen := dyoSectionLen(t, got.raw, "agents"); len(got.out)-agentsLen+staleLen+dyoMargin > dibBudget {
			t.Errorf("fixture: round %d bytes, agents %d, stale items %d; stale must fit without agents, or the order is not tested",
				len(got.out), agentsLen, staleLen)
		}
	})
}

// dyoMargin covers the section stubs and cursor digits that differ between the measured round
// and the one the arithmetic stands in for; every item it is compared against is far larger.
const dyoMargin = 256

// dyoMail stays within decisionIntakeMailMax, so only the budget can cut what it seeds.
func dyoMail(f *dlFix, n, subjectLen int) []string {
	f.t.Helper()
	if n > decisionIntakeMailMax {
		f.t.Fatalf("fixture: %d mails exceed the %d listing cap", n, decisionIntakeMailMax)
	}
	ids := make([]string, 0, n)
	for i := range n {
		ids = append(ids, disMail(f, "supervisor", "alice", fmt.Sprintf("%03d %s", i, strings.Repeat("s", subjectLen))))
	}
	return ids
}

func dyoMailItemLen(t *testing.T, f *dlFix, id string) int {
	t.Helper()
	iss, err := f.store.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return dyoLen(t, dp2MailItem{ID: id, From: "alice", To: iss.Assignee, Subject: iss.Title})
}

func dyoPRItems(listing []openPR) []dp2PRItem {
	items := make([]dp2PRItem, 0, len(listing))
	for _, pr := range listing {
		items = append(items, dp2PRItem{Number: pr.Number, Head: pr.HeadRefName, UpdatedAt: pr.UpdatedAt.Format(time.RFC3339), Updated: true})
	}
	return items
}

// dyoMergedDecisions raises n open decisions whose pull requests #first..#first+n-1 all read
// MERGED, so each one is listed both in stale and in agents. A merged pull request is never in the
// round's open listing, so first must put them outside it.
func dyoMergedDecisions(t *testing.T, f *dlFix, first, n int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := range n {
		ids = append(ids, disRaise(f, decision.KindReview, fmt.Sprintf("Review %03d", i), "supervisor", decision.Run{}, "", first+i))
	}
	last := first + n - 1
	stubItemStates(t, func(repo string, num int, source string) (string, error) {
		if repo != "acme/widgets" || source != "pr" || num < first || num > last {
			t.Errorf("ghItemState(%q, %d, %q), want acme/widgets pr #%d..#%d", repo, num, source, first, last)
			return "", fmt.Errorf("unexpected ghItemState(%q, %d, %q)", repo, num, source)
		}
		return "MERGED", nil
	})
	return ids
}

func dyoAssertCut(t *testing.T, source, state, errText string, items int) {
	t.Helper()
	if state != decision.SourceStateError || !strings.Contains(errText, "cut by the 64 KB budget") || items != 0 {
		t.Errorf("%s state %q error %q with %d items, want error naming the 64 KB cut and no items", source, state, errText, items)
	}
}

func dyoLen(t *testing.T, v any) int {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return len(b)
}

func dyoSectionLen(t *testing.T, raw []byte, name string) int {
	t.Helper()
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		t.Fatalf("intake is not a JSON object: %v", err)
	}
	return len(top[name])
}

func TestDecisionIntake_BacklogBranchesAndBytes(t *testing.T) {
	f, r := dibSetup(t)

	type spec struct {
		head  string
		paths map[string]int
		bytes int
	}
	specs := map[string]spec{}
	var newestFirst []string
	// Big and tiny branches alternate, so a round that skipped a branch that does not fit would
	// usually find a later one that does: the listed set must still be a newest-first prefix.
	for i := range 30 {
		n := 1
		if i%2 == 0 {
			n = 40
		}
		files := map[string]string{}
		s := spec{paths: map[string]int{}}
		for k := range n {
			p := fmt.Sprintf("docs/b%02d/%s-%02d.md", i, strings.Repeat("backlog-segment-", 5), k)
			body := strings.Repeat("b", i+k+1) + "\n"
			files[p] = body
			s.paths[p] = len(body)
			s.bytes += len(body)
		}
		name := fmt.Sprintf("feat/b%02d", i)
		s.head = dibBranchAt(r, name, files, dibDate(1+i/24, i%24))
		specs[name] = s
		newestFirst = append([]string{name}, newestFirst...)
	}

	remaining := slices.Clone(newestFirst)
	merged := map[string]string{}
	rounds := 0
	for len(remaining) > 0 {
		rounds++
		if rounds > 6 {
			t.Fatalf("still %d branches unlisted after 6 rounds: %v", len(remaining), remaining)
		}
		if rounds > 1 {
			// sweep merges the new heads into the previous record's; seeding does it here.
			dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: maps.Clone(merged)}))
		}
		got := dibIntake(t)
		names := dibNames(got.doc.Branches.Items)
		if len(names) == 0 {
			t.Fatalf("round %d listed nothing with %d branches moved", rounds, len(remaining))
		}
		if len(names) > len(remaining) || !slices.Equal(names, remaining[:len(names)]) {
			t.Fatalf("round %d listed %v, want a newest-first prefix of the moved branches %v", rounds, names, remaining)
		}
		heads := map[string]string{}
		for _, it := range got.doc.Branches.Items {
			s := specs[it.Name]
			if it.Truncated || it.OmittedPaths != 0 || it.Head != s.head {
				t.Errorf("round %d %s = truncated %v omitted %d head %s, want whole listing at %s", rounds, it.Name, it.Truncated, it.OmittedPaths, it.Head, s.head)
			}
			if p := dibPaths(t, it); !maps.Equal(p, s.paths) {
				t.Errorf("round %d %s paths differ from what it added", rounds, it.Name)
			}
			heads[it.Name] = it.Head
			merged[it.Name] = it.Head
		}
		if !maps.Equal(got.doc.Cursor.Heads, heads) {
			t.Errorf("round %d cursor.heads = %v, want exactly the listed heads %v", rounds, got.doc.Cursor.Heads, heads)
		}
		rest := remaining[len(names):]
		wantBacklog := dp2Backlog{Branches: len(rest)}
		for _, name := range rest {
			wantBacklog.Bytes += specs[name].bytes
		}
		if got.doc.Cursor.Backlog != wantBacklog {
			t.Errorf("round %d cursor.backlog = %+v, want %+v (the moved, unlisted branches)", rounds, got.doc.Cursor.Backlog, wantBacklog)
		}
		if len(rest) > 0 {
			next := 0
			for p, n := range specs[rest[0]].paths {
				next += dibPathEntryLen(p, n) + 1
			}
			if len(got.out)+next-dibSlack <= dibBudget {
				t.Errorf("round %d is %d bytes and stopped before %s (%d bytes of paths) although it fit", rounds, len(got.out), rest[0], next)
			}
		}
		remaining = rest
	}
	if rounds < 2 {
		t.Errorf("every branch fit in one round: the fixture no longer exceeds the budget")
	}
	if len(merged) != len(specs) {
		t.Errorf("%d of %d branches were listed over %d rounds", len(merged), len(specs), rounds)
	}
}

func TestDecisionIntake_OutlineAndSectionAtHead(t *testing.T) {
	_, r := dibSetup(t)
	dibCommitAt(r, "main", map[string]string{"docs/x.md": "# Title\n\nIntro on main.\n\n## Alpha\n\nAlpha body on main.\n\n" +
		"## Beta\n\nBeta body on main.\n\n## Gamma\n\nGamma body on main.\n"}, "main x", dibDate(1, 0))
	r.push("main")

	pre := "Preface added by the branch.\n"
	alpha := "Alpha line added by the branch.\n~~~\n## alpha fenced, not a heading\n~~~\n"
	beta := "Beta line added <&> before the fence.\n```bash\n# not a heading\n```\nBeta line added after the fence.\n"
	var g strings.Builder
	for i := range 160 {
		fmt.Fprintf(&g, "g%s <&> gamma line %04d\n", strings.Repeat("€", 100), i)
	}
	gamma := g.String()
	text := pre + "# Title\n\nIntro on main.\n\n## Alpha\n\nAlpha body on main.\n" + alpha + "\n## Beta\n\nBeta body on main.\n" +
		beta + "\n## Gamma\n\nGamma body on main.\n" + gamma
	oldHead := dibBranchAt(r, "feat/x", map[string]string{"docs/x.md": text}, dibDate(2, 0))
	r.fetch()
	rec := dp2RecordGit(t)

	out := dibMode(t, "--outline", "feat/x", "docs/x.md")
	o, keys := dp2JSON[dp2OutlineDoc](t, out)
	if !slices.Equal(keys, []string{"branch", "head", "headings", "path"}) {
		t.Errorf("outline keys = %v, want [branch head headings path]", keys)
	}
	if o.Branch != "feat/x" || o.Path != "docs/x.md" || o.Head != oldHead {
		t.Errorf("outline branch %q path %q head %q, want feat/x docs/x.md %s", o.Branch, o.Path, o.Head, oldHead)
	}
	// Title (n=1) gained nothing; fenced "#" lines are not headings, so Gamma stays n=4.
	want := []dp2Heading{
		{N: 0, Heading: "", AddedBytes: len(pre), Preview: pre},
		{N: 2, Heading: "Alpha", AddedBytes: len(alpha), Preview: alpha},
		{N: 3, Heading: "Beta", AddedBytes: len(beta), Preview: beta},
		{N: 4, Heading: "Gamma", AddedBytes: len(gamma), Preview: dibRuneCut(gamma, 240)},
	}
	if !slices.Equal(o.Headings, want) {
		t.Errorf("outline headings =\n%+v\nwant\n%+v", o.Headings, want)
	}
	if len(dibRuneCut(gamma, 240)) != 238 {
		t.Fatalf("fixture: gamma's 240th byte must split a rune")
	}
	if !strings.Contains(out, "<&>") {
		t.Errorf("outline escapes <&>; want them literal:\n%s", out)
	}

	beta3 := dibMode(t, "--json", "--section", "feat/x", "docs/x.md", "3")
	s3, keys := dp2JSON[dp2SectionDoc](t, beta3)
	if s3.Text != beta || s3.N != 3 || s3.Offset != 0 || s3.NextOffset != nil || s3.Head != oldHead {
		t.Errorf("section 3 = %+v, want the whole Beta text, no next_offset", s3)
	}
	if !slices.Equal(keys, []string{"branch", "head", "n", "offset", "path", "text"}) {
		t.Errorf("final section keys = %v, want next_offset absent", keys)
	}

	first, keys := dp2JSON[dp2SectionDoc](t, dibMode(t, "--section", "feat/x", "docs/x.md", "4"))
	if !slices.Equal(keys, []string{"branch", "head", "n", "next_offset", "offset", "path", "text"}) {
		t.Errorf("section keys = %v, want next_offset present while text remains", keys)
	}
	if first.Branch != "feat/x" || first.Path != "docs/x.md" || first.Head != oldHead || first.N != 4 || first.Offset != 0 {
		t.Fatalf("first section = branch %q path %q head %q n %d offset %d", first.Branch, first.Path, first.Head, first.N, first.Offset)
	}
	if first.NextOffset == nil {
		t.Fatalf("section 4 holds %d bytes but the first piece carries no next_offset", len(gamma))
	}

	// A new commit lands and is fetched: the continuation still reads the echoed head.
	newHead := dibCommitAt(r, "feat/x", map[string]string{"docs/x.md": text + "g-new line on the new head\n"}, "more", dibDate(3, 0))
	r.push("feat/x")
	r.fetch()

	pieces := []string{first.Text}
	offset := *first.NextOffset
	for i := 0; ; i++ {
		if i > 30 {
			t.Fatalf("section 4 did not finish after 30 continuations")
		}
		s, keys := dp2JSON[dp2SectionDoc](t, dibMode(t, "--section", "feat/x", "docs/x.md", "4",
			"--offset", strconv.Itoa(offset), "--head", oldHead))
		if s.Head != oldHead || s.Offset != offset || s.Text == "" {
			t.Fatalf("continuation at %d: head %q offset %d text %d bytes; want head %s, same offset, progress", offset, s.Head, s.Offset, len(s.Text), oldHead)
		}
		pieces = append(pieces, s.Text)
		if s.NextOffset == nil {
			if !slices.Equal(keys, []string{"branch", "head", "n", "offset", "path", "text"}) {
				t.Errorf("final section keys = %v", keys)
			}
			break
		}
		if *s.NextOffset != offset+len(s.Text) {
			t.Fatalf("next_offset %d, want %d", *s.NextOffset, offset+len(s.Text))
		}
		offset = *s.NextOffset
	}
	for i, p := range pieces {
		if !utf8.ValidString(p) {
			t.Errorf("piece %d is not valid UTF-8: a cut split a rune", i)
		}
	}
	if joined := strings.Join(pieces, ""); joined != gamma {
		t.Errorf("concatenated pieces (%d bytes in %d pieces) differ from the text added under Gamma at the old head (%d bytes)",
			len(joined), len(pieces), len(gamma))
	}
	if len(pieces) < 3 {
		t.Errorf("section 4 came back in %d pieces, want at least 3 for %d bytes", len(pieces), len(gamma))
	}

	mid, _ := dp2JSON[dp2SectionDoc](t, dibMode(t, "--section", "feat/x", "docs/x.md", "4", "--offset", "2", "--head", oldHead))
	if mid.Offset != 1 || !strings.HasPrefix(mid.Text, "€") {
		t.Errorf("offset 2 splits a rune: got offset %d text %.12q, want it moved back to 1", mid.Offset, mid.Text)
	}
	if cur, _ := dp2JSON[dp2SectionDoc](t, dibMode(t, "--section", "feat/x", "docs/x.md", "4")); cur.Head != newHead {
		t.Errorf("without --head the section reads %q, want the fetched head %s", cur.Head, newHead)
	}
	for _, argv := range rec.argvs() {
		if strings.HasPrefix(argv, "fetch") {
			t.Errorf("--outline/--section ran `%s`; these modes do not fetch", argv)
		}
	}
}

func TestDecisionIntake_RecordedHeadAfterMergeOfDefault(t *testing.T) {
	f, r := dibSetup(t)

	h1 := dibBranchAt(r, "feat/a", map[string]string{"docs/a1.md": "# A1\n"}, dibDate(1, 0))
	dibCommitAt(r, "main", map[string]string{"docs/main.md": "# landed on main\n"}, "main moves", dibDate(2, 0))
	r.push("main")
	r.mergeDefaultInto("feat/a")
	a2 := "# A2\n\nafter merging main\n"
	h2 := dibCommitAt(r, "feat/a", map[string]string{"docs/a2.md": a2}, "a2", dibDate(3, 0))
	r.push("feat/a")
	if _, code := r.gitExit(r.work, nil, "merge-base", "--is-ancestor", h1, h2); code != 0 {
		t.Fatalf("fixture: H1 must be an ancestor of H2")
	}

	// Rewritten history: the recorded head is no longer an ancestor (exit 1), so the
	// three-dot set alone applies; G1..G2 would miss the re-added g1.
	g1Body := "# G1\n"
	g1 := dibBranchAt(r, "feat/g", map[string]string{"docs/g1.md": g1Body}, dibDate(4, 0))
	r.git(r.work, "reset", "-q", "--hard", "origin/main")
	g2Body := "# G2\n"
	dibCommitAt(r, "feat/g", map[string]string{"docs/g1.md": g1Body, "docs/g2.md": g2Body}, "rewrite", dibDate(5, 0))
	r.forcePush("feat/g")

	// A recorded head the repository does not hold: merge-base exits 128 (Gotcha 3).
	fBody1, fBody2 := "# F1\n", "# F2\n"
	dibBranchAt(r, "feat/f", map[string]string{"docs/f1.md": fBody1}, dibDate(6, 0))
	dibCommitAt(r, "feat/f", map[string]string{"docs/f2.md": fBody2}, "f2", dibDate(7, 0))
	r.push("feat/f")

	dp2SeedCursor(t, f, dp2Cursor(decision.Cursor{Heads: map[string]string{
		"feat/a": h1, "feat/g": g1, "feat/f": "0123456789abcdef0123456789abcdef01234567"}}))
	got := dibIntake(t)
	if got.doc.Branches.State != decision.SourceStateOK {
		t.Fatalf("branches state %q error %q, want ok: an unknown recorded head is 'not an ancestor', not an error",
			got.doc.Branches.State, got.doc.Branches.Error)
	}
	items := got.doc.Branches.Items
	if p := dibPaths(t, dibItem(t, items, "feat/a")); !maps.Equal(p, map[string]int{"docs/a2.md": len(a2)}) {
		t.Errorf("feat/a paths = %v, want only docs/a2.md: recorded..new ∩ three-dot drops main's docs/main.md and the read docs/a1.md", p)
	}
	if p := dibPaths(t, dibItem(t, items, "feat/g")); !maps.Equal(p, map[string]int{"docs/g1.md": len(g1Body), "docs/g2.md": len(g2Body)}) {
		t.Errorf("feat/g paths = %v, want the three-dot set {g1, g2}: the recorded head is not an ancestor", p)
	}
	if p := dibPaths(t, dibItem(t, items, "feat/f")); !maps.Equal(p, map[string]int{"docs/f1.md": len(fBody1), "docs/f2.md": len(fBody2)}) {
		t.Errorf("feat/f paths = %v, want the three-dot set {f1, f2}: an unknown recorded head is not an ancestor", p)
	}
	if h := got.doc.Cursor.Heads["feat/a"]; h != h2 {
		t.Errorf("cursor.heads[feat/a] = %q, want %s", h, h2)
	}
}

func TestDecisionIntake_RejectsUnsafeBranchNames(t *testing.T) {
	_, r := dibSetup(t)

	rec := dp2RecordGit(t)
	for _, tc := range []struct {
		name   string
		ok     bool
		viaGit bool
	}{
		{"feat/ok", true, true},
		{"main", true, true},
		{"af/x-123", true, true},
		{"release/1.2_x", true, true},
		{"", false, false},
		{"-feat", false, false},
		{"feat..x", false, false},
		{"feat@{x", false, false},
		{"feat;x", false, false},
		{"feat$x", false, false},
		{"feat+ü", false, false},
		{"feat x", false, false},
		{"HEAD", false, true},
		{"feat/x.lock", false, true},
		{"feat/.hidden", false, true},
		{"feat.", false, true},
		{"feat//x", false, true},
		{"feat/", false, true},
	} {
		before := len(rec.all())
		if got := decisionBranchNameOK(tc.name); got != tc.ok {
			t.Errorf("decisionBranchNameOK(%q) = %v, want %v", tc.name, got, tc.ok)
		}
		var argvs []string
		for _, c := range rec.all()[before:] {
			argvs = append(argvs, c.argv())
		}
		want := []string(nil)
		if tc.viaGit {
			want = []string{"check-ref-format --branch " + tc.name}
		}
		if !slices.Equal(argvs, want) {
			t.Errorf("decisionBranchNameOK(%q) ran git %q, want %q", tc.name, argvs, want)
		}
	}

	ok := dibBranchAt(r, "feat/ok", map[string]string{"docs/ok.md": "# ok\n"}, dibDate(1, 0))
	unsafe := []string{"feat$x", "feat+ü", "feat;x"}
	for i, name := range unsafe {
		dibBranchAt(r, name, map[string]string{"docs/u.md": "# unsafe\n"}, dibDate(2+i, 0))
	}

	before := len(rec.all())
	got := dibIntake(t)
	br := got.doc.Branches
	refused := slices.Clone(br.Refused)
	sort.Strings(refused)
	if !slices.Equal(refused, unsafe) {
		t.Errorf("branches.refused = %v, want %v", br.Refused, unsafe)
	}
	if br.State != decision.SourceStateError {
		t.Errorf("branches.state = %q, want error while a refused name exists (Gotcha 34)", br.State)
	}
	for _, name := range unsafe {
		if !strings.Contains(br.Error, name) {
			t.Errorf("branches.error %q does not name %q", br.Error, name)
		}
	}
	if keys := dibBranchesKeys(t, got.raw); !slices.Equal(keys, []string{"error", "items", "refused", "state"}) {
		t.Errorf("branches keys = %v, want [error items refused state]", keys)
	}
	// The readable branch is still listed for the supervisor, but a source in error advances nothing.
	if names := dibNames(br.Items); !slices.Equal(names, []string{"feat/ok"}) {
		t.Errorf("listed branches = %v, want [feat/ok]", names)
	}
	if s := got.doc.Cursor.Sources[decision.SourceBranches]; s != decision.SourceStateError {
		t.Errorf("cursor.sources.branches = %q, want error", s)
	}
	if len(got.doc.Cursor.Heads) != 0 {
		t.Errorf("cursor.heads = %v, want none while branches is in error (m-2.9)", got.doc.Cursor.Heads)
	}
	if got.doc.Mail.State != decision.SourceStateOK {
		t.Errorf("mail.state = %q: a refused branch name must not touch the mail source", got.doc.Mail.State)
	}
	for _, c := range rec.all()[before:] {
		for _, name := range unsafe {
			if slices.ContainsFunc(c.Args, func(a string) bool { return strings.Contains(a, name) }) {
				t.Errorf("git %s carries the refused name %q", c.argv(), name)
			}
		}
	}

	// Positive control: with the unsafe names gone the same branch reads ok and its head advances.
	for _, name := range unsafe {
		r.deleteRemote(name)
	}
	again := dibIntake(t)
	if again.doc.Branches.State != decision.SourceStateOK || len(again.doc.Branches.Refused) != 0 {
		t.Errorf("after deleting the unsafe branches: state %q refused %v error %q, want ok",
			again.doc.Branches.State, again.doc.Branches.Refused, again.doc.Branches.Error)
	}
	if !maps.Equal(again.doc.Cursor.Heads, map[string]string{"feat/ok": ok}) {
		t.Errorf("after deleting the unsafe branches: cursor.heads = %v, want feat/ok=%s", again.doc.Cursor.Heads, ok)
	}
	if s := again.doc.Cursor.Sources[decision.SourceBranches]; s != decision.SourceStateOK {
		t.Errorf("after deleting the unsafe branches: cursor.sources.branches = %q, want ok", s)
	}
}
