package cmd

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/statusline"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// costConfigDirFn is the only route to the host's configuration directory for discovery and
// for the writers' transcript_dir check, so tests can point it at a fixture.
var costConfigDirFn = claudeConfigDir

// costClockFn and costOpenTranscriptFn let a test spend the settle slice at a chosen transcript.
var (
	costClockFn          = time.Now
	costOpenTranscriptFn = func(path string) (*os.File, error) {
		return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	}
)

const anthropicBaseURLEnv = "ANTHROPIC_BASE_URL"

// costEndpointFromEnv classifies the calling session. Launch hygiene exports an empty
// ANTHROPIC_BASE_URL for profiles without one, so presence alone does not mean a gateway.
func costEndpointFromEnv() string {
	if os.Getenv(anthropicBaseURLEnv) != "" {
		return telemetry.EndpointGateway
	}
	return telemetry.EndpointProvider
}

// costTranscriptDir returns the directory of a session's transcript only when it is a project
// directory directly under the host's projects/; anything else is not stamped.
func costTranscriptDir(transcriptPath, sessionID string) string {
	root := costConfigDirFn()
	if root == "" || transcriptPath == "" || !statusline.ValidSessionID(sessionID) {
		return ""
	}
	p := filepath.Clean(transcriptPath)
	if filepath.Base(p) != sessionID+".jsonl" {
		return ""
	}
	dir := filepath.Dir(p)
	if filepath.Dir(dir) != filepath.Join(root, "projects") {
		return ""
	}
	return dir
}

const costTranscriptExt = ".jsonl"

var errCostNotRegular = errors.New("cost: transcript is not a regular file")

// costFile is one transcript K4 listed: a session's main file with its sub-agent files beneath it.
type costFile struct {
	path   string
	sid    string
	main   bool
	info   os.FileInfo
	mtime  time.Time
	subs   []*costFile
	parent *costFile

	skip  error
	facts cost.FileFacts
	reqs  []costReqMark

	origin      costOrigin
	originKnown bool
	originRead  bool

	role     string
	ownDir   string
	run      *costRun
	endpoint string
	target   *costScope
}

type costReqMark struct {
	at       time.Time
	complete bool
}

const (
	costRoleOwn          = "own"
	costRoleGrader       = "grader"
	costRoleNested       = "nested"
	costRoleUnattributed = "unattributed"
)

func (f *costFile) top() *costFile {
	if f.parent != nil {
		return f.parent
	}
	return f
}

// lastActivity is the latest write to the session's files. A record is stamped before it is
// appended, so no record of the session is later than this.
func (f *costFile) lastActivity() time.Time {
	last := f.mtime
	for _, s := range f.subs {
		if s.mtime.After(last) {
			last = s.mtime
		}
	}
	return last.Truncate(time.Millisecond)
}

func (f *costFile) withSubs() []*costFile {
	return append([]*costFile{f}, f.subs...)
}

// costListProjectDir lists one project directory under RL-55: a main file is a regular file, not a
// symlink, whose base name is a valid session id plus .jsonl. Nothing is opened here, so a FIFO
// planted beside the transcripts cannot stall the pass.
func costListProjectDir(dir string) []*costFile {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []*costFile
	for _, e := range entries {
		sid, ok := strings.CutSuffix(e.Name(), costTranscriptExt)
		if !ok || !statusline.ValidSessionID(sid) {
			continue
		}
		path := filepath.Join(dir, e.Name())
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		f := &costFile{path: path, sid: sid, main: true, info: info, mtime: info.ModTime()}
		f.subs = costListSubagents(dir, f)
		out = append(out, f)
	}
	return out
}

// costListSubagents walks <sid>/subagents/** for agent-*.jsonl. Every directory on the way is
// Lstat'd, and WalkDir never follows a symlink, so the walk cannot leave the project directory.
func costListSubagents(dir string, parent *costFile) []*costFile {
	sessDir := filepath.Join(dir, parent.sid)
	subDir := filepath.Join(sessDir, "subagents")
	if !costIsDir(sessDir) || !costIsDir(subDir) {
		return nil
	}
	var out []*costFile
	_ = filepath.WalkDir(subDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		name := d.Name()
		if !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, costTranscriptExt) {
			return nil
		}
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || !costPathWithin(dir, path) {
			return nil
		}
		out = append(out, &costFile{path: path, sid: parent.sid, info: info, mtime: info.ModTime(), parent: parent})
		return nil
	})
	return out
}

func costIsDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func costRecordedDirUsable(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && info.IsDir()
}

// costPathWithin is lexical containment, with no symlink resolution: a symlinked root must not
// widen what counts as inside.
func costPathWithin(base, p string) bool {
	base, p = filepath.Clean(base), filepath.Clean(p)
	return p == base || strings.HasPrefix(p, base+string(filepath.Separator))
}

