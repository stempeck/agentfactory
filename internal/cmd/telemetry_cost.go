package cmd

import (
	"bytes"
	"fmt"
	"math/big"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// telemetryReportFilter is the report's whole filter (api.md 1.3, RL-81). Every field is a narrowing;
// the zero value is the unfiltered read. Since/Until bound a scope's END instant to [Since, Until).
type telemetryReportFilter struct {
	Agent    string
	Instance string
	Model    string
	Step     string
	Since    time.Time
	Until    time.Time
	// sinceSet and untilSet mark a bound given at the zero instant, which is a valid RFC 3339 value
	// and must not read as an unset one.
	sinceSet, untilSet bool
}

func (f telemetryReportFilter) hasSince() bool { return f.sinceSet || !f.Since.IsZero() }
func (f telemetryReportFilter) hasUntil() bool { return f.untilSet || !f.Until.IsZero() }

// telemetryReadClock is the read instant the report, band and compare payloads stamp.
// A package var so tests fix it.
var telemetryReadClock = time.Now

// reportSelfBoundDefault is the report verb's own budget, from verb entry, over the read trigger,
// the fold and the payload's encoding. reportSelfBound is read through a var so
// tests lower it.
const reportSelfBoundDefault = 4 * time.Second

var reportSelfBound = reportSelfBoundDefault

// costReadSettleSlice is the report's settle slice: the console's report budget is 5 s
// (server.go), so the trigger gets a fixed 1.5 s of it and the read keeps the rest.
const costReadSettleSlice = 1500 * time.Millisecond

// reportReadBudgetDefault is the most record bytes one report reads, every agent's step and cost
// files together. The fold holds several times the bytes it reads, and a factory's history grows
// with its agents and has no ceiling, so a read takes the newest files that fit and states the
// rest as unread (coverage.read_finished false) instead of holding them all. Tests lower it
// through reportReadBudget.
const reportReadBudgetDefault int64 = 128 << 20

var reportReadBudget = reportReadBudgetDefault

// telemetryDecisionBasis is the basis band and compare state for their verdicts: "a
// fixed sentence saying the figures are taken inside `af done` and are not the cost figures of
// `report`", so a reader never takes a verdict's out_tokens for a step's cost.
const telemetryDecisionBasis = "the figures are the at-close figures taken inside af done when each step closed; they are not the cost figures of af telemetry report"

// The report's definitions block: a fixed-key object whose every value is
// one of these constants.
const (
	telemetryDefinitionCost        = "cost is settled from the host's transcripts after the step closed; it is the step's cost: the sum of the committed cells of a scope's winning settle; a run line's row carries the same cost object as its run_lines entry, and every sum is over kind step rows plus run_lines"
	telemetryDefinitionAtClose     = "the at-close figures are the flat keys taken inside af done when the step closed; they are what band, compare and admission read; they leave out the step's last request, its other sessions and its grading; they are not cost"
	telemetryDefinitionStepLabel   = "a step's label is the one stamped at close; an open step has none and matches no step filter until it closes, and by_step is built from closed steps"
	telemetryDefinitionStepOptions = "step options are formula/label pairs that pass the step filter rule; a step whose label fails it is still a row"
	telemetryDefinitionRequests    = "requests are computed on read from the host's transcripts by this read's in-memory pass, one per request, and nothing stores them; they are available only while the transcripts exist"
)

// Row kinds. A run_line row is the improvement session's own record; its cost is
// the run_lines entry's.
const (
	reportRowKindStep    = "step"
	reportRowKindRunLine = "run_line"
	// reportRowStatusEnded is DERIVED like "open": a step a cost_boundary closed with no step_end.
	// No record stores it.
	reportRowStatusEnded = "ended"
)

// costStateRank orders the states a figure can carry, strongest first, so a sum over several
// figures takes its weakest member's state: an incomplete figure stays
// incomplete in every sum it enters, so it outranks one that is only not final yet.
var costStateRank = map[string]int{
	telemetry.CostStateExact:      0,
	telemetry.CostStateSettling:   1,
	telemetry.CostStateUnverified: 2,
	telemetry.CostStatePartial:    3,
	telemetry.CostStateUnmeasured: 4,
}

// costStateFor is the map from a stored cost_reason to cost.state, following each state's gloss
// (DD:550).
func costStateFor(reason string) string {
	switch reason {
	case "":
		return telemetry.CostStateExact
	case telemetry.CostReasonOpenedBeforeRecording:
		return telemetry.CostStatePartial
	case telemetry.CostReasonForcedHorizon, telemetry.CostReasonUnverifiedShape:
		return telemetry.CostStateUnverified
	default:
		return telemetry.CostStateUnmeasured
	}
}

// costPartOrder is RL-13's part order, the order parts[] lists them in.
var costPartOrder = map[string]int{
	telemetry.PartOwn: 0, telemetry.PartSubagent: 1, telemetry.PartNested: 2, telemetry.PartGrading: 3,
}

// costLineOrder is RL-13's run-line order, the order run_lines lists a run's lines in.
var costLineOrder = map[string]int{
	telemetry.ScopeBeforeFirstStep: 0, telemetry.ScopeBetweenSteps: 1, telemetry.ScopeAfterLastStep: 2,
	telemetry.ScopeImprovement: 3,
}

// costModelNoRate lists the reasons that belong to the model rather than to how a cell reached it.
// A gateway or credited cell's model has a rate, so it is not listed as a model without one.
var costModelNoRate = map[string]bool{
	cost.NoRateUnknownModel: true, cost.NoRateUnknownModifier: true, cost.NoRateBand: true, cost.NoRateDate: true,
}

// ---------------------------------------------------------------------------------------------
// Cells and dollars
// ---------------------------------------------------------------------------------------------

// costFoldCell is one cell as the fold sums it, read once from a cost_cell record or from the
// in-memory pass.
type costFoldCell struct {
	part, session, model, endpoint string
	key                            cost.RateKey
	use                            cost.Usage
	requests, transcripts, active  int64
	// scope tells the cells of one scope from another's once figures sum many scopes: a grading
	// cell has no session, so the scope it graded is all that tells grader runs apart.
	scope uint64
}

// costScopeSeq numbers each scope's cells as the fold reads them.
var costScopeSeq atomic.Uint64

func costFoldCellOf(ev telemetry.StepEvent) costFoldCell {
	v := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	creation, oneHour := v(ev.CacheCreationTokens), v(ev.CacheCreation1hTokens)
	c := costFoldCell{
		part: ev.Part, session: ev.SessionID, model: ev.ReportedModel, endpoint: ev.Endpoint,
		key: cost.RateKey{Model: ev.ReportedModel, Speed: ev.Speed, ServiceTier: ev.ServiceTier,
			InferenceGeo: ev.InferenceGeo, CtxBand: ev.CtxBand, Credited: ev.Credited, RateDay: ev.RateDay, Endpoint: ev.Endpoint},
		use: cost.Usage{Input: v(ev.InTokens), Output: v(ev.OutTokens), CacheRead: v(ev.CacheReadTokens),
			CacheWrite5m: creation - oneHour, CacheWrite1h: oneHour},
		requests: int64(ev.Requests), transcripts: int64(ev.Transcripts), active: int64(ev.ActiveMS),
	}
	if ev.ThinkTokens != nil {
		c.use.Thinking, c.use.ThinkingMeasured = *ev.ThinkTokens, true
	}
	return c
}

// costFoldCellsOf reads the in-memory pass's cells through the record shape a commit would write,
// so a settling figure and the exact one it becomes are read by one rule.
func costFoldCellsOf(cells []costCellOut) []costFoldCell {
	scope := costScopeSeq.Add(1)
	out := make([]costFoldCell, 0, len(cells))
	for _, c := range cells {
		x := costFoldCellOf(costCellRecord(telemetry.StepEvent{}, c, ""))
		x.scope = scope
		out = append(out, x)
	}
	return out
}

// costRate is what the compiled table says about one rate key: whether it prices, why not, and its
// rate per token of each of the five billed classes. Pricing is linear per class, so a figure
// prices as the sum of its cells' classes, each rounded once.
type costRate struct {
	priced    bool
	reason    string
	afterAsOf bool
	perToken  [5]int64
}

// costPricer prices rate keys through cost.Rates once each. A fold has a handful of keys and
// prices every cell, from several goroutines at once, so the cache is read-mostly: a hit takes no
// lock.
type costPricer struct {
	m sync.Map // cost.RateKey -> costRate
}

func newCostPricer() *costPricer { return &costPricer{} }

func (p *costPricer) of(k cost.RateKey) costRate {
	if r, ok := p.m.Load(k); ok {
		return r.(costRate)
	}
	base := cost.Rates.Price(k, cost.Usage{})
	r := costRate{priced: base.State == telemetry.RateStatePriced, reason: base.Reason, afterAsOf: base.AfterAsOf}
	if r.priced {
		for i, u := range [5]cost.Usage{{Input: 1}, {Output: 1}, {CacheRead: 1}, {CacheWrite5m: 1}, {CacheWrite1h: 1}} {
			if one := cost.Rates.Price(k, u); one.Pico != nil {
				r.perToken[i] = one.Pico.Int64()
			}
		}
	}
	p.m.Store(k, r)
	return r
}

// costParallel runs fn(0..n-1) over GOMAXPROCS workers and returns when all have run. The
// payload's per-entry work (a row, a run line, a run's breakdown) is independent per index, and at
// the retained size it is most of a report's time after the read.
func costParallel(n int, fn func(i int)) {
	workers := runtime.GOMAXPROCS(0)
	if workers > n {
		workers = n
	}
	if workers <= 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	var wg sync.WaitGroup
	var next atomic.Int64
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
}

// costPico is an exact sum of pico-dollars. Products of non-negative int64s accumulate in 128 bits;
// anything else goes through big.Int, so no figure is ever rounded or wrapped before display.
type costPico struct {
	hi, lo uint64
	odd    *big.Int
}

func (s *costPico) addProduct(tokens, rate int64) {
	if tokens == 0 || rate == 0 {
		return
	}
	if tokens > 0 && rate > 0 {
		h, l := bits.Mul64(uint64(tokens), uint64(rate))
		var c uint64
		s.lo, c = bits.Add64(s.lo, l, 0)
		s.hi, _ = bits.Add64(s.hi, h, c)
		return
	}
	if s.odd == nil {
		s.odd = new(big.Int)
	}
	s.odd.Add(s.odd, new(big.Int).Mul(big.NewInt(tokens), big.NewInt(rate)))
}

func (s *costPico) value() *big.Int {
	v := new(big.Int).SetUint64(s.hi)
	v.Lsh(v, 64)
	v.Add(v, new(big.Int).SetUint64(s.lo))
	if s.odd != nil {
		v.Add(v, s.odd)
	}
	return v
}

var (
	costUSDScale   = big.NewInt(1_000_000)
	costUSDHalf    = big.NewInt(500_000_000_000)
	costPicoPerUSD = big.NewInt(1_000_000_000_000)
)

// costUSDOf renders an exact pico-dollar sum as the JSON's usd: a bare decimal, six places, rounded
// half up once. FormatUSD is display text, with a "$" and "no rate" in it.
func costUSDOf(pico *big.Int) string {
	scaled := new(big.Int).Mul(pico, costUSDScale)
	scaled.Add(scaled, costUSDHalf)
	scaled.Quo(scaled, costPicoPerUSD)
	s := scaled.String()
	if len(s) <= 6 {
		s = strings.Repeat("0", 7-len(s)) + s
	}
	s = s[:len(s)-6] + "." + s[len(s)-6:]
	return s
}

// costUSD is the formatter for one priced figure: nil unless priced, never a partial sum.
func costUSD(p cost.Priced) *string {
	if p.State != telemetry.RateStatePriced || p.Pico == nil {
		return nil
	}
	s := costUSDOf(p.Pico)
	return &s
}

// costFig accumulates one figure over a set of cells: tokens by class, requests, the pico sum of
// each billed class over the priced cells, and how many cells did not price.
type costFig struct {
	in, out, cacheRead, cw5m, cw1h, think int64
	thinkMissing                          bool
	requests, active                      int64
	cells, priced, unpriced               int
	afterAsOf, viaGateway                 bool
	pico                                  [5]costPico
}

func (x *costFig) add(pr *costPricer, c *costFoldCell) {
	x.addRated(c, pr.of(c.key))
}

// addRated adds a cell already priced, so a cell that enters several figures is priced once.
func (x *costFig) addRated(c *costFoldCell, r costRate) {
	x.cells++
	x.in += c.use.Input
	x.out += c.use.Output
	x.cacheRead += c.use.CacheRead
	x.cw5m += c.use.CacheWrite5m
	x.cw1h += c.use.CacheWrite1h
	if c.use.ThinkingMeasured {
		x.think += c.use.Thinking
	} else {
		x.thinkMissing = true
	}
	x.requests += c.requests
	x.active += c.active
	if c.endpoint == telemetry.EndpointGateway {
		x.viaGateway = true
	}
	if !r.priced {
		x.unpriced++
		return
	}
	x.priced++
	x.afterAsOf = x.afterAsOf || r.afterAsOf
	for i, tokens := range [5]int64{c.use.Input, c.use.Output, c.use.CacheRead, c.use.CacheWrite5m, c.use.CacheWrite1h} {
		x.pico[i].addProduct(tokens, r.perToken[i])
	}
}

// rateState is cost.Total's rule: priced when every cell priced (an empty figure included).
func (x *costFig) rateState() string {
	switch {
	case x.unpriced == 0:
		return telemetry.RateStatePriced
	case x.priced == 0:
		return telemetry.RateStateNoRate
	default:
		return telemetry.RateStatePartial
	}
}

func (x *costFig) classUSD(i int) *string {
	if x.unpriced > 0 {
		return nil
	}
	s := costUSDOf(x.pico[i].value())
	return &s
}

func (x *costFig) usd() *string {
	if x.unpriced > 0 {
		return nil
	}
	sum := new(big.Int)
	for i := range x.pico {
		sum.Add(sum, x.pico[i].value())
	}
	s := costUSDOf(sum)
	return &s
}

// thinkTokens is null unless every cell measured its thinking: a sum over a cell that did not
// measure it would read as the whole.
func (x *costFig) thinkTokens() *int64 {
	if x.thinkMissing {
		return nil
	}
	v := x.think
	return &v
}

func (x *costFig) figureJSON() telemetryCostFigureJSON {
	return telemetryCostFigureJSON{
		InTokens: x.in, OutTokens: x.out, ThinkTokens: x.thinkTokens(), CacheReadTokens: x.cacheRead,
		CacheWriteTokens: x.cw5m + x.cw1h, Requests: x.requests, USD: x.usd(), RateState: x.rateState(),
		ViaGateway: x.viaGateway,
	}
}

func (x *costFig) totalJSON() telemetryCostTotalJSON {
	return telemetryCostTotalJSON{
		InTokens: x.in, OutTokens: x.out, ThinkTokens: x.thinkTokens(), CacheReadTokens: x.cacheRead,
		CacheWriteTokens: x.cw5m + x.cw1h, Requests: x.requests, USD: x.usd(), RateState: x.rateState(),
		AfterAsOf: x.afterAsOf, ViaGateway: x.viaGateway,
		USDByClass: telemetryUSDByClassJSON{In: x.classUSD(0), Out: x.classUSD(1), CacheRead: x.classUSD(2),
			CacheWrite5m: x.classUSD(3), CacheWrite1h: x.classUSD(4)},
	}
}

func costFigOf(pr *costPricer, cells []costFoldCell) *costFig {
	x := &costFig{}
	for i := range cells {
		x.add(pr, &cells[i])
	}
	return x
}

// ---------------------------------------------------------------------------------------------
// Cost objects
// ---------------------------------------------------------------------------------------------

// costFoldCost is one scope's cost object before a filter narrows it. figure false is a null total:
// no figure, never a zero.
type costFoldCost struct {
	state, reason, settledAt string
	figure                   bool
	cells                    []costFoldCell
	// superseded counts the scope's earlier cost_settle records the winning one replaced, so
	// coverage counts them under the same filters as the scope.
	superseded int
	// overCap marks a scope still owed whose read set holds a transcript larger than the tick reads
	// (RL-6's tick residual): only af done, af improvement complete and the read verbs settle it.
	overCap bool
	// seen is what the scope's commit, on record or in memory, records of the sessions no part
	// counts; nil when no commit holds the scope.
	seen *costSeen
}

// costSeen is one commit's counts of the sessions no part counts; a nil count is one the
// commit does not record, because it was written before the counts or could not know it.
type costSeen struct {
	headless, oneSided *int
}

// costSeenSum sums commits' counts; a count any summed commit does not record is unknown.
type costSeenSum struct {
	headless, oneSided         int
	headlessGone, oneSidedGone bool
}

func (s *costSeenSum) add(seen *costSeen) {
	if seen == nil {
		return
	}
	if seen.headless == nil {
		s.headlessGone = true
	} else {
		s.headless += *seen.headless
	}
	if seen.oneSided == nil {
		s.oneSidedGone = true
	} else {
		s.oneSided += *seen.oneSided
	}
}

func (s *costSeenSum) counts() (headless, oneSided *int) {
	if !s.headlessGone {
		h := s.headless
		headless = &h
	}
	if !s.oneSidedGone {
		o := s.oneSided
		oneSided = &o
	}
	return headless, oneSided
}

func costNoFigure(state, reason string) costFoldCost {
	return costFoldCost{state: state, reason: reason}
}

// narrowed: under --model only that model's cells count, and an object with none of them
// does not match.
func (c costFoldCost) narrowed(model string) (costFoldCost, bool) {
	if model == "" {
		return c, true
	}
	if !c.figure {
		return c, false
	}
	var cells []costFoldCell
	for _, x := range c.cells {
		if x.model == model {
			cells = append(cells, x)
		}
	}
	if len(cells) == 0 {
		return c, false
	}
	c.cells = cells
	return c, true
}

// costCommitCost reads a winning commit: its cells by settle_id, its reason's state, and
// its instant as settled_at. An unmeasured commit with no cell has no figure.
// linesLost says the cost file the commit was read from held lines that did not parse.
func costCommitCost(cm *costCommit, linesLost bool) costFoldCost {
	if len(cm.cells) < cm.rec.Cells {
		// DD:321 stores the cell count in the commit. A commit holding fewer lost cells to retention
		// (each cell is its own append, so a rotation can fall between a commit's cells and its
		// cost_settle), and the cells left would read as an exact undercount.
		c := costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonHistoryExpired)
		if linesLost {
			// A missing cell may be one of the lines that did not parse, so retention is not known
			// to be the cause and no reason is given: the payload is
			// degraded and stats.malformed counts the lines, which is where the loss is stated.
			c.reason = ""
		}
		c.superseded = cm.superseded
		c.seen = costSeenOf(cm.rec)
		return c
	}
	c := costFoldCost{state: costStateFor(cm.rec.CostReason), reason: cm.rec.CostReason, settledAt: cm.rec.TS,
		superseded: cm.superseded, seen: costSeenOf(cm.rec)}
	if c.state == telemetry.CostStateUnmeasured && len(cm.cells) == 0 {
		return c
	}
	c.figure = true
	c.cells = make([]costFoldCell, 0, len(cm.cells))
	scope := costScopeSeq.Add(1)
	for _, ev := range cm.cells {
		x := costFoldCellOf(ev)
		x.scope = scope
		c.cells = append(c.cells, x)
	}
	return c
}

