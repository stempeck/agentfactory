package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

var telemetryCmd = &cobra.Command{
	Use:   "telemetry [on|off|status|report|band|usage|compare|rebuild|startup]",
	Short: "Toggle telemetry, show its status, or report per-step timing, cost and token usage",
	Long: `Toggle telemetry recording and export on or off, show current status,
render the local per-step table of timing and cost, query the backend for its
own token usage and session metrics, or judge whether a change to the factory
actually made a run cheaper.

  af telemetry on|off               switch factory-wide recording
  af telemetry status               gate state, config, export, cost and retention
  af telemetry report               per-step timing, tokens and list-price dollars,
                                    with totals by agent, model and run
  af telemetry report --agent NAME  limit the report to one agent
  af telemetry report --instance ID limit the report to one formula instance
  af telemetry report --model M     only the cost of one reported model
  af telemetry report --step S      only one step (<formula>/<step label>) or run line
  af telemetry report --since T     only what closed at or after T (RFC 3339)
  af telemetry report --until T     only what closed before T (RFC 3339)
  af telemetry report --json --instance ID --requests
                                    one row per request, while its transcripts exist
  af telemetry report --json        the rows plus four breakdowns:
                                      by agent  cost and active time per agent
                                      by model  cost and active time per reported model
                                      by run    cost and active time per formula run
                                      by step   cost and duration per formula step
  af telemetry report --export      drain the local backlog to the backend first
  af telemetry band                 judge each closed step against what the
                                    factory has learned for it
  af telemetry usage                token usage and session metrics from the backend
  af telemetry usage --agent NAME   limit the query to one agent
  af telemetry usage --instance ID  limit the query to one formula instance
  af telemetry compare              did a change help? the verdict over two
                                    five-run arms
  af telemetry rebuild              rebuild the learned-data cache from the records
  af telemetry startup              the manager's and supervisor's startup turn at
                                    their first Stop

The report's timing and cost come from local records: each step's tokens are
settled from this host's transcripts and priced at list price from the rates
compiled into af. usage comes from the backend, so usage is the one verb that
needs a reachable endpoint. It always exits 0 — read .state.

band computes "within baselines" rather than asserting it: every verdict is
derived at read time from the learned median and a stated tolerance, and none is
ever written onto a record — the band moves as the digest learns, so a stored
verdict would outlive the comparison it was made under. A step with no trusted
history reads no_baseline, which is neither a pass nor a failure.

compare is the only verb that claims a change worked; every other reading here is
a diagnostic. The bar is median(after) < min(before) over five runs per arm, and a
failed precondition voids rather than fails — fail is a claim about the
intervention, void is a claim about the comparison, and arms that were not held
fixed say nothing in either direction. It takes --formula, --surface, --before and
--after, and prints the null false-pass odds beside the verdict so nobody has to
look them up. See "How improvement is proven" in USING_TOKENOMICS.md.

rebuild reads every agent's records, so it ignores --agent: a per-agent cache
would be missing every other agent's runs of the same formula step.

startup first measures a pending startup turn that has reached its first Stop
(so it writes the measurement, and with telemetry on a startup_end record), then
reports the latest measurement of the manager and the supervisor, or of the one
--agent names, as "measured" or "no measurement". It sends no mail and always
exits 0.`,
	Args: cobra.MaximumNArgs(1),
	RunE: runTelemetry,
}

func init() {
	telemetryCmd.Flags().String("instance", "", "Limit the report to one formula instance")
	telemetryCmd.Flags().String("agent", "", "Limit the report to one agent")
	telemetryCmd.Flags().Bool("export", false, "Drain the local backlog to the configured backend before rendering")
	telemetryCmd.Flags().Bool("json", false, "Emit machine-readable JSON instead of the human table")
	telemetryCmd.Flags().String("formula", "", "compare: the formula whose runs are being compared")
	telemetryCmd.Flags().String("surface", "", "compare: a (the formula changed) or b (the posture changed)")
	telemetryCmd.Flags().String("before", "", "compare: comma-separated instance ids of the before arm")
	telemetryCmd.Flags().String("after", "", "compare: comma-separated instance ids of the after arm")
	telemetryCmd.Flags().String("verify-input-digest", "", "compare: assert every run was slung with this input digest")
	telemetryCmd.Flags().String("fidelity", "", "compare: attested artifact fidelity, <instance_id>=<verified>/<inaccurate>, comma-separated")
	telemetryCmd.Flags().String("model", "", "report: only the cost of this reported model (a row with no cell of it is left out)")
	telemetryCmd.Flags().String("step", "", "report: only this step, <formula>/<step label> as stamped at close, or a run-line name")
	telemetryCmd.Flags().String("since", "", "report: only what closed at or after this RFC 3339 instant")
	telemetryCmd.Flags().String("until", "", "report: only what closed before this RFC 3339 instant")
	telemetryCmd.Flags().Bool("requests", false, "report: one row per request of the one --instance, computed from its transcripts while they exist")
	rootCmd.AddCommand(telemetryCmd)
}

