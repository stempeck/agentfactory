package exec

import (
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// This file re-implements the small af-core slices the web module needs. It deliberately
// does NOT import internal/… — Go's internal seal plus the separate go.mod make that
// compiler-impossible. What that compile error prevents is an IMPORT; it detects no DRIFT.
// Nothing auto-syncs these mirrors to their sources. For most of them nothing can compare them
// either, because the seal that makes the copy necessary is the same thing that puts the original
// out of reach: each side's tests pin its own copy, so a rule widened in the root module leaves
// this one rejecting values the CLI accepts, with both lanes green. Two rules are the exception:
// their accept and reject lists live in shared fixtures read by both lanes, so a copy that disagrees
// with a LISTED value turns its lane red. The model-id rule's is internal/cost/testdata/model-id-rule.json
// (TestReducerModelIDRule and TestValidateTelemetryModel); the decision rules' is
// internal/cmd/testdata/decision-validators.json (TestDecisionValidators_RootReadsSharedFixture and
// TestDecisionValidators_SharedFixture). A value outside the lists can still drift. Keeping every
// mirror in step is manual — a change to a source below must be repeated here in the same commit.
//
// Sources (copied, not imported):
//   - validAgentName / reservedNames / ValidateAgentName: internal/config/config.go
//   - verb set: the CLI verb allowlist
//   - --var key rule: identifier-shape validation
//   - validTelemetryInstance / ValidateTelemetryInstance: internal/cmd/telemetry_where.go (#580)
//   - ValidateTelemetryModel: ValidModelID in internal/cost/reduce.go (#780)
//   - ValidateTelemetryStep: validTelemetryStepFilter in internal/cmd/telemetry_where.go (#780)
//   - ValidateTelemetryInstant: the --since/--until parse in internal/cmd/telemetry_cost.go (#780)
//   - ValidateDecisionID / ValidateDecisionChoice / ValidateDecisionText: validateDecisionID,
//     validateDecisionOptionKey and validateDecisionText in internal/cmd/decision_verbs.go (#822)
//   - the decision rules' accept and reject lists: the shared fixture
//     internal/cmd/testdata/decision-validators.json, read by both lanes (#822)
//   - the four agent-identity keys withoutAgentIdentity drops (runner.go) for `up` and `decision`: the
//     session environment internal/session/session.go sets for an agent, less AF_ROOT

// validAgentName mirrors validAgentName in internal/config/config.go.
var validAgentName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// reservedNames mirrors internal/config/config.go's map: "dispatch" collides with the
// af-dispatch infra session; "operator" collides with the web console's synthetic mail
// sender identity, which would otherwise be indistinguishable from a real agent of that name;
// "af" collides the same way with the sender of every operator escalation af itself files;
// "watchdog" collides with the af-watchdog control-plane session (#548 H-2). Nothing
// auto-syncs this mirror to config.go, so any addition there must be repeated here.
var reservedNames = map[string]bool{"af": true, "dispatch": true, "operator": true, "watchdog": true}

// ValidateAgentName mirrors ValidateAgentName in internal/config/config.go in full — the regex ALONE is
// insufficient; the empty / length / reserved checks are load-bearing.
func ValidateAgentName(name string) error {
	if name == "" {
		return fmt.Errorf("agent name cannot be empty")
	}
	if len(name) > 64 {
		return fmt.Errorf("agent name too long (max 64 characters)")
	}
	if reservedNames[name] {
		return fmt.Errorf("agent name %q is reserved", name)
	}
	if !validAgentName.MatchString(name) {
		return fmt.Errorf("invalid agent name %q: must match [a-zA-Z][a-zA-Z0-9_-]*", name)
	}
	return nil
}

// allowedVerbs is the verb allowlist. Any verb outside this set is refused before reaching
// exec — there is no generic command passthrough.
var allowedVerbs = map[string]bool{
	"up":       true,
	"down":     true,
	"sling":    true,
	"agents":   true,
	"formula":  true,
	"dispatch": true,
	"step":     true,
	"config":   true, // the settings surface: `af config <file> set` (write, allowlisted per file in ConfigSet) and `af config fingerprint --json` (read).
	"mail":     true, // Phase 1 (#500): the wrapper fixes the subcommand to `send` — the web mail composer's write path.
	"install":  true, // #502 Phase 1d: allow-lists the install verb for the exec.Wrapper path. NB: the production "Generate All Agents" regeneration does NOT flow through here — genjob (web/internal/genjob/job.go) spawns `af install --agents` via its own os/exec, bypassing this allowlist; Wrapper.GenerateAgents is currently test-only. Kept so any future Wrapper-routed install stays allow-listed; no generic install passthrough.
	// #580: the wrapper fixes the subcommand to one of the three READ verbs — status, report, usage.
	// The gate verbs and the backlog-drain flag live on this same af command but are not
	// constructible from web code, because every wrapper method spells its subcommand as a literal
	// and appends only validated filter flags. Pinned by the argv tests in runner_test.go. The gate
	// file stays operator- and CLI-owned.
	"telemetry": true,
	// #822: the wrapper fixes the subcommand to `list`, `answer` or `rephrase` as literals.
	"decision": true,
}

// ValidateVerb refuses any verb outside the allowlist.
func ValidateVerb(verb string) error {
	if !allowedVerbs[verb] {
		return fmt.Errorf("verb %q is not allowed", verb)
	}
	return nil
}

// validVarKey constrains --var keys to a safe identifier shape.
var validVarKey = regexp.MustCompile(`^[A-Za-z0-9_]+$`)

// validTelemetryInstance is the shape rule for the telemetry surface's instance filter, mirroring
// validTelemetryInstance in internal/cmd/telemetry_where.go.
//
// It is ValidateAgentName's shape rather than validVarKey's above, and that is not a relaxation:
// every real formula-instance id is af-<8hex>, so validVarKey's ^[A-Za-z0-9_]+$ would reject all of
// them on the hyphen. What matters is what the class EXCLUDES — quotes, whitespace, semicolons,
// control characters, dots and slashes — because that is what makes the value unable to change the
// meaning of a query it is spliced into on the far side.
var validTelemetryInstance = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)

