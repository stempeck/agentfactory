// Package cost counts and prices the requests in a run's transcripts under rule R1 (#780 K2, K3).
// It is a pure library: it reads the io.Readers it is handed and nothing else — no path, no clock,
// no environment — so the caller decides which transcripts belong to a run and in what role.
package cost

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/stempeck/agentfactory/internal/statusline"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// Transcript is one named transcript the caller has already attributed: the reducer never opens a
// path or reads the environment, so who a file belongs to is the caller's decision, passed in.
// Session is the deduplication scope: copies of a request are counted once across every transcript
// passed with the same Session, so a caller passes one value for all transcripts that can hold
// copies of each other.
type Transcript struct {
	Name     string
	Session  string
	Main     bool
	Part     string
	Endpoint string
	R        io.Reader
}

// Usage is one request's reduced usage. The two cache-write shares are kept apart because each is
// maximised across copies on its own: a maximum of the total and the 1-hour share would
// give the wrong 5-minute share for copies that split differently.
type Usage struct {
	Input            int64
	Output           int64
	CacheRead        int64
	CacheWrite5m     int64
	CacheWrite1h     int64
	Thinking         int64
	ThinkingMeasured bool
}

func (u Usage) CacheCreation() int64 { return u.CacheWrite5m + u.CacheWrite1h }

// Prompt is the request's prompt size, the figure a prompt-size band is chosen by.
func (u Usage) Prompt() int64 { return u.Input + u.CacheRead + u.CacheCreation() }

func (u *Usage) absorb(o Usage) {
	u.Input = max(u.Input, o.Input)
	u.Output = max(u.Output, o.Output)
	u.CacheRead = max(u.CacheRead, o.CacheRead)
	u.CacheWrite5m = max(u.CacheWrite5m, o.CacheWrite5m)
	u.CacheWrite1h = max(u.CacheWrite1h, o.CacheWrite1h)
	u.Thinking = max(u.Thinking, o.Thinking)
	u.ThinkingMeasured = u.ThinkingMeasured || o.ThinkingMeasured
}

func (u *Usage) add(o Usage) {
	u.Input += o.Input
	u.Output += o.Output
	u.CacheRead += o.CacheRead
	u.CacheWrite5m += o.CacheWrite5m
	u.CacheWrite1h += o.CacheWrite1h
	u.Thinking += o.Thinking
	u.ThinkingMeasured = u.ThinkingMeasured || o.ThinkingMeasured
}

// Request is one message id's records reduced. File is the counting copy's file (attribution);
// At is the earliest record of the id in any file (placement); the two differ by design.
type Request struct {
	ID           string
	Session      string
	File         string
	Files        []string
	Part         string
	Endpoint     string
	At           time.Time
	Model        string
	Speed        string
	ServiceTier  string
	InferenceGeo string
	CtxBand      string
	Usage        Usage
	Credited     bool
	Complete     bool
	HostVersion  string
	ActiveMS     int64
}

// RateDay is the UTC day of the request's instant, so a dated rate change never falls inside one
// request. A request with no instant has no day, and therefore no rate.
func (r Request) RateDay() string {
	if r.At.IsZero() {
		return ""
	}
	return r.At.UTC().Format(time.DateOnly)
}

// Shape faults: a transcript shape this release does not know (rule 8). The figure is still
// counted and shown, labelled, never swallowed.
const (
	FaultNoMessageID   = "no_message_id"
	FaultIterations    = "iterations"
	FaultModifier      = "modifier"
	FaultMixedValue    = "mixed_value"
	FaultCacheSplit    = "cache_split"
	FaultServerToolUse = "server_tool_use"
	FaultUndecodable   = "undecodable"
)

type ShapeFault struct {
	File string
	Kind string
	ID   string
	At   time.Time
}

// FileFacts are what a scan knows about a file that no request carries. Unparsed counts complete
// lines that are not JSON objects; OverLong and TailBytes are the lines ReadTranscriptLine skips or leaves
// unconsumed, so a figure read from a file cut mid-record says so.
//
// The rest is what attribution and the completeness proofs need. Prompt and command text
// is matched while its line is decoded and never kept: these facts are all a caller learns of it.
type FileFacts struct {
	Name      string
	First     time.Time
	Lines     int
	Unparsed  int
	OverLong  int
	TailBytes int64
	ReadErr   error

	Entrypoint              string
	Cwd                     string
	SessionID               string
	Header                  string
	HeaderStepID            string
	Bash                    []BashCall
	Ended                   bool
	LastStopReason          string
	RecordsAfterLastRequest bool
	UsageDisagrees          bool
}

type Segment struct {
	File      string
	RequestID string
	Start     time.Time
	End       time.Time
	Counts    bool
}

func (s Segment) MS() int64 { return s.End.Sub(s.Start).Milliseconds() }

const (
	CloseFinal  = "final"
	CloseMarker = "marker"
	CloseEOF    = "eof"
)