// telemetryGateFile is the factory-level state file. Absent ⇒ off; it is deliberately
// NEVER seeded by af install --init, matching quality and the improvement hook rather
// than fidelity's seeded-on exception. Creating nothing IS the off default.
func telemetryGateFile(factoryRoot string) string {
	return filepath.Join(factoryRoot, ".agentfactory", ".telemetry-gate")
}

// telemetryFactoryEnabled reports whether the factory-level gate file reads "on".
// Anything else — absent, unreadable, "off", or a near-miss like "onn" — is off.
func telemetryFactoryEnabled(factoryRoot string) bool {
	data, err := os.ReadFile(telemetryGateFile(factoryRoot))
	return err == nil && strings.TrimSpace(string(data)) == "on"
}

// runTelemetry resolves the factory root through the one invoker seam, never through a
// root walk of its own. Inside a worktree those two answers differ — the seam follows
// the .factory-root redirect to the outer factory, while a nearest-marker walk stops at
// the worktree — and telemetry read through the wrong one silently yields no data for
// exactly the dispatched agents this feature exists to observe.
func runTelemetry(cmd *cobra.Command, args []string) error {
	// Read --json before anything can fail, so the machine-readable surface can honor its
	// "always exit 0, branch on state" contract even when the factory root cannot be resolved.
	// The human path keeps its non-zero exits.
	jsonOut, _ := cmd.Flags().GetBool("json")
	// usage belongs to that surface whether or not the flag is set: it has no human rendering, so
	// there is no reader for whom a non-zero exit is the better answer. Without this the contract
	// holds everywhere except the two failures that happen BEFORE dispatch, which is precisely
	// where a consumer is least able to tell an empty result from a broken one.
	usageOut := len(args) > 0 && args[0] == "usage"
	startupOut := len(args) > 0 && args[0] == "startup"

	cwd, err := os.Getwd()
	if err != nil {
		if usageOut {
			// usage keeps its own DTO shape here rather than borrowing the generic error envelope,
			// which carries a state outside usage's closed enum and a different key set.
			return emitTelemetryUsageUnresolved(err)
		}
		if jsonOut {
			return emitTelemetryJSONError(err)
		}
		if startupOut {
			fmt.Printf("telemetry startup: state: error (%v)\n", err)
			return nil
		}
		return err
	}
	factoryRoot, err := resolveInvokerRoot(cwd)
	if err != nil {
		// Reported rather than downgraded to the cwd-resolved root, unlike dispatch status:
		// reading telemetry from the wrong root yields an empty, healthy-looking answer for a
		// factory that has data, which is the exact failure this surface exists to prevent.
		if usageOut {
			// usage keeps its own DTO shape here rather than borrowing the generic error envelope,
			// which carries a state outside usage's closed enum and a different key set.
			return emitTelemetryUsageUnresolved(err)
		}
		if jsonOut {
			return emitTelemetryJSONError(err)
		}
		if startupOut {
			fmt.Printf("telemetry startup: state: error (%v)\n", err)
			return nil
		}
		return err
	}

	gateFile := telemetryGateFile(factoryRoot)

	// status, report, band, compare and startup have both a human and a machine-readable form, and this is
	// where --json picks between them; usage has only the machine-readable one and routes through
	// the switch below, which is why it is absent here. on and off stay human-only, and the console
	// can never invoke them.
	if jsonOut {
		if len(args) == 0 || args[0] == "status" {
			return emitTelemetryStateJSON(factoryRoot)
		}
		if len(args) > 0 && args[0] == "report" {
			return emitTelemetryReportJSON(cmd, factoryRoot)
		}
		if len(args) > 0 && args[0] == "band" {
			return emitTelemetryBandJSON(cmd, factoryRoot)
		}
		if len(args) > 0 && args[0] == "compare" {
			return emitTelemetryCompareJSON(cmd, factoryRoot)
		}
		if args[0] == "startup" {
			return emitTelemetryStartupJSON(cmd, factoryRoot)
		}
	}

	if len(args) == 0 || args[0] == "status" {
		return printTelemetryStatus(factoryRoot)
	}

	switch args[0] {
	case "on":
		if err := os.WriteFile(gateFile, []byte("on\n"), 0644); err != nil {
			return fmt.Errorf("enabling telemetry: %w", err)
		}
		if _, statErr := os.Stat(config.TelemetryConfigPath(factoryRoot)); os.IsNotExist(statErr) {
			fmt.Println("telemetry: on (no telemetry.json found — step timing will be recorded locally; run quickstart.sh with telemetry or create .agentfactory/telemetry.json to export)")
		} else {
			fmt.Println("telemetry: on")
		}
	case "off":
		if err := os.WriteFile(gateFile, []byte("off\n"), 0644); err != nil {
			return fmt.Errorf("disabling telemetry: %w", err)
		}
		fmt.Println("telemetry: off")
	case "report":
		return runTelemetryReport(cmd, factoryRoot)
	case "band":
		return runTelemetryBand(cmd, factoryRoot)
	case "compare":
		return runTelemetryCompare(cmd, factoryRoot)
	case "usage":
		return runTelemetryUsage(cmd, factoryRoot)
	case "rebuild":
		return runTelemetryRebuild(factoryRoot)
	case "startup":
		return runTelemetryStartup(cmd, factoryRoot)
	default:
		return fmt.Errorf("usage: af telemetry [on|off|status|report|band|usage|compare|rebuild|startup]")
	}

	return nil
}