func costSeenOf(rec telemetry.StepEvent) *costSeen {
	return &costSeen{headless: rec.HeadlessUnattributedSessions, oneSided: rec.OneSidedSessions}
}

// costMemCommitCost reads a commit the in-memory pass would have appended by costCommitCost's rule:
// its reason's state, and no figure for an unmeasured commit with no cell, so a scope
// whose transcripts are gone reads transcript_expired and never a zero, and a forced one
// reads unverified. Only a commit with no reason reads settling rather than exact, because
// exact needs a settle on record. Nothing is on record, so there is no settled_at.
func costMemCommitCost(mc costMemCommit) costFoldCost {
	c := costFoldCost{state: costStateFor(mc.reason), reason: mc.reason,
		seen: &costSeen{headless: mc.headless, oneSided: mc.oneSided}}
	if c.state == telemetry.CostStateExact {
		c.state = telemetry.CostStateSettling
	}
	if c.state == telemetry.CostStateUnmeasured && len(mc.cells) == 0 {
		return c
	}
	c.figure = true
	c.cells = costFoldCellsOf(mc.cells)
	return c
}

// costNoFigureState names a set of objects none of which carries a figure: a pre-upgrade
// store never reads "$0 exact", and one still open reads open. A member owed a figure names the
// set by the weakest-member rule, so before_upgrade or open never hides one: they are owed
// nothing yet and name the set only when no member is owed a figure.
func costNoFigureState(cs []costFoldCost) string {
	if st, owed := costWeakest(cs); owed {
		return st
	}
	has := map[string]bool{}
	for _, c := range cs {
		has[c.state] = true
	}
	for _, st := range []string{telemetry.CostStateBeforeUpgrade, telemetry.CostStateOpen} {
		if has[st] {
			return st
		}
	}
	return telemetry.CostStateSettling
}

// costRanksInSum says whether a member's state weakens a sum it is matched into:
// every scope owed a figure does, whether or not it has one, so a sum missing a member never reads
// exact. before_upgrade and open members are owed nothing yet and do not.
func costRanksInSum(c costFoldCost) bool {
	_, ranked := costStateRank[c.state]
	return c.figure || ranked
}

// costWeakest is the weakest state among the members that rank in a sum, and false when none does.
func costWeakest(cs []costFoldCost) (string, bool) {
	state, any := "", false
	for _, c := range cs {
		if !costRanksInSum(c) {
			continue
		}
		if !any || costStateRank[c.state] > costStateRank[state] {
			state, any = c.state, true
		}
	}
	return state, any
}

// costMerge is one cost object over several (a between-steps line's gaps, a worktree's tied
// sessions): the cells of every member with a figure, the weakest state over every member owed a
// figure, the latest settle; the reason only when every member gives the same one.
func costMerge(cs []costFoldCost) costFoldCost {
	if len(cs) == 1 {
		return cs[0]
	}
	var out costFoldCost
	reason, sameReason := "", true
	for i, c := range cs {
		if i == 0 {
			reason = c.reason
		} else if c.reason != reason {
			sameReason = false
		}
		out.superseded += c.superseded
		out.overCap = out.overCap || c.overCap
		if !c.figure {
			continue
		}
		out.figure = true
		out.cells = append(out.cells, c.cells...)
		if c.settledAt > out.settledAt {
			out.settledAt = c.settledAt
		}
	}
	if out.figure {
		out.state, _ = costWeakest(cs)
	} else {
		out.state = costNoFigureState(cs)
		out.settledAt = ""
	}
	if sameReason {
		out.reason = reason
	}
	return out
}

// ---------------------------------------------------------------------------------------------
// One agent's fold
// ---------------------------------------------------------------------------------------------

// costFoldRow is what the fold knows about one report row, keyed as the pairing loops key it.
type costFoldRow struct {
	agent, instance, stepID string
	kind                    string
	label, title, formula   string
	start, end              time.Time
	hasStart, closed, ended bool
	// runWentOn marks an open row whose step the run's derivation still closes: a step with a start
	// and no close record in a run that went on. scopeEnd is the end its scope settled
	// with, which the row has no close record to show.
	runWentOn bool
	scopeEnd  time.Time
	cost      costFoldCost
}

func (r *costFoldRow) key() string { return r.instance + "\x00" + r.stepID }

// timeEnd is the instant a time range matches the row on: the end of its scope (K9's
// [since, until) on the scope's end), the instant its --requests rows match on too.
func (r *costFoldRow) timeEnd() (time.Time, bool) {
	if r.runWentOn {
		return r.scopeEnd, true
	}
	return r.end, r.closed
}

// costFoldGap is one scope of a run line: the line's only scope, or one between-steps gap.
type costFoldGap struct {
	end      time.Time
	endKnown bool
	cost     costFoldCost
}

type costFoldLine struct {
	agent, instance, scope string
	gaps                   []costFoldGap
}

type costFoldUnattr struct {
	worktree string
	end      time.Time
	endKnown bool
	cost     costFoldCost
}

// costFoldOff is one interval recording was off for, with the run it is in.
type costFoldOff struct {
	instance string
	costOffInterval
}

// costFoldRequest is one --requests row with what the filters match it by.
type costFoldRequest struct {
	row       telemetryRequestJSON
	kind      string
	stepValue string
	end       time.Time
	endKnown  bool
}

type costAgentFold struct {
	agent      string
	steps      []telemetry.StepEvent
	stats      telemetry.ReadStats
	hasRecords bool

	rows     map[string]*costFoldRow
	lines    []*costFoldLine
	unattr   []costFoldUnattr
	requests []costFoldRequest

	instances      []string
	historyExpired int
	// offIntervals are the intervals recording was off for, per run.
	offIntervals []costFoldOff
	// overCapUnknown: a scope still owed went unread, so over_cap_scopes cannot be counted.
	overCapUnknown bool
	// requestsCut: the --requests pass did not read the instance's transcripts whole.
	requestsCut bool
	// budgetCut: reportReadBudget left a record file of the agent unread.
	budgetCut bool
	// retentionUnread: the retention record did not read, so what retention deleted is not known.
	retentionUnread bool
	retention       telemetryRetentionJSON
	err             error
	// costMalformed counts the cost-file lines that did not parse (also summed into stats): a
	// commit short of its cells may have lost one to them, so retention cannot be named as the cause.
	costMalformed int

	commits        map[costScopeKey]*costCommit
	mem            map[costScopeKey]costFoldCost
	deletedThrough time.Time
	hasDeleted     bool
}

// costEarliestTS is the oldest stamp among records. The layout is fixed-width UTC, so string order
// is instant order; a stamp that does not parse is skipped, not counted as the oldest.
func costEarliestTS(recs []telemetry.StepEvent) *string {
	best := ""
	for i := range recs {
		ts := recs[i].TS
		if best != "" && ts >= best {
			continue
		}
		if _, ok := costParseTS(ts); ok {
			best = ts
		}
	}
	if best == "" {
		return nil
	}
	return &best
}

