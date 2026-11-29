package cmd

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

const (
	// costGradingAllowance is how long a closed scope waits for its graders before it may commit.
	// Neither gate script sets a grader timeout. The Phase 2 spike found 49 fidelity graders that
	// started after their step's step_end, the latest answering 122.3 s after it (median 24.5 s);
	// RL-6 takes the larger of 180 s and 1.5 times that, rounded up to the second. Correctness does
	// not rest on it: a grader that lands later re-opens its scope.
	costGradingAllowance = 184 * time.Second

	// costForceHorizon is how long an unproven scope is waited for before what is on disk is
	// committed as forced_horizon. The spike found a message landing in its file up to 545.0 s
	// behind a later stamp, and one message's records spanning 681.7 s, across 87,465 messages;
	// RL-6 takes the larger of 30 min and twice the longest of those.
	costForceHorizon = 30 * time.Minute

	// costAbandonmentPeriod ends a run nobody closed once its last session has ended and nothing
	// followed it for this long. A short period is safe because a later session of the run settles
	// its last scope again and the later commit wins; the host's ~30-day transcript
	// retention bounds it from above.
	costAbandonmentPeriod = 6 * time.Hour
)

var (
	errCostDeadline = errors.New("cost: the settle slice ran out before this transcript was read")
	errCostOverCap  = errors.New("cost: transcript is larger than this trigger may read")
)

type costCellOut = cost.Cell

type costCommit struct {
	rec   telemetry.StepEvent
	ts    time.Time
	cells []telemetry.StepEvent
	// superseded counts the scope's earlier cost_settle records this one replaced.
	superseded int
}

// costCommitIndex is the reader rule: per scope the last cost_settle in file order wins
// and only its cells, by settle_id, count.
func costCommitIndex(recs []telemetry.StepEvent) map[costScopeKey]*costCommit {
	// The records are read in place and each commit's cells sized from its own count: at the
	// retained size, copying every record through the loop and growing every cells slice from
	// empty made this the report's largest allocation.
	settles := 0
	for i := range recs {
		if recs[i].Event == telemetry.EventCostSettle {
			settles++
		}
	}
	out := make(map[costScopeKey]*costCommit, settles)
	for i := range recs {
		ev := &recs[i]
		if ev.Event == telemetry.EventCostSettle {
			ts, _ := costParseTS(ev.TS)
			key := costKeyOf(*ev)
			n := 0
			if prev := out[key]; prev != nil {
				n = prev.superseded + 1
			}
			c := &costCommit{rec: *ev, ts: ts, superseded: n}
			if ev.Cells > 0 {
				c.cells = make([]telemetry.StepEvent, 0, min(ev.Cells, costCommitCellsCap))
			}
			out[key] = c
		}
	}
	for i := range recs {
		ev := &recs[i]
		if ev.Event != telemetry.EventCostCell {
			continue
		}
		if c := out[costKeyOf(*ev)]; c != nil && c.rec.SettleID == ev.SettleID {
			c.cells = append(c.cells, *ev)
		}
	}
	return out
}

// costCommitCellsCap bounds the cells capacity a commit's own count reserves, so a damaged count
// cannot ask for an allocation the records never fill; more cells than that still append.
const costCommitCellsCap = 64

type costStatus int

const (
	costStatusSkipped costStatus = iota
	costStatusDone
	costStatusPending
	costStatusNotFound
)

type costVerdict int

const (
	costVerdictOpen costVerdict = iota
	costVerdictNotFound
	costVerdictWaiting
	costVerdictBlocked
	costVerdictReady
)

type costUnattributed struct {
	file     *costFile
	run      *costRun
	endpoint string
	cells    []costCellOut
	faults   int
	status   costStatus
}

func (u *costUnattributed) key() costScopeKey {
	return costScopeKey{scope: telemetry.ScopeUnattributed, worktree: u.run.worktree, session: u.file.sid}
}

type costPass struct {
	root, agent, dir string
	now, deadline    time.Time
	maxBytes         int64
	res              *costSettleResult

	readFrom       time.Time
	statePresent   bool
	deletedThrough time.Time
	hasDeleted     bool

	runs     []*costRun
	sessions map[string]*costSessionRec
	order    []*costSessionRec
	commits  map[costScopeKey]*costCommit
	// commitEnds is the latest committed scope close per run, which keeps a run whose last scope
	// is young enough to recount inside the read bound.
	commitEnds map[string]time.Time

	files  []*costFile
	byPath map[string]*costFile
	bySID  map[string]*costFile
	scan   cost.Scan

	unattributed []*costUnattributed
	status       map[*costScope]costStatus
	settleID     string
	exhausted    bool
	// scanned is false when the slice ran out before discovery read anything, so no scope can be
	// judged; once it is true, only the scopes an unread transcript may touch wait.
	scanned bool
	// rivalsCut means the slice ran out before every competing agent's launch evidence was loaded.
	rivalsCut bool

	// mem, when set, makes this a pass that writes nothing: the report's in-memory
	// settle of the scopes not yet final. It runs every derivation of the committing pass, so a scope
	// reads settling exactly when the settle still owes it, and keeps in memory what a committing pass
	// would append.
	mem *costMemPass
	// readTrigger marks the report's read trigger: it commits like any pass but moves the
	// read bound only when it committed something, so a read with nothing final to commit leaves
	// the cost directory exactly as it found it and reading twice changes nothing.
	readTrigger bool
}

// costMemPass is what a non-writing pass keeps instead of writing.
type costMemPass struct {
	// readFrom lowers the stored read bound, so the runs the reader asks about are candidates even
	// when an earlier pass settled past them.
	readFrom time.Time
	// cutoff is the report's read budget (reportReadBudget): no record file older than it is read.
	cutoff time.Time
	// requestsOf is the instance whose placed requests are kept, one per request.
	requestsOf string

	commits  map[costScopeKey]costMemCommit
	verdicts map[*costScope]costVerdict
	requests []costMemRequest
}

// costMemCommit is a commit the pass would have appended: the cells, reason and session counts of
// one scope.
type costMemCommit struct {
	cells              []costCellOut
	reason             string
	headless, oneSided *int
}

// costMemRequest is one request as the pass placed it: the scope that owns it and the file whose
// copy counts it.
type costMemRequest struct {
	scope *costScope
	req   cost.Request
	file  *costFile
}

// settleAgentScopesInMemory runs one agent's pass with nothing appended and no read bound written:
// the gate-off half of RL-82 and the in-memory settle the report's settling figures come from
// (DD:319). readFrom (zero = the stored bound) and requestsOf are costMemPass's. The pass is
// returned whole: the caller reads each candidate scope's verdict, cells and in-memory commit.
func settleAgentScopesInMemory(root, agent string, now, deadline, readFrom, cutoff time.Time, requestsOf string) (*costPass, error) {
	if err := config.ValidateAgentName(agent); err != nil {
		return nil, err
	}
	p := &costPass{root: root, agent: agent, dir: config.TelemetryDir(root), now: now, deadline: deadline,
		res: &costSettleResult{}, status: map[*costScope]costStatus{},
		mem: &costMemPass{readFrom: readFrom, cutoff: cutoff, requestsOf: requestsOf,
			commits: map[costScopeKey]costMemCommit{}, verdicts: map[*costScope]costVerdict{}}}
	err := p.settle()
	return p, err
}