// maxTelemetryInstanceLen matches the root rule's bound. A length rule belongs next to a shape rule:
// without it, a megabyte of 'a' is a valid identifier.
const maxTelemetryInstanceLen = 64

// ValidateTelemetryInstance refuses an instance filter that is empty, over-long, or outside the
// identifier shape.
//
// No message quotes the value it rejected. The root rule gives the reason — echoing a hostile
// payload is how an injection attempt gets a second delivery route — and it binds harder here: this
// text becomes a field of a JSON payload delivered to a browser, not a line in a terminal.
func ValidateTelemetryInstance(id string) error {
	if id == "" {
		return fmt.Errorf("instance id cannot be empty")
	}
	if len(id) > maxTelemetryInstanceLen {
		return fmt.Errorf("instance id too long (max %d characters)", maxTelemetryInstanceLen)
	}
	if !validTelemetryInstance.MatchString(id) {
		return fmt.Errorf("invalid instance id: must match [a-zA-Z][a-zA-Z0-9_-]*")
	}
	return nil
}

// ValidateTelemetryAgent refuses an agent filter for the telemetry surface.
//
// It applies ValidateAgentName — the mirrored af-core rule the design names — but does NOT return
// its message: that one quotes the rejected name, and this error reaches a browser. Two mirrored
// rules genuinely disagree here (the agent rule echoes, the instance rule above deliberately does
// not); this resolves the disagreement by keeping the mirrored PREDICATE and the non-echoing
// MESSAGE, so neither rule is weakened.
func ValidateTelemetryAgent(name string) error {
	if err := ValidateAgentName(name); err != nil {
		return fmt.Errorf("invalid agent name: must match [a-zA-Z][a-zA-Z0-9_-]* and not be reserved")
	}
	return nil
}

// maxTelemetryModelLen matches the root rule's bound: the longest known reported id is 33
// characters, and 64 is the bound the instance rule already uses.
const maxTelemetryModelLen = 64