// costLazyFile opens its transcript at the first read and closes it at the end, so one scan over
// many transcripts holds one descriptor at a time. The open refuses a symlink and a non-blocking
// open cannot hang on a FIFO swapped in after the listing; the descriptor must be the file that
// was listed.
type costLazyFile struct {
	path     string
	want     os.FileInfo
	deadline time.Time
	f        *os.File
	done     bool
	// unchecked counts the bytes read since the deadline was last looked at.
	unchecked int64
}

// costDeadlineStride is how much of a transcript is read between looks at the deadline: one
// transcript can take seconds to scan, and af done's slice runs inside the closing tool call, so a
// read stops within a few milliseconds of the deadline instead of at the end of the file. A file
// smaller than this is read whole once opened.
const costDeadlineStride = 1 << 20

func (l *costLazyFile) Read(p []byte) (int, error) {
	if l.done {
		return 0, io.EOF
	}
	if l.f == nil {
		if l.pastDeadline() {
			l.done = true
			return 0, errCostDeadline
		}
		f, err := costOpenTranscriptFn(l.path)
		if err != nil {
			l.done = true
			return 0, err
		}
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, l.want) {
			f.Close()
			l.done = true
			return 0, errCostNotRegular
		}
		l.f = f
	}
	if l.unchecked >= costDeadlineStride {
		l.unchecked = 0
		if l.pastDeadline() {
			l.Close()
			return 0, errCostDeadline
		}
	}
	n, err := l.f.Read(p)
	l.unchecked += int64(n)
	if err != nil {
		l.Close()
	}
	return n, err
}

func (l *costLazyFile) pastDeadline() bool {
	return !l.deadline.IsZero() && !costClockFn().Before(l.deadline)
}

// Close releases the descriptor of a read stopped before the end of the file.
func (l *costLazyFile) Close() error {
	l.done = true
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}

// costOriginPrefixBytes bounds the read that places a transcript left unread by its first user
// record. What a prefix holds proves nothing about the rest of the file, so nothing of it is counted.
const costOriginPrefixBytes = 64 << 10

// costOrigin is a transcript's first user record: the entrypoint and cwd K4 binds a file by.
type costOrigin struct {
	entrypoint, cwd string
}

// costReadOrigin reads the first user record within the file's first costOriginPrefixBytes; false
// when there is none that the prefix holds whole.
func costReadOrigin(f *costFile) (costOrigin, bool) {
	l := &costLazyFile{path: f.path, want: f.info}
	defer l.Close()
	br := statusline.NewTranscriptReader(io.LimitReader(l, costOriginPrefixBytes))
	for {
		line, _, ok := statusline.ReadTranscriptLine(br)
		if !ok {
			return costOrigin{}, false
		}
		var w struct {
			Type       string          `json:"type"`
			Entrypoint json.RawMessage `json:"entrypoint"`
			Cwd        json.RawMessage `json:"cwd"`
		}
		if line == nil || json.Unmarshal(line, &w) != nil || w.Type != "user" {
			continue
		}
		return costOrigin{entrypoint: costJSONText(w.Entrypoint), cwd: costJSONText(w.Cwd)}, true
	}
}

func costJSONText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// costOriginIn says whether a file with this first user record can hold anything of run r, by K4's
// own tests: an own pane or sub-agent has entrypoint cli and the agent's directory as cwd; a grader
// or nested session is headless with its cwd inside the agent's directory or the run's worktree.
func costOriginIn(o costOrigin, r *costRun) bool {
	if r.agentDir == "" {
		return false
	}
	cwd := costCleanPath(o.cwd)
	if o.entrypoint == costEntrypointPane {
		return cwd == r.agentDir
	}
	return costPathWithin(r.agentDir, cwd) || (r.worktreePath != "" && costPathWithin(r.worktreePath, cwd))
}

