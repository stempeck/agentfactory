package cmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// This file is the machine-readable half of af telemetry, and it deliberately does NOT reuse the
// human formatters' layering.
//
// Those formatters report a layered truth: the gate is answered first and, when it reads off, the
// configuration beneath it is never opened and the backend is never contacted. That layering is
// right for a terminal — an operator who has switched telemetry off does not need three more
// lines — and a test pins it. It is wrong for a consumer. Under it, "off but installed" and "off
// but never installed" are the same answer, and reachability is only ever known in the fully
// healthy case, so the states an operator most needs named are exactly the ones that cannot be
// represented.
//
// Here every axis is computed every time. The gate never gates the configuration, and neither
// gates the probe. Degradation travels as data — in the payload's own fields — so these verbs
// exit 0 in every state and a consumer branches on `state` rather than on an exit code, matching
// af dispatch status --json. The three axes are independent objects rather than one collapsed
// enum, which is what makes their whole combination space representable by construction.
const (
	telemetryStateOK       = "ok"
	telemetryStateDegraded = "degraded"
	telemetryStateError    = "error"
)

// telemetryStateJSON is the State DTO. Carrying `state` on a SUCCESS payload diverges from the
// house idiom, where `.state` discriminates errors only and success payloads omit it (see
// dispatchStatusJSON and formulaShowOutput). The divergence is deliberate and matches af step
// current, the other command whose subject is a genuine state machine: here the whole point of
// the payload is which of several healthy-looking-but-dark states the factory is in, so a
// consumer needs the summary verdict on every response, not just failing ones.
//
// No field is omitempty, anywhere in this file. A schema snapshot pins a shape; if degradation
// removed keys, the shape would vary with the state and the pin would mean nothing. Degradation
// is always a difference in VALUE.
type telemetryStateJSON struct {
	V         int    `json:"v"`
	State     string `json:"state"`
	Installed struct {
		Present  bool   `json:"present"`
		Valid    bool   `json:"valid"`
		Endpoint string `json:"endpoint"`
		// The count, never the names and never the values. A header value is a credential or a
		// reference to one, and an error message is the easiest place to spill one into a log.
		HeaderCount int `json:"header_count"`
	} `json:"installed"`
	Recording struct {
		Enabled bool `json:"enabled"`
	} `json:"recording"`
	Backend struct {
		Probed  bool                  `json:"probed"`
		Signals []telemetrySignalJSON `json:"signals"`
	} `json:"backend"`
	UnprobedCause string `json:"unprobed_cause"`
	// StepContext is the effective per-step context budget (#622 C7). It is carried on every
	// payload, not only when a step_context block exists on disk, because the values are what the
	// factory is RUNNING — an absent block means the shipped defaults are in force, which is a
	// value, not an absence. Unlike the three axes above it does not participate in the state
	// verdict: it describes what would be measured, never whether anything is being measured.
	StepContext telemetryStepContextJSON `json:"step_context"`
}

// telemetryStepContextJSON mirrors config.StepContextConfig rather than embedding it, for the same
// reason the rest of this file mirrors: the DTO's shape is a contract with the console, and a
// config struct is free to grow keys that have no business on a status payload.
type telemetryStepContextJSON struct {
	BoundTokens int `json:"bound_tokens"`
	HandoffPct  int `json:"handoff_pct"`
}

// telemetrySignalJSON reuses ProbeResult's own rendering rather than re-describing a verdict, so
// the console and the terminal can never disagree about the same backend. The probed URL is
// deliberately absent: it is derived from the endpoint the payload already carries, and repeating
// it per signal would multiply the places an endpoint can leak into a screenshot.
type telemetrySignalJSON struct {
	Label   string `json:"label"`
	OK      bool   `json:"ok"`
	Status  int    `json:"status"`
	Summary string `json:"summary"`
}

// telemetryReportJSON is the Report DTO. Its rows are projected from the raw step records rather
// than from the table renderer's row type, whose every field is a pre-formatted display string —
// a consumer needs durations it can compare, not durations it must re-parse.
//
// The #780 Phase 3 keys are always present like every other key of the
// family: a list with nothing in it is [], a figure nobody has is null, never an absent key.
type telemetryReportJSON struct {
	V            int                         `json:"v"`
	State        string                      `json:"state"`
	Rows         []telemetryReportRowJSON    `json:"rows"`
	Stats        telemetryReadStatsJSON      `json:"stats"`
	Definitions  telemetryDefinitionsJSON    `json:"definitions"`
	Filters      telemetryFiltersJSON        `json:"filters"`
	RunLines     []telemetryRunLineJSON      `json:"run_lines"`
	Breakdowns   telemetryBreakdownsJSON     `json:"breakdowns"`
	Unattributed []telemetryUnattributedJSON `json:"unattributed"`
	Totals       telemetryCostJSON           `json:"totals"`
	Rates        telemetryRatesJSON          `json:"rates"`
	Coverage     telemetryCoverageJSON       `json:"coverage"`
	Requests     []telemetryRequestJSON      `json:"requests"`
}

// The cost types are named, never inline: the contract-doc test reads the row struct's
// tags up to its first closing brace, and an inline cost struct would put token columns there.

// telemetryDefinitionsJSON is RL-107's fixed-key object; every value is a telemetryDefinition*
// constant.
type telemetryDefinitionsJSON struct {
	Cost        string `json:"cost"`
	AtClose     string `json:"at_close"`
	StepLabel   string `json:"step_label"`
	StepOptions string `json:"step_options"`
	Requests    string `json:"requests"`
}

