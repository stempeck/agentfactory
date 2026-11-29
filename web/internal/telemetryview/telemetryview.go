// Package telemetryview is the read projection of the `af telemetry` JSON surface for the web
// module.
//
// It mirrors the dispatch reader's idiom: one seam to the af binary (the three Telemetry* methods,
// read through the exec wrapper — never by importing internal/…), mirror structs re-declared rather
// than imported, and a branch on the payload's .state rather than on the process exit code (af read
// commands always exit 0 and encode failure as data).
//
// Two things here depart from that idiom deliberately, and both are load-bearing:
//
//  1. A payload carrying state:"error" is RELAYED, not converted into a Go error. The dispatch
//     reader turns state=="error" into an error, which its handler renders as a 502. For telemetry
//     that would be wrong: the error envelope is how the CLI reports a factory condition an
//     operator needs to read ("not in an agentfactory workspace"), and it is a committed,
//     fixture-backed shape. Degradation is data. Only a failure of the RELAY ITSELF is an error.
//
//  2. The read path validates only the ENVELOPE — the schema version and the state's membership in
//     the route's closed enum — and then returns the CLI's ORIGINAL bytes. It deliberately does NOT
//     decode into the mirror structs below.
//
//     The design asks for two things that pull apart: the payload relayed byte-faithfully, and a
//     mirror package that cannot drift silently. Relaying the original bytes means a field added by
//     a later root version still reaches the browser instead of being dropped on re-encode. The
//     mirror earns its keep in the CONTRACT TESTS, which round-trip it against the committed
//     goldens — that is where drift is caught, and it is caught at build time rather than by
//     rejecting a live payload. Decoding the full mirror here as well would buy nothing and would
//     risk exactly the failure it appears to prevent: a mirror stricter than its producer turns a
//     healthy response into a relay failure.
package telemetryview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/stempeck/agentfactory-web/internal/exec"
)

// SchemaVersion is the integer schema version this mirror understands. It matches the root's
// telemetry.SchemaVersion. Evolution is additive, so a reader accepts the version it knows and
// refuses one it does not — a version it cannot interpret is skew, not data.
const SchemaVersion = 1

// The status/report state enum, closed at three values (mirrors internal/cmd/telemetry_json.go:31-33).
// The fixture corpus states it as binding: "state is ok, degraded, or error. Nothing else."
const (
	StateOK       = "ok"
	StateDegraded = "degraded"
	StateError    = "error"
)

// The usage state enum, closed at five values and DISJOINT from the one above beyond "ok"
// (mirrors internal/cmd/telemetry_usage.go:35-39). It is a separate enum because it carries only
// conditions that actually prevented or degraded a backend query; recording-off is deliberately not
// among them, because the gate never short-circuits the query.
const (
	UsageOK                 = "ok"
	UsageNotInstalled       = "not_installed"
	UsageBackendDown        = "backend_down"
	UsageCredentialRejected = "credential_rejected"
	UsageQueryFailed        = "query_failed"
)

// ErrRelay reports that the relay itself failed, as distinct from any verdict the telemetry surface
// reached. Every caller must keep the two apart: a relay failure means nothing was measured, so
// rendering it as a telemetry state would assert a measurement that never happened — the silent
// fallback this whole surface exists to remove, reintroduced one layer up.
var ErrRelay = errors.New("telemetry relay failed")

// Reader yields the raw stdout of the three `af telemetry` reads. exec.Wrapper satisfies it; tests
// inject a hermetic fake. This is the only seam between this package and the af binary — the
// service never spawns a process itself.
type Reader interface {
	TelemetryStatus(ctx context.Context) (string, error)
	TelemetryReport(ctx context.Context, f exec.TelemetryFilter) (string, error)
	TelemetryUsage(ctx context.Context, agent, instance string) (string, error)
}

// --- mirror structs (re-declared for the READ projection, NOT imported from internal/cmd) ---
//
// No field anywhere below carries ,omitempty. That is the root family's rule and the reason for it
// transfers exactly: a schema snapshot pins a SHAPE, so if degradation removed keys the shape would
// vary with the state and the pin would mean nothing. Degradation is always a difference in VALUE.

// StateDTO mirrors internal/cmd/telemetry_json.go telemetryStateJSON. The three axes stay
// independent — installed, recording, and backend are separately readable — because the states an
// operator most needs to distinguish ("recording is on but nothing is installed") are precisely the
// ones a single collapsed health field would erase.
type StateDTO struct {
	V         int    `json:"v"`
	State     string `json:"state"`
	Installed struct {
		Present bool `json:"present"`
		Valid   bool `json:"valid"`
		// Endpoint is display-safe: the root strips userinfo before carrying it.
		Endpoint string `json:"endpoint"`
		// HeaderCount is a COUNT, never an identity. The DTO reports how many credentials are
		// configured and never which.
		HeaderCount int `json:"header_count"`
	} `json:"installed"`
	Recording struct {
		Enabled bool `json:"enabled"`
	} `json:"recording"`
	Backend struct {
		Probed  bool        `json:"probed"`
		Signals []SignalDTO `json:"signals"`
	} `json:"backend"`
	// UnprobedCause says why no probe ran, in the operator's terms. It never names a header.
	UnprobedCause string `json:"unprobed_cause"`
	// StepContext carries the two step-context knobs the root lane also prints in prose. They are
	// config, not health, so they are reported on every state and feed no verdict — an operator
	// reading a degraded status still needs to know which budget the agents are running against.
	StepContext struct {
		BoundTokens int `json:"bound_tokens"`
		HandoffPct  int `json:"handoff_pct"`
	} `json:"step_context"`
}