// costFoldOpts is what one fold computes beyond the records.
type costFoldOpts struct {
	// requests asks for f.Instance's --requests rows.
	requests bool
	// recordsOnly reads the records and nothing else (the human status): no transcript and no
	// in-memory pass, so a scope still owed reads settling with no figure, as one the pass did not
	// reach.
	recordsOnly bool
}

// costFoldAgent folds one agent: its cost records before its step records, each
// across every retained generation. Phase 2's run and scope derivation and reader
// rule are the only owed rule; the in-memory pass runs only for the scopes Phase 2 still owes, or
// for the run --requests names.
func costFoldAgent(root, agent string, read reportAgentRead, now, deadline time.Time, gate time.Time, gateOK bool, requestsOf string, recordsOnly bool) *costAgentFold {
	a := &costAgentFold{agent: agent, rows: map[string]*costFoldRow{}, mem: map[costScopeKey]costFoldCost{}, budgetCut: read.cut}
	dir := config.TelemetryDir(root)
	// The two files are read at once: an agent's read is the report's critical path, and
	// the cost file is two to three times the step file. Both reads finish before any cell is
	// folded, so every lifecycle record a cell refers to has been read first.
	var (
		costRecs  []telemetry.StepEvent
		costStats telemetry.ReadStats
		costErr   error
		wg        sync.WaitGroup
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		costRecs, costStats, costErr = telemetry.ReadCostEvents(dir, telemetry.Filter{Agent: agent, Cutoff: read.cutoff})
	}()
	steps, stats, err := telemetry.ReadEvents(dir, telemetry.Filter{Agent: agent, Cutoff: read.cutoff})
	wg.Wait()
	if costErr != nil {
		a.err = fmt.Errorf("reading %s cost records: %w", agent, costErr)
		return a
	}
	if err != nil {
		a.err = fmt.Errorf("reading %s step records: %w", agent, err)
		return a
	}
	// A cost line that does not parse is a record that exists and cannot be read, exactly as a step
	// line is: it counts in stats.malformed and so makes the payload degraded (KR-8, RL-104).
	stats.Malformed += costStats.Malformed
	a.steps, a.stats, a.costMalformed = steps, stats, costStats.Malformed
	a.hasRecords = len(steps) > 0 || len(costRecs) > 0

	ret, err := telemetry.ReadRetention(dir, agent)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the retention record of %s is unreadable: %v\n", agent, err)
		a.retentionUnread = true
	}
	if ts, ok := costParseTS(ret.Cost.DeletedThroughTS); ok {
		a.deletedThrough, a.hasDeleted = ts, true
	}
	a.retention = telemetryRetentionJSON{
		Agent: agent,
		Steps: telemetryRetentionStepsJSON{DeletedByAgeRecords: ret.Steps.DeletedByAgeRecords,
			DeletedByGuardRecords: ret.Steps.DeletedByGuardRecords, GuardHits: ret.Steps.GuardHits,
			DeletedUnexportedRecords: ret.Steps.DeletedUnexportedRecords, OldestRetainedTS: costEarliestTS(steps)},
		Cost: telemetryRetentionCostJSON{DeletedByAgeRecords: ret.Cost.DeletedByAgeRecords,
			DeletedByGuardRecords: ret.Cost.DeletedByGuardRecords, GuardHits: ret.Cost.GuardHits,
			OldestRetainedTS: costEarliestTS(costRecs)},
	}

	runs, _ := costBuildRuns(steps, costRecs)
	a.commits = costCommitIndex(costRecs)

	seenInst := map[string]bool{}
	for i := range steps {
		if id := steps[i].InstanceID; id != "" && !seenInst[id] {
			seenInst[id] = true
			a.instances = append(a.instances, id)
		}
	}

	scopeOf := map[costScopeKey]*costScope{}
	var needed, unread []*costScope
	var readFrom time.Time
	note := func(r *costRun) {
		if readFrom.IsZero() || r.start.Before(readFrom) {
			readFrom = r.start
		}
	}
	requestsRun := false
	next := costNextRunStarts(runs)
	committedEnds := costCommittedRunEnds(a.commits)
	for _, r := range runs {
		costComputeRunEnd(r, next[r], now, costCommittedEndView(r, committedEnds[r.instance]))
		costDeriveScopes(r, gate, gateOK)
		for _, off := range r.offIntervals {
			a.offIntervals = append(a.offIntervals, costFoldOff{instance: r.instance, costOffInterval: off})
		}
		for _, sc := range r.scopes {
			scopeOf[sc.key()] = sc
			if !a.owedNotFinal(sc) {
				continue
			}
			if read.cut && sc.end.Before(read.cutoff) {
				// Its commit may sit in a file the read budget left unread, so the read cannot tell
				// an owed scope from a settled one, and computing it would read past the budget.
				unread = append(unread, sc)
				continue
			}
			needed = append(needed, sc)
			note(r)
		}
		if requestsOf != "" && r.instance == requestsOf {
			requestsRun = true
			note(r)
		}
	}

	if !recordsOnly && (len(needed) > 0 || requestsRun) {
		passDeadline := time.Now().Add(costReadSettleSlice)
		if deadline.Before(passDeadline) {
			passDeadline = deadline
		}
		reqOf := ""
		if requestsRun {
			reqOf = requestsOf
		}
		p, perr := settleAgentScopesInMemory(root, agent, now, passDeadline, readFrom, read.cutoff, reqOf)
		if perr != nil {
			fmt.Fprintf(os.Stderr, "warning: could not compute %s's pending cost in memory: %v\n", agent, perr)
		}
		if p != nil {
			for _, w := range p.res.Warnings {
				fmt.Fprintf(os.Stderr, "warning: %s\n", w)
			}
			a.readPass(p, needed)
			a.readPassUnattributed(p)
			if requestsRun {
				a.readPassRequests(p)
			}
		}
		// RL-104: a --requests list the pass could not read whole is an unfinished read, never a
		// shorter list that reads as complete.
		a.requestsCut = requestsRun && (p == nil || perr != nil || !p.scanned || p.leftUnread())
	}
	for _, sc := range append(needed, unread...) {
		if _, ok := a.mem[sc.key()]; !ok {
			// Owed and final, and the pass did not reach it inside its slice.
			a.mem[sc.key()] = costNoFigure(telemetry.CostStateSettling, "")
			// No transcript of it was listed, so whether one is over the tick's cap is not known.
			a.overCapUnknown = true
		}
	}

	a.buildRows(runs, scopeOf)
	a.buildLines(runs)
	for key, cm := range a.commits {
		if key.scope != telemetry.ScopeUnattributed {
			continue
		}
		end, ok := costParseTS(cm.rec.ScopeEndTS)
		a.unattr = append(a.unattr, costFoldUnattr{worktree: key.worktree, end: end, endKnown: ok, cost: costCommitCost(cm, a.costMalformed > 0)})
	}
	sort.SliceStable(a.unattr, func(i, j int) bool { return a.unattr[i].end.Before(a.unattr[j].end) })
	a.retention.HistoryExpiredScopes = a.historyExpired
	return a
}

// costCommittedRunEnds is, per run, the latest end among its winning commits: once the run's last
// scope is committed, the end the settle derived for the run.
func costCommittedRunEnds(commits map[costScopeKey]*costCommit) map[string]time.Time {
	out := map[string]time.Time{}
	for key, cm := range commits {
		if key.scope == telemetry.ScopeUnattributed {
			continue
		}
		if ts, ok := costParseTS(cm.rec.ScopeEndTS); ok && ts.After(out[key.instance]) {
			out[key.instance] = ts
		}
	}
	return out
}

// costCommittedEndView is the fold's stand-in for the settle's transcript view: a run ends
// at the last record of the session its final verb ran in, which only the transcript holds, and the
// fold reads none. A commit of the run ending after the final verb's own record is where the settle
// found that last record, so the fold ends the run there too and reads the commit, instead of
// drawing the run short and owing its last scope again on every read. With no such commit (nil) the
// end is the final verb's record, as before: a commit ending earlier predates that verb. Every other
// candidate end is taken from the records as the settle takes it.
func costCommittedEndView(r *costRun, committedEnd time.Time) costSessionView {
	final := r.impEnd
	if final == nil {
		final = r.instEnd
	}
	if final == nil || final.SessionID == "" {
		return nil
	}
	finalTS, ok := costParseTS(final.TS)
	if !ok || !committedEnd.After(finalTS) {
		return nil
	}
	return func(sid string) (time.Time, bool, bool) {
		if sid != final.SessionID {
			return time.Time{}, false, false
		}
		return committedEnd, true, true
	}
}

// costNextRunStarts gives each run the one other run costComputeRunEnd's next-instance_start
// candidate can come from: the earliest instance_start after the run's own start. The candidate is
// a minimum over the other runs, so the answer is the same as passing them all, without parsing
// every run's stamp once per run (quadratic in an agent's runs).
func costNextRunStarts(runs []*costRun) map[*costRun][]*costRun {
	type started struct {
		at  time.Time
		run *costRun
	}
	var starts []started
	for _, o := range runs {
		if o.instStart == nil {
			continue
		}
		if ts, ok := costParseTS(o.instStart.TS); ok {
			starts = append(starts, started{ts, o})
		}
	}
	sort.SliceStable(starts, func(i, j int) bool { return starts[i].at.Before(starts[j].at) })
	out := make(map[*costRun][]*costRun, len(runs))
	for _, r := range runs {
		i := sort.Search(len(starts), func(i int) bool { return starts[i].at.After(r.start) })
		for ; i < len(starts); i++ {
			if starts[i].run != r {
				out[r] = []*costRun{starts[i].run}
				break
			}
		}
	}
	return out
}

// owedNotFinal is the scope Phase 2 still owes a figure for: owed and closed with no commit that
// retention has not deleted, or committed under a window that has since moved.
func (a *costAgentFold) owedNotFinal(sc *costScope) bool {
	if !sc.owed || !sc.endKnown {
		return false
	}
	cm := a.commits[sc.key()]
	if cm == nil {
		return !a.historyExpiredScope(sc)
	}
	return (&costPass{}).windowChanged(sc, cm)
}

func (a *costAgentFold) historyExpiredScope(sc *costScope) bool {
	return a.commits[sc.key()] == nil && a.hasDeleted && sc.endKnown && !sc.end.After(a.deletedThrough)
}

// readPass takes the in-memory pass's answer for each scope the fold asked about. Nothing it
// computes is on record, so a final scope reads settling with its in-memory figure; one
// the pass could not read whole has no figure.
func (a *costAgentFold) readPass(p *costPass, needed []*costScope) {
	byKey := map[costScopeKey]*costScope{}
	for _, r := range p.runs {
		if !r.candidate {
			continue
		}
		for _, sc := range r.scopes {
			byKey[sc.key()] = sc
		}
	}
	for _, want := range needed {
		key := want.key()
		ps := byKey[key]
		if ps == nil {
			continue
		}
		var c costFoldCost
		if mc, ok := p.mem.commits[key]; ok {
			c = costMemCommitCost(mc)
		} else {
			v, ok := p.mem.verdicts[ps]
			if !ok {
				continue
			}
			switch v {
			case costVerdictWaiting:
				c = costFoldCost{state: telemetry.CostStateSettling, figure: true, cells: costFoldCellsOf(ps.cells)}
			case costVerdictOpen:
				c = costNoFigure(telemetry.CostStateOpen, "")
			case costVerdictNotFound:
				// Read only, never stored.
				c = costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonTranscriptNotFound)
			default:
				continue
			}
		}
		files := p.readSet(ps)
		for _, g := range ps.graders {
			files = append(files, g.withSubs()...)
		}
		c.overCap = costAnyOverTickCap(files)
		a.mem[key] = c
	}
}

// costAnyOverTickCap says whether a transcript is larger than the watchdog tick reads
// (startupTranscriptScanCap): a scope drawing on one is settled only by af done, af improvement
// complete and the read verbs, and coverage counts it (RL-6's tick residual).
func costAnyOverTickCap(files []*costFile) bool {
	for _, f := range files {
		if f.info != nil && f.info.Size() > startupTranscriptScanCap {
			return true
		}
	}
	return false
}

// readPassUnattributed adds the tied nested sessions of this agent's stream that no commit holds yet.
func (a *costAgentFold) readPassUnattributed(p *costPass) {
	for _, u := range p.unattributed {
		key := u.key()
		if a.commits[key] != nil {
			continue
		}
		c := costNoFigure(telemetry.CostStateSettling, "")
		if mc, ok := p.mem.commits[key]; ok {
			c = costMemCommitCost(mc)
		} else if p.scanned && !u.run.blocked && u.status == costStatusPending {
			c = costFoldCost{state: telemetry.CostStateSettling, figure: true, cells: costFoldCellsOf(u.cells)}
		}
		c.overCap = costAnyOverTickCap(u.file.withSubs())
		end := u.file.lastActivity()
		a.unattr = append(a.unattr, costFoldUnattr{worktree: u.run.worktree, end: end, endKnown: !end.IsZero(), cost: c})
	}
}

