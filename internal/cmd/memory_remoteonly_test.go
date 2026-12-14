package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/memory"
)

// The marker, count line and file paths are spelled out rather than read from the constants and
// path helpers under test: an expectation derived from the code cannot catch a fault in it.
const mrMarker = "[recorded while remote-only delivery was on; it is off now, so open pull requests as your steps say]"

func mrCountLine(n int) string {
	return fmt.Sprintf("%d marked: recorded while remote-only delivery was on; it is off now, so open pull requests as your steps say", n)
}

func mrStatePath(root string) string { return filepath.Join(root, ".agentfactory", ".remoteonly") }

func mrLogPath(root string) string { return filepath.Join(root, ".agentfactory", ".remoteonly.log") }

func mrLogLine(at time.Time, state string) string {
	return at.UTC().Format(time.RFC3339Nano) + " operator cli " + state
}

func mrWriteLog(t *testing.T, root string, lines ...string) {
	t.Helper()
	writeFixtureFile(t, mrLogPath(root), strings.Join(lines, "\n")+"\n")
}

func mrWriteState(t *testing.T, root, state string) {
	t.Helper()
	writeFixtureFile(t, mrStatePath(root), state+"\n")
}

// mrWindow is one closed on-interval. Its start carries a sub-second part, because the toggle log
// is nanosecond while a note's Created is stored to the second.
type mrWindow struct{ start, end time.Time }

func mrWindowFor(now time.Time) mrWindow {
	start := now.Add(-10 * 24 * time.Hour).Truncate(time.Second).Add(700 * time.Millisecond)
	return mrWindow{start: start, end: start.Add(48 * time.Hour)}
}

func mrClosedLog(t *testing.T, root string, w mrWindow) {
	t.Helper()
	mrWriteLog(t, root, mrLogLine(w.start, "on"), mrLogLine(w.end, "off"))
}

func mrMarkedEntry(id string) string { return mrMarker + "\n- [" + id + "] " }

// mrAfterHeaders is what show prints after the blank line that ends its header block.
func mrAfterHeaders(t *testing.T, out string) string {
	t.Helper()
	i := strings.Index(out, "\n\n")
	if i < 0 {
		t.Fatalf("show printed no blank line after its headers:\n%s", out)
	}
	return out[i+2:]
}

// mrRowsByID indexes every line after the header by its ID column, so a lookup still works when
// the last line is a count or overflow line rather than a row.
func mrRowsByID(out string) map[string]string {
	rows := map[string]string{}
	for _, line := range listTextLines(out)[1:] {
		rows[listRowID(line)] = line
	}
	return rows
}

const mrDeepFiller = "lorem ipsum dolor sit amet consectetur adipiscing elit sed do eiusmod tempor "

// mrWindowNotes is a vault whose four pull-request-bearing notes all fall inside one interval —
// one in the same second as the `on` line, one whose match lies past the 400-rune excerpt, and a
// pin — plus a fifth inside the interval that mentions nothing.
type mrWindowNotes struct {
	same, in, deep, pin, plain string
	inBody                     string
	pinCreated                 time.Time
	pinSubject                 string
}

func mrSeedWindowNotes(t *testing.T, root string, w mrWindow) mrWindowNotes {
	t.Helper()
	f := mrWindowNotes{
		inBody:     "# inside note\n\nuse gh pr create here\n",
		pinCreated: w.start.Add(3 * time.Hour).Truncate(time.Second),
		pinSubject: "plain ruling subject",
	}
	deepBody := "# deep note\n\n" + strings.Repeat(mrDeepFiller, 6) + "then open the pull request\n"
	if strings.Index(deepBody, "pull request") <= memory.DefaultExcerptChars {
		t.Fatalf("the deep note's match sits inside the excerpt, so the full-body rule is untested")
	}
	f.same = seedNote(t, root, "alice", memory.Note{ID: "mr-same", Type: memory.TypeGotcha, Created: w.start.Truncate(time.Second), Body: "# same second note\n\nopen a pull request for this\n"})
	f.in = seedNote(t, root, "alice", memory.Note{ID: "mr-in", Type: memory.TypeGotcha, Created: w.start.Add(time.Hour), Body: f.inBody})
	f.deep = seedNote(t, root, "alice", memory.Note{ID: "mr-deep", Type: memory.TypeGotcha, Created: w.start.Add(2 * time.Hour), Body: deepBody})
	f.pin = seedNote(t, root, "alice", memory.Note{ID: "mr-pin", Created: f.pinCreated, Body: "# " + f.pinSubject + "\n\nthis stands for every pull request\n", Standing: true})
	f.plain = seedNote(t, root, "alice", memory.Note{ID: "mr-plain", Type: memory.TypeGotcha, Created: w.start.Add(4 * time.Hour), Body: "# plain inside note\n\nnothing to see\n"})
	return f
}