// telemetryRequestsTableNote is what the table prints for --requests, whose rows only the JSON carries.
const telemetryRequestsTableNote = "note: --requests rows are in the --json payload only; the table lists none"

// runTelemetryReport renders the local per-step table, optionally draining the backlog first.
//
// The table is deliberately not gated: records already on disk stay readable after an operator
// switches telemetry off, and refusing to show them would make "disable mid-formula" a loss of
// data rather than a loss of further visibility. It reads the gate once, for the read trigger
// alone: gate on, the final scopes inside the filter are committed before the table is
// built; gate off, nothing is written.
func runTelemetryReport(cmd *cobra.Command, factoryRoot string) error {
	f, requests, err := telemetryReportFilterFromFlags(cmd)
	if err != nil {
		return err
	}
	if requests {
		// The table renders no request rows (RL-106 is a JSON key); saying so keeps an accepted
		// flag from reading as one that found no request.
		fmt.Fprintln(cmd.ErrOrStderr(), telemetryRequestsTableNote)
	}
	exportNow, _ := cmd.Flags().GetBool("export")

	if exportNow {
		if err := exportTelemetryBacklog(factoryRoot, f.Agent); err != nil {
			// Reported, never fatal: the operator asked for a table, and an unreachable
			// backend is not a reason to withhold the data that is already local.
			fmt.Fprintf(os.Stderr, "warning: telemetry export failed: %v\n", err)
		}
	}

	// Taken after the export: the drain is unbounded, and a bound it had already spent would cut
	// the read of the rows it just exported.
	deadline := time.Now().Add(reportSelfBound)
	settleReportRead(factoryRoot, f, telemetryFactoryEnabled(factoryRoot), deadline)

	table, err := formatTelemetryReport(factoryRoot, f, time.Now().UTC(), deadline)
	if err != nil {
		return err
	}
	fmt.Print(table)
	return nil
}

// exportTelemetryBacklog drains every selected agent's backlog. Unlike the export inside af
// done this one is unbounded in batches, because the operator asked for it explicitly and it is
// not on a hook path.
func exportTelemetryBacklog(factoryRoot, agentFilter string) error {
	cfg, err := config.LoadTelemetryConfig(factoryRoot)
	if err != nil {
		return err
	}
	if cfg.Endpoint == "" {
		return fmt.Errorf("no endpoint configured in .agentfactory/telemetry.json")
	}
	agents, err := telemetryReportAgents(factoryRoot, agentFilter)
	if err != nil {
		return err
	}
	// Resolved once, before the fan-out: every agent shares the same credential, and reading the
	// secret file per agent would multiply the failure surface without changing the result. The
	// error is returned rather than warned in place so the caller owns the reporting decision;
	// ADR-007 keeps the verb itself exiting 0, so runTelemetryReport prints it and still renders
	// the table.
	resolved, err := derefTelemetryHeaders(factoryRoot, *cfg)
	if err != nil {
		return err
	}
	total := 0
	for _, agent := range agents {
		sent, drainErr := drainTelemetryFully(factoryRoot, agent, resolved)
		total += sent
		if drainErr != nil {
			return drainErr
		}
	}
	fmt.Printf("exported %d records\n", total)
	return nil
}