// settleAgentScopesForRead is settleAgentScopes for the report's read trigger (readTrigger).
func settleAgentScopesForRead(root, agent string, now, deadline time.Time) (res costSettleResult, err error) {
	if err := config.ValidateAgentName(agent); err != nil {
		return res, err
	}
	p := &costPass{root: root, agent: agent, dir: config.TelemetryDir(root), now: now, deadline: deadline,
		res: &res, status: map[*costScope]costStatus{}, readTrigger: true}
	err = p.settle()
	return res, err
}

// settleAgentScopes settles one agent's owed scopes, plus the unattributed lines that land in its
// stream, and ends by writing the agent's read bound. now is the instant scopes are judged at;
// deadline is the wall-clock end of the caller's slice; a transcript larger than
// maxTranscriptBytes (0 = no cap) is skipped, never read in part, because a truncated read can
// never prove a scope complete. A failure is returned for the caller to warn about; nothing
// here may fail the verb that triggered it.
func settleAgentScopes(root, agent string, now, deadline time.Time, maxTranscriptBytes int64) (res costSettleResult, err error) {
	if err := config.ValidateAgentName(agent); err != nil {
		return res, err
	}
	p := &costPass{root: root, agent: agent, dir: config.TelemetryDir(root), now: now, deadline: deadline,
		maxBytes: maxTranscriptBytes, res: &res, status: map[*costScope]costStatus{}}
	err = p.settle()
	return res, err
}

// leftUnread says whether the pass left a listed transcript unread (its slice ran out, or the file
// is over the cap), so what it derived from the transcripts may be short.
func (p *costPass) leftUnread() bool {
	for _, m := range p.files {
		for _, f := range m.withSubs() {
			if costLeftUnread(f) {
				return true
			}
		}
	}
	return false
}

func (p *costPass) expired() bool {
	if !p.deadline.IsZero() && !costClockFn().Before(p.deadline) {
		p.exhausted, p.res.Exhausted = true, true
	}
	return p.exhausted
}

func (p *costPass) warn(format string, args ...any) {
	p.res.Warnings = append(p.res.Warnings, fmt.Sprintf(format, args...))
}

func (p *costPass) settle() error {
	if p.expired() {
		return nil
	}
	if st, present, err := telemetry.ReadCostState(p.dir, p.agent); err != nil {
		p.warn("the cost settle state of %s is unreadable, so every record is read: %v", p.agent, err)
	} else if present {
		if ts, ok := costParseTS(st.ReadFrom); ok {
			p.readFrom, p.statePresent = ts, true
		} else {
			p.warn("the cost settle state of %s has no usable read_from, so every record is read", p.agent)
		}
	}
	if p.mem != nil && p.statePresent && !p.mem.readFrom.IsZero() && p.mem.readFrom.Before(p.readFrom) {
		p.readFrom = p.mem.readFrom
	}
	// Once the history read has started, the pass always derives the runs and writes read_from,
	// even past its deadline: the first pass reads everything once, and stopping here
	// would make every later pass repeat that read. Transcript reads still honour the deadline.
	// A read trigger's pass is the exception (readCut): it runs inside a verb's budget.
	if p.readTrigger && !p.statePresent {
		if n := costHistoryBytes(p.dir, p.agent); n > costReadFirstPassCap {
			p.warn("%s has no cost read bound and %d MiB of records, more than a read settles on its first pass; af done or the watchdog tick reads them once and writes the bound",
				p.agent, n>>20)
			return nil
		}
	}
	steps, costRecs, err := p.readHistory()
	if err != nil || p.readCut() {
		return err
	}
	if ret, err := telemetry.ReadRetention(p.dir, p.agent); err != nil {
		p.warn("the retention record of %s is unreadable: %v", p.agent, err)
	} else if ts, ok := costParseTS(ret.Cost.DeletedThroughTS); ok {
		p.deletedThrough, p.hasDeleted = ts, true
	}

	p.runs, p.sessions = costBuildRuns(steps, costRecs)
	p.commits = costCommitIndex(costRecs)
	p.commitEnds = map[string]time.Time{}
	for key, c := range p.commits {
		if ts, ok := costParseTS(c.rec.ScopeEndTS); ok && ts.After(p.commitEnds[key.instance]) {
			p.commitEnds[key.instance] = ts
		}
	}
	for _, s := range p.sessions {
		if s.hasRecord {
			p.order = append(p.order, s)
		}
	}
	sort.SliceStable(p.order, func(i, j int) bool { return p.order[i].first.Before(p.order[j].first) })

	var cands []*costRun
	for _, r := range p.runs {
		if r.candidate = p.isCandidate(r); r.candidate {
			costResolveRunDirs(p.root, p.agent, r, p.sessions)
			cands = append(cands, r)
		}
	}
	if len(cands) > 0 {
		if p.readCut() {
			return nil
		}
		if err := p.discover(cands); err != nil || p.readCut() {
			return err
		}
		gate, gateOK := p.gateInstant()
		next := costNextRunStarts(p.runs)
		for _, r := range cands {
			costComputeRunEnd(r, next[r], p.now, p.view)
			costDeriveScopes(r, gate, gateOK)
		}
		if p.readCut() {
			return nil
		}
		if err := p.attribute(cands); err != nil || p.readCut() {
			return err
		}
		p.countOneSided(cands)
		for _, r := range cands {
			p.placeRun(r)
		}
		p.placeHeadless()
		for _, r := range cands {
			if p.readCut() {
				return nil
			}
			for _, sc := range r.scopes {
				if err := p.settleScope(sc); err != nil {
					return err
				}
			}
		}
		for _, u := range p.unattributed {
			if p.readCut() {
				return nil
			}
			if err := p.settleUnattributed(u); err != nil {
				return err
			}
		}
	}
	if p.readCut() {
		return nil
	}
	return p.writeState(cands)
}

// costReadFirstPassCapDefault is the most record bytes a read trigger reads for an agent that has
// no read bound yet. That first pass reads the whole history, the same bytes the report's fold
// then reads again, so a large one leaves the fold too little of the report's bound: at ten times
// this factory's retained records a first pass over five agents took 2.2 s on 18 cores
// (2026-11-22) against costReadSettleSlice, and a loaded host pushed the fold itself past its
// deadline. 32 MiB holds the busiest agent's step and cost records after 13 months at this
// factory's pace (about 26 MB, RL-6), so only a store far larger than this one waits for af done
// or the watchdog tick, whose passes always run to the end and write the bound. Tests raise it
// through costReadFirstPassCap.
const costReadFirstPassCapDefault int64 = 32 << 20

var costReadFirstPassCap = costReadFirstPassCapDefault

// costHistoryBytes is the size of every retained generation of the agent's step and cost records,
// the live files included.
func costHistoryBytes(dir, agent string) int64 {
	var n int64
	for _, info := range costHistoryFiles(dir, agent) {
		n += info.Size()
	}
	return n
}

// costHistoryFiles lists every retained generation of the agent's step and cost records, the live
// files included.
func costHistoryFiles(dir, agent string) []os.FileInfo {
	var files []os.FileInfo
	for _, sub := range []string{"steps", "cost"} {
		live := filepath.Join(dir, sub, agent+".jsonl")
		gens, _ := filepath.Glob(live + ".*")
		for _, path := range append(gens, live) {
			if info, err := os.Stat(path); err == nil {
				files = append(files, info)
			}
		}
	}
	return files
}