// readPassRequests turns the requests the pass placed into RL-106's rows: one per request, priced
// request by request, with the base name of its transcript and no text of it.
func (a *costAgentFold) readPassRequests(p *costPass) {
	for _, mr := range p.mem.requests {
		req, sc := mr.req, mr.scope
		sub, transcript, session := "", "", req.Session
		if mr.file != nil {
			transcript = filepath.Base(mr.file.path)
			session = mr.file.top().sid
			if !mr.file.main {
				sub = strings.TrimSuffix(transcript, costTranscriptExt)
			}
		}
		k := req.RateKey()
		priced := cost.Rates.Price(k, req.Usage)
		row := telemetryRequestJSON{
			MessageID: req.ID, Transcript: transcript, SessionID: session, SubagentID: sub,
			Scope: sc.kind, Step: costScopeStepValue(sc), Part: req.Part, ReportedModel: req.Model,
			InTokens: req.Usage.Input, OutTokens: req.Usage.Output, CacheReadTokens: req.Usage.CacheRead,
			CacheWriteTokens: req.Usage.CacheCreation(), CacheWrite1hTokens: req.Usage.CacheWrite1h,
			ActiveMS: req.ActiveMS, USD: costUSD(priced), RateState: priced.State,
			Speed: k.Speed, ServiceTier: k.ServiceTier, InferenceGeo: k.InferenceGeo, CtxBand: k.CtxBand,
			Credited: k.Credited, Endpoint: k.Endpoint, RateDay: k.RateDay,
		}
		if !req.At.IsZero() {
			row.TS = costStamp(req.At)
		}
		if req.Usage.ThinkingMeasured {
			think := req.Usage.Thinking
			row.ThinkTokens = &think
		}
		a.requests = append(a.requests, costFoldRequest{row: row, kind: sc.kind, stepValue: row.Step, end: sc.end, endKnown: sc.endKnown})
	}
	sort.SliceStable(a.requests, func(i, j int) bool { return a.requests[i].row.TS < a.requests[j].row.TS })
}

// costScopeStepValue is a scope as a --step value: <formula>/<label stamped at close> for a step
// (empty while it has none, RL-95), the run-line name otherwise.
func costScopeStepValue(sc *costScope) string {
	if sc.kind != telemetry.ScopeStep {
		return sc.kind
	}
	if sc.label == nil || sc.label.StepLabel == "" {
		return ""
	}
	return sc.label.Formula + "/" + sc.label.StepLabel
}

// scopeCost is the one place a scope's cost.state is decided.
func (a *costAgentFold) scopeCost(sc *costScope) costFoldCost {
	key := sc.key()
	c := a.scopeCostOf(sc, key)
	if c.reason == telemetry.CostReasonHistoryExpired {
		a.historyExpired++
	}
	return c
}

func (a *costAgentFold) scopeCostOf(sc *costScope, key costScopeKey) costFoldCost {
	cm := a.commits[key]
	if c, ok := a.mem[key]; ok {
		if cm != nil {
			c.superseded = cm.superseded
		}
		return c
	}
	if cm != nil {
		return costCommitCost(cm, a.costMalformed > 0)
	}
	if a.historyExpiredScope(sc) {
		// Its commit was deleted by retention.
		return costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonHistoryExpired)
	}
	if !sc.owed {
		// Written before the rule, open or closed.
		return costNoFigure(telemetry.CostStateBeforeUpgrade, "")
	}
	return costNoFigure(telemetry.CostStateOpen, "")
}

// buildRows reads each row's facts off the records, keyed as the pairing loops key a row: the
// instance and the step id, created by whichever of its records comes first.
func (a *costAgentFold) buildRows(runs []*costRun, scopeOf map[costScopeKey]*costScope) {
	runOf := map[string]*costRun{}
	for _, r := range runs {
		runOf[r.instance] = r
	}
	type facts struct {
		row        *costFoldRow
		first, end *telemetry.StepEvent
	}
	byKey := map[string]*facts{}
	var order []*facts
	for i := range a.steps {
		ev := &a.steps[i]
		if ev.Event != telemetry.EventStepStart && ev.Event != telemetry.EventStepEnd {
			continue
		}
		k := ev.InstanceID + "\x00" + ev.StepID
		fc := byKey[k]
		if fc == nil {
			fc = &facts{row: &costFoldRow{agent: a.agent, instance: ev.InstanceID, stepID: ev.StepID}, first: ev}
			byKey[k] = fc
			order = append(order, fc)
		}
		switch ev.Event {
		case telemetry.EventStepStart:
			if ts, ok := costParseTS(ev.TS); ok && (!fc.row.hasStart || ts.Before(fc.row.start)) {
				fc.row.start, fc.row.hasStart = ts, true
			}
		case telemetry.EventStepEnd:
			fc.end = ev
		}
	}
	for _, fc := range order {
		row := fc.row
		row.kind = reportRowKindStep
		row.title, row.formula = fc.first.StepTitle, fc.first.Formula
		if fc.end != nil {
			row.label = fc.end.StepLabel
			if fc.end.StepTitle != "" {
				row.title = fc.end.StepTitle
			}
			if fc.end.Formula != "" {
				row.formula = fc.end.Formula
			}
			if ts, ok := costParseTS(fc.end.TS); ok {
				row.end, row.closed = ts, true
			}
			if row.stepID == "" && row.label == improvementStepLabel {
				row.kind = reportRowKindRunLine
			}
		}
		a.rows[row.key()] = row
		if row.kind == reportRowKindRunLine {
			continue // its cost is its run_lines entry's (buildLines)
		}
		sc := scopeOf[costScopeKey{instance: row.instance, scope: telemetry.ScopeStep, stepID: row.stepID}]
		if sc == nil || row.instance == "" {
			row.cost = costNoFigure(telemetry.CostStateBeforeUpgrade, "")
			continue
		}
		row.cost = a.scopeCost(sc)
		if fc.end == nil && sc.endKnown {
			if costEndedByBoundary(runOf[row.instance], sc) {
				row.ended, row.closed, row.end = true, true, sc.end
			} else {
				row.runWentOn, row.scopeEnd = true, sc.end
			}
		}
	}
}

// costEndedByBoundary says whether a cost_boundary, and not the next step or the run's end, closed
// the scope: the derived status ended.
func costEndedByBoundary(r *costRun, sc *costScope) bool {
	if r == nil {
		return false
	}
	for _, b := range r.boundaries {
		ts, ok := costParseTS(b.TS)
		if ok && ts.Equal(sc.end) && (b.StepID == sc.stepID || costRunEndingVerbs[b.Verb]) {
			return true
		}
	}
	return false
}