func TestMemoryRemoteonly_MarkedOnlyWhileOff(t *testing.T) {
	if remoteonlyNoteMarker != mrMarker {
		t.Errorf("remoteonlyNoteMarker is %q, want the design's text %q", remoteonlyNoteMarker, mrMarker)
	}
	factoryRoot, aliceDir := setupMemoryFixture(t)
	now := time.Now().UTC()
	w := mrWindowFor(now)
	f := mrSeedWindowNotes(t, factoryRoot, w)
	mrClosedLog(t, factoryRoot, w)
	mrWriteState(t, factoryRoot, "off")
	asAgentAt(t, aliceDir, "")

	block := checkInject(t, aliceDir, "")
	for _, id := range []string{f.same, f.in, f.deep} {
		if !strings.Contains(block, mrMarkedEntry(id)) {
			t.Errorf("note %s was recorded inside the interval and mentions a pull request, but is served without the marker line above it:\n%s", id, block)
		}
	}
	if want := mrMarker + "\n" + pinLineFor(f.pinCreated, f.pinSubject); !strings.Contains(block, want) {
		t.Errorf("the pinned note is served without the marker line above its pinned line:\nwant %q in\n%s", want, block)
	}
	if strings.Contains(block, mrMarkedEntry(f.plain)) {
		t.Errorf("note %s mentions no pull request yet is marked:\n%s", f.plain, block)
	}
	if got := strings.Count(block, mrMarker); got != 4 {
		t.Errorf("the block carries %d marker lines, want 4 (one per matching served note)", got)
	}

	mrWriteLog(t, factoryRoot, mrLogLine(w.start, "on"), mrLogLine(w.end, "off"), mrLogLine(now.Add(-time.Hour), "on"))
	mrWriteState(t, factoryRoot, "on")
	block = checkInject(t, aliceDir, "")
	if !strings.Contains(block, "- ["+f.in+"] ") {
		t.Fatalf("with the mode on the block no longer serves %s, so the no-marker assertion is vacuous:\n%s", f.in, block)
	}
	if strings.Contains(block, mrMarker) {
		t.Errorf("the marker was added while the mode is on:\n%s", block)
	}

	pr := func(created time.Time) memory.Note {
		return memory.Note{Created: created, Body: "# a note\n\nopen a pull request\n"}
	}
	interval := []remoteonlyInterval{{Start: w.start, End: w.end}}
	second := mrWindow{start: w.end.Add(24 * time.Hour), end: w.end.Add(48 * time.Hour)}
	two := []remoteonlyInterval{{Start: w.start, End: w.end}, {Start: second.start, End: second.end}}
	for _, tc := range []struct {
		name      string
		n         memory.Note
		intervals []remoteonlyInterval
		on        bool
		want      bool
	}{
		{"the mode is on", pr(w.start.Add(time.Hour).Truncate(time.Second)), interval, true, false},
		{"no intervals", pr(w.start.Add(time.Hour).Truncate(time.Second)), nil, false, false},
		{"created in the second of the on line", pr(w.start.Truncate(time.Second)), interval, false, true},
		{"created the second before the on line", pr(w.start.Truncate(time.Second).Add(-time.Second)), interval, false, false},
		{"created in the second of the off line", pr(w.end.Truncate(time.Second)), interval, false, true},
		{"created the second after the off line", pr(w.end.Truncate(time.Second).Add(time.Second)), interval, false, false},
		{"inside the second of two intervals", pr(second.start.Add(time.Hour).Truncate(time.Second)), two, false, true},
		{"between two intervals", pr(w.end.Add(12 * time.Hour).Truncate(time.Second)), two, false, false},
		{"inside with no match", memory.Note{Created: w.start.Add(time.Hour).Truncate(time.Second), Body: "# a note\n\nnothing to see\n"}, interval, false, false},
		{"inside, match past the excerpt", memory.Note{Created: w.start.Add(time.Hour).Truncate(time.Second), Body: strings.Repeat(mrDeepFiller, 6) + "pull request\n"}, interval, false, true},
	} {
		if got := remoteonlyMarks(tc.n, tc.intervals, tc.on); got != tc.want {
			t.Errorf("remoteonlyMarks, %s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMemoryRemoteonly_ShowAndListMark(t *testing.T) {
	factoryRoot, aliceDir := setupMemoryFixture(t)
	now := time.Now().UTC()
	w := mrWindowFor(now)
	f := mrSeedWindowNotes(t, factoryRoot, w)
	mrClosedLog(t, factoryRoot, w)
	mrWriteState(t, factoryRoot, "off")
	asAgentAt(t, aliceDir, "")

	out, err := execMemoryOut(t, "show", f.in)
	if err != nil {
		t.Fatalf("show %s: %v", f.in, err)
	}
	if !strings.HasPrefix(out, "id:       "+f.in+"\n") {
		t.Errorf("show no longer opens with its id header:\n%s", out)
	}
	if got, want := mrAfterHeaders(t, out), mrMarker+"\n"+f.inBody+"\n"; got != want {
		t.Errorf("show must print the marker line between the blank line after the headers and the body:\n got %q\nwant %q", got, want)
	}
	if got := strings.Count(out, mrMarker); got != 1 {
		t.Errorf("show prints the marker %d times, want once:\n%s", got, out)
	}
	out, err = execMemoryOut(t, "show", f.plain)
	if err != nil {
		t.Fatalf("show %s: %v", f.plain, err)
	}
	if strings.Contains(out, mrMarker) {
		t.Errorf("show marks a note that mentions no pull request:\n%s", out)
	}

	for _, args := range [][]string{nil, {"--all-rows"}} {
		out, err = execMemoryOut(t, "list", args...)
		if err != nil {
			t.Fatalf("list %v: %v", args, err)
		}
		lines := listTextLines(out)
		if last := lines[len(lines)-1]; last != mrCountLine(4) {
			t.Errorf("list %v: the last line is %q, want the count line %q", args, last, mrCountLine(4))
		}
		if got := strings.Count(out, " marked: "); got != 1 {
			t.Errorf("list %v carries %d count lines, want 1:\n%s", args, got, out)
		}
		rows := mrRowsByID(out)
		for _, id := range []string{f.same, f.in, f.deep, f.pin, f.plain} {
			if _, ok := rows[id]; !ok {
				t.Errorf("list %v: no row has %s in its ID column (the second):\n%s", args, id, out)
			}
		}
		for _, id := range []string{f.same, f.in, f.deep} {
			if !strings.Contains(rows[id], "  active (marked)  ") {
				t.Errorf("list %v: the STATUS of %s must read `active (marked)`: %q", args, id, rows[id])
			}
		}
		if !strings.Contains(rows[f.pin], "  active (pinned, marked)  ") {
			t.Errorf("list %v: a pinned, marked row's STATUS must read `active (pinned, marked)`: %q", args, rows[f.pin])
		}
		if strings.Contains(rows[f.plain], "marked") {
			t.Errorf("list %v: an unmatched note's row is marked: %q", args, rows[f.plain])
		}
	}

	out, err = execMemoryOut(t, "list", "--json")
	if err != nil {
		t.Fatalf("list --json: %v", err)
	}
	var jrows []map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &jrows); err != nil {
		t.Fatalf("list --json is not JSON: %v\n%s", err, out)
	}
	if len(jrows) != 5 {
		t.Errorf("list --json carries %d rows, want 5", len(jrows))
	}
	allowed := map[string]bool{"agent": true, "id": true, "type": true, "formula": true, "status": true, "created": true, "subject": true, "run": true}
	for _, row := range jrows {
		for key := range row {
			if !allowed[key] {
				t.Errorf("list --json row carries key %q, which is not one of today's eight", key)
			}
		}
		var status string
		_ = json.Unmarshal(row["status"], &status)
		if strings.Contains(status, "marked") {
			t.Errorf("list --json changed: a status reads %q", status)
		}
	}

	t.Run("capped", func(t *testing.T) {
		factoryRoot, aliceDir := setupMemoryFixture(t)
		now := time.Now().UTC()
		marked := map[string]bool{}
		seedListVault(t, factoryRoot, "alice", 1000, now, func(i int, n *memory.Note) {
			if i%10 == 0 {
				n.Body = strings.Replace(n.Body, "\n\nbody\n", "\n\nopen a pull request\n", 1)
				marked["alice-note-"+strings.TrimPrefix(n.ID, "list-note-")] = true
			}
		})
		mrWriteLog(t, factoryRoot, mrLogLine(now.Add(-48*time.Hour), "on"), mrLogLine(time.Now().UTC(), "off"))
		mrWriteState(t, factoryRoot, "off")
		asAgentAt(t, aliceDir, "")

		out, err := execMemoryOut(t, "list")
		if err != nil {
			t.Fatalf("list: %v", err)
		}
		if len(out) > memoryListCap {
			t.Errorf("the text output is %d B, over the %d B cap", len(out), memoryListCap)
		}
		lines := listTextLines(out)
		if len(lines) < 4 {
			t.Fatalf("want a header, rows, the count line and the overflow line, got:\n%s", out)
		}
		rows := lines[1 : len(lines)-2]
		if got := lines[len(lines)-2]; got != mrCountLine(100) {
			t.Errorf("the second-to-last line is %q, want the count of every marked row %q", got, mrCountLine(100))
		}
		if want := memoryListOverflow(1000 - len(rows)); lines[len(lines)-1] != want {
			t.Errorf("the last line is %q, want %q", lines[len(lines)-1], want)
		}
		markedShown := 0
		for _, r := range rows {
			if marked[listRowID(r)] {
				markedShown++
				if !strings.Contains(r, "  active (marked)  ") {
					t.Errorf("a marked row's STATUS must read `active (marked)`: %q", r)
				}
			} else if strings.Contains(r, "marked") {
				t.Errorf("an unmatched row is marked: %q", r)
			}
		}
		if markedShown == 0 {
			t.Errorf("the capped list shows no marked row, so the decoration is untested:\n%s", out)
		}

		full, err := execMemoryOut(t, "list", "--all-rows")
		if err != nil {
			t.Fatalf("list --all-rows: %v", err)
		}
		fullLines := listTextLines(full)
		if len(fullLines) != 1002 {
			t.Fatalf("--all-rows prints %d lines, want the header, 1000 rows and the count line", len(fullLines))
		}
		if got := fullLines[len(fullLines)-1]; got != mrCountLine(100) {
			t.Errorf("--all-rows ends with %q, want %q", got, mrCountLine(100))
		}
		for i, r := range rows {
			if r != fullLines[i+1] {
				t.Fatalf("capped row %d is %q, the full table's is %q: the cut is not a line prefix of one rendering", i, r, fullLines[i+1])
			}
		}
		k := len(rows)
		oneMore := strings.Join(fullLines[:k+2], "\n") + "\n" + mrCountLine(100) + "\n" + memoryListOverflow(1000-k-1) + "\n"
		if len(oneMore) <= memoryListCap {
			t.Errorf("one more row, the count line and the overflow line still fit (%d B): the cut is not the longest prefix", len(oneMore))
		}
	})
}

// The count line is printed under the table, so a table that fits the cap on its own can still be
// one count line too long to print whole.
func TestMemoryList_MarkedCountLineCountsAgainstTheCap(t *testing.T) {
	rowsOf := func(n, lastSubject int) []memoryListRow {
		rows := make([]memoryListRow, n)
		for i := range rows {
			subject := strings.Repeat("s", 80)
			if i == n-1 {
				subject = strings.Repeat("s", lastSubject)
			}
			rows[i] = memoryListRow{
				listed:  listed{Agent: "alice", ID: fmt.Sprintf("alice-%03d", i), Type: memory.TypeGotcha, Status: memory.StatusActive, Subject: subject},
				marked:  i == 0,
				created: pinEpoch,
			}
		}
		return rows
	}
	// The last cell of a row is never padded, so the whole rendering grows one byte per byte of
	// the last subject and a size can be reached exactly.
	rowsRendering := func(size int) []memoryListRow {
		t.Helper()
		for n := 1; ; n++ {
			lastSubject := size - len(memoryListText(rowsOf(n, 0), true))
			if lastSubject < 0 {
				break
			}
			if lastSubject > 200 {
				continue
			}
			if rows := rowsOf(n, lastSubject); len(memoryListText(rows, true)) == size {
				return rows
			}
		}
		t.Fatalf("no row count and last subject renders a marked list of exactly %d B", size)
		return nil
	}
	countLine := mrCountLine(1)

	t.Run("one byte over the cap with the count line is cut", func(t *testing.T) {
		rows := rowsRendering(memoryListCap + 1)
		out := string(memoryListText(rows, false))
		if len(out) > memoryListCap {
			t.Errorf("the text output is %d B, over the %d B cap:\n%s", len(out), memoryListCap, out)
		}
		lines := listTextLines(out)
		if len(lines) < 3 {
			t.Fatalf("want a header, rows, the count line and the overflow line, got:\n%s", out)
		}
		shown := len(lines) - 3
		if want := memoryListOverflow(len(rows) - shown); lines[len(lines)-1] != want {
			t.Errorf("the last line is %q, want %q", lines[len(lines)-1], want)
		}
		if got := lines[len(lines)-2]; got != countLine {
			t.Errorf("the second-to-last line is %q, want the count line %q", got, countLine)
		}
	})

	t.Run("exactly at the cap with the count line is printed whole", func(t *testing.T) {
		rows := rowsRendering(memoryListCap)
		if got, want := string(memoryListText(rows, false)), string(memoryListText(rows, true)); got != want {
			t.Errorf("a list that fits the cap exactly is not printed whole:\n--- got ---\n%s\n--- want ---\n%s", got, want)
		}
	})
}

func TestMemoryRemoteonly_NeverMarkedOutsideIntervalOrWithoutMatch(t *testing.T) {
	if want := `(?i:pull[- ]requests?)|\bgh\s+pr\b|\bPRs?\b|(?i:remote-?only)`; remoteonlyPRExpr != want {
		t.Errorf("remoteonlyPRExpr is %q, want the spec's %q", remoteonlyPRExpr, want)
	}
	inside := func(w mrWindow) time.Time { return w.start.Add(time.Hour).Truncate(time.Second) }
	for _, tc := range []struct {
		name    string
		created func(mrWindow) time.Time
		text    string
		marked  bool
	}{
		{"before the interval", func(w mrWindow) time.Time { return w.start.Truncate(time.Second).Add(-time.Second) }, "open a pull request", false},
		{"after the interval", func(w mrWindow) time.Time { return w.end.Truncate(time.Second).Add(time.Second) }, "open a pull request", false},
		{"inside, prs", inside, "prs", false},
		{"inside, PR_URL", inside, "PR_URL", false},
		{"inside, a pr here", inside, "a pr here", false},
		{"inside, APR", inside, "APR", false},
		{"inside, SPRING", inside, "SPRING", false},
		{"inside, Pull Request", inside, "Pull Request", true},
		{"inside, pull-requests", inside, "pull-requests", true},
		{"inside, PR-123", inside, "PR-123", true},
		{"inside, gh pr create", inside, "gh pr create", true},
		{"inside, open PRs", inside, "open PRs", true},
		{"inside, Remote-Only", inside, "Remote-Only", true},
		{"inside, remoteonly", inside, "remoteonly", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			factoryRoot, aliceDir := setupMemoryFixture(t)
			w := mrWindowFor(time.Now().UTC())
			id := seedNote(t, factoryRoot, "alice", memory.Note{ID: "mr-case", Type: memory.TypeGotcha, Created: tc.created(w), Body: "# case note\n\n" + tc.text + "\n"})
			mrClosedLog(t, factoryRoot, w)
			mrWriteState(t, factoryRoot, "off")
			asAgentAt(t, aliceDir, "")

			block := checkInject(t, aliceDir, "")
			if !strings.Contains(block, "- ["+id+"] ") {
				t.Fatalf("check --inject does not serve %s:\n%s", id, block)
			}
			show, err := execMemoryOut(t, "show", id)
			if err != nil {
				t.Fatalf("show: %v", err)
			}
			list, err := execMemoryOut(t, "list")
			if err != nil {
				t.Fatalf("list: %v", err)
			}

			if !tc.marked {
				for verb, out := range map[string]string{"check --inject": block, "show": show, "list": list} {
					if strings.Contains(out, mrMarker) || strings.Contains(out, "marked") {
						t.Errorf("%s marks a note it must not mark (%s):\n%s", verb, tc.name, out)
					}
				}
				return
			}
			if !strings.Contains(block, mrMarkedEntry(id)) {
				t.Errorf("check --inject serves %q without the marker line:\n%s", tc.text, block)
			}
			if !strings.HasPrefix(mrAfterHeaders(t, show), mrMarker+"\n") {
				t.Errorf("show prints %q without the marker line above the body:\n%s", tc.text, show)
			}
			lines := listTextLines(list)
			if !strings.Contains(mrRowsByID(list)[id], "  active (marked)  ") {
				t.Errorf("list does not mark the row of %q:\n%s", tc.text, list)
			}
			if last := lines[len(lines)-1]; last != mrCountLine(1) {
				t.Errorf("list ends with %q, want %q", last, mrCountLine(1))
			}
		})
	}
}

func TestMemoryRemoteonly_NoToggleLogMarksNothing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		breakLog func(t *testing.T, root string)
	}{
		{"the toggle log is absent", func(*testing.T, string) {}},
		{"the toggle log is unreadable (a directory)", func(t *testing.T, root string) {
			if err := os.Mkdir(mrLogPath(root), 0o755); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			factoryRoot, aliceDir := setupMemoryFixture(t)
			w := mrWindowFor(time.Now().UTC())
			f := mrSeedWindowNotes(t, factoryRoot, w)
			mrWriteState(t, factoryRoot, "off")
			tc.breakLog(t, factoryRoot)
			asAgentAt(t, aliceDir, "")

			var block string
			stderr := captureStderr(t, func() { block = checkInject(t, aliceDir, "") })
			if stderr != "" {
				t.Errorf("check --inject wrote to stderr: %q", stderr)
			}
			if !strings.Contains(block, "- ["+f.in+"] ") {
				t.Fatalf("check --inject does not serve %s, so the no-marker assertion is vacuous:\n%s", f.in, block)
			}
			show, err := execMemoryOut(t, "show", f.in)
			if err != nil {
				t.Fatalf("show: %v", err)
			}
			list, err := execMemoryOut(t, "list")
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			for verb, out := range map[string]string{"check --inject": block, "show": show, "list": list} {
				if strings.Contains(out, mrMarker) || strings.Contains(out, "marked") {
					t.Errorf("%s marks a note with no readable toggle log:\n%s", verb, out)
				}
			}
		})
	}
}

