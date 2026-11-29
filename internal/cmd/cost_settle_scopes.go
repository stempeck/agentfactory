package cmd

import (
	"path/filepath"
	"sort"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/telemetry"
	"github.com/stempeck/agentfactory/internal/worktree"
)

// costFarFuture stands in for the end of a scope that is still open, so the run's windows can be
// handed to cost.Place whole; an open scope is never committed, so the instant itself is not read.
var costFarFuture = time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)

func costParseTS(s string) (time.Time, bool) {
	ts, err := time.Parse(telemetry.TimestampLayout, s)
	if err != nil {
		return time.Time{}, false
	}
	return ts, true
}

func costStamp(ts time.Time) string { return ts.UTC().Format(telemetry.TimestampLayout) }

// costRunEndingVerbs are the boundary verbs that end the run rather than only their step.
var costRunEndingVerbs = map[string]bool{"down": true, "sling": true}

type costSessionRec struct {
	id        string
	first     time.Time
	endpoint  string
	dirs      []string
	hasRecord bool
}

type costRun struct {
	instance   string
	records    []telemetry.StepEvent
	instStart  *telemetry.StepEvent
	instEnd    *telemetry.StepEvent
	impEnd     *telemetry.StepEvent
	boundaries []telemetry.StepEvent
	start      time.Time
	lastTS     time.Time
	sessions   []string

	worktree     string
	worktreePath string
	agentDir     string
	dirs         []string
	notFound     bool
	// blocked is a run with a transcript it may draw on, or launch evidence it may depend on, that
	// this pass left unread; nothing of it can be proven.
	blocked   bool
	candidate bool

	end        time.Time
	endKnown   bool
	endExpired bool
	scopes     []*costScope
	// offIntervals are the intervals recording was off for between two recorded steps (a gap in
	// step_seq, DD:307): no run line, and coverage counts them. Each is keyed by when it closed.
	offIntervals []costOffInterval
}

// costOffInterval is one interval recording was off for: it closed when the next recorded step
// opened, or closed when that step has no usable start.
type costOffInterval struct {
	end      time.Time
	endKnown bool
}

func (r *costRun) inProgressAt(t time.Time) bool {
	return !t.Before(r.start) && (!r.endKnown || t.Before(r.end))
}

type costSpan struct{ start, end time.Time }

// costScopeKey is a scope's identity in one agent's cost stream.
type costScopeKey struct {
	instance, scope, stepID, worktree, session string
}

func costKeyOf(ev telemetry.StepEvent) costScopeKey {
	if ev.Scope == telemetry.ScopeUnattributed {
		return costScopeKey{scope: ev.Scope, worktree: ev.WorktreeID, session: ev.SessionID}
	}
	return costScopeKey{instance: ev.InstanceID, scope: ev.Scope, stepID: ev.StepID}
}

type costScope struct {
	run      *costRun
	kind     string
	stepID   string
	start    time.Time
	hasStart bool
	end      time.Time
	endKnown bool
	// endsAtRunEnd marks the scopes whose close is the run's end, which is the close a missing
	// final-verb transcript takes away.
	endsAtRunEnd bool
	spans        []costSpan
	owed         bool
	opening      string
	label        *telemetry.StepEvent
	model        *telemetry.StepEvent

	cells   []costCellOut
	faults  int
	graders []*costFile
	nested  []*costFile

	// The sessions this scope owns that no part counts, recorded on its commit.
	// headlessUnknown: a competing agent's launch evidence went unread, so whether a headless
	// session is anyone's cannot be told.
	headlessSeen, oneSidedSeen int
	headlessUnknown            bool
}

func (s *costScope) key() costScopeKey {
	return costScopeKey{instance: s.run.instance, scope: s.kind, stepID: s.stepID}
}