// buildLines lists every run-line scope Phase 2 derives, owed or not: one
// entry per run and line, the between-steps gaps of a run as one entry.
func (a *costAgentFold) buildLines(runs []*costRun) {
	sorted := append([]*costRun(nil), runs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].instance < sorted[j].instance })
	for _, r := range sorted {
		byScope := map[string]*costFoldLine{}
		var lines []*costFoldLine
		for _, sc := range r.scopes {
			if sc.kind == telemetry.ScopeStep {
				continue
			}
			l := byScope[sc.kind]
			if l == nil {
				l = &costFoldLine{agent: a.agent, instance: r.instance, scope: sc.kind}
				byScope[sc.kind] = l
				lines = append(lines, l)
			}
			l.gaps = append(l.gaps, costFoldGap{end: sc.end, endKnown: sc.endKnown, cost: a.scopeCost(sc)})
		}
		sort.SliceStable(lines, func(i, j int) bool { return costLineOrder[lines[i].scope] < costLineOrder[lines[j].scope] })
		a.lines = append(a.lines, lines...)

		row := a.rows[r.instance+"\x00"]
		if row == nil || row.kind != reportRowKindRunLine {
			continue
		}
		if l := byScope[telemetry.ScopeImprovement]; l != nil {
			// The row and its line are one scope, so they match a time range on one instant: the
			// scope's end, which is what was settled (Phase 2 ends it at the first improvement
			// step_end; a repeated af improvement complete writes a later one).
			row.cost = l.gaps[0].cost
			row.end, row.closed = l.gaps[0].end, l.gaps[0].endKnown
		} else if cm := a.commits[costScopeKey{instance: r.instance, scope: telemetry.ScopeImprovement}]; cm != nil {
			// A commit the run's records no longer derive a scope for. The row's cost is a run
			// line's, so the line is listed with the commit's own end, and the row and
			// its line are one object in every sum and time match.
			end, ok := costParseTS(cm.rec.ScopeEndTS)
			row.cost = costCommitCost(cm, a.costMalformed > 0)
			row.end, row.closed = end, ok
			a.lines = append(a.lines, &costFoldLine{agent: a.agent, instance: r.instance, scope: telemetry.ScopeImprovement,
				gaps: []costFoldGap{{end: end, endKnown: ok, cost: row.cost}}})
		} else if r.impEnd != nil && r.impEnd.CostRule > 0 {
			// The run has no window to open the improvement line in (no instance_end before it). It
			// is still owed a figure, so its line is listed and weakens every sum it is matched into
			// and coverage counts it under no_opening; it closed at the improvement record.
			row.cost = costNoFigure(telemetry.CostStateUnmeasured, telemetry.CostReasonNoOpening)
			a.lines = append(a.lines, &costFoldLine{agent: a.agent, instance: r.instance, scope: telemetry.ScopeImprovement,
				gaps: []costFoldGap{{end: row.end, endKnown: row.closed, cost: row.cost}}})
		} else {
			row.cost = costNoFigure(telemetry.CostStateBeforeUpgrade, "")
		}
	}
	for _, row := range a.rows {
		if row.kind == reportRowKindRunLine && row.cost.state == "" {
			row.cost = costNoFigure(telemetry.CostStateBeforeUpgrade, "")
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The report's fold
// ---------------------------------------------------------------------------------------------

// costReportAgents is RL-94's enumeration: the roster and the record files together, so a removed
// agent's records stay in the payload. With the roster unreadable the files alone are read, and the
// payload says so. --agent keeps today's acceptance and is read whether or not it has a file.
func costReportAgents(factoryRoot, agentFilter string) (agents []string, rosterRead bool, err error) {
	if agentFilter != "" {
		if _, err := telemetryReportAgents(factoryRoot, agentFilter); err != nil {
			return nil, false, err
		}
	}
	seen := map[string]bool{}
	add := func(name string) {
		if !seen[name] && config.ValidateAgentName(name) == nil {
			seen[name] = true
			agents = append(agents, name)
		}
	}
	cfg, cfgErr := config.LoadAgentConfig(config.AgentsConfigPath(factoryRoot))
	rosterRead = cfgErr == nil
	if rosterRead {
		for name := range cfg.Agents {
			add(name)
		}
	}
	files, err := telemetry.RecordAgents(config.TelemetryDir(factoryRoot))
	if err != nil {
		return nil, rosterRead, err
	}
	for _, name := range files {
		add(name)
	}
	if agentFilter != "" {
		add(agentFilter)
	}
	sort.Strings(agents)
	return agents, rosterRead, nil
}

// costReport is the one fold the JSON payload, the table and nothing else read (C-14).
type costReport struct {
	f         telemetryReportFilter
	now       time.Time
	pricer    *costPricer
	folds     []*costAgentFold
	stepValid bool

	rosterRead, finished bool

	rowCost map[*costFoldRow]costFoldCost
	lines   []costReportLine
	unattr  []costReportUnattr
	// modelUnknown: under --model, a scope the other four filters match is owed a figure and has
	// none, so it may hold that model's requests and the totals cannot be exact.
	modelUnknown bool
}

type costReportLine struct {
	line *costFoldLine
	gaps []costFoldGap
	cost costFoldCost
}

type costReportUnattr struct {
	worktree string
	cost     costFoldCost
	// sessions are the tied sessions merged into cost, each its own scope for coverage's counts.
	sessions []costFoldCost
}

// reportAgentRead is the part of one agent's history a report reads: no record file older than
// cutoff. cut says a file of the agent is older, so its history is not read whole.
type reportAgentRead struct {
	cutoff time.Time
	cut    bool
}

// reportReadPlan fits a report's read to reportReadBudget. Every agent is read from the cutoff
// the budget sets over the whole roster's files, except that under --agent X, X is read from the
// cutoff the budget sets over X's files alone: narrowing to one agent reads more of its history,
// never less. A read therefore holds at most two budgets, whatever the number of agents.
func reportReadPlan(dir string, agents []string, selected string) map[string]reportAgentRead {
	files := make(map[string][]os.FileInfo, len(agents))
	for _, agent := range agents {
		files[agent] = costHistoryFiles(dir, agent)
	}
	roster := reportReadCutoff(files, agents)
	plan := make(map[string]reportAgentRead, len(agents))
	for _, agent := range agents {
		cutoff := roster
		if agent == selected {
			cutoff = reportReadCutoff(files, []string{agent})
		}
		cut := false
		for _, info := range files[agent] {
			cut = cut || info.ModTime().Before(cutoff)
		}
		plan[agent] = reportAgentRead{cutoff: cutoff, cut: cut}
	}
	return plan
}

// reportReadCutoff takes the agents' files newest first while they fit in reportReadBudget and
// returns the instant just after the newest file that does not fit, so that file and every file as
// old are left unread. The zero time reads every file.
func reportReadCutoff(files map[string][]os.FileInfo, agents []string) time.Time {
	var all []os.FileInfo
	for _, agent := range agents {
		all = append(all, files[agent]...)
	}
	sort.Slice(all, func(i, j int) bool { return all[i].ModTime().After(all[j].ModTime()) })
	var held int64
	for _, info := range all {
		if held+info.Size() > reportReadBudget {
			return info.ModTime().Add(time.Nanosecond)
		}
		held += info.Size()
	}
	return time.Time{}
}

// foldTelemetryReport reads every enumerated agent in its own goroutine and keeps the agents whose
// fold finished before deadline, whole: an agent still reading is abandoned, never half-folded.
func foldTelemetryReport(factoryRoot string, f telemetryReportFilter, now, deadline time.Time, opts costFoldOpts) (*costReport, error) {
	agents, rosterRead, err := costReportAgents(factoryRoot, f.Agent)
	if err != nil {
		return nil, err
	}
	plan := reportReadPlan(config.TelemetryDir(factoryRoot), agents, f.Agent)
	gate, gateOK := (&costPass{root: factoryRoot}).gateInstant()
	requestsOf := ""
	if opts.requests {
		requestsOf = f.Instance
	}
	results := make([]*costAgentFold, len(agents))
	done := make(chan int, len(agents))
	for i, agent := range agents {
		go func(i int, agent string) {
			results[i] = costFoldAgent(factoryRoot, agent, plan[agent], now, deadline, gate, gateOK, requestsOf, opts.recordsOnly)
			done <- i
		}(i, agent)
	}
	finished := make([]bool, len(agents))
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	cut := false
	for n := 0; n < len(agents) && !cut; {
		select {
		case i := <-done:
			finished[i] = true
			n++
		case <-timer.C:
			cut = true
		}
	}

	rp := &costReport{f: f, now: now, pricer: newCostPricer(), rosterRead: rosterRead, finished: !cut,
		stepValid: f.Step == "" || validTelemetryStepFilter(f.Step), rowCost: map[*costFoldRow]costFoldCost{}}
	for i := range agents {
		if !finished[i] {
			continue
		}
		if err := results[i].err; err != nil {
			if rp.selected(agents[i]) {
				return nil, err
			}
			// Under --agent another agent is read only for filters.options. Its read failing
			// costs the picker that agent, said here, and never the filtered read.
			fmt.Fprintf(os.Stderr, "warning: %v; filters.options leaves %s out\n", err, agents[i])
			continue
		}
		rp.folds = append(rp.folds, results[i])
	}
	rp.match()
	return rp, nil
}

// selected says whether the read's agent filter names the agent: --agent X keeps today's
// acceptance, which read X alone, so only X's read problems reach the payload's state, stats,
// read_finished and retention. Every other agent an --agent read folds is folded for
// filters.options alone (factory-wide whatever the filter).
func (rp *costReport) selected(agent string) bool {
	return rp.f.Agent == "" || agent == rp.f.Agent
}

func (rp *costReport) runMatches(agent, instance string) bool {
	return (rp.f.Agent == "" || agent == rp.f.Agent) && (rp.f.Instance == "" || instance == rp.f.Instance)
}

// timeOK is DD:528: matched when it closed inside [since, until); what has not closed matches no range.
func (rp *costReport) timeOK(end time.Time, closed bool) bool {
	if !rp.f.hasSince() && !rp.f.hasUntil() {
		return true
	}
	if !closed {
		return false
	}
	if rp.f.hasSince() && end.Before(rp.f.Since) {
		return false
	}
	return !rp.f.hasUntil() || end.Before(rp.f.Until)
}

// matchRow applies every filter to a row: agent and instance as today, the model by
// its cells, the step by the label stamped at close or the run-line name,
// time by its close. unknown reports a row the other four filters match and the model
// filter cannot judge, because it is owed a figure and has none.
func (rp *costReport) matchRow(r *costFoldRow) (c costFoldCost, ok, unknown bool) {
	if !rp.runMatches(r.agent, r.instance) {
		return costFoldCost{}, false, false
	}
	if rp.f.Step != "" {
		if !rp.stepValid {
			return costFoldCost{}, false, false
		}
		switch r.kind {
		case reportRowKindRunLine:
			if rp.f.Step != improvementStepLabel {
				return costFoldCost{}, false, false
			}
		default:
			if r.label == "" || r.formula+"/"+r.label != rp.f.Step {
				return costFoldCost{}, false, false
			}
		}
	}
	if !rp.timeOK(r.timeEnd()) {
		return costFoldCost{}, false, false
	}
	c, ok = r.cost.narrowed(rp.f.Model)
	return c, ok, !ok && costModelUnknown(r.cost)
}

// costModelUnknown is a scope owed a figure that has none, so which models its
// requests reported is not known and a --model filter can neither list it nor rule it out.
func costModelUnknown(c costFoldCost) bool {
	return !c.figure && costRanksInSum(c)
}

func (rp *costReport) match() {
	for _, a := range rp.folds {
		for _, r := range a.rows {
			c, ok, unknown := rp.matchRow(r)
			if ok {
				rp.rowCost[r] = c
			}
			// A run_line row's cost is its line's, which the loop below judges.
			if unknown && r.kind == reportRowKindStep {
				rp.modelUnknown = true
			}
		}
		for _, l := range a.lines {
			if !rp.runMatches(l.agent, l.instance) || (rp.f.Step != "" && (!rp.stepValid || rp.f.Step != l.scope)) {
				continue
			}
			var kept []costFoldGap
			var costs []costFoldCost
			for _, g := range l.gaps {
				if !rp.timeOK(g.end, g.endKnown) {
					continue
				}
				c, ok := g.cost.narrowed(rp.f.Model)
				if !ok {
					rp.modelUnknown = rp.modelUnknown || costModelUnknown(g.cost)
					continue
				}
				g.cost = c
				kept = append(kept, g)
				costs = append(costs, c)
			}
			if len(kept) > 0 {
				rp.lines = append(rp.lines, costReportLine{line: l, gaps: kept, cost: costMerge(costs)})
			}
		}
	}
	// An unattributed line has no run, so any agent, instance or step filter leaves it out.
	if rp.f.Agent != "" || rp.f.Instance != "" || rp.f.Step != "" {
		return
	}
	byTree := map[string][]costFoldCost{}
	var trees []string
	for _, a := range rp.folds {
		for _, u := range a.unattr {
			if !rp.timeOK(u.end, u.endKnown) {
				continue
			}
			c, ok := u.cost.narrowed(rp.f.Model)
			if !ok {
				rp.modelUnknown = rp.modelUnknown || costModelUnknown(u.cost)
				continue
			}
			if _, seen := byTree[u.worktree]; !seen {
				trees = append(trees, u.worktree)
			}
			byTree[u.worktree] = append(byTree[u.worktree], c)
		}
	}
	sort.Strings(trees)
	for _, wt := range trees {
		rp.unattr = append(rp.unattr, costReportUnattr{worktree: wt, cost: costMerge(byTree[wt]), sessions: byTree[wt]})
	}
}

// rowOf is the matched cost of one row and whether it matched.
func (rp *costReport) rowOf(a *costAgentFold, instance, stepID string) (*costFoldRow, costFoldCost, bool) {
	r := a.rows[instance+"\x00"+stepID]
	if r == nil {
		return nil, costFoldCost{}, false
	}
	c, ok := rp.rowCost[r]
	return r, c, ok
}

// costJSON renders one cost object; parts are one entry per (part, reported_model).
func (rp *costReport) costJSON(c costFoldCost) telemetryCostJSON {
	return rp.costJSONOver(c, [][]costFoldCell{c.cells})
}

// costJSONOver renders a cost object whose figure is the cells of several sets (the totals over
// every contribution), folding each cell once into the total and its part without copying it.
func (rp *costReport) costJSONOver(c costFoldCost, sets [][]costFoldCell) telemetryCostJSON {
	out := telemetryCostJSON{State: c.state, Reason: costNullable(c.reason), SettledAt: costNullable(c.settledAt),
		Parts: []telemetryCostPartJSON{}}
	if !c.figure {
		return out
	}
	type pk struct{ part, model string }
	total := &costFig{}
	groups := map[pk]*costFig{}
	files := map[pk]*costTranscriptCount{}
	var keys []pk
	for _, cells := range sets {
		for i := range cells {
			cell := &cells[i]
			r := rp.pricer.of(cell.key)
			total.addRated(cell, r)
			k := pk{cell.part, cell.model}
			g := groups[k]
			if g == nil {
				g = &costFig{}
				groups[k] = g
				files[k] = newCostTranscriptCount(cell.part)
				keys = append(keys, k)
			}
			g.addRated(cell, r)
			files[k].add(cell)
		}
	}
	t := total.totalJSON()
	out.Total = &t
	sort.SliceStable(keys, func(i, j int) bool {
		if keys[i].part != keys[j].part {
			return costPartOrder[keys[i].part] < costPartOrder[keys[j].part]
		}
		return keys[i].model < keys[j].model
	})
	out.Parts = make([]telemetryCostPartJSON, 0, len(keys))
	for _, k := range keys {
		x := groups[k]
		out.Parts = append(out.Parts, telemetryCostPartJSON{
			Part: k.part, ReportedModel: k.model, InTokens: x.in, OutTokens: x.out, ThinkTokens: x.thinkTokens(),
			CacheReadTokens: x.cacheRead, CacheWriteTokens: x.cw5m + x.cw1h, CacheWrite1hTokens: x.cw1h,
			Requests: x.requests, Transcripts: files[k].value(), ActiveMS: x.active, USD: x.usd(),
			RateState: x.rateState(), ViaGateway: x.viaGateway,
		})
	}
	return out
}

func costNullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// costModels lists the reported models of a figure's cells, sorted.
func costModels(c costFoldCost) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, x := range c.cells {
		if !seen[x.model] {
			seen[x.model] = true
			out = append(out, x.model)
		}
	}
	sort.Strings(out)
	return out
}

// costContribution is one figure a sum is over: a kind-step row, a run line or an unattributed
// line (never the run_line row, whose figure is its line's).
type costContribution struct {
	agent, instance, kind, scope string
	row                          *costFoldRow
	cost                         costFoldCost
}

// contributions lists, in payload order, every matched object that carries a figure.
func (rp *costReport) contributions() []costContribution {
	return rp.contributionsOver(rp.sortedRowsByAgent())
}

// contributionsOver is contributions over each agent's sortedRows, taken once by the caller.
func (rp *costReport) contributionsOver(sorted [][]*costFoldRow) []costContribution {
	var out []costContribution
	for ai, a := range rp.folds {
		for _, r := range sorted[ai] {
			if c, ok := rp.rowCost[r]; ok && r.kind == reportRowKindStep && c.figure {
				out = append(out, costContribution{agent: a.agent, instance: r.instance, kind: reportRowKindStep, row: r, cost: c})
			}
		}
	}
	for _, l := range rp.lines {
		if l.cost.figure {
			out = append(out, costContribution{agent: l.line.agent, instance: l.line.instance, kind: reportRowKindRunLine,
				scope: l.line.scope, cost: l.cost})
		}
	}
	for _, u := range rp.unattr {
		if u.cost.figure {
			out = append(out, costContribution{kind: telemetry.ScopeUnattributed, cost: u.cost})
		}
	}
	return out
}

// sortedRowsByAgent is sortedRows for every folded agent, in fold order, the agents at once.
func (rp *costReport) sortedRowsByAgent() [][]*costFoldRow {
	sorted := make([][]*costFoldRow, len(rp.folds))
	costParallel(len(rp.folds), func(i int) { sorted[i] = rp.sortedRows(rp.folds[i]) })
	return sorted
}

// sortedRows is an agent's rows in the pairing loops' order: first record first.
func (rp *costReport) sortedRows(a *costAgentFold) []*costFoldRow {
	out := make([]*costFoldRow, 0, len(a.rows))
	idx := map[*costFoldRow]int{}
	seen := map[string]bool{}
	for i := range a.steps {
		ev := &a.steps[i]
		if ev.Event != telemetry.EventStepStart && ev.Event != telemetry.EventStepEnd {
			continue
		}
		k := ev.InstanceID + "\x00" + ev.StepID
		if seen[k] {
			continue
		}
		seen[k] = true
		if r := a.rows[k]; r != nil {
			idx[r] = len(out)
			out = append(out, r)
		}
	}
	return out
}

// costSessionCounts is RL-96's session figures over a set of cells.
type costSessionCounts struct {
	pane, nested map[string]bool
	graders      *costTranscriptCount
}

func (s *costSessionCounts) add(c *costFoldCell) {
	switch c.part {
	case telemetry.PartOwn:
		s.pane[c.session] = true
	case telemetry.PartNested:
		s.nested[c.session] = true
	case telemetry.PartGrading:
		s.graders.add(c)
	}
}

// graderRuns: a grading cell counts its grader runs in transcripts.
func (s *costSessionCounts) graderRuns() *int64 {
	return s.graders.value()
}

func newCostSessionCounts() *costSessionCounts {
	return &costSessionCounts{pane: map[string]bool{}, nested: map[string]bool{},
		graders: newCostTranscriptCount(telemetry.PartGrading)}
}

// costTranscriptCount counts one part's contributing files over cells. A cell names no
// file, so files are told apart by what the cell does name. An own cell is its session's one main
// transcript, so own cells of one session are one file however many there are. A sub-agent or nested
// cell holds files of one session, and a grading cell holds grader runs of one scope, since it has
// no session; two such cells of one session in one scope (one grader's requests on two
// rate days) may hold the same file, so their count is unknown, never a sum that may count a file
// twice. Sub-agent, nested and grading cells of different scopes are counted as different files.
type costTranscriptCount struct {
	part   string
	groups map[costTranscriptGroup]*costTranscriptCells
}

type costTranscriptGroup struct {
	scope   uint64
	session string
}

type costTranscriptCells struct {
	transcripts int64
	cells       int
}

func newCostTranscriptCount(part string) *costTranscriptCount {
	return &costTranscriptCount{part: part, groups: map[costTranscriptGroup]*costTranscriptCells{}}
}

func (t *costTranscriptCount) add(c *costFoldCell) {
	k := costTranscriptGroup{scope: c.scope, session: c.session}
	switch c.part {
	case telemetry.PartOwn:
		k.scope = 0
	case telemetry.PartGrading:
		k.session = ""
	}
	g := t.groups[k]
	if g == nil {
		g = &costTranscriptCells{}
		t.groups[k] = g
	}
	g.transcripts += c.transcripts
	g.cells++
}

func (t *costTranscriptCount) value() *int64 {
	var n int64
	for _, g := range t.groups {
		switch {
		case g.cells == 1:
			n += g.transcripts
		case t.part == telemetry.PartOwn:
			n++
		default:
			return nil
		}
	}
	return &n
}

// costModelFigs is a figure per reported model, filled cell by cell.
type costModelFigs map[string]*costFig

func (m costModelFigs) add(c *costFoldCell, r costRate) {
	x := m[c.model]
	if x == nil {
		x = &costFig{}
		m[c.model] = x
	}
	x.addRated(c, r)
}

// list is the models[] of RL-96, sorted by id.
func (m costModelFigs) list() []telemetryModelFigureJSON {
	models := make([]string, 0, len(m))
	for k := range m {
		models = append(models, k)
	}
	sort.Strings(models)
	out := make([]telemetryModelFigureJSON, 0, len(models))
	for _, k := range models {
		out = append(out, telemetryModelFigureJSON{ReportedModel: k, telemetryCostFigureJSON: m[k].figureJSON()})
	}
	return out
}

// breakdowns folds the contributions by agent, model, run and step. The
// unattributed lines are in by_model and totals and in no agent's or run's figures. Each
// cell is priced once and added to every figure it belongs to; none is copied.
func (rp *costReport) breakdowns(cs []costContribution) telemetryBreakdownsJSON {
	out := telemetryBreakdownsJSON{ByStep: []telemetryByStepJSON{}, ByRun: []telemetryByRunJSON{},
		ByAgent: []telemetryByAgentJSON{}, ByModel: []telemetryByModelJSON{}}

	type lineFig struct {
		scope string
		fig   *costFig
	}
	type runAcc struct {
		agent               string
		fig, steps, grading costFig
		models              costModelFigs
		lines               []lineFig
		counts              *costSessionCounts
	}
	agents, runs := map[string]*runAcc{}, map[string]*runAcc{}
	var agentOrder, runOrder []string
	byModel := costModelFigs{}
	type stepAcc struct {
		formula, label string
		fig            costFig
		duration       int64
		count          int
	}
	steps := map[string]*stepAcc{}
	var stepOrder []string
	accOf := func(m map[string]*runAcc, key, agent string, order *[]string) *runAcc {
		acc := m[key]
		if acc == nil {
			acc = &runAcc{agent: agent, models: costModelFigs{}, counts: newCostSessionCounts()}
			m[key] = acc
			*order = append(*order, key)
		}
		return acc
	}

	for _, c := range cs {
		var agent, run *runAcc
		var line *costFig
		if c.kind != telemetry.ScopeUnattributed {
			agent = accOf(agents, c.agent, c.agent, &agentOrder)
			run = accOf(runs, c.instance, c.agent, &runOrder)
			if c.kind != reportRowKindStep {
				line = &costFig{}
				run.lines = append(run.lines, lineFig{scope: c.scope, fig: line})
			}
		}
		// by_step is built from closed steps; an ended one is out.
		var step *stepAcc
		if r := c.row; c.kind == reportRowKindStep && r != nil && r.closed && !r.ended && r.label != "" {
			k := r.formula + "/" + r.label
			step = steps[k]
			if step == nil {
				step = &stepAcc{formula: r.formula, label: r.label}
				steps[k] = step
				stepOrder = append(stepOrder, k)
			}
			// OD-2: the stamps rule; a close with no step_start adds no duration.
			if r.hasStart {
				step.duration += r.end.Sub(r.start).Milliseconds()
				step.count++
			}
		}
		for i := range c.cost.cells {
			cell := &c.cost.cells[i]
			r := rp.pricer.of(cell.key)
			byModel.add(cell, r)
			if step != nil {
				step.fig.addRated(cell, r)
			}
			if agent == nil {
				continue
			}
			for _, acc := range []*runAcc{agent, run} {
				acc.fig.addRated(cell, r)
				acc.models.add(cell, r)
				acc.counts.add(cell)
			}
			if line != nil {
				line.addRated(cell, r)
			} else {
				run.steps.addRated(cell, r)
			}
			if cell.part == telemetry.PartGrading {
				run.grading.addRated(cell, r)
			}
		}
	}

	sort.Strings(agentOrder)
	for _, name := range agentOrder {
		acc := agents[name]
		out.ByAgent = append(out.ByAgent, telemetryByAgentJSON{Agent: name, telemetryCostFigureJSON: acc.fig.figureJSON(),
			PaneSessions: len(acc.counts.pane), NestedSessions: len(acc.counts.nested), GraderRuns: acc.counts.graderRuns(),
			ActiveMS: acc.fig.active, Models: acc.models.list()})
	}
	models := make([]string, 0, len(byModel))
	for m := range byModel {
		models = append(models, m)
	}
	sort.Strings(models)
	for _, m := range models {
		x := byModel[m]
		out.ByModel = append(out.ByModel, telemetryByModelJSON{ReportedModel: m, telemetryCostFigureJSON: x.figureJSON(), ActiveMS: x.active})
	}
	sort.Strings(runOrder)
	out.ByRun = make([]telemetryByRunJSON, len(runOrder))
	costParallel(len(runOrder), func(i int) {
		inst := runOrder[i]
		acc := runs[inst]
		lines := make([]telemetryRunLineFigureJSON, 0, len(acc.lines))
		for _, l := range acc.lines {
			lines = append(lines, telemetryRunLineFigureJSON{Scope: l.scope, telemetryCostFigureJSON: l.fig.figureJSON()})
		}
		out.ByRun[i] = telemetryByRunJSON{InstanceID: inst, Agent: acc.agent, telemetryCostFigureJSON: acc.fig.figureJSON(),
			PaneSessions: len(acc.counts.pane), NestedSessions: len(acc.counts.nested), GraderRuns: acc.counts.graderRuns(),
			ActiveMS: acc.fig.active, Models: acc.models.list(),
			Steps: acc.steps.figureJSON(), Lines: lines, Grading: acc.grading.figureJSON()}
	})
	sort.Strings(stepOrder)
	for _, k := range stepOrder {
		acc := steps[k]
		out.ByStep = append(out.ByStep, telemetryByStepJSON{Formula: acc.formula, StepLabel: acc.label,
			telemetryCostFigureJSON: acc.fig.figureJSON(), DurationMS: acc.duration, Count: acc.count})
	}
	return out
}

// matchedObjects lists, once each, the scopes coverage and totals count: kind-step rows and each
// matched gap of a run line (the improvement once, as its line), each with the instant it closed.
type costMatched struct {
	cost     costFoldCost
	end      time.Time
	endKnown bool
	row      *costFoldRow
}

func (rp *costReport) matchedObjects() []costMatched {
	return rp.matchedObjectsOver(rp.sortedRowsByAgent())
}

// matchedObjectsOver is matchedObjects over each agent's sortedRows, taken once by the caller.
func (rp *costReport) matchedObjectsOver(sorted [][]*costFoldRow) []costMatched {
	var out []costMatched
	for ai := range rp.folds {
		for _, r := range sorted[ai] {
			c, ok := rp.rowCost[r]
			if !ok || r.kind != reportRowKindStep {
				continue
			}
			end, known := r.timeEnd()
			out = append(out, costMatched{cost: c, end: end, endKnown: known, row: r})
		}
	}
	// A between-steps line is one scope per gap, so each matched gap is its own object
	// with its own state, reason and close; a sum over the gaps ranks them exactly as their merge.
	for _, l := range rp.lines {
		for _, g := range l.gaps {
			out = append(out, costMatched{cost: g.cost, end: g.end, endKnown: g.endKnown})
		}
	}
	return out
}

// totals: nothing matched is exact zeros; matched objects
// none of which carries a figure is no figure; otherwise the sum of every contributing cell, in the
// weakest state of every matched member owed a figure, with a figure or not.
//
// Under --model, a scope owed a figure that has none and matches the other filters is one more
// member, unmeasured, because whether it holds the model's requests is not known. A read that
// did not finish and summed nothing has no figure at all: zeros beside unmeasured would read as a
// measured nothing. Exact zeros are a finished read's.
//
// The cells are returned as the contributions' own sets, so a sum over the whole store copies none
// of them.
func (rp *costReport) totals(cs []costContribution, matched []costMatched) (costFoldCost, [][]costFoldCell) {
	members := make([]costFoldCost, 0, len(matched)+len(rp.unattr)+1)
	for _, m := range matched {
		members = append(members, m.cost)
	}
	for _, u := range rp.unattr {
		members = append(members, u.cost)
	}
	if rp.modelUnknown {
		members = append(members, costNoFigure(telemetry.CostStateUnmeasured, ""))
	}
	if len(cs) == 0 {
		if len(members) == 0 {
			if !rp.readFinished() {
				return costNoFigure(telemetry.CostStateUnmeasured, ""), nil
			}
			return costFoldCost{state: telemetry.CostStateExact, figure: true}, nil
		}
		return costNoFigure(costNoFigureState(members), ""), nil
	}
	out := costFoldCost{figure: true}
	// The state ranks every matched member owed a figure, the figure sums those that have one.
	out.state, _ = costWeakest(members)
	out.state = rp.finalUnlessCut(out.state)
	sets := make([][]costFoldCell, 0, len(cs))
	for _, c := range cs {
		if c.cost.settledAt > out.settledAt {
			out.settledAt = c.cost.settledAt
		}
		sets = append(sets, c.cost.cells)
	}
	return out, sets
}

// finalUnlessCut: a total over a read that did not finish is not final whatever its members
// say, so one that would read exact reads unmeasured (no reason, as totals have none); its
// figure stays the sum over the agents read whole. Exact zeros hold for a finished read.
func (rp *costReport) finalUnlessCut(state string) string {
	if state == telemetry.CostStateExact && !rp.readFinished() {
		return telemetry.CostStateUnmeasured
	}
	return state
}

// options are the values present in the retained records, factory-wide whatever the filter
// (RL-97): a picker offers what can be chosen, not what this read matched.
func (rp *costReport) options() telemetryFilterOptionsJSON {
	out := telemetryFilterOptionsJSON{Agents: []string{}, Models: []string{}, Runs: []string{},
		Steps: []telemetryStepOptionJSON{}, RunLines: []string{}}
	models, runs, lines := map[string]bool{}, map[string]bool{}, map[string]bool{}
	type stepOpt struct {
		opt telemetryStepOptionJSON
		at  time.Time
		row string
	}
	steps := map[string]*stepOpt{}
	addModels := func(c costFoldCost) {
		if c.figure {
			for _, x := range c.cells {
				models[x.model] = true
			}
		}
	}
	for _, a := range rp.folds {
		if a.hasRecords {
			out.Agents = append(out.Agents, a.agent)
		}
		for _, id := range a.instances {
			runs[id] = true
		}
		for _, r := range a.rows {
			addModels(r.cost)
			if r.kind != reportRowKindStep || r.label == "" || !r.closed || r.ended {
				continue
			}
			v := r.formula + "/" + r.label
			if !validTelemetryStepFilter(v) {
				continue
			}
			// The latest close's title; closes in one millisecond go to the row that sorts first,
			// because the rows come out of a map.
			row := a.agent + "\x00" + r.key()
			if s := steps[v]; s == nil || r.end.After(s.at) || (r.end.Equal(s.at) && row < s.row) {
				steps[v] = &stepOpt{opt: telemetryStepOptionJSON{Value: v, Formula: r.formula, Label: r.label, Title: r.title}, at: r.end, row: row}
			}
		}
		for _, l := range a.lines {
			lines[l.scope] = true
			for _, g := range l.gaps {
				addModels(g.cost)
			}
		}
		for _, u := range a.unattr {
			addModels(u.cost)
		}
	}
	for _, set := range []struct {
		m   map[string]bool
		out *[]string
	}{{models, &out.Models}, {runs, &out.Runs}, {lines, &out.RunLines}} {
		for k := range set.m {
			*set.out = append(*set.out, k)
		}
		sort.Strings(*set.out)
	}
	values := make([]string, 0, len(steps))
	for v := range steps {
		values = append(values, v)
	}
	sort.Strings(values)
	for _, v := range values {
		out.Steps = append(out.Steps, steps[v].opt)
	}
	return out
}

// noRateModels is computed over the matched cells.
func (rp *costReport) noRateModels(cs []costContribution) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range cs {
		for _, x := range c.cost.cells {
			if r := rp.pricer.of(x.key); !r.priced && costModelNoRate[r.reason] && !seen[x.model] {
				seen[x.model] = true
				out = append(out, x.model)
			}
		}
	}
	sort.Strings(out)
	return out
}