// Turn is one prompt-to-final-response span of a file (rule 7). Its timed span ends at its last
// request's last record, whatever closed it, so the segments partition exactly [Start, End] and
// the tail before a marker or the end of the file is in no segment.
type Turn struct {
	File     string
	Start    time.Time
	End      time.Time
	Close    string
	Segments []Segment
}

type Scan struct {
	Requests []Request
	Files    []FileFacts
	Faults   []ShapeFault
	Turns    []Turn
}

// hostInterruptionMarkers are the host's literal interruption texts. The turn rule closes a
// turn at these and at no other user text, and the corpus check admits exactly these as content.
var hostInterruptionMarkers = []string{
	"[Request interrupted by user]",
	"[Request interrupted by user for tool use]",
}

// ctxBandBoundaries are the prompt sizes at which a published rate changes: Haiku 5.5 is
// priced higher for prompts over 100,000 tokens.
var ctxBandBoundaries = []int64{100000}

// ctxBand names the band holding a prompt. Bands are (lower, upper] because the published rule is
// "up to 100,000" for the lower price — the opposite edge from the [start, end) time windows.
func ctxBand(prompt int64, bounds []int64) string {
	lower := int64(0)
	for _, b := range bounds {
		if prompt <= b {
			return fmt.Sprintf("%d_%d", lower, b)
		}
		lower = b
	}
	return fmt.Sprintf("%d_inf", lower)
}

const (
	maxModelIDLen  = 64
	maxModifierLen = 32
)

// ValidModelID is the one model-id rule: every stored id is also an acceptable filter
// value, and an id that fails is stored as unrecognised, which has no rate.
func ValidModelID(id string) bool {
	if id == "" || len(id) > maxModelIDLen || !alnum(id[0]) {
		return false
	}
	for i := 1; i < len(id); i++ {
		if c := id[i]; !alnum(c) && !strings.ContainsRune("._:-/", rune(c)) {
			return false
		}
	}
	return true
}