// costBuildRuns groups the agent's lifecycle records into runs by instance id and collects the
// sessions they name, with the endpoint and transcript_dir each session's own records carry,
// never the settler's environment.
func costBuildRuns(steps, costRecs []telemetry.StepEvent) ([]*costRun, map[string]*costSessionRec) {
	byInst := map[string]*costRun{}
	var runs []*costRun
	sessions := map[string]*costSessionRec{}
	// Each run's records are sized once from its count: grown one append at a time, the copies
	// of an agent's step records were most of this function's allocation at the retained size.
	// The count may include a record whose stamp does not parse; that
	// only reserves a slot.
	perInst := map[string]int{}
	for i := range steps {
		if id := steps[i].InstanceID; id != "" {
			perInst[id]++
		}
	}
	for i := range steps {
		ev := &steps[i]
		ts, ok := costParseTS(ev.TS)
		if !ok {
			continue
		}
		if ev.SessionID != "" {
			s := sessions[ev.SessionID]
			if s == nil {
				s = &costSessionRec{id: ev.SessionID, first: ts}
				sessions[ev.SessionID] = s
			}
			s.hasRecord = true
			if ts.Before(s.first) {
				s.first = ts
			}
			switch ev.Event {
			case telemetry.EventSessionStart:
				if ev.Endpoint != "" {
					s.endpoint = ev.Endpoint
				}
			case telemetry.EventStepEnd:
				if s.endpoint == "" {
					s.endpoint = ev.Endpoint
				}
			}
			if ev.TranscriptDir != "" && (ev.Event == telemetry.EventSessionStart || ev.Event == telemetry.EventStepEnd) {
				s.dirs = costAppendUnique(s.dirs, ev.TranscriptDir)
			}
		}
		if ev.InstanceID == "" {
			continue
		}
		r := byInst[ev.InstanceID]
		if r == nil {
			r = &costRun{instance: ev.InstanceID, records: make([]telemetry.StepEvent, 0, perInst[ev.InstanceID])}
			byInst[ev.InstanceID] = r
			runs = append(runs, r)
		}
		r.records = append(r.records, *ev)
	}
	for i := range costRecs {
		ev := &costRecs[i]
		if ev.Event != telemetry.EventCostBoundary {
			continue
		}
		if r := byInst[ev.InstanceID]; r != nil {
			r.boundaries = append(r.boundaries, *ev)
		}
	}
	for _, r := range runs {
		sort.SliceStable(r.records, func(i, j int) bool { return r.records[i].TS < r.records[j].TS })
		sort.SliceStable(r.boundaries, func(i, j int) bool { return r.boundaries[i].TS < r.boundaries[j].TS })
		for i := range r.records {
			ev := &r.records[i]
			ts, _ := costParseTS(ev.TS)
			if r.start.IsZero() || ts.Before(r.start) {
				r.start = ts
			}
			if ts.After(r.lastTS) {
				r.lastTS = ts
			}
			switch {
			case ev.Event == telemetry.EventInstanceStart && r.instStart == nil:
				r.instStart = ev
			case ev.Event == telemetry.EventInstanceEnd && r.instEnd == nil:
				r.instEnd = ev
			case costIsImprovementEnd(*ev) && r.impEnd == nil:
				r.impEnd = ev
			}
			if ev.SessionID != "" {
				r.sessions = costAppendUnique(r.sessions, ev.SessionID)
			}
		}
		if r.instStart != nil {
			r.start, _ = costParseTS(r.instStart.TS)
		}
		for _, b := range r.boundaries {
			if ts, ok := costParseTS(b.TS); ok && ts.After(r.lastTS) {
				r.lastTS = ts
			}
		}
		r.worktree = costRunWorktree(r)
	}
	sort.SliceStable(runs, func(i, j int) bool { return runs[i].start.Before(runs[j].start) })
	return runs, sessions
}

func costIsImprovementEnd(ev telemetry.StepEvent) bool {
	return ev.Event == telemetry.EventStepEnd && ev.StepID == "" && ev.StepLabel == improvementStepLabel
}

// costRunWorktree follows RL-50's precedence: the step records name the worktree the run worked
// in, while instance_start can carry the caller's on the formula path.
func costRunWorktree(r *costRun) string {
	for _, ev := range r.records {
		if (ev.Event == telemetry.EventStepStart || ev.Event == telemetry.EventStepEnd) && costValidWorktreeID(ev.WorktreeID) {
			return ev.WorktreeID
		}
	}
	if r.instStart != nil && costValidWorktreeID(r.instStart.WorktreeID) {
		return r.instStart.WorktreeID
	}
	return ""
}

// costValidWorktreeID admits only a single path element, because the id comes from a record and is
// joined into a path.
func costValidWorktreeID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id
}

