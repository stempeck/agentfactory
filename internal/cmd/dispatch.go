package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/lock"
	"github.com/stempeck/agentfactory/internal/mail"
	"github.com/stempeck/agentfactory/internal/session"
	"github.com/stempeck/agentfactory/internal/statusline"
)

var dispatchDryRun bool
var dispatchStartInterval int

var dispatchCmd = &cobra.Command{
	Use:   "dispatch",
	Short: "Run a single GitHub issue dispatch cycle",
	Long: `Dispatch queries GitHub for issues with the configured trigger label,
matches issue labels to agents, and dispatches work via af sling.

The dispatch cycle:
  1. Load .agentfactory/dispatch.json and .agentfactory/agents.json
  2. Check gh auth status
  3. Query each configured repo for open issues with the trigger label
  4. Match issue labels to agent mappings
  5. Skip issues already dispatched (within 24h TTL) or with busy agents
  6. Dispatch via af sling --agent <name> --reset <issue-url>
  7. Save dispatch state to .runtime/dispatch-state.json

Use --dry-run to preview what would be dispatched without acting.`,
	RunE: runDispatch,
}

func init() {
	dispatchCmd.Flags().BoolVar(&dispatchDryRun, "dry-run", false, "Preview what would be dispatched without acting")
	rootCmd.AddCommand(dispatchCmd)

	startCmd := &cobra.Command{
		Use:   "start",
		Short: "Start background dispatch polling",
		Long: `Start launches a tmux session that polls GitHub for issues at a
configurable interval. The session runs: af dispatch in a loop.

Use --interval to override the interval_seconds from dispatch.json.`,
		RunE: runDispatchStart,
	}
	startCmd.Flags().IntVar(&dispatchStartInterval, "interval", 0, "Override polling interval in seconds")
	dispatchCmd.AddCommand(startCmd)

	stopCmd := &cobra.Command{
		Use:   "stop",
		Short: "Stop background dispatch polling",
		Long: `Stop kills the af-dispatch tmux session, ending background polling.

AUTHORITY: Stopping the dispatcher is a factory-wide teardown — an operator action.
Inside an af-managed agent session this command refuses; run it from a host shell.
A stop acts only on the sessions of the factory it is run in.`,
		RunE: runDispatchStop,
	}
	dispatchCmd.AddCommand(stopCmd)

	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Show dispatcher status and dispatch history",
		Long:  "Status shows whether the dispatcher is running and lists dispatched issues with agent status and age.",
		RunE:  runDispatchStatus,
	}
	statusCmd.Flags().Bool("json", false, "Emit dispatch status as JSON instead of human-readable text")
	dispatchCmd.AddCommand(statusCmd)
}

// ghItem represents a GitHub issue or PR from gh CLI JSON output.
type ghItem struct {
	Number int       `json:"number"`
	Title  string    `json:"title"`
	URL    string    `json:"url"`
	Labels []ghLabel `json:"labels"`
}

// ghLabel represents a GitHub label.
type ghLabel struct {
	Name string `json:"name"`
}

// dispatchState tracks which issues have been dispatched to prevent double-dispatch.
type dispatchState struct {
	Dispatched map[string]dispatchEntry `json:"dispatched"`
}

// dispatchEntry records a single dispatch event.
//
// The first four fields are the original, non-workflow correlation record. The
// trailing five (issue #378 K3) are additive, omitempty workflow-correlation
// fields that let the autonomous multi-phase layer (Phase 3) know WHICH formula
// instance a phase ran as and WHEN it was dispatched. Old 4-field state files
// unmarshal these as zero values — no migration — and an empty PhaseInstanceID
// means "not captured / safe to re-sling." Phase 3 writes and branches on these:
// runDispatch routes workflow-labeled items to handleWorkflowItem, slingPhase writes
// all five fields, and evaluatePhase branches on Phase + PhaseInstanceID.
type dispatchEntry struct {
	Agent        string    `json:"agent"`
	DispatchedAt time.Time `json:"dispatched_at"`
	ItemURL      string    `json:"item_url"`
	Source       string    `json:"source"`

	// Workflow correlation (issue #378, additive).
	Workflow          string    `json:"workflow,omitempty"`
	Phase             string    `json:"phase,omitempty"`
	PhaseInstanceID   string    `json:"phase_instance_id,omitempty"`
	PhaseDispatchedAt time.Time `json:"phase_dispatched_at,omitempty"`
	Attempts          int       `json:"attempts,omitempty"`

	RefusalClass        string    `json:"refusal_class,omitempty"`
	RefusedAt           time.Time `json:"refused_at,omitzero"`
	ConsecutiveRefusals int       `json:"consecutive_refusals,omitempty"`

	// Stall is the last stall reason mailed for this item (issue #751 K13). It is persisted because every
	// tick is a new process, and it is what lets a stall that repeats every tick mail only once.
	Stall string `json:"stall,omitempty"`
}

// cronState tracks when each operator-defined schedule last fired (issue #610), keyed by the
// schedule's own name rather than a derived agent+every key: two schedules may target one agent
// with different vars and must not collide here any more than they do in the overlap gate.
//
// It is a SEPARATE file from dispatchState on purpose (C-3). pruneDispatchState drops entries
// older than 24 hours, which would silently reset every cadence longer than a day — a 14d schedule
// would forget it had ever run and re-fire on the next tick, forever.
type cronState struct {
	Crons map[string]cronRecord `json:"crons"` // key: CronSchedule.Name
}

// cronRecord is one schedule's durable timing state.
//
// LastFiredAt and LastAttemptAt are deliberately separate (cross-review HIGH-4). LastFiredAt
// records SUCCESSFUL fires only, so it is an honest anchor for the due predicate and never claims
// a cadence that did not happen; LastAttemptAt records every attempt including failures, and is
// what the retry backoff measures from. Collapsing the two would make a single transient sling
// error consume a whole interval — on a 14d cadence, a fortnight of silence for a hiccup.
//
// LastDetail and ConsecutiveFailures are omitempty, matching the additive-field idiom
// dispatchEntry establishes above: a healthy record carries neither, and an older state file
// unmarshals them as zero values with no migration.
type cronRecord struct {
	LastFiredAt         time.Time `json:"last_fired_at"`
	LastAttemptAt       time.Time `json:"last_attempt_at"`
	LastOutcome         string    `json:"last_outcome"`
	LastDetail          string    `json:"last_detail,omitempty"`
	LastCheckAt         time.Time `json:"last_check_at"`
	ConsecutiveFailures int       `json:"consecutive_failures,omitempty"`
}

// The three outcomes a schedule evaluation can durably record. A busy target and a failed fire are
// distinct on purpose: neither advances LastFiredAt, but only the failure arms the retry backoff.
const (
	cronOutcomeFired       = "fired"
	cronOutcomeSkippedBusy = "skipped_busy"
	cronOutcomeError       = "error"
)

func runDispatch(cmd *cobra.Command, args []string) error {
	wd, err := getWd()
	if err != nil {
		return err
	}
	root, err := resolveInvokerRoot(wd)
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "factory: %s\n", root)

	// Load configs
	dispatchCfg, err := config.LoadDispatchConfig(root)
	if err != nil {
		return fmt.Errorf("loading dispatch config: %w", err)
	}
	agentsCfg, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		return fmt.Errorf("loading agent config: %w", err)
	}
	// models.json feeds the per-mapping model cross-check (issue #480). Loading it
	// is a NON-selecting read: a validation error (e.g. a half-edited incomplete
	// endpoint) must not brick the daemon, so it warns and falls through with a nil
	// config — the cross-check is skipped, not hard-failed (PR #482).
	modelsCfg := loadModelsConfigForCrossCheck(root, cmd.ErrOrStderr())

	// Cross-validate via the shared single source of truth: every mapping agent and an
	// explicitly set notify_on_complete must exist in agents.json, and every mapping
	// model must be a defined models.json profile. config.ValidateDispatchConfig is the
	// same validator the CLI/web config-write paths use, so the rule cannot drift.
	if err := config.ValidateDispatchConfig(dispatchCfg, agentsCfg, modelsCfg); err != nil {
		return err
	}

	// The cycle lock is taken BEFORE the gh-auth check (issue #610). A scheduled sling makes no
	// GitHub call at all, so leaving the cron pass behind that gate would couple every cadence to
	// GitHub availability: one `gh auth` hiccup would silently stop the schedules too, which is
	// the never-fires failure this feature exists to eliminate.
	lk := lock.NewWithPath(filepath.Join(root, ".runtime", "dispatch-cycle.lock"))
	if err := lk.Acquire(fmt.Sprintf("pid-%d", os.Getpid())); err != nil {
		return fmt.Errorf("[%s] acquiring dispatch lock: %w", time.Now().UTC().Format("2006-01-02 15:04:05"), err)
	}
	defer lk.Release()

	stats := &dispatchCycleStats{start: time.Now().UTC()}
	defer func() {
		fmt.Fprintln(cmd.OutOrStdout(), stats.String())
	}()

	t := newCmdTmux()

	// Crons run first and persist their own state inside the lock, so a GitHub failure below can
	// never lose a fire that already happened. The clock is read ONCE here and passed down: a
	// single tick that straddled two readings could evaluate one schedule as due and its sibling
	// as not.
	cronSt := loadCronState(root)
	processCrons(cmd, root, t, dispatchCfg, agentsCfg, modelsCfg, &cronSt, stats, cronNow().UTC())

	// A crons-only factory (which Phase 1 made configurable) reaches no GitHub call at all, so the
	// auth gate is skipped rather than allowed to abort a cycle whose entire job is already done.
	// The repo loop below is a no-op in that case by construction — ranging an empty Repos slice
	// runs zero iterations and issues no query.
	if len(dispatchCfg.Repos) > 0 {
		if err := checkGHAuth(); err != nil {
			return fmt.Errorf("GitHub CLI not authenticated: %w", err)
		}
	}

	// Load dispatch state
	state := loadDispatchState(root)
	stats.onIntervals = dispatchTickIntervals(root, time.Now().UTC())

	issueMappings, prMappings := groupMappingsBySource(dispatchCfg.Mappings)

	for _, repo := range dispatchCfg.Repos {
		var items []ghItem
		var itemMappings [][]config.DispatchMapping
		var itemSources []string
		// A source is swept only after a query that succeeded below its limit, so a failed or
		// truncated answer never stands in for "this item left the open set".
		complete := map[string]bool{}

		if len(issueMappings) > 0 {
			issues, err := queryGitHubIssues(repo, dispatchCfg.TriggerLabel)
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to query issues for %s: %v\n", repo, err)
			} else {
				if len(issues) == 50 {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: query returned 50 results (limit reached) for %s — some items may be missed\n", repo)
				}
				complete["issue"] = len(issues) < 50
				for range issues {
					itemMappings = append(itemMappings, issueMappings)
					itemSources = append(itemSources, "issue")
				}
				items = append(items, issues...)
			}
		}

		if len(prMappings) > 0 {
			prs, err := queryGitHubPRs(repo, dispatchCfg.TriggerLabel)
			if err != nil {
				fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to query PRs for %s: %v\n", repo, err)
			} else {
				if len(prs) == 50 {
					fmt.Fprintf(cmd.ErrOrStderr(), "warning: query returned 50 results (limit reached) for %s — some items may be missed\n", repo)
				}
				complete["pr"] = len(prs) < 50
				for range prs {
					itemMappings = append(itemMappings, prMappings)
					itemSources = append(itemSources, "pr")
				}
				items = append(items, prs...)
			}
		}

		stats.queried += len(items)

		for i, item := range items {
			// Workflow pre-branch (issue #378 K8): a workflow-labeled item is fully
			// owned by handleWorkflowItem (its own skip/retry/record/label logic) and
			// MUST `continue` without ever touching the non-workflow retry-window or
			// record write below (HIGH-3). A non-workflow item (nil) falls through to
			// the non-workflow path below (C-10).
			if wf := matchWorkflow(item, dispatchCfg.Workflows); wf != nil {
				handleWorkflowItem(cmd, root, t, &state, stats, dispatchCfg, repo, item, itemSources[i], wf)
				continue
			}

			agent, model := matchItemToAgent(item, itemMappings[i])
			if agent == "" {
				reportUnmatchedItem(cmd, stats, repo, item)
				continue
			}
			dispatchNonWorkflowItem(cmd, root, t, &state, stats, dispatchCfg, repo, item, itemSources[i], agent, model)
		}

		seen := make(map[string]bool, len(items))
		for _, item := range items {
			seen[fmt.Sprintf("%s#%d", repo, item.Number)] = true
		}
		for _, source := range []string{"issue", "pr"} {
			if complete[source] {
				sweepClosedWorkflowItems(cmd, &state, repo, source, seen)
			}
		}
	}

	// Prune stale entries and save state
	pruneDispatchState(&state)
	if err := saveDispatchState(root, &state); err != nil {
		return fmt.Errorf("saving dispatch state: %w", err)
	}
	return nil
}

// reportUnmatchedItem names a trigger-labeled item that no mapping or workflow claims, which was
// otherwise skipped without a trace (issue #751 K13).
func reportUnmatchedItem(cmd *cobra.Command, stats *dispatchCycleStats, repo string, item ghItem) {
	names := make([]string, len(item.Labels))
	for i, l := range item.Labels {
		names[i] = l.Name
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "skip %s#%d: no mapping or workflow matches its labels (%s)\n", repo, item.Number, strings.Join(names, ", "))
	stats.skipped++
}

// dispatchNonWorkflowItem is the item loop's body for an item routed to agent by a plain mapping. It is
// extracted from runDispatch, whose gh shell-outs have no seam, so the refusal path can be driven from a test.
func dispatchNonWorkflowItem(cmd *cobra.Command, root string, t cmdTmux, state *dispatchState, stats *dispatchCycleStats, dispatchCfg *config.DispatchConfig, repo string, item ghItem, source, agent, model string) {
	itemKey := fmt.Sprintf("%s#%d", repo, item.Number)

	sessionID := session.SessionName(agent)
	agentRunning, _ := t.HasSession(sessionID)
	targetState := dispatchTargetState(root, agent, agentRunning)

	if entry, ok := state.Dispatched[itemKey]; ok {
		if agentRunning {
			if targetState == targetStateHalted {
				stallHaltedTarget(cmd, stats, itemKey, agent)
				return
			}
			fmt.Fprintf(cmd.OutOrStdout(), "skip %s: agent %s is busy%s\n", itemKey, agent, busySuffix(targetState))
			stats.skipped++
			return
		}
		if entry.RefusalClass != "" {
			if refusalBackoffPending(entry, dispatchCfg.IntervalSecs) {
				stats.skipped++
				return
			}
			fmt.Fprintf(cmd.OutOrStdout(), "retry %s: previous dispatch refused (%s), backoff elapsed\n", itemKey, entry.RefusalClass)
		} else {
			retryAfter := time.Duration(dispatchCfg.RetryAfterSecs) * time.Second
			if time.Since(entry.DispatchedAt) < retryAfter {
				stats.skipped++
				return
			}
			delete(state.Dispatched, itemKey)
			fmt.Fprintf(cmd.OutOrStdout(), "retry %s: agent %s idle, previous dispatch expired\n", itemKey, agent)
		}
	}

	if agentRunning {
		if targetState == targetStateHalted {
			stallHaltedTarget(cmd, stats, itemKey, agent)
			return
		}
		fmt.Fprintf(cmd.OutOrStdout(), "skip %s: agent %s is busy%s\n", itemKey, agent, busySuffix(targetState))
		stats.skipped++
		return
	}

	if dispatchDryRun {
		fmt.Fprintf(cmd.OutOrStdout(), "would dispatch %s to %s\n", itemKey, agent)
		stats.dispatched++
		return
	}

	// The captured sling stdout carries the refusal marker; on success it is discarded on the non-workflow
	// path (C-10: observable behavior unchanged).
	stdout, err := dispatchItem(root, agent, item.URL, dispatchCfg.NotifyOnComplete, model)
	if err != nil {
		if class := parseSlingRefusal(stdout); class != "" {
			prev := state.Dispatched[itemKey]
			if prev.RefusalClass == "" {
				prev = dispatchEntry{Agent: agent, ItemURL: item.URL, Source: source}
			}
			state.Dispatched[itemKey] = prev.refused(class, time.Now().UTC())
			fmt.Fprintf(cmd.ErrOrStderr(), "dispatch %s refused (%s): %v\n", itemKey, class, err)
			stats.errors++
			return
		}
		delete(state.Dispatched, itemKey)
		fmt.Fprintf(cmd.ErrOrStderr(), "dispatch %s failed: %v\n", itemKey, err)
		stats.errors++
		return
	}

	state.Dispatched[itemKey] = dispatchEntry{
		Agent:        agent,
		DispatchedAt: time.Now().UTC(),
		ItemURL:      item.URL,
		Source:       source,
	}
	if dispatchCfg.RemoveTriggerAfterDispatch {
		if err := removeTriggerLabel(repo, item.Number, dispatchCfg.TriggerLabel, source); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: failed to remove trigger label from %s: %v\n", itemKey, err)
		}
	}
	fmt.Fprintf(cmd.OutOrStdout(), "dispatched %s to %s\n", itemKey, agent)
	stats.dispatched++
}