// SignalDTO mirrors internal/cmd/telemetry_json.go telemetrySignalJSON. One entry per signal rather
// than one verdict for the backend, because "reachable on traces, 404 on logs" is a real and common
// state that a single boolean would render as simply "up".
type SignalDTO struct {
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Status  int    `json:"status"`
	Summary string `json:"summary"`
}

// ReportDTO mirrors internal/cmd/telemetry_json.go telemetryReportJSON.
//
// #780 K9: the cost keys after Stats are always present, like every key of the family. The
// key names and shapes are the ones the shared goldens carry (report-cost.json carries every one
// populated but requests, which report-requests.json carries); the not-installed payload fills them.
type ReportDTO struct {
	V     int            `json:"v"`
	State string         `json:"state"`
	Rows  []ReportRowDTO `json:"rows"`
	// Stats is why corruption is never rendered as "no records yet": zero rows WITH non-zero
	// malformed/dropped counts is a different fact from zero rows alone.
	Stats ReadStatsDTO `json:"stats"`

	// Definitions is one fixed sentence per figure family. The CLI states them so the console does
	// not author its own reading of what a figure means.
	Definitions ReportDefinitionsDTO `json:"definitions"`
	// Filters echoes the filters the read applied and the options the retained records offer, so a
	// panel cannot show rows under a filter the read did not use.
	Filters  ReportFiltersDTO   `json:"filters"`
	RunLines []ReportRunLineDTO `json:"run_lines"`
	// Breakdowns are folds of the same cells as Totals, by agent, reported model, run and step.
	Breakdowns ReportBreakdownsDTO `json:"breakdowns"`
	// Unattributed holds the nested sessions two agents have equal evidence for, one entry per
	// worktree. They are in Totals and in no agent's figures.
	Unattributed []ReportUnattributedDTO `json:"unattributed"`
	// Totals is the cost object over everything that matched.
	Totals   ReportCostDTO      `json:"totals"`
	Rates    ReportRatesDTO     `json:"rates"`
	Coverage ReportCoverageDTO  `json:"coverage"`
	Requests []ReportRequestDTO `json:"requests"`
}

// ReportRowDTO mirrors internal/cmd/telemetry_json.go telemetryReportRowJSON.
type ReportRowDTO struct {
	Agent string `json:"agent"`
	Step  string `json:"step"`
	// Status includes the DERIVED value "open" for a step that started and has not ended.
	Status     string `json:"status"`
	DurationMS int    `json:"duration_ms"`
	// Started is RFC3339, or "" when the recorded value could not be parsed.
	Started    string `json:"started"`
	Model      string `json:"model"`
	VerbMS     int    `json:"verb_ms"`
	InstanceID string `json:"instance_id"`

	// #622 C6/C10: what the step's context window held, what it spent by its close, and the read-time
	// verdicts on both. POINTERS, not plain scalars, and that is a decoding requirement rather than
	// a style choice — the goldens carry explicit `null` on every column an unmeasured step leaves
	// empty, and a plain int64 decodes that null to 0 and RE-ENCODES it as 0. The round-trip
	// assertion catches it, but the real cost is downstream: a console rendering 0% occupancy for a
	// step nobody measured states the opposite of the truth.
	CtxTokensStart *int64   `json:"ctx_tokens_start"`
	CtxTokensEnd   *int64   `json:"ctx_tokens_end"`
	CtxTokensTotal *int64   `json:"ctx_tokens_total"`
	CtxUsedPct     *float64 `json:"ctx_used_pct"`
	CumTokensDelta *int64   `json:"cum_tokens_delta"`
	CtxBoundTokens *int64   `json:"ctx_bound_tokens"`

	// Null is a third answer on both verdicts: "not judged", because no bound was recorded or there
	// was no figure to compare against it. Reading null as false reports every unmeasured step as
	// inside its budget.
	OverOccupancy   *bool `json:"over_occupancy"`
	OverConsumption *bool `json:"over_consumption"`
	// ConsumptionState separates the two ways over_consumption goes null: "unattributable" is a step
	// whose session was recycled mid-flight, "unmeasurable" is having nothing to subtract.
	ConsumptionState string `json:"consumption_state"`

	CompactedMidStep   *bool `json:"compacted_mid_step"`
	CtxObservedStale   *bool `json:"ctx_observed_stale"`
	BoundExceedsWindow *bool `json:"bound_exceeds_window"`

	// InterruptedTrigger names the recycle that ended a step the funnel log shows was interrupted;
	// such a row's Status is the derived "INTERRUPTED". The occupancy is null, never 0, for the
	// trigger classes that record none.
	InterruptedTrigger     string   `json:"interrupted_trigger"`
	InterruptedObservedPct *float64 `json:"interrupted_observed_pct"`

	// #668 K10: what the step generated, as opposed to what its window held. Pointers for the
	// reason stated above — only a closed step is scanned, so every one of these is `null` on an
	// open row, and a plain int64 would re-encode that absence as a step that generated nothing.
	//
	// ThinkingShare is derived CLI-side rather than here. The console must not compute it: the
	// guard against dividing by an uncounted generation is a rule, and two implementations of one
	// rule is how a console comes to disagree with the CLI about the same step.
	OutTokens      *int64   `json:"out_tokens"`
	ThinkTokensEst *int64   `json:"think_tokens_est"`
	ThinkingShare  *float64 `json:"thinking_share"`
	PeakCtxTokens  *int64   `json:"peak_ctx_tokens"`
	SubagentTokens *int64   `json:"subagent_tokens"`

	// #679 F7: the two authoring-waste signals K10 ranks steps by. Pointers for the reason stated
	// above — RepeatReads is `null` on a row that recorded none and on every open row, and Sessions
	// is `null` where no closed window spanned the step; a plain int64 would re-encode both as 0.
	RepeatReads *int64 `json:"repeat_reads"`
	Sessions    *int64 `json:"sessions"`

	// #780 K9: the row's identity and its settled cost. Kind is "step", or "run_line" for the
	// improvement session's record, whose cost is under run_lines. Every string column below is a
	// pointer because the root emits `null` when the value is absent (an open step has no label yet);
	// a plain string would re-encode that absence as "", which a filter would then match.
	Kind      string  `json:"kind"`
	StepID    *string `json:"step_id"`
	StepLabel *string `json:"step_label"`
	StepTitle *string `json:"step_title"`
	Formula   *string `json:"formula"`
	// StartTS and EndTS are millisecond-precision instants.
	StartTS *string `json:"start_ts"`
	EndTS   *string `json:"end_ts"`
	// Profile is the configured model, today's Model value under an honest name; Models is the set
	// of models the step's requests actually reported.
	Profile *string       `json:"profile"`
	Models  []string      `json:"models"`
	Cost    ReportCostDTO `json:"cost"`
}