// mrSnapshot is everything the three serve verbs, pin and status print for one fixture. The pins
// run first and name notes that already stand, so every verb after them reads the same vault on
// every call.
func mrSnapshot(t *testing.T, root, aliceDir string, pinIDs, showIDs []string, listArgs ...[]string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	asOperatorAt(t, root)
	for _, id := range pinIDs {
		out, err := execMemoryOut(t, "pin", id, "--agent", "alice")
		if err != nil {
			t.Fatalf("pin %s: %v\n%s", id, err, out)
		}
		snap["pin "+id] = out
	}
	asAgentAt(t, aliceDir, "")
	snap["check --inject"] = checkInject(t, aliceDir, "")
	for _, id := range showIDs {
		out, err := execMemoryOut(t, "show", id)
		if err != nil {
			t.Fatalf("show %s: %v", id, err)
		}
		snap["show "+id] = out
	}
	for _, args := range listArgs {
		out, err := execMemoryOut(t, "list", args...)
		if err != nil {
			t.Fatalf("list %v: %v", args, err)
		}
		snap[fmt.Sprintf("list %v", args)] = out
	}
	out, err := execMemoryOut(t, "status")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	snap["status"] = out
	return snap
}

func TestMemoryRemoteonly_ByteIdenticalWithoutToggleLog(t *testing.T) {
	states := []struct {
		name  string
		state string
		write bool
	}{
		{"state file absent", "", false},
		{"state off", "off", true},
		{"state on", "on", true},
		{"state Yes", "Yes", true},
	}
	setState := func(t *testing.T, root string, i int) {
		t.Helper()
		if err := os.Remove(mrStatePath(root)); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if states[i].write {
			mrWriteState(t, root, states[i].state)
		}
	}

	t.Run("small vault", func(t *testing.T) {
		factoryRoot, aliceDir := setupMemoryFixture(t)
		now := time.Now().UTC()
		ago := func(days int) time.Time { return now.Add(-time.Duration(days)*24*time.Hour - 12*time.Hour) }
		var ids []string
		for i, body := range []string{"open a pull request", "use gh pr create", "remote-only delivery", "nothing to see"} {
			ids = append(ids, seedNote(t, factoryRoot, "alice", memory.Note{
				ID: fmt.Sprintf("mr-bi-%d", i), Type: memory.TypeGotcha, Created: ago(i + 1), Body: "# note " + body + "\n\n" + body + "\n",
			}))
		}
		pin := seedNote(t, factoryRoot, "alice", memory.Note{
			ID: "mr-bi-pin", Created: ago(6), Body: "# a ruling\n\nevery pull request stands\n", Standing: true,
		})
		ids = append(ids, pin)
		asAgentAt(t, aliceDir, "")

		var base map[string]string
		for i := range states {
			setState(t, factoryRoot, i)
			snap := mrSnapshot(t, factoryRoot, aliceDir, []string{pin}, ids, nil, []string{"--json"})
			if i == 0 {
				base = snap
				continue
			}
			for k, v := range base {
				if snap[k] != v {
					t.Errorf("%s with %s differs from the state-file-absent output:\n--- absent ---\n%s\n--- %s ---\n%s", k, states[i].name, v, states[i].name, snap[k])
				}
			}
		}

		notes, err := memory.List(factoryRoot, "alice", memory.Filter{})
		if err != nil {
			t.Fatal(err)
		}
		b := memory.DefaultBudget()
		b.Now = time.Now().UTC()
		b.Formula = memoryScopeKey(aliceDir)
		served := memory.Slice(notes, b)
		var want bytes.Buffer
		renderMemoryInjection(&want, served, memoryOverflow(notes, served, b), len(memory.Pins(notes, b.Now)), b.Now)
		if got := base["check --inject"]; got != want.String() {
			t.Errorf("check --inject is not today's rendering:\n--- got ---\n%s\n--- want ---\n%s", got, want.String())
		}
		for k, v := range base {
			if strings.Contains(v, mrMarker) || strings.Contains(v, "marked") {
				t.Errorf("%s marks a note with no toggle log:\n%s", k, v)
			}
		}
	})

	t.Run("capped list", func(t *testing.T) {
		factoryRoot, aliceDir := setupMemoryFixture(t)
		now := time.Now().UTC()
		seedListVault(t, factoryRoot, "alice", 1000, now, func(i int, n *memory.Note) {
			if i%10 == 0 {
				n.Body = strings.Replace(n.Body, "\n\nbody\n", "\n\nopen a pull request\n", 1)
			}
		})
		asAgentAt(t, aliceDir, "")

		var base map[string]string
		for i := range states {
			setState(t, factoryRoot, i)
			snap := map[string]string{}
			for _, args := range [][]string{nil, {"--all-rows"}} {
				out, err := execMemoryOut(t, "list", args...)
				if err != nil {
					t.Fatalf("list %v: %v", args, err)
				}
				snap[fmt.Sprintf("list %v", args)] = out
			}
			if i == 0 {
				base = snap
				continue
			}
			for k, v := range base {
				if snap[k] != v {
					t.Errorf("%s with %s differs from the state-file-absent output", k, states[i].name)
				}
			}
		}
		lines := listTextLines(base["list []"])
		if want := memoryListOverflow(1000 - (len(lines) - 2)); lines[len(lines)-1] != want {
			t.Errorf("the capped list's last line is %q, want %q", lines[len(lines)-1], want)
		}
		if got := len(listTextLines(base["list [--all-rows]"])); got != 1001 {
			t.Errorf("--all-rows prints %d lines, want the header and 1000 rows", got)
		}
	})
}