// costResolveRunDirs fixes the run's working directory and its project directories.
func costResolveRunDirs(root, agent string, r *costRun, sessions map[string]*costSessionRec) {
	base := root
	if r.worktree != "" {
		if meta, err := worktree.ReadMeta(root, r.worktree); err == nil && meta != nil && meta.Path != "" {
			r.worktreePath = worktree.AbsWorktreePath(root, meta)
		} else {
			r.worktreePath = filepath.Join(worktree.WorktreesDir(root), r.worktree)
		}
		base = r.worktreePath
	}
	r.agentDir = filepath.Clean(config.AgentDir(base, agent))
	slug := transcriptDirSlug.Replace(r.agentDir)

	var recorded []string
	for _, ev := range r.records {
		if ev.TranscriptDir != "" && (ev.Event == telemetry.EventSessionStart || ev.Event == telemetry.EventStepEnd) {
			recorded = costAppendUnique(recorded, ev.TranscriptDir)
		}
	}
	for _, sid := range r.sessions {
		if s := sessions[sid]; s != nil {
			for _, d := range s.dirs {
				recorded = costAppendUnique(recorded, d)
			}
		}
	}
	if len(recorded) > 0 {
		hostName := hostProjectDirName(r.agentDir)
		for _, d := range recorded {
			d = filepath.Clean(d)
			// Listing a symlinked directory would read whatever it points at, so it is refused. A
			// recorded directory that is simply gone stays: its sessions are then expired.
			// A name matching neither rule is refused too: its sessions carry another spelling of
			// the agent directory as their cwd, so they would be listed, owned by nobody, and the
			// step would read exact with nothing counted.
			if name := filepath.Base(d); (name == slug || name == hostName) && filepath.Base(filepath.Dir(d)) == "projects" && costRecordedDirUsable(d) {
				r.dirs = costAppendUnique(r.dirs, d)
			}
		}
		r.notFound = len(r.dirs) == 0
		return
	}
	host := costConfigDirFn()
	if host == "" {
		r.notFound = true
		return
	}
	d := filepath.Join(host, "projects", slug)
	if !costIsDir(d) {
		r.notFound = true
		return
	}
	r.dirs = []string{d}
}

// costSessionView answers, for one recorded session, whether its transcript was found, whether its
// writer has provably ended, and the instant of its last record.
type costSessionView func(sid string) (last time.Time, ended, found bool)

// costComputeRunEnd applies DD:301: the earliest of the next instance_start, a run-ending
// boundary, the last record of the final lifecycle verb's session, and abandonment.
func costComputeRunEnd(r *costRun, runs []*costRun, now time.Time, view costSessionView) {
	var cands []time.Time
	for _, o := range runs {
		if o == r || o.instStart == nil {
			continue
		}
		if ts, ok := costParseTS(o.instStart.TS); ok && ts.After(r.start) {
			cands = append(cands, ts)
		}
	}
	for _, b := range r.boundaries {
		if ts, ok := costParseTS(b.TS); ok && costRunEndingVerbs[b.Verb] {
			cands = append(cands, ts)
		}
	}
	final := r.impEnd
	if final == nil {
		final = r.instEnd
	}
	finalExpired := false
	if final != nil && final.SessionID != "" {
		finalTS, _ := costParseTS(final.TS)
		if view == nil {
			cands = append(cands, finalTS)
		} else if last, ended, found := view(final.SessionID); !found {
			finalExpired = true
		} else if ended {
			cands = append(cands, costLatest(last, finalTS))
		}
	}
	if view != nil && len(r.sessions) > 0 {
		if last, ended, found := view(r.sessions[len(r.sessions)-1]); found && ended && !now.Before(last.Add(costAbandonmentPeriod)) {
			cands = append(cands, costLatest(last, r.lastTS))
		}
	}
	if len(cands) == 0 {
		if finalExpired {
			r.end, _ = costParseTS(final.TS)
			r.endKnown, r.endExpired = true, true
		}
		return
	}
	end := cands[0]
	for _, c := range cands[1:] {
		if c.Before(end) {
			end = c
		}
	}
	r.end, r.endKnown = end, true
}