// parseSlingRefusal returns the class on the last refusal marker line of sling's stdout, or "".
func parseSlingRefusal(stdout string) string {
	class := ""
	for _, line := range strings.Split(stdout, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), slingRefusedMarker+" ")
		if !ok {
			continue
		}
		for _, field := range strings.Fields(rest) {
			if v, ok := strings.CutPrefix(field, "class="); ok {
				class = v
			}
		}
	}
	return class
}

// refused records one more refusal of class at now. A refusal is not a dispatch, so every reader branches
// on RefusalClass first; DispatchedAt keeps the first refusal's time only so the row never shows the zero
// time (D26).
func (e dispatchEntry) refused(class string, now time.Time) dispatchEntry {
	if e.RefusalClass == "" {
		e.ConsecutiveRefusals = 0
	}
	if e.DispatchedAt.IsZero() {
		e.DispatchedAt = now
	}
	e.RefusalClass = class
	e.RefusedAt = now
	e.ConsecutiveRefusals++
	return e
}

// refusalBackoffPending holds a refused item back with the cron failure backoff rather than the retry
// window: nothing is running for a refusal, so the only question is how soon a re-sling could succeed.
func refusalBackoffPending(e dispatchEntry, intervalSecs int) bool {
	return time.Since(e.RefusedAt) < cronRetryBackoff(intervalSecs, e.ConsecutiveRefusals, 0)
}

// checkGHAuth verifies the GitHub CLI is authenticated.
//
// Package-var seam (ADR-009, issue #610): promoted from a plain func so a test can prove the cron
// pass persists its state BEFORE this gate can abort the cycle. That ordering is the whole reason
// the lock moved above it, and runDispatch is otherwise undrivable — it shells out to
// `gh auth status` and `gh issue list` with no seam. Promotion is behavior-preserving for
// production: same command, same error, one caller.
var checkGHAuth = func() error {
	return exec.Command("gh", "auth", "status").Run()
}

// queryGitHubIssues queries GitHub for open issues with the given label.
func queryGitHubIssues(repo, triggerLabel string) ([]ghItem, error) {
	out, err := exec.Command("gh", "issue", "list",
		"--repo", repo,
		"--label", triggerLabel,
		"--state", "open",
		"--json", "number,title,url,labels",
		"--limit", "50",
	).Output()
	if err != nil {
		return nil, fmt.Errorf("gh issue list: %w", err)
	}
	var items []ghItem
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, fmt.Errorf("parsing gh output: %w", err)
	}
	return items, nil
}

// queryGitHubPRs queries GitHub for open PRs with the given label.
func queryGitHubPRs(repo, triggerLabel string) ([]ghItem, error) {
	out, err := exec.Command("gh", "pr", "list",
		"--repo", repo,
		"--label", triggerLabel,
		"--state", "open",
		"--json", "number,title,url,labels",
		"--limit", "50",
	).Output()
	if err != nil {
		return nil, fmt.Errorf("gh pr list: %w", err)
	}
	var items []ghItem
	if err := json.Unmarshal(out, &items); err != nil {
		return nil, fmt.Errorf("parsing gh output: %w", err)
	}
	return items, nil
}

// matchItemToAgent returns the agent name and the per-mapping model (issue #480) for
// the first mapping whose labels are ALL present on the item (AND semantics), or two
// empty strings if no mapping matches. The model is surfaced from the SAME matched
// mapping so the dispatch argv can thread `--model` without re-matching; an empty
// model leaves the agent on its durable default.
func matchItemToAgent(item ghItem, mappings []config.DispatchMapping) (agent, model string) {
	itemLabels := make(map[string]bool, len(item.Labels))
	for _, l := range item.Labels {
		itemLabels[l.Name] = true
	}
	for _, m := range mappings {
		allMatch := true
		for _, label := range m.Labels {
			if !itemLabels[label] {
				allMatch = false
				break
			}
		}
		if allMatch && len(m.Labels) > 0 {
			return m.Agent, m.Model
		}
	}
	return "", ""
}

// groupMappingsBySource splits mappings into issue and PR groups based on Source field.
func groupMappingsBySource(mappings []config.DispatchMapping) (issues, prs []config.DispatchMapping) {
	for _, m := range mappings {
		if m.Source == "pr" {
			prs = append(prs, m)
		} else {
			issues = append(issues, m)
		}
	}
	return issues, prs
}

// removeTriggerLabel removes the trigger label from a GitHub issue or PR.
func removeTriggerLabel(repo string, number int, label string, source string) error {
	subcmd := "issue"
	if source == "pr" {
		subcmd = "pr"
	}
	return exec.Command("gh", subcmd, "edit",
		"--repo", repo,
		fmt.Sprintf("%d", number),
		"--remove-label", label,
	).Run()
}

// editItemLabels batches add + remove label mutations into ONE atomic `gh edit`
// call (decision W-8), mirroring removeTriggerLabel's issue/pr subcommand
// selection. Package-var seam (ADR-009) so the workflow tests swap it to a
// recorder; without the seam the whole workflow label state machine is untestable
// without a live gh. Label mutation stays config-bounded (D5-B1, C-7, ADR-017):
// callers pass ONLY the configured trigger_label and workflows[].phases labels,
// never a label sourced from agent input.
var editItemLabels = func(repo string, number int, source string, add, remove []string) error {
	subcmd := "issue"
	if source == "pr" {
		subcmd = "pr"
	}
	args := []string{subcmd, "edit", "--repo", repo, fmt.Sprintf("%d", number)}
	for _, l := range add {
		args = append(args, "--add-label", l)
	}
	for _, l := range remove {
		args = append(args, "--remove-label", l)
	}
	return exec.Command("gh", args...).Run() // one atomic gh edit (W-8)
}

// buildSlingArgs builds the `af sling` argv for a dispatched item:
// `sling --agent <name> --reset [--caller <caller>] [--model <model>] <itemURL>`.
// --reset is unconditional; --caller and --model (issue #480) are appended only when
// non-empty, mirroring each other, before the positional itemURL. Factored out of
// dispatchItem so the argv contract is unit-testable without spawning a subprocess.
func buildSlingArgs(agent, caller, model, itemURL string) []string {
	args := []string{"sling", "--agent", agent, "--reset"}
	if caller != "" {
		args = append(args, "--caller", caller)
	}
	if model != "" {
		args = append(args, "--model", model)
	}
	args = append(args, itemURL)
	return args
}

// dispatchItem invokes af sling --agent <name> --reset [--caller <caller>] [--model <model>] <itemURL>.
//
// It returns sling's captured stdout alongside the exit error. The operator still
// sees that stdout live (it is tee'd through os.Stdout via io.MultiWriter), so the
// non-workflow dispatch path is byte-for-byte unchanged in observable behavior
// (C-10): same argv, same stderr, same exit-code semantics. The returned buffer
// is the dir-agnostic fallback source for captureInstanceID (issue #378 K4); the
// non-workflow caller discards it.
//
// model (issue #480) is the matched mapping's per-mapping model profile; empty
// leaves the slung agent on its durable default (no --model appended).
//
// Package-var seam (issue #378 Phase 3): the workflow engine slings phases through
// this var so tests swap it to a recorder without spawning a real `af sling`
// subprocess. Promotion is behavior-preserving for production (same argv, same
// stderr, same exit semantics) — C-10 observable behavior unchanged.
var dispatchItem = func(root, agent, itemURL, caller, model string) (string, error) {
	afBin, err := os.Executable()
	if err != nil {
		afBin = "af"
	}
	c := exec.Command(afBin, buildSlingArgs(agent, caller, model, itemURL)...)
	c.Dir = root
	var buf bytes.Buffer
	c.Stdout = io.MultiWriter(os.Stdout, &buf)
	c.Stderr = os.Stderr
	err = c.Run()
	return buf.String(), err
}

// buildCronSlingArgs builds the `af sling` argv for a scheduled fire (issue #610):
// `sling --agent <name> --reset --bare [--caller <caller>] [--model <model>] [--var k=v ...]`.
//
// --reset is unconditional for the same reason buildSlingArgs makes it unconditional on the item
// path: the succession gate (sling.go:531-537) hard-errors on a stale prior instance, so a
// schedule that omitted it would fire exactly once and then refuse forever.
//
// --bare (Phase 2) takes the place of the item path's positional itemURL rather than sitting
// alongside it: a recurring wake has no triggering issue or PR to describe, and --bare waives
// exactly the taskless rejection that would otherwise reject the argv. Factored out of cronSling
// so the argv contract is unit-testable without spawning a subprocess.
func buildCronSlingArgs(cron config.CronSchedule, caller string) []string {
	args := []string{"sling", "--agent", cron.Agent, "--reset", "--bare"}
	if caller != "" {
		args = append(args, "--caller", caller)
	}
	if cron.Model != "" {
		args = append(args, "--model", cron.Model)
	}
	// sorted: one config must always produce one argv, or the fire command changes shape between
	// ticks and nothing about it is assertable.
	for _, k := range sortedMapKeys(cron.Vars) {
		args = append(args, "--var", k+"="+cron.Vars[k])
	}
	return args
}

// cronSling invokes `af sling` with a schedule's fire argv, returning sling's captured stdout
// alongside the exit error. It mirrors dispatchItem's body but deliberately not its signature:
// dispatchItem hardcodes buildSlingArgs, whose positional-itemURL shape a schedule cannot produce.
//
// The child environment is inherited, exactly as dispatchItem inherits it. `af sling --reset` only
// admits the dispatcher through callerAuthority (authority.go:75-88), which reads TMUX to match
// the dispatch session; a scrubbed Env would drop it and turn every scheduled fire into an
// operator-teardown refusal.
//
// Package-var seam (ADR-009, issue #610): the cron pass fires through this var so tests swap it to
// a recorder without spawning a real `af sling` subprocess — without the seam the whole scheduling
// state machine is untestable.
var cronSling = func(root string, argv []string) (string, error) {
	afBin, err := os.Executable()
	if err != nil {
		afBin = "af"
	}
	c := exec.Command(afBin, argv...)
	c.Dir = root
	var buf bytes.Buffer
	c.Stdout = io.MultiWriter(os.Stdout, &buf)
	c.Stderr = os.Stderr
	err = c.Run()
	return buf.String(), err
}

// ============================================================================
// Issue #378 Phase 2 — completion foundation. These are PURE predicate/capture
// helpers (no loop branch yet); Phase 3 wires them into runDispatch. Each is
// hermetically testable via the newIssueStore memstore seam and the ghLinkedPRs/
// ghItemState package-var seams below.
// ============================================================================

// parseInstanceIDFromStdout extracts the formula-instance epic ID from sling's
// "Formula %q instantiated: <id> (<n> steps)" line (sling.go:543). This is the
// dir-agnostic K4 fallback used when the worktree-aware hooked_formula read
// misses (e.g. the dispatcher cannot recompute the worktree agent dir). Returns
// "" when the marker is absent.
func parseInstanceIDFromStdout(stdout string) string {
	const marker = "instantiated: "
	for _, line := range strings.Split(stdout, "\n") {
		idx := strings.Index(line, marker)
		if idx < 0 {
			continue
		}
		rest := line[idx+len(marker):]
		// rest is "<id> (<n> steps)"; the ID is the token before the first space.
		if sp := strings.IndexByte(rest, ' '); sp >= 0 {
			rest = rest[:sp]
		}
		if rest = strings.TrimSpace(rest); rest != "" {
			return rest
		}
	}
	return ""
}

// captureInstanceID resolves the formula-instance epic ID created by the sling
// that dispatchItem just ran (issue #378 K4). It prefers the agent's
// .runtime/hooked_formula (read from agentDir — which under worktrees is the
// worktree agent dir sling reassigned to, sling.go:188), and falls back to
// parsing slingStdout when that file is absent.
//
// The captured ID is returned ONLY when it is FRESH (HIGH-3): the epic's
// CreatedAt must be at or after phaseDispatchedAt, the timestamp stamped on the
// correlation record at dispatch. A stale hooked_formula left by a prior sling,
// a not-found bead, or no ID at all all collapse to "" — the safe no-capture
// path that leaves PhaseInstanceID empty so the next cycle re-slings rather than
// keying completion to a previous, already-terminal instance (the #413 CRIT-2
// class of false-advance).
func captureInstanceID(ctx context.Context, store issuestore.Store, agentDir, slingStdout string, phaseDispatchedAt time.Time) string {
	id := readHookedFormulaID(agentDir)
	if id == "" {
		id = parseInstanceIDFromStdout(slingStdout)
	}
	if id == "" {
		return ""
	}
	// We HAVE a candidate id (hooked_formula / stdout marker), so the epic exists —
	// a store.Get error here is TRANSIENT (a backend blip), NOT a genuine "no id".
	// Collapsing both to "" (the pre-#461 behavior) bakes a recoverable blip into a
	// permanently-lost PhaseInstanceID that then drives the RC#1 re-sling loop. Retry
	// a bounded number of times so a transient blip does not lose the just-created
	// instance. Best-effort hardening: the completion latch recovers any residual
	// miss next cycle and the empty-ID backoff floor bounds its cost.
	var iss issuestore.Issue
	var err error
	for attempt := 0; attempt < captureGetAttempts; attempt++ {
		if iss, err = store.Get(ctx, id); err == nil {
			break
		}
	}
	if err != nil {
		return "" // a persistent (not transient) failure ⇒ no capture; the latch recovers it
	}
	if iss.CreatedAt.Before(phaseDispatchedAt) {
		return "" // stale: this epic predates the dispatch — not the instance we just created
	}
	return id
}

// captureGetAttempts bounds captureInstanceID's retry of a transient store.Get
// blip when a candidate instance id is already in hand (issue #461).
const captureGetAttempts = 3

// instanceComplete reports whether a recorded formula-instance epic has GENUINELY
// completed (issue #378 K6): it is in a terminal lifecycle state AND was closed
// with the typed completion reason. Gating on the reason — never a bare
// IsTerminal() — is what stops a --reset (which also closes the epic) from being
// misread as completion. The epic is fetched by exact ID via Store.Get, which is
// actor-independent, so no IncludeAllAgents overlay is needed.
func instanceComplete(iss issuestore.Issue) bool {
	return iss.Status.IsTerminal() && iss.CloseReason == config.CloseReasonFormulaComplete
}

// completionLatch reports whether a genuinely-complete formula instance — assigned to
// this phase's agent and created at/after this phase's dispatch — exists when the
// capture-time pointer was lost (PhaseInstanceID == ""). It is the load-bearing RC#1
// fix (#461): without it, an empty pointer to an already-complete instance re-slings
// forever. It correlates on the PRODUCTION formula-instance epic shape
// (instantiateFormula, sling.go:645-653): Assignee == the phase's agent, label
// "formula-instance", Type Epic, and CreatedAt at/after this phase's dispatch. Among
// matches it picks the most-recent and requires instanceComplete — the SAME terminal +
// CloseReasonFormulaComplete evidence, so a --reset-closed instance (a different
// CloseReason) can NEVER satisfy it (C-3 preserved; instanceComplete is reused, not
// re-derived). IncludeClosed is required because a complete instance is terminal and
// the default List filter omits terminal issues. Sound because a completed epic is
// excluded from --reset's open-only close-list (down.go:210-225) and so retains
// "formula complete".
//
// LIMITATION (#473 T1): the (agent, dispatch-time, complete) triple is a PROXY for
// "this phase's dispatch", NOT an item-specific identity — the formula-instance epic
// carries no issue/PR id. If this phase's capture missed AND a DIFFERENT item's formula
// completes on the SAME agent after this dispatch, that sibling's completion can be
// latched here. Closing that gap requires the dispatched item stamped onto the epic at
// creation (a producer-side change through the generic sling path); deferred.
func completionLatch(ctx context.Context, store issuestore.Store, agent string, phaseDispatchedAt time.Time) bool {
	issues, err := store.List(ctx, issuestore.Filter{
		Assignee:      agent,
		Labels:        []string{"formula-instance"},
		Type:          issuestore.TypeEpic,
		IncludeClosed: true,
	})
	if err != nil {
		return false
	}
	latched := false
	var newest time.Time
	for _, iss := range issues {
		if iss.CreatedAt.Before(phaseDispatchedAt) { // pre-dispatch ⇒ a prior run, reject
			continue
		}
		if !instanceComplete(iss) { // terminal + formula-complete ONLY (C-3)
			continue
		}
		if !latched || iss.CreatedAt.After(newest) { // prefer the most-recent post-dispatch match
			latched, newest = true, iss.CreatedAt
		}
	}
	return latched
}