// telemetryReportAgents decides whose records to read. Reading refuses an empty agent name — a
// per-agent log has no meaning without one — so a report with no --agent enumerates the roster
// the way af prime fans out from the factory root, sorted so that two runs over the same data
// describe it in the same order.
func telemetryReportAgents(factoryRoot, agentFilter string) ([]string, error) {
	if agentFilter != "" {
		// The name becomes a path segment under the records directory, exactly as it does on
		// the write side — which validates for this reason. An unchecked name here reads a
		// traversed path instead of erroring.
		if err := config.ValidateAgentName(agentFilter); err != nil {
			return nil, fmt.Errorf("--agent: %w", err)
		}
		return []string{agentFilter}, nil
	}
	cfg, err := config.LoadAgentConfig(config.AgentsConfigPath(factoryRoot))
	if err != nil {
		return nil, fmt.Errorf("loading agents config: %w", err)
	}
	names := make([]string, 0, len(cfg.Agents))
	for name := range cfg.Agents {
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// #622 C6/C10 read-time vocabulary, declared once and rendered by BOTH row builders so the table
// and the --json payload can never describe the same step differently.
//
// The literal values are what an operator and the improvement loop read, so they are asserted
// separately from these identifier names — the rule the record and funnel layers already state for
// their own on-disk contracts (event.go:8-10, recovery.go:50-52).
//
// These are DERIVED states with no on-disk constant, the same species as this report's existing
// "open" (telemetry_json.go:105-107), and they are deliberately NOT added to telemetry's Status
// enum: no verdict is ever stored on a record (event.go:67-69), because a figure cannot lie and a
// verdict computed under one version of the rules can.
const (
	// statusInterrupted marks an open step whose session was recycled before it closed. Without
	// it those steps stay "open" forever and then vanish from the feedback data entirely, so the
	// improvement loop only ever sees the steps that survived.
	statusInterrupted = "INTERRUPTED"
	// occupancyUnknown is what an unrecorded occupancy reads as. Never 0%: four of the nine
	// trigger classes record no occupancy at all, and a zero would rank a crashed agent as the
	// emptiest window in the run.
	occupancyUnknown = "UNKNOWN"

	verdictOverOccupancy   = "over_occupancy"
	verdictOverConsumption = "over_consumption"
	verdictUnderBound      = "under-bound"
	// verdictUnmeasurable and verdictUnattributable are NOT synonyms and must never be swapped.
	// Unattributable means the step crossed a session boundary, so consumption happened and cannot
	// be assigned to it. Unmeasurable means there is no number at all — no start record, no
	// counter, or no recorded bound to judge against.
	verdictUnmeasurable   = "unmeasurable"
	verdictUnattributable = "unattributable"

	markerCompacted       = "compacted mid-step"
	markerStaleOccupancy  = "stale occupancy"
	markerBoundDrift      = "bound exceeds window"
	markerRecycledMidStep = "recycled mid-step — consumption unattributable"
)

// consumption_state values on the machine-readable surface. Spelled as the verdict words rather
// than as new synonyms, so a consumer branching on the JSON and an operator reading the table are
// looking at the same vocabulary.
const (
	consumptionMeasured       = "measured"
	consumptionUnattributable = verdictUnattributable
	consumptionUnmeasurable   = verdictUnmeasurable
)

// telemetryReportRow is one rendered line: one step of one formula instance.
//
// instance is the only field that is never printed. It is the C10 join's key on this side — the
// JSON row has carried an instance id since #580 (telemetry_json.go:116) and the table never
// needed one until a row had to be matched against the funnel log.
type telemetryReportRow struct {
	agent, step, status, duration, started, model, verbMS string

	ctxStart, ctxEnd, ctxPct, delta, bound string
	occupancy, consumption, notes          string

	// #780 Phase 3's cost columns, from the one fold the JSON's cost comes from (C-14).
	cost, in, out, cacheRead, cacheWrite, usd string

	instance, stepID string
}

// formatTelemetryReport builds the whole table as a string so the renderer can be exercised
// without a terminal, following the dispatch-status formatter it is modelled on. It takes the
// report's filter and reads the same fold the JSON reads (B2-5, C-14), so a total in the table and
// its twin in the JSON are one number.
//
// now is passed in rather than read, because an open step's duration is elapsed-so-far and a
// formatter that read the clock itself could not be tested for determinism.
func formatTelemetryReport(factoryRoot string, f telemetryReportFilter, now, deadline time.Time) (string, error) {
	rp, err := foldTelemetryReport(factoryRoot, f, now, deadline, costFoldOpts{})
	if err != nil {
		return "", err
	}

	// Read once, ahead of the fan-out: both members are factory-wide, and re-reading the funnel
	// log per agent would let a rotation land between two agents' rows.
	readCtx := newReportReadContext(factoryRoot)

	var rows []telemetryReportRow
	for _, a := range rp.folds {
		for _, row := range telemetryReportRows(a.agent, rp.agentRecords(a), now, readCtx) {
			r, c, ok := rp.rowOf(a, row.instance, row.stepID)
			if !ok {
				continue // a filter left it out
			}
			rp.decorateTableRow(&row, r, c)
			rows = append(rows, row)
		}
	}
	stats := rp.readStats()

	var buf bytes.Buffer

	// Reported before the empty check, not after it. A log whose every line is corrupt renders
	// no rows, and "no records yet" is exactly the wrong thing to tell an operator whose records
	// exist but cannot be read.
	lossNote := ""
	if stats.Malformed > 0 || stats.Dropped > 0 {
		lossNote = fmt.Sprintf("%d unreadable lines skipped; %d records dropped (%d never reached a backend).\n",
			stats.Malformed, stats.Dropped, stats.DroppedUnexported)
	}
	lossNote += rp.unfinishedNote()

	if len(rows) == 0 && len(rp.lines) == 0 && len(rp.unattr) == 0 {
		fmt.Fprintln(&buf, "No step records yet. Enable telemetry with 'af telemetry on' and run a formula.")
		fmt.Fprint(&buf, lossNote)
		return buf.String(), nil
	}
	if len(rows) == 0 {
		// Run lines have no row of their own, so a read that matched only lines (a run-line --step,
		// or a window holding only line closes) is shown by its totals, which equal the JSON's.
		fmt.Fprintln(&buf, "No step row matches; the run lines that matched are summed below.")
		fmt.Fprintln(&buf)
		rp.writeTableTotals(&buf)
		fmt.Fprint(&buf, lossNote)
		return buf.String(), nil
	}

	fmt.Fprintln(&buf)
	w := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	// Additive only. The seven original columns keep their names and their order — a test asserts
	// their presence (TestReportRendersOpenStep) and the console renders against them —
	// and #622's eight land to their right, in the order an operator reads the question: what the
	// window held at open and at close, what the step spent by its close, what it was judged against, the two
	// verdicts, and finally what qualifies them. #780's cost columns follow all fifteen.
	fmt.Fprintln(w, "AGENT\tSTEP\tSTATUS\tDURATION\tSTARTED\tMODEL\tVERB_MS\tCTX_START\tCTX_END\tCTX_PCT\tDELTA\tBOUND\tOCCUPANCY\tCONSUMPTION\tNOTES\tCOST\tIN\tOUT\tCACHE_READ\tCACHE_WRITE\tUSD")
	for _, r := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			r.agent, r.step, r.status, r.duration, r.started, dashIfEmpty(r.model), r.verbMS,
			r.ctxStart, r.ctxEnd, r.ctxPct, r.delta, r.bound,
			r.occupancy, r.consumption, r.notes,
			r.cost, r.in, r.out, r.cacheRead, r.cacheWrite, r.usd)
	}
	w.Flush()

	fmt.Fprintln(&buf)
	rp.writeTableTotals(&buf)

	fmt.Fprintln(&buf)
	fmt.Fprintln(&buf, reportTableFooter())
	fmt.Fprint(&buf, lossNote)
	return buf.String(), nil
}

