package decision

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

const CursorTimeLayout = "2006-01-02T15:04:05.000000Z"

type Cursor struct {
	MailThrough     string            `json:"mail_through"`
	MailAtCursor    []string          `json:"mail_at_cursor"`
	ThreadsThrough  string            `json:"threads_through"`
	ThreadsAtCursor []string          `json:"threads_at_cursor"`
	Heads           map[string]string `json:"heads"`
	PRsThrough      string            `json:"prs_through"`
	Sources         map[string]string `json:"sources"`
	Backlog         Backlog           `json:"backlog"`
	Located         []LocatedProposal `json:"located"`
	Digest          string            `json:"digest"`
}

// LocatedProposal is carried in the cursor because intake writes nothing: the pull request it found
// on a raised decision's branch is recorded only when sweep judges that intake.
type LocatedProposal struct {
	ID     string `json:"id"`
	PR     int    `json:"pr"`
	Branch string `json:"branch"`
}

// ComputeDigest initialises nil slices and maps before hashing so that a cursor
// round-tripped through JSON (where nil becomes empty) keeps its digest.
func (c Cursor) ComputeDigest() string {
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
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