// telemetryFiltersJSON echoes the applied filter (an unset string is "", an unset instant
// null) and the values a picker can offer.
type telemetryFiltersJSON struct {
	Agent    string                     `json:"agent"`
	Instance string                     `json:"instance"`
	Model    string                     `json:"model"`
	Step     string                     `json:"step"`
	Since    *string                    `json:"since"`
	Until    *string                    `json:"until"`
	Options  telemetryFilterOptionsJSON `json:"options"`
}

type telemetryFilterOptionsJSON struct {
	Agents   []string                  `json:"agents"`
	Models   []string                  `json:"models"`
	Runs     []string                  `json:"runs"`
	Steps    []telemetryStepOptionJSON `json:"steps"`
	RunLines []string                  `json:"run_lines"`
}

// telemetryStepOptionJSON is "selected by label, shown by title, formula beside".
type telemetryStepOptionJSON struct {
	Value   string `json:"value"`
	Formula string `json:"formula"`
	Label   string `json:"label"`
	Title   string `json:"title"`
}

// telemetryCostJSON is one cost object: a row's, a run line's, an unattributed line's and the
// totals. Total is the nullable leaf; parts is [] whenever there is no figure.
type telemetryCostJSON struct {
	State     string                  `json:"state"`
	Reason    *string                 `json:"reason"`
	SettledAt *string                 `json:"settled_at"`
	Total     *telemetryCostTotalJSON `json:"total"`
	Parts     []telemetryCostPartJSON `json:"parts"`
}

// telemetryCostTotalJSON is cost.total. usd and every usd_by_class leaf are a six-place decimal
// string or null: null whenever a cell did not price, never a partial sum.
type telemetryCostTotalJSON struct {
	InTokens         int64                   `json:"in_tokens"`
	OutTokens        int64                   `json:"out_tokens"`
	ThinkTokens      *int64                  `json:"think_tokens"`
	CacheReadTokens  int64                   `json:"cache_read_tokens"`
	CacheWriteTokens int64                   `json:"cache_write_tokens"`
	Requests         int64                   `json:"requests"`
	USD              *string                 `json:"usd"`
	RateState        string                  `json:"rate_state"`
	AfterAsOf        bool                    `json:"after_as_of"`
	ViaGateway       bool                    `json:"via_gateway"`
	USDByClass       telemetryUSDByClassJSON `json:"usd_by_class"`
}

// telemetryUSDByClassJSON is RL-96's per-class dollars, each rounded once from its exact sum.
type telemetryUSDByClassJSON struct {
	In           *string `json:"in"`
	Out          *string `json:"out"`
	CacheRead    *string `json:"cache_read"`
	CacheWrite5m *string `json:"cache_write_5m"`
	CacheWrite1h *string `json:"cache_write_1h"`
}

// telemetryCostPartJSON is one cost.parts[] entry: one part under one reported model.
type telemetryCostPartJSON struct {
	Part               string `json:"part"`
	ReportedModel      string `json:"reported_model"`
	InTokens           int64  `json:"in_tokens"`
	OutTokens          int64  `json:"out_tokens"`
	ThinkTokens        *int64 `json:"think_tokens"`
	CacheReadTokens    int64  `json:"cache_read_tokens"`
	CacheWriteTokens   int64  `json:"cache_write_tokens"`
	CacheWrite1hTokens int64  `json:"cache_write_1h_tokens"`
	Requests           int64  `json:"requests"`
	// Transcripts is the contributing files; a grading part counts grader runs in it
	// (DD:235). It is null when one session's sub-agent or nested cells, or one scope's grading
	// cells, are several cells of one part, which may hold the same file.
	Transcripts *int64  `json:"transcripts"`
	ActiveMS    int64   `json:"active_ms"`
	USD         *string `json:"usd"`
	RateState   string  `json:"rate_state"`
	ViaGateway  bool    `json:"via_gateway"`
}