// coverage is computed over what this read matched; retention is per enumerated agent.
func (rp *costReport) coverage(cs []costContribution, matched []costMatched) telemetryCoverageJSON {
	cov := telemetryCoverageJSON{RosterRead: rp.rosterRead, ReadFinished: rp.readFinished(), Retention: []telemetryRetentionJSON{}}
	var oldestPending time.Time
	overCap, overCapKnown := 0, true
	var seen costSeenSum
	for _, m := range matched {
		c := m.cost
		switch c.state {
		case telemetry.CostStateExact:
			cov.ScopesByState.Exact++
		case telemetry.CostStateSettling:
			cov.ScopesByState.Settling++
			cov.PendingScopes++
			if m.endKnown && (oldestPending.IsZero() || m.end.Before(oldestPending)) {
				oldestPending = m.end
			}
			if !c.figure {
				cov.NotComputedScopes++
			}
		case telemetry.CostStateOpen:
			cov.ScopesByState.Open++
		case telemetry.CostStateBeforeUpgrade:
			cov.ScopesByState.BeforeUpgrade++
		case telemetry.CostStatePartial:
			cov.ScopesByState.Partial++
		case telemetry.CostStateUnverified:
			cov.ScopesByState.Unverified++
		case telemetry.CostStateUnmeasured:
			cov.ScopesByState.Unmeasured++
		}
		if !c.figure {
			cov.NoFigureByReason.add(c.reason)
		}
		if m.row != nil && m.row.runWentOn {
			cov.UnclosedStepsInContinuedRuns++
		}
		cov.SupersededCommits += c.superseded
		if c.overCap {
			overCap++
		}
		seen.add(c.seen)
	}
	for _, u := range rp.unattr {
		for _, c := range u.sessions {
			cov.SupersededCommits += c.superseded
			if c.overCap {
				overCap++
			}
			seen.add(c.seen)
		}
	}
	cov.HeadlessUnattributedSessions, cov.OneSidedSessions = seen.counts()
	if !oldestPending.IsZero() {
		age := rp.now.Sub(oldestPending).Milliseconds()
		cov.OldestPendingAgeMS = &age
	}
	for _, a := range rp.folds {
		for _, r := range a.rows {
			// Step rows only: the improvement row is a run line's, counted under scopes_by_state.
			if c, ok := rp.rowCost[r]; ok && r.kind == reportRowKindStep && c.state == telemetry.CostStateBeforeUpgrade {
				cov.BeforeUpgradeSteps++
			}
		}
		if !rp.selected(a.agent) {
			continue // retention is per agent the read selects (RL-94, RL-110)
		}
		if a.overCapUnknown {
			overCapKnown = false
		}
		// DD:307: an interval recording was off for has no label and no cell, so only the run and
		// time filters can match it.
		if rp.f.Step == "" && rp.f.Model == "" {
			for _, off := range a.offIntervals {
				if rp.runMatches(a.agent, off.instance) && rp.timeOK(off.end, off.endKnown) {
					cov.RecordingOffIntervals++
				}
			}
		}
		cov.Retention = append(cov.Retention, a.retention)
		for _, ts := range []*string{a.retention.Steps.OldestRetainedTS, a.retention.Cost.OldestRetainedTS} {
			if ts != nil && (cov.OldestRetainedTS == nil || *ts < *cov.OldestRetainedTS) {
				v := *ts
				cov.OldestRetainedTS = &v
			}
		}
	}
	if overCapKnown {
		cov.OverCapScopes = &overCap
	}
	for _, c := range cs {
		for _, x := range c.cost.cells {
			if x.endpoint == "" {
				cov.CellsWithoutEndpoint++
			}
			if x.model == telemetry.ModelUnrecognised {
				cov.UnrecognisedIDs++
			}
		}
	}
	return cov
}

