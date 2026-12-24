// Package feedback maps the Prototypes panel onto the decision ledger. The panel never writes
// feedback-form.md: it records the operator's answer on the prototype's open GATE decision, and the
// supervisor renders the form (`af decision form <id>`), commits it on the design agent's branch and
// records the delivery. The rule that releases the gate lives in the root module alone.
package feedback

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Input is the parsed feedback side-panel submission.
type Input struct {
	Decision string // "APPROVED" or "" (iterate on the notes)
	Notes    string
}

type listEntry struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Status      string `json:"status"`
	Destination struct {
		Method string `json:"method"`
		Target string `json:"target"`
		File   string `json:"file"`
	} `json:"destination"`
}

// OpenGate finds the GATE decision the panel answers for prototype protoID at the servable version:
// an open or rephrasing GATE that `af decision list` routes to its form (method gate with a target,
// i.e. rule 1), whose form is <protoID>/prototype-v<version>/feedback-form.md. Rule 1 is required
// because the list wire carries no formula: only a rendered gate whose raiser is holding gets it, so
// a gate `af decision form` would refuse never opens the panel. More than one match is closed, so one
// Send lands on exactly one record; the Decisions page stays the door for it.
func OpenGate(listJSON []byte, protoID string, version int) (decisionID string, ok bool) {
	var list struct {
		State string      `json:"state"`
		Open  []listEntry `json:"open"`
	}
	if json.Unmarshal(listJSON, &list) != nil || list.State != "ok" {
		return "", false
	}
	suffix := fmt.Sprintf("/%s/prototype-v%d/feedback-form.md", protoID, version)
	for _, e := range list.Open {
		if e.Kind != "GATE" || (e.Status != "open" && e.Status != "rephrasing") {
			continue
		}
		if e.Destination.Method != "gate" || e.Destination.Target == "" || !strings.HasSuffix(e.Destination.File, suffix) {
			continue
		}
		if decisionID != "" && decisionID != e.ID {
			return "", false
		}
		decisionID = e.ID
	}
	return decisionID, decisionID != ""
}

// AnswerArgs is the panel's answer in the gate's fixed choices: APPROVED approves, anything else asks
// for changes, and the notes travel as the note.
func AnswerArgs(in Input) (choice, note string) {
	if in.Decision == "APPROVED" {
		return "approve", in.Notes
	}
	return "changes", in.Notes
}
