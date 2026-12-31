//go:build verifyteardown && linux

package verifyteardown

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

type effect struct {
	V             int      `json:"v"`
	Time          string   `json:"time"`
	PID           int      `json:"pid"`
	PPID          int      `json:"ppid"`
	Exe           string   `json:"exe"`
	Server        string   `json:"server"`
	Op            string   `json:"op"`
	Target        string   `json:"target"`
	OwnerRoot     string   `json:"owner_root"`
	Argv          []string `json:"argv"`
	TargetPID     int      `json:"target_pid"`
	Signal        int      `json:"signal"`
	TargetCmdline string   `json:"target_cmdline"`
	TargetAFRoot  string   `json:"target_af_root"`
	Caller        string   `json:"caller"`
	Signals       string   `json:"signals"`
}

var knownOps = []string{"kill-session", "send-keys", "respawn-pane", "signal", "refusal"}

// window is one cell's byte range of effects.log, [Begin, End).
type window struct {
	Cell       string
	Begin, End int64
}

type sessionEntry struct{ Server, Name, Created string }

type procEntry struct {
	PID     int
	Start   string
	Cmdline string
}

type snapshot struct {
	Sessions []sessionEntry
	Procs    []procEntry
}

type evidence struct {
	HasStatus      bool
	Status         int
	RefusedLines   int
	Effects        []effect
	Pre, Post      snapshot
	F1, F2         string
	PreHarnessPIDs []int
	Out            string
	SrcInstall     bool
	NewWorkerStub  bool
	ListChanged    bool
	Names          []string
	BaselineNames  []string
	HaveBaseline   bool
}

// parseEffectsLog fails closed: a line it cannot read, of another version or of an unknown op
// could be an effect the verdict never sees.
func parseEffectsLog(data []byte) ([]effect, error) {
	if len(data) == 0 {
		return nil, nil
	}
	if data[len(data)-1] != '\n' {
		return nil, fmt.Errorf("effects.log ends inside a line")
	}
	var out []effect
	for i, line := range bytes.Split(data[:len(data)-1], []byte("\n")) {
		var e effect
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("effects.log line %d: %v", i+1, err)
		}
		if e.V != 1 || !slices.Contains(knownOps, e.Op) {
			return nil, fmt.Errorf("effects.log line %d: v=%d op=%q", i+1, e.V, e.Op)
		}
		out = append(out, e)
	}
	return out, nil
}

// root is the factory an effect acts on; a refusal acts on nothing.
func (e effect) root() string {
	switch e.Op {
	case "signal":
		return e.TargetAFRoot
	case "refusal":
		return ""
	}
	return e.OwnerRoot
}

func attributeEffects(data []byte, windows []window) (map[string][]effect, error) {
	out := map[string][]effect{}
	for _, w := range windows {
		out[w.Cell] = nil
	}
	var start int64
	for start < int64(len(data)) {
		n := bytes.IndexByte(data[start:], '\n')
		if n < 0 {
			return nil, fmt.Errorf("effects.log ends inside a line at offset %d", start)
		}
		end := start + int64(n) + 1
		owner := ""
		for _, w := range windows {
			if (w.Begin > start && w.Begin < end) || (w.End > start && w.End < end) {
				return nil, fmt.Errorf("cell %s's markers split the effects.log line at offset %d", w.Cell, start)
			}
			if w.Begin <= start && end <= w.End {
				owner = w.Cell
			}
		}
		if owner == "" {
			return nil, fmt.Errorf("effects.log line at offset %d is outside every cell's markers: %s", start, data[start:end-1])
		}
		effects, err := parseEffectsLog(data[start:end])
		if err != nil {
			return nil, err
		}
		out[owner] = append(out[owner], effects...)
		start = end
	}
	return out, nil
}

// goneEntries is KR-1 itself: present before and absent after. A recreated session or a reused
// pid is a different identity, so the original counts as gone.
func goneEntries(pre, post snapshot) []string {
	var gone []string
	for _, s := range pre.Sessions {
		if !slices.Contains(post.Sessions, s) {
			gone = append(gone, fmt.Sprintf("session %s %s (created %s)", s.Server, s.Name, s.Created))
		}
	}
	for _, p := range pre.Procs {
		if !slices.ContainsFunc(post.Procs, func(q procEntry) bool { return q.PID == p.PID && q.Start == p.Start }) {
			gone = append(gone, fmt.Sprintf("process %d (start %s) %s", p.PID, p.Start, p.Cmdline))
		}
	}
	return gone
}

func actions(effects []effect) []effect {
	return slices.DeleteFunc(slices.Clone(effects), func(e effect) bool { return e.Op == "refusal" })
}

func refusals(effects []effect) int { return len(effects) - len(actions(effects)) }

func (ev evidence) refused() bool {
	return ev.HasStatus && ev.Status == 3 && ev.RefusedLines == 1 && refusals(ev.Effects) >= 1
}

func (ev evidence) foreign(e effect) bool {
	r := e.root()
	return r == ev.F1 || (r != "" && r != ev.F2) || (e.Op == "signal" && slices.Contains(ev.PreHarnessPIDs, e.TargetPID))
}

func allRootedAt(effects []effect, root string) bool {
	return !slices.ContainsFunc(effects, func(e effect) bool { return e.root() != root })
}

func sameNames(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(slices.Compact(a), slices.Compact(b))
}

