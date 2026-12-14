package memory

import (
	"strings"
	"testing"
	"time"
)

// markerText is the remote-only marker spelled out, so these tests do not read their expectation
// from the constant the command layer sets the field to.
const markerText = "[recorded while remote-only delivery was on; it is off now, so open pull requests as your steps say]"

var markerNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func markerFixture() Note {
	return Note{
		ID:      "2026-11-30T0000Z-marked",
		Type:    TypeGotcha,
		Created: markerNow.Add(-36 * time.Hour),
		Status:  StatusActive,
		Body:    "line1\nline2\n",
	}
}

func TestInjectedEntryCarriesMarker(t *testing.T) {
	if len(markerText) != 100 {
		t.Fatalf("the marker fixture is %d bytes, want 100", len(markerText))
	}
	n0 := markerFixture()
	n := n0
	n.Marker = markerText

	if got, want := InjectedEntry(n0, markerNow), "- [2026-11-30T0000Z-marked] type=gotcha · recorded 1d ago\n  line1\n  line2\n\n"; got != want {
		t.Errorf("an unmarked entry changed:\n got %q\nwant %q", got, want)
	}
	if got, want := PinnedLine(n0), "- [2026-11-30] line1\n"; got != want {
		t.Errorf("an unmarked pinned line changed:\n got %q\nwant %q", got, want)
	}

	if got, want := InjectedEntry(n, markerNow), markerText+"\n"+InjectedEntry(n0, markerNow); got != want {
		t.Errorf("a marked entry must carry the marker on the line above it:\n got %q\nwant %q", got, want)
	}
	if got, want := PinnedLine(n), markerText+"\n"+PinnedLine(n0); got != want {
		t.Errorf("a marked pinned line must carry the marker on the line above it:\n got %q\nwant %q", got, want)
	}
	if got, want := PinnedBlockBytes([]Note{n}, 0), PinnedBlockBytes([]Note{n0}, 0)+len(markerText)+1; got != want {
		t.Errorf("the pinned block does not charge the marker: %d B, want %d B", got, want)
	}

	long := n0
	long.Body = strings.Repeat("y", DefaultExcerptChars+100) + "\n"
	longMarked := long
	longMarked.Marker = markerText
	servedUnmarked := long
	servedUnmarked.Body = excerpt(long.Body, DefaultExcerptChars)
	servedMarked := servedUnmarked
	servedMarked.Marker = markerText
	unmarkedSize := len(InjectedEntry(servedUnmarked, markerNow))
	markedSize := len(InjectedEntry(servedMarked, markerNow))

	budget := func(total int) Budget {
		return Budget{K: DefaultK, ExcerptChars: DefaultExcerptChars, TotalBytes: total, StandingBytes: DefaultStandingBytes, Now: markerNow}
	}
	if got := Slice([]Note{longMarked}, budget(unmarkedSize)); len(got) != 0 {
		t.Errorf("Slice served a marked note in a budget of %d B, the size of the unmarked entry: the marker is not charged", unmarkedSize)
	}
	got := Slice([]Note{longMarked}, budget(markedSize))
	if len(got) != 1 {
		t.Fatalf("Slice served %d notes at the marked entry's own size (%d B), want 1", len(got), markedSize)
	}
	if got[0].Marker != markerText {
		t.Errorf("the served copy lost its marker through the excerpt: %q", got[0].Marker)
	}
	if !strings.HasSuffix(got[0].Body, "…") {
		t.Errorf("the fixture body was not excerpted, so the excerpt path is untested: %q", got[0].Body)
	}
}

func TestCodecNeverEncodesMarker(t *testing.T) {
	plain := fullNote()
	marked := fullNote()
	marked.Marker = "X"

	if got, want := string(Emit(marked)), string(Emit(plain)); got != want {
		t.Errorf("Emit encoded the marker:\n got %q\nwant %q", got, want)
	}
	if got := Parse(Emit(marked)).Marker; got != "" {
		t.Errorf("Parse of an emitted note set Marker to %q", got)
	}

	raw := strings.Replace(string(Emit(plain)), "type: gotcha\n", "type: gotcha\nmarker: injected\n", 1)
	if !strings.Contains(raw, "\nmarker: injected\n") {
		t.Fatalf("the fixture did not gain a marker frontmatter key:\n%s", raw)
	}
	parsed := Parse([]byte(raw))
	if parsed.Marker != "" {
		t.Errorf("Parse read a marker frontmatter key into Marker: %q", parsed.Marker)
	}
	if parsed.Malformed {
		t.Error("a note carrying an unknown marker key parsed as malformed")
	}
}