// telemetryCostFigureJSON is the figure every breakdown entry and models[] entry carries: tokens
// by class, requests, dollars and how they priced.
type telemetryCostFigureJSON struct {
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

type telemetryModelFigureJSON struct {
	ReportedModel string `json:"reported_model"`
	telemetryCostFigureJSON
}

// telemetryBreakdownsJSON is DD:538's four lists, each sorted by its key.
type telemetryBreakdownsJSON struct {
	ByAgent []telemetryByAgentJSON `json:"by_agent"`
	ByModel []telemetryByModelJSON `json:"by_model"`
	ByRun   []telemetryByRunJSON   `json:"by_run"`
	ByStep  []telemetryByStepJSON  `json:"by_step"`
}

type telemetryByAgentJSON struct {
	Agent string `json:"agent"`
	telemetryCostFigureJSON
	PaneSessions   int `json:"pane_sessions"`
	NestedSessions int `json:"nested_sessions"`
	// GraderRuns sums each scope's grader runs. It is null when one scope's grading spans more than
	// one cell: grading cells carry no session id, so runs split over cells of one scope cannot be
	// told apart and a sum would guess (C-5).
	GraderRuns *int64                     `json:"grader_runs"`
	ActiveMS   int64                      `json:"active_ms"`
	Models     []telemetryModelFigureJSON `json:"models"`
}

type telemetryByModelJSON struct {
	ReportedModel string `json:"reported_model"`
	telemetryCostFigureJSON
	ActiveMS int64 `json:"active_ms"`
}

// telemetryByRunJSON is one run: its figure, the session counts a pane shows, its steps'
// sum, each run line's figure and its grading counted once.
type telemetryByRunJSON struct {
	InstanceID string `json:"instance_id"`
	Agent      string `json:"agent"`
	telemetryCostFigureJSON
	PaneSessions   int `json:"pane_sessions"`
	NestedSessions int `json:"nested_sessions"`
	// GraderRuns: as telemetryByAgentJSON's.
	GraderRuns *int64                       `json:"grader_runs"`
	ActiveMS   int64                        `json:"active_ms"`
	Models     []telemetryModelFigureJSON   `json:"models"`
	Steps      telemetryCostFigureJSON      `json:"steps"`
	Lines      []telemetryRunLineFigureJSON `json:"lines"`
	Grading    telemetryCostFigureJSON      `json:"grading"`
}

type telemetryRunLineFigureJSON struct {
	Scope string `json:"scope"`
	telemetryCostFigureJSON
}

// telemetryByStepJSON is one formula step over its closed rows; duration_ms is from the stamps
// (OD-2), count the closes that had a start.
type telemetryByStepJSON struct {
	Formula   string `json:"formula"`
	StepLabel string `json:"step_label"`
	telemetryCostFigureJSON
	DurationMS int64 `json:"duration_ms"`
	Count      int   `json:"count"`
}

// telemetryRunLineJSON is one run line of one run (every derived run-line scope, owed or not).
type telemetryRunLineJSON struct {
	Agent      string            `json:"agent"`
	InstanceID string            `json:"instance_id"`
	Scope      string            `json:"scope"`
	Cost       telemetryCostJSON `json:"cost"`
}

// telemetryUnattributedJSON is one worktree's tied sessions no run could claim.
type telemetryUnattributedJSON struct {
	Worktree string            `json:"worktree"`
	Cost     telemetryCostJSON `json:"cost"`
}

type telemetryRatesJSON struct {
	AsOf         string   `json:"as_of"`
	NoRateModels []string `json:"no_rate_models"`
}

// telemetryCoverageJSON is what this read could and could not account for. read_finished
// is false only when the read overran its bound, which is how a reader tells an
// unfinished read from lost records.
type telemetryCoverageJSON struct {
	ScopesByState                telemetryScopesByStateJSON    `json:"scopes_by_state"`
	PendingScopes                int                           `json:"pending_scopes"`
	OldestPendingAgeMS           *int64                        `json:"oldest_pending_age_ms"`
	NoFigureByReason             telemetryNoFigureByReasonJSON `json:"no_figure_by_reason"`
	OldestRetainedTS             *string                       `json:"oldest_retained_ts"`
	BeforeUpgradeSteps           int                           `json:"before_upgrade_steps"`
	UnclosedStepsInContinuedRuns int                           `json:"unclosed_steps_in_continued_runs"`
	RecordingOffIntervals        int                           `json:"recording_off_intervals"`
	// HeadlessUnattributedSessions and OneSidedSessions sum what each matched commit records of the
	// sessions its settle saw and no part counts. Either is null when a matched commit does not
	// record it (written before the counts, or unknown to its settle): a sum missing a member would
	// read as fewer seen (C-5). A headless session no run of the agent was in progress for belongs
	// to no scope and is in neither.
	HeadlessUnattributedSessions *int `json:"headless_unattributed_sessions"`
	OneSidedSessions             *int `json:"one_sided_sessions"`
	UnrecognisedIDs              int  `json:"unrecognised_ids"`
	CellsWithoutEndpoint         int  `json:"cells_without_endpoint"`
	NotComputedScopes            int  `json:"not_computed_scopes"`
	// OverCapScopes is null when a scope still owed went unread, so whether its transcripts are
	// over the tick's cap is not known.
	OverCapScopes     *int                     `json:"over_cap_scopes"`
	SupersededCommits int                      `json:"superseded_commits"`
	RosterRead        bool                     `json:"roster_read"`
	ReadFinished      bool                     `json:"read_finished"`
	Retention         []telemetryRetentionJSON `json:"retention"`
}

type telemetryScopesByStateJSON struct {
	Exact         int `json:"exact"`
	Settling      int `json:"settling"`
	Open          int `json:"open"`
	BeforeUpgrade int `json:"before_upgrade"`
	Partial       int `json:"partial"`
	Unverified    int `json:"unverified"`
	Unmeasured    int `json:"unmeasured"`
}

// telemetryNoFigureByReasonJSON counts the scopes with no figure by RL-13's seven reasons.
type telemetryNoFigureByReasonJSON struct {
	TranscriptExpired     int `json:"transcript_expired"`
	NoOpening             int `json:"no_opening"`
	OpenedBeforeRecording int `json:"opened_before_recording"`
	UnverifiedShape       int `json:"unverified_shape"`
	ForcedHorizon         int `json:"forced_horizon"`
	TranscriptNotFound    int `json:"transcript_not_found"`
	HistoryExpired        int `json:"history_expired"`
}

// telemetryRetentionJSON is one agent's retention record as RL-110 reports it: the step
// file's figures carry the unexported count, the cost file's do not.
type telemetryRetentionJSON struct {
	Agent                string                      `json:"agent"`
	Steps                telemetryRetentionStepsJSON `json:"steps"`
	Cost                 telemetryRetentionCostJSON  `json:"cost"`
	HistoryExpiredScopes int                         `json:"history_expired_scopes"`
}

type telemetryRetentionStepsJSON struct {
	DeletedByAgeRecords      int     `json:"deleted_by_age_records"`
	DeletedByGuardRecords    int     `json:"deleted_by_guard_records"`
	GuardHits                int     `json:"guard_hits"`
	DeletedUnexportedRecords int     `json:"deleted_unexported_records"`
	OldestRetainedTS         *string `json:"oldest_retained_ts"`
}

type telemetryRetentionCostJSON struct {
	DeletedByAgeRecords   int     `json:"deleted_by_age_records"`
	DeletedByGuardRecords int     `json:"deleted_by_guard_records"`
	GuardHits             int     `json:"guard_hits"`
	OldestRetainedTS      *string `json:"oldest_retained_ts"`
}

// telemetryRequestJSON is one --requests row: one request of one instance, priced on
// its own under the rate key it carries, with its transcript's base name and none of its text.
type telemetryRequestJSON struct {
	MessageID          string  `json:"message_id"`
	Transcript         string  `json:"transcript"`
	SessionID          string  `json:"session_id"`
	SubagentID         string  `json:"subagent_id"`
	Scope              string  `json:"scope"`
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

type telemetryReportRowJSON struct {
	Agent string `json:"agent"`
	Step  string `json:"step"`
	// "open" is a DERIVED status with no on-disk constant: the record schema knows only closed,
	// skipped and gate-waiting. It marks a step whose start was recorded and whose end was not —
	// the row an operator most needs to see — so do not "correct" it against the event constants.
	Status string `json:"status"`
	// legacyStatus is Status as the pairing loop derived it, before ended replaced it. Not
	// emitted: af improvement complete counts INTERRUPTED rows by it, so its output is unchanged
	// apart from the additive keys.
	legacyStatus string
	// Elapsed-so-far for an open step, the recorded duration for a closed one.
	DurationMS int `json:"duration_ms"`
	// Empty rather than the table's "-" sentinel: a dash is a thing to print, not a thing to
	// parse, and copying it here would make the consumer strip display syntax back out.
	Started    string `json:"started"`
	Model      string `json:"model"`
	VerbMS     int    `json:"verb_ms"`
	InstanceID string `json:"instance_id"`

	// #622 C6: what this step's context window held, what it spent by its close, and what it was judged
	// against. Every figure is a POINTER, and none is omitempty — the two decisions are one
	// decision. The family rule above bans omitempty so degradation stays a difference in VALUE,
	// and a pointer is what lets that value be an explicit null. A plain int64 would spell "nobody
	// measured this step" and "this step consumed nothing" with the same 0, which is the exact
	// collapse #622 exists to prevent.
	//
	// This is the OPPOSITE convention from StepEvent (event.go:105-122), where every added field
	// IS omitempty — deliberately, because that struct's omitempty keeps recordDigest byte-stable
	// for the export cursor. Two structs, two rules, both load-bearing.
	CtxTokensStart *int64   `json:"ctx_tokens_start"`
	CtxTokensEnd   *int64   `json:"ctx_tokens_end"`
	CtxTokensTotal *int64   `json:"ctx_tokens_total"`
	CtxUsedPct     *float64 `json:"ctx_used_pct"`
	CumTokensDelta *int64   `json:"cum_tokens_delta"`
	CtxBoundTokens *int64   `json:"ctx_bound_tokens"`

	// The two read-time verdicts. Null is a third answer and means "not judged" — there was no
	// recorded bound, or no figure to compare against it. A consumer that read null as false would
	// report every unmeasured step as inside its budget.
	OverOccupancy   *bool `json:"over_occupancy"`
	OverConsumption *bool `json:"over_consumption"`
	// ConsumptionState separates the two ways over_consumption can be null, which a boolean alone
	// cannot: "unattributable" is the HIGH-3 session gate refusing to subtract two sessions'
	// counters, "unmeasurable" is having nothing to subtract at all.
	ConsumptionState string `json:"consumption_state"`

	// The markers that qualify the figures. Null where undecidable — a step with no start figure
	// cannot be called uncompacted any more than it can be called compacted.
	CompactedMidStep   *bool `json:"compacted_mid_step"`
	CtxObservedStale   *bool `json:"ctx_observed_stale"`
	BoundExceedsWindow *bool `json:"bound_exceeds_window"`

	// #622 C10. Empty and null on every row the funnel never recycled; the trigger is carried
	// verbatim so an unrecognised recycle class reads as itself rather than as a decoder fault
	// (recovery.go:68-71). The occupancy is null, never 0, for the four classes that record none.
	InterruptedTrigger     string   `json:"interrupted_trigger"`
	InterruptedObservedPct *float64 `json:"interrupted_observed_pct"`

	// #668 K10: what the step GENERATED. The columns above describe what the window HELD; these
	// describe what was put into it, which is the half a reader had to open the raw JSONL for.
	//
	// Same convention as everything above it, for the same reason: pointer, never omitempty. Only a
	// closed step's transcript is scanned, so every one of these is null on an open row — and null
	// there means "not counted yet", which a zero would spell as "generated nothing".
	//
	// ThinkingShare is derived, not recorded: think_tokens_est over out_tokens, null when out_tokens
	// is absent or zero. It is on the row rather than left to the consumer because the guard against
	// dividing by an uncounted generation is a rule, and a rule restated by every consumer is a rule
	// one of them will get wrong.
	OutTokens      *int64   `json:"out_tokens"`
	ThinkTokensEst *int64   `json:"think_tokens_est"`
	ThinkingShare  *float64 `json:"thinking_share"`
	PeakCtxTokens  *int64   `json:"peak_ctx_tokens"`
	SubagentTokens *int64   `json:"subagent_tokens"`

	// #679 F7: the two authoring-waste signals K10 (improve-agent Phase 1.5b) ranks steps by. Both
	// are recorded/derived per step but had no per-step read surface — only compare's per-run sums.
	// Same convention as the block above: pointer, never omitempty. RepeatReads is null on an open
	// row (only a close records it); Sessions is null where no closed window spanned the step.
	RepeatReads *int64 `json:"repeat_reads"`
	Sessions    *int64 `json:"sessions"`

	// #780 Phase 3: what the row is, the stamps that bound it, and what it cost. Every
	// string is null when absent. step_label is the one stamped at close, so an open row has none
	// (RL-95). profile is model's value under an honest name: it is the profile the session was
	// launched with, not a model any request reported; those are models, from the cost's cells.
	Kind      string            `json:"kind"`
	StepID    *string           `json:"step_id"`
	StepLabel *string           `json:"step_label"`
	StepTitle *string           `json:"step_title"`
	Formula   *string           `json:"formula"`
	StartTS   *string           `json:"start_ts"`
	EndTS     *string           `json:"end_ts"`
	Profile   *string           `json:"profile"`
	Models    []string          `json:"models"`
	Cost      telemetryCostJSON `json:"cost"`
}

type telemetryReadStatsJSON struct {
	Malformed         int `json:"malformed"`
	Dropped           int `json:"dropped"`
	DroppedUnexported int `json:"dropped_unexported"`
}

// telemetryJSONError is the infrastructure-failure envelope. It carries `v` so a consumer can
// version-check before it branches, on every payload it can receive rather than on most of them.
type telemetryJSONError struct {
	V     int    `json:"v"`
	State string `json:"state"`
	Error string `json:"error"`
}

// telemetryStateDTO answers all three axes unconditionally.
//
// The order below is not a layering: no axis is allowed to suppress another. The gate is read
// first only because it is the cheapest, and its value is never consulted again.
func telemetryStateDTO(factoryRoot string) telemetryStateJSON {
	st := telemetryStateJSON{V: telemetry.SchemaVersion}
	// A nil slice marshals to null, which a consumer cannot iterate. Empty is a real answer here
	// and must look like one.
	st.Backend.Signals = make([]telemetrySignalJSON, 0)

	st.Recording.Enabled = telemetryFactoryEnabled(factoryRoot)

	// The loader cannot answer this on its own: an absent telemetry.json yields an empty config
	// and a nil error, which is byte-identical to a present-but-empty one. Distinguishing "never
	// installed" from "installed and blank" is half of what this surface exists for, so presence
	// is established by its own stat, exactly as the human formatter does it.
	_, statErr := os.Stat(config.TelemetryConfigPath(factoryRoot))
	st.Installed.Present = !os.IsNotExist(statErr)

	cfg, loadErr := config.LoadTelemetryConfig(factoryRoot)
	switch {
	case !st.Installed.Present:
		// Nothing to validate. valid stays false so a consumer branching on it alone never reads
		// "the configuration is fine" for a factory that has none.
	case loadErr != nil:
		// The loader's error text names the offending header key, so it is not carried into any
		// field of this payload. valid:false with present:true is the whole report — it says the
		// file exists and could not be used, which is the actionable half, without turning an
		// error string into a way for a header name to reach a browser.
	default:
		st.Installed.Valid = true
		st.Installed.Endpoint = cfg.Endpoint
		st.Installed.HeaderCount = len(cfg.Headers)
	}

	// The backend axis, computed regardless of the gate. Probing only when recording is on would
	// leave reachability unknowable in precisely the dark combinations this payload exists to
	// name — an operator who has switched recording off still needs to know whether turning it
	// back on would achieve anything.
	//
	// Credentials are resolved first: probing with an unresolved reference reports an
	// authentication failure for what is really a configuration problem, and the resulting error
	// names the header. A resolution failure is itself the answer, stated in the operator's terms
	// by a helper whose contract is never to name the header.
	if st.Installed.Valid && st.Installed.Endpoint != "" {
		resolved, derefErr := derefTelemetryHeaders(factoryRoot, *cfg)
		if derefErr != nil {
			st.UnprobedCause = telemetrySecretCause(derefErr)
		} else {
			// Set before the call, not inferred from the result: the probe returns nothing at all
			// for an unreachable-by-configuration endpoint, and "we asked and got no signals" must
			// stay distinguishable from "we never asked".
			st.Backend.Probed = true
			for _, r := range telemetry.Probe(resolved) {
				st.Backend.Signals = append(st.Backend.Signals, telemetrySignalJSON{
					Label:   r.Label,
					OK:      r.OK(),
					Status:  r.Status,
					Summary: r.Summary(),
				})
			}
		}
	}

	// The step-context axis (#622 C7), populated unconditionally like every other axis and
	// deliberately NOT fed into the verdict below: these are the budget a step is judged against,
	// not a statement about whether judging is happening. An unreadable startup config leaves the
	// zero value, which is the honest "we could not read this factory's budget" — the same
	// degradation-is-a-value rule the rest of this file follows.
	if startupCfg, startupErr := config.LoadStartupConfig(factoryRoot); startupErr == nil {
		st.StepContext.BoundTokens = startupCfg.StepContext.BoundTokens
		st.StepContext.HandoffPct = startupCfg.StepContext.HandoffPct
	}

	st.State = telemetryStateVerdict(st)
	return st
}

// telemetryStateVerdict summarises the axes without replacing them. It is a pure function of the
// payload's own fields, so the summary can never disagree with the detail it summarises.
func telemetryStateVerdict(st telemetryStateJSON) string {
	if !st.Recording.Enabled ||
		!st.Installed.Present || !st.Installed.Valid || st.Installed.Endpoint == "" ||
		!st.Backend.Probed {
		return telemetryStateDegraded
	}
	for _, s := range st.Backend.Signals {
		if !s.OK {
			return telemetryStateDegraded
		}
	}
	return telemetryStateOK
}

// telemetryReportDTO is the builder af improvement complete reads (RL-81, its only caller; the
// report verb calls telemetryReportDTOWithin with its own bound). RL-81 rules that verb's output
// unchanged apart from the additive keys, and before this phase its read was the step records of
// every agent, whole and with no bound. So this read has no deadline — no agent is ever cut from
// the verdict's counts, which never read the payload's state — and it folds the records alone
// (recordsOnly): no transcript is read inside the lifecycle verb, and a scope still owed reads
// settling with no figure, as one the pass did not reach. The bound reportSelfBound exists
// for the console's subprocess budget, which does not apply here.
//
// now is a parameter rather than a clock read, for the same reason the table renderer takes one:
// an open step's duration is elapsed-so-far, and a producer that read the clock itself could not
// be tested for determinism. The read trigger is deliberately not here: this builder runs
// inside af improvement complete, which is already a trigger.
func telemetryReportDTO(factoryRoot string, f telemetryReportFilter, now time.Time) (telemetryReportJSON, error) {
	return telemetryReportDTOWithin(factoryRoot, f, now, costNoDeadline, costFoldOpts{recordsOnly: true})
}

// costNoDeadline is a fold deadline no read reaches: the unbounded read of a caller with no budget.
var costNoDeadline = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

// telemetryReportDTOWithin is the builder with the deadline the verb's self-bound set at verb
// entry, so the trigger and the fold share one budget.
func telemetryReportDTOWithin(factoryRoot string, f telemetryReportFilter, now, deadline time.Time, opts costFoldOpts) (telemetryReportJSON, error) {
	out := telemetryReportJSON{V: telemetry.SchemaVersion}
	out.Rows = make([]telemetryReportRowJSON, 0)

	// The fold enumerates the agents (RL-94: the roster and the record files together, with --agent
	// validated before it becomes a path segment, through telemetryReportAgents) and reads each
	// agent's records once; the legacy columns are paired from those same records.
	rp, err := foldTelemetryReport(factoryRoot, f, now, deadline, opts)
	if err != nil {
		return out, err
	}

	// Read once, ahead of the fan-out, exactly as the table renderer does it: both members are
	// factory-wide and a per-agent re-read could observe the funnel log mid-rotation.
	readCtx := newReportReadContext(factoryRoot)

	// The rest of the payload reads the same fold and writes none of out.Rows, so it is built while
	// the rows are; neither writes the fold.
	filled := make(chan struct{})
	go func() {
		defer close(filled)
		rp.fill(&out)
	}()

	// One agent's rows depend on its records alone, so the agents pair at once, and each row's cost
	// is then rendered on its own; the rows keep the roster order the fold keeps.
	type paired struct {
		a       *costAgentFold
		rows    []telemetryReportRowJSON
		stepIDs []string
	}
	perAgent := make([]paired, len(rp.folds))
	costParallel(len(rp.folds), func(ai int) {
		a := rp.folds[ai]
		rows, stepIDs := telemetryJSONRows(a.agent, rp.agentRecords(a), now, readCtx)
		perAgent[ai] = paired{a, rows, stepIDs}
	})
	type at struct{ agent, row int }
	var index []at
	for ai, p := range perAgent {
		for i := range p.rows {
			index = append(index, at{ai, i})
		}
	}
	keep := make([]bool, len(index))
	costParallel(len(index), func(n int) {
		p := perAgent[index[n].agent]
		i := index[n].row
		r, c, ok := rp.rowOf(p.a, p.rows[i].InstanceID, p.stepIDs[i])
		if !ok {
			return // a filter left it out
		}
		rp.decorateJSONRow(&p.rows[i], r, c)
		keep[n] = true
	})
	out.Rows = make([]telemetryReportRowJSON, 0, len(index))
	for n, x := range index {
		if keep[n] {
			out.Rows = append(out.Rows, perAgent[x.agent].rows[x.row])
		}
	}
	<-filled

	stats := rp.readStats()
	out.Stats = telemetryReadStatsJSON{
		Malformed:         stats.Malformed,
		Dropped:           stats.Dropped,
		DroppedUnexported: stats.DroppedUnexported,
	}
	// Accounted for independently of whether any rows survived. A log whose every line is corrupt
	// produces no rows, and reporting that as a plain success would tell an operator "no records
	// yet" about records that exist and cannot be read. A read that overran its bound is degraded
	// too, and coverage.read_finished is what tells it apart from lost records.
	// An unreadable retention record is a record that exists and cannot be read: what retention
	// deleted is unknown, and its zeros in coverage.retention would read as "nothing deleted".
	out.State = rp.reportState()
	return out, nil
}

// telemetryJSONRows pairs one agent's start and end records.
//
// The pairing is re-derived here rather than shared with the table renderer because that renderer
// produces display strings — a duration already rounded and suffixed, a timestamp already
// formatted — and this payload owes its consumer comparable numbers. The BEHAVIOUR is deliberately
// identical: an unfinished step becomes an open row with elapsed-so-far rather than being dropped,
// a re-primed step does not become a second row, and a close whose start was never recorded is
// shown with an unknown start rather than discarded.
//
// The second result is each row's step id, the other half of the key the fold joins its row by.
func telemetryJSONRows(agent string, records []telemetry.StepEvent, now time.Time, readCtx reportReadContext) ([]telemetryReportRowJSON, []string) {
	type key struct{ instance, step string }
	index := map[key]int{}
	rows := make([]telemetryReportRowJSON, 0, len(records))
	// Parallel to rows, holding the records behind each one. The same #622 G9 change the table
	// loop makes, for the same reason: the HIGH-3 gate needs the matched step_start's SessionID
	// and cum_tokens, and a row index carries neither.
	pairs := make([]stepPair, 0, len(records))

	// A pair points into records rather than at a copy of each record.
	for ri := range records {
		r := &records[ri]
		k := key{r.InstanceID, r.StepID}
		switch r.Event {
		case telemetry.EventStepStart:
			if _, seen := index[k]; seen {
				// A re-prime. Records arrive oldest-first, so the row already open for this step
				// was created from the earliest start — the one the window join uses.
				continue
			}
			index[k] = len(rows)
			rows = append(rows, telemetryReportRowJSON{
				Agent:      agent,
				Step:       telemetryStepLabel(*r),
				Status:     "open",
				DurationMS: elapsedMSSinceRecord(r.TS, now),
				Started:    startedRFC3339(r.TS),
				Model:      r.Model,
				VerbMS:     r.VerbMS,
				InstanceID: r.InstanceID,
			})
			pairs = append(pairs, stepPair{start: r})
		case telemetry.EventStepEnd:
			i, seen := index[k]
			if !seen {
				// Telemetry switched on mid-formula: the close was recorded but the start never
				// was. Shown with an unknown start rather than dropped.
				i = len(rows)
				index[k] = i
				rows = append(rows, telemetryReportRowJSON{
					Agent:      agent,
					Step:       telemetryStepLabel(*r),
					InstanceID: r.InstanceID,
				})
				pairs = append(pairs, stepPair{})
			}
			rows[i].Status = r.Status
			if rows[i].Status == "" {
				rows[i].Status = telemetry.StatusClosed
			}
			rows[i].DurationMS = r.DurationMS
			if r.Model != "" {
				rows[i].Model = r.Model
			}
			rows[i].VerbMS = r.VerbMS
			pairs[i].end = r
		}
	}

	// One call over the agent: DeriveWindows is linear, so the per-instance split it once needed
	// would only copy every record again.
	spans := telemetry.SessionSpans(records)
	stepIDs := make([]string, len(rows))
	for i := range rows {
		attachStepContextJSON(&rows[i], pairs[i], readCtx)
		if pairs[i].end != nil {
			rows[i].RepeatReads = pairs[i].end.RepeatReads
		}
		stepID := ""
		if pairs[i].end != nil {
			stepID = pairs[i].end.StepID
		} else if pairs[i].start != nil {
			stepID = pairs[i].start.StepID
		}
		stepIDs[i] = stepID
		if n, ok := spans[telemetry.StepRunKey{InstanceID: rows[i].InstanceID, StepID: stepID}]; ok {
			sessions := int64(n)
			rows[i].Sessions = &sessions
		}
	}
	return rows, stepIDs
}

// attachStepContextJSON projects the same derived facts the table renders, as comparable numbers.
//
// The two surfaces share deriveStepContext and diverge only in spelling, which is the exact
// separation this file's pairing comment states: display strings there, numbers here. A dash never
// crosses over — it is a thing to print, not a thing to parse — so absence is `null` on this side
// and "-" on that one, from one nil pointer.
func attachStepContextJSON(row *telemetryReportRowJSON, pair stepPair, readCtx reportReadContext) {
	facts := deriveStepContext(pair, readCtx.stalenessSecs)

	if pair.end == nil && pair.start != nil {
		if entry, ok := interruptedBy(readCtx.recoveries, row.Agent, row.InstanceID, pair.start.TS); ok {
			applyInterruption(&facts, entry)
			// The same DERIVED status the table shows. It is not added to telemetry's Status enum
			// for the reason the neighbouring comment gives about "open": the record schema knows
			// only closed, skipped and gate-waiting, and a read-time verdict must never be
			// mistakable for a recorded fact.
			row.Status = statusInterrupted
		}
	}

	row.CtxTokensStart = facts.ctxTokensStart
	row.CtxTokensEnd = facts.ctxTokensEnd
	row.CtxTokensTotal = facts.ctxTokensTotal
	row.CtxUsedPct = facts.ctxUsedPct
	row.CumTokensDelta = facts.cumTokensDelta
	row.CtxBoundTokens = facts.ctxBoundTokens
	row.OverOccupancy = facts.overOccupancy
	row.OverConsumption = facts.overConsumption
	row.ConsumptionState = facts.consumptionState
	row.CompactedMidStep = facts.compacted
	row.CtxObservedStale = facts.stale
	row.BoundExceedsWindow = facts.boundDrift
	row.InterruptedTrigger = facts.interruptedTrigger
	row.InterruptedObservedPct = facts.interruptedPct
	row.OutTokens = facts.outTokens
	row.ThinkTokensEst = facts.thinkTokensEst
	row.ThinkingShare = facts.thinkingShare
	row.PeakCtxTokens = facts.peakCtxTokens
	row.SubagentTokens = facts.subagentTokens
}

// elapsedMSSinceRecord degrades to zero rather than to a sentinel, because this field is a
// number. An unparseable or future timestamp is already visible through `started`, which is empty
// in exactly those cases.
func elapsedMSSinceRecord(ts string, now time.Time) int {
	began, err := time.Parse(telemetry.TimestampLayout, ts)
	if err != nil {
		return 0
	}
	elapsed := now.Sub(began)
	if elapsed < 0 {
		return 0
	}
	return int(elapsed.Milliseconds())
}

func startedRFC3339(ts string) string {
	began, err := time.Parse(telemetry.TimestampLayout, ts)
	if err != nil {
		return ""
	}
	return began.Format(time.RFC3339)
}

func emitTelemetryStateJSON(factoryRoot string) error {
	return emitTelemetryJSONDocument(telemetryStateDTO(factoryRoot))
}

// emitTelemetryReportJSON honours the report's filters and --requests. It deliberately does NOT
// honour --export: draining the backlog prints a line of its own to stdout, which would put prose
// in front of the payload and produce output no parser accepts. This is a read surface; the
// export verb remains available on the human path.
//
// The self-bound starts here, at verb entry, and covers the read trigger, the fold and the
// payload's encoding: the trigger and the fold end by reportReadDeadline, and the rest of
// the bound is the encoding's. It reads the gate once, for the trigger alone.
func emitTelemetryReportJSON(cmd *cobra.Command, factoryRoot string) error {
	deadline := reportReadDeadline(time.Now())
	f, requests, err := telemetryReportFilterFromFlags(cmd)
	if err != nil {
		return emitTelemetryJSONError(err)
	}
	settleReportRead(factoryRoot, f, telemetryFactoryEnabled(factoryRoot), deadline)

	dto, err := telemetryReportDTOWithin(factoryRoot, f, telemetryReadClock().UTC(), deadline, costFoldOpts{requests: requests})
	if err != nil {
		return emitTelemetryJSONError(err)
	}
	return emitTelemetryReportDocument(dto)
}

// emitTelemetryReportDocument is emitTelemetryJSONDocument for the report, with its rows encoded
// in parallel chunks: at the retained size the rows are hundreds of MB of output and one encoder
// over them took a quarter of the report's budget. The bytes are those
// json.Marshal gives the whole document: the rows array is the chunks joined by commas, spliced
// where the document's empty rows array is.
func emitTelemetryReportDocument(dto telemetryReportJSON) error {
	rows := dto.Rows
	dto.Rows = make([]telemetryReportRowJSON, 0)
	head, err := json.Marshal(dto)
	if err != nil {
		return emitTelemetryJSONError(err)
	}
	const empty = `"rows":[]`
	at := bytes.Index(head, []byte(empty))
	if at < 0 {
		return emitTelemetryJSONError(fmt.Errorf("report rows key not found in the encoded payload"))
	}
	const chunk = 2048
	parts := make([][]byte, (len(rows)+chunk-1)/chunk)
	errs := make([]error, len(parts))
	costParallel(len(parts), func(i int) {
		end := min((i+1)*chunk, len(rows))
		b, err := json.Marshal(rows[i*chunk : end])
		parts[i], errs[i] = b, err
	})
	for _, e := range errs {
		if e != nil {
			return emitTelemetryJSONError(e)
		}
	}
	w := bufio.NewWriterSize(os.Stdout, 1<<20)
	w.Write(head[:at+len(empty)-1])
	for i, p := range parts {
		if i > 0 {
			w.WriteByte(',')
		}
		w.Write(p[1 : len(p)-1])
	}
	w.Write(head[at+len(empty)-1:])
	w.WriteByte('\n')
	// As fmt.Println's error is in emitTelemetryJSONDocument: a stdout that cannot be written has
	// no reader to report to, and the verb exits 0 in every state.
	_ = w.Flush()
	return nil
}

// emitTelemetryJSONError reports an infrastructure failure as data and returns nil, so a consumer
// never sees a non-zero exit with an empty stdout.
func emitTelemetryJSONError(e error) error {
	data, err := json.Marshal(telemetryJSONError{
		V:     telemetry.SchemaVersion,
		State: telemetryStateError,
		Error: e.Error(),
	})
	if err != nil {
		fmt.Println(`{"v":1,"state":"error","error":"json marshal failed"}`)
		return nil
	}
	fmt.Println(string(data))
	return nil
}

// emitTelemetryJSONDocument emits one compact document and a newline.
//
// It writes to os.Stdout rather than through the cobra output seam, matching every other line of
// this command. The seam would be wrong here for a concrete reason: it resolves to the ROOT
// command's writer when this command has none, and tests elsewhere in this package redirect that
// writer and never restore it — so a payload written through the seam would vanish into a stale
// buffer during a full-package run while still passing when the test is run alone.
func emitTelemetryJSONDocument(v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return emitTelemetryJSONError(err)
	}
	fmt.Println(string(data))
	return nil
}