// ReportCostDTO mirrors the root's telemetryCostJSON: the cost object of a row, a run line, an
// unattributed line and the totals alike.
type ReportCostDTO struct {
	// State is exact, settling, open, before_upgrade, partial, unverified or unmeasured.
	State string `json:"state"`
	// Reason is null unless the state carries one.
	Reason    *string `json:"reason"`
	SettledAt *string `json:"settled_at"`
	// Total is null when the scope has no figure. A pointer because a zero-valued total would
	// state "$0, exact" for a scope nobody measured.
	Total *ReportCostTotalDTO `json:"total"`
	// Parts is an array, never null, even when Total is.
	Parts []ReportCostPartDTO `json:"parts"`
}

// ReportCostTotalDTO mirrors the root's telemetryCostTotalJSON.
//
// ThinkTokens is a pointer here and at every figure type below, as it is in the root: null means no
// request reported a thinking figure, and a plain int64 would decode that null to 0 and re-encode it
// as "thinking consumed nothing".
type ReportCostTotalDTO struct {
	InTokens         int64  `json:"in_tokens"`
	OutTokens        int64  `json:"out_tokens"`
	ThinkTokens      *int64 `json:"think_tokens"`
	CacheReadTokens  int64  `json:"cache_read_tokens"`
	CacheWriteTokens int64  `json:"cache_write_tokens"`
	Requests         int64  `json:"requests"`
	// USD is a six-place decimal string, or null when any contributing model has no rate — never a
	// partial sum.
	USD        *string             `json:"usd"`
	RateState  string              `json:"rate_state"`
	AfterAsOf  bool                `json:"after_as_of"`
	ViaGateway bool                `json:"via_gateway"`
	USDByClass ReportUSDByClassDTO `json:"usd_by_class"`
}

// ReportUSDByClassDTO mirrors the root's usd_by_class object. Each value is a six-place decimal string
// or null.
type ReportUSDByClassDTO struct {
	In           *string `json:"in"`
	Out          *string `json:"out"`
	CacheRead    *string `json:"cache_read"`
	CacheWrite5m *string `json:"cache_write_5m"`
	CacheWrite1h *string `json:"cache_write_1h"`
}

// ReportCostPartDTO mirrors the root's telemetryCostPartJSON: one entry per (part, reported model).
type ReportCostPartDTO struct {
	// Part is own, subagent, nested or grading.
	Part               string `json:"part"`
	ReportedModel      string `json:"reported_model"`
	InTokens           int64  `json:"in_tokens"`
	OutTokens          int64  `json:"out_tokens"`
	ThinkTokens        *int64 `json:"think_tokens"`
	CacheReadTokens    int64  `json:"cache_read_tokens"`
	CacheWriteTokens   int64  `json:"cache_write_tokens"`
	CacheWrite1hTokens int64  `json:"cache_write_1h_tokens"`
	Requests           int64  `json:"requests"`
	// Transcripts is null on a grading part that spans more than one cell.
	Transcripts *int64  `json:"transcripts"`
	ActiveMS    int64   `json:"active_ms"`
	USD         *string `json:"usd"`
	RateState   string  `json:"rate_state"`
	ViaGateway  bool    `json:"via_gateway"`
}

// ReportDefinitionsDTO mirrors the report's definitions object: one sentence per figure family.
type ReportDefinitionsDTO struct {
	Cost        string `json:"cost"`
	AtClose     string `json:"at_close"`
	StepLabel   string `json:"step_label"`
	StepOptions string `json:"step_options"`
	Requests    string `json:"requests"`
}

// ReportFiltersDTO mirrors the report's filter echo. Since and Until are null when unset, because
// no instant is the honest value for "no bound"; the string filters are "" when unset.
type ReportFiltersDTO struct {
	Agent    string                 `json:"agent"`
	Instance string                 `json:"instance"`
	Model    string                 `json:"model"`
	Step     string                 `json:"step"`
	Since    *string                `json:"since"`
	Until    *string                `json:"until"`
	Options  ReportFilterOptionsDTO `json:"options"`
}

