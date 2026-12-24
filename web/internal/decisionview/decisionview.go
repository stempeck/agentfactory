// Package decisionview adapts the exec wrapper's `af decision` methods to the server's Decisions seam
// (#822, design-doc.md:687-718; RL-21). It relays the ledger read and passes the two writes through;
// interpreting a write's envelope is the handler's job.
//
// The read relay follows telemetryview's shape but NOT its error policy: telemetryview discards the
// exec error's text, because a credential failure names a header in stderr. `af decision list` has no
// credential to leak, and the page's unreadable state must show af's own message (for example an af
// that predates the verb), so the text is kept.
//
// Sources (copied, not imported):
//   - the read relay's shape: telemetryview.go, with the error policy above changed
//   - the routes and their status mapping: design-doc.md:687-718 and RL-21
package decisionview

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/stempeck/agentfactory-web/internal/exec"
)

// Reader yields the decision verbs' results. exec.Wrapper satisfies it; tests inject a fake.
type Reader interface {
	DecisionListJSON(ctx context.Context) (string, error)
	DecisionAnswer(ctx context.Context, id, choice, note string) (exec.Result, error)
	DecisionRephrase(ctx context.Context, id, asked, guidance string) (exec.Result, error)
}

// Service implements the server's Decisions seam over a Reader.
type Service struct {
	src Reader
}

// New builds a Service over the given source (production: an *exec.Wrapper).
func New(src Reader) *Service {
	return &Service{src: src}
}

// maxHeadBytes bounds how much of an unreadable payload an error carries back to the browser.
const maxHeadBytes = 200

// List relays `af decision list --json`. A payload whose state is "error" is data, not a failure: the
// route serves it at 200 and the page shows its message. Output that is not a JSON object is a relay
// failure, so the route never answers 200 with an empty or non-JSON body.
func (s *Service) List(ctx context.Context) (json.RawMessage, error) {
	raw, err := s.src.DecisionListJSON(ctx)
	if err != nil {
		return nil, fmt.Errorf("decision list: %w", err)
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("decision list: af printed no output")
	}
	if trimmed[0] != '{' || !json.Valid([]byte(trimmed)) {
		return nil, fmt.Errorf("decision list: af's output is not a JSON object: %q", head(trimmed))
	}
	return json.RawMessage(trimmed), nil
}

// Answer passes the answer write through unchanged.
func (s *Service) Answer(ctx context.Context, id, choice, note string) (exec.Result, error) {
	return s.src.DecisionAnswer(ctx, id, choice, note)
}

// Rephrase passes the rephrase write through unchanged.
func (s *Service) Rephrase(ctx context.Context, id, asked, guidance string) (exec.Result, error) {
	return s.src.DecisionRephrase(ctx, id, asked, guidance)
}

// head cuts s to at most maxHeadBytes without splitting a rune.
func head(s string) string {
	if len(s) <= maxHeadBytes {
		return s
	}
	cut := maxHeadBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