// readHistory reads the agent's step and cost records from the read bound on. A read trigger's
// read is abandoned at the deadline instead of awaited: a read writes nothing, so abandoning one
// costs only the work it already did, while awaiting it would let one agent's history outlive
// the verb's budget.
func (p *costPass) readHistory() (steps, costRecs []telemetry.StepEvent, err error) {
	filter := telemetry.Filter{Agent: p.agent, Since: p.readFrom}
	if p.mem != nil {
		filter.Cutoff = p.mem.cutoff
	}
	read := func() ([]telemetry.StepEvent, []telemetry.StepEvent, error) {
		steps, _, err := telemetry.ReadEvents(p.dir, filter)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s's step records: %w", p.agent, err)
		}
		costRecs, _, err := telemetry.ReadCostEvents(p.dir, filter)
		if err != nil {
			return nil, nil, fmt.Errorf("reading %s's cost records: %w", p.agent, err)
		}
		return steps, costRecs, nil
	}
	if !p.readTrigger || p.deadline.IsZero() {
		return read()
	}
	type history struct {
		steps, costRecs []telemetry.StepEvent
		err             error
	}
	got := make(chan history, 1)
	go func() {
		steps, costRecs, err := read()
		got <- history{steps, costRecs, err}
	}()
	timer := time.NewTimer(time.Until(p.deadline))
	defer timer.Stop()
	select {
	case h := <-got:
		return h.steps, h.costRecs, h.err
	case <-timer.C:
		p.exhausted, p.res.Exhausted = true, true
		return nil, nil, nil
	}
}

// readCut says whether a read trigger's pass has spent its slice. Such a pass stops where it is,
// with what it committed kept and no read bound written, because a bound written over scopes the
// pass never reached would skip them; the older bound it leaves makes the next pass read more,
// never less. Every other pass runs to its end past the deadline, as settle says.
func (p *costPass) readCut() bool {
	return p.readTrigger && p.expired()
}

// isCandidate applies the read bound: a run that began before read_from and has no
// record or commit at or after it was settled to its end by an earlier pass.
func (p *costPass) isCandidate(r *costRun) bool {
	if !p.statePresent || !r.start.Before(p.readFrom) || !r.lastTS.Before(p.readFrom) {
		return true
	}
	return !p.commitEnds[r.instance].Before(p.readFrom)
}

func (p *costPass) gateInstant() (time.Time, bool) {
	info, err := os.Stat(telemetryGateFile(p.root))
	if err != nil {
		return time.Time{}, false
	}
	return info.ModTime().UTC().Truncate(time.Millisecond), true
}

// view is what the run-end rule needs of a recorded session.
func (p *costPass) view(sid string) (time.Time, bool, bool) {
	f := p.bySID[sid]
	if f == nil {
		return time.Time{}, false, false
	}
	return f.lastActivity(), p.paneEnded(f), true
}

// paneEnded is proof (b) for a pane session: the host's end record is its last record, or af
// recorded a later session of the agent, which only a replaced pane produces.
func (p *costPass) paneEnded(f *costFile) bool {
	if f.facts.ReadErr != nil {
		return false
	}
	if f.facts.Ended {
		return true
	}
	first := f.facts.First
	if first.IsZero() {
		return false
	}
	if s := p.sessions[f.sid]; s == nil || !s.hasRecord {
		return false
	}
	for _, s := range p.order {
		if s.id != f.sid && s.first.After(first) {
			return true
		}
	}
	return false
}

func (p *costPass) fileEnded(f *costFile) bool {
	if !f.main {
		return costSubagentEnded(f)
	}
	if f.top().role == costRoleOwn {
		return p.paneEnded(f)
	}
	return f.facts.ReadErr == nil && f.facts.Ended
}

// discover lists every transcript the candidate runs can draw on and reads each once.
func (p *costPass) discover(cands []*costRun) error {
	if p.expired() {
		return nil
	}
	recorded := map[string]bool{}
	var pruneFrom time.Time
	seenDir := map[string]bool{}
	var dirs []string
	runDirs := map[*costRun][]string{}
	for _, r := range cands {
		for _, sid := range r.sessions {
			recorded[sid] = true
		}
		if p.statePresent && (pruneFrom.IsZero() || r.start.Before(pruneFrom)) {
			pruneFrom = r.start
		}
		if r.notFound {
			continue
		}
		runDirs[r] = append(append([]string{}, r.dirs...), costNestedDirs(r)...)
		for _, d := range runDirs[r] {
			if !seenDir[d] {
				seenDir[d] = true
				dirs = append(dirs, d)
			}
		}
	}
	p.bySID = map[string]*costFile{}
	overCap := map[string][]*costFile{}
	for _, d := range dirs {
		for _, f := range costListProjectDir(d) {
			// A file not written since before the earliest candidate run holds none of its records.
			if !recorded[f.sid] && !pruneFrom.IsZero() && f.lastActivity().Before(pruneFrom) {
				continue
			}
			overCap[d] = append(overCap[d], p.capFiles(f)...)
			p.files = append(p.files, f)
			if p.bySID[f.sid] == nil {
				p.bySID[f.sid] = f
			}
		}
	}
	// A skipped file may hold records of any run whose directories it sits in and that it can belong
	// to; each such run stays pending until a trigger without the cap reads it.
	for _, r := range cands {
		for _, d := range runDirs[r] {
			for _, f := range overCap[d] {
				if !f.top().lastActivity().Before(r.start) && p.mayBelong(f, []*costRun{r}, p.sessions) {
					r.blocked = true
				}
			}
		}
	}
	p.scan, p.byPath = costScanFiles(p.files, p.deadline)
	p.scanned = true
	p.expired()
	return nil
}

// capFiles marks the session's files over the size cap as unreadable before anything opens them
// (startupFileUsable's precedent), counts them and returns them.
func (p *costPass) capFiles(m *costFile) []*costFile {
	if p.maxBytes <= 0 {
		return nil
	}
	var out []*costFile
	for _, f := range m.withSubs() {
		if f.info.Size() > p.maxBytes {
			f.skip = errCostOverCap
			out = append(out, f)
		}
	}
	p.res.SkippedOverCap += len(out)
	return out
}

// mayBelong says whether a transcript this pass left unread can hold anything of one of runs. A
// session af recorded for the agent can; any other file is placed by the first user record of a
// bounded prefix. With no such record, or no time left in the slice to read one, it is assumed to.
func (p *costPass) mayBelong(f *costFile, runs []*costRun, sessions map[string]*costSessionRec) bool {
	if s := sessions[f.sid]; s != nil && s.hasRecord {
		return true
	}
	if !f.originRead {
		if p.expired() {
			return true
		}
		f.origin, f.originKnown = costReadOrigin(f)
		f.originRead = true
	}
	if !f.originKnown {
		return true
	}
	for _, r := range runs {
		if costOriginIn(f.origin, r) {
			return true
		}
	}
	return false
}

