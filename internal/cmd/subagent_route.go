package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/fsutil"
	"github.com/stempeck/agentfactory/internal/statusline"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/tokenomics"
)

// subagentLaunchPayloadLimit bounds what the route may examine, not what the capacity gate decodes:
// the gate reads the whole payload at any size, exactly as it did before the route existed.
const subagentLaunchPayloadLimit = 1 << 20

// The withheld reasons are a vocabulary of their own. They are not refusals — a withheld launch runs
// on the session's model — so none is prefixed `reason` and none joins dispatchRefusalReasons.
const (
	routeWithheldForceEnv         = "force-env"
	routeWithheldCoverageUnserved = "coverage-unserved"
	routeWithheldCoverageUnknown  = "coverage-unknown"
	routeWithheldNotExamined      = "not-examined"
)

type routeClassState string

const (
	routeClassLive     routeClassState = "live"
	routeClassInert    routeClassState = "inert"
	routeClassWithheld routeClassState = "withheld"
)

type routeStage string

const (
	routeStageBeforeOptIn routeStage = "before-opt-in"
	routeStageAfterOptIn  routeStage = "after-opt-in"
	routeStageAfterRecord routeStage = "after-record"
)

// subagentRouteCheckpoint is a seam so a test can force a panic at each point where the recover's
// obligation changes: before the launch is known to come from an opted-in step nothing is owed,
// after it a not-examined record is, and after a route_model record nothing more may be written.
var subagentRouteCheckpoint = func(routeStage) {}

const routeTargetModel = "haiku"

type subagentRouteBreadcrumb struct {
	StepLabel string `json:"step_label"`
}

func subagentRouteBreadcrumbDir(workDir string) string {
	return filepath.Join(workDir, ".runtime", "subagent_route")
}

func validRouteToolUseID(id string) bool {
	return statusline.ValidSessionID(id)
}

// readLaunchPayload decodes the gate's payload from a tee so the gate is never answerable to the
// bound, and keeps a bounded copy for the route. Decoding the gate's fields from the bounded bytes
// instead would hand an oversize launch an empty payload and skip the capacity gate.
func readLaunchPayload(f *os.File) (p dispatchAdmitPayload, raw []byte, complete, ok bool) {
	stat, err := f.Stat()
	if err != nil {
		return dispatchAdmitPayload{}, nil, false, false
	}
	if (stat.Mode() & os.ModeCharDevice) != 0 {
		return dispatchAdmitPayload{}, nil, false, false
	}
	capture := boundedCapture{limit: subagentLaunchPayloadLimit}
	dec := json.NewDecoder(io.TeeReader(f, &capture))
	if err := dec.Decode(&p); err != nil {
		return dispatchAdmitPayload{}, nil, false, false
	}
	raw = capture.decoded(dec.InputOffset())
	return p, raw, raw != nil, true
}