func reportTableFooter() string {
	return fmt.Sprintf("COST is each step's cost state; IN, OUT, CACHE_READ and CACHE_WRITE are its tokens "+
		"and USD their list-price dollars at the rates as of %s (no rate or partial where a request "+
		"could not be priced). The backend's own figures come from af telemetry usage.", cost.Rates.AsOf)
}

// telemetryReportRows pairs one agent's start and end records into rows.
//
// The pairing is done here rather than by reusing the window join because the join yields no
// window at all for a step that never ended — inventing an end would put a fabricated duration
// into a backend. That is exactly the step an operator most needs to see, so the report tracks
// it as an open row with elapsed-so-far.
func telemetryReportRows(agent string, records []telemetry.StepEvent, now time.Time, readCtx reportReadContext) []telemetryReportRow {
	type key struct{ instance, step string }
	index := map[key]int{}
	rows := make([]telemetryReportRow, 0, len(records))
	// pairs is parallel to rows and holds the RECORDS behind each one. Keeping the matched
	// step_start — not merely its row index, as this loop did before #622 — is what makes the
	// HIGH-3 session gate evaluable at read time; see stepPair (telemetry_context_read.go).
	pairs := make([]stepPair, 0, len(records))

	for _, r := range records {
		k := key{r.InstanceID, r.StepID}
		switch r.Event {
		case telemetry.EventStepStart:
			if _, seen := index[k]; seen {
				// A re-prime. Records arrive oldest-first, so the row already open for this
				// step was created from the earliest start — the one the window join uses.
				continue
			}
			index[k] = len(rows)
			rows = append(rows, telemetryReportRow{
				agent:    agent,
				step:     telemetryStepLabel(r),
				status:   "open",
				duration: elapsedSinceRecord(r.TS, now),
				started:  startedLabel(r.TS),
				model:    r.Model,
				verbMS:   strconv.Itoa(r.VerbMS),
				instance: r.InstanceID,
				stepID:   r.StepID,
			})
			pairs = append(pairs, stepPair{start: &r})
		case telemetry.EventStepEnd:
			i, seen := index[k]
			if !seen {
				// Telemetry switched on mid-formula: the close was recorded but the start
				// never was. Shown with an unknown start rather than dropped.
				i = len(rows)
				index[k] = i
				rows = append(rows, telemetryReportRow{
					agent: agent, step: telemetryStepLabel(r), started: "-",
					instance: r.InstanceID, stepID: r.StepID,
				})
				pairs = append(pairs, stepPair{})
			}
			rows[i].status = r.Status
			if rows[i].status == "" {
				rows[i].status = telemetry.StatusClosed
			}
			rows[i].duration = formatDurationMS(r.DurationMS)
			if r.Model != "" {
				rows[i].model = r.Model
			}
			rows[i].verbMS = strconv.Itoa(r.VerbMS)
			pairs[i].end = &r
		}
	}

	// A second pass, because openness is only known once the records run out: a row created as
	// open may be closed by a later record, and the C10 join acts on exactly the rows that were
	// not.
	for i := range rows {
		renderStepContext(&rows[i], pairs[i], readCtx)
	}
	return rows
}