// attribute decides whose each listed transcript is (K4): own panes by entrypoint and cwd,
// graders by header, nested sessions by ranked launch evidence.
func (p *costPass) attribute(cands []*costRun) error {
	dirs := map[string]bool{}
	for _, r := range cands {
		if !r.notFound {
			dirs[r.agentDir] = true
		}
	}
	var nested []*costFile
	for _, f := range p.files {
		ff := f.facts
		cwd := ""
		if ff.Cwd != "" {
			cwd = costCleanPath(ff.Cwd)
		}
		switch {
		case ff.ReadErr != nil:
			if s := p.sessions[f.sid]; s != nil && s.hasRecord {
				f.role = costRoleOwn
			}
		case ff.Entrypoint == costEntrypointPane && dirs[cwd]:
			f.role, f.ownDir = costRoleOwn, cwd
		case ff.Entrypoint == costEntrypointHeadless && ff.Header != "" && dirs[cwd]:
			if sc := p.graderTarget(f, cwd); sc != nil {
				f.role, f.target, f.endpoint = costRoleGrader, sc, telemetry.EndpointProvider
				sc.graders = append(sc.graders, f)
			}
		case costNestedCandidate(f):
			nested = append(nested, f)
		}
	}
	if len(nested) == 0 {
		return nil
	}
	self := p.evidence(cands)
	outcome := costAttributeNested(append([]*costFile{}, nested...), []*costEvidence{self})
	var rivals []*costEvidence
	rivalsRanked := false
	if p.claimsAny(outcome) && p.inWorktree(cands) {
		var err error
		if rivals, err = p.rivals(cands); err != nil {
			return err
		}
		rivalsRanked = true
		if len(rivals) > 0 {
			self = p.evidence(cands)
			outcome = costAttributeNested(append([]*costFile{}, nested...), append([]*costEvidence{self}, rivals...))
		}
	}
	p.blockUncertain(nested, append([]*costEvidence{self}, rivals...))
	for _, f := range nested {
		o, ok := outcome[f]
		if !ok {
			continue
		}
		r := self.runAt(f.facts.First)
		switch {
		case o.winner == p.agent && r != nil:
			f.role, f.run, f.endpoint = costRoleNested, r, o.endpoint
		case len(o.tied) > 0 && o.tied[0] == p.agent && r != nil:
			f.role, f.run, f.endpoint = costRoleUnattributed, r, o.endpoint
			p.unattributed = append(p.unattributed, &costUnattributed{file: f, run: r, endpoint: o.endpoint})
		}
	}
	return p.countHeadlessUnattributed(cands, nested, outcome, self, rivals, rivalsRanked)
}

// countHeadlessUnattributed records on the scope owning each one's first record the headless
// sessions no agent has launch evidence for (C-5: not counted, and coverage reports how many were
// seen). In a worktree such a session may be any running agent's, so the competing agents'
// evidence is ranked first, here only to count, which changes no attribution: this agent claims
// none of these sessions alone and claims no more beside rivals. A session several agents could
// own is counted by the first of them in name order, as a tie is placed, so the settlers
// of one worktree count it once. One that no run of this agent was in progress for is owned by
// none of its scopes and is not counted here.
func (p *costPass) countHeadlessUnattributed(cands []*costRun, nested []*costFile, outcome map[*costFile]costNestedOutcome,
	self *costEvidence, rivals []*costEvidence, rivalsRanked bool) error {
	var unclaimed []*costFile
	for _, f := range nested {
		if _, ok := outcome[f]; !ok && self.eligible(f) != nil {
			unclaimed = append(unclaimed, f)
		}
	}
	if len(unclaimed) == 0 {
		return nil
	}
	if !rivalsRanked && p.inWorktree(cands) {
		var err error
		if rivals, err = p.rivals(cands); err != nil {
			return err
		}
		if len(rivals) > 0 {
			outcome = costAttributeNested(append([]*costFile{}, nested...), append([]*costEvidence{p.evidence(cands)}, rivals...))
		}
	}
	for _, f := range unclaimed {
		sc := costScopeAt(self.eligible(f), f.facts.First)
		if sc == nil {
			continue
		}
		if _, ok := outcome[f]; ok {
			continue
		}
		first, unknown := true, p.rivalsCut
		for _, e := range rivals {
			if e.eligible(f) == nil {
				continue
			}
			if e.mayHideCallAt(f.facts.First) {
				unknown = true
			}
			if e.agent < p.agent {
				first = false
			}
		}
		switch {
		case unknown:
			sc.headlessUnknown = true
		case first:
			sc.headlessSeen++
		}
	}
	return nil
}

// countOneSided records the sessions found on only one side of K4's cross-check: a
// session af recorded whose transcript is not found, on the first scope its records cover, and a
// pane transcript af never recorded, on the scope that owns its first request inside a run.
func (p *costPass) countOneSided(cands []*costRun) {
	for _, r := range cands {
		if r.notFound {
			continue
		}
		for i, s := range p.order {
			if p.bySID[s.id] != nil || !costRunNames(r, s.id) {
				continue
			}
			next := costFarFuture
			if i+1 < len(p.order) {
				next = p.order[i+1].first
			}
			var owner *costScope
			for _, sc := range r.scopes {
				if sc.hasStart && s.first.Before(sc.end) && next.After(sc.start) && (owner == nil || sc.start.Before(owner.start)) {
					owner = sc
				}
			}
			if owner != nil {
				owner.oneSidedSeen++
			}
		}
	}
	for _, f := range p.files {
		if f.role != costRoleOwn || f.ownDir == "" {
			continue
		}
		if s := p.sessions[f.sid]; s != nil && s.hasRecord {
			continue
		}
		var owner *costScope
		var first time.Time
		for _, g := range f.withSubs() {
			for _, m := range g.reqs {
				if m.at.IsZero() || (owner != nil && !m.at.Before(first)) {
					continue
				}
				for _, r := range cands {
					if r.agentDir != f.ownDir || !r.inProgressAt(m.at) {
						continue
					}
					if sc := costScopeAt(r, m.at); sc != nil {
						owner, first = sc, m.at
						break
					}
				}
			}
		}
		if owner != nil {
			owner.oneSidedSeen++
		}
	}
}

// blockUncertain blocks every run a nested session could belong to when a transcript left unread
// may hold a call open at the session's first record: that call could decide the session for
// another agent, so neither the run nor a tie line in it can be committed as exact.
func (p *costPass) blockUncertain(nested []*costFile, agents []*costEvidence) {
	self := agents[0]
	for _, f := range nested {
		r := self.eligible(f)
		if r == nil {
			continue
		}
		if p.rivalsCut {
			r.blocked = true
			continue
		}
		for _, e := range agents {
			if e.eligible(f) != nil && e.mayHideCallAt(f.facts.First) {
				r.blocked = true
				break
			}
		}
	}
}

func costCleanPath(p string) string {
	if p == "" {
		return ""
	}
	return filepath.Clean(p)
}

func (p *costPass) claimsAny(outcome map[*costFile]costNestedOutcome) bool {
	for _, o := range outcome {
		if o.winner == p.agent {
			return true
		}
	}
	return false
}

func (p *costPass) inWorktree(cands []*costRun) bool {
	for _, r := range cands {
		if r.worktree != "" {
			return true
		}
	}
	return false
}

// evidence collects the agent's own Bash calls: its pane sessions and their sub-agent files.
func (p *costPass) evidence(cands []*costRun) *costEvidence {
	e := &costEvidence{agent: p.agent, runs: cands}
	for _, f := range p.files {
		if f.role == costRoleOwn && f.ownDir != "" {
			e.addCalls(f, p.sessionEndpoint(f.sid))
		}
		for _, g := range f.withSubs() {
			if costLeftUnread(g) && p.mayBelong(g, cands, p.sessions) {
				e.addUnread(g, p.sessions)
			}
		}
	}
	return e
}

func (p *costPass) sessionEndpoint(sid string) string {
	if s := p.sessions[sid]; s != nil {
		return s.endpoint
	}
	return ""
}