// subagentRouteDecide is the second decision af dispatch-admit carries: whether a launch the gate
// admitted comes from a step the operator opted into the Haiku class in models.json. It writes to out
// at most once, and only an updatedInput rewrite. Every other outcome is zero bytes, because a hook
// that panics exits 2 and the host reads that as a blocking error.
func subagentRouteDecide(ctx context.Context, out io.Writer, toolName, cwd, toolUseID string, raw []byte,
	complete bool, now time.Time) {
	var root, launcher, agentDir, step string
	armed, recorded := false, false
	defer func() {
		if recover() != nil && armed && !recorded {
			recordRouteNotExamined(ctx, root, agentDir, launcher, step, toolUseID)
		}
	}()

	if !isAgentLaunchTool(toolName) || cwd == "" {
		return
	}
	var err error
	if root, err = resolveInvokerRoot(cwd); err != nil {
		return
	}
	if launcher, err = resolveAgentName(cwd, root); err != nil || launcher == "" {
		return
	}
	agentDir = sessionAgentDir(cwd, root, launcher)
	ctx = withVerbTelemetry(ctx, verbTelemetry{
		verb: "dispatch-admit", agent: launcher, start: now,
		enabled: telemetryFactoryEnabled(root),
	})

	subagentRouteCheckpoint(routeStageBeforeOptIn)
	if !launchPolicy(root).SubagentRouteOn {
		return
	}
	step = readStepLabel(agentDir)
	models, err := config.LoadModelsConfig(root)
	if err != nil || !models.HaikuSubagentStep(launcher, step) {
		return
	}
	armed = true
	subagentRouteCheckpoint(routeStageAfterOptIn)

	if !complete {
		recorded = true
		recordRouteNotExamined(ctx, root, agentDir, launcher, step, toolUseID)
		return
	}

	var launch struct {
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if json.Unmarshal(raw, &launch) != nil {
		return
	}
	var members map[string]json.RawMessage
	if json.Unmarshal(launch.ToolInput, &members) != nil || members == nil {
		return
	}
	var model string
	modelMember, hasModel := members["model"]
	if !decodeRouteMember(modelMember, hasModel, &model) || model == routeTargetModel {
		return
	}

	env := hookProcessEnv()
	var cov coverageVerdict
	if env[baseURLKey] != "" {
		profile, _ := resolveRecordModel(root, agentDir, launcher, "")
		cov = coverageClassVerdict(root, profile, routeTargetModel, env[haikuModelKey])
	}
	op := routeOperands{
		step:      step,
		toolUseID: toolUseID,
		fromModel: env[modelKey],
		toModel:   env[haikuModelKey],
	}
	state, withheld := subagentRouteClassState(env, cov)
	if state == routeClassWithheld {
		recorded = true
		op.withheld = withheld
		recordRouteWithheld(ctx, root, agentDir, launcher, op)
		return
	}
	if state != routeClassLive {
		return
	}

	members["model"] = json.RawMessage(`"` + routeTargetModel + `"`)
	var rewrite struct {
		HookSpecificOutput struct {
			HookEventName string                     `json:"hookEventName"`
			UpdatedInput  map[string]json.RawMessage `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	rewrite.HookSpecificOutput.HookEventName = "PreToolUse"
	rewrite.HookSpecificOutput.UpdatedInput = members
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if enc.Encode(&rewrite) != nil {
		return
	}

	// The record lands before the launch changes, or the launch does not change: a rewrite with no
	// record behind it is an intervention nobody could retrieve.
	recorded = true
	if err := recordRouteModel(ctx, root, agentDir, launcher, op); err != nil {
		warnTelemetryRecordFailure(err)
		return
	}
	subagentRouteCheckpoint(routeStageAfterRecord)

	if validRouteToolUseID(toolUseID) {
		if err := writeSubagentRouteBreadcrumb(agentDir, toolUseID, step, now); err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not write the sub-agent route breadcrumb: %v\n", err)
		}
	}
	_, _ = out.Write(buf.Bytes())
}

// decodeRouteMember reads one tool_input member as a string. Present but not a JSON string stops
// the decision: json.Unmarshal accepts null into a string without error, so the first byte has to
// be checked rather than trusting the decode.
func decodeRouteMember(member json.RawMessage, present bool, dst *string) bool {
	if !present {
		return true
	}
	trimmed := bytes.TrimLeft(member, " \t\r\n")
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return false
	}
	return json.Unmarshal(member, dst) == nil
}

// hookProcessEnv is the environment the launch line exported, which is what the host resolves the
// haiku alias against — reading the profile from models.json instead could disagree with a session
// launched before the last edit.
func hookProcessEnv() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if key, value, ok := strings.Cut(kv, "="); ok {
			env[key] = value
		}
	}
	return env
}

// subagentRouteClassState decides whether an opted-in launch can move to the Haiku class on this
// profile. It is pure so the decision and af tokenomics status cannot disagree; status hands it a
// profile's completed env, the decision its own process env.
func subagentRouteClassState(env map[string]string, cov coverageVerdict) (routeClassState, string) {
	for _, key := range config.SubagentRouteForceEnvVars {
		// A launch line clears a force key by exporting it empty, so only a non-empty value is set.
		if env[key] != "" {
			return routeClassWithheld, routeWithheldForceEnv
		}
	}
	haiku := env[haikuModelKey]
	if haiku != "" && haiku == env[modelKey] {
		return routeClassInert, ""
	}
	if env[baseURLKey] == "" {
		return routeClassLive, ""
	}
	if haiku == "" {
		return routeClassWithheld, routeWithheldCoverageUnknown
	}
	switch cov.State {
	case coverageServed:
		return routeClassLive, ""
	case coverageUnserved:
		return routeClassWithheld, routeWithheldCoverageUnserved
	default:
		return routeClassWithheld, routeWithheldCoverageUnknown
	}
}

type routeOperands struct {
	step, toolUseID, fromModel, toModel, withheld string
}

func recordRouteModel(ctx context.Context, root, agentDir, launcher string, op routeOperands) error {
	return writeInterventionRecordErr(ctx, root, agentDir, launcher, readHookedFormulaID(agentDir), func(ev *telemetry.StepEvent) {
		ev.Mechanism = string(tokenomics.MechanismDispatch)
		ev.Action = telemetry.ActionRouteModel
		ev.Objective = telemetry.ObjectiveEfficiency
		stampRouteRecord(ev, agentDir, op)
	})
}

func recordRouteWithheld(ctx context.Context, root, agentDir, launcher string, op routeOperands) {
	warnTelemetryRecordFailure(writeInterventionRecordErr(ctx, root, agentDir, launcher, readHookedFormulaID(agentDir),
		func(ev *telemetry.StepEvent) {
			ev.Mechanism = string(tokenomics.MechanismDispatch)
			ev.Action = telemetry.ActionObserve
			ev.Objective = telemetry.ObjectiveEfficiency
			stampRouteRecord(ev, agentDir, op)
		}))
}

func recordRouteNotExamined(ctx context.Context, root, agentDir, launcher, step, toolUseID string) {
	recordRouteWithheld(ctx, root, agentDir, launcher, routeOperands{step: step, toolUseID: toolUseID, withheld: routeWithheldNotExamined})
}

// stampRouteRecord fills what every route record carries. The formula comes from the store-free
// reader because this runs on the launch's hot path, where an issue-store wait would stall it.
func stampRouteRecord(ev *telemetry.StepEvent, agentDir string, op routeOperands) {
	ev.Formula = hookedFormulaName(agentDir)
	ev.StepID, _, _ = strings.Cut(readStepPrimed(agentDir), ":")
	ev.StepLabel = op.step
	if validRouteToolUseID(op.toolUseID) {
		ev.ToolUseID = op.toolUseID
	}
	if cost.ValidModelID(op.fromModel) {
		ev.RouteFromModel = op.fromModel
	}
	ev.RouteToModel = op.toModel
	ev.RouteWithheld = op.withheld
}

// writeSubagentRouteBreadcrumb leaves af subagent-observe the step a changed launch was routed from.
// A launch that never reaches PostToolUse leaves its breadcrumb behind, so each write first sweeps
// any older than the capacity gate's own backstop.
func writeSubagentRouteBreadcrumb(cwd, toolUseID, step string, now time.Time) error {
	dir := subagentRouteBreadcrumbDir(cwd)
	sweepSubagentRouteBreadcrumbs(dir, now)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.Marshal(subagentRouteBreadcrumb{StepLabel: step})
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(filepath.Join(dir, toolUseID+".json"), data, 0o644)
}

func sweepSubagentRouteBreadcrumbs(dir string, now time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if sinceNotBefore(now, info.ModTime()) > dispatchReservationSafetyTTL {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}