func validModifier(v string) bool {
	if v == "" || len(v) > maxModifierLen || v[0] < 'a' || v[0] > 'z' {
		return false
	}
	for i := 1; i < len(v); i++ {
		if c := v[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func alnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

type wireUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheCreation            *struct {
		Ephemeral5m *int64 `json:"ephemeral_5m_input_tokens"`
		Ephemeral1h *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	OutputTokensDetails *struct {
		ThinkingTokens *int64 `json:"thinking_tokens"`
	} `json:"output_tokens_details"`
	Iterations []struct {
		InputTokens              int64 `json:"input_tokens"`
		OutputTokens             int64 `json:"output_tokens"`
		CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
		CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	} `json:"iterations"`
	ServerToolUse  map[string]json.RawMessage `json:"server_tool_use"`
	FallbackCredit json.RawMessage            `json:"fallback_credit"`
	Speed          json.RawMessage            `json:"speed"`
	ServiceTier    json.RawMessage            `json:"service_tier"`
	InferenceGeo   json.RawMessage            `json:"inference_geo"`
}

// The discovery fields are raw so that no shape of theirs can make a record undecodable and move a
// figure: a host that writes one with an unexpected type only loses that fact.
type wireRecord struct {
	Type              string          `json:"type"`
	Timestamp         string          `json:"timestamp"`
	Version           string          `json:"version"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Entrypoint        json.RawMessage `json:"entrypoint"`
	Cwd               json.RawMessage `json:"cwd"`
	SessionID         json.RawMessage `json:"sessionId"`
	Operation         json.RawMessage `json:"operation"`
	Content           json.RawMessage `json:"content"`
	TurnOrigin        json.RawMessage `json:"turnOrigin"`
	ToolUseResult     json.RawMessage `json:"toolUseResult"`
	Message           *struct {
		ID         string          `json:"id"`
		Model      json.RawMessage `json:"model"`
		StopReason *string         `json:"stop_reason"`
		Usage      *wireUsage      `json:"usage"`
		Content    json.RawMessage `json:"content"`
	} `json:"message"`
}

// carried is one record's value for a field a request reduces "from the records that carry it":
// absent and null say nothing; any other JSON is a value, and a non-string one fails its rule.
type carried struct {
	present bool
	value   string
	isText  bool
}

func carriedValue(raw json.RawMessage) carried {
	if len(raw) == 0 || string(raw) == "null" {
		return carried{}
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return carried{present: true, value: string(raw)}
	}
	return carried{present: true, value: s, isText: true}
}

type record struct {
	pos        int
	typ        string
	at         time.Time
	timed      bool
	version    string
	failed     bool
	id         string
	usage      Usage
	metered    bool
	stop       *string
	model      carried
	modifiers  [3]carried
	credited   bool
	toolResult bool
	marker     bool
}

func (r record) isRequest() bool { return r.typ == "assistant" && !r.failed && r.id != "" }

type fileScan struct {
	tr       Transcript
	facts    FileFacts
	records  []record
	faults   []ShapeFault
	rejected []rejectedRecord
	sawUser  bool
	endAt    int
	bash     bashTrack
}

// rejectedRecord is what survives of a record the decode refused: enough to keep its request's
// instant where rule 5 puts it, and nothing that could add to a figure.
type rejectedRecord struct {
	id string
	at time.Time
}

// countingReader sees every byte ReadTranscriptLine is handed, which is how the bytes of an
// unterminated last line are counted without a second copy of the line reader.
type countingReader struct {
	r   io.Reader
	n   int64
	err error
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	if err != nil && !errors.Is(err, io.EOF) {
		c.err = err
	}
	return n, err
}

func readFile(tr Transcript) fileScan {
	f := fileScan{tr: tr, facts: FileFacts{Name: tr.Name}, endAt: -1, bash: newBashTrack()}
	if tr.R == nil {
		f.facts.ReadErr = errors.New("cost: transcript has no reader")
		return f
	}
	cr := &countingReader{r: tr.R}
	br := statusline.NewTranscriptReader(cr)
	var consumed int64
	for pos := 0; ; pos++ {
		line, size, ok := statusline.ReadTranscriptLine(br)
		if !ok {
			break
		}
		consumed += size
		f.facts.Lines++
		if line == nil {
			f.facts.OverLong++
			continue
		}
		var w wireRecord
		if trimmed := bytes.TrimSpace(line); len(trimmed) == 0 || trimmed[0] != '{' {
			f.facts.Unparsed++
			continue
		}
		if json.Unmarshal(line, &w) != nil {
			f.undecodable(line)
			continue
		}
		rec := f.decode(pos, w)
		if rec.timed && f.facts.First.IsZero() {
			f.facts.First = rec.at
		}
		if rec.typ == HostEndRecordType {
			f.endAt = pos
		}
		f.records = append(f.records, rec)
	}
	f.facts.TailBytes = cr.n - consumed
	f.facts.ReadErr = cr.err
	f.settleFacts()
	return f
}

func (f *fileScan) decode(pos int, w wireRecord) record {
	rec := record{pos: pos, typ: w.Type, version: w.Version}
	if ts, err := time.Parse(time.RFC3339Nano, w.Timestamp); err == nil {
		rec.at, rec.timed = ts, true
	}
	if w.Message == nil {
		f.discover(rec, w, userContent{})
		return rec
	}
	m := w.Message
	rec.id = m.ID
	rec.stop = m.StopReason
	rec.model = carriedValue(m.Model)
	rec.failed = w.IsAPIErrorMessage || (rec.model.isText && rec.model.value == "<synthetic>")
	var uc userContent
	if rec.typ == "user" {
		uc = readUserContent(m.Content)
		rec.toolResult, rec.marker = uc.toolResult, uc.marker
	}
	f.discover(rec, w, uc)
	if rec.typ == "assistant" && !rec.failed && bytes.Contains(m.Content, []byte(`"Bash"`)) {
		f.bash.emitted(rec, m.Content)
	}
	if rec.typ != "assistant" || rec.failed || m.Usage == nil {
		return rec
	}
	if rec.id == "" {
		f.fault(FaultNoMessageID, "", rec.at)
		return rec
	}
	u := m.Usage
	rec.metered = true
	rec.usage = Usage{Input: u.InputTokens, Output: u.OutputTokens, CacheRead: u.CacheReadInputTokens}
	if u.CacheCreation != nil && u.CacheCreation.Ephemeral1h != nil {
		rec.usage.CacheWrite1h = *u.CacheCreation.Ephemeral1h
	}
	if u.CacheCreation != nil && u.CacheCreation.Ephemeral5m != nil {
		rec.usage.CacheWrite5m = *u.CacheCreation.Ephemeral5m
	} else if rest := u.CacheCreationInputTokens - rec.usage.CacheWrite1h; rest >= 0 {
		rec.usage.CacheWrite5m = rest
	} else {
		f.fault(FaultCacheSplit, rec.id, rec.at)
	}
	if d := u.OutputTokensDetails; d != nil && d.ThinkingTokens != nil {
		rec.usage.Thinking, rec.usage.ThinkingMeasured = *d.ThinkingTokens, true
	}
	if len(u.Iterations) > 0 {
		var in, out, read, write int64
		for _, it := range u.Iterations {
			in += it.InputTokens
			out += it.OutputTokens
			read += it.CacheReadInputTokens
			write += it.CacheCreationInputTokens
		}
		if in != u.InputTokens || out != u.OutputTokens || read != u.CacheReadInputTokens || write != u.CacheCreationInputTokens {
			f.fault(FaultIterations, rec.id, rec.at)
		}
	}
	for _, raw := range u.ServerToolUse {
		var n float64
		if json.Unmarshal(raw, &n) != nil || n > 0 {
			f.fault(FaultServerToolUse, rec.id, rec.at)
			break
		}
	}
	rec.credited = carriedValue(u.FallbackCredit).present
	rec.modifiers = [3]carried{carriedValue(u.Speed), carriedValue(u.ServiceTier), carriedValue(u.InferenceGeo)}
	return rec
}

// undecodable sorts a line the record decode refused. A line that is not JSON at all is a file
// fact. A JSON record with a field of an unexpected type is a shape this release does not know,
// and its usage may be missing from the figures, so it is a fault (rule 8) rather than a quietly
// smaller total. Its id and instant are kept so the fault lands with its request, and so a
// refused earliest record still decides which window owns the request.
func (f *fileScan) undecodable(line []byte) {
	var loose struct {
		Timestamp json.RawMessage `json:"timestamp"`
		Message   json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &loose) != nil {
		f.facts.Unparsed++
		return
	}
	var at time.Time
	var ts string
	if json.Unmarshal(loose.Timestamp, &ts) == nil {
		at, _ = time.Parse(time.RFC3339Nano, ts)
	}
	var msg struct {
		ID json.RawMessage `json:"id"`
	}
	var id string
	if json.Unmarshal(loose.Message, &msg) == nil {
		_ = json.Unmarshal(msg.ID, &id)
	}
	f.fault(FaultUndecodable, id, at)
	if id != "" && !at.IsZero() {
		f.rejected = append(f.rejected, rejectedRecord{id: id, at: at})
	}
}

func (f *fileScan) fault(kind, id string, at time.Time) {
	f.faults = append(f.faults, ShapeFault{File: f.tr.Name, Kind: kind, ID: id, At: at})
}

// userContent is what a user record's content tells the scan. The turn rule needs whether it is a
// tool result (content[0] is one, as perfeval's is_tool_result tests) and whether it is exactly one
// of the host's interruption markers; discovery needs the calls it answers and the prompt's text,
// which is matched while the record is decoded and never kept.
type userContent struct {
	text       string
	toolResult bool
	marker     bool
	resultFor  []string
}

func readUserContent(content json.RawMessage) userContent {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return userContent{text: text, marker: slices.Contains(hostInterruptionMarkers, text)}
	}
	var items []struct {
		Type      string          `json:"type"`
		Text      string          `json:"text"`
		ToolUseID json.RawMessage `json:"tool_use_id"`
	}
	if json.Unmarshal(content, &items) != nil || len(items) == 0 {
		return userContent{}
	}
	var u userContent
	for _, it := range items {
		if id := jsonText(it.ToolUseID); it.Type == "tool_result" && id != "" {
			u.resultFor = append(u.resultFor, id)
		}
	}
	if items[0].Type == "tool_result" {
		u.toolResult = true
		return u
	}
	if items[0].Type == "text" {
		u.text = items[0].Text
	}
	u.marker = len(items) == 1 && items[0].Type == "text" && slices.Contains(hostInterruptionMarkers, items[0].Text)
	return u
}

func jsonText(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// The grader headers are the first line each gate builds its grader's input with
// (fidelity-gate.sh, quality-gate.sh; TestGraderHeaderMatchesHooks pins them). They are prefix
// tests because the fidelity input also carries the quality header further down.
const (
	FidelityGraderHeader = "Current step:\nFormula: "
	QualityGraderHeader  = "Assistant response: "
	fidelityStepIDPrefix = "Step ID: "
)

const (
	HeaderFidelity = "fidelity"
	HeaderQuality  = "quality"
)

// HostEndRecordType is the record the host writes when a session ends. It carries no timestamp,
// so only its position says the writer stopped: a resumed session writes on after it.
const HostEndRecordType = "cost-state"

// graderHeader returns the header kind of a session's first prompt and, for a fidelity grader, the
// step it names, which is the header's third line.
func graderHeader(prompt string) (kind, stepID string) {
	switch {
	case strings.HasPrefix(prompt, FidelityGraderHeader):
		lines := strings.SplitN(prompt, "\n", 4)
		if len(lines) > 2 {
			if id, ok := strings.CutPrefix(lines[2], fidelityStepIDPrefix); ok {
				return HeaderFidelity, strings.Clone(id)
			}
		}
		return HeaderFidelity, ""
	case strings.HasPrefix(prompt, QualityGraderHeader):
		return HeaderQuality, ""
	}
	return "", ""
}

// A BashCall is one Bash tool call. Finished is the earlier of the host's two completion shapes
// for a background call and zero when neither is in the file.
type BashCall struct {
	ToolUseID   string
	Emitted     time.Time
	Result      time.Time
	Finished    time.Time
	Background  bool
	NamesClaude bool
}

func (c *BashCall) absorb(o BashCall) {
	c.Emitted = earliest(c.Emitted, o.Emitted)
	c.Result = earliest(c.Result, o.Result)
	c.Finished = earliest(c.Finished, o.Finished)
	c.Background = c.Background || o.Background
	c.NamesClaude = c.NamesClaude || o.NamesClaude
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

// bashTrack collects one file's Bash calls and the records that answer them. A finish is joined
// to its call after the whole file is read, because nothing orders the two in the file.
type bashTrack struct {
	calls      []BashCall
	index      map[string]int
	results    map[string]time.Time
	taskOf     map[string]string
	doneByCall map[string]time.Time
	doneByTask map[string]time.Time
}

func (b *bashTrack) emitted(rec record, content json.RawMessage) {
	var items []struct {
		Type  json.RawMessage `json:"type"`
		ID    json.RawMessage `json:"id"`
		Name  json.RawMessage `json:"name"`
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(content, &items) != nil {
		return
	}
	for _, it := range items {
		id := jsonText(it.ID)
		if id == "" || jsonText(it.Type) != "tool_use" || jsonText(it.Name) != "Bash" {
			continue
		}
		var in struct {
			Command         json.RawMessage `json:"command"`
			RunInBackground json.RawMessage `json:"run_in_background"`
		}
		_ = json.Unmarshal(it.Input, &in)
		var background bool
		_ = json.Unmarshal(in.RunInBackground, &background)
		call := BashCall{ToolUseID: id, Background: background, NamesClaude: namesClaude(jsonText(in.Command))}
		if rec.timed {
			call.Emitted = rec.at
		}
		if i, ok := b.index[id]; ok {
			b.calls[i].absorb(call)
			continue
		}
		b.index[id] = len(b.calls)
		b.calls = append(b.calls, call)
	}
}

func newBashTrack() bashTrack {
	return bashTrack{index: map[string]int{}, results: map[string]time.Time{}, taskOf: map[string]string{},
		doneByCall: map[string]time.Time{}, doneByTask: map[string]time.Time{}}
}

func noteEarliest(m map[string]time.Time, key string, at time.Time) {
	m[key] = earliest(m[key], at)
}

func (b *bashTrack) finish() []BashCall {
	for i := range b.calls {
		c := &b.calls[i]
		c.Result = b.results[c.ToolUseID]
		task, backgrounded := b.taskOf[c.ToolUseID]
		// A call the host moved to the background after it started carries no
		// run_in_background flag, but its result names a background task and it runs on.
		c.Background = c.Background || backgrounded
		c.Finished = b.doneByCall[c.ToolUseID]
		if backgrounded {
			c.Finished = earliest(c.Finished, b.doneByTask[task])
		}
	}
	return b.calls
}

// namesClaude: some command segment's first word is claude or a path ending in
// /claude. A substring test would make `cat CLAUDE.md` evidence of a nested launch.
func namesClaude(command string) bool {
	segments := strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(";&|\n", r) })
	for _, seg := range segments {
		if words := strings.Fields(seg); len(words) > 0 && (words[0] == "claude" || strings.HasSuffix(words[0], "/claude")) {
			return true
		}
	}
	return false
}

// notificationIDs reads the ids a background-task notification names. Only the first of each tag
// is the notification's own: the task's result text follows it and can quote anything.
func notificationIDs(text string) (toolUseID, taskID string) {
	tag := func(name string) string {
		_, rest, ok := strings.Cut(text, "<"+name+">")
		if !ok {
			return ""
		}
		v, _, ok := strings.Cut(rest, "</"+name+">")
		if !ok {
			return ""
		}
		return strings.Clone(v)
	}
	return tag("tool-use-id"), tag("task-id")
}

func (f *fileScan) discover(rec record, w wireRecord, u userContent) {
	if rec.typ == "user" && !f.sawUser {
		f.sawUser = true
		f.facts.Entrypoint, f.facts.Cwd, f.facts.SessionID = jsonText(w.Entrypoint), jsonText(w.Cwd), jsonText(w.SessionID)
		if !u.toolResult {
			f.facts.Header, f.facts.HeaderStepID = graderHeader(u.text)
		}
	}
	b := &f.bash
	switch {
	case rec.typ == "user" && len(u.resultFor) > 0:
		if rec.timed {
			for _, id := range u.resultFor {
				noteEarliest(b.results, id, rec.at)
			}
		}
		if len(u.resultFor) == 1 && bytes.Contains(w.ToolUseResult, []byte(`"backgroundTaskId"`)) {
			var tr struct {
				BackgroundTaskID json.RawMessage `json:"backgroundTaskId"`
			}
			_ = json.Unmarshal(w.ToolUseResult, &tr)
			if task := jsonText(tr.BackgroundTaskID); task != "" {
				b.taskOf[u.resultFor[0]] = task
			}
		}
	case rec.typ == "user" && rec.timed && jsonText(w.TurnOrigin) == "task_notification":
		// The notification is joined by the call's tool-use id when its text carries one,
		// else by the background task id the call's result named.
		if call, task := notificationIDs(u.text); call != "" {
			noteEarliest(b.doneByCall, call, rec.at)
		} else if task != "" {
			noteEarliest(b.doneByTask, task, rec.at)
		}
	case rec.typ == "queue-operation" && rec.timed && jsonText(w.Operation) == "enqueue":
		content := jsonText(w.Content)
		if call, _ := notificationIDs(content); call != "" && strings.Contains(content, "<status>completed</status>") {
			noteEarliest(b.doneByCall, call, rec.at)
		}
	}
}

func (f *fileScan) settleFacts() {
	f.facts.Bash = f.bash.finish()
	f.bash = bashTrack{}
	// The end record carries no timestamp and a resumed session writes past it, so it proves the
	// writer stopped only as the file's last line, whole.
	f.facts.Ended = f.endAt >= 0 && f.endAt == f.facts.Lines-1 && f.facts.TailBytes == 0 && f.facts.ReadErr == nil

	// The last request is the one whose record is last in file order, because records reach a
	// file out of stamp order; its stop_reason is the non-null one among its records.
	last := -1
	usage := map[string]Usage{}
	for i, rec := range f.records {
		if !rec.isRequest() {
			continue
		}
		last = i
		if !rec.metered {
			continue
		}
		if prev, ok := usage[rec.id]; ok && prev != rec.usage {
			f.facts.UsageDisagrees = true
		}
		usage[rec.id] = rec.usage
	}
	if last < 0 {
		return
	}
	for _, rec := range f.records {
		if rec.isRequest() && rec.id == f.records[last].id && rec.stop != nil {
			f.facts.LastStopReason = *rec.stop
		}
	}
	for _, rec := range f.records[last+1:] {
		if rec.typ == "user" || rec.typ == "assistant" {
			f.facts.RecordsAfterLastRequest = true
			break
		}
	}
}

type copyRef struct {
	file int
	rec  *record
}

type requestKey struct{ session, id string }

// ScanTranscripts applies rules 1-4 and 6-8 of R1 to every transcript of a run.
func ScanTranscripts(ts []Transcript) Scan {
	files := make([]fileScan, len(ts))
	for i, tr := range ts {
		files[i] = readFile(tr)
	}
	dedupeBash(files)

	groups := map[requestKey][]copyRef{}
	for fi := range files {
		for ri := range files[fi].records {
			rec := &files[fi].records[ri]
			if rec.isRequest() {
				k := requestKey{files[fi].tr.Session, rec.id}
				groups[k] = append(groups[k], copyRef{fi, rec})
			}
		}
	}

	earliestRejected := map[requestKey]time.Time{}
	for fi := range files {
		for _, rj := range files[fi].rejected {
			k := requestKey{files[fi].tr.Session, rj.id}
			if at, seen := earliestRejected[k]; !seen || rj.at.Before(at) {
				earliestRejected[k] = rj.at
			}
		}
	}

	var s Scan
	index := map[requestKey]int{}
	for k, copies := range groups {
		r, faults := reduce(files, k, copies, earliestRejected[k])
		s.Faults = append(s.Faults, faults...)
		index[k] = len(s.Requests)
		s.Requests = append(s.Requests, r)
	}

	// A record's fault labels the figure its request contributes, and rule 5 files that figure by
	// the request's instant, so the fault is filed there too. Stamped at its own record instead, a
	// fault on the late record of a request that straddles a boundary would label the window that
	// does not hold the figure it describes.
	for fi := range files {
		s.Files = append(s.Files, files[fi].facts)
		for _, f := range files[fi].faults {
			if ri, ok := index[requestKey{files[fi].tr.Session, f.ID}]; ok && f.ID != "" {
				f.At = s.Requests[ri].At
			}
			s.Faults = append(s.Faults, f)
		}
	}

	for fi := range files {
		for _, turn := range turns(&files[fi]) {
			for i := range turn.Segments {
				sg := &turn.Segments[i]
				ri := index[requestKey{files[fi].tr.Session, sg.RequestID}]
				sg.Counts = s.Requests[ri].File == sg.File
				if sg.Counts {
					s.Requests[ri].ActiveMS += sg.MS()
				}
			}
			s.Turns = append(s.Turns, turn)
		}
	}

	sort.SliceStable(s.Requests, func(i, j int) bool {
		a, b := s.Requests[i], s.Requests[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.Session != b.Session {
			return a.Session < b.Session
		}
		return a.ID < b.ID
	})
	slices.SortFunc(s.Faults, func(a, b ShapeFault) int {
		return cmp.Or(a.At.Compare(b.At), strings.Compare(a.File, b.File), strings.Compare(a.ID, b.ID),
			strings.Compare(a.Kind, b.Kind))
	})
	return s
}

// dedupeBash lists a call copied into several files of one session once, in the file rule 1 would
// count its request in, with the earliest instants any copy shows: a copy is the same call, and
// listing it twice would count one launch's evidence twice.
func dedupeBash(files []fileScan) {
	bySession := map[string][]int{}
	for i := range files {
		if len(files[i].facts.Bash) > 0 {
			bySession[files[i].tr.Session] = append(bySession[files[i].tr.Session], i)
		}
	}
	for _, idx := range bySession {
		if len(idx) < 2 {
			continue
		}
		countingOrder(files, idx)
		type at struct{ file, call int }
		kept := map[string]at{}
		for _, fi := range idx {
			calls := files[fi].facts.Bash[:0]
			for _, c := range files[fi].facts.Bash {
				if k, ok := kept[c.ToolUseID]; ok {
					files[k.file].facts.Bash[k.call].absorb(c)
					continue
				}
				kept[c.ToolUseID] = at{fi, len(calls)}
				calls = append(calls, c)
			}
			files[fi].facts.Bash = calls
		}
	}
}

// countingOrder ranks the files holding copies of one request (rule 1): the main
// transcript first, then the file whose first timestamped record is earliest (a file with none
// last), then the smaller path byte by byte, so the choice never depends on the order the readers
// were passed. The corpus README states the same rule for perfeval's recount.
func countingOrder(files []fileScan, idx []int) {
	sort.SliceStable(idx, func(i, j int) bool {
		a, b := files[idx[i]], files[idx[j]]
		if a.tr.Main != b.tr.Main {
			return a.tr.Main
		}
		af, bf := a.facts.First, b.facts.First
		if af.IsZero() != bf.IsZero() {
			return !af.IsZero()
		}
		if !af.Equal(bf) {
			return af.Before(bf)
		}
		return a.tr.Name < b.tr.Name
	})
}

func reduce(files []fileScan, k requestKey, copies []copyRef, rejectedAt time.Time) (Request, []ShapeFault) {
	var idx []int
	for _, c := range copies {
		if !slices.Contains(idx, c.file) {
			idx = append(idx, c.file)
		}
	}
	countingOrder(files, idx)
	counting := files[idx[0]].tr
	r := Request{ID: k.id, Session: k.session, File: counting.Name, Part: counting.Part, Endpoint: counting.Endpoint}
	for _, fi := range idx {
		r.Files = append(r.Files, files[fi].tr.Name)
	}

	var latest time.Time
	var models []carried
	var mods [3][]carried
	for _, c := range copies {
		rec := c.rec
		r.Usage.absorb(rec.usage)
		r.Complete = r.Complete || rec.stop != nil
		r.Credited = r.Credited || rec.credited
		if rec.timed {
			if r.At.IsZero() || rec.at.Before(r.At) {
				r.At = rec.at
			}
			if rec.version != "" && !rec.at.Before(latest) {
				latest, r.HostVersion = rec.at, rec.version
			}
		}
		if rec.model.present && !slices.Contains(models, rec.model) {
			models = append(models, rec.model)
		}
		for i, m := range rec.modifiers {
			if m.present && !slices.Contains(mods[i], m) {
				mods[i] = append(mods[i], m)
			}
		}
	}
	if !rejectedAt.IsZero() && (r.At.IsZero() || rejectedAt.Before(r.At)) {
		r.At = rejectedAt
	}
	r.CtxBand = ctxBand(r.Usage.Prompt(), ctxBandBoundaries)

	var faults []ShapeFault
	fault := func(kind string) {
		faults = append(faults, ShapeFault{File: r.File, Kind: kind, ID: r.ID, At: r.At})
	}
	// Records of one request that disagree on a rate input leave no single right rate, so the
	// request is stored unrecognised and labelled rather than priced at either value.
	switch {
	case len(models) > 1:
		r.Model = telemetry.ModelUnrecognised
		fault(FaultMixedValue)
	case len(models) == 1 && models[0].isText && ValidModelID(models[0].value):
		r.Model = models[0].value
	default:
		r.Model = telemetry.ModelUnrecognised
	}
	stored := [3]*string{&r.Speed, &r.ServiceTier, &r.InferenceGeo}
	for i, values := range mods {
		switch {
		case len(values) == 0:
		case len(values) > 1:
			*stored[i] = telemetry.ModelUnrecognised
			fault(FaultMixedValue)
		case values[0].isText && validModifier(values[0].value):
			*stored[i] = values[0].value
		default:
			*stored[i] = telemetry.ModelUnrecognised
			fault(FaultModifier)
		}
	}
	return r, faults
}

func terminal(stop *string) bool {
	return stop != nil && *stop != "tool_use" && *stop != "pause_turn"
}

// turns applies rule 7 to one file. Records are taken in timestamp order because a message
// can reach its file behind records stamped later; a request's last record is its latest-stamped
// one in this file. A failed record closes the turn the host closed there but adds no segment.
// Every request gets a segment, counting or not, so a replayed copy still bounds its
// neighbour; only the counting file's segment is charged.
func turns(f *fileScan) []Turn {
	var sorted []*record
	for i := range f.records {
		if f.records[i].timed {
			sorted = append(sorted, &f.records[i])
		}
	}
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].at.Before(sorted[j].at) })

	last := map[string]int{}
	stop := map[string]*string{}
	for i, rec := range sorted {
		if rec.isRequest() {
			last[rec.id] = i
			if rec.stop != nil {
				stop[rec.id] = rec.stop
			}
		}
	}

	subagent := f.tr.Part == telemetry.PartSubagent
	var out []Turn
	var cur *Turn
	closeTurn := func(how string) {
		cur.Close = how
		if n := len(cur.Segments); n > 0 {
			cur.End = cur.Segments[n-1].End
		} else {
			cur.End = cur.Start
		}
		out = append(out, *cur)
		cur = nil
	}
	sawUser := false
	for i, rec := range sorted {
		switch rec.typ {
		case "user":
			first := !sawUser
			sawUser = true
			switch {
			case rec.marker:
				if cur != nil {
					closeTurn(CloseMarker)
				}
			case cur != nil:
			case rec.toolResult && !(subagent && first):
			default:
				cur = &Turn{File: f.tr.Name, Start: rec.at}
			}
		case "assistant":
			if cur == nil {
				continue
			}
			if rec.failed {
				if terminal(rec.stop) {
					closeTurn(CloseFinal)
				}
				continue
			}
			if !rec.isRequest() || last[rec.id] != i {
				continue
			}
			start := cur.Start
			if n := len(cur.Segments); n > 0 {
				start = cur.Segments[n-1].End
			}
			cur.Segments = append(cur.Segments, Segment{File: f.tr.Name, RequestID: rec.id, Start: start, End: rec.at})
			if terminal(stop[rec.id]) {
				closeTurn(CloseFinal)
			}
		}
	}
	if cur != nil {
		closeTurn(CloseEOF)
	}
	return out
}

// Window is one scope's half-open interval [Start, End), the precedent every step window follows.
type Window struct {
	Key   string
	Start time.Time
	End   time.Time
}

// CellKey is DD:233's cell key: every field a figure is reported by or a rate depends on.
type CellKey struct {
	Window       string
	Part         string
	Session      string
	Model        string
	Speed        string
	ServiceTier  string
	InferenceGeo string
	CtxBand      string
	Credited     int
	RateDay      string
	Endpoint     string
}

type Cell struct {
	Key         CellKey
	Usage       Usage
	Requests    int
	Transcripts int
	ActiveMS    int64
	HostVersion string
}

// Placement is a scan filed by window. Nothing is dropped: a request or fault whose instant lies in
// no window is returned as unplaced.
type Placement struct {
	Cells          []Cell
	Faults         map[string][]ShapeFault
	Incomplete     map[string][]Request
	Unplaced       []Request
	UnplacedFaults []ShapeFault
}

// Place applies rule 5: the window holding a request's instant owns the whole request.
func Place(s Scan, ws []Window) (Placement, error) {
	sorted := slices.Clone(ws)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Start.Before(sorted[j].Start) })
	seen := map[string]bool{}
	for i, w := range sorted {
		if !w.Start.Before(w.End) {
			return Placement{}, fmt.Errorf("cost: window %q is empty or inverted", w.Key)
		}
		if seen[w.Key] {
			return Placement{}, fmt.Errorf("cost: window key %q is used twice", w.Key)
		}
		seen[w.Key] = true
		if i > 0 && w.Start.Before(sorted[i-1].End) {
			return Placement{}, fmt.Errorf("cost: windows %q and %q overlap, so a request in both would count twice", sorted[i-1].Key, w.Key)
		}
	}
	find := func(at time.Time) (string, bool) {
		if at.IsZero() {
			return "", false
		}
		i := sort.Search(len(sorted), func(i int) bool { return at.Before(sorted[i].End) })
		if i < len(sorted) && !at.Before(sorted[i].Start) {
			return sorted[i].Key, true
		}
		return "", false
	}

	p := Placement{Faults: map[string][]ShapeFault{}, Incomplete: map[string][]Request{}}
	type acc struct {
		cell   Cell
		files  map[string]bool
		latest time.Time
	}
	cells := map[CellKey]*acc{}
	var order []CellKey
	for _, r := range s.Requests {
		w, ok := find(r.At)
		if !ok {
			p.Unplaced = append(p.Unplaced, r)
			continue
		}
		if !r.Complete {
			p.Incomplete[w] = append(p.Incomplete[w], r)
		}
		k := CellKey{Window: w, Part: r.Part, Session: r.Session, Model: r.Model, Speed: r.Speed,
			ServiceTier: r.ServiceTier, InferenceGeo: r.InferenceGeo, CtxBand: r.CtxBand,
			Credited: credited(r.Credited), RateDay: r.RateDay(), Endpoint: r.Endpoint}
		a := cells[k]
		if a == nil {
			a = &acc{cell: Cell{Key: k}, files: map[string]bool{}}
			cells[k] = a
			order = append(order, k)
		}
		a.cell.Usage.add(r.Usage)
		a.cell.Requests++
		a.cell.ActiveMS += r.ActiveMS
		a.files[r.File] = true
		if !r.At.Before(a.latest) {
			a.latest, a.cell.HostVersion = r.At, r.HostVersion
		}
	}
	for _, k := range order {
		a := cells[k]
		a.cell.Transcripts = len(a.files)
		p.Cells = append(p.Cells, a.cell)
	}
	for _, f := range s.Faults {
		if w, ok := find(f.At); ok {
			p.Faults[w] = append(p.Faults[w], f)
		} else {
			p.UnplacedFaults = append(p.UnplacedFaults, f)
		}
	}
	return p, nil
}