func (n *telemetryNoFigureByReasonJSON) add(reason string) {
	switch reason {
	case telemetry.CostReasonTranscriptExpired:
		n.TranscriptExpired++
	case telemetry.CostReasonNoOpening:
		n.NoOpening++
	case telemetry.CostReasonOpenedBeforeRecording:
		n.OpenedBeforeRecording++
	case telemetry.CostReasonUnverifiedShape:
		n.UnverifiedShape++
	case telemetry.CostReasonForcedHorizon:
		n.ForcedHorizon++
	case telemetry.CostReasonTranscriptNotFound:
		n.TranscriptNotFound++
	case telemetry.CostReasonHistoryExpired:
		n.HistoryExpired++
	}
}

// requestRows applies the row filters to --requests' rows.
func (rp *costReport) requestRows() []telemetryRequestJSON {
	out := []telemetryRequestJSON{}
	for _, a := range rp.folds {
		if rp.f.Agent != "" && a.agent != rp.f.Agent {
			continue
		}
		for _, r := range a.requests {
			if rp.f.Model != "" && r.row.ReportedModel != rp.f.Model {
				continue
			}
			if rp.f.Step != "" && (!rp.stepValid || r.stepValue != rp.f.Step) {
				continue
			}
			if !rp.timeOK(r.end, r.endKnown) {
				continue
			}
			out = append(out, r.row)
		}
	}
	return out
}

// ---------------------------------------------------------------------------------------------
// The payload
// ---------------------------------------------------------------------------------------------

// fill sets every key the fold owns; rows are the caller's, because their
// legacy columns come from the existing pairing loop.
//
// Each key is computed from the fold alone and written to its own field of out, so the keys are
// computed at once; none of them writes the fold.
func (rp *costReport) fill(out *telemetryReportJSON) {
	var wg sync.WaitGroup
	async := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}
	async(func() {
		out.Filters = telemetryFiltersJSON{Agent: rp.f.Agent, Instance: rp.f.Instance, Model: rp.f.Model, Step: rp.f.Step,
			Since: costInstantJSON(rp.f.Since, rp.f.hasSince()), Until: costInstantJSON(rp.f.Until, rp.f.hasUntil()), Options: rp.options()}
	})
	async(func() {
		out.RunLines = make([]telemetryRunLineJSON, len(rp.lines))
		costParallel(len(rp.lines), func(i int) {
			l := rp.lines[i]
			out.RunLines[i] = telemetryRunLineJSON{Agent: l.line.agent, InstanceID: l.line.instance,
				Scope: l.line.scope, Cost: rp.costJSON(l.cost)}
		})
	})
	async(func() {
		out.Unattributed = make([]telemetryUnattributedJSON, 0, len(rp.unattr))
		for _, u := range rp.unattr {
			out.Unattributed = append(out.Unattributed, telemetryUnattributedJSON{Worktree: u.worktree, Cost: rp.costJSON(u.cost)})
		}
		out.Requests = rp.requestRows()
	})
	out.Definitions = telemetryDefinitionsJSON{Cost: telemetryDefinitionCost, AtClose: telemetryDefinitionAtClose,
		StepLabel: telemetryDefinitionStepLabel, StepOptions: telemetryDefinitionStepOptions, Requests: telemetryDefinitionRequests}

	sorted := rp.sortedRowsByAgent()
	var (
		cs      []costContribution
		matched []costMatched
		listed  sync.WaitGroup
	)
	listed.Add(1)
	go func() {
		defer listed.Done()
		matched = rp.matchedObjectsOver(sorted)
	}()
	cs = rp.contributionsOver(sorted)
	async(func() { out.Breakdowns = rp.breakdowns(cs) })
	async(func() {
		out.Rates = telemetryRatesJSON{AsOf: cost.Rates.AsOf, NoRateModels: rp.noRateModels(cs)}
	})
	listed.Wait()
	async(func() { out.Totals = rp.costJSONOver(rp.totals(cs, matched)) })
	out.Coverage = rp.coverage(cs, matched)
	wg.Wait()
}

// costInstantJSON echoes a filter instant in the records' own layout, or at its own precision
// when it is finer than their millisecond: the echo is the instant applied. Unset is null.
func costInstantJSON(t time.Time, set bool) *string {
	if !set {
		return nil
	}
	s := costStamp(t)
	if !t.Equal(t.Truncate(time.Millisecond)) {
		s = t.UTC().Format(time.RFC3339Nano)
	}
	return &s
}

// agentRecords are the step records an agent's legacy rows are paired from: --instance narrows
// them before the pairing, exactly as the read filter did before the fold existed.
func (rp *costReport) agentRecords(a *costAgentFold) []telemetry.StepEvent {
	if rp.f.Instance == "" {
		return a.steps
	}
	out := make([]telemetry.StepEvent, 0)
	for i := range a.steps {
		if a.steps[i].InstanceID == rp.f.Instance {
			out = append(out, a.steps[i])
		}
	}
	return out
}

// retentionUnread says whether an agent this read selects has a retention record that did not read.
func (rp *costReport) retentionUnread() bool {
	for _, a := range rp.folds {
		if rp.selected(a.agent) && a.retentionUnread {
			return true
		}
	}
	return false
}

// readFinished is coverage.read_finished: every agent the read selects was read whole,
// inside both the time bound and reportReadBudget.
func (rp *costReport) readFinished() bool {
	return !rp.timeCut() && !rp.budgetCut()
}

// timeCut says the bound ended the read before every agent it selects, and a --requests list it
// owes, was read whole (a short list is an unfinished read). Under --agent X that is X alone
// (RL-94): X is always enumerated, so it was read whole exactly when its fold is kept; another
// agent cut costs filters.options that agent and nothing else.
func (rp *costReport) timeCut() bool {
	if !rp.finished && (rp.f.Agent == "" || !rp.hasFold(rp.f.Agent)) {
		return true
	}
	for _, a := range rp.folds {
		if rp.selected(a.agent) && a.requestsCut {
			return true
		}
	}
	return false
}

// budgetCut says reportReadBudget left a record file of an agent the read selects unread.
func (rp *costReport) budgetCut() bool {
	for _, a := range rp.folds {
		if rp.selected(a.agent) && a.budgetCut {
			return true
		}
	}
	return false
}

// unfinishedNote says, a line per cause, why the read is not whole.
func (rp *costReport) unfinishedNote() string {
	var note string
	if rp.budgetCut() {
		note += fmt.Sprintf("The records are more than one read holds (%d MiB), so only the newest were read: older steps are missing and the totals cover part of the history.\n",
			reportReadBudget>>20)
	}
	if rp.timeCut() {
		note += fmt.Sprintf("The read did not finish inside %s; only the agents read whole are shown.\n", reportSelfBound)
	}
	return note
}

func (rp *costReport) hasFold(agent string) bool {
	for _, a := range rp.folds {
		if a.agent == agent {
			return true
		}
	}
	return false
}

// reportState is the payload's top-level state: degraded when records were lost or the read did
// not finish, otherwise ok.
func (rp *costReport) reportState() string {
	st := rp.readStats()
	if st.Malformed > 0 || st.Dropped > 0 || !rp.readFinished() || rp.retentionUnread() {
		return telemetryStateDegraded
	}
	return telemetryStateOK
}

// readStats sums the read stats of the agents this read selects.
func (rp *costReport) readStats() telemetry.ReadStats {
	var st telemetry.ReadStats
	for _, a := range rp.folds {
		if !rp.selected(a.agent) {
			continue
		}
		st.Malformed += a.stats.Malformed
		st.Dropped += a.stats.Dropped
		st.DroppedUnexported += a.stats.DroppedUnexported
	}
	return st
}

// endedDurationMS is an ended row's duration: from its earliest step_start to the boundary that
// closed it, frozen there rather than ageing like an open row's.
func (r *costFoldRow) endedDurationMS() (int, bool) {
	if !r.ended || !r.hasStart {
		return 0, false
	}
	return int(r.end.Sub(r.start).Milliseconds()), true
}