// ReportFilterOptionsDTO mirrors filters.options: what the retained records offer to filter by.
type ReportFilterOptionsDTO struct {
	Agents   []string              `json:"agents"`
	Models   []string              `json:"models"`
	Runs     []string              `json:"runs"`
	Steps    []ReportStepOptionDTO `json:"steps"`
	RunLines []string              `json:"run_lines"`
}

// ReportStepOptionDTO mirrors one filters.options.steps entry. Value is "<formula>/<label>", and
// only values the step filter accepts are offered.
type ReportStepOptionDTO struct {
	Value   string `json:"value"`
	Formula string `json:"formula"`
	Label   string `json:"label"`
	Title   string `json:"title"`
}

// ReportRunLineDTO mirrors one run_lines entry: a run's line (before the first step, between steps,
// after the last step, improvement) with the same cost object as a row.
type ReportRunLineDTO struct {
	Agent      string        `json:"agent"`
	InstanceID string        `json:"instance_id"`
	Scope      string        `json:"scope"`
	Cost       ReportCostDTO `json:"cost"`
}

// ReportUnattributedDTO mirrors one unattributed entry: one worktree's nested sessions that two
// agents have equal evidence for. report-cost.json carries one, which pins these key names.
type ReportUnattributedDTO struct {
	Worktree string        `json:"worktree"`
	Cost     ReportCostDTO `json:"cost"`
}

// ReportBreakdownsDTO mirrors the breakdowns object. Each list is sorted by its key.
//
// The entry types repeat the figure columns rather than embedding one struct: every entry family has
// its own key set, and an embedded struct carries no json name of its own, so the golden key walk
// could not tell a mirrored column from a missing one.
type ReportBreakdownsDTO struct {
	ByAgent []ReportAgentBreakdownDTO `json:"by_agent"`
	ByModel []ReportModelBreakdownDTO `json:"by_model"`
	ByRun   []ReportRunBreakdownDTO   `json:"by_run"`
	ByStep  []ReportStepBreakdownDTO  `json:"by_step"`
}

// ReportFigureDTO is a breakdown figure with no key of its own: by_run's steps and grading lines.
type ReportFigureDTO struct {
	InTokens         int64   `json:"in_tokens"`
	OutTokens        int64   `json:"out_tokens"`
	ThinkTokens      *int64  `json:"think_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Requests         int64   `json:"requests"`
	USD              *string `json:"usd"`
	RateState        string  `json:"rate_state"`
	ViaGateway       bool    `json:"via_gateway"`
}

// ReportModelFigureDTO is one models[] entry of a by_agent or by_run entry.
type ReportModelFigureDTO struct {
	ReportedModel    string  `json:"reported_model"`
	InTokens         int64   `json:"in_tokens"`
	OutTokens        int64   `json:"out_tokens"`
	ThinkTokens      *int64  `json:"think_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Requests         int64   `json:"requests"`
	USD              *string `json:"usd"`
	RateState        string  `json:"rate_state"`
	ViaGateway       bool    `json:"via_gateway"`
}

// ReportRunLineFigureDTO is one lines[] entry of a by_run entry, keyed by the run-line scope.
type ReportRunLineFigureDTO struct {
	Scope            string  `json:"scope"`
	InTokens         int64   `json:"in_tokens"`
	OutTokens        int64   `json:"out_tokens"`
	ThinkTokens      *int64  `json:"think_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Requests         int64   `json:"requests"`
	USD              *string `json:"usd"`
	RateState        string  `json:"rate_state"`
	ViaGateway       bool    `json:"via_gateway"`
}

// ReportAgentBreakdownDTO mirrors one breakdowns.by_agent entry.
type ReportAgentBreakdownDTO struct {
	Agent            string  `json:"agent"`
	InTokens         int64   `json:"in_tokens"`
	OutTokens        int64   `json:"out_tokens"`
	ThinkTokens      *int64  `json:"think_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Requests         int64   `json:"requests"`
	USD              *string `json:"usd"`
	RateState        string  `json:"rate_state"`
	ViaGateway       bool    `json:"via_gateway"`
	// PaneSessions counts the agent's own sessions, NestedSessions the nested ones, GraderRuns the
	// grading transcripts: null when one scope's grading spans more than one cell.
	PaneSessions   int64                  `json:"pane_sessions"`
	NestedSessions int64                  `json:"nested_sessions"`
	GraderRuns     *int64                 `json:"grader_runs"`
	ActiveMS       int64                  `json:"active_ms"`
	Models         []ReportModelFigureDTO `json:"models"`
}