// renderStepContext turns one step's derived facts into the row's display cells.
//
// The verdict cells never render an empty string or a bare dash for a step that HAS records: a
// blank where a verdict belongs reads as "fine", and the whole point of #622 is that four
// different kinds of "no number" must stay nameable.
func renderStepContext(row *telemetryReportRow, pair stepPair, readCtx reportReadContext) {
	facts := deriveStepContext(pair, readCtx.stalenessSecs)

	// The C10 join, on open rows only. A closed step's window was measured at both ends, and
	// relabelling it from the funnel would report completed work as lost — a resumed step emits no
	// second step_start (prime.go:204), so it closes normally and never reaches here.
	if pair.end == nil && pair.start != nil {
		if entry, ok := interruptedBy(readCtx.recoveries, row.agent, row.instance, pair.start.TS); ok {
			applyInterruption(&facts, entry)
			row.status = statusInterrupted
			// The duration stays elapsed-so-far, unchanged. That is this column's documented
			// meaning for an open row (telemetry_json.go:109), and an interrupted row IS an open
			// row — the join explains WHY it is open, it does not close it. Nothing invents a
			// step_end or a recorded DurationMS, which is what window.go:45-48 forbids.
		}
	}

	row.ctxStart = dashIfNilInt64(facts.ctxTokensStart)
	row.ctxEnd = dashIfNilInt64(facts.ctxTokensEnd)
	row.ctxPct = dashIfNilPct(facts.ctxUsedPct)
	row.delta = dashIfNilInt64(facts.cumTokensDelta)
	row.bound = dashIfNilInt64(facts.ctxBoundTokens)
	row.occupancy = occupancyVerdict(facts)
	row.consumption = consumptionVerdict(facts)
	row.notes = dashIfEmpty(strings.Join(stepContextNotes(facts), "; "))
}