// costScanFiles reads every listed transcript once. Before the scan only the path layout
// is known, so each file's session is its own id (its parent's for a sub-agent file); its part and
// endpoint are decided after the scan from the facts it returns.
func costScanFiles(files []*costFile, deadline time.Time) (cost.Scan, map[string]*costFile) {
	var ts []cost.Transcript
	byPath := map[string]*costFile{}
	for _, m := range files {
		for _, f := range m.withSubs() {
			if f.skip != nil {
				f.facts = cost.FileFacts{Name: f.path, ReadErr: f.skip}
				continue
			}
			part := telemetry.PartOwn
			if !f.main {
				part = telemetry.PartSubagent
			}
			byPath[f.path] = f
			ts = append(ts, cost.Transcript{Name: f.path, Session: f.sid, Main: f.main, Part: part,
				R: &costLazyFile{path: f.path, want: f.info, deadline: deadline}})
		}
	}
	scan := cost.ScanTranscripts(ts)
	for _, m := range files {
		for _, f := range m.withSubs() {
			if f.skip != nil {
				byPath[f.path] = f
			}
		}
	}
	// A file the slice ran out in is left exactly as unread as one never opened: what was read of it
	// can neither prove a scope complete nor add to one. Only its first user record is kept, to say
	// which runs it can belong to.
	cut := map[string]bool{}
	for _, facts := range scan.Files {
		f := byPath[facts.Name]
		if f == nil {
			continue
		}
		if errors.Is(facts.ReadErr, errCostDeadline) {
			cut[facts.Name] = true
			if facts.Entrypoint != "" || facts.Cwd != "" {
				f.origin, f.originKnown, f.originRead = costOrigin{entrypoint: facts.Entrypoint, cwd: facts.Cwd}, true, true
			}
			facts = cost.FileFacts{Name: facts.Name, ReadErr: facts.ReadErr}
		}
		f.facts = facts
	}
	if len(cut) > 0 {
		kept := scan.Requests[:0]
		for _, r := range scan.Requests {
			if !cut[r.File] {
				kept = append(kept, r)
			}
		}
		scan.Requests = kept
	}
	for _, r := range scan.Requests {
		for _, name := range r.Files {
			if f := byPath[name]; f != nil && !cut[name] {
				f.reqs = append(f.reqs, costReqMark{at: r.At, complete: r.Complete})
			}
		}
	}
	return scan, byPath
}

// costLeftUnread is a transcript this trigger chose not to read: over its size cap, or reached after
// its slice ran out. It may hold anything, unlike a file that could not be opened as a transcript.
func costLeftUnread(f *costFile) bool {
	return errors.Is(f.facts.ReadErr, errCostOverCap) || errors.Is(f.facts.ReadErr, errCostDeadline)
}

func costTerminalStop(stop string) bool {
	return stop != "" && stop != "tool_use" && stop != "pause_turn"
}

// costSubagentEnded is proof (b) for a sub-agent file: it ends in a request whose stop_reason is
// terminal, with nothing written after it, not even a partial line.
func costSubagentEnded(f *costFile) bool {
	ff := f.facts
	if ff.ReadErr != nil {
		return false
	}
	return ff.Ended || (costTerminalStop(ff.LastStopReason) && !ff.RecordsAfterLastRequest && ff.TailBytes == 0)
}

// costProofAfter is proof (a): the file holds a request whose earliest record is at or after e.
// A file whose records of one message disagree on usage was written while streaming (host 2.1.280),
// so its request must also be complete.
func costProofAfter(f *costFile, e time.Time) bool {
	for _, m := range f.reqs {
		if !m.at.Before(e) && (!f.facts.UsageDisagrees || m.complete) {
			return true
		}
	}
	return false
}

func (f *costFile) earliestRequest() time.Time {
	var at time.Time
	for _, m := range f.reqs {
		if !m.at.IsZero() && (at.IsZero() || m.at.Before(at)) {
			at = m.at
		}
	}
	return at
}

// costCall is one Bash call's lifetime as launch evidence. An open until means the
// call has not returned and its run has not ended.
type costCall struct {
	from, until time.Time
	score       int
	endpoint    string
}

const (
	costRankAnyBash = 1
	costRankClaude  = 2
)

// costEvidence is one agent's launch evidence and the runs it can be read inside.
type costEvidence struct {
	agent string
	runs  []*costRun
	calls []costCall
	// unread holds, per transcript of the agent this pass left unread, the earliest instant it can
	// hold a call from: af's first record of its session, or zero when af recorded none.
	unread []time.Time
}

func (e *costEvidence) addUnread(f *costFile, sessions map[string]*costSessionRec) {
	var from time.Time
	if s := sessions[f.sid]; s != nil && s.hasRecord {
		from = s.first
	}
	e.unread = append(e.unread, from)
}

// mayHideCallAt says whether a transcript left unread could hold a call open at t. A call can stay
// open to the end of its run, so only a session af recorded as starting after t rules it out.
func (e *costEvidence) mayHideCallAt(t time.Time) bool {
	for _, from := range e.unread {
		if from.IsZero() || !from.After(t) {
			return true
		}
	}
	return false
}

func (e *costEvidence) runAt(t time.Time) *costRun {
	for _, r := range e.runs {
		if r.inProgressAt(t) {
			return r
		}
	}
	return nil
}