// ReportModelBreakdownDTO mirrors one breakdowns.by_model entry, counting only that model's cells.
type ReportModelBreakdownDTO struct {
	ReportedModel    string  `json:"reported_model"`
	InTokens         int64   `json:"in_tokens"`
	OutTokens        int64   `json:"out_tokens"`
	ThinkTokens      *int64  `json:"think_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Requests         int64   `json:"requests"`
	USD              *string `json:"usd"`
	RateState        string  `json:"rate_state"`
	ViaGateway       bool    `json:"via_gateway"`
	ActiveMS         int64   `json:"active_ms"`
}

// ReportRunBreakdownDTO mirrors one breakdowns.by_run entry. Grading is its own line and is counted
// once in the entry's total.
type ReportRunBreakdownDTO struct {
	InstanceID       string                   `json:"instance_id"`
	Agent            string                   `json:"agent"`
	InTokens         int64                    `json:"in_tokens"`
	OutTokens        int64                    `json:"out_tokens"`
	ThinkTokens      *int64                   `json:"think_tokens"`
	CacheReadTokens  int64                    `json:"cache_read_tokens"`
	CacheWriteTokens int64                    `json:"cache_write_tokens"`
	Requests         int64                    `json:"requests"`
	USD              *string                  `json:"usd"`
	RateState        string                   `json:"rate_state"`
	ViaGateway       bool                     `json:"via_gateway"`
	PaneSessions     int64                    `json:"pane_sessions"`
	NestedSessions   int64                    `json:"nested_sessions"`
	GraderRuns       *int64                   `json:"grader_runs"`
	ActiveMS         int64                    `json:"active_ms"`
	Models           []ReportModelFigureDTO   `json:"models"`
	Steps            ReportFigureDTO          `json:"steps"`
	Lines            []ReportRunLineFigureDTO `json:"lines"`
	Grading          ReportFigureDTO          `json:"grading"`
}

// ReportStepBreakdownDTO mirrors one breakdowns.by_step entry, keyed by (formula, step label) and
// built from closed steps only.
type ReportStepBreakdownDTO struct {
	Formula          string  `json:"formula"`
	StepLabel        string  `json:"step_label"`
	InTokens         int64   `json:"in_tokens"`
	OutTokens        int64   `json:"out_tokens"`
	ThinkTokens      *int64  `json:"think_tokens"`
	CacheReadTokens  int64   `json:"cache_read_tokens"`
	CacheWriteTokens int64   `json:"cache_write_tokens"`
	Requests         int64   `json:"requests"`
	USD              *string `json:"usd"`
	RateState        string  `json:"rate_state"`
	ViaGateway       bool    `json:"via_gateway"`
	DurationMS       int64   `json:"duration_ms"`
	Count            int64   `json:"count"`
}

// ReportRatesDTO mirrors the rates object. AsOf is the compiled rate table's date; it is null only
// where nobody could know it (the not-installed payload: the console does not carry the table).
type ReportRatesDTO struct {
	AsOf         *string  `json:"as_of"`
	NoRateModels []string `json:"no_rate_models"`
}

// ReportCoverageDTO mirrors the coverage object: what the figures do not cover, counted, so a gap is
// a stated number rather than a silent shortfall.
type ReportCoverageDTO struct {
	ScopesByState ReportScopesByStateDTO `json:"scopes_by_state"`
	PendingScopes int64                  `json:"pending_scopes"`
	// OldestPendingAgeMS is null when no scope is pending.
	OldestPendingAgeMS *int64                    `json:"oldest_pending_age_ms"`
	NoFigureByReason   ReportNoFigureByReasonDTO `json:"no_figure_by_reason"`
	// OldestRetainedTS is null when no record is retained.
	OldestRetainedTS             *string `json:"oldest_retained_ts"`
	BeforeUpgradeSteps           int64   `json:"before_upgrade_steps"`
	UnclosedStepsInContinuedRuns int64   `json:"unclosed_steps_in_continued_runs"`
	RecordingOffIntervals        int64   `json:"recording_off_intervals"`
	// HeadlessUnattributedSessions and OneSidedSessions are null when a matched commit does not record
	// them (written before the counts); OverCapScopes is null when a scope still owed went unread. A
	// null must survive the mirror, never read as zero ("none seen").
	HeadlessUnattributedSessions *int64               `json:"headless_unattributed_sessions"`
	OneSidedSessions             *int64               `json:"one_sided_sessions"`
	UnrecognisedIDs              int64                `json:"unrecognised_ids"`
	CellsWithoutEndpoint         int64                `json:"cells_without_endpoint"`
	NotComputedScopes            int64                `json:"not_computed_scopes"`
	OverCapScopes                *int64               `json:"over_cap_scopes"`
	SupersededCommits            int64                `json:"superseded_commits"`
	RosterRead                   bool                 `json:"roster_read"`
	ReadFinished                 bool                 `json:"read_finished"`
	Retention                    []ReportRetentionDTO `json:"retention"`
}

// ReportScopesByStateDTO mirrors coverage.scopes_by_state: one count per cost state.
type ReportScopesByStateDTO struct {
	Exact         int64 `json:"exact"`
	Settling      int64 `json:"settling"`
	Open          int64 `json:"open"`
	BeforeUpgrade int64 `json:"before_upgrade"`
	Partial       int64 `json:"partial"`
	Unverified    int64 `json:"unverified"`
	Unmeasured    int64 `json:"unmeasured"`
}

// ReportNoFigureByReasonDTO mirrors coverage.no_figure_by_reason: scopes with no figure, by reason.
type ReportNoFigureByReasonDTO struct {
	TranscriptExpired     int64 `json:"transcript_expired"`
	NoOpening             int64 `json:"no_opening"`
	OpenedBeforeRecording int64 `json:"opened_before_recording"`
	UnverifiedShape       int64 `json:"unverified_shape"`
	ForcedHorizon         int64 `json:"forced_horizon"`
	TranscriptNotFound    int64 `json:"transcript_not_found"`
	HistoryExpired        int64 `json:"history_expired"`
}

// ReportRetentionDTO mirrors one coverage.retention entry: one per enumerated agent.
type ReportRetentionDTO struct {
	Agent                string                  `json:"agent"`
	Steps                ReportRetentionStepsDTO `json:"steps"`
	Cost                 ReportRetentionCostDTO  `json:"cost"`
	HistoryExpiredScopes int64                   `json:"history_expired_scopes"`
}

// ReportRetentionStepsDTO mirrors a retention entry's steps-file counts. OldestRetainedTS is null
// when the file holds no record.
type ReportRetentionStepsDTO struct {
	DeletedByAgeRecords      int64   `json:"deleted_by_age_records"`
	DeletedByGuardRecords    int64   `json:"deleted_by_guard_records"`
	GuardHits                int64   `json:"guard_hits"`
	DeletedUnexportedRecords int64   `json:"deleted_unexported_records"`
	OldestRetainedTS         *string `json:"oldest_retained_ts"`
}

// ReportRetentionCostDTO mirrors a retention entry's cost-file counts.
type ReportRetentionCostDTO struct {
	DeletedByAgeRecords   int64   `json:"deleted_by_age_records"`
	DeletedByGuardRecords int64   `json:"deleted_by_guard_records"`
	GuardHits             int64   `json:"guard_hits"`
	OldestRetainedTS      *string `json:"oldest_retained_ts"`
}

// ReportRequestDTO mirrors one requests entry: one request of one instance, computed on
// read and never stored. Without --requests the array is empty; report-requests.json carries rows,
// which pins these key names. The rate-key columns let a reader reprice the request from the compiled table; Credited is
// an int like the root's rate key.
type ReportRequestDTO struct {
	MessageID string `json:"message_id"`
	// Transcript is the file's base name, never a path.
	Transcript string `json:"transcript"`
	SessionID  string `json:"session_id"`
	// SubagentID is "" for a pane or headless session's own request.
	SubagentID string `json:"subagent_id"`
	Scope      string `json:"scope"`
	// Step is "<formula>/<step label>" or the run-line name.
	Step               string  `json:"step"`
	Part               string  `json:"part"`
	ReportedModel      string  `json:"reported_model"`
	TS                 string  `json:"ts"`
	InTokens           int64   `json:"in_tokens"`
	OutTokens          int64   `json:"out_tokens"`
	ThinkTokens        *int64  `json:"think_tokens"`
	CacheReadTokens    int64   `json:"cache_read_tokens"`
	CacheWriteTokens   int64   `json:"cache_write_tokens"`
	CacheWrite1hTokens int64   `json:"cache_write_1h_tokens"`
	ActiveMS           int64   `json:"active_ms"`
	USD                *string `json:"usd"`
	RateState          string  `json:"rate_state"`
	Speed              string  `json:"speed"`
	ServiceTier        string  `json:"service_tier"`
	InferenceGeo       string  `json:"inference_geo"`
	CtxBand            string  `json:"ctx_band"`
	Credited           int     `json:"credited"`
	Endpoint           string  `json:"endpoint"`
	RateDay            string  `json:"rate_day"`
}

// ReadStatsDTO mirrors internal/cmd/telemetry_json.go telemetryReadStatsJSON.
type ReadStatsDTO struct {
	Malformed         int `json:"malformed"`
	Dropped           int `json:"dropped"`
	DroppedUnexported int `json:"dropped_unexported"`
}

// ErrorDTO mirrors internal/cmd/telemetry_json.go telemetryJSONError.
//
// It is a SEPARATE type, not folded into StateDTO the way the dispatch reader folds its own
// envelope. The corpus proves why: status-error-infra.json has exactly three keys {v,state,error},
// while the other status goldens carry installed/recording/backend. Folding them would add an
// "error" key to all of those on re-encode, and since ,omitempty is banned family-wide that
// difference cannot be hidden.
type ErrorDTO struct {
	V     int    `json:"v"`
	State string `json:"state"`
	Error string `json:"error"`
}

// UsageDTO mirrors internal/cmd/telemetry_usage.go telemetryUsageJSON.
type UsageDTO struct {
	V     int    `json:"v"`
	State string `json:"state"`
	// Endpoint is display-safe: userinfo is stripped root-side before it is carried.
	Endpoint string          `json:"endpoint"`
	Window   UsageWindowDTO  `json:"window"`
	Filters  UsageFiltersDTO `json:"filters"`
	Tokens   UsageTokensDTO  `json:"tokens"`
	Metrics  UsageMetricsDTO `json:"metrics"`
	// Cause states why no query ran. It never names a header.
	Cause string `json:"cause"`
}

// UsageWindowDTO mirrors telemetryUsageWindowJSON. The window is echoed so the choice is visible
// rather than assumed.
type UsageWindowDTO struct {
	StartUS int64 `json:"start_us"`
	EndUS   int64 `json:"end_us"`
	Limit   int   `json:"limit"`
}

// UsageFiltersDTO mirrors telemetryUsageFilterJSON — the filters actually applied, echoed back so a
// panel cannot show rows under a filter the query did not use.
type UsageFiltersDTO struct {
	Agent    string `json:"agent"`
	Instance string `json:"instance"`
}

// UsageTokensDTO mirrors telemetryUsageTokensJSON. Total and Truncated travel together because a
// row cap that is not visible in the payload is truncation presented as totality.
type UsageTokensDTO struct {
	State     string        `json:"state"`
	Rows      []UsageRowDTO `json:"rows"`
	Total     int           `json:"total"`
	Truncated bool          `json:"truncated"`
	// Detail carries the backend's own error class, bounded and redacted root-side.
	Detail string `json:"detail"`
}

// UsageRowDTO mirrors telemetryUsageRowJSON — the shipped view's output shape, column for column.
type UsageRowDTO struct {
	FormulaRun   string `json:"formula_run"`
	Agent        string `json:"agent"`
	Model        string `json:"model"`
	StepBucket   string `json:"step_bucket"`
	StepOrder    Count  `json:"step_order"`
	Requests     Count  `json:"requests"`
	InputTokens  Count  `json:"input_tokens"`
	OutputTokens Count  `json:"output_tokens"`
	TotalTokens  Count  `json:"total_tokens"`
}

// UsageMetricsDTO mirrors telemetryUsageMetricsJSON. AtUS is stated separately because the metrics
// half does NOT honour the window above — reporting a window it ignored would be the same kind of
// lie as a silent row cap.
type UsageMetricsDTO struct {
	State  string              `json:"state"`
	Rows   []UsageMetricRowDTO `json:"rows"`
	AtUS   int64               `json:"at_us"`
	Detail string              `json:"detail"`
}

// UsageMetricRowDTO mirrors telemetryUsageMetricRowJSON. Labels is what makes one row different
// from the next; the root fills it from an ALLOWLIST, never a copy of the series' labels, because
// the raw set carries identity fields and this payload is rendered in a browser.
type UsageMetricRowDTO struct {
	Metric   string            `json:"metric"`
	Agent    string            `json:"agent"`
	Instance string            `json:"instance"`
	Labels   map[string]string `json:"labels"`
	Value    string            `json:"value"`
}

// Count mirrors internal/cmd/telemetry_usage.go usageCount, including its tolerance.
//
// The tolerance is the point, not an accident: the root accepts a quoted string or a float because
// the backend's wire type "is not something to assume", and a plain int field would turn a single
// 2.0 into an unmarshal error for the WHOLE response — a healthy backend rendered as a broken one by
// a JSON encoding detail. A mirror STRICTER than its producer would re-introduce exactly that bug
// one layer up, where it would surface as a relay failure.
type Count int

func (c *Count) UnmarshalJSON(data []byte) error {
	s := strings.Trim(strings.TrimSpace(string(data)), `"`)
	if s == "" || s == "null" {
		*c = 0
		return nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return fmt.Errorf("not a number: %s", s)
	}
	*c = Count(int(f))
	return nil
}