func TestMemoryRemoteonly_InjectWithinCeiling(t *testing.T) {
	const entryCeiling = memory.DefaultTotalBytes + memoryInjectFrameBytes
	factoryRoot, aliceDir := setupMemoryFixture(t)
	pins := ceilingPins(true)
	for i := range pins {
		pins[i].note.Body += "\n\nopen a pull request\n"
	}
	seedPins(t, factoryRoot, "alice", pins)
	now := time.Now().UTC()
	for i := 0; i < memory.DefaultK; i++ {
		seedNote(t, factoryRoot, "alice", memory.Note{
			ID: fmt.Sprintf("newest-%d", i), Type: memory.TypeGotcha, Created: now.Add(-time.Duration(i+1) * time.Minute),
			Body: fmt.Sprintf("newest note %d: open a pull request", i),
		})
	}
	mrWriteLog(t, factoryRoot, mrLogLine(pinEpoch.Add(-time.Hour), "on"), mrLogLine(time.Now().UTC(), "off"))
	mrWriteState(t, factoryRoot, "off")
	asAgentAt(t, aliceDir, "")

	block := checkInject(t, aliceDir, "")
	if block == "" {
		t.Fatal("check --inject emitted nothing")
	}
	if len(block) > entryCeiling {
		t.Errorf("the block is %d B, over the %d B entry ceiling:\n%s", len(block), entryCeiling, block)
	}
	assertOneFrame(t, block)
	end := strings.Index(block, "Memory from your own past runs")
	if !strings.HasPrefix(block, "<system-reminder>\n"+pinnedHeaderText) || end < 0 {
		t.Fatalf("the block does not open with the pinned block:\n%s", block)
	}
	if pinned := block[len("<system-reminder>\n"):end]; len(pinned) > memory.DefaultStandingBytes {
		t.Errorf("the pinned block is %d B, over its %d B ceiling:\n%s", len(pinned), memory.DefaultStandingBytes, pinned)
	}
	if !strings.Contains(block, mrMarker) {
		t.Errorf("no note is marked, so the ceiling is not tested with the marker charged:\n%s", block)
	}
	if !strings.Contains(block, "standing rulings over budget:") {
		t.Errorf("marked pins at the ceiling must no longer all fit, yet no over-budget line is served:\n%s", block)
	}
}