// linkedPRsGraphQL is the W-6 issue→PR linkage query, pinned by the Phase-3
// empirical spike (todos/ultra-implement/W6_SPIKE.md, verified against real linked
// pairs #438→[439], #435→[436], #430→[431], #378→[]). `closingIssuesReferences`
// is a field ON the PR; the reverse edge `closedByPullRequestsReferences` on the
// ISSUE is the GitHub-native "which PRs close this issue". `includeClosedPrs:true`
// makes it robust across open/closed/merged PR states (the dispatcher's live case
// is an OPEN issue + OPEN linked PR pre-merge, per HIGH-A).
const linkedPRsGraphQL = `query($owner:String!,$repo:String!,$number:Int!){
  repository(owner:$owner,name:$repo){
    issue(number:$number){
      closedByPullRequestsReferences(first:50, includeClosedPrs:true){
        nodes { number }
      }
    }
  }
}`

// ghLinkedPRs returns the PR numbers linked to (i.e. that close) the given issue,
// via the pinned W-6 GraphQL query (linkedPRsGraphQL). Package-var seam (ADR-009,
// mirroring ghItemState) so tests inject linked-PR sets without a real gh.
//
// The linkage is AGENT-AUTHORED and NOT universally present: it is populated only
// when the producing PR body carries a GitHub closing keyword (`Resolves #N` /
// `Closes #N` / `Fixes #N`). factoryworker/tdd-implement/rapid-implement/
// ultra-implement emit one; rapid-soldesign-plan/soldesign-plan put `(#N)` only in
// the PR TITLE (a cross-reference, NOT a closing keyword) → resolve to 0 PRs. The
// caller treats 0 or >1 linked PRs as a documented, detectable stall, never an
// advance.
var ghLinkedPRs = func(repo string, issueNumber int) ([]int, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return nil, fmt.Errorf("ghLinkedPRs: repo %q is not in owner/name form", repo)
	}
	out, err := exec.Command("gh", "api", "graphql",
		"-f", "query="+linkedPRsGraphQL,
		"-F", "owner="+owner,
		"-F", "repo="+name,
		"-F", fmt.Sprintf("number=%d", issueNumber),
	).Output()
	if err != nil {
		return nil, fmt.Errorf("gh api graphql (linked PRs for issue %d): %w", issueNumber, err)
	}
	prs, err := parseLinkedPRs(out)
	if err != nil {
		return nil, fmt.Errorf("parsing gh api graphql linked PRs for issue %d: %w", issueNumber, err)
	}
	return prs, nil
}