func occupancyVerdict(f stepContextFacts) string {
	if f.overOccupancy == nil {
		return verdictUnmeasurable
	}
	if *f.overOccupancy {
		return verdictOverOccupancy
	}
	return verdictUnderBound
}

func consumptionVerdict(f stepContextFacts) string {
	if f.overConsumption != nil {
		if *f.overConsumption {
			return verdictOverConsumption
		}
		return verdictUnderBound
	}
	// A measured delta with no recorded bound has nothing to be judged against, so it lands in the
	// same bucket as a missing delta: there is no verdict, and saying so is the answer.
	if f.consumptionState == consumptionUnattributable {
		return verdictUnattributable
	}
	return verdictUnmeasurable
}

// stepContextNotes collects everything that QUALIFIES the figures beside them, in the order an
// operator needs it: why the step ended, then what makes its numbers hard to read.
func stepContextNotes(f stepContextFacts) []string {
	var notes []string
	if f.interruptedTrigger != "" {
		notes = append(notes, f.interruptedTrigger+" at "+dashlessPct(f.interruptedPct))
	}
	if f.compacted != nil && *f.compacted {
		notes = append(notes, markerCompacted)
	}
	if f.stale != nil && *f.stale {
		notes = append(notes, markerStaleOccupancy)
	}
	if f.boundDrift != nil && *f.boundDrift {
		notes = append(notes, markerBoundDrift)
	}
	if f.consumptionState == consumptionUnattributable {
		notes = append(notes, markerRecycledMidStep)
	}
	return notes
}

// telemetryStepLabel names a step the way an operator thinks of it. The id is the fallback
// rather than the default: "which step is slow" is a question about the work, not about a bead.
func telemetryStepLabel(r telemetry.StepEvent) string {
	if r.StepTitle != "" {
		return r.StepTitle
	}
	return r.StepID
}

func formatDurationMS(ms int) string {
	return (time.Duration(ms) * time.Millisecond).String()
}

func elapsedSinceRecord(ts string, now time.Time) string {
	began, err := time.Parse(telemetry.TimestampLayout, ts)
	if err != nil {
		return "-"
	}
	elapsed := now.Sub(began)
	if elapsed < 0 {
		return "-"
	}
	return elapsed.Round(time.Second).String()
}

// startedLabel degrades the same way elapsedSinceRecord does — echoing an unparseable value
// into a column of timestamps invites it to be read as one.
func startedLabel(ts string) string {
	began, err := time.Parse(telemetry.TimestampLayout, ts)
	if err != nil {
		return "-"
	}
	return began.Format(time.RFC3339)
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// The nil renderers live beside dashIfEmpty so the whole absent-is-not-zero rule for this table
// sits in one place. The sentinel is ASCII "-", the same byte dashIfEmpty has always printed: this
// file's prose is full of em dashes but none has ever been RENDERED DATA, and a column of figures
// is the last place to introduce a second dash a reader has to tell apart.
func dashIfNilInt64(v *int64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatInt(*v, 10)
}

func dashIfNilPct(v *float64) string {
	if v == nil {
		return "-"
	}
	return formatPct(*v)
}

// dashlessPct spells an absent occupancy UNKNOWN rather than "-", because it appears inside a
// sentence about a recycle rather than in a column of figures. A dash there would read as "no
// recycle"; the recycle happened, and what is missing is only the reading.
func dashlessPct(v *float64) string {
	if v == nil {
		return occupancyUnknown
	}
	return formatPct(*v)
}

// formatPct prints the shortest exact spelling of the recorded figure. Fixed decimals would either
// round 87.25 away or dress a whole 76 as 76.00 — and this column's job is to echo what was
// measured, not to restate it.
func formatPct(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64) + "%"
}