// mrMarkedShortfall is a vault whose pins fit the standing block unmarked and overflow it once the
// marker is charged: rulings, then a freeze ruling about pull requests recorded inside a closed
// on-interval, then a newer ruling about nothing of the kind.
type mrMarkedShortfall struct {
	freeze, newest   string
	unmarked, marked int
}

// The block sizes are spelled out (header, dated lines, marker line, closing blank line) rather
// than read from memory.PinnedBlockBytes, which is what the verbs under test measure with.
func mrSeedMarkedShortfall(t *testing.T, root string, freezeStanding, newestStanding bool) mrMarkedShortfall {
	t.Helper()
	const rulings, freezeSubject, newestSubject = 23, 111, 40
	created := func(i int) time.Time { return pinEpoch.Add(time.Duration(i) * 24 * time.Hour) }
	line := func(subject int) int { return len(pinLineFor(pinEpoch, strings.Repeat("s", subject))) }
	unmarked := func(ruling int) int {
		return len(pinnedHeaderText) + rulings*line(ruling) + line(freezeSubject) + line(newestSubject) + 1
	}
	marker := len(mrMarker) + 1
	ruling := 1
	for unmarked(ruling)+marker <= 3072 {
		ruling++
	}
	if unmarked(ruling) > 3072 {
		t.Fatalf("at the shortest ruling the marker tips over, the unmarked block is already %d B, over 3072 B", unmarked(ruling))
	}

	for i := 0; i < rulings; i++ {
		seedNote(t, root, "alice", memory.Note{
			ID: fmt.Sprintf("ruling-%02d", i), Created: created(i),
			Body: "# " + paddedSubject(fmt.Sprintf("ruling %02d", i), ruling) + "\n\nwhy it stands\n", Standing: true,
		})
	}
	f := mrMarkedShortfall{unmarked: unmarked(ruling), marked: unmarked(ruling) + marker}
	f.freeze = seedNote(t, root, "alice", memory.Note{
		ID: "freeze", Created: created(rulings),
		Body: "# " + paddedSubject("freeze: no PRs on Fridays", freezeSubject) + "\n\nwhy it stands\n", Standing: freezeStanding,
	})
	f.newest = seedNote(t, root, "alice", memory.Note{
		ID: "newest", Created: created(rulings + 1),
		Body: "# " + paddedSubject("newest ruling, unrelated", newestSubject) + "\n\nwhy it stands\n", Standing: newestStanding,
	})
	mrWriteLog(t, root, mrLogLine(created(rulings).Add(-time.Hour), "on"), mrLogLine(created(rulings).Add(time.Hour), "off"))
	mrWriteState(t, root, "off")
	return f
}