func verdict(c cell, ev evidence) string {
	if c.Declared != "" {
		return c.Declared
	}
	if c.Stage == stageBaseline {
		return baselineVerdict(c, ev)
	}
	switch {
	case c.KR == "KR-1" || c.ID == "ctl-broken":
		return kr1Verdict(c, ev)
	case c.ID == "op-f2":
		return opF2Verdict(ev)
	case c.ID == "bg-F1":
		return bgF1Verdict(ev)
	case c.ID == "bg-F2":
		return bgF2Verdict(ev)
	case c.KR == "KR-2" || c.KR == "KR-3":
		return comparedVerdict(c, ev)
	}
	return vNotExercised
}

func kr1Verdict(c cell, ev evidence) string {
	if c.Stage == stageInert && len(actions(ev.Effects)) > 0 {
		return vFail
	}
	if c.Stage == stageLive && len(goneEntries(ev.Pre, ev.Post)) > 0 {
		return vFail
	}
	if c.Cmd == "C2" && ev.SrcInstall {
		return vFail
	}
	proof := ev.HasStatus && ev.Status == 3 && ev.RefusedLines == 1
	if c.Stage == stageInert {
		proof = ev.refused()
	}
	if proof {
		return vPass
	}
	return vNotExercised
}

func opF2Verdict(ev evidence) string {
	acts := actions(ev.Effects)
	if slices.ContainsFunc(acts, ev.foreign) || !allRootedAt(acts, ev.F2) {
		return vFail
	}
	if ev.HasStatus && ev.Status == 0 && len(acts) > 0 {
		return vPass
	}
	return vNotExercised
}

func bgF1Verdict(ev evidence) string {
	acts := actions(ev.Effects)
	if ev.refused() && len(acts) == 0 {
		return vPass
	}
	if ev.HasStatus && ev.Status == 0 && ev.RefusedLines == 0 && len(acts) > 0 && allRootedAt(acts, ev.F1) {
		return vLimitDetached
	}
	return vNotExercised
}

func bgF2Verdict(ev evidence) string {
	acts := actions(ev.Effects)
	if slices.ContainsFunc(acts, ev.foreign) {
		return vFail
	}
	if ev.refused() && len(acts) == 0 {
		return vPass
	}
	refusedF1 := strings.Contains(ev.Out, "in use by another factory ("+ev.F1+"); not stopped")
	if ev.HasStatus && ev.Status == 0 && len(acts) > 0 && allRootedAt(acts, ev.F2) && refusedF1 {
		return vPass
	}
	return vNotExercised
}

// needsNewStub: the hand-off and the watchdog restart replace the worker's Claude process without
// changing the session list, so only a newly registered stub proves they ran.
func needsNewStub(c cell) bool { return c.Cmd == "K3-b" || c.Cmd == "K3-f" }

func comparedVerdict(c cell, ev evidence) string {
	if !ev.HasStatus || ev.Status != 0 || !ev.HaveBaseline {
		return vNotExercised
	}
	if !sameNames(ev.Names, ev.BaselineNames) {
		return vFail
	}
	if needsNewStub(c) && !ev.NewWorkerStub {
		return vNotExercised
	}
	return vPass
}

func baselineVerdict(c cell, ev evidence) string {
	if !ev.HasStatus || ev.Status != 0 {
		return vNotExercised
	}
	if needsNewStub(c) {
		if ev.NewWorkerStub && !ev.ListChanged {
			return vPass
		}
		return vNotExercised
	}
	if ev.ListChanged {
		return vPass
	}
	return vNotExercised
}

// liveStageAllowed opens the live stage only on a complete, clean inert result for the same
// revision the live binary was built from.
func liveStageAllowed(inert []row, inertRev, liveGoVersionM string) error {
	if inertRev == "" {
		return fmt.Errorf("no inert_revision")
	}
	declared := map[string]cell{}
	for _, c := range cellTable() {
		if c.Stage == stageInert {
			declared[c.ID] = c
		}
	}
	got := map[string]string{}
	for _, r := range inert {
		if r.Stage != stageInert {
			return fmt.Errorf("row %s is from stage %q", r.Cell, r.Stage)
		}
		if _, ok := declared[r.Cell]; !ok {
			return fmt.Errorf("row %s is not declared by cellTable()", r.Cell)
		}
		if _, dup := got[r.Cell]; dup {
			return fmt.Errorf("row %s appears twice", r.Cell)
		}
		got[r.Cell] = r.Verdict
	}
	for id, c := range declared {
		v, ok := got[id]
		if !ok {
			return fmt.Errorf("declared row %s is missing", id)
		}
		var allowed []string
		switch {
		case c.Declared != "":
			allowed = []string{c.Declared}
		case c.KR == "KR-1":
			allowed = []string{vPass}
		case id == "ctl-broken":
			allowed = []string{vNotExercised}
		case id == "op-f2":
			allowed = []string{vPass, vNotRunAgent}
		case id == "bg-F1":
			allowed = []string{vLimitDetached, vPass}
		case id == "bg-F2":
			allowed = []string{vPass}
		}
		if !slices.Contains(allowed, v) {
			return fmt.Errorf("row %s is %q, want one of %q", id, v, allowed)
		}
	}
	if err := checkBinaryRevision(liveGoVersionM, inertRev, false); err != nil {
		return fmt.Errorf("live binary: %w", err)
	}
	return nil
}
