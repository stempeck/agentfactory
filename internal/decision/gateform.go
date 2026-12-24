package decision

import (
	"fmt"
	"regexp"
	"strings"
)

// GateAnswer is the counted answer to a GATE decision, as the gate form records it.
type GateAnswer struct{ Verdict, Note, Via string }

const (
	GateApprove = "approve"
	GateChanges = "changes"
	GateReject  = "reject"
)

// GateOptions returns the fixed options of every GATE decision, a fresh slice per call. No label or
// implication holds a verdict word or a colon, so none of them can release the gate if it is echoed.
func GateOptions() []Option {
	return []Option{
		{Key: GateApprove, Label: "Approve", Implication: "The agent finalizes this design."},
		{Key: GateChanges, Label: "Request changes", Implication: "The agent iterates on your note; a note is required."},
		{Key: GateReject, Label: "Reject", Implication: "The agent stops this design."},
	}
}

// GateVerdict maps a GATE choice to the word the rendered formulas read on the "- Decision:" line.
// Changes, and a note given with no choice, carry no verdict word; an unknown key is refused rather than
// rendered as changes.
func GateVerdict(choice string) (string, error) {
	switch choice {
	case GateApprove:
		return "APPROVED", nil
	case GateReject:
		return "REJECTED", nil
	case GateChanges, "":
		return "", nil
	}
	return "", fmt.Errorf("choice %q is not one of a gate decision's options (approve, changes, reject)", choice)
}

var gateFormPath = regexp.MustCompile(`(?:^|/)prototype-v([0-9]+)/feedback-form\.md$`)

// GateIteration reads the iteration from the path the rendered formulas write their form to.
// gherkin-design-ios's feedback-form-v<N>.md does not parse.
func GateIteration(file string) (int, error) {
	m := gateFormPath.FindStringSubmatch(file)
	if m == nil {
		return 0, fmt.Errorf("%q is not a prototype-v<N>/feedback-form.md path", file)
	}
	var n int
	if _, err := fmt.Sscan(m[1], &n); err != nil || n < 1 {
		return 0, fmt.Errorf("%q does not name an iteration of 1 or more", file)
	}
	return n, nil
}

var gateDoorWord = regexp.MustCompile(`^[a-z]+$`)

// gateDoor names where the answer came from. Any other via is echoed only when it cannot read as a
// verdict or a labelled note to the formula's interlock.
func gateDoor(via string) string {
	switch {
	case via == "cli":
		return "the af command line"
	case via == "chat":
		return "supervisor chat"
	case !gateDoorWord.MatchString(via) || strings.Contains(via, "approved") || strings.Contains(via, "rejected"):
		return "an unrecorded door"
	}
	return via
}

// RenderGateForm produces the feedback-form.md that web-design's template
// (internal/cmd/install_formulas/web-design.formula.toml:448-485) describes and its interlock (:592-605) reads.
// It is a pure function of the answer, so the form committed on the branch can be compared to it byte for byte.
// A verdict word appears only on the "- Decision:" line; changes leaves the placeholder and releases on the note.
func RenderGateForm(iteration int, a GateAnswer) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Design Feedback - Iteration %d\n\n", iteration)
	fmt.Fprintf(&b, "Answered via %s.\n\n", gateDoor(a.Via))

	b.WriteString("## Decision\n")
	switch a.Verdict {
	case "APPROVED", "REJECTED":
		fmt.Fprintf(&b, "- Decision: %s\n\n", a.Verdict)
	default:
		b.WriteString("- Decision: ______\n\n")
	}

	b.WriteString("## Overall Impressions\n")
	b.WriteString("- [ ] (no impressions ticked)\n\n")

	b.WriteString("## Notes\n")
	if n := collapse(a.Note); n != "" {
		fmt.Fprintf(&b, "Notes: %s\n", n)
	} else {
		b.WriteString("[free-form feedback]\n")
	}
	return b.String()
}

// collapse keeps a value on one line, so the interlock's per-line label match reads it.
func collapse(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' }), " ")
}

// The release rule of web-design.formula.toml:592-605, in Go.
var (
	reHasWord     = regexp.MustCompile(`(?im)^[[:space:]]*[-*]?[[:space:]]*Decision:.*(APPROVED|REJECTED)`)
	reNoteLabel   = regexp.MustCompile(`(?i)(palette|typography|signature|decision|notes?):[[:space:]]*[^[:space:]]`)
	rePlaceholder = regexp.MustCompile(`:[[:space:]]*(_+|\[)`)
)

// ReleasesGate reports whether the rendered formulas' interlock would release on form: a ticked box
// (HAS_CHECK), a verdict word on the Decision line (HAS_WORD), or a labelled line with a real value
// (HAS_NOTE).
func ReleasesGate(form string) bool {
	if strings.Contains(strings.ToLower(form), "[x]") {
		return true
	}
	if reHasWord.MatchString(form) {
		return true
	}
	for _, ln := range strings.Split(form, "\n") {
		if reNoteLabel.MatchString(ln) && !rePlaceholder.MatchString(ln) {
			return true
		}
	}
	return false
}
