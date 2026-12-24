package decision

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"regexp"
	"testing"
)

var cursorDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

func cursorFull() Cursor {
	return Cursor{
		MailThrough:     "2026-12-14T10:00:00.123456Z",
		MailAtCursor:    []string{"mem-3", "mem-4"},
		ThreadsThrough:  "2026-12-14T09:59:00.000001Z",
		ThreadsAtCursor: []string{"mem-8"},
		Heads:           map[string]string{"feat/x": "0123456789abcdef0123456789abcdef01234567"},
		PRsThrough:      "2026-12-14T09:00:00.000000Z",
		Sources:         map[string]string{SourceMail: SourceStateOK, SourceBranches: SourceStateOK, SourcePRs: SourceStateError, SourceAgents: SourceStateOK},
		Backlog:         Backlog{Mail: 1, Branches: 2, Bytes: 3},
	}
}

func cursorExpectedDigest(t *testing.T, c Cursor) string {
	t.Helper()
	c.Digest = ""
	if c.MailAtCursor == nil {
		c.MailAtCursor = []string{}
	}
	if c.ThreadsAtCursor == nil {
		c.ThreadsAtCursor = []string{}
	}
	if c.Heads == nil {
		c.Heads = map[string]string{}
	}
	if c.Sources == nil {
		c.Sources = map[string]string{}
	}
	if c.Located == nil {
		c.Located = []LocatedProposal{}
	}
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal cursor: %v", err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestCursor_DigestNilEqualsEmptyAndDetectsEdit(t *testing.T) {
	full := cursorFull()
	digest := full.ComputeDigest()
	if !cursorDigestPattern.MatchString(digest) {
		t.Errorf("ComputeDigest() = %q, want 64 lower-case hex characters", digest)
	}
	if want := cursorExpectedDigest(t, full); digest != want {
		t.Errorf("ComputeDigest() = %q, want %q: the sha256 hex of json.Marshal with Digest \"\"", digest, want)
	}

	stale := full
	stale.Digest = "ffff"
	if got := stale.ComputeDigest(); got != digest {
		t.Errorf("ComputeDigest() with Digest set = %q, want %q: the digest field is zeroed before hashing", got, digest)
	}

	nilCursor := Cursor{MailThrough: "2026-12-14T10:00:00.000000Z"}
	emptyCursor := Cursor{MailThrough: "2026-12-14T10:00:00.000000Z", MailAtCursor: []string{}, ThreadsAtCursor: []string{},
		Heads: map[string]string{}, Sources: map[string]string{}, Located: []LocatedProposal{}}
	nilDigest, emptyDigest := nilCursor.ComputeDigest(), emptyCursor.ComputeDigest()
	if nilDigest != emptyDigest {
		t.Errorf("nil fields digest %q, empty fields digest %q, want equal", nilDigest, emptyDigest)
	}
	if want := cursorExpectedDigest(t, emptyCursor); nilDigest != want {
		t.Errorf("nil cursor ComputeDigest() = %q, want %q", nilDigest, want)
	}

	edits := map[string]func(*Cursor){
		"mail_through":      func(c *Cursor) { c.MailThrough = "2026-12-14T10:00:00.123457Z" },
		"mail_at_cursor":    func(c *Cursor) { c.MailAtCursor = append(c.MailAtCursor, "mem-5") },
		"threads_through":   func(c *Cursor) { c.ThreadsThrough = "2026-12-14T09:59:00.000002Z" },
		"threads_at_cursor": func(c *Cursor) { c.ThreadsAtCursor = []string{"mem-9"} },
		"heads value":       func(c *Cursor) { c.Heads = map[string]string{"feat/x": "1123456789abcdef0123456789abcdef01234567"} },
		"heads key":         func(c *Cursor) { c.Heads = map[string]string{"feat/y": "0123456789abcdef0123456789abcdef01234567"} },
		"prs_through":       func(c *Cursor) { c.PRsThrough = "2026-12-14T09:00:00.000001Z" },
		"sources":           func(c *Cursor) { c.Sources = map[string]string{SourceMail: SourceStateOK} },
		"backlog.mail":      func(c *Cursor) { c.Backlog.Mail++ },
		"backlog.branches":  func(c *Cursor) { c.Backlog.Branches++ },
		"backlog.bytes":     func(c *Cursor) { c.Backlog.Bytes++ },
		"located":           func(c *Cursor) { c.Located = []LocatedProposal{{ID: "mem-6", PR: 41, Branch: "feat/x"}} },
	}
	for name, edit := range edits {
		edited := cursorFull()
		edit(&edited)
		if got := edited.ComputeDigest(); got == digest {
			t.Errorf("editing %s left the digest at %q, want it changed", name, got)
		}
	}
}

func TestCursor_JSONKeys(t *testing.T) {
	c := cursorFull()
	c.Digest = c.ComputeDigest()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatalf("marshal cursor: %v", err)
	}
	doc := decodeObject(t, "cursor JSON", string(b))
	want := []string{"backlog", "digest", "heads", "located", "mail_at_cursor", "mail_through", "prs_through", "sources", "threads_at_cursor", "threads_through"}
	if got := sortedKeys(doc); !reflect.DeepEqual(got, want) {
		t.Errorf("cursor keys = %v, want exactly %v (no v)", got, want)
	}
	if digest, _ := doc["digest"].(string); !cursorDigestPattern.MatchString(digest) {
		t.Errorf("cursor digest = %v, want the 64 lower-case hex ComputeDigest() result", doc["digest"])
	}
	if CursorTimeLayout != "2006-01-02T15:04:05.000000Z" {
		t.Errorf("CursorTimeLayout = %q, want %q", CursorTimeLayout, "2006-01-02T15:04:05.000000Z")
	}
}