func (c Count) MarshalJSON() ([]byte, error) { return []byte(strconv.Itoa(int(c))), nil }

// --- the not-installed payloads ---
//
// These are what the routes render when the console has no telemetry reader wired. Each is its OWN
// route's DTO family with a complete key set and a visibly not-ok state.
//
// The alternative — a 500, which every other Convention-A handler in the server does on a nil seam —
// would render a state the operator needs to SEE as a fault of the console. The other alternative,
// an empty-but-ok payload, is worse: it is byte-identical to a healthy factory with no data yet.

// notInstalledCause names the CONSOLE's own fault. It deliberately does not claim the factory has no
// telemetry configured, because that measurement was never taken — the reader was simply never
// wired. Asserting the stronger claim would be a fabrication of exactly the kind this surface exists
// to eliminate.
const notInstalledCause = "the console's telemetry reader is not configured"

// NotInstalledStatus is the status payload for an unwired seam: nothing read, nothing probed, and a
// cause naming why.
func NotInstalledStatus() StateDTO {
	var dto StateDTO
	dto.V = SchemaVersion
	dto.State = StateDegraded
	dto.Backend.Signals = []SignalDTO{} // an array, never null — consumers iterate without a guard
	dto.UnprobedCause = notInstalledCause
	return dto
}