// parseLinkedPRs extracts the PR numbers from the W-6 GraphQL response (the
// .data.repository.issue.closedByPullRequestsReferences.nodes[].number path). Pure
// so a unit test pins the exact spike response shape without a live gh.
func parseLinkedPRs(out []byte) ([]int, error) {
	var resp struct {
		Data struct {
			Repository struct {
				Issue struct {
					ClosedByPullRequestsReferences struct {
						Nodes []struct {
							Number int `json:"number"`
						} `json:"nodes"`
					} `json:"closedByPullRequestsReferences"`
				} `json:"issue"`
			} `json:"repository"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	nodes := resp.Data.Repository.Issue.ClosedByPullRequestsReferences.Nodes
	prs := make([]int, 0, len(nodes))
	for _, n := range nodes {
		prs = append(prs, n.Number)
	}
	return prs, nil
}

// hasLinkedPR is the K6b issue→pr handoff artifact predicate: a handoff is
// complete only when EXACTLY ONE PR is linked. Zero PRs means the downstream
// artifact has not been produced; more than one is ambiguous — both are
// detectable stalls (handled in Phase 3), never completion. A gh error is
// treated as "not complete."
func hasLinkedPR(repo string, issueNumber int) bool {
	prs, err := ghLinkedPRs(repo, issueNumber)
	if err != nil {
		return false
	}
	return len(prs) == 1
}

// ghItemState reads an issue's or a PR's GitHub state (OPEN, CLOSED or MERGED) through one
// agent-independent gh call. Package-var seam so tests inject without a real gh.
var ghItemState = func(repo string, number int, source string) (string, error) {
	if source != "issue" && source != "pr" {
		return "", fmt.Errorf("%s#%d has unknown source %q", repo, number, source)
	}
	out, err := exec.Command("gh", source, "view", fmt.Sprintf("%d", number),
		"--repo", repo,
		"--json", "state",
	).Output()
	if err != nil {
		return "", fmt.Errorf("gh %s view %d: %w", source, number, err)
	}
	var resp struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("parsing gh %s view %d: %w", source, number, err)
	}
	if resp.State == "" {
		return "", fmt.Errorf("gh %s view %d answered no state", source, number)
	}
	return resp.State, nil
}

// terminalPROutcome is the K6b gate of a final phase that consumes a PR (#755 D1): the PR must be
// open for the operator's review, or already merged. Approval, checks and mergeability are never
// read, because one GitHub account cannot approve its own PR and a heal's own advisory-decay check
// stays red while any other finding is open. Merge is not required either: the PR's "Resolves #N"
// closes the tracking issue on merge, dropping it out of the --state open query before the next
// cycle could observe completion (HIGH-A). The operator merges AFTER the pipeline finishes.
func terminalPROutcome(repo string, prNumber int, phase string) (phaseOutcome, string) {
	state, err := ghItemState(repo, prNumber, "pr")
	if err != nil {
		return phaseRetry, fmt.Sprintf("reading linked PR #%d: %v", prNumber, err)
	}
	switch state {
	case "OPEN", "MERGED":
		return phaseAdvance, ""
	case "CLOSED":
		return phaseStall, fmt.Sprintf("terminal pr phase %q: linked PR #%d is closed without merging", phase, prNumber)
	default:
		return phaseStall, fmt.Sprintf("terminal pr phase %q: linked PR #%d has unknown state %q", phase, prNumber, state)
	}
}

// sweepClosedWorkflowItems drops the workflow record of every item of repo and source that this
// cycle's query did not return and that GitHub reports CLOSED or MERGED (#755 D4). The queries are
// open-only and pruneDispatchState exempts workflow records, so an item merged or closed before its
// terminal phase would otherwise be held forever. Absence from the query is never enough on its own,
// because the query filters on the trigger label: only GitHub's answer drops a record, and an error
// or an unknown state keeps it.
func sweepClosedWorkflowItems(cmd *cobra.Command, state *dispatchState, repo, source string, seen map[string]bool) {
	prefix := repo + "#"
	for key, entry := range state.Dispatched {
		if entry.Workflow == "" || entry.Source != source || !strings.HasPrefix(key, prefix) || seen[key] {
			continue
		}
		number, err := strconv.Atoi(strings.TrimPrefix(key, prefix))
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: workflow record %s names no item number; keeping it\n", key)
			continue
		}
		itemState, err := ghItemState(repo, number, source)
		if err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: cannot read the state of %s, keeping its workflow record: %v\n", key, err)
			continue
		}
		switch itemState {
		case "OPEN":
		case "CLOSED", "MERGED":
			if dispatchDryRun {
				fmt.Fprintf(cmd.OutOrStdout(), "would drop %s: workflow %q record; GitHub reports it %s\n", key, entry.Workflow, itemState)
				continue
			}
			delete(state.Dispatched, key)
			fmt.Fprintf(cmd.OutOrStdout(), "drop %s: workflow %q record dropped; GitHub reports it %s\n", key, entry.Workflow, itemState)
		default:
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s has unknown state %q; keeping its workflow record\n", key, itemState)
		}
	}
}

// ============================================================================
// Issue #378 Phase 3 — the running workflow engine. A pre-branch in runDispatch's
// per-item loop hands every workflow-labeled item to handleWorkflowItem, which
// drives a small state machine over the item's GitHub labels (bootstrap → advance
// → terminal) gating each advance on the Phase-2 completion predicates. The
// non-workflow path falls through unchanged (C-10). Every side effect routes
// through a package-var seam (editItemLabels, dispatchItem, ghLinkedPRs,
// ghItemState, sendWorkflowCompleteMail, newIssueStore, the injected cmdTmux) so the
// branch is hermetically unit-testable.
// ============================================================================

// dispatchStoreActor is the actor the dispatcher opens the issue store as. The
// completion read is Store.Get by exact recorded ID, which is actor-independent
// (no IncludeAllAgents overlay needed — see instanceComplete), so the value only
// names the reader.
const dispatchStoreActor = "dispatch"

// maxWorkflowAttempts bounds re-slinging of a single phase (W-7). On exceed the
// engine stops re-slinging and surfaces a distinctly-named detectable stall rather
// than looping forever.
const maxWorkflowAttempts = 5

// matchWorkflow returns the workflow whose label is present on the item (exact
// match, C-9), or nil. A nil result means the item is NOT a workflow item and
// falls through to today's unchanged non-workflow dispatch path (C-10).
func matchWorkflow(item ghItem, workflows []config.Workflow) *config.Workflow {
	if len(workflows) == 0 {
		return nil
	}
	present := make(map[string]bool, len(item.Labels))
	for _, l := range item.Labels {
		present[l.Name] = true
	}
	for i := range workflows {
		if present[workflows[i].Label] {
			return &workflows[i]
		}
	}
	return nil
}

// workflowCursor intersects the item's label names with the workflow's ordered
// phases and returns the current cursor (K7): the single in-flight phase label;
// "" when no phase label is present yet (bootstrap); and ambiguous=true when MORE
// THAN ONE phase label is present (LOW-1) — the caller emits a detectable stall,
// never "pick the latest". The bootstrap "" and the ambiguous signal are returned
// distinctly so the caller can tell "no phase yet" from "two phases at once".
func workflowCursor(item ghItem, phases []string) (phase string, ambiguous bool) {
	present := make(map[string]bool, len(item.Labels))
	for _, l := range item.Labels {
		present[l.Name] = true
	}
	found := ""
	count := 0
	for _, p := range phases {
		if present[p] {
			count++
			found = p
		}
	}
	switch count {
	case 0:
		return "", false
	case 1:
		return found, false
	default:
		return "", true
	}
}

// phaseMapping resolves a phase's backing mapping by DIRECT single-label lookup
// (HIGH-B): the mapping whose label set is exactly {phaseLabel}. This makes
// first-match-wins shadowing impossible by construction — the workflow engine must
// NEVER route the item's full live label set through matchItemToAgent, where a
// mapping keyed on the bare workflow/trigger label could shadow the phase mapping.
// Mirrors the unexported config.phaseResolvesAlone, replicated here so Phase 3
// touches only this file (the Phase-1 CRITICAL-2 validator guarantees the mapping
// exists for a loaded config; the cmd-layer lookup is the belt-and-suspenders
// runtime guard).
func phaseMapping(mappings []config.DispatchMapping, phaseLabel string) (config.DispatchMapping, bool) {
	for _, m := range mappings {
		if len(m.Labels) == 1 && m.Labels[0] == phaseLabel {
			return m, true
		}
	}
	return config.DispatchMapping{}, false
}

// phaseConsumesPR reports whether ANY mapping for phaseLabel declares Source=="pr".
// Source-aware (unlike phaseMapping which returns the first label match and ignores
// Source), so a dual-source phase (source:issue + source:pr, as pr-review/pr-iterate
// are in the real dispatch.json) is correctly recognized as PR-consuming regardless
// of mapping order. Closes Gap 1 / neutralizes Gap 10.
func phaseConsumesPR(mappings []config.DispatchMapping, phaseLabel string) bool {
	for _, m := range mappings {
		if len(m.Labels) == 1 && m.Labels[0] == phaseLabel && m.Source == "pr" {
			return true
		}
	}
	return false
}

// phaseIndex returns phase's position in phases, or -1.
func phaseIndex(phases []string, phase string) int {
	for i, p := range phases {
		if p == phase {
			return i
		}
	}
	return -1
}

// nextPhaseLabel returns the phase after phase, or "" when phase is the last (or
// absent) — "" signals the terminal branch.
func nextPhaseLabel(phases []string, phase string) string {
	idx := phaseIndex(phases, phase)
	if idx < 0 || idx+1 >= len(phases) {
		return ""
	}
	return phases[idx+1]
}

// resolveLinkedPR returns the PR a pr-source phase operates on, the number of
// candidate PRs matched (so the caller distinguishes 0/1/>1), and any gh error. If
// the item is itself a PR it is the PR; if it is an issue (cross-source) the
// GitHub-native linked PR set is resolved via W-6 (ghLinkedPRs).
func resolveLinkedPR(repo string, item ghItem, itemSource string) (pr int, count int, err error) {
	if itemSource == "pr" {
		return item.Number, 1, nil
	}
	prs, err := ghLinkedPRs(repo, item.Number)
	if err != nil {
		return 0, 0, err
	}
	if len(prs) != 1 {
		return 0, len(prs), nil
	}
	return prs[0], 1, nil
}

// phaseOutcome is what the current in-flight phase's state implies (K6 + K6b).
type phaseOutcome int

const (
	phaseIncomplete      phaseOutcome = iota // formula not genuinely done ⇒ re-sling / skip
	phaseStall                               // formula done, artifact definitively wrong (0/>1 linked PR, a closed PR) ⇒ detectable stall
	phaseAdvance                             // fully complete ⇒ advance or terminal
	phaseRetry                               // formula done, transient gh error ⇒ retry next cycle
	phaseBranchDelivered                     // formula done on a branch under remote-only delivery ⇒ finish the workflow there
)

// evaluatePhase gates an advance on the Phase-2 predicates (K6: IsTerminal +
// CloseReasonFormulaComplete on the SPECIFIC recorded instance; K6b: the
// agent-independent artifact predicate where one is definable). An empty/missing
// recorded instance for the current phase consults the completion latch: it advances
// only when THIS dispatch produced a genuinely-complete instance (the RC#1 fix),
// otherwise ⇒ phaseIncomplete (re-sling the current phase — the lost-record self-heal).
func evaluatePhase(ctx context.Context, store issuestore.Store, repo string, item ghItem, itemSource string, entry dispatchEntry, mappings []config.DispatchMapping, wf *config.Workflow, phase string, onIntervals []remoteonlyInterval, phaseNeedsPR func(phase string) (bool, error)) (phaseOutcome, string) {
	if entry.RefusalClass != "" {
		return phaseIncomplete, "" // the last sling was refused, so no instance of it ran; resling backs off
	}
	if entry.Phase != phase {
		// Staleness guard (#413 CRIT-1): the recorded entry must belong to the phase the
		// live GitHub cursor names. After a crash between advance()'s label swap and the
		// end-of-cycle save, the cursor reads the NEXT phase while the record still holds
		// the PREVIOUS, genuinely-complete instance — trusting PhaseInstanceID here would
		// advance the freshly-labeled phase un-run (a silent skip). A zero/lost entry
		// (Phase == "") also lands here ⇒ re-sling the current phase (the lost-record
		// self-heal), identical to the empty-PhaseInstanceID case below.
		return phaseIncomplete, ""
	}
	if entry.PhaseInstanceID == "" {
		// Capture missed (the phase WAS dispatched — entry.Phase == phase — but the
		// pointer to its instance was lost). Consult the completion latch before
		// re-slinging: if THIS dispatch produced a genuinely-complete instance, advance
		// instead of looping forever (RC#1). Placed ONLY here, never at the phase-mismatch
		// branch above, where the record belongs to a different (or zero) phase.
		if completionLatch(ctx, store, entry.Agent, entry.PhaseDispatchedAt) {
			return phaseAdvance, ""
		}
		return phaseIncomplete, "" // no recorded instance and no latched completion ⇒ re-sling
	}
	iss, err := store.Get(ctx, entry.PhaseInstanceID)
	if err != nil {
		return phaseIncomplete, "" // instance unresolvable ⇒ re-sling
	}
	if !instanceComplete(iss) {
		return phaseIncomplete, "" // formula not at its final af done with the completion reason
	}
	// K6 satisfied. Now the K6b agent-independent artifact gate.
	idx := phaseIndex(wf.Phases, phase)
	isLast := idx == len(wf.Phases)-1
	if isLast {
		// A terminal PR-consuming phase gates on the linked PR's state (terminalPROutcome) —
		// dual-source-aware via phaseConsumesPR, so a dual-source terminal (e.g. pr-iterate,
		// whose source:issue mapping is listed first) gates even when the tracking item is an
		// issue. A terminal phase that consumes no PR has no downstream artifact: IsTerminal +
		// provenance IS its completion (W-9).
		if phaseConsumesPR(mappings, phase) {
			prNum, count, err := resolveLinkedPR(repo, item, itemSource)
			if err != nil {
				return phaseRetry, fmt.Sprintf("resolving the linked PR: %v", err)
			}
			if count != 1 {
				return phaseStall, fmt.Sprintf("terminal pr phase %q resolved %d linked PRs (want exactly 1)", phase, count)
			}
			return terminalPROutcome(repo, prNum, phase)
		}
		return phaseAdvance, ""
	}
	// Non-terminal: an issue→pr handoff requires EXACTLY ONE linked PR to exist
	// (W-6 / K6b). A completed issue-source formula that produced 0 or >1 linked
	// PRs is a documented detectable stall (e.g. a producer that emits only a
	// title cross-reference, not a closing keyword), never a silent advance. The
	// one exception is zero PRs from a phase that closed while remote-only delivery
	// was on: no PR was ever going to exist, so the branch is where the workflow ends.
	if itemSource != "issue" {
		return phaseAdvance, ""
	}
	next := wf.Phases[idx+1]
	needsPR := phaseConsumesPR(mappings, next)
	// Under the mode a workflow may map its review phase for issues only, so the next agent's formula
	// decides. Read only for a phase that closed in an on-interval: mode-off ticks stay free of new I/O.
	if !needsPR && closedWhileRemoteonly(iss.UpdatedAt, onIntervals) {
		var err error
		if needsPR, err = phaseNeedsPR(next); err != nil {
			return phaseStall, fmt.Sprintf("cannot tell whether phase %q after %q needs a pull request: %v", next, phase, err)
		}
	}
	if needsPR {
		prs, err := ghLinkedPRs(repo, item.Number)
		if err != nil {
			return phaseRetry, fmt.Sprintf("resolving linked PRs for the handoff: %v", err)
		}
		if len(prs) == 0 && closedWhileRemoteonly(iss.UpdatedAt, onIntervals) {
			return phaseBranchDelivered, ""
		}
		if len(prs) != 1 {
			return phaseStall, fmt.Sprintf("issue→pr handoff at phase %q resolved %d linked PRs (want exactly 1)", phase, len(prs))
		}
	}
	return phaseAdvance, ""
}

// phaseNeedsPR reports whether the agent the advance would sling for phase takes a pull request: its
// formula declares a pr_uri input, as every formula that reviews or iterates a pull request does.
func (w *workflowCtx) phaseNeedsPR(phase string) (bool, error) {
	m, ok := phaseMapping(w.dispatchCfg.Mappings, phase)
	if !ok {
		return false, fmt.Errorf("phase %q resolves to no agent", phase)
	}
	agents, err := config.LoadAgentConfig(config.AgentsConfigPath(w.root))
	if err != nil {
		return false, fmt.Errorf("agent %s: %v", m.Agent, err)
	}
	name := agents.Agents[m.Agent].Formula
	path, err := formula.FindFormulaFile(name, w.root)
	if err != nil {
		return false, fmt.Errorf("agent %s formula %s: %v", m.Agent, name, err)
	}
	f, err := formula.ParseFile(path)
	if err != nil {
		return false, fmt.Errorf("agent %s formula %s: %v", m.Agent, name, err)
	}
	_, ok = f.Inputs["pr_uri"]
	return ok, nil
}

// closedWhileRemoteonly treats a zero close time as no close time: the state-at-tick fallback
// interval starts at the zero time, so it would otherwise contain one.
func closedWhileRemoteonly(closedAt time.Time, onIntervals []remoteonlyInterval) bool {
	return !closedAt.IsZero() && remoteonlyOverlaps(onIntervals, closedAt, closedAt)
}

// dispatchTickIntervals falls back to the state file's value at the tick when the toggle log
// yields no interval. With no lower edge, that is right only if the operator let the phase finish
// before turning the mode off; otherwise the phase stalls as it would without the mode.
func dispatchTickIntervals(root string, now time.Time) []remoteonlyInterval {
	if intervals := remoteonlyOnIntervals(root, now); len(intervals) > 0 {
		return intervals
	}
	if remoteonlyEnabled(root) {
		return []remoteonlyInterval{{Start: time.Time{}, End: now}}
	}
	return nil
}

// sendWorkflowCompleteMail files in-process with sender "af" because the dispatcher has no
// agent identity: a subprocess `af mail send` resolved no sender, so nothing was filed.
var sendWorkflowCompleteMail = func(ctx context.Context, store issuestore.Store, root, recipient, workflow, itemKey string) error {
	if isTestBinary() {
		return nil
	}
	subject := fmt.Sprintf("WORKFLOW_COMPLETE: %s", workflow)
	body := fmt.Sprintf("Workflow %q completed all phases for %s.", workflow, itemKey)
	return fileDispatcherMail(ctx, store, root, recipient, subject, body)
}

func branchDeliveredWorkflowBody(workflow, itemKey, lastPhase string, notRun []string) string {
	return fmt.Sprintf("Workflow %q finished on a branch for %s: remote-only delivery was on when phase %q completed, "+
		"so no pull request was opened. Phases not run: %s.", workflow, itemKey, lastPhase, strings.Join(notRun, ", "))
}

// sendBranchDeliveredMail keeps the WORKFLOW_COMPLETE subject because operators key on it; the body
// says the workflow ended early on a branch.
var sendBranchDeliveredMail = func(ctx context.Context, store issuestore.Store, root, recipient, workflow, itemKey, lastPhase string, notRun []string) error {
	if isTestBinary() {
		return nil
	}
	subject := fmt.Sprintf("WORKFLOW_COMPLETE: %s", workflow)
	return fileDispatcherMail(ctx, store, root, recipient, subject, branchDeliveredWorkflowBody(workflow, itemKey, lastPhase, notRun))
}

var sendWorkflowStallMail = func(ctx context.Context, store issuestore.Store, root, recipient, workflow, itemKey, reason string) error {
	if isTestBinary() {
		return nil
	}
	body := fmt.Sprintf("Workflow %q stalled for %s: %s", workflow, itemKey, reason)
	return fileDispatcherMail(ctx, store, root, recipient, "WORKFLOW_STALL: "+workflow, body)
}

// fileDispatcherMail files through the store the tick already opened, so a mail adds no second
// connection under a second actor. A tick whose store failed to open has none: that is an error the
// caller reports, never a second attempt to open it here.
func fileDispatcherMail(ctx context.Context, store issuestore.Store, root, to, subject, body string) error {
	if store == nil {
		return errors.New("issue store unavailable")
	}
	router, err := mail.NewRouter(root, store)
	if err != nil {
		return err
	}
	return router.Send(ctx, mail.NewMessage("af", to, subject, body))
}

// workflowCtx bundles the per-item dependencies of the K8 state machine so the
// branch helpers stay readable. It is built once per item by handleWorkflowItem.
type workflowCtx struct {
	cmd         *cobra.Command
	root        string
	t           cmdTmux
	ctx         context.Context
	store       issuestore.Store
	state       *dispatchState
	stats       *dispatchCycleStats
	dispatchCfg *config.DispatchConfig
	repo        string
	item        ghItem
	source      string
	wf          *config.Workflow
	itemKey     string

	// The item's record as it stood before run(): three handlers delete the entry and then stall in
	// the same tick, so the dedupe cannot read the stored reason from the entry inside stall().
	lastStall  string
	priorAgent string
}

// handleWorkflowItem drives the K8 state machine for one workflow-labeled item. It
// is the pre-branch the loop calls (then `continue`s), so a workflow item FULLY
// owns its own skip/retry/record/label logic and NEVER touches the non-workflow
// retry-window or record write (HIGH-3).
func handleWorkflowItem(cmd *cobra.Command, root string, t cmdTmux, state *dispatchState, stats *dispatchCycleStats, dispatchCfg *config.DispatchConfig, repo string, item ghItem, source string, wf *config.Workflow) {
	w := &workflowCtx{
		cmd: cmd, root: root, t: t, ctx: context.Background(),
		state: state, stats: stats, dispatchCfg: dispatchCfg,
		repo: repo, item: item, source: source, wf: wf,
		itemKey: fmt.Sprintf("%s#%d", repo, item.Number),
	}
	prior := state.Dispatched[w.itemKey]
	w.lastStall, w.priorAgent = prior.Stall, prior.Agent
	w.run()
}

// stall surfaces a distinctly-named, detectable stall (never a silent skip), counts it
// as an error so it stands apart from busy-defers, and mails WORKFLOW_STALL once per
// distinct reason (issue #751 K13). The reason is recorded on the entry even when it was
// already mailed, re-creating an entry its handler deleted: otherwise the next tick reads
// no stored reason and mails the same stall again. A halted agent is neither mailed nor
// recorded, because the breaker already escalates RECOVERY HALTED; a failed send records
// nothing, so the next tick retries it.
func (w *workflowCtx) stall(format string, args ...any) {
	reason := fmt.Sprintf(format, args...)
	fmt.Fprintf(w.cmd.ErrOrStderr(), "stall %s: %s\n", w.itemKey, reason)
	w.stats.errors++
	if dispatchDryRun || format == haltedStallReason {
		return
	}
	if reason != w.lastStall {
		if err := sendWorkflowStallMail(w.ctx, w.store, w.root, w.dispatchCfg.NotifyOnComplete, w.wf.Label, w.itemKey, reason); err != nil {
			fmt.Fprintf(w.cmd.ErrOrStderr(), "warning: workflow-stall mail for %s failed: %v\n", w.itemKey, err)
			return
		}
	}
	entry, ok := w.state.Dispatched[w.itemKey]
	if !ok {
		// Workflow is what keeps a record with no DispatchedAt from being pruned.
		entry = dispatchEntry{Agent: w.priorAgent, ItemURL: w.item.URL, Source: w.source, Workflow: w.wf.Label}
	}
	entry.Stall = reason
	w.state.Dispatched[w.itemKey] = entry
	w.lastStall = reason
}

func (w *workflowCtx) agentBusy(agent string) bool {
	running, _ := w.t.HasSession(session.SessionName(agent))
	return running
}

func (w *workflowCtx) skipBusy(agent string) {
	state := dispatchTargetState(w.root, agent, true)
	if state == targetStateHalted {
		w.stall(haltedStallReason, agent, agent)
		return
	}
	fmt.Fprintf(w.cmd.OutOrStdout(), "skip %s: workflow agent %s is busy%s\n", w.itemKey, agent, busySuffix(state))
	w.stats.skipped++
}

// --- K11 (#596): recovery-aware busy decisions --------------------------------------------------
//
// All three busy-skip sites used to key on tmux liveness alone and record every outcome as
// stats.skipped++. A breaker-halted agent is never going to become un-busy on its own — it is
// latched until an operator clears it — so recording it as an ordinary deferral silently queues
// work behind an agent that will never take it. Halted therefore leaves the deferral path and
// takes the distinctly-named stall shape, which counts as an error.

// Target conditions beyond the bare liveness probe. The empty value for "free" is deliberate: it
// is what a not-running target reports and the only value that lets a dispatch proceed.
const (
	targetStateFree       = ""
	targetStateBusy       = "busy"
	targetStateRecovering = "recovering"
	targetStateDark       = "dark"
	targetStateHalted     = "halted"
)

// haltedStallReason is the single spelling of the halted stall, shared by the workflow path (which
// calls the real workflowCtx.stall) and the two non-workflow sites (where that method is out of
// scope). It names the clearing verb exactly as the halt escalation does.
const haltedStallReason = "agent %s recovery breaker is halted; run 'af recovery reset %s' before it can take work"

// dispatchTargetState reports what is known about a dispatch target beyond "a tmux session
// exists". It is the whole busy decision the three skip sites share, extracted so it can be
// exercised at all: runDispatch shells out to `gh auth status` and `gh issue list` with no seam,
// so its two item-loop sites are unreachable from a hermetic test.
//
// A not-running target is free by definition — the busy decision does not arise there, and this
// phase deliberately does not extend the skip to idle agents.
//
// The ordering is the contract: the durable latch outranks everything, including an UNREADABLE
// breaker (loadRecoveryState resolves that to halted, so a read fault can never dispatch into an
// unknown state), then an in-flight recovery, then a dark occupancy channel, then plain busy.
func dispatchTargetState(root, agent string, running bool) string {
	if !running {
		return targetStateFree
	}
	cfg, cfgErr := config.LoadStartupConfig(root)
	switch recoveryStatus(loadRecoveryState(root, agent), recoveryAttemptWindow(cfg, cfgErr), time.Now()) {
	case recoveryStatusHalted:
		return targetStateHalted
	case recoveryStatusRecovering:
		return targetStateRecovering
	}
	if targetChannelDark(root, agent, cfg, cfgErr) {
		return targetStateDark
	}
	return targetStateBusy
}

// targetChannelDark reports whether one agent's occupancy channel has stopped reporting. It only
// ever refines the skip MESSAGE — it never changes the decision — so every failure degrades to
// false rather than manufacturing an outage the dispatcher has no way to confirm. Zero thresholds
// in particular are not passed to the reader: they classify every channel as dark, which on an
// unconfigured factory would report a factory-wide outage that is not happening.
func targetChannelDark(root, agent string, cfg *config.StartupConfig, cfgErr error) bool {
	if cfgErr != nil {
		return false
	}
	staleness := time.Duration(cfg.Recovery.StalenessSecs) * time.Second
	darkAfter := time.Duration(cfg.Recovery.DarkGraceSecs) * time.Second
	if staleness <= 0 || darkAfter <= 0 {
		return false
	}
	readings, _ := statusline.ReadObservations(config.StatuslineSessionsDir(root), statusline.ReadOptions{
		KnownAgents: map[string]struct{}{agent: {}},
		Staleness:   staleness,
		DarkAfter:   darkAfter,
	}, time.Now())
	return readings[agent].State() == statusline.StateDark
}

// busySuffix renders the parenthetical that makes a busy-skip line state-aware. A plain busy
// target keeps its byte-unchanged line: it is the overwhelmingly common case, and the one the
// existing busy-skip tests pin.
func busySuffix(state string) string {
	switch state {
	case targetStateRecovering:
		return " (recovery in progress)"
	case targetStateDark:
		return " (occupancy channel dark)"
	default:
		return ""
	}
}

// stallHaltedTarget mirrors workflowCtx.stall's shape — a distinctly-named line on stderr plus
// stats.errors++ — at the two non-workflow sites, where runDispatch's item loop has no
// workflowCtx to call the real method on.
func stallHaltedTarget(cmd *cobra.Command, stats *dispatchCycleStats, itemKey, agent string) {
	fmt.Fprintf(cmd.ErrOrStderr(), "stall %s: "+haltedStallReason+"\n", itemKey, agent, agent)
	stats.errors++
}

// ============================================================================
// Issue #610 Phase 3 — cron engine. The dispatcher's second work source: schedules that fire on a
// cadence with no triggering issue or PR. processCrons is standalone rather than inline in
// runDispatch for the reason dispatchTargetState's doc above records — runDispatch has no seam
// around its gh shell-outs, so anything written inside it is unreachable from a hermetic test.
// ============================================================================

// cronNow is the dispatcher's clock for schedule arithmetic. It is a package-var seam
// (design-doc.md:132, ADR-009 form) rather than a direct time.Now call, and it is the one seam in
// this package justified by determinism instead of an external binary: a 14d cadence has no
// reachable test otherwise, since the alternative is sleeping for a fortnight. runDispatch reads
// it once per cycle and passes the instant down, so the pass itself never reads a clock.
var cronNow = time.Now

// cronRetryBackoff is how long a failing schedule waits before its next attempt, measured from
// LastAttemptAt: interval x 2^(failures-1), bounded above by one hour and by the schedule's own
// cadence (cross-review HIGH-4). The dispatch interval is the base because retrying faster than
// the dispatcher wakes is meaningless; the two upper bounds stop a long-lived failure from
// out-waiting the cadence it exists to serve.
//
// The doubling stops at the bound rather than shifting by failures-1. time.Duration is int64
// nanoseconds, so an unbounded 300s << 25 exceeds it and wraps to a small or negative wait — which
// would restore the tick-speed crash-retry loop this bound exists to prevent, after roughly two
// hours of a permanently broken schedule.
func cronRetryBackoff(intervalSecs, failures int, every time.Duration) time.Duration {
	if failures < 1 {
		return 0
	}
	limit := time.Hour
	if every > 0 && every < limit {
		limit = every
	}
	backoff := time.Duration(intervalSecs) * time.Second
	if backoff <= 0 {
		// Defensive: LoadDispatchConfig defaults IntervalSecs to 300 long before runDispatch builds
		// a cycle, so a non-positive base only reaches here from a hand-built config. Substituting
		// the bound rather than the base errs toward waiting, which is the safe direction — the
		// arithmetic answer, zero, is precisely the tick-speed retry this function exists to stop.
		return limit
	}
	for i := 1; i < failures && backoff < limit; i++ {
		backoff *= 2
	}
	if backoff > limit {
		backoff = limit
	}
	return backoff
}

// recordCronFailure applies the HIGH-4 error semantics: LastFiredAt is NOT advanced, because it
// records real fires only and a status line claiming a fire that did not happen is worse than no
// status at all. The attempt stamp and the failure count are what the retry backoff reads.
func recordCronFailure(rec *cronRecord, now time.Time, detail string) {
	rec.LastAttemptAt = now
	rec.LastOutcome = cronOutcomeError
	rec.LastDetail = detail
	rec.ConsecutiveFailures++
}

// processCrons evaluates every configured schedule for this tick, fires the ones that are due, and
// persists the result before returning (issue #610 N10, AC-2/3/4/6).
//
// It returns nothing and never aborts the cycle. A schedule that has gone stale since it was
// written — agent uninstalled, formula edited, a required var no longer supplied — is downgraded
// to a per-schedule error, exactly the posture cron_check.go:70-74 factored its helpers apart for:
// the same tick also serves labelled items, and one bad schedule must not take them down with it.
//
// now is a parameter rather than a cronNow() read so that a single tick cannot straddle two clock
// readings, and so the multi-tick tests can move time instead of sleeping.
func processCrons(cmd *cobra.Command, root string, t cmdTmux, dispatchCfg *config.DispatchConfig,
	agentsCfg *config.AgentConfig, modelsCfg *config.ModelsConfig, state *cronState,
	stats *dispatchCycleStats, now time.Time) {

	if len(dispatchCfg.Crons) == 0 && len(state.Crons) == 0 {
		// Nothing configured and nothing stale to clean up: a factory that has never used crons
		// must not grow a state file per tick.
		return
	}
	if state.Crons == nil {
		state.Crons = make(map[string]cronRecord)
	}
	pruneCronOrphans(state, dispatchCfg.Crons)

	for _, cron := range dispatchCfg.Crons {
		rec := state.Crons[cron.Name]
		rec.LastCheckAt = now

		every, err := config.ParseCompactDuration(cron.Every)
		if err != nil {
			// Unreachable from a loaded config — validateCrons owns the grammar — but this pass is
			// also driven directly, and a cadence that cannot be parsed must be reported rather
			// than treated as never-due. Silence is the one outcome a schedule may never produce.
			//
			// Gated on the same backoff as every other failure, passing a zero cadence so the bound
			// falls back to the flat hour: the parse will fail identically next tick, and a
			// complaint reprinted every 300s until someone notices is the unbounded-repeat shape
			// the rest of this pass is built to avoid.
			if rec.ConsecutiveFailures > 0 &&
				now.Before(rec.LastAttemptAt.Add(cronRetryBackoff(dispatchCfg.IntervalSecs, rec.ConsecutiveFailures, 0))) {
				state.Crons[cron.Name] = rec
				continue
			}
			detail := fmt.Sprintf("cron %q has an unusable every %q: %v", cron.Name, cron.Every, err)
			recordCronFailure(&rec, now, detail)
			fmt.Fprintf(cmd.ErrOrStderr(), "cron %s failed: %s\n", cron.Name, detail)
			stats.errors++
			state.Crons[cron.Name] = rec
			continue
		}

		// Due predicate. A zero LastFiredAt — never fired, or state lost — is due now: at-least-once
		// beats never, and the worst case is ONE early fire, capped by the overlap gate below.
		if !rec.LastFiredAt.IsZero() && now.Before(rec.LastFiredAt.Add(every)) {
			state.Crons[cron.Name] = rec
			continue // not due prints nothing; a per-tick line per schedule would drown the log
		}

		// The backoff gate is evaluated independently of the due predicate, and must be: a
		// schedule that has never fired successfully has a zero LastFiredAt and is therefore
		// permanently due, so this is the only thing standing between a broken one and a retry on
		// every single tick.
		if rec.ConsecutiveFailures > 0 &&
			now.Before(rec.LastAttemptAt.Add(cronRetryBackoff(dispatchCfg.IntervalSecs, rec.ConsecutiveFailures, every))) {
			state.Crons[cron.Name] = rec
			continue
		}

		sessionID := session.SessionName(cron.Agent)
		agentLive, probeErr := t.HasSession(sessionID)
		if probeErr != nil {
			// Fail closed (S-1, commit 9199d07c). A probe fault that defaulted to not-running would
			// fire --reset at a possibly-live agent, force-stopping it and wiping its runtime
			// state. A schedule that waits one tick loses nothing by comparison.
			agentLive = true
		}
		if targetState := dispatchTargetState(root, cron.Agent, agentLive); targetState != targetStateFree {
			// LastFiredAt is deliberately untouched here: the schedule stays due and re-evaluates
			// next tick, so a busy agent defers the fire rather than consuming the interval.
			rec.LastOutcome = cronOutcomeSkippedBusy
			switch {
			case targetState == targetStateHalted:
				// Halted is a latch an operator must clear, not a deferral that resolves itself,
				// so it takes the distinctly-named stall shape and counts as an error — the same
				// discipline stallHaltedTarget applies on the item path.
				rec.LastOutcome = cronOutcomeError
				rec.LastDetail = fmt.Sprintf(haltedStallReason, cron.Agent, cron.Agent)
				fmt.Fprintf(cmd.ErrOrStderr(), "stall cron %s: %s\n", cron.Name, rec.LastDetail)
				stats.errors++
			case targetState == targetStateBusy && probeErr != nil:
				// Plain busy is the ONLY state inferred from the forced agentLive above; halted,
				// recovering and dark are read from disk and hold whatever the probe did. So the
				// probe fault earns the explanation only when nothing more specific is known —
				// otherwise it would mask the more actionable line.
				rec.LastDetail = fmt.Sprintf("agent %s liveness is unreadable, treated as busy: %v", cron.Agent, probeErr)
				fmt.Fprintf(cmd.ErrOrStderr(), "skip cron %s: %s\n", cron.Name, rec.LastDetail)
				stats.skipped++
			default:
				rec.LastDetail = fmt.Sprintf("agent %s is busy%s", cron.Agent, busySuffix(targetState))
				fmt.Fprintf(cmd.OutOrStdout(), "skip cron %s: %s\n", cron.Name, rec.LastDetail)
				stats.skipped++
			}
			state.Crons[cron.Name] = rec
			continue
		}

		// Fire-time backstop (N4/N5). Phase 2 validates a schedule when it is WRITTEN; this arm
		// re-runs the same cross-checks against the tree as it is NOW, because an agent
		// uninstalled or a formula edited since would otherwise hard-error inside sling on every
		// fire forever. A one-element slice turns checkCronRefs' reject-everything return into the
		// per-schedule downgrade cron_check.go:70-74 promised this caller.
		if err := checkCronRefs([]config.CronSchedule{cron}, agentsCfg, modelsCfg, root); err != nil {
			recordCronFailure(&rec, now, err.Error())
			fmt.Fprintf(cmd.ErrOrStderr(), "cron %s failed: %v\n", cron.Name, err)
			stats.errors++
			state.Crons[cron.Name] = rec
			continue
		}

		if dispatchDryRun {
			fmt.Fprintf(cmd.OutOrStdout(), "would fire cron %s: sling %s\n", cron.Name, cron.Agent)
			stats.dispatched++
			state.Crons[cron.Name] = rec
			continue
		}

		if _, err := cronSling(root, buildCronSlingArgs(cron, dispatchCfg.NotifyOnComplete)); err != nil {
			recordCronFailure(&rec, now, err.Error())
			fmt.Fprintf(cmd.ErrOrStderr(), "cron %s failed: %v\n", cron.Name, err)
			stats.errors++
			state.Crons[cron.Name] = rec
			continue
		}

		rec.LastFiredAt = now
		rec.LastAttemptAt = now
		rec.LastOutcome = cronOutcomeFired
		rec.LastDetail = ""
		rec.ConsecutiveFailures = 0
		state.Crons[cron.Name] = rec
		fmt.Fprintf(cmd.OutOrStdout(), "fire cron %s: sling %s\n", cron.Name, cron.Agent)
		stats.dispatched++
	}

	if dispatchDryRun {
		return // --dry-run reports what would happen and commits nothing (item-path parity)
	}
	// Saved here, still inside the cycle lock, rather than in runDispatch's tail: everything after
	// this point can abort on GitHub, and a fire that already spawned a sling must not be
	// forgotten and repeated on the next tick.
	if err := saveCronState(root, state); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: saving cron state: %v\n", err)
		stats.errors++
	}
}

func (w *workflowCtx) run() {
	// Opened first: every stall after this point mails through the tick's store.
	store, err := newIssueStore(w.root, dispatchStoreActor)
	if err != nil {
		w.stall("workflow %q cannot open issue store: %v", w.wf.Label, err)
		return
	}
	w.store = store

	phase, ambiguous := workflowCursor(w.item, w.wf.Phases)
	if ambiguous {
		w.stall("workflow %q has an ambiguous cursor (multiple phase labels present)", w.wf.Label)
		return
	}

	if phase == "" {
		w.bootstrap()
		return
	}

	m, ok := phaseMapping(w.dispatchCfg.Mappings, phase)
	if !ok {
		// CRITICAL-2 runtime guard (belt-and-suspenders for the Phase-1 validator).
		w.stall("workflow %q phase %q resolves to no agent", w.wf.Label, phase)
		return
	}

	entry := w.state.Dispatched[w.itemKey] // zero value if absent ⇒ lost-record self-heal
	outcome, reason := evaluatePhase(w.ctx, w.store, w.repo, w.item, w.source, entry, w.dispatchCfg.Mappings, w.wf, phase, w.stats.onIntervals, w.phaseNeedsPR)
	switch outcome {
	case phaseStall:
		w.stall("workflow %q %s", w.wf.Label, reason)
	case phaseRetry:
		// A transient gh error proves nothing about a stall, so a stored one stays. The line keeps a held
		// item from looking like one that is about to advance (#755).
		fmt.Fprintf(w.cmd.ErrOrStderr(), "hold %s: workflow %q phase %q: %s\n", w.itemKey, w.wf.Label, phase, reason)
		w.stats.skipped++
	case phaseAdvance:
		if nextPhaseLabel(w.wf.Phases, phase) == "" {
			w.terminal(phase, func() error {
				return sendWorkflowCompleteMail(w.ctx, w.store, w.root, w.dispatchCfg.NotifyOnComplete, w.wf.Label, w.itemKey)
			})
		} else {
			w.advance(phase)
		}
	case phaseBranchDelivered:
		w.terminal(phase, w.branchDeliveredNotice(phase))
	case phaseIncomplete:
		w.resling(phase, m.Agent, entry)
	}
}

// bootstrap: no phase label yet ⇒ add phases[0] (keep agentic + the workflow
// label, C-8), then sling phases[0]'s agent if available (AC-3).
func (w *workflowCtx) bootstrap() {
	first := w.wf.Phases[0]
	m, ok := phaseMapping(w.dispatchCfg.Mappings, first)
	if !ok {
		w.stall("workflow %q phase %q resolves to no agent", w.wf.Label, first)
		return
	}
	if dispatchDryRun {
		fmt.Fprintf(w.cmd.OutOrStdout(), "would bootstrap %s: workflow %q add %q, sling %s\n", w.itemKey, w.wf.Label, first, m.Agent)
		w.stats.dispatched++
		return
	}
	// Add the first phase label; remove nothing — agentic + the workflow label
	// persist to the end of the pipeline (C-8). The label is the cursor, so it is
	// set even if the agent is momentarily busy (the next cycle re-slings via it).
	if err := editItemLabels(w.repo, w.item.Number, w.source, []string{first}, nil); err != nil {
		w.stall("workflow %q bootstrap label edit failed: %v", w.wf.Label, err)
		return
	}
	if w.agentBusy(m.Agent) {
		fmt.Fprintf(w.cmd.OutOrStdout(), "bootstrap %s: workflow %q added %q; agent %s busy, deferring sling\n", w.itemKey, w.wf.Label, first, m.Agent)
		w.stats.skipped++
		return
	}
	if err := w.slingPhase(first, m.Agent, 0); err != nil {
		w.slingFailed(err, dispatchEntry{Agent: m.Agent, ItemURL: w.item.URL, Source: w.source, Workflow: w.wf.Label, Phase: first})
		return
	}
	fmt.Fprintf(w.cmd.OutOrStdout(), "bootstrap %s: workflow %q phase %q slung to %s\n", w.itemKey, w.wf.Label, first, m.Agent)
	w.stats.dispatched++
}

// advance: current phase complete ⇒ remove current + add next in ONE edit (W-8),
// then sling next's agent if available (busy ⇒ defer, non-blocking). The old
// phase's record is dropped (PhaseInstanceID cleared / Attempts reset by the fresh
// sling record).
func (w *workflowCtx) advance(phase string) {
	next := nextPhaseLabel(w.wf.Phases, phase)
	m, ok := phaseMapping(w.dispatchCfg.Mappings, next)
	if !ok {
		w.stall("workflow %q next phase %q resolves to no agent", w.wf.Label, next)
		return
	}
	if dispatchDryRun {
		fmt.Fprintf(w.cmd.OutOrStdout(), "would advance %s: workflow %q %q→%q\n", w.itemKey, w.wf.Label, phase, next)
		w.stats.dispatched++
		return
	}
	// Crash-safety (#413 CRIT-1, ORDER MATTERS): make the stale-record deletion durable
	// BEFORE the irreversible label swap. editItemLabels moves the GitHub cursor to the
	// next phase; a crash after it but before the end-of-cycle save (line ~285) would
	// leave evaluatePhase reading the NEW cursor while state still holds the OLD,
	// complete instance — a silent phase skip (paired with evaluatePhase's entry.Phase
	// guard). The old phase record is stale post-advance, so delete + persist, then edit.
	delete(w.state.Dispatched, w.itemKey)
	if err := saveDispatchState(w.root, w.state); err != nil {
		w.stall("workflow %q advance state save failed: %v", w.wf.Label, err)
		return
	}
	if err := editItemLabels(w.repo, w.item.Number, w.source, []string{next}, []string{phase}); err != nil {
		w.stall("workflow %q advance label edit failed: %v", w.wf.Label, err)
		return
	}
	if w.agentBusy(m.Agent) {
		fmt.Fprintf(w.cmd.OutOrStdout(), "advance %s: workflow %q now %q; agent %s busy, deferring sling\n", w.itemKey, w.wf.Label, next, m.Agent)
		w.stats.skipped++
		return
	}
	if err := w.slingPhase(next, m.Agent, 0); err != nil {
		if errors.Is(err, errResolvePhaseInput) {
			// Gate↔sling race: the linked-PR count changed between the handoff gate
			// and the sling. Stall immediately (W-7) rather than the bare return that
			// would defer to the resling self-heal and burn attempts (ROUND-2 P-3).
			w.stall("workflow %q %q→%q %v", w.wf.Label, phase, next, err)
			return
		}
		w.slingFailed(err, dispatchEntry{Agent: m.Agent, ItemURL: w.item.URL, Source: w.source, Workflow: w.wf.Label, Phase: next})
		return
	}
	fmt.Fprintf(w.cmd.OutOrStdout(), "advance %s: workflow %q %q→%q slung to %s\n", w.itemKey, w.wf.Label, phase, next, m.Agent)
	w.stats.dispatched++
}

// terminal: the workflow ends at phase ⇒ fire ONE workflow-complete notify (LOW-3, distinct
// from per-phase WORK_DONE), drop the correlation record, and remove the phase label AND
// agentic in ONE edit (C-8). The workflow label is left in place; the item drops out of the
// trigger-label query because agentic is gone. notify is the only part that differs between a
// last phase and a branch-delivered finish, so the crash-safe order below exists once.
func (w *workflowCtx) terminal(phase string, notify func() error) {
	if dispatchDryRun {
		fmt.Fprintf(w.cmd.OutOrStdout(), "would complete %s: workflow %q remove %q + %q\n", w.itemKey, w.wf.Label, phase, w.dispatchCfg.TriggerLabel)
		w.stats.dispatched++
		return
	}
	// The mail goes before anything irreversible: once agentic is removed no later tick sees
	// the item, so a failed send would be the operator's lost merge cue. A failed send changes
	// nothing and the next tick re-enters terminal(); a crash or failed save after a sent mail
	// re-sends it, a duplicate cue rather than a lost one.
	if err := notify(); err != nil {
		w.stall("workflow %q completion mail failed: %v", w.wf.Label, err)
		return
	}
	// Crash-safety (#413 CRIT-1, ORDER MATTERS): make the record deletion durable BEFORE
	// the irreversible label edit. editItemLabels removes the agentic trigger label, so a
	// crash after it but before the end-of-cycle save (line ~285) would strand a
	// Workflow!="" cursor that pruneDispatchState exempts from the 24h prune — an orphan
	// with no cleanup path. Mirror the advance() ordering: delete + persist, then edit.
	delete(w.state.Dispatched, w.itemKey)
	if err := saveDispatchState(w.root, w.state); err != nil {
		w.stall("workflow %q terminal state save failed: %v", w.wf.Label, err)
		return
	}
	if err := editItemLabels(w.repo, w.item.Number, w.source, nil, []string{phase, w.dispatchCfg.TriggerLabel}); err != nil {
		w.stall("workflow %q terminal label edit failed: %v", w.wf.Label, err)
		return
	}
	fmt.Fprintf(w.cmd.OutOrStdout(), "complete %s: workflow %q finished (removed %q + %q)\n", w.itemKey, w.wf.Label, phase, w.dispatchCfg.TriggerLabel)
	w.stats.dispatched++
}

// branchDeliveredNotice records the workflow event only after the mail is sent, so a dry run or a
// failed send leaves no event behind. A refused event never fails the finish: workflow labels and
// phase names may hold whitespace the events writer rejects, and the mail is the operator's cue.
func (w *workflowCtx) branchDeliveredNotice(phase string) func() error {
	notRun := w.wf.Phases[phaseIndex(w.wf.Phases, phase)+1:]
	return func() error {
		if err := sendBranchDeliveredMail(w.ctx, w.store, w.root, w.dispatchCfg.NotifyOnComplete, w.wf.Label, w.itemKey, phase, notRun); err != nil {
			return err
		}
		if err := appendRemoteonlyEvent(w.root, remoteonlyEventWorkflow, w.itemKey, w.wf.Label, phase, strings.Join(notRun, ",")); err != nil {
			fmt.Fprintf(w.cmd.ErrOrStderr(), "warning: %s: remote-only workflow event not recorded: %v\n", w.itemKey, err)
		}
		return nil
	}
}

// emptyIDReslingFloor is the minimum interval before an empty-PhaseInstanceID
// (capture-miss) record may re-sling (issue #461). It bounds the RC#1 burst — a
// capture miss must not burn maxWorkflowAttempts in seconds — while staying well
// under the full RetryAfterSecs window so a genuinely-lost record still self-heals
// promptly. A tenth of RetryAfterSecs, floored at a small absolute minimum so an
// unset/zero RetryAfterSecs still gates.
func emptyIDReslingFloor(retryAfterSecs int) time.Duration {
	const minFloor = 30 * time.Second
	if floor := time.Duration(retryAfterSecs) * time.Second / 10; floor > minFloor {
		return floor
	}
	return minFloor
}

// resling: current phase NOT complete and agent idle ⇒ clear the record and
// re-sling the SAME phase with Attempts++ (#413 CRIT-2: completion keys to the NEW
// instance, never the previous one). Bounded by two retry gates — the full
// RetryAfterSecs window for a captured (non-empty PhaseInstanceID) record, and the
// shorter emptyIDReslingFloor for the empty-PhaseInstanceID capture-miss case — plus
// the attempt ceiling (W-7); on exceed, a distinctly-named detectable stall. A
// gate↔sling resolve race (errResolvePhaseInput) stalls immediately, like advance().
func (w *workflowCtx) resling(phase, agent string, entry dispatchEntry) {
	if w.agentBusy(agent) {
		w.skipBusy(agent) // non-blocking (C-13/AC-5)
		return
	}
	// Time-gate like the non-workflow retry window, measured from this phase's
	// dispatch; a refused sling backs off like the non-workflow refusal instead.
	if entry.RefusalClass != "" {
		if refusalBackoffPending(entry, w.dispatchCfg.IntervalSecs) {
			w.stats.skipped++
			return
		}
	} else if entry.PhaseInstanceID != "" {
		retryAfter := time.Duration(w.dispatchCfg.RetryAfterSecs) * time.Second
		if time.Since(entry.PhaseDispatchedAt) < retryAfter {
			w.stats.skipped++
			return
		}
	} else if time.Since(entry.PhaseDispatchedAt) < emptyIDReslingFloor(w.dispatchCfg.RetryAfterSecs) {
		// Empty PhaseInstanceID (capture miss): gate on emptyIDReslingFloor. A zero/lost
		// record (PhaseDispatchedAt is the zero time) has effectively-infinite elapsed
		// time, so it still re-slings immediately.
		w.stats.skipped++
		return
	}
	if entry.Attempts >= maxWorkflowAttempts {
		w.stall("workflow %q phase %q exceeded the re-sling ceiling (%d attempts)", w.wf.Label, phase, entry.Attempts)
		return
	}
	if dispatchDryRun {
		fmt.Fprintf(w.cmd.OutOrStdout(), "would re-sling %s: workflow %q phase %q (attempt %d)\n", w.itemKey, w.wf.Label, phase, entry.Attempts+1)
		w.stats.dispatched++
		return
	}
	delete(w.state.Dispatched, w.itemKey)
	if err := w.slingPhase(phase, agent, entry.Attempts+1); err != nil {
		if errors.Is(err, errResolvePhaseInput) {
			// Gate↔sling race: the linked-PR count changed between the handoff gate and
			// the sling. Stall immediately (W-7), exactly as advance() does — a resolve
			// race is not a real attempt, so it must NOT be restored and counted toward
			// the ceiling (ROUND-2 P-3). The record stays deleted, mirroring advance().
			w.stall("workflow %q phase %q %v", w.wf.Label, phase, err)
			return
		}
		var refused *slingRefusedError
		if errors.As(err, &refused) {
			// A refused sling ran nothing, so it is not an attempt toward the ceiling (D42); the prior
			// record comes back carrying the refusal so the backoff above holds it. A lost or stale record
			// names no run of this phase, so the refusal is recorded against a fresh one.
			if entry.Phase != phase {
				entry = dispatchEntry{Agent: agent, ItemURL: w.item.URL, Source: w.source, Workflow: w.wf.Label, Phase: phase}
			}
			w.slingFailed(err, entry)
			return
		}
		// Restore the correlation record with this attempt COUNTED. slingPhase only writes
		// a record on success, so without this the failed sling leaves no entry and next
		// cycle reads Attempts == 0 — the 0→delete→fail→0 loop that never lets the
		// maxWorkflowAttempts (W-7) ceiling fire. Preserve the prior PhaseInstanceID /
		// PhaseDispatchedAt so evaluatePhase still re-slings (never advances) and the
		// retry-window gate stays anchored to the original dispatch.
		entry.Attempts++
		w.state.Dispatched[w.itemKey] = entry
		fmt.Fprintf(w.cmd.ErrOrStderr(), "dispatch %s failed: %v\n", w.itemKey, err)
		w.stats.errors++
		return
	}
	fmt.Fprintf(w.cmd.OutOrStdout(), "re-sling %s: workflow %q phase %q (attempt %d) slung to %s\n", w.itemKey, w.wf.Label, phase, entry.Attempts+1, agent)
	w.stats.dispatched++
}

// errResolvePhaseInput tags a slingPhase failure that originated in
// resolvePhaseInputURL — the narrow gate↔sling race where the linked-PR count
// changed from 1 to 0/>1 between the handoff gate and the sling. Both slingPhase
// callers that can hit it — advance() and resling() — detect it (errors.Is) and route
// it to an immediate w.stall (a clean, detectable stall) instead of burning attempts
// to the ceiling (ROUND-2 P-3).
var errResolvePhaseInput = errors.New("resolve phase input URL")

// resolvePhaseInputURL returns the URL to hand the phase agent as its input.
// For a PR-consuming phase of an ISSUE-started workflow it resolves the linked PR
// and returns https://github.com/<repo>/pull/<N>. Otherwise it returns w.item.URL
// unchanged (issue-source phases, and the whole w.source=="pr" path — AC-5).
// 0 or >1 linked PRs (or a gh error) => error => caller stalls/logs (never a silent advance).
func (w *workflowCtx) resolvePhaseInputURL(phase string) (string, error) {
	if w.source != "issue" || !phaseConsumesPR(w.dispatchCfg.Mappings, phase) {
		return w.item.URL, nil
	}
	pr, count, err := resolveLinkedPR(w.repo, w.item, w.source)
	if err != nil {
		return "", fmt.Errorf("resolve linked PR for issue %d (phase %q): %w", w.item.Number, phase, err)
	}
	if count != 1 {
		return "", fmt.Errorf("issue→pr handoff at phase %q resolved %d linked PRs (want exactly 1)", phase, count)
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", w.repo, pr), nil
}

// slingPhase slings phase's agent, captures the FRESH instance ID (stdout fallback
// — the dispatcher cannot compute the worktree dir sling reassigns to, so
// captureInstanceID's stdout parse is the real path), and writes the correlation
// record. dispatchedAt is stamped BEFORE the sling so the just-created epic passes
// captureInstanceID's freshness gate (HIGH-3).
func (w *workflowCtx) slingPhase(phase, agent string, attempts int) error {
	dispatchedAt := time.Now().UTC()
	inputURL, err := w.resolvePhaseInputURL(phase)
	if err != nil {
		return fmt.Errorf("%w for %q: %w", errResolvePhaseInput, phase, err)
	}
	// Workflow phases carry no per-mapping model today (model threading is scoped to
	// the non-workflow dispatch path); pass "" so the phase agent stays on its default.
	stdout, err := dispatchItem(w.root, agent, inputURL, w.dispatchCfg.NotifyOnComplete, "")
	if err != nil {
		if class := parseSlingRefusal(stdout); class != "" {
			return &slingRefusedError{Class: class, Err: err}
		}
		return err
	}
	id := captureInstanceID(w.ctx, w.store, config.AgentDir(w.root, agent), stdout, dispatchedAt)
	w.state.Dispatched[w.itemKey] = dispatchEntry{
		Agent:             agent,
		DispatchedAt:      dispatchedAt,
		ItemURL:           w.item.URL,
		Source:            w.source,
		Workflow:          w.wf.Label,
		Phase:             phase,
		PhaseInstanceID:   id,
		PhaseDispatchedAt: dispatchedAt,
		Attempts:          attempts,
	}
	return nil
}

// slingRefusedError is a slingPhase failure whose sling printed the admission refusal marker.
type slingRefusedError struct {
	Class string
	Err   error
}

func (e *slingRefusedError) Error() string { return fmt.Sprintf("refused (%s): %v", e.Class, e.Err) }
func (e *slingRefusedError) Unwrap() error { return e.Err }

// slingFailed counts a failed phase sling. A refusal is recorded on base, because slingPhase writes a
// record only on success and without one the next cycle would re-sling at tick speed.
func (w *workflowCtx) slingFailed(err error, base dispatchEntry) {
	var refused *slingRefusedError
	if errors.As(err, &refused) {
		w.state.Dispatched[w.itemKey] = base.refused(refused.Class, time.Now().UTC())
	}
	fmt.Fprintf(w.cmd.ErrOrStderr(), "dispatch %s failed: %v\n", w.itemKey, err)
	w.stats.errors++
}

// loadDispatchState reads .runtime/dispatch-state.json.
// Returns an empty state with initialized map if the file doesn't exist.
func loadDispatchState(root string) dispatchState {
	path := filepath.Join(root, ".runtime", "dispatch-state.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return dispatchState{Dispatched: make(map[string]dispatchEntry)}
	}
	var state dispatchState
	if err := json.Unmarshal(data, &state); err != nil {
		return dispatchState{Dispatched: make(map[string]dispatchEntry)}
	}
	if state.Dispatched == nil {
		state.Dispatched = make(map[string]dispatchEntry)
	}
	return state
}

// saveDispatchState writes .runtime/dispatch-state.json atomically via temp file + rename.
func saveDispatchState(root string, state *dispatchState) error {
	runtimeDir := filepath.Join(root, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return fmt.Errorf("creating .runtime directory: %w", err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling dispatch state: %w", err)
	}
	data = append(data, '\n')
	tmp := filepath.Join(runtimeDir, ".dispatch-state.json.tmp")
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return fmt.Errorf("writing temp dispatch state: %w", err)
	}
	return os.Rename(tmp, filepath.Join(runtimeDir, "dispatch-state.json"))
}

// pruneDispatchState removes non-workflow entries older than 24 hours. Workflow
// correlation records (Workflow != "") are KEPT regardless of age while their
// pipeline is active (issue #378 Gap 6): a long pipeline must not lose its
// instance-ID pointer to the 24h cutoff. If such a record is ever lost anyway, the
// live GitHub phase label self-heals to a re-sling of the current phase (never an
// advance) — the engine never infers "must be done" from a missing record. The
// terminal branch deletes the record when the pipeline finishes, so kept records
// reflect only still-active pipelines. Non-workflow entries prune EXACTLY as
// before (C-10).
func pruneDispatchState(state *dispatchState) {
	cutoff := time.Now().Add(-24 * time.Hour)
	for key, entry := range state.Dispatched {
		if entry.Workflow != "" {
			continue // active pipeline: label-as-cursor is the backstop, never prune mid-flight
		}
		// A refusal ages on its latest refusal, or prune would end its backoff while it is still refused.
		last := entry.DispatchedAt
		if entry.RefusalClass != "" {
			last = entry.RefusedAt
		}
		if last.Before(cutoff) {
			delete(state.Dispatched, key)
		}
	}
}

// loadCronState reads .runtime/dispatch-crons.json.
// Returns an empty state with initialized map if the file doesn't exist.
func loadCronState(root string) cronState {
	path := filepath.Join(root, ".runtime", "dispatch-crons.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return cronState{Crons: make(map[string]cronRecord)}
	}
	var state cronState
	if err := json.Unmarshal(data, &state); err != nil {
		return cronState{Crons: make(map[string]cronRecord)}
	}
	if state.Crons == nil {
		state.Crons = make(map[string]cronRecord)
	}
	return state
}

// saveCronState writes .runtime/dispatch-crons.json atomically via temp file + rename.
func saveCronState(root string, state *cronState) error {
	runtimeDir := filepath.Join(root, ".runtime")
	if err := os.MkdirAll(runtimeDir, 0o755); err != nil {
		return fmt.Errorf("creating .runtime directory: %w", err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return fmt.Errorf("marshaling cron state: %w", err)
	}
	data = append(data, '\n')
	tmp := filepath.Join(runtimeDir, ".dispatch-crons.json.tmp")
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return fmt.Errorf("writing temp cron state: %w", err)
	}
	return os.Rename(tmp, filepath.Join(runtimeDir, "dispatch-crons.json"))
}

// pruneCronOrphans drops records for schedules the operator has removed or renamed. Config is
// truth: a deleted schedule leaves no status trace, and a renamed one fires fresh rather than
// inheriting a stranger's cadence.
//
// This is a config-diff and shares nothing with pruneDispatchState's 24h cutoff — which is exactly
// why cron timing lives in its own file. An age-based rule here would delete precisely the records
// a long cadence depends on.
func pruneCronOrphans(state *cronState, crons []config.CronSchedule) {
	configured := make(map[string]struct{}, len(crons))
	for _, cron := range crons {
		configured[cron.Name] = struct{}{}
	}
	for name := range state.Crons {
		if _, ok := configured[name]; !ok {
			delete(state.Crons, name)
		}
	}
}

// dispatchCycleStats tracks per-cycle dispatch outcomes for the summary line.
type dispatchCycleStats struct {
	start      time.Time
	queried    int
	dispatched int
	skipped    int
	errors     int

	// Not part of the summary line: carried on the stats because they are already threaded to
	// every workflow item, and read once so every item in the tick is judged against one clock.
	onIntervals []remoteonlyInterval
}

func (s *dispatchCycleStats) String() string {
	return fmt.Sprintf("[%s] dispatch cycle complete: queried=%d dispatched=%d skipped=%d errors=%d elapsed=%s",
		s.start.Format("2006-01-02 15:04:05"),
		s.queried, s.dispatched, s.skipped, s.errors,
		time.Since(s.start).Round(time.Millisecond))
}

// dispatchSessionName is sourced from the single naming authority so the literal
// lives in exactly one place (session.SessionName). In production it is
// "af-dispatch", matching the config.reservedNames reservation.
var dispatchSessionName = session.DispatchSessionName()

func runDispatchStart(cmd *cobra.Command, args []string) error {
	wd, err := getWd()
	if err != nil {
		return err
	}
	root, err := resolveInvokerRoot(wd)
	if err != nil {
		return err
	}

	fmt.Fprintf(cmd.OutOrStdout(), "factory: %s\n", root)

	t := newCmdTmux()
	if running, _ := t.HasSession(dispatchSessionName); running {
		return fmt.Errorf("dispatcher is already running (session: %s)", dispatchSessionName)
	}

	dispatchCfg, err := config.LoadDispatchConfig(root)
	if err != nil {
		return fmt.Errorf("loading dispatch config: %w", err)
	}

	interval := resolveDispatchInterval(dispatchStartInterval, dispatchCfg.IntervalSecs)
	return launchDispatchSession(cmd, root, t, interval)
}

// launchDispatchSession creates the dispatcher tmux session and sends the loop
// command — the shared launch core for the strict CLI path (runDispatchStart)
// and the lenient af-up path (startDispatch). All tmux side-effects route
// through the injected t so tests stay hermetic.
func launchDispatchSession(cmd *cobra.Command, root string, t cmdTmux, interval int) error {
	// Ensure .runtime/ exists so tee -a .runtime/dispatch.log works on first run
	if err := os.MkdirAll(filepath.Join(root, ".runtime"), 0o755); err != nil {
		return fmt.Errorf("creating .runtime directory: %w", err)
	}

	afBin, err := os.Executable()
	if err != nil {
		afBin = "af"
	}

	loopCmd := buildDispatchLoopCmd(afBin, root, interval)

	if err := t.NewSession(dispatchSessionName, root); err != nil {
		return fmt.Errorf("creating tmux session: %w", err)
	}

	if err := t.SetEnvironment(dispatchSessionName, "AF_ROOT", root); err != nil {
		_ = unguardedTmux(t).KillSession(dispatchSessionName) //af:teardown:restorative
		return fmt.Errorf("recording factory root on %s: %w", dispatchSessionName, err)
	}

	if err := t.SendKeys(dispatchSessionName, loopCmd); err != nil {
		return fmt.Errorf("sending loop command: %w", err)
	}

	fmt.Fprintf(cmd.OutOrStdout(), "Dispatcher started (session: %s, interval: %ds)\n", dispatchSessionName, interval)
	return nil
}

// startDispatch starts the dispatcher if not already running, for the af-up
// startup path. An already-running dispatcher is a benign no-op (distinct from
// runDispatchStart's strict CLI error). An absent or unfilled dispatch.json
// skips with a friendly message naming what is missing; any other config error
// (unreadable file, malformed JSON, invalid values) is surfaced as a warning. A
// config whose cycles will fail (an unknown agent, an unreadable agents.json)
// still launches, with a warning.
// All config outcomes return nil, but a real launch failure from
// launchDispatchSession (.runtime creation, tmux new-session, send-keys) IS
// returned: the af-up call site folds it into allOK (warn + non-zero exit)
// rather than aborting, so a dispatcher failure still never aborts af up
// mid-flight. The caller passes its own injected cmdTmux.
func startDispatch(cmd *cobra.Command, root string, t cmdTmux) error {
	if running, _ := t.HasSession(dispatchSessionName); running {
		fmt.Fprintf(cmd.OutOrStdout(), "Dispatcher already running (session: %s)\n", dispatchSessionName)
		return nil
	}

	cfg, err := config.LoadDispatchConfig(root)
	if errors.Is(err, config.ErrNotFound) {
		fmt.Fprintf(cmd.OutOrStdout(), "skipping dispatch (dispatch.json not configured)\n")
		return nil
	}
	if errors.Is(err, config.ErrMissingField) {
		fmt.Fprintf(cmd.OutOrStdout(), "skipping dispatch (dispatch.json not configured: %v)\n", err)
		return nil
	}
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: skipping dispatch: %v\n", err)
		return nil
	}

	if err := dispatchCyclePreflight(root, cfg); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: dispatch cycles will fail until this is fixed: %v\n", err)
	}

	interval := resolveDispatchInterval(dispatchStartInterval, cfg.IntervalSecs)
	return launchDispatchSession(cmd, root, t, interval)
}

// dispatchCyclePreflight runs the agents cross-check each cycle runs, so af up reports a config
// that will fail every cycle instead of starting a dispatcher that fails silently in its pane.
func dispatchCyclePreflight(root string, cfg *config.DispatchConfig) error {
	agents, err := config.LoadAgentConfig(config.AgentsConfigPath(root))
	if err != nil {
		return err
	}
	return config.ValidateDispatchConfig(cfg, agents, nil)
}

func runDispatchStop(cmd *cobra.Command, args []string) error {
	// K7 (#541): stopping the dispatcher is a factory-wide teardown action; refuse
	// it in agent context before touching tmux. Operator context returns nil.
	if err := requireOperatorTeardown("af dispatch stop"); err != nil {
		return err
	}

	wd, err := getWd()
	if err != nil {
		return err
	}
	root, err := resolveInvokerRoot(wd)
	if err != nil {
		return err
	}
	var stopped, skipped []string
	defer func() { appendTeardownRecord(teardownRecord{Root: root, Stopped: stopped, Skipped: skipped}) }()

	t := newCmdTmux()
	present, err := checkSessionOwner(cmd.ErrOrStderr(), t, dispatchSessionName, root)
	if err != nil {
		var foreign *session.ForeignSessionError
		if errors.As(err, &foreign) {
			skipped = append(skipped, skippedSession(foreign))
		}
		return fmt.Errorf("%w; not stopped", err)
	}
	if !present {
		return fmt.Errorf("dispatcher is not running")
	}

	if err := t.KillSession(dispatchSessionName); err != nil { //af:teardown:dispatch
		return fmt.Errorf("killing tmux session: %w", err)
	}
	stopped = append(stopped, dispatchSessionName)

	fmt.Fprintf(cmd.OutOrStdout(), "Dispatcher stopped\n")
	return nil
}

func runDispatchStatus(cmd *cobra.Command, args []string) error {
	// Read --json first so the early infra-failure paths can honor the documented
	// "always exit 0, branch on .state" contract (the human path keeps its non-zero exit).
	jsonOut, _ := cmd.Flags().GetBool("json")
	wd, err := getWd()
	if err != nil {
		if jsonOut {
			return emitDispatchStatusError(cmd, err)
		}
		return err
	}
	root, err := resolveInvokerRoot(wd)
	if err != nil {
		// A factory-root mismatch must not break the --json always-exit-0 contract:
		// downgrade it to a stderr warning and proceed on the cwd-resolved root. A
		// not-found error still propagates through the existing envelope path.
		if r, downgraded := downgradeRootMismatch(err); downgraded {
			root = r
		} else if jsonOut {
			return emitDispatchStatusError(cmd, err)
		} else {
			return err
		}
	}

	t := newCmdTmux()
	running, _ := t.HasSession(dispatchSessionName)

	state := loadDispatchState(root)

	// Schedules are DECLARED in the config, not in the dispatch state, so the status path has to
	// read it (issue #610 N11). ANY load error — absent, unreadable, unparseable, or failing
	// LoadDispatchConfig's own validation — degrades to "no schedules to show" rather than
	// aborting: a half-edited dispatch.json must not take `af dispatch status` down with it, and
	// this command is the surface an operator reaches for to diagnose exactly that.
	var crons []config.CronSchedule
	if cfg, err := config.LoadDispatchConfig(root); err == nil {
		crons = cfg.Crons
	}

	// Build agent session state map
	agentState := make(map[string]bool)
	for _, entry := range state.Dispatched {
		if _, checked := agentState[entry.Agent]; !checked {
			agentRunning, _ := t.HasSession(session.SessionName(entry.Agent))
			agentState[entry.Agent] = agentRunning
		}
	}
	// Cron agents need the same probe: the loop above walks dispatched ITEMS only, and a map read
	// of a missing key yields false — so a schedule whose agent has never been sent a GitHub item
	// would report agent_running:false while its session was up. The `checked` guard keeps the
	// cheap-offline-read contract below intact: one probe per DISTINCT agent, and none at all on a
	// factory with no crons.
	for _, cron := range crons {
		if _, checked := agentState[cron.Agent]; !checked {
			agentRunning, _ := t.HasSession(session.SessionName(cron.Agent))
			agentState[cron.Agent] = agentRunning
		}
	}

	// Real per-phase completion (issue #378 K9): read the recorded instance epic through
	// the store seam and apply the Phase-2 instanceComplete() predicate (terminal AND
	// CloseReasonFormulaComplete) — NOT session absence. Keyed by the dispatch-state map
	// key (<repo>#<n>), which both renderers already iterate. Opened ONCE here (mirroring
	// the agentState precompute) so the renderers stay pure/testable. A store-open or
	// per-instance read failure degrades gracefully to "no completion info" — the status
	// command must stay a cheap, offline-friendly read and never abort on store trouble.
	phaseComplete := computePhaseCompletion(cmd.Context(), root, state.Dispatched)

	// K5 breaker verdicts (issue #596 K11), read ONCE per distinct agent here for the same
	// reason as agentState and phaseComplete: the renderers stay pure and testable, and the
	// status command stays a cheap offline read.
	agentRecovery := computeAgentRecovery(root, state.Dispatched)

	// Scheduled slings (issue #610 N11), joined here for the same reason as the three precomputes
	// above: the renderers stay pure and testable.
	schedules := computeCronStatus(root, crons, agentState)

	if jsonOut {
		return emitDispatchStatusJSON(cmd, running, state.Dispatched, agentState, phaseComplete, agentRecovery, schedules)
	}

	// Read the clock ONCE and pass the instant down, mirroring how runDispatch hands cronNow().UTC()
	// to processCrons: a renderer that read the clock per row could straddle two readings, and a
	// pure renderer is the only way "due now" is a property of the fixture rather than of when the
	// suite happens to run.
	out := formatDispatchStatus(running, state.Dispatched, agentState, phaseComplete, schedules, cronNow().UTC())
	fmt.Fprint(cmd.OutOrStdout(), out)
	return nil
}

// computePhaseCompletion opens the issue store once via the newIssueStore seam (as the
// "dispatch" actor) and returns a map, keyed by the dispatch-state map key, reporting
// whether each workflow entry's recorded instance epic has GENUINELY completed
// (instanceComplete: terminal AND closed with CloseReasonFormulaComplete). Entries with
// no recorded PhaseInstanceID are skipped. Any store error degrades to an empty/partial
// map rather than failing the status command — completion just reads as "not yet" /
// drift, exactly as the design intends (stalls surface, never masquerade as completion).
func computePhaseCompletion(ctx context.Context, root string, entries map[string]dispatchEntry) map[string]bool {
	phaseComplete := make(map[string]bool)
	store, err := newIssueStore(root, dispatchStoreActor)
	if err != nil {
		return phaseComplete
	}
	for key, entry := range entries {
		if entry.PhaseInstanceID == "" || entry.RefusalClass != "" {
			continue
		}
		iss, err := store.Get(ctx, entry.PhaseInstanceID)
		if err != nil {
			continue
		}
		phaseComplete[key] = instanceComplete(iss)
	}
	return phaseComplete
}

// computeAgentRecovery returns each dispatched-to agent's K5 breaker verdict, keyed by agent name
// and read once per DISTINCT agent (several items may target the same one). The value is the empty
// string for an agent with nothing to report, which is what lets the entry field stay omitempty.
//
// loadRecoveryState cannot fail — an absent breaker is the zero value and an undecodable one reads
// halted — so an unreadable file surfaces as "halted" here. That is the fail-closed direction the
// breaker was designed with: the status surface reports a state it could not read as latched
// rather than as fine.
func computeAgentRecovery(root string, entries map[string]dispatchEntry) map[string]string {
	byAgent := make(map[string]string)
	window := recoveryAttemptWindow(config.LoadStartupConfig(root))
	for _, entry := range entries {
		if _, seen := byAgent[entry.Agent]; seen || entry.RefusalClass != "" {
			continue
		}
		status := recoveryStatus(loadRecoveryState(root, entry.Agent), window, time.Now())
		if status == recoveryStatusNone {
			status = ""
		}
		byAgent[entry.Agent] = status
	}
	return byAgent
}

// computeCronStatus joins the operator's DECLARED schedules with the engine's RECORDED outcomes
// (issue #610 N11), read once here for the same reason as the precomputes above.
//
// The config is truth, exactly as pruneCronOrphans treats it: this iterates crons and looks each
// record up by name, so a schedule deleted from dispatch.json leaves no status trace even while its
// record is still on disk awaiting the next pass's prune.
//
// It returns nil — not an empty slice — when nothing is configured. Both elide the omitempty JSON
// key, but nil says so at the source.
//
// loadCronState cannot fail (a missing or undecodable file reads as empty state), which is what
// keeps this compatible with the cheap, offline-friendly read the status command promises.
func computeCronStatus(root string, crons []config.CronSchedule, agentState map[string]bool) []cronStatusEntry {
	if len(crons) == 0 {
		return nil
	}
	state := loadCronState(root)

	schedules := make([]cronStatusEntry, 0, len(crons))
	for _, cron := range crons {
		rec := state.Crons[cron.Name]

		entry := cronStatusEntry{
			Name:                cron.Name,
			Agent:               cron.Agent,
			AgentRunning:        agentState[cron.Agent],
			Every:               cron.Every,
			LastOutcome:         rec.LastOutcome,
			LastDetail:          rec.LastDetail,
			LastAttemptAt:       rec.LastAttemptAt,
			ConsecutiveFailures: rec.ConsecutiveFailures,
		}

		// A zero LastFiredAt means "never fired successfully" — cronRecord stores it by value, so
		// taking its address unconditionally would hand every never-fired schedule a non-nil
		// pointer to 0001-01-01 and emit a fire that never happened (HIGH-4).
		if !rec.LastFiredAt.IsZero() {
			fired := rec.LastFiredAt
			entry.LastFiredAt = &fired
		}

		// Next due mirrors the engine's due predicate — last SUCCESSFUL fire plus the cadence — so
		// status tells the operator the same story the dispatcher acts on. It stays the zero time
		// when the schedule has never fired or the cadence cannot be parsed; deriving it by
		// addition in either case would emit 0001-01-01T04:00:00Z, a stamp that looks like data and
		// reads as overdue by two millennia. An unusable cadence is unreachable through
		// LoadDispatchConfig (validateCrons owns the grammar) but must still render rather than
		// abort, matching the per-schedule downgrade the engine applies to the same input.
		if every, err := config.ParseCompactDuration(cron.Every); err == nil && !rec.LastFiredAt.IsZero() {
			entry.NextDueAt = rec.LastFiredAt.Add(every)
		}

		schedules = append(schedules, entry)
	}
	return schedules
}

// cronStatusEntry is the per-schedule JSON shape emitted by `af dispatch status --json`
// (issue #610 N11). Like dispatchStatusEntry it is a versioned contract, pinned by
// TestDispatchStatus_JSON_SchemaSnapshot_Crons.
//
// LastFiredAt is a POINTER because encoding/json's omitempty has no effect on a struct-typed field,
// so a zero time.Time would emit 0001-01-01T00:00:00Z rather than elide the key. Go 1.24's omitzero
// would elide it without the pointer, but this package has no omitzero anywhere and this is not the
// contract to introduce it on. NextDueAt and LastAttemptAt are ALWAYS present because their zero
// value is the honest answer for a schedule that has never fired — there is nothing to elide.
//
// LastFiredAt records SUCCESSFUL fires only, mirroring cronRecord (HIGH-4) — a status line claiming
// a fire that did not happen is worse than no status at all. A schedule that has only ever errored
// therefore carries an outcome and a detail but no fire stamp.
type cronStatusEntry struct {
	Name                string     `json:"name"`
	Agent               string     `json:"agent"`
	AgentRunning        bool       `json:"agent_running"`
	Every               string     `json:"every"`
	NextDueAt           time.Time  `json:"next_due_at"`
	LastFiredAt         *time.Time `json:"last_fired_at,omitempty"` // nil = never fired
	LastOutcome         string     `json:"last_outcome,omitempty"`  // "fired" | "skipped_busy" | "error" | ""
	LastDetail          string     `json:"last_detail,omitempty"`   // skip reason / error text
	LastAttemptAt       time.Time  `json:"last_attempt_at"`
	ConsecutiveFailures int        `json:"consecutive_failures,omitempty"`
}

// dispatchStatusEntry is the per-dispatch JSON shape emitted by
// `af dispatch status --json`. The field set is a versioned contract pinned by
// TestDispatchStatus_JSON_SchemaSnapshot. "issue" is the dispatch key (the
// issue/PR identifier under which the item is recorded); "agent_running"
// reflects live tmux liveness of the assigned agent.
type dispatchStatusEntry struct {
	Issue        string    `json:"issue"`
	Agent        string    `json:"agent"`
	AgentRunning bool      `json:"agent_running"`
	ItemURL      string    `json:"item_url"`
	Source       string    `json:"source"`
	DispatchedAt time.Time `json:"dispatched_at"`

	// Workflow observability (issue #378 K9, additive — populated only for
	// workflow-dispatched entries; omitempty preserves the pinned 6-key non-workflow
	// contract). Workflow/Phase are read straight off the recorded dispatchEntry;
	// PhaseComplete is the REAL completion signal — instanceComplete() on the recorded
	// PhaseInstanceID read through the store seam — NOT tmux session absence.
	Workflow      string `json:"workflow,omitempty"`
	Phase         string `json:"phase,omitempty"`
	PhaseComplete bool   `json:"phase_complete,omitempty"`

	// Recovery visibility (issue #596 K11, additive) — the K5 breaker's verdict for the
	// assigned agent: "recovering" or "halted". It is EMPTY, not "none", when there is
	// nothing to report, so omitempty elides the key and the pinned 6-key non-workflow
	// entry shape survives. (`af agents list --json` takes the opposite convention: its
	// recovery field is always present and says "none", because a row missing the key
	// there would read as "nothing to worry about".)
	Recovery string `json:"recovery,omitempty"`

	RefusalClass        string    `json:"refusal_class,omitempty"`
	RefusedAt           time.Time `json:"refused_at,omitzero"`
	ConsecutiveRefusals int       `json:"consecutive_refusals,omitempty"`

	// Stall (issue #751 K13, additive) is omitempty so an unstalled entry keeps the pinned shapes.
	Stall string `json:"stall,omitempty"`
}

// dispatchStatusJSON is the top-level success shape of
// `af dispatch status --json`.
type dispatchStatusJSON struct {
	DispatcherRunning bool                  `json:"dispatcher_running"`
	Entries           []dispatchStatusEntry `json:"entries"`

	// Scheduled slings (issue #610 N11, additive). omitempty is load-bearing rather than
	// cosmetic: it is what keeps a factory with no crons emitting the frozen 2-key top level
	// that TestDispatchStatus_JSON_SchemaSnapshot pins. Schedules are a separate list from
	// Entries on purpose — entries are item-keyed (<repo>#<n>), schedules are name-keyed.
	Schedules []cronStatusEntry `json:"schedules,omitempty"`
}

// emitDispatchStatusError writes a {"state":"error",...} envelope through the cobra
// output seam and returns nil, preserving the `af dispatch status --json` "always exit 0,
// branch on .state" contract that the web reader depends on. Mirrors emitAgentsError /
// emitFormulaError so a consumer never sees a non-zero exit with an empty stdout.
func emitDispatchStatusError(cmd *cobra.Command, e error) error {
	data, err := json.Marshal(stepErrorOutput{State: "error", Error: e.Error()})
	if err != nil {
		fmt.Fprintln(cmd.OutOrStdout(), `{"state":"error","error":"json marshal failed"}`)
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return nil
}

// emitDispatchStatusJSON marshals the dispatcher state as JSON to stdout. Entries
// are sorted by issue key for deterministic, snapshot-stable output; schedules arrive in the
// operator's document order, which is already deterministic because they come from a config slice
// rather than from a map.
func emitDispatchStatusJSON(cmd *cobra.Command, running bool, entries map[string]dispatchEntry, agentState map[string]bool, phaseComplete map[string]bool, agentRecovery map[string]string, schedules []cronStatusEntry) error {
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	out := dispatchStatusJSON{
		DispatcherRunning: running,
		Entries:           make([]dispatchStatusEntry, 0, len(entries)),
		// Deliberately NOT pre-made, unlike Entries: nil is what elides the key and preserves the
		// frozen 2-key top level on a factory with no crons.
		Schedules: schedules,
	}
	for _, k := range keys {
		e := entries[k]
		out.Entries = append(out.Entries, dispatchStatusEntry{
			Issue:        k,
			Agent:        e.Agent,
			AgentRunning: agentState[e.Agent],
			ItemURL:      e.ItemURL,
			Source:       e.Source,
			DispatchedAt: e.DispatchedAt,
			// Workflow/Phase come straight off the record; PhaseComplete is the real
			// instanceComplete() signal (omitempty keeps the 6-key non-workflow contract).
			Workflow:      e.Workflow,
			Phase:         e.Phase,
			PhaseComplete: phaseComplete[k],
			// Empty for an agent with nothing to report, so omitempty keeps the 6-key
			// non-workflow contract intact.
			Recovery: agentRecovery[e.Agent],

			RefusalClass:        e.RefusalClass,
			RefusedAt:           e.RefusedAt,
			ConsecutiveRefusals: e.ConsecutiveRefusals,
			Stall:               e.Stall,
		})
	}

	data, err := json.Marshal(out)
	if err != nil {
		fmt.Fprintln(cmd.OutOrStdout(), `{"state":"error","error":"json marshal failed"}`)
		return nil
	}
	fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return nil
}

// buildDispatchLoopCmd constructs the shell loop command for the dispatcher tmux session.
//
// It bakes an inline `export AF_ROOT=<root>` FIRST so every `af dispatch` cycle runs
// env-aware under the K1 cross-check (issue #519 review follow-up). The inline export
// — not tmux set-environment — is the load-bearing half: set-environment only reaches
// NEW panes, but this loop runs in the shell already spawned by NewSession, mirroring
// the agent-session launch idiom (session.go buildStartupCommand). Without it a
// dispatcher parked in a nested layout would either silently capture into the wrong
// factory (pre-#519) or have its state-writing verbs refuse (K5, post-#519).
//
// The loop also carries the memory vault's hygiene pass (#515 Phase 5). It rides HERE rather than
// in the watchdog because the watchdog's cadence is ~30s — three orders of magnitude faster than
// the daily-scale curation the pass performs — and because this loop already owns the one thing
// the pass needs and the watchdog does not: a periodic tick nobody is waiting on
// (.designs/515/scale.md:125-138). The verb is silent on a healthy vault and caps itself at one
// mail per agent per day, so the added per-cycle cost is one process that reads and exits.
//
// It sits AFTER the rc capture, never between `af dispatch` and `rc=$?`: $? holds the status of
// the LAST command, so a second invocation spliced in ahead of it would make rc report the nag's
// exit code and the dispatch failure line below would go silent for good.
func buildDispatchLoopCmd(afBin, root string, interval int) string {
	return fmt.Sprintf(
		`export AF_ROOT=%s; `+
			`trap 'echo "[$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)] dispatch loop exiting (signal)" | tee -a .runtime/dispatch.log; exit 1' TERM INT HUP; `+
			`while true; do `+
			`echo "[$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)] dispatch cycle starting" >> .runtime/dispatch.log; `+
			`%s dispatch 2>&1 | tee -a .runtime/dispatch.log; `+
			`rc=$?; `+
			`if [ $rc -ne 0 ]; then echo "[$(date -u +%%Y-%%m-%%dT%%H:%%M:%%SZ)] dispatch exited with code $rc" >> .runtime/dispatch.log; fi; `+
			`%s memory status --nag 2>&1 | tee -a .runtime/dispatch.log; `+
			`sleep %d; `+
			`done`,
		shellQuote(root), afBin, afBin, interval)
}

// shellQuote wraps s in POSIX single quotes, escaping any embedded single quote with
// the standard close-quote/escaped-quote/reopen-quote idiom (the internal/session
// buildStartupCommand pattern, kept local so the cmd layer stays self-contained).
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

// resolveDispatchInterval returns the flag value if non-zero, otherwise the config value.
func resolveDispatchInterval(flagValue, configValue int) int {
	if flagValue > 0 {
		return flagValue
	}
	return configValue
}

// formatDispatchStatus formats the dispatcher status and dispatch history as a string.
//
// STATUS is no longer inferred from tmux session absence (issue #378 K9). The agent's
// tmux liveness is now an AVAILABILITY axis only (running / idle); genuine phase
// completion is read from phaseComplete (instanceComplete() on the recorded instance
// epic), keyed by the dispatch-state map key. Declared-vs-actual drift is surfaced for
// workflow entries whose agent is gone but whose instance has NOT genuinely completed —
// the dispatcher will re-sling them, so a stall can never masquerade as completion (D5-D).
//
// now is a parameter rather than a clock read so the whole renderer stays pure: "due now" is then a
// property of the schedules it was handed, not of when it ran (issue #610 N11).
func formatDispatchStatus(running bool, entries map[string]dispatchEntry, agentState map[string]bool, phaseComplete map[string]bool, schedules []cronStatusEntry, now time.Time) string {
	var buf bytes.Buffer

	if running {
		fmt.Fprintln(&buf, "Dispatcher: RUNNING")
	} else {
		fmt.Fprintln(&buf, "Dispatcher: STOPPED")
	}

	if len(entries) == 0 {
		fmt.Fprintln(&buf, "No dispatched issues.")
		// A crons-only factory lives on exactly this path — zero dispatched issues and real
		// schedules — so the early return may not swallow the block it exists to show.
		writeSchedulesBlock(&buf, schedules, running, now)
		return buf.String()
	}

	// Sort keys for stable output
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	fmt.Fprintln(&buf)
	w := tabwriter.NewWriter(&buf, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "ISSUE\tSOURCE\tAGENT\tWORKFLOW\tPHASE\tSTATUS\tDISPATCHED\tSTALL")
	for _, key := range keys {
		entry := entries[key]

		// Availability axis (tmux), decoupled from completion.
		avail := "idle"
		if agentState[entry.Agent] {
			avail = "running"
		}

		// STATUS: real completion comes from the store (phaseComplete), never tmux
		// absence. For a workflow entry whose agent is gone but whose phase has not
		// genuinely completed, surface the drift — the dispatcher will re-sling it.
		status := avail
		switch {
		case entry.RefusalClass != "":
			status = fmt.Sprintf("refused (%s, %dx)", entry.RefusalClass, entry.ConsecutiveRefusals)
		case phaseComplete[key]:
			status = "completed"
		case entry.Workflow != "" && entry.PhaseInstanceID == "" && !agentState[entry.Agent]:
			status = "idle (drift: no instance)"
		case entry.Workflow != "" && !agentState[entry.Agent]:
			status = "idle (will re-sling)"
		}

		workflow := entry.Workflow
		if workflow == "" {
			workflow = "-"
		}
		phase := entry.Phase
		if phase == "" {
			phase = "-"
		}

		stall := entry.Stall
		if stall == "" {
			stall = "-"
		}

		age := now.Sub(entry.DispatchedAt).Round(time.Minute)
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s ago\t%s\n", key, entry.Source, entry.Agent, workflow, phase, status, age, stall)
	}
	w.Flush()

	writeSchedulesBlock(&buf, schedules, running, now)

	return buf.String()
}

// writeSchedulesBlock renders the operator's scheduled slings and, when the dispatcher is down, the
// advisory that none of them will fire (issue #610 N11, ux.md §C1).
//
// Everything here is gated on there being schedules at all — including the carrier-down warning.
// Gating that warning on !running alone would make every stopped, entry-less factory grow an
// advisory about crons it does not have.
//
// The block gets its OWN tabwriter: the entries table above is an unrelated table, and sharing one
// would bleed its column widths into these rows. Schedules are not sorted — they come from a config
// slice, so document order is already deterministic, unlike the map-derived entries above.
func writeSchedulesBlock(buf *bytes.Buffer, schedules []cronStatusEntry, running bool, now time.Time) {
	if len(schedules) == 0 {
		return
	}

	fmt.Fprintln(buf)
	fmt.Fprintln(buf, "Schedules:")

	w := tabwriter.NewWriter(buf, 0, 0, 2, ' ', 0)
	for _, s := range schedules {
		// "never" is not the same claim as "never fired successfully but keeps erroring", so the
		// outcome rides along whenever there is one: a failing schedule reads last=never (error)
		// rather than passing for a brand-new one that is simply waiting its turn.
		last := "never"
		if s.LastFiredAt != nil {
			last = s.LastFiredAt.UTC().Format(time.RFC3339)
		}
		if s.LastOutcome != "" {
			last += " (" + s.LastOutcome + ")"
		}

		// A zero next-due is a schedule that has never fired (or whose cadence is unusable), and
		// the engine fires a never-fired schedule on its next tick — so "due now" is the truthful
		// reading of both the zero time and any stamp already in the past.
		next := "due now"
		if s.NextDueAt.After(now) {
			next = s.NextDueAt.UTC().Format(time.RFC3339)
		}

		fields := []string{foldCell(s.Name), "agent=" + foldCell(s.Agent), "every=" + foldCell(s.Every), "last=" + last, "next=" + next}
		if note := scheduleNote(s); note != "" {
			fields = append(fields, note)
		}
		fmt.Fprintln(w, "  "+strings.Join(fields, "\t"))
	}
	w.Flush()

	// The warning trails the rows it is about. Leading with it would put an advisory above the
	// evidence for it, and an operator scanning down would read the schedules as the explanation
	// of a warning rather than the warning as a verdict on the schedules.
	if !running {
		fmt.Fprintln(buf, cronsWontFireWarning)
	}
}

// foldCell collapses a cell's whitespace so that one schedule can only ever occupy one row.
//
// Every string a schedule row prints is authored outside this function: Name and Agent come from
// dispatch.json, where validateCrons enforces non-empty and unique but no charset, and LastDetail
// is engine-authored err.Error() text. A newline in any of them would both break the tabwriter
// block and forge lines that look like status output — an operator-supplied name of
// "x\nDispatcher: RUNNING" is enough to fake a whole dispatcher header.
func foldCell(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// scheduleNote is the trailing cell of a schedule row: why the last evaluation did not fire, and
// how long it has been going wrong.
func scheduleNote(s cronStatusEntry) string {
	var parts []string
	if s.LastDetail != "" {
		parts = append(parts, foldCell(s.LastDetail))
	}
	if s.ConsecutiveFailures > 0 {
		parts = append(parts, fmt.Sprintf("%d consecutive failures", s.ConsecutiveFailures))
	}
	return strings.Join(parts, ", ")
}