// addCalls takes the Bash calls of a session's files. A foreground call lives to its result; a
// background call to the earlier of its two completion shapes, which the scan folds into Finished
// (RL-62); with neither, to the end of the run it was made in.
func (e *costEvidence) addCalls(f *costFile, endpoint string) {
	for _, s := range f.withSubs() {
		for _, bc := range s.facts.Bash {
			if bc.Emitted.IsZero() {
				continue
			}
			until := bc.Result
			if bc.Background {
				until = bc.Finished
			}
			if until.IsZero() {
				if r := e.runAt(bc.Emitted); r != nil && r.endKnown {
					until = r.end
				}
			}
			score := costRankAnyBash
			if bc.NamesClaude {
				score = costRankClaude
			}
			e.calls = append(e.calls, costCall{from: bc.Emitted, until: until, score: score, endpoint: endpoint})
		}
	}
}

// best ranks by specificity first and only then by recency, inside one agent.
func (e *costEvidence) best(t time.Time) (score int, endpoint string) {
	var latest time.Time
	for _, c := range e.calls {
		if t.Before(c.from) || (!c.until.IsZero() && !t.Before(c.until)) {
			continue
		}
		if c.score > score || (c.score == score && c.from.After(latest)) {
			score, endpoint, latest = c.score, c.endpoint, c.from
		}
	}
	return score, endpoint
}

// eligible is the run a candidate could belong to: in progress at the candidate's first record
// (C-5), with the candidate's cwd inside the run's agent directory or its worktree.
func (e *costEvidence) eligible(c *costFile) *costRun {
	r := e.runAt(c.facts.First)
	if r == nil || r.agentDir == "" {
		return nil
	}
	cwd := c.facts.Cwd
	if costPathWithin(r.agentDir, cwd) || (r.worktreePath != "" && costPathWithin(r.worktreePath, cwd)) {
		return r
	}
	return nil
}

// costNestedOutcome is the attribution of one nested candidate across every competing agent.
type costNestedOutcome struct {
	winner   string
	tied     []string
	endpoint string
}

// costAttributeNested decides every candidate in order of its first record, so a session
// attributed earlier lends its own Bash calls as evidence for the ones it launched. The
// highest rank decides; equal highest ranks give the session to nobody.
func costAttributeNested(cands []*costFile, agents []*costEvidence) map[*costFile]costNestedOutcome {
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i].facts.First, cands[j].facts.First
		if !a.Equal(b) {
			return a.Before(b)
		}
		return cands[i].path < cands[j].path
	})
	out := map[*costFile]costNestedOutcome{}
	for _, c := range cands {
		if c.facts.First.IsZero() {
			continue
		}
		top := 0
		var winners []*costEvidence
		var endpoints []string
		for _, e := range agents {
			if e.eligible(c) == nil {
				continue
			}
			score, ep := e.best(c.facts.First)
			switch {
			case score == 0:
			case score > top:
				top, winners, endpoints = score, []*costEvidence{e}, []string{ep}
			case score == top:
				winners, endpoints = append(winners, e), append(endpoints, ep)
			}
		}
		switch len(winners) {
		case 0:
		case 1:
			winners[0].addCalls(c, endpoints[0])
			out[c] = costNestedOutcome{winner: winners[0].agent, endpoint: endpoints[0]}
		default:
			o := costNestedOutcome{endpoint: endpoints[0]}
			for i, w := range winners {
				o.tied = append(o.tied, w.agent)
				if endpoints[i] != o.endpoint {
					o.endpoint = ""
				}
			}
			sort.Strings(o.tied)
			out[c] = o
		}
	}
	return out
}

// costNestedCandidate is a headless transcript that is not a grader: only those can be another
// session's nested work.
func costNestedCandidate(f *costFile) bool {
	return f.facts.ReadErr == nil && f.facts.Entrypoint == costEntrypointHeadless && f.facts.Header == ""
}

const (
	costEntrypointPane     = "cli"
	costEntrypointHeadless = "sdk-cli"
)

// costNestedDirs lists the project directories a nested session of the run can live in: the host
// derives a session's directory from its own cwd, so a session launched in a subdirectory of the
// agent's directory or of its worktree sits in a sibling directory whose name extends that
// directory's name, as af's slug or the host's own rule spells it. Both prefixes are ambiguous, so
// each file is still admitted by its real cwd.
func costNestedDirs(r *costRun) []string {
	base := r.agentDir
	if r.worktreePath != "" {
		base = filepath.Clean(r.worktreePath)
	}
	slugPrefix, hostPrefix := transcriptDirSlug.Replace(base), hostProjectDirPrefix(base)
	var out []string
	roots := map[string]bool{}
	for _, d := range r.dirs {
		roots[filepath.Dir(d)] = true
	}
	for root := range roots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if (strings.HasPrefix(e.Name(), slugPrefix) || strings.HasPrefix(e.Name(), hostPrefix)) && costIsDir(filepath.Join(root, e.Name())) {
				out = append(out, filepath.Join(root, e.Name()))
			}
		}
	}
	sort.Strings(out)
	return out
}