// NotInstalledReport is the report payload for an unwired seam.
//
// state is "degraded", not "ok". The report enum has no "not installed" value — it is closed at
// {ok, degraded, error} and the corpus pins that — so "ok" with an empty row set was the tempting
// choice, and it is precisely the defect this feature exists to remove: it is byte-identical to a
// healthy factory that simply has no records yet, leaving the operator no way to tell "nothing
// happened" from "nothing is wired". "degraded" costs this route a second meaning for that value
// (its other one is "records were lost"), which is a documentation burden rather than a correctness
// one, and it is the only in-enum value that is visibly not-ok.
//
// #780: every cost key is present, because degradation is a value
// difference and never a shape difference. Nothing was read, so nothing is figured: every array is
// empty, every count is zero, and the totals are the cost object with no figure (state
// "unmeasured", total null) rather than an exact zero, which would claim a measurement. null
// appears at exactly the paths of testdata/not-installed-nullable-paths.txt:
//   - totals.reason, totals.settled_at, totals.total: no figure, so no reason or settle to name;
//   - filters.since, filters.until: unset (the string filters are "");
//   - rates.as_of: the console does not carry the compiled rate table, so it cannot know its date;
//   - coverage.oldest_pending_age_ms, coverage.oldest_retained_ts: nothing pending, nothing read;
//   - coverage.headless_unattributed_sessions, coverage.one_sided_sessions, coverage.over_cap_scopes:
//     not counted (the root's first two are null when a matched commit predates them; the third is
//     null whenever a scope went unread, and here nothing was read).
//
// The definitions keep their keys with "" values: the sentences are constants of the root's package
// cmd, which this module cannot import, and a copy here would drift from them. roster_read and
// read_finished are false because neither the roster nor the records were read.
func NotInstalledReport() ReportDTO {
	return ReportDTO{
		V:     SchemaVersion,
		State: StateDegraded,
		Rows:  []ReportRowDTO{},
		Filters: ReportFiltersDTO{
			Options: ReportFilterOptionsDTO{
				Agents:   []string{},
				Models:   []string{},
				Runs:     []string{},
				Steps:    []ReportStepOptionDTO{},
				RunLines: []string{},
			},
		},
		RunLines: []ReportRunLineDTO{},
		Breakdowns: ReportBreakdownsDTO{
			ByAgent: []ReportAgentBreakdownDTO{},
			ByModel: []ReportModelBreakdownDTO{},
			ByRun:   []ReportRunBreakdownDTO{},
			ByStep:  []ReportStepBreakdownDTO{},
		},
		Unattributed: []ReportUnattributedDTO{},
		Totals: ReportCostDTO{
			State: costStateUnmeasured,
			Parts: []ReportCostPartDTO{},
		},
		Rates:    ReportRatesDTO{NoRateModels: []string{}},
		Coverage: ReportCoverageDTO{Retention: []ReportRetentionDTO{}},
		Requests: []ReportRequestDTO{},
	}
}