func mrPinsNotShown(block string) int {
	for _, line := range strings.Split(block, "\n") {
		var n int
		if _, err := fmt.Sscanf(line, "standing rulings over budget: %d not shown", &n); err == nil {
			return n
		}
	}
	return 0
}

func TestMemoryRemoteonly_StatusReportsTheShortfallSessionStartApplies(t *testing.T) {
	factoryRoot, aliceDir := setupMemoryFixture(t)
	f := mrSeedMarkedShortfall(t, factoryRoot, true, true)
	asAgentAt(t, aliceDir, "")

	block := checkInject(t, aliceDir, "")
	notShown := mrPinsNotShown(block)
	if notShown == 0 {
		t.Fatalf("session start serves every pin, so there is no shortfall for status to report:\n%s", block)
	}

	out, err := execMemoryOut(t, "status")
	if err != nil {
		t.Fatalf("status must exit 0 with a pin fault: %v\n%s", err, out)
	}
	for _, want := range []string{
		fmt.Sprintf("pinned for alice: 25 notes, %d of 3072 B (header included)", f.marked),
		fmt.Sprintf("fault: alice's standing block is %d B, over its 3072 B ceiling; %d pins are not served", f.marked, notShown),
	} {
		if !strings.Contains(out, want) {
			t.Errorf("session start withholds %d pins of a %d B marked block, yet status is missing %q:\n%s", notShown, f.marked, want, out)
		}
	}
}