// ValidateTelemetryModel refuses a model filter outside the root's model-id rule: an ASCII
// alphanumeric first byte, then alphanumerics and ". _ : - /". The "/" is admitted because a gateway
// reports ids such as qwen/qwen3.8-27b, and the first-byte rule is what keeps a value from reading
// as a flag. Every id the root stores passes, so every model the report offers is accepted here.
func ValidateTelemetryModel(id string) error {
	if id == "" {
		return fmt.Errorf("model id cannot be empty")
	}
	if len(id) > maxTelemetryModelLen {
		return fmt.Errorf("model id too long (max %d characters)", maxTelemetryModelLen)
	}
	if !telemetryAlnum(id[0]) {
		return fmt.Errorf("invalid model id: must match [A-Za-z0-9][A-Za-z0-9._:/-]*")
	}
	for i := 1; i < len(id); i++ {
		if c := id[i]; !telemetryAlnum(c) && !strings.ContainsRune("._:-/", rune(c)) {
			return fmt.Errorf("invalid model id: must match [A-Za-z0-9][A-Za-z0-9._:/-]*")
		}
	}
	return nil
}

func telemetryAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

// telemetryRunLineNames are the run-line scopes a step filter may name on their own: the turns
// before, between and after a run's steps, and its improvement session.
var telemetryRunLineNames = map[string]bool{
	"before_first_step": true,
	"between_steps":     true,
	"after_last_step":   true,
	"improvement":       true,
}

// ValidateTelemetryStep refuses a step filter that is neither a run-line name nor
// <formula>/<step label> with each half in the instance rule's shape. A bare step label is refused
// because two formulas can share one. The instance rule excludes "/", so splitting at the first one
// and checking both halves leaves no room for a second.
func ValidateTelemetryStep(v string) error {
	if v == "" {
		return fmt.Errorf("step cannot be empty")
	}
	if telemetryRunLineNames[v] {
		return nil
	}
	formula, step, ok := strings.Cut(v, "/")
	if !ok || ValidateTelemetryInstance(formula) != nil || ValidateTelemetryInstance(step) != nil {
		return fmt.Errorf("invalid step: must be a run-line name or <formula>/<step label>")
	}
	return nil
}

// maxTelemetryInstantLen bounds an instant before it is parsed. RFC 3339 permits any number of
// fractional digits, so without a bound the parse accepts an arbitrarily long value.
const maxTelemetryInstantLen = 40

// ValidateTelemetryInstant refuses a --since/--until value the root would not parse. It runs the
// root's own parse (time.RFC3339Nano), so the two accept exactly the same instants, and discards the
// parse error because that error quotes its input. The order of --since and --until is left to the
// root, whose refusal reaches the page as the report's error envelope.
func ValidateTelemetryInstant(v string) error {
	if v == "" {
		return fmt.Errorf("instant cannot be empty")
	}
	if len(v) > maxTelemetryInstantLen {
		return fmt.Errorf("instant too long (max %d characters)", maxTelemetryInstantLen)
	}
	if _, err := time.Parse(time.RFC3339Nano, v); err != nil {
		return fmt.Errorf("invalid instant: must be an RFC 3339 instant")
	}
	return nil
}

// validateVar checks a single --var key/value pair. The key must be an identifier; the value
// may contain arbitrary printable text (it travels as ONE literal argv element, so shell
// metacharacters are harmless) but must NOT contain control characters or newlines, which
// could corrupt logs or terminals downstream.
func validateVar(key, value string) error {
	if !validVarKey.MatchString(key) {
		return fmt.Errorf("invalid --var key %q: must match [A-Za-z0-9_]+", key)
	}
	for _, r := range value {
		if r == '\n' || r == '\r' || (r < 0x20 && r != '\t') || r == 0x7f {
			return fmt.Errorf("invalid --var value for %q: control characters are not allowed", key)
		}
	}
	return nil
}

// validateMailSubject checks the web composer's subject line: non-empty, at most 200 runes,
// and validateVar's value predicate copied verbatim (so a literal tab IS allowed, exactly as
// in --var values). The cap counts RUNES, not bytes: byte len() would unfairly reject short
// multibyte-unicode subjects.
func validateMailSubject(s string) error {
	if s == "" {
		return fmt.Errorf("mail subject cannot be empty")
	}
	if utf8.RuneCountInString(s) > 200 {
		return fmt.Errorf("mail subject too long (max 200 characters)")
	}
	for _, r := range s {
		if r == '\n' || r == '\r' || (r < 0x20 && r != '\t') || r == 0x7f {
			return fmt.Errorf("invalid mail subject: control characters are not allowed")
		}
	}
	return nil
}