// costStateUnmeasured is the cost state of a scope with no figure (mirrors
// internal/telemetry/event.go CostStateUnmeasured).
const costStateUnmeasured = "unmeasured"

// NotInstalledUsage is the usage payload for an unwired seam. Unlike the other two this enum has the
// exact value for the situation, and the root itself takes this shape in the analogous case: it
// emits a FULL Usage DTO with not_installed plus a cause rather than the generic error envelope,
// because the envelope would put a sixth value outside a closed enum and make the key set vary with
// the state.
func NotInstalledUsage() UsageDTO {
	return UsageDTO{
		V:     SchemaVersion,
		State: UsageNotInstalled,
		Tokens: UsageTokensDTO{
			State: UsageNotInstalled,
			Rows:  []UsageRowDTO{},
		},
		Metrics: UsageMetricsDTO{
			State: UsageNotInstalled,
			Rows:  []UsageMetricRowDTO{},
		},
		Cause: notInstalledCause,
	}
}

// Service reads the telemetry surface through a Reader.
type Service struct {
	src Reader
}

// New builds a Service over the given source (production: an *exec.Wrapper).
func New(src Reader) *Service {
	return &Service{src: src}
}

// Status relays `af telemetry status --json`.
func (s *Service) Status(ctx context.Context) (json.RawMessage, error) {
	raw, err := s.src.TelemetryStatus(ctx)
	if err != nil {
		return nil, relayErr(err)
	}
	return relay(raw, func(state string) bool { return isStatusState(state) })
}

// Report relays `af telemetry report --json`. Filters are validated by the wrapper before exec; an
// empty filter means unfiltered.
func (s *Service) Report(ctx context.Context, f exec.TelemetryFilter) (json.RawMessage, error) {
	raw, err := s.src.TelemetryReport(ctx, f)
	if err != nil {
		return nil, relayErr(err)
	}
	return relay(raw, func(state string) bool { return isStatusState(state) })
}

// Usage relays `af telemetry usage --json`. Its state enum is the five-value one, not the three.
//
// StateError is accepted in ADDITION to those five. That is not the usage enum leaking into the
// status enum: the infra-failure envelope {v,state:"error",error} is emitted by the command layer
// BEFORE any verb-specific code runs — it is how "not in an agentfactory workspace" is reported —
// so it can precede any of the three reads. Rejecting it here would turn a designed, committed
// payload into a relay failure on exactly the path where the operator most needs to be told why.
func (s *Service) Usage(ctx context.Context, agent, instance string) (json.RawMessage, error) {
	raw, err := s.src.TelemetryUsage(ctx, agent, instance)
	if err != nil {
		return nil, relayErr(err)
	}
	return relay(raw, func(state string) bool { return isUsageState(state) || state == StateError })
}

// relay decodes just enough of the payload to be sure it IS a payload, then returns the original
// bytes.
//
// Only the envelope is checked — the schema version and the state's membership in the route's closed
// enum. Individual fields are not validated, because a field this mirror does not know about is
// additive evolution and must still reach the browser.
//
// A state outside the enum is treated as a relay failure rather than passed through. The root goes
// to the trouble of pinning both enums closed at the command boundary, so an unknown value means
// genuine skew between the af binary and this console — the failure mode where both lanes stay green
// and the console's panel is quietly wrong. Failing loudly is the intent.
func relay(raw string, stateOK func(string) bool) (json.RawMessage, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: the telemetry command produced no output", ErrRelay)
	}

	var env struct {
		V     *int    `json:"v"`
		State *string `json:"state"`
	}
	if err := json.Unmarshal([]byte(trimmed), &env); err != nil {
		return nil, fmt.Errorf("%w: the telemetry command's output could not be read as JSON", ErrRelay)
	}
	if env.V == nil {
		return nil, fmt.Errorf("%w: the payload carries no schema version", ErrRelay)
	}
	if *env.V != SchemaVersion {
		return nil, fmt.Errorf("%w: the payload's schema version is not one this console understands", ErrRelay)
	}
	if env.State == nil {
		return nil, fmt.Errorf("%w: the payload carries no state", ErrRelay)
	}
	if !stateOK(*env.State) {
		return nil, fmt.Errorf("%w: the payload's state is not one this console understands", ErrRelay)
	}
	return json.RawMessage(trimmed), nil
}

// relayErr wraps a seam failure without carrying its text.
//
// The underlying error is deliberately DISCARDED rather than wrapped for display: ExecRunner embeds
// the child's stderr in its error string, and a credential failure names the header there. Anything
// derived from it would travel into a JSON payload delivered to a browser.
func relayErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: the telemetry command could not be run", ErrRelay)
}

func isStatusState(s string) bool {
	switch s {
	case StateOK, StateDegraded, StateError:
		return true
	}
	return false
}

func isUsageState(s string) bool {
	switch s {
	case UsageOK, UsageNotInstalled, UsageBackendDown, UsageCredentialRejected, UsageQueryFailed:
		return true
	}
	return false
}