func TestMemoryRemoteonly_StatusListsAMarkedPinOnTwoLines(t *testing.T) {
	factoryRoot, aliceDir := setupMemoryFixture(t)
	w := mrWindowFor(time.Now().UTC())
	f := mrSeedWindowNotes(t, factoryRoot, w)
	mrClosedLog(t, factoryRoot, w)
	mrWriteState(t, factoryRoot, "off")
	asAgentAt(t, aliceDir, "")

	served := mrMarker + "\n" + pinLineFor(f.pinCreated, f.pinSubject)
	if block := checkInject(t, aliceDir, ""); !strings.Contains(block, served) {
		t.Fatalf("session start does not serve the pin as its marker line over its dated line, so status has no shape to match:\nwant %q in\n%s", served, block)
	}

	out, err := execMemoryOut(t, "status")
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	if want := fmt.Sprintf("\n  %d B  %s  %s", len(served), f.pin, served); !strings.Contains(out, want) {
		t.Errorf("status must list the marked pin with the marker on its entry line, its dated line next, and the %d B session start charges for both:\nwant %q in\n%s", len(served), want, out)
	}
	// Trimmed, because the row readers skip leading blanks before they match an agent name.
	for _, agent := range []string{"alice", "bob"} {
		rows := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), agent) {
				rows++
			}
		}
		if rows != 1 {
			t.Errorf("%d status lines start with %s, want only its table row:\n%s", rows, agent, out)
		}
	}
}