// rivals are the other agents whose runs name a worktree this agent ran in: a nested session in
// that worktree may be any of theirs, and only the highest rank across all of them decides.
// Their run ends come from their lifecycle records alone, because their transcripts are read here
// only for the Bash calls they hold.
func (p *costPass) rivals(cands []*costRun) ([]*costEvidence, error) {
	worktrees := map[string]bool{}
	var since time.Time
	for _, r := range cands {
		if r.worktree != "" {
			worktrees[r.worktree] = true
		}
		if p.statePresent && (since.IsZero() || r.start.Before(since)) {
			since = r.start
		}
	}
	names, err := telemetry.RecordAgents(p.dir)
	if err != nil {
		return nil, fmt.Errorf("listing the agents that may share %s's worktree: %w", p.agent, err)
	}
	var out []*costEvidence
	for _, name := range names {
		if name == p.agent || config.ValidateAgentName(name) != nil {
			continue
		}
		if p.expired() {
			p.rivalsCut = true
			return out, nil
		}
		recs, _, err := telemetry.ReadEvents(p.dir, telemetry.Filter{Agent: name, Since: since})
		if err != nil {
			p.warn("could not read %s's step records to rank launch evidence: %v", name, err)
			continue
		}
		runs, sessions := costBuildRuns(recs, nil)
		var shared []*costRun
		next := costNextRunStarts(runs)
		for _, r := range runs {
			if worktrees[r.worktree] {
				costResolveRunDirs(p.root, name, r, sessions)
				costComputeRunEnd(r, next[r], p.now, nil)
				shared = append(shared, r)
			}
		}
		if len(shared) == 0 {
			continue
		}
		var files []*costFile
		seen := map[string]bool{}
		for _, r := range shared {
			for _, d := range r.dirs {
				if seen[d] {
					continue
				}
				seen[d] = true
				for _, f := range costListProjectDir(d) {
					if !since.IsZero() && f.lastActivity().Before(since) {
						continue
					}
					p.capFiles(f)
					files = append(files, f)
				}
			}
		}
		costScanFiles(files, p.deadline)
		e := &costEvidence{agent: name, runs: shared}
		for _, f := range files {
			for _, g := range f.withSubs() {
				if costLeftUnread(g) && p.mayBelong(g, shared, sessions) {
					e.addUnread(g, sessions)
				}
			}
			cwd := costCleanPath(f.facts.Cwd)
			for _, r := range shared {
				if f.facts.ReadErr == nil && f.facts.Entrypoint == costEntrypointPane && cwd == r.agentDir {
					ep := ""
					if s := sessions[f.sid]; s != nil {
						ep = s.endpoint
					}
					e.addCalls(f, ep)
					break
				}
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// graderTarget files a grader: a fidelity grader goes to the step its header names when
// that is a step of this agent's runs, every other grader to the scope owning its instant.
func (p *costPass) graderTarget(f *costFile, cwd string) *costScope {
	if f.facts.Header == cost.HeaderFidelity && f.facts.HeaderStepID != "" {
		for _, r := range p.runs {
			if !r.candidate || r.agentDir != cwd {
				continue
			}
			for _, sc := range r.scopes {
				if sc.kind == telemetry.ScopeStep && sc.stepID == f.facts.HeaderStepID {
					return sc
				}
			}
		}
	}
	at := f.earliestRequest()
	if at.IsZero() {
		at = f.facts.First
	}
	if at.IsZero() {
		return nil
	}
	for _, r := range p.runs {
		if !r.candidate || r.agentDir != cwd || !r.inProgressAt(at) {
			continue
		}
		if sc := costScopeAt(r, at); sc != nil {
			return sc
		}
	}
	return nil
}

func costScopeAt(r *costRun, at time.Time) *costScope {
	for _, sc := range r.scopes {
		for _, sp := range sc.spans {
			if !at.Before(sp.start) && at.Before(sp.end) {
				return sc
			}
		}
	}
	return nil
}

// relabel gives a request the part, endpoint and cell session of the file that counts it. The
// scan deduplicated by the session the path layout names, before any of this was known.
func costRelabel(r cost.Request, part, endpoint, session string) cost.Request {
	r.Part, r.Endpoint, r.Session = part, endpoint, session
	return r
}

func (p *costPass) faultsOf(files map[string]bool) []cost.ShapeFault {
	var out []cost.ShapeFault
	for _, f := range p.scan.Faults {
		if files[f.File] {
			out = append(out, f)
		}
	}
	return out
}

// placeRun files the run's own and nested requests by instant into its windows (rule 5). One
// Place per run, so one inconsistent run cannot hold back the agent's others.
func (p *costPass) placeRun(r *costRun) {
	var reqs []cost.Request
	files := map[string]bool{}
	for _, req := range p.scan.Requests {
		f := p.byPath[req.File]
		if f == nil {
			continue
		}
		top := f.top()
		switch {
		case top.role == costRoleOwn && top.ownDir != "" && top.ownDir == r.agentDir:
			part := telemetry.PartOwn
			if !f.main {
				part = telemetry.PartSubagent
			}
			reqs = append(reqs, costRelabel(req, part, p.sessionEndpoint(top.sid), top.sid))
		case top.role == costRoleNested && top.run == r:
			reqs = append(reqs, costRelabel(req, telemetry.PartNested, top.endpoint, top.sid))
			if sc := costScopeAt(r, req.At); sc != nil && !costHasFile(sc.nested, top) {
				sc.nested = append(sc.nested, top)
			}
		default:
			continue
		}
		files[req.File] = true
		if p.mem != nil && p.mem.requestsOf != "" && p.mem.requestsOf == r.instance {
			kept := reqs[len(reqs)-1]
			if sc := costScopeAt(r, kept.At); sc != nil {
				p.mem.requests = append(p.mem.requests, costMemRequest{scope: sc, req: kept, file: f})
			}
		}
	}
	// Only an owed scope reads the placed cells, and a run recorded before cost rules existed may
	// have windows that overlap, so placing a run that owes nothing could only warn falsely.
	if !costRunOwes(r) {
		return
	}
	var ws []cost.Window
	var owner []*costScope
	for _, sc := range r.scopes {
		for _, sp := range sc.spans {
			if sp.start.Before(sp.end) {
				ws = append(ws, cost.Window{Key: fmt.Sprint(len(ws)), Start: sp.start, End: sp.end})
				owner = append(owner, sc)
			}
		}
	}
	if len(ws) == 0 {
		return
	}
	pl, err := cost.Place(cost.Scan{Requests: reqs, Faults: p.faultsOf(files)}, ws)
	if err != nil {
		p.warn("run %s of %s has inconsistent windows and stays pending: %v", r.instance, p.agent, err)
		for _, sc := range r.scopes {
			if sc.owed {
				sc.owed = false
				p.status[sc] = costStatusPending
				p.res.Pending++
			}
		}
		return
	}
	idx := map[string]*costScope{}
	for i, w := range ws {
		idx[w.Key] = owner[i]
	}
	for _, c := range pl.Cells {
		sc := idx[c.Key.Window]
		sc.cells = costMergeCell(sc.cells, c)
	}
	for k, fs := range pl.Faults {
		idx[k].faults += len(fs)
	}
}

func costRunOwes(r *costRun) bool {
	for _, sc := range r.scopes {
		if sc.owed {
			return true
		}
	}
	return false
}

func costHasFile(fs []*costFile, f *costFile) bool {
	for _, g := range fs {
		if g == f {
			return true
		}
	}
	return false
}

// placeHeadless files each grader's requests whole into the scope it was attributed to, and each
// unattributed nested session's into its own line.
func (p *costPass) placeHeadless() {
	byFile := map[*costFile][]cost.Request{}
	for _, req := range p.scan.Requests {
		if f := p.byPath[req.File]; f != nil {
			top := f.top()
			if top.role == costRoleGrader || top.role == costRoleUnattributed {
				byFile[top] = append(byFile[top], req)
			}
		}
	}
	for _, f := range p.files {
		switch f.role {
		case costRoleGrader:
			if p.mem != nil && p.mem.requestsOf != "" && p.mem.requestsOf == f.target.run.instance {
				for _, req := range byFile[f] {
					p.mem.requests = append(p.mem.requests, costMemRequest{scope: f.target,
						req: costRelabel(req, telemetry.PartGrading, telemetry.EndpointProvider, f.sid), file: p.byPath[req.File]})
				}
			}
			cells, faults := p.placeWhole(f, byFile[f], telemetry.PartGrading, telemetry.EndpointProvider, "")
			for _, c := range cells {
				f.target.cells = costMergeCell(f.target.cells, c)
			}
			f.target.faults += faults
		case costRoleUnattributed:
			for _, u := range p.unattributed {
				if u.file == f {
					u.cells, u.faults = p.placeWhole(f, byFile[f], telemetry.PartNested, u.endpoint, f.sid)
				}
			}
		}
	}
}

func (p *costPass) placeWhole(f *costFile, reqs []cost.Request, part, endpoint, session string) ([]costCellOut, int) {
	var lo, hi time.Time
	var sub []cost.Request
	for _, r := range reqs {
		if r.At.IsZero() {
			continue
		}
		if lo.IsZero() || r.At.Before(lo) {
			lo = r.At
		}
		if r.At.After(hi) {
			hi = r.At
		}
		sub = append(sub, costRelabel(r, part, endpoint, session))
	}
	if len(sub) == 0 {
		return nil, 0
	}
	files := map[string]bool{}
	for _, g := range f.withSubs() {
		files[g.path] = true
	}
	pl, err := cost.Place(cost.Scan{Requests: sub, Faults: p.faultsOf(files)},
		[]cost.Window{{Key: "whole", Start: lo, End: hi.Add(time.Millisecond)}})
	if err != nil {
		p.warn("could not place %s: %v", f.path, err)
		return nil, 0
	}
	var out []costCellOut
	for _, c := range pl.Cells {
		out = costMergeCell(out, c)
	}
	return out, len(pl.Faults["whole"])
}

// costMergeCell folds a cell into a scope's cells by every key field but the window, because the
// after_last_step scope is two windows around the improvement one.
func costMergeCell(cells []costCellOut, c costCellOut) []costCellOut {
	c.Key.Window = ""
	for i := range cells {
		if cells[i].Key == c.Key {
			m := &cells[i]
			m.Usage.Input += c.Usage.Input
			m.Usage.Output += c.Usage.Output
			m.Usage.CacheRead += c.Usage.CacheRead
			m.Usage.CacheWrite5m += c.Usage.CacheWrite5m
			m.Usage.CacheWrite1h += c.Usage.CacheWrite1h
			m.Usage.Thinking += c.Usage.Thinking
			m.Usage.ThinkingMeasured = m.Usage.ThinkingMeasured || c.Usage.ThinkingMeasured
			m.Requests += c.Requests
			m.Transcripts += c.Transcripts
			m.ActiveMS += c.ActiveMS
			if c.HostVersion != "" {
				m.HostVersion = c.HostVersion
			}
			return cells
		}
	}
	return append(cells, c)
}

// readSet is DD:311 rule 1's set: every own, sub-agent and nested transcript of the run that has a
// record inside the window or was open during it, so a file streaming across the whole window is
// not missed.
func (p *costPass) readSet(sc *costScope) []*costFile {
	r := sc.run
	var out []*costFile
	for _, m := range p.files {
		in := (m.role == costRoleOwn && (m.ownDir == r.agentDir || m.ownDir == "" && costRunNames(r, m.sid))) ||
			(m.role == costRoleNested && m.run == r)
		if !in {
			continue
		}
		for _, f := range m.withSubs() {
			if f.facts.ReadErr != nil {
				out = append(out, f)
				continue
			}
			first := f.facts.First
			if first.IsZero() || !first.Before(sc.end) {
				continue
			}
			if sc.hasStart && p.fileEnded(f) && f.mtime.Before(sc.start) {
				continue
			}
			out = append(out, f)
		}
	}
	return out
}

func costRunNames(r *costRun, sid string) bool {
	for _, s := range r.sessions {
		if s == sid {
			return true
		}
	}
	return false
}

// recordedPresence says, for each session af recorded in the run during the scope's window,
// whether its transcript is still on disk.
func (p *costPass) recordedPresence(sc *costScope) []bool {
	if !sc.hasStart {
		return nil
	}
	var out []bool
	for i, s := range p.order {
		if !costRunNames(sc.run, s.id) {
			continue
		}
		next := costFarFuture
		if i+1 < len(p.order) {
			next = p.order[i+1].first
		}
		if s.first.Before(sc.end) && next.After(sc.start) {
			out = append(out, p.bySID[s.id] != nil)
		}
	}
	return out
}

// unreadMayHold says whether a transcript the slice ran out before may hold a record of the scope.
// No record of a file is later than its last write, and none of a session af recorded is earlier
// than af's first record of it, so a file outside both bounds cannot.
func (p *costPass) unreadMayHold(sc *costScope) bool {
	for _, m := range p.files {
		for _, f := range m.withSubs() {
			if !errors.Is(f.facts.ReadErr, errCostDeadline) {
				continue
			}
			if sc.hasStart && f.lastActivity().Before(sc.start) {
				continue
			}
			if s := p.sessions[f.sid]; s != nil && s.hasRecord && !s.first.Before(sc.end) {
				continue
			}
			if !p.mayBelong(f, []*costRun{sc.run}, p.sessions) {
				continue
			}
			return true
		}
	}
	return false
}

// costScopeExpired is provisional, pending a ruling on partial transcript loss (DD:270 vs DD:271):
// a scope is transcript_expired as soon as any transcript af recorded for it is gone, so an
// undercount is never committed as exact, and the commit keeps the cells of the
// transcripts that remain so nothing readable is lost.
func costScopeExpired(present []bool) bool {
	for _, ok := range present {
		if !ok {
			return true
		}
	}
	return false
}

// costReasonPrecedence is provisional, pending a ruling on reason precedence, which the spec does
// not give: when several reasons apply the one stored is the first of transcript_expired,
// no_opening, opened_before_recording, forced_horizon, unverified_shape.
func costReasonPrecedence(reasons []string) string {
	for _, want := range []string{
		telemetry.CostReasonTranscriptExpired,
		telemetry.CostReasonNoOpening,
		telemetry.CostReasonOpenedBeforeRecording,
		telemetry.CostReasonForcedHorizon,
		telemetry.CostReasonUnverifiedShape,
	} {
		for _, r := range reasons {
			if r == want {
				return want
			}
		}
	}
	return ""
}

// judge applies "When a scope is final".
func (p *costPass) judge(sc *costScope) (costVerdict, string) {
	if !sc.endKnown {
		return costVerdictOpen, ""
	}
	r := sc.run
	if r.notFound {
		return costVerdictNotFound, ""
	}
	if r.blocked || p.unreadMayHold(sc) {
		return costVerdictBlocked, ""
	}
	if p.now.Before(sc.end.Add(costGradingAllowance)) {
		return costVerdictWaiting, ""
	}
	var reasons []string
	if sc.opening != "" {
		reasons = append(reasons, sc.opening)
	}
	if (sc.endsAtRunEnd && r.endExpired) || costScopeExpired(p.recordedPresence(sc)) {
		return costVerdictReady, costReasonPrecedence(append(reasons, telemetry.CostReasonTranscriptExpired))
	}
	if sc.opening == telemetry.CostReasonNoOpening {
		return costVerdictReady, costReasonPrecedence(reasons)
	}
	proven, unverified := true, sc.faults > 0
	for _, f := range p.readSet(sc) {
		if costLeftUnread(f) {
			return costVerdictBlocked, ""
		}
		if f.facts.ReadErr != nil {
			proven = false
			continue
		}
		if f.facts.Unparsed > 0 || f.facts.OverLong > 0 {
			unverified = true
		}
		if !p.fileEnded(f) && !costProofAfter(f, sc.end) {
			proven = false
		}
	}
	for _, g := range sc.graders {
		for _, f := range g.withSubs() {
			if costLeftUnread(f) {
				return costVerdictBlocked, ""
			}
			if f.facts.ReadErr != nil {
				proven = false
			}
		}
		if !g.facts.Ended {
			proven = false
		}
	}
	if unverified {
		reasons = append(reasons, telemetry.CostReasonUnverifiedShape)
	}
	if !proven {
		if p.now.Before(sc.end.Add(costForceHorizon)) {
			return costVerdictWaiting, ""
		}
		reasons = append(reasons, telemetry.CostReasonForcedHorizon)
	}
	return costVerdictReady, costReasonPrecedence(reasons)
}

func (p *costPass) settleScope(sc *costScope) error {
	if !sc.owed || p.status[sc] == costStatusPending {
		return nil
	}
	if p.statePresent && sc.endKnown && sc.end.Before(p.readFrom) {
		return nil
	}
	if !p.scanned {
		p.markPending(sc, false)
		return nil
	}
	cm := p.commits[sc.key()]
	if cm == nil && p.hasDeleted && sc.endKnown && !sc.end.After(p.deletedThrough) {
		return nil
	}
	verdict, reason := p.judge(sc)
	if p.mem != nil {
		p.mem.verdicts[sc] = verdict
	}
	if cm != nil {
		p.status[sc] = costStatusDone
		moved := p.windowChanged(sc, cm)
		late := p.headlessAfter(sc, cm)
		recent := sc.endKnown && p.now.Sub(sc.end) < costForceHorizon
		if !moved && !late && !recent {
			return nil
		}
		if verdict != costVerdictReady {
			if moved || late {
				p.markPending(sc, verdict == costVerdictNotFound)
			}
			return nil
		}
		if !moved && cm.rec.CostReason == reason && costCellsSig(cm.cells) == costCellsSig(p.cellRecords(sc, "")) &&
			!costSeenMoved(cm.rec, sc) {
			return nil
		}
		return p.commit(sc, reason)
	}
	if verdict != costVerdictReady {
		p.markPending(sc, verdict == costVerdictNotFound)
		return nil
	}
	if err := p.commit(sc, reason); err != nil {
		return err
	}
	p.status[sc] = costStatusDone
	p.res.Committed++
	return nil
}

func (p *costPass) markPending(sc *costScope, notFound bool) {
	if notFound {
		p.status[sc] = costStatusNotFound
	} else {
		p.status[sc] = costStatusPending
	}
	p.res.Pending++
}

// windowChanged: a scope whose window moved since its commit (an abandoned run continued,
// an improvement window that appeared) is owed again whatever its age, or two scopes would count
// the same requests.
func (p *costPass) windowChanged(sc *costScope, cm *costCommit) bool {
	start, end := "", ""
	if sc.hasStart {
		start = costStamp(sc.start)
	}
	if sc.endKnown {
		end = costStamp(sc.end)
	}
	return cm.rec.ScopeStartTS != start || cm.rec.ScopeEndTS != end
}

// headlessAfter is DD:318's first check: a grader or nested transcript of the scope written after
// the scope's commit re-opens it.
func (p *costPass) headlessAfter(sc *costScope, cm *costCommit) bool {
	for _, f := range append(append([]*costFile{}, sc.graders...), sc.nested...) {
		if f.lastActivity().After(cm.ts) {
			return true
		}
	}
	return false
}

// costCellsSig is the figure a commit holds, compared to tell a recount that moved from one that
// did not; active time and the transcript count are the turn model's and are left out.
func costCellsSig(cells []telemetry.StepEvent) string {
	v := func(p *int64) int64 {
		if p == nil {
			return -1
		}
		return *p
	}
	var parts []string
	for _, c := range cells {
		parts = append(parts, fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%d|%s|%s|%d|%d|%d|%d|%d|%d|%d",
			c.Part, c.SessionID, c.ReportedModel, c.Speed, c.ServiceTier, c.InferenceGeo, c.CtxBand, c.Credited,
			c.RateDay, c.Endpoint, v(c.InTokens), v(c.OutTokens), v(c.CacheReadTokens), v(c.CacheCreationTokens),
			v(c.CacheCreation1hTokens), v(c.ThinkTokens), c.Requests))
	}
	sort.Strings(parts)
	return strings.Join(parts, "\n")
}

func (p *costPass) identity(kind, instance, stepID string, label, model *telemetry.StepEvent) telemetry.StepEvent {
	ev := telemetry.StepEvent{V: telemetry.SchemaVersion, TS: costStamp(p.now), Agent: p.agent,
		InstanceID: instance, StepID: stepID, Scope: kind, CostRule: telemetry.CostRule}
	if label != nil {
		ev.WorktreeID, ev.Formula = label.WorktreeID, label.Formula
		if kind == telemetry.ScopeStep || kind == telemetry.ScopeBetweenSteps {
			ev.StepSeq, ev.StepLabel, ev.StepTitle = label.StepSeq, label.StepLabel, label.StepTitle
		}
	}
	if model != nil {
		ev.Model, ev.ModelSource = model.Model, model.ModelSource
		if ev.Formula == "" {
			ev.Formula = model.Formula
		}
	}
	return ev
}

func (p *costPass) scopeIdentity(sc *costScope) telemetry.StepEvent {
	return p.identity(sc.kind, sc.run.instance, sc.stepID, sc.label, sc.model)
}

func costCellRecord(base telemetry.StepEvent, c costCellOut, settleID string) telemetry.StepEvent {
	ev := base
	ev.Event = telemetry.EventCostCell
	ev.SettleID = settleID
	ev.Part, ev.SessionID = c.Key.Part, c.Key.Session
	ev.ReportedModel, ev.Speed, ev.ServiceTier, ev.InferenceGeo = c.Key.Model, c.Key.Speed, c.Key.ServiceTier, c.Key.InferenceGeo
	ev.CtxBand, ev.Credited, ev.RateDay, ev.Endpoint = c.Key.CtxBand, c.Key.Credited, c.Key.RateDay, c.Key.Endpoint
	in, out, read := c.Usage.Input, c.Usage.Output, c.Usage.CacheRead
	creation, creation1h := c.Usage.CacheCreation(), c.Usage.CacheWrite1h
	ev.InTokens, ev.OutTokens, ev.CacheReadTokens = &in, &out, &read
	ev.CacheCreationTokens, ev.CacheCreation1hTokens = &creation, &creation1h
	if c.Usage.ThinkingMeasured {
		think := c.Usage.Thinking
		ev.ThinkTokens = &think
	}
	ev.Requests, ev.Transcripts, ev.ActiveMS = c.Requests, c.Transcripts, int(c.ActiveMS)
	ev.HostVersion = c.HostVersion
	return ev
}

func (p *costPass) cellRecords(sc *costScope, settleID string) []telemetry.StepEvent {
	base := p.scopeIdentity(sc)
	var out []telemetry.StepEvent
	for _, c := range sc.cells {
		out = append(out, costCellRecord(base, c, settleID))
	}
	return out
}

// pass settle id: one nonce for every commit of this pass. Without one no commit is made,
// because a guessable id could collide with another pass's.
func (p *costPass) nonce() (string, error) {
	if p.settleID == "" {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			return "", fmt.Errorf("no settle id: %w", err)
		}
		p.settleID = hex.EncodeToString(b)
	}
	return p.settleID, nil
}

func (p *costPass) commit(sc *costScope, reason string) error {
	settle := p.scopeIdentity(sc)
	settle.Event = telemetry.EventCostSettle
	if sc.hasStart {
		settle.ScopeStartTS = costStamp(sc.start)
	}
	settle.ScopeEndTS = costStamp(sc.end)
	settle.HeadlessUnattributedSessions, settle.OneSidedSessions = sc.seenCounts()
	cells := sc.cells
	if reason == telemetry.CostReasonNoOpening {
		cells = nil
	}
	return p.write(settle, cells, reason)
}

// seenCounts are the scope's counts as its commit records them: no headless count when it could
// not be known.
func (sc *costScope) seenCounts() (headless, oneSided *int) {
	h, o := sc.headlessSeen, sc.oneSidedSeen
	if sc.headlessUnknown {
		return nil, &o
	}
	return &h, &o
}

// costSeenMoved says whether a commit that records the session counts records other counts than the
// scope now has. A commit that predates the counts is not recounted for them alone.
func costSeenMoved(rec telemetry.StepEvent, sc *costScope) bool {
	h, o := sc.seenCounts()
	differ := func(was, now *int) bool { return was != nil && now != nil && *was != *now }
	return differ(rec.HeadlessUnattributedSessions, h) || differ(rec.OneSidedSessions, o)
}

// write is the commit protocol: every cell with the pass's settle_id, then the one
// cost_settle that makes them count. A pass that dies between the two leaves cells nobody reads.
// A non-writing pass keeps the commit in memory instead and appends nothing.
func (p *costPass) write(settle telemetry.StepEvent, cells []costCellOut, reason string) error {
	if p.mem != nil {
		p.mem.commits[costKeyOf(settle)] = costMemCommit{cells: cells, reason: reason,
			headless: settle.HeadlessUnattributedSessions, oneSided: settle.OneSidedSessions}
		return nil
	}
	id, err := p.nonce()
	if err != nil {
		return err
	}
	for _, c := range cells {
		if err := telemetry.AppendCostEvent(p.dir, costCellRecord(settle, c, id)); err != nil {
			return fmt.Errorf("writing a cost cell: %w", err)
		}
	}
	settle.SettleID, settle.Cells, settle.CostReason = id, len(cells), reason
	if err := telemetry.AppendCostEvent(p.dir, settle); err != nil {
		return fmt.Errorf("writing a cost settle: %w", err)
	}
	return nil
}

// settleUnattributed commits a tied nested session's line in this agent's stream, the first of
// the tied agents by byte order, so every tied settler writes to one place.
func (p *costPass) settleUnattributed(u *costUnattributed) error {
	if u.run.blocked {
		u.status = costStatusPending
		p.res.Pending++
		return nil
	}
	f := u.file
	files := f.withSubs()
	start, end := f.facts.First, f.lastActivity()
	if !end.After(start) {
		end = start.Add(time.Millisecond)
	}
	cm := p.commits[u.key()]
	if cm != nil && !f.lastActivity().After(cm.ts) {
		u.status = costStatusDone
		return nil
	}
	ready, proven, unverified := false, true, u.faults > 0
	for _, g := range files {
		if costLeftUnread(g) {
			u.status = costStatusPending
			return nil
		}
		if g.facts.ReadErr != nil {
			proven = false
			continue
		}
		if g.facts.Unparsed > 0 || g.facts.OverLong > 0 {
			unverified = true
		}
		if !p.fileEnded(g) {
			proven = false
		}
	}
	var reasons []string
	if unverified {
		reasons = append(reasons, telemetry.CostReasonUnverifiedShape)
	}
	switch {
	case p.now.Before(end.Add(costGradingAllowance)):
	case proven:
		ready = true
	case !p.now.Before(end.Add(costForceHorizon)):
		ready = true
		reasons = append(reasons, telemetry.CostReasonForcedHorizon)
	}
	if !ready {
		u.status = costStatusPending
		p.res.Pending++
		return nil
	}
	reason := costReasonPrecedence(reasons)
	settle := p.identity(telemetry.ScopeUnattributed, "", "", u.run.instStart, u.run.instStart)
	settle.WorktreeID, settle.SessionID = u.run.worktree, f.sid
	if cm != nil {
		cells := make([]telemetry.StepEvent, 0, len(u.cells))
		for _, c := range u.cells {
			cells = append(cells, costCellRecord(settle, c, ""))
		}
		if cm.rec.CostReason == reason && costCellsSig(cm.cells) == costCellsSig(cells) {
			u.status = costStatusDone
			return nil
		}
	}
	settle.Event = telemetry.EventCostSettle
	settle.ScopeStartTS, settle.ScopeEndTS = costStamp(start), costStamp(end)
	// A tied session is counted on its line, so the line sees none that no part counts.
	none := 0
	settle.HeadlessUnattributedSessions, settle.OneSidedSessions = &none, &none
	if err := p.write(settle, u.cells, reason); err != nil {
		u.status = costStatusPending
		return err
	}
	u.status = costStatusDone
	if cm == nil {
		p.res.Committed++
	}
	return nil
}

// writeState records how far back the next pass must read: the start of every run not yet
// settled to its end, of every scope still owed, and the close of every commit young enough to be
// recounted. A scope pending only because its derived directory is missing does not widen it
// (DD:270); with nothing outstanding the bound is now. A non-writing pass writes no bound, and a
// read trigger's pass none unless it committed or found no bound at all: the bound it leaves is
// older, so the next pass reads more, never less, and the first pass after the upgrade still
// reads everything once rather than on every read.
func (p *costPass) writeState(cands []*costRun) error {
	if p.mem != nil || (p.readTrigger && p.res.Committed == 0 && p.statePresent) {
		return nil
	}
	var from time.Time
	consider := func(t time.Time) {
		if !t.IsZero() && (from.IsZero() || t.Before(from)) {
			from = t
		}
	}
	for _, r := range cands {
		runPending := false
		for _, sc := range r.scopes {
			switch p.status[sc] {
			case costStatusPending:
				runPending = true
				if sc.hasStart {
					consider(sc.start)
				}
			case costStatusDone:
				if sc.endKnown && p.now.Sub(sc.end) < costForceHorizon {
					consider(sc.end)
				}
			}
		}
		if runPending {
			consider(r.start)
		}
	}
	for _, u := range p.unattributed {
		if u.status == costStatusPending {
			consider(u.file.facts.First)
		}
	}
	if from.IsZero() {
		from = p.now
	}
	if err := telemetry.WriteCostState(p.dir, p.agent, telemetry.CostState{V: 1, ReadFrom: costStamp(from)}); err != nil {
		return fmt.Errorf("writing %s's cost settle state: %w", p.agent, err)
	}
	return nil
}