// decorateJSONRow adds the #780 Phase 3 row keys, each null when absent.
func (rp *costReport) decorateJSONRow(row *telemetryReportRowJSON, r *costFoldRow, c costFoldCost) {
	row.Kind = r.kind
	row.StepID = costNullable(r.stepID)
	row.StepLabel = costNullable(r.label)
	row.StepTitle = costNullable(r.title)
	row.Formula = costNullable(r.formula)
	if r.hasStart {
		row.StartTS = costNullable(costStamp(r.start))
	}
	if r.closed {
		row.EndTS = costNullable(costStamp(r.end))
	}
	row.Profile = costNullable(row.Model)
	row.Models = costModels(c)
	row.Cost = rp.costJSON(c)
	// ended, for a step a cost_boundary closed with no step_end, outranks open and INTERRUPTED:
	// the boundary is the later, more definite fact.
	if r.ended {
		row.legacyStatus = row.Status
		row.Status = reportRowStatusEnded
		if ms, ok := r.endedDurationMS(); ok {
			row.DurationMS = ms
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The verbs' side: the filter flags and the read trigger
// ---------------------------------------------------------------------------------------------

// telemetryReportFilterFromFlags reads the report's filter and --requests. Every refusal is
// RL-83's: an instant that does not parse, --since after --until, --requests without exactly one
// --instance. None echoes the rejected value, because the message reaches a browser.
func telemetryReportFilterFromFlags(cmd *cobra.Command) (telemetryReportFilter, bool, error) {
	var f telemetryReportFilter
	f.Agent, _ = cmd.Flags().GetString("agent")
	f.Instance, _ = cmd.Flags().GetString("instance")
	f.Model, _ = cmd.Flags().GetString("model")
	f.Step, _ = cmd.Flags().GetString("step")
	since, _ := cmd.Flags().GetString("since")
	until, _ := cmd.Flags().GetString("until")
	requests, _ := cmd.Flags().GetBool("requests")
	var err error
	if f.Since, err = telemetryReportInstant("--since", since); err != nil {
		return f, false, err
	}
	if f.Until, err = telemetryReportInstant("--until", until); err != nil {
		return f, false, err
	}
	f.sinceSet, f.untilSet = since != "", until != ""
	// Equal instants are not refused: [t, t) is the empty window.
	if f.hasSince() && f.hasUntil() && f.Since.After(f.Until) {
		return f, false, fmt.Errorf("--since is after --until")
	}
	if requests && (f.Instance == "" || strings.Contains(f.Instance, ",")) {
		return f, false, fmt.Errorf("--requests needs exactly one --instance")
	}
	return f, requests, nil
}

// telemetryReportInstant parses RFC 3339 with or without fractional seconds. The instant
// keeps its precision: truncated to the records' millisecond, --until would leave out a close
// before it and --since keep one after it.
func telemetryReportInstant(flag, v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s is not an RFC 3339 instant", flag)
	}
	return t.UTC(), nil
}

// reportEmitReserveDivisor keeps 1/reportEmitReserveDivisor of reportSelfBound back from the read
// trigger and the fold, for building and writing the payload. At ten times this factory's retained
// records the rows encode to about 510 MB in 0.46-0.63 s after a fold of about 1.2 s (18 cores,
// 2026-11-22), so a fold allowed the whole bound would hand the console its payload after the
// bound it says it kept, and past the console's 5 s timeout.
const reportEmitReserveDivisor = 4

// reportReadDeadline is the instant the report's read trigger and fold must be done by, for a
// verb entered at entry.
func reportReadDeadline(entry time.Time) time.Time {
	return entry.Add(reportSelfBound - reportSelfBound/reportEmitReserveDivisor)
}

// reportInstanceAgents lists the agents of all whose step records hold instance, or reports false
// when deadline comes first. Finding out reads each agent's step history whole, so the search is
// abandoned at the deadline instead of awaited; a read writes nothing, so abandoning one only
// discards its work.
func reportInstanceAgents(dir string, all []string, instance string, deadline time.Time) ([]string, bool) {
	got := make(chan []string, 1)
	go func() {
		var agents []string
		for _, agent := range all {
			if !time.Now().Before(deadline) {
				return
			}
			recs, _, err := telemetry.ReadEvents(dir, telemetry.Filter{Agent: agent, InstanceID: instance})
			if err == nil && len(recs) > 0 {
				agents = append(agents, agent)
			}
		}
		got <- agents
	}()
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case agents := <-got:
		return agents, true
	case <-timer.C:
		return nil, false
	}
}

// settleReportRead is the report's read trigger: with the gate on, the final scopes inside
// the read's own filter are committed through Phase 2's settle inside costReadSettleSlice, or by
// readDeadline when that comes first, before the payload is built; with it off nothing is written,
// and the fold computes what is pending in memory. The filter narrows to agents, the unit a pass
// settles: --agent X settles X, --instance I the agents whose step records hold I, anything else
// the whole roster, oldest bound first. An agent's pass stops at the deadline wherever it is
// (readCut). A pass that commits nothing writes nothing once the agent has a read bound
// (readTrigger), so a second read finds the store as the first left it.
func settleReportRead(factoryRoot string, f telemetryReportFilter, gateOn bool, readDeadline time.Time) {
	if !gateOn {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "warning: could not settle cost telemetry: %v\n", r)
		}
	}()
	now := time.Now().UTC()
	deadline := time.Now().Add(costReadSettleSlice)
	if readDeadline.Before(deadline) {
		deadline = readDeadline
	}
	dir := config.TelemetryDir(factoryRoot)
	var agents []string
	switch {
	case f.Agent != "":
		// An invalid name is the payload's error to report (telemetryReportAgents), not the settle's.
		if config.ValidateAgentName(f.Agent) != nil {
			return
		}
		agents = []string{f.Agent}
	case f.Instance != "":
		all, _, err := costReportAgents(factoryRoot, "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not list the agents to settle cost telemetry for: %v\n", err)
			return
		}
		var found bool
		if agents, found = reportInstanceAgents(dir, all, f.Instance, deadline); !found {
			return
		}
	default:
		agents = costRosterOldestFirst(dir, "")
	}
	for _, agent := range agents {
		if !time.Now().Before(deadline) {
			return
		}
		res, err := settleAgentScopesForRead(factoryRoot, agent, now, deadline)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: could not settle %s cost telemetry: %v\n", agent, err)
		}
		for _, w := range res.Warnings {
			fmt.Fprintf(os.Stderr, "warning: %s\n", w)
		}
	}
}

// ---------------------------------------------------------------------------------------------
// The table's side: the same fold, spelled for a terminal
// ---------------------------------------------------------------------------------------------

// decorateTableRow fills a row's cost columns: the cost state, the tokens of cost.total and its
// dollars at six places. A cost with no figure prints "-" in every figure column, never
// a zero.
func (rp *costReport) decorateTableRow(row *telemetryReportRow, r *costFoldRow, c costFoldCost) {
	row.cost = c.state
	row.in, row.out, row.cacheRead, row.cacheWrite, row.usd = "-", "-", "-", "-", "-"
	if c.figure {
		x := costFigOf(rp.pricer, c.cells)
		fig := x.figureJSON()
		row.in = fmt.Sprint(fig.InTokens)
		row.out = fmt.Sprint(fig.OutTokens)
		row.cacheRead = fmt.Sprint(fig.CacheReadTokens)
		row.cacheWrite = fmt.Sprint(fig.CacheWriteTokens)
		row.usd = costTableUSD(fig)
	}
	if r.ended {
		row.status = reportRowStatusEnded
		if ms, ok := r.endedDurationMS(); ok {
			row.duration = formatDurationMS(ms)
		}
	}
}

// costTableUSD is a figure's dollars as the table prints them: six places with a "$"
// when every cell priced, otherwise the reason there is no sum.
func costTableUSD(fig telemetryCostFigureJSON) string {
	switch {
	case fig.USD != nil:
		return "$" + *fig.USD
	case fig.RateState == telemetry.RateStatePartial:
		return "partial"
	default:
		return "no rate"
	}
}

// costTableNoFigureLine is the totals block's one line when no matched scope has a figure.
const costTableNoFigureLine = "total: no figure is settled yet"

// writeTableTotals is the totals block: a "Totals" line, then one line per agent,
// model and run of the JSON's breakdowns. Each line starts with "total", never with an agent name,
// because a line that starts with one reads as a row to every consumer of this table.
func (rp *costReport) writeTableTotals(buf *bytes.Buffer) {
	fmt.Fprintln(buf, "Totals")
	b := rp.breakdowns(rp.contributions())
	if len(b.ByAgent) == 0 && len(b.ByModel) == 0 && len(b.ByRun) == 0 {
		// Never a bare header. The line keeps RL-105's form: it starts
		// with "total".
		fmt.Fprintln(buf, costTableNoFigureLine)
		return
	}
	line := func(dim, name string, fig telemetryCostFigureJSON) {
		fmt.Fprintf(buf, "total %s %s in=%d out=%d cache_read=%d cache_write=%d usd=%s\n",
			dim, name, fig.InTokens, fig.OutTokens, fig.CacheReadTokens, fig.CacheWriteTokens, costTableUSD(fig))
	}
	for _, e := range b.ByAgent {
		line("agent", e.Agent, e.telemetryCostFigureJSON)
	}
	for _, e := range b.ByModel {
		line("model", e.ReportedModel, e.telemetryCostFigureJSON)
	}
	for _, e := range b.ByRun {
		line("run", e.InstanceID, e.telemetryCostFigureJSON)
	}
}

// ---------------------------------------------------------------------------------------------
// The human status's side
// ---------------------------------------------------------------------------------------------

// printCostCoverageStatus prints the pending-settle counts of coverage and the retention lines on
// the human status, gate on, before the config layer's early returns, so a factory with no
// telemetry.json shows them. The status is not a read trigger: it folds the records alone,
// reads no transcript and writes nothing, so a scope still owed counts as not yet final. A fold it
// cannot finish costs these lines a warning, never the verb.
func printCostCoverageStatus(factoryRoot string) {
	now := time.Now().UTC()
	rp, err := foldTelemetryReport(factoryRoot, telemetryReportFilter{}, now, time.Now().Add(reportSelfBound), costFoldOpts{recordsOnly: true})
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: could not read the cost records: %v\n", err)
		return
	}
	cov := rp.coverage(rp.contributions(), rp.matchedObjects())
	if !cov.ReadFinished {
		fmt.Fprintf(os.Stderr, "warning: the counts below cover part of the cost records. %s", rp.unfinishedNote())
	}
	if st := rp.readStats(); st.Malformed > 0 {
		// The counts below leave out what those lines held; saying nothing would present them as whole.
		fmt.Fprintf(os.Stderr, "warning: %d unreadable telemetry record lines were skipped; the counts below leave them out\n", st.Malformed)
	}
	pending := fmt.Sprintf("cost: %d scopes not yet final", cov.PendingScopes)
	if cov.OldestPendingAgeMS != nil {
		pending += fmt.Sprintf(", the oldest closed %s ago", (time.Duration(*cov.OldestPendingAgeMS) * time.Millisecond).Round(time.Second))
	}
	fmt.Println(pending)

	n := cov.NoFigureByReason
	var reasons []string
	for _, r := range []struct {
		name  string
		count int
	}{
		{telemetry.CostReasonTranscriptExpired, n.TranscriptExpired}, {telemetry.CostReasonNoOpening, n.NoOpening},
		{telemetry.CostReasonOpenedBeforeRecording, n.OpenedBeforeRecording}, {telemetry.CostReasonUnverifiedShape, n.UnverifiedShape},
		{telemetry.CostReasonForcedHorizon, n.ForcedHorizon}, {telemetry.CostReasonTranscriptNotFound, n.TranscriptNotFound},
		{telemetry.CostReasonHistoryExpired, n.HistoryExpired},
	} {
		if r.count > 0 {
			reasons = append(reasons, fmt.Sprintf("%s %d", r.name, r.count))
		}
	}
	// A scope unmeasured with no stated reason (lines that did not read took its cells) is still a
	// scope without a figure, so it is counted, never left out of a line that would then read "no
	// scope without a figure".
	unstated := 0
	for _, m := range rp.matchedObjects() {
		if !m.cost.figure && m.cost.state == telemetry.CostStateUnmeasured && m.cost.reason == "" {
			unstated++
		}
	}
	if unstated > 0 {
		reasons = append(reasons, fmt.Sprintf("no stated reason %d", unstated))
	}
	// The states with no figure and no reason are named by state, so the all-clear below is printed
	// only when every matched scope has a figure: a scope recorded before
	// the upgrade, one still open, and one owed whose figure is not computed yet each have none.
	for _, r := range []struct {
		name  string
		count int
	}{
		{telemetry.CostStateBeforeUpgrade, cov.ScopesByState.BeforeUpgrade},
		{telemetry.CostStateOpen, cov.ScopesByState.Open},
		{"not_computed", cov.NotComputedScopes},
	} {
		if r.count > 0 {
			reasons = append(reasons, fmt.Sprintf("%s %d", r.name, r.count))
		}
	}
	// coverage counts run scopes only, so an unattributed line with no figure is counted here.
	unattributed := 0
	for _, u := range rp.unattr {
		for _, c := range u.sessions {
			if !c.figure {
				unattributed++
			}
		}
	}
	if unattributed > 0 {
		reasons = append(reasons, fmt.Sprintf("unattributed %d", unattributed))
	}
	if len(reasons) == 0 {
		fmt.Println("cost: no scope without a figure")
	} else {
		fmt.Printf("cost: scopes with no figure: %s\n", strings.Join(reasons, ", "))
	}

	// One line per agent with any deletion, and the oldest record any agent still holds.
	for _, e := range cov.Retention {
		st, c := e.Steps, e.Cost
		if st.DeletedByAgeRecords+st.DeletedByGuardRecords+st.GuardHits+c.DeletedByAgeRecords+c.DeletedByGuardRecords+c.GuardHits == 0 {
			continue
		}
		fmt.Printf("retention %s: step records deleted by age %d, by guard %d (guard hits %d, unexported %d); cost records deleted by age %d, by guard %d (guard hits %d); scopes whose history expired %d\n",
			e.Agent, st.DeletedByAgeRecords, st.DeletedByGuardRecords, st.GuardHits, st.DeletedUnexportedRecords,
			c.DeletedByAgeRecords, c.DeletedByGuardRecords, c.GuardHits, e.HistoryExpiredScopes)
	}
	if cov.OldestRetainedTS != nil {
		fmt.Printf("retention: the oldest retained record is from %s\n", *cov.OldestRetainedTS)
	} else {
		fmt.Println("retention: no record retained")
	}
}