// printTelemetryStatus reports the layered truth: the gate first, then the config
// beneath it. Quality and fidelity decorate their "on" branch with a stale-lock
// warning; telemetry has no lock file, so it reports the config layer instead.
//
// Header values are secret references, so neither a value nor a header name is ever
// printed — only how many are configured.
func printTelemetryStatus(factoryRoot string) error {
	if !telemetryFactoryEnabled(factoryRoot) {
		fmt.Println("telemetry: off")
		return nil
	}
	fmt.Println("telemetry: on")
	printStepContextKnobs(factoryRoot)
	printCostCoverageStatus(factoryRoot)

	if _, err := os.Stat(config.TelemetryConfigPath(factoryRoot)); os.IsNotExist(err) {
		fmt.Println("config: none (.agentfactory/telemetry.json absent — step records stay local)")
		return nil
	}

	cfg, err := config.LoadTelemetryConfig(factoryRoot)
	if err != nil {
		return fmt.Errorf("telemetry: config invalid (%w): telemetry disabled for this run", err)
	}

	if cfg.Endpoint == "" {
		fmt.Printf("config: .agentfactory/telemetry.json (no endpoint set — step records stay local, %d configured headers)\n", len(cfg.Headers))
		return nil
	}
	fmt.Printf("config: .agentfactory/telemetry.json (endpoint %s, %d configured headers)\n", cfg.Endpoint, len(cfg.Headers))

	// The reachability layer. Without it an operator looking at an empty dashboard cannot tell
	// "no data yet" from "no data can ever arrive" — and the three ways this feature can be dark
	// are each invisible where they happen: the export warning goes to an autonomous agent's tmux
	// pane, the session-side failure happens inside a subprocess this binary never sees, and a
	// provisioning warning scrolls past once in the middle of a long bootstrap.
	//
	// Credentials are resolved first, because probing with an unresolved reference would report an
	// authentication failure for what is really a configuration problem. A resolution failure is
	// itself the answer, so it is printed rather than returned.
	// The underlying error names the offending header key, which is right for the export path's
	// warning but not here: this surface reports header COUNTS, never header identity, and a test
	// pins that. So the cause is stated in the operator's terms without echoing the name.
	resolved, err := derefTelemetryHeaders(factoryRoot, *cfg)
	if err != nil {
		fmt.Printf("endpoint: not probed — %s\n", telemetrySecretCause(err))
		return nil
	}
	for _, r := range telemetry.Probe(resolved) {
		fmt.Printf("endpoint: %s\n", r.Summary())
	}
	return nil
}

// printStepContextKnobs is #622 C7: the two numbers that decide what "too much context" means,
// printed beside the gate that decides whether any of it is recorded.
//
// Both roles are named because the ladder is the point. bound_tokens is the budget a step is
// measured against after the fact; handoff_pct is where a step cooperatively recycles itself; and
// recovery's context_threshold_pct is where the watchdog stops asking and acts. An operator
// reading one number without the other two cannot tell a measurement knob from an intervention
// knob.
//
// Placed on the gate-ON paths only, ahead of the three config returns, so every factory that is
// recording sees them. The asymmetry is worth naming: the boundary handoff itself is armed by
// statusline data and runs with the telemetry gate OFF, so a gate-off factory has live knobs this
// surface does not show. This surface's subject is the measurement posture, and #622 C7 scopes the
// knobs to it; the gate-off discoverability gap is the improvement verb's to close (HIGH-4).
//
// The StepContextLint call below is a DECLARED addition to C7's literal clause, which asks only
// for the numbers. Phase 1 wrote that sentence and explicitly deferred its callers
// ("the command surfaces that print it are Phase 2's business", config/startup.go:148-150), and a
// printed handoff_pct that was silently clamped is a number an operator would otherwise read as the
// one they chose. It is NOT HIGH-4's `af improvement on` warning, which C7 fences off to Phase 4.
//
// Never a new failure path: a startup config that cannot be read costs the two lines and nothing
// else. LoadStartupConfig already fills the shipped defaults for an absent file, so a factory with
// no startup.json prints the values it is actually running.
func printStepContextKnobs(factoryRoot string) {
	cfg, err := config.LoadStartupConfig(factoryRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not read step context config: %v\n", err)
		return
	}
	fmt.Printf("step context: bound_tokens %d (per-step budget), handoff_pct %d (cooperative boundary), recovery context_threshold_pct %d (forceful recovery)\n",
		cfg.StepContext.BoundTokens, cfg.StepContext.HandoffPct, cfg.Recovery.ContextThresholdPct)
	// The clamp warning HIGH-1 promised. Phase 1 built the sentence and left the surfaces that
	// print it to this phase; without a caller an operator whose recovery ladder cannot seat the
	// shipped default never learns that their effective handoff_pct was derived rather than chosen.
	if warning, ok := config.StepContextLint(cfg); ok {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
	// #672 AC-4 sibling: the admission ceiling silently overridden by the exhaustion breaker is, like a
	// clamped handoff_pct, a number an operator reads as chosen when it is not. Quiet on shipped defaults.
	if warning, ok := config.AdmissionBandLint(cfg); ok {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}
}