func costLatest(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

type costStep struct {
	id         string
	start      time.Time
	hasStart   bool
	startRec   *telemetry.StepEvent
	endRec     *telemetry.StepEvent
	end        time.Time
	hasEnd     bool
	byBoundary bool
	opening    string
	seq        int
}

// costDeriveScopes lays the run's scopes out per DD K5's table. Every boundary is a record's own
// millisecond stamp and every window half-open.
func costDeriveScopes(r *costRun, gate time.Time, gateOK bool) {
	steps := costRunSteps(r, gate, gateOK)
	instRule := r.instStart != nil && r.instStart.CostRule > 0

	for i, st := range steps {
		if st.hasEnd || !st.hasStart {
			continue
		}
		for _, nx := range steps[i+1:] {
			if nx.hasStart && nx.start.After(st.start) {
				st.end, st.hasEnd = nx.start, true
				break
			}
		}
		if !st.hasEnd && r.endKnown {
			st.end, st.hasEnd = r.end, true
		}
	}
	if r.endKnown {
		for _, st := range steps {
			if st.hasEnd && st.end.After(r.end) {
				st.end = r.end
			}
		}
	}

	runEnd, runEndKnown := r.end, r.endKnown
	add := func(sc *costScope) { sc.run = r; r.scopes = append(r.scopes, sc) }

	if r.instStart != nil {
		sc := &costScope{kind: telemetry.ScopeBeforeFirstStep, start: r.start, hasStart: true,
			owed: instRule, label: r.instStart, model: r.instStart}
		switch {
		case len(steps) > 0 && steps[0].hasStart:
			sc.end, sc.endKnown = steps[0].start, true
		case len(steps) > 0:
			sc = nil
		default:
			sc.end, sc.endKnown, sc.endsAtRunEnd = runEnd, runEndKnown, true
		}
		if sc != nil {
			add(sc)
		}
	}

	r.offIntervals = nil
	for i, st := range steps {
		if i > 0 {
			prev := steps[i-1]
			seqGap := prev.seq > 0 && st.seq > prev.seq+1
			if seqGap {
				off := costOffInterval{}
				switch {
				case st.hasStart:
					off.end, off.endKnown = st.start, true
				case st.hasEnd:
					off.end, off.endKnown = st.end, true
				}
				r.offIntervals = append(r.offIntervals, off)
			}
			if prev.hasEnd && st.hasStart && !seqGap && !st.start.Before(prev.end) {
				owed := prev.byBoundary || (prev.endRec != nil && prev.endRec.CostRule > 0)
				if prev.endRec == nil && !prev.byBoundary {
					owed = instRule
				}
				add(&costScope{kind: telemetry.ScopeBetweenSteps, stepID: st.id, start: prev.end, hasStart: true,
					end: st.start, endKnown: true, owed: owed, label: st.startRec, model: costFirstNonNil(r.instStart, st.startRec)})
			}
		}
		sc := &costScope{kind: telemetry.ScopeStep, stepID: st.id, start: st.start, hasStart: st.hasStart,
			end: st.end, endKnown: st.hasEnd, opening: st.opening}
		switch {
		case st.endRec != nil:
			sc.owed = st.endRec.CostRule > 0 || st.byBoundary
		default:
			sc.owed = st.byBoundary || instRule
		}
		sc.endsAtRunEnd = st.hasEnd && runEndKnown && st.end.Equal(runEnd) && st.endRec == nil && !st.byBoundary
		sc.label = costFirstNonNil(st.endRec, st.startRec)
		sc.model = sc.label
		add(sc)
	}

	if len(steps) > 0 {
		last := steps[len(steps)-1]
		owed := last.byBoundary || (last.endRec != nil && last.endRec.CostRule > 0) ||
			(r.instEnd != nil && r.instEnd.CostRule > 0)
		var ie, ic time.Time
		hasImp := false
		if r.instEnd != nil && r.impEnd != nil {
			ie, _ = costParseTS(r.instEnd.TS)
			ic, _ = costParseTS(r.impEnd.TS)
			hasImp = ie.Before(ic)
			if hasImp && runEndKnown && runEnd.Before(ic) {
				ic = runEnd
				hasImp = ie.Before(ic)
			}
		}
		if last.hasEnd {
			sc := &costScope{kind: telemetry.ScopeAfterLastStep, start: last.end, hasStart: true,
				end: runEnd, endKnown: runEndKnown, endsAtRunEnd: true, owed: owed,
				label: costFirstNonNil(r.instStart, last.endRec, last.startRec), model: costFirstNonNil(r.instStart, last.endRec, last.startRec)}
			if !runEndKnown {
				sc.end = costFarFuture
			}
			if sc.end.Before(sc.start) {
				sc.end = sc.start
			}
			if hasImp && !ie.Before(last.end) {
				sc.spans = []costSpan{{last.end, ie}, {ic, sc.end}}
			} else {
				sc.spans = []costSpan{{last.end, sc.end}}
			}
			add(sc)
		}
		if hasImp {
			add(&costScope{kind: telemetry.ScopeImprovement, start: ie, hasStart: true, end: ic, endKnown: true,
				owed: r.impEnd.CostRule > 0, label: r.impEnd, model: costFirstNonNil(r.impEnd, r.instStart)})
		}
	}

	for _, sc := range r.scopes {
		if sc.spans != nil || !sc.hasStart {
			continue
		}
		end := sc.end
		if !sc.endKnown {
			end = costFarFuture
		}
		sc.spans = []costSpan{{sc.start, end}}
	}
}

// costRunSteps reads each step bead's window: the earliest step_start (telemetryStepSpan's rule),
// closed by the first step_end at or after it or by its cost_boundary, whichever is earlier.
func costRunSteps(r *costRun, gate time.Time, gateOK bool) []*costStep {
	byID := map[string]*costStep{}
	var order []*costStep
	get := func(id string) *costStep {
		st := byID[id]
		if st == nil {
			st = &costStep{id: id}
			byID[id] = st
			order = append(order, st)
		}
		return st
	}
	for i := range r.records {
		ev := &r.records[i]
		if ev.Event != telemetry.EventStepStart || ev.StepID == "" {
			continue
		}
		st := get(ev.StepID)
		ts, _ := costParseTS(ev.TS)
		if !st.hasStart || ts.Before(st.start) {
			st.start, st.hasStart, st.startRec = ts, true, ev
		}
	}
	for i := range r.records {
		ev := &r.records[i]
		if ev.Event != telemetry.EventStepEnd || ev.StepID == "" || costIsImprovementEnd(*ev) {
			continue
		}
		st := get(ev.StepID)
		ts, _ := costParseTS(ev.TS)
		if st.hasStart && ts.Before(st.start) {
			continue
		}
		if st.endRec == nil {
			st.endRec, st.end, st.hasEnd = ev, ts, true
		}
	}
	var steps []*costStep
	for _, st := range order {
		if !st.hasStart && st.endRec == nil {
			continue
		}
		for _, b := range r.boundaries {
			if b.StepID != st.id {
				continue
			}
			ts, ok := costParseTS(b.TS)
			if !ok || (st.hasStart && ts.Before(st.start)) {
				continue
			}
			if !st.hasEnd || ts.Before(st.end) {
				st.end, st.hasEnd, st.byBoundary = ts, true, true
			}
			break
		}
		if !st.hasStart {
			if gateOK && !gate.Before(r.start) && gate.Before(st.end) {
				st.start, st.hasStart, st.opening = gate, true, telemetry.CostReasonOpenedBeforeRecording
			} else {
				st.opening = telemetry.CostReasonNoOpening
			}
		}
		if st.startRec != nil {
			st.seq = st.startRec.StepSeq
		} else if st.endRec != nil {
			st.seq = st.endRec.StepSeq
		}
		steps = append(steps, st)
	}
	for _, b := range r.boundaries {
		ts, ok := costParseTS(b.TS)
		if !ok || !costRunEndingVerbs[b.Verb] {
			continue
		}
		for _, st := range steps {
			if st.hasStart && !st.start.After(ts) && (!st.hasEnd || ts.Before(st.end)) {
				st.end, st.hasEnd, st.byBoundary = ts, true, true
			}
		}
	}
	sort.SliceStable(steps, func(i, j int) bool { return costStepOrder(steps[i]).Before(costStepOrder(steps[j])) })
	return steps
}

func costStepOrder(st *costStep) time.Time {
	if st.hasStart {
		return st.start
	}
	return st.end
}

func costFirstNonNil(evs ...*telemetry.StepEvent) *telemetry.StepEvent {
	for _, ev := range evs {
		if ev != nil {
			return ev
		}
	}
	return nil
}

func costAppendUnique(xs []string, x string) []string {
	for _, y := range xs {
		if y == x {
			return xs
		}
	}
	return append(xs, x)
}