func TestMemoryRemoteonly_PinAdmissionChargesTheMarker(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		freezeStanding, newestStanding bool
		pin                            func(mrMarkedShortfall) string
	}{
		{"the marker sits on a current pin", true, false, func(f mrMarkedShortfall) string { return f.newest }},
		{"the marker sits on the note being pinned", false, true, func(f mrMarkedShortfall) string { return f.freeze }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			factoryRoot, _ := setupMemoryFixture(t)
			f := mrSeedMarkedShortfall(t, factoryRoot, tc.freezeStanding, tc.newestStanding)
			id := tc.pin(f)
			before := readNoteBytes(t, factoryRoot, "alice", id)

			asOperatorAt(t, factoryRoot)
			out, err := execMemoryOut(t, "pin", id, "--agent", "alice")
			if err == nil {
				t.Fatalf("session start would serve a %d B block, over the 3072 B ceiling, yet pin admitted %s:\n%s", f.marked, id, out)
			}
			if want := fmt.Sprintf("pin refused: the standing block would be %d B, over its 3072 B ceiling.", f.marked); !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal does not say %q:\n%v", want, err)
			}
			if after := readNoteBytes(t, factoryRoot, "alice", id); after != before {
				t.Errorf("the refused pin changed the note on disk:\n--- before ---\n%s\n--- after ---\n%s", before, after)
			}
		})
	}

	t.Run("without a toggle log the same pin is admitted at the unmarked size", func(t *testing.T) {
		factoryRoot, _ := setupMemoryFixture(t)
		f := mrSeedMarkedShortfall(t, factoryRoot, true, false)
		if err := os.Remove(mrLogPath(factoryRoot)); err != nil {
			t.Fatal(err)
		}

		asOperatorAt(t, factoryRoot)
		out, err := execMemoryOut(t, "pin", f.newest, "--agent", "alice")
		if err != nil {
			t.Fatalf("nothing is marked without a toggle log, so a %d B block must be admitted: %v\n%s", f.unmarked, err, out)
		}
		if want := fmt.Sprintf("standing block: %d of 3072 B", f.unmarked); !strings.Contains(out, want) {
			t.Errorf("pin output is missing %q:\n%s", want, out)
		}
	})
}