// validateMailBody checks the web composer's body: non-empty, at most 10000 runes, multi-line
// allowed. This is a deliberately NEW rule, NOT a validateVar reuse: mail bodies are
// legitimately multi-line, so \n joins \t as permitted while \r, the other C0 controls, and
// 0x7f stay rejected.
func validateMailBody(b string) error {
	if b == "" {
		return fmt.Errorf("mail body cannot be empty")
	}
	if utf8.RuneCountInString(b) > 10000 {
		return fmt.Errorf("mail body too long (max 10000 characters)")
	}
	for _, r := range b {
		if r == '\r' || (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f {
			return fmt.Errorf("invalid mail body: control characters other than newline and tab are not allowed")
		}
	}
	return nil
}

// validateTask checks the operator's positional task value. It applies the SAME value rule as
// validateVar's value loop — reject newlines, carriage returns, other C0 control characters, and
// 0x7f (tab is allowed) — but NOT the validVarKey identifier regex: the task is free text, so
// spaces, commas, and a leading dash are all allowed. The leading dash is safe because Wrapper.Sling
// emits the task after a `--` terminator (so af-core's pflag never misparses it as a flag), and the
// argv-array exec (no shell) means shell metacharacters in the task are inert (one literal element).
func validateTask(task string) error {
	for _, r := range task {
		if r == '\n' || r == '\r' || (r < 0x20 && r != '\t') || r == 0x7f {
			return fmt.Errorf("invalid task: control characters are not allowed")
		}
	}
	return nil
}

// varArgs builds the deterministic, validated --var argv tail (sorted by key for stable output).
func varArgs(vars map[string]string) ([]string, error) {
	if len(vars) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	// stable order
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j-1] > keys[j]; j-- {
			keys[j-1], keys[j] = keys[j], keys[j-1]
		}
	}
	out := make([]string, 0, len(keys)*2)
	for _, k := range keys {
		if err := validateVar(k, vars[k]); err != nil {
			return nil, err
		}
		out = append(out, "--var", fmt.Sprintf("%s=%s", k, vars[k]))
	}
	return out, nil
}

// trimAgent mirrors the trimming session.SessionName applies (internal/session/names.go:15-17):
// surrounding whitespace and trailing slashes are stripped before validation/use.
func trimAgent(name string) string {
	return strings.TrimRight(strings.TrimSpace(name), "/")
}

const (
	decisionIDMaxLen     = 64
	decisionTextMaxRunes = 10000
)

var (
	decisionIDRule     = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_-]*$`)
	decisionChoiceRule = regexp.MustCompile(`^[A-Za-z0-9_-]{1,32}$`)
)

// ValidateDecisionID refuses an id the root would refuse. The message never echoes the value: it
// reaches the browser.
func ValidateDecisionID(id string) error {
	if len(id) > decisionIDMaxLen || !decisionIDRule.MatchString(id) {
		return fmt.Errorf("decision id is not valid")
	}
	return nil
}

// ValidateDecisionChoice refuses an option key the root would refuse, without echoing it.
func ValidateDecisionChoice(key string) error {
	if !decisionChoiceRule.MatchString(key) {
		return fmt.Errorf("choice must match ^[A-Za-z0-9_-]{1,32}$")
	}
	return nil
}

// ValidateDecisionText is the mail-body rule, named by the field it refuses: every free-text field
// may end up in a mail.
func ValidateDecisionText(field, text string) error {
	if text == "" {
		return fmt.Errorf("%s must not be empty", field)
	}
	if utf8.RuneCountInString(text) > decisionTextMaxRunes {
		return fmt.Errorf("%s must be at most %d characters", field, decisionTextMaxRunes)
	}
	for _, r := range text {
		if r == '\r' || (r < 0x20 && r != '\t' && r != '\n') || r == 0x7f {
			return fmt.Errorf("%s: control characters other than newline and tab are not allowed", field)
		}
	}
	return nil
}
