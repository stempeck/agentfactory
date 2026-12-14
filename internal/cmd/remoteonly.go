package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/fsutil"
	"github.com/stempeck/agentfactory/internal/mail"
	"github.com/stempeck/agentfactory/internal/memory"
)

type remoteonlyStateKind string

const (
	remoteonlyStateAbsent       remoteonlyStateKind = "absent"
	remoteonlyStateOn           remoteonlyStateKind = "on"
	remoteonlyStateOff          remoteonlyStateKind = "off"
	remoteonlyStateUnrecognised remoteonlyStateKind = "unrecognised"
	remoteonlyStateUnreadable   remoteonlyStateKind = "unreadable"
)

type remoteonlyEventKind string

const (
	remoteonlyEventRefused    remoteonlyEventKind = "refused"
	remoteonlyEventDelivered  remoteonlyEventKind = "delivered"
	remoteonlyEventWorkflow   remoteonlyEventKind = "workflow"
	remoteonlyEventGuardError remoteonlyEventKind = "guard-error"
)

type remoteonlyEvent struct {
	At     time.Time
	Kind   remoteonlyEventKind
	Fields []string
}

type remoteonlyInterval struct {
	Start time.Time
	End   time.Time
}

const remoteonlySourceCLI = "cli"

const remoteonlyDegradedRecipient = "manager"

const remoteonlyDegradedSubject = "REMOTEONLY_GUARD_DEGRADED"

const remoteonlyPRExpr = `(?i:pull[- ]requests?)|\bgh\s+pr\b|\bPRs?\b|(?i:remote-?only)`

var remoteonlyPRRE = regexp.MustCompile(remoteonlyPRExpr)

// remoteonlyGuardWired keeps `on` refusing until the guard is wired, so the mode cannot be half-enabled.
var remoteonlyGuardWired = true

const remoteonlyNoteMarker = "[recorded while remote-only delivery was on; it is off now, so open pull requests as your steps say]"

const remoteonlyToggleRefusal = `remoteonly toggle refused: agent context (af remoteonly on|off)
Remote-only delivery decides for the whole factory whether work ends in a new pull
request or a pushed branch, so switching it is an operator action, run from a host
shell. It is factory state, not a learning. Do NOT retry and do NOT change it another
way. If you believe the mode is wrong for your work, tell your operator
(af mail send manager -s "remoteonly mode" -m "...") and continue with your
remaining work.`

const remoteonlyNotWiredRefusal = "remoteonly on refused: this build cannot enforce remote-only delivery yet, so the mode was not turned on and nothing was changed."

const remoteonlyHookAfDiffersRefusal = "remoteonly on refused: the af that agent hooks run, %s, is not this build, so the mode was not turned on and nothing was changed. Put this build where the hook PATH finds it first ($HOME/go/bin, $HOME/.local/bin, $HOME/bin, then PATH), or remove the stale earlier af at that path (for example a ~/go/bin/af left by go install), then run af remoteonly on again."

const remoteonlyHookAfMissingRefusal = "remoteonly on refused: no af was found on the hook's PATH ($HOME/go/bin, $HOME/.local/bin, $HOME/bin, then PATH), so the mode was not turned on and nothing was changed. Put this build where the hook PATH finds it, then run af remoteonly on again."

const remoteonlyHookAfUnknownRefusal = "remoteonly on refused: cannot tell whether the af that agent hooks run, %s, is this build (%v), so the mode was not turned on and nothing was changed. Put this build where the hook PATH finds it first, then run af remoteonly on again."

const remoteonlyHookAfDiffersWarning = "warning: the af that agent hooks run, %s, is not this build; af remoteonly on refuses until the hook's af is this build\n"

const remoteonlyHookAfMissingWarning = "warning: no af was found on the hook's PATH; af remoteonly on refuses until the hook's af is this build\n"

const remoteonlyHookAfUnknownWarning = "warning: cannot tell whether the af that agent hooks run, %s, is this build (%v); af remoteonly on refuses until the hook's af is this build\n"

type remoteonlyHookAf struct {
	path  string
	found bool
	same  bool
}

// remoteonlyHookAfCheck is a seam so no test reads a real binary; under test this binary is cmd.test.
var remoteonlyHookAfCheck = func() (remoteonlyHookAf, error) {
	self, err := os.Executable()
	if err != nil {
		return remoteonlyHookAf{}, err
	}
	return remoteonlyResolveHookAf(os.Getenv("HOME"), os.Getenv("PATH"), self)
}

// remoteonlyResolveHookAf finds the af a hook runs, in the order of the template's
// export PATH="$HOME/go/bin:$HOME/.local/bin:$HOME/bin:$PATH". The fixed directories are joined as the shell
// expands them, so an empty HOME gives /go/bin rather than a path relative to this process's cwd; a relative
// PATH entry names the hook's cwd, which this process cannot know, so it is skipped.
func remoteonlyResolveHookAf(home, pathList, self string) (remoteonlyHookAf, error) {
	dirs := []string{home + "/go/bin", home + "/.local/bin", home + "/bin"}
	for _, dir := range filepath.SplitList(pathList) {
		if filepath.IsAbs(dir) {
			dirs = append(dirs, dir)
		}
	}
	for _, dir := range dirs {
		candidate := filepath.Join(dir, "af")
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || syscall.Access(candidate, remoteonlyAccessExecute) != nil {
			continue
		}
		same, err := remoteonlySameBytes(candidate, self)
		return remoteonlyHookAf{path: candidate, found: true, same: same}, err
	}
	return remoteonlyHookAf{}, nil
}

// remoteonlyAccessExecute is access(2)'s X_OK: the shell skips an af this user cannot execute, so the check does too.
const remoteonlyAccessExecute = 0x1

func remoteonlySameBytes(a, b string) (bool, error) {
	ai, err := os.Stat(a)
	if err != nil {
		return false, err
	}
	bi, err := os.Stat(b)
	if err != nil {
		return false, err
	}
	if os.SameFile(ai, bi) {
		return true, nil
	}
	sumA, err := remoteonlyFileSHA256(a)
	if err != nil {
		return false, err
	}
	sumB, err := remoteonlyFileSHA256(b)
	if err != nil {
		return false, err
	}
	return sumA == sumB, nil
}

func remoteonlyFileSHA256(path string) ([sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	f, err := os.Open(path)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// remoteonlyHookAfRefusal refuses whenever it cannot show that the hook's af is this build: turning the mode on
// for a hook that cannot enforce it is the fail-open path RL-17 closes.
func remoteonlyHookAfRefusal() error {
	hookAf, err := remoteonlyHookAfCheck()
	switch {
	case err != nil:
		return fmt.Errorf(remoteonlyHookAfUnknownRefusal, hookAf.path, err)
	case !hookAf.found:
		return errors.New(remoteonlyHookAfMissingRefusal)
	case !hookAf.same:
		return fmt.Errorf(remoteonlyHookAfDiffersRefusal, hookAf.path)
	}
	return nil
}

func remoteonlyHookAfWarning() string {
	hookAf, err := remoteonlyHookAfCheck()
	switch {
	case err != nil:
		return fmt.Sprintf(remoteonlyHookAfUnknownWarning, hookAf.path, err)
	case !hookAf.found:
		return remoteonlyHookAfMissingWarning
	case !hookAf.same:
		return fmt.Sprintf(remoteonlyHookAfDiffersWarning, hookAf.path)
	}
	return ""
}

const remoteonlyOnText = `remoteonly: on
New pull requests are stopped for every agent in this factory, including sessions already running.
Agents deliver on branches on origin, and every other pull-request action still works.
`

const remoteonlyOffText = `remoteonly: off
Agents open pull requests again from their next attempt.
`

const remoteonlyMarkedCountFormat = "%d marked: recorded while remote-only delivery was on; it is off now, so open pull requests as your steps say\n"

var sendRemoteonlyDegradedMail = func(root, to, subject, body string) error {
	if isTestBinary() {
		return nil
	}
	store, err := storeForMail(root)
	if err != nil {
		return err
	}
	router, err := mail.NewRouter(root, store)
	if err != nil {
		return err
	}
	return router.Send(context.Background(), mail.NewMessage("af", to, subject, body))
}

var remoteonlyCmd = &cobra.Command{
	Use:   "remoteonly [on|off|status]",
	Short: "Toggle or show remote-only delivery (no new pull requests)",
	Long: `Toggle remote-only delivery on or off for the whole factory, or show its status.

While remote-only delivery is on, no agent may open a new pull request: work is
delivered on a branch pushed to origin instead, and every other pull-request action
still works. Switching it is an operator action run from a host shell; an agent that
runs on or off is refused. Every switch is recorded with who made it and when.

status is the read side and is open to anyone. It prints the mode, who set it and
when, a warning when the mode and its toggle history disagree, the refusals,
deliveries and workflows ended since the last on, the guard-error count, the
improvement edits held for the operator, the count of memory notes marked as
recorded while the mode was on, and the gh command that lists the pull requests
opened since the last on. A bare af remoteonly is status. status --json prints one
JSON document and always exits 0; branch on .state.`,
	ValidArgs: []string{"on", "off", "status"},
	Args:      cobra.MatchAll(cobra.MaximumNArgs(1), cobra.OnlyValidArgs),
	RunE:      runRemoteonly,
}

func init() {
	remoteonlyCmd.Flags().Bool("json", false, "Print status as JSON (always exits 0)")
	rootCmd.AddCommand(remoteonlyCmd)
}

func remoteonlyFile(root string) string {
	return filepath.Join(config.ConfigDir(root), ".remoteonly")
}

func remoteonlyLogFile(root string) string {
	return remoteonlyFile(root) + ".log"
}

func remoteonlyEventsFile(root string) string {
	return filepath.Join(config.ConfigDir(root), ".remoteonly-events.log")
}

func remoteonlyHeldDir(root string) string {
	return filepath.Join(config.ConfigDir(root), "remoteonly-held")
}

func remoteonlyDegradedMarker(root string) string {
	return filepath.Join(root, ".runtime", "remoteonly_guard_degraded")
}

// remoteonlyState returns the syscall error, never the *fs.PathError: its text names the state file,
// and status is read by agents (R-14).
func remoteonlyState(root string) (remoteonlyStateKind, error) {
	data, err := os.ReadFile(remoteonlyFile(root))
	if errors.Is(err, fs.ErrNotExist) {
		return remoteonlyStateAbsent, nil
	}
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return remoteonlyStateUnreadable, err
	}
	switch strings.TrimSpace(string(data)) {
	case "on":
		return remoteonlyStateOn, nil
	case "off":
		return remoteonlyStateOff, nil
	}
	return remoteonlyStateUnrecognised, nil
}

func remoteonlyEnabled(root string) bool {
	data, err := os.ReadFile(remoteonlyFile(root))
	return err == nil && strings.TrimSpace(string(data)) == "on"
}

func writeRemoteonlyState(root, state string) error {
	if err := os.MkdirAll(config.ConfigDir(root), 0o755); err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(remoteonlyFile(root), []byte(state+"\n"), 0o644)
}

func appendRemoteonlyToggle(root, state string) error {
	if err := os.MkdirAll(config.ConfigDir(root), 0o755); err != nil {
		return fmt.Errorf("recording the toggle: %w", err)
	}
	f, err := os.OpenFile(remoteonlyLogFile(root), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("recording the toggle: %w", err)
	}
	_, werr := fmt.Fprintf(f, "%s %s %s %s\n",
		time.Now().UTC().Format(time.RFC3339Nano), fidelityActor(root), remoteonlySourceCLI, state)
	cerr := f.Close()
	if werr != nil {
		return fmt.Errorf("recording the toggle: %w", werr)
	}
	if cerr != nil {
		return fmt.Errorf("recording the toggle: %w", cerr)
	}
	return nil
}

type remoteonlyToggle struct {
	At     time.Time
	Actor  string
	Source string
	State  string
}

// readRemoteonlyToggles reads the whole log, not a tail: marking needs every interval, and the log
// grows only when an operator toggles. Malformed lines are skipped silently because the memory
// serve path must never print.
func readRemoteonlyToggles(root string) []remoteonlyToggle {
	data, err := os.ReadFile(remoteonlyLogFile(root))
	if err != nil {
		return nil
	}
	var toggles []remoteonlyToggle
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) != 4 || (f[3] != "on" && f[3] != "off") {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, f[0])
		if err != nil {
			continue
		}
		toggles = append(toggles, remoteonlyToggle{At: at, Actor: f[1], Source: f[2], State: f[3]})
	}
	return toggles
}

func remoteonlyLogExists(root string) bool {
	_, err := os.Stat(remoteonlyLogFile(root))
	return err == nil
}

// remoteonlyOnIntervals pairs in file order, not time order: append order is the record. A trailing
// on ends at now whether or not the state still reads on, so a crash between the append and the
// state write still yields the interval.
func remoteonlyOnIntervals(root string, now time.Time) []remoteonlyInterval {
	return remoteonlyIntervalsOf(readRemoteonlyToggles(root), now)
}

func remoteonlyIntervalsOf(toggles []remoteonlyToggle, now time.Time) []remoteonlyInterval {
	var intervals []remoteonlyInterval
	var open *time.Time
	for _, t := range toggles {
		switch {
		case t.State == "on" && open == nil:
			at := t.At
			open = &at
		case t.State == "off" && open != nil:
			intervals = append(intervals, remoteonlyInterval{Start: *open, End: t.At})
			open = nil
		}
	}
	if open != nil {
		intervals = append(intervals, remoteonlyInterval{Start: *open, End: now})
	}
	return intervals
}

func remoteonlyOverlaps(intervals []remoteonlyInterval, start, end time.Time) bool {
	for _, iv := range intervals {
		if !iv.End.Before(start) && !iv.Start.After(end) {
			return true
		}
	}
	return false
}

// remoteonlyEventArity counts the caller's fields; the workflow literals are the writer's.
var remoteonlyEventArity = map[remoteonlyEventKind]int{
	remoteonlyEventRefused:    2,
	remoteonlyEventDelivered:  4,
	remoteonlyEventWorkflow:   4,
	remoteonlyEventGuardError: 2,
}

// appendRemoteonlyEvent rejects an empty or whitespace-bearing field because either would shift
// every later token, letting one event forge another.
func appendRemoteonlyEvent(root string, kind remoteonlyEventKind, fields ...string) error {
	want, ok := remoteonlyEventArity[kind]
	if !ok {
		return fmt.Errorf("unknown remote-only event kind %q", kind)
	}
	if len(fields) != want {
		return fmt.Errorf("remote-only event %s takes %d fields, got %d", kind, want, len(fields))
	}
	if kind != remoteonlyEventWorkflow {
		if err := config.ValidateAgentName(fields[0]); err != nil {
			return fmt.Errorf("remote-only event %s: %w", kind, err)
		}
	}
	for _, f := range fields {
		if f == "" || strings.ContainsFunc(f, unicode.IsSpace) {
			return fmt.Errorf("remote-only event %s: field %q is empty or holds whitespace", kind, f)
		}
	}
	tokens := fields
	if kind == remoteonlyEventWorkflow {
		tokens = []string{fields[0], fields[1], "ended-after", fields[2], "not-run", fields[3]}
	}
	if err := os.MkdirAll(config.ConfigDir(root), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(remoteonlyEventsFile(root), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := fmt.Fprintf(f, "%s %s %s\n", time.Now().UTC().Format(time.RFC3339Nano), kind, strings.Join(tokens, " "))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return werr
	}
	if kind == remoteonlyEventGuardError {
		reportRemoteonlyDegraded(root, fields[0], fields[1])
	}
	return nil
}

// reportRemoteonlyDegraded mails once per on. The marker is claimed with O_EXCL so concurrent
// guards send one mail, and released when the send fails so the next guard-error retries rather
// than silencing the alarm until the next on.
func reportRemoteonlyDegraded(root, agent, code string) {
	marker := remoteonlyDegradedMarker(root)
	if err := os.MkdirAll(filepath.Dir(marker), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	_ = f.Close()
	body := fmt.Sprintf("A remote-only guard could not decide (agent %s, code %s) and let the call through. "+
		"Further guard errors are counted by af remoteonly status.", agent, code)
	if err := sendRemoteonlyDegradedMail(root, remoteonlyDegradedRecipient, remoteonlyDegradedSubject, body); err != nil {
		_ = os.Remove(marker)
	}
}

func remoteonlyEventsSince(root string, since time.Time) []remoteonlyEvent {
	lines, _ := readBoundedTail(remoteonlyEventsFile(root))
	var events []remoteonlyEvent
	for _, line := range lines {
		tok := strings.Fields(line)
		if len(tok) < 2 {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, tok[0])
		if err != nil || at.Before(since) {
			continue
		}
		kind := remoteonlyEventKind(tok[1])
		want, ok := remoteonlyEventArity[kind]
		if !ok {
			continue
		}
		fields := tok[2:]
		if kind == remoteonlyEventWorkflow {
			if len(fields) != 6 || fields[2] != "ended-after" || fields[4] != "not-run" {
				continue
			}
			fields = []string{fields[0], fields[1], fields[3], fields[5]}
		}
		if len(fields) != want {
			continue
		}
		events = append(events, remoteonlyEvent{At: at, Kind: kind, Fields: fields})
	}
	return events
}

// remoteonlyMarks matches the full body, before Slice excerpts it, so a pull-request mention past
// the excerpt still marks the note.
func remoteonlyMarks(n memory.Note, intervals []remoteonlyInterval, on bool) bool {
	if on {
		return false
	}
	for _, iv := range intervals {
		if !n.Created.Before(iv.Start.Truncate(time.Second)) && !n.Created.After(iv.End) {
			return remoteonlyPRRE.MatchString(n.Body)
		}
	}
	return false
}

func runRemoteonly(cmd *cobra.Command, args []string) error {
	verb := "status"
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "status":
		// --json is read before the root is resolved so even an unresolvable root still prints JSON
		// and exits 0.
		if jsonOut, _ := cmd.Flags().GetBool("json"); jsonOut {
			emitRemoteonlyStatusJSON()
			return nil
		}
		root, err := remoteonlyStatusRoot()
		if err != nil {
			return err
		}
		printRemoteonlyStatus(root)
		return nil
	case "on":
		return runRemoteonlyOn()
	case "off":
		return runRemoteonlyOff()
	}
	return errors.New("usage: af remoteonly [on|off|status]")
}

// remoteonlyToggleRoot propagates a root mismatch: a toggle written to the wrong factory is worse
// than an error.
func remoteonlyToggleRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return resolveInvokerRoot(cwd)
}

func remoteonlyStatusRoot() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	root, err := resolveInvokerRoot(cwd)
	if err != nil {
		if r, downgraded := downgradeRootMismatch(err); downgraded {
			return r, nil
		}
		return "", err
	}
	return root, nil
}

// runRemoteonlyOn decides authority before resolving the root, so an agent gets the refusal
// wherever it stands.
func runRemoteonlyOn() error {
	if callerAuthority() != AuthorityOperator {
		return errors.New(remoteonlyToggleRefusal)
	}
	if !remoteonlyGuardWired {
		return errors.New(remoteonlyNotWiredRefusal)
	}
	if err := remoteonlyHookAfRefusal(); err != nil {
		return err
	}
	root, err := remoteonlyToggleRoot()
	if err != nil {
		return err
	}
	// The log line goes first: an on the history cannot see would leave notes recorded under it
	// unmarkable.
	if err := appendRemoteonlyToggle(root, "on"); err != nil {
		return err
	}
	if err := writeRemoteonlyState(root, "on"); err != nil {
		return err
	}
	if err := os.Remove(remoteonlyDegradedMarker(root)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "warning: the guard-degraded mail could not be re-armed: %v\n", err)
	}
	fmt.Print(remoteonlyOnText)
	return nil
}

func runRemoteonlyOff() error {
	if callerAuthority() != AuthorityOperator {
		return errors.New(remoteonlyToggleRefusal)
	}
	root, err := remoteonlyToggleRoot()
	if err != nil {
		return err
	}
	// The state goes first because off is the fail-safe direction; a failed append is still
	// returned so the gap in the history is seen.
	if err := writeRemoteonlyState(root, "off"); err != nil {
		return err
	}
	if err := appendRemoteonlyToggle(root, "off"); err != nil {
		return err
	}
	fmt.Print(remoteonlyOffText)
	since, _ := remoteonlySince(readRemoteonlyToggles(root))
	var delivered []remoteonlyEvent
	for _, ev := range remoteonlyEventsSince(root, since) {
		if ev.Kind == remoteonlyEventDelivered {
			delivered = append(delivered, ev)
		}
	}
	if len(delivered) > 0 {
		fmt.Println("Branches delivered since the last on:")
		for _, ev := range delivered {
			fmt.Println("  " + strings.Join(ev.Fields, " "))
		}
	}
	held, heldErr := remoteonlyHeldEdits(root)
	if heldErr != nil {
		fmt.Printf("Held improvement edits: cannot be listed (%v)\n", heldErr)
	}
	if len(held) > 0 {
		fmt.Println("Held improvement edits:")
		for _, p := range held {
			fmt.Println("  " + p)
		}
	}
	return nil
}

// remoteonlySince counts from the start of the last on-interval, so an on repeated while the mode is
// already on does not hide what happened before it. It returns the zero time when no on was ever
// recorded, so every event in the window counts: a guard-error recorded without an on must still surface.
func remoteonlySince(toggles []remoteonlyToggle) (time.Time, bool) {
	intervals := remoteonlyIntervalsOf(toggles, time.Time{})
	if len(intervals) == 0 {
		return time.Time{}, false
	}
	return intervals[len(intervals)-1].Start, true
}

// remoteonlyHeldEdits reports an unreadable held directory instead of listing it as empty: a held
// edit the operator is never shown is an edit lost.
func remoteonlyHeldEdits(root string) ([]string, error) {
	dir := remoteonlyHeldDir(root)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if !e.IsDir() {
			paths = append(paths, filepath.Join(dir, e.Name()))
		}
	}
	return paths, nil
}

type remoteonlyEventDoc struct {
	At     string   `json:"at"`
	Fields []string `json:"fields"`
}

type remoteonlyStatusDoc struct {
	State         string               `json:"state"`
	Error         string               `json:"error"`
	SetBy         string               `json:"set_by"`
	SetSource     string               `json:"set_source"`
	SetAt         string               `json:"set_at"`
	SetTo         string               `json:"set_to"`
	LogMissing    bool                 `json:"log_missing"`
	LogMismatch   bool                 `json:"log_mismatch"`
	Since         string               `json:"since"`
	Refused       []remoteonlyEventDoc `json:"refused"`
	Delivered     []remoteonlyEventDoc `json:"delivered"`
	Workflows     []remoteonlyEventDoc `json:"workflows"`
	GuardErrors   int                  `json:"guard_errors"`
	Held          []string             `json:"held"`
	MarkedNotes   *int                 `json:"marked_notes"`
	PRListCommand string               `json:"pr_list_command"`
}

func newRemoteonlyStatusDoc(state, errText string) remoteonlyStatusDoc {
	return remoteonlyStatusDoc{
		State:     state,
		Error:     errText,
		Refused:   []remoteonlyEventDoc{},
		Delivered: []remoteonlyEventDoc{},
		Workflows: []remoteonlyEventDoc{},
		Held:      []string{},
	}
}

// remoteonlyStatusReport is the one read both status renderings print. kind and stateErr travel
// beside the document because the human error line words each failure differently.
type remoteonlyStatusReport struct {
	doc      remoteonlyStatusDoc
	kind     remoteonlyStateKind
	stateErr error
	heldErr  error
}

func readRemoteonlyStatus(root string) remoteonlyStatusReport {
	kind, stateErr := remoteonlyState(root)
	on := kind == remoteonlyStateOn
	state := "off"
	if on {
		state = "on"
	}
	var errText string
	switch kind {
	case remoteonlyStateUnreadable:
		errText = stateErr.Error()
	case remoteonlyStateUnrecognised:
		errText = "unrecognised value; treated as off"
	}
	doc := newRemoteonlyStatusDoc(state, errText)

	toggles := readRemoteonlyToggles(root)
	var lastState string
	if len(toggles) > 0 {
		last := toggles[len(toggles)-1]
		lastState = last.State
		doc.SetBy, doc.SetSource, doc.SetTo = last.Actor, last.Source, last.State
		doc.SetAt = last.At.Format(time.RFC3339Nano)
	}
	if remoteonlyLogExists(root) {
		doc.LogMismatch = on != (lastState == "on") || (len(toggles) == 0 && kind != remoteonlyStateAbsent)
	} else {
		doc.LogMissing = kind != remoteonlyStateAbsent
	}

	since, hasOn := remoteonlySince(toggles)
	if hasOn {
		doc.Since = since.Format(time.RFC3339Nano)
		doc.PRListCommand = fmt.Sprintf(`gh pr list --state all --search "created:>=%s"`,
			since.UTC().Truncate(time.Second).Format(time.RFC3339))
	}
	for _, ev := range remoteonlyEventsSince(root, since) {
		evDoc := remoteonlyEventDoc{At: ev.At.Format(time.RFC3339Nano), Fields: ev.Fields}
		switch ev.Kind {
		case remoteonlyEventRefused:
			doc.Refused = append(doc.Refused, evDoc)
		case remoteonlyEventDelivered:
			doc.Delivered = append(doc.Delivered, evDoc)
		case remoteonlyEventWorkflow:
			doc.Workflows = append(doc.Workflows, evDoc)
		case remoteonlyEventGuardError:
			doc.GuardErrors++
		}
	}
	held, heldErr := remoteonlyHeldEdits(root)
	if held != nil {
		doc.Held = held
	}
	doc.MarkedNotes = remoteonlyMarkedCount(root, on)
	return remoteonlyStatusReport{doc: doc, kind: kind, stateErr: stateErr, heldErr: heldErr}
}

// remoteonlyMarkedCount returns nil when the agent roster cannot be read: status must never fail on
// a factory without one.
func remoteonlyMarkedCount(root string, on bool) *int {
	count := 0
	if on {
		return &count
	}
	agents, err := memoryTargets(root, "", "", true)
	if err != nil {
		return nil
	}
	intervals := remoteonlyOnIntervals(root, time.Now())
	for _, agent := range agents {
		notes, err := memory.List(root, agent, memory.Filter{})
		if err != nil {
			continue
		}
		for _, n := range notes {
			if remoteonlyMarks(n, intervals, on) {
				count++
			}
		}
	}
	return &count
}

func emitRemoteonlyStatusJSON() {
	var doc remoteonlyStatusDoc
	if root, err := remoteonlyStatusRoot(); err != nil {
		doc = newRemoteonlyStatusDoc("error", err.Error())
	} else {
		doc = readRemoteonlyStatus(root).doc
	}
	// A document of strings, numbers, booleans and slices of them cannot fail to marshal.
	data, _ := json.Marshal(doc)
	fmt.Println(string(data))
}

func printRemoteonlyStatus(root string) {
	r := readRemoteonlyStatus(root)
	doc := r.doc
	fmt.Println("remoteonly: " + doc.State)
	switch r.kind {
	case remoteonlyStateUnrecognised:
		fmt.Println("error: unrecognised value in the mode setting; treated as off")
	case remoteonlyStateUnreadable:
		fmt.Printf("error: the mode setting cannot be read (%v); treated as off\n", r.stateErr)
	}
	if doc.SetBy != "" {
		fmt.Printf("set by: %s (%s) at %s -> %s\n", doc.SetBy, doc.SetSource, doc.SetAt, doc.SetTo)
	} else {
		fmt.Println("set by: no toggle recorded")
	}
	switch {
	case doc.LogMissing:
		fmt.Println("warning: the toggle history is missing; notes recorded while the mode was on cannot be marked")
	case doc.LogMismatch:
		fmt.Println("warning: the current state has no matching toggle record; it was changed outside af remoteonly, or an af remoteonly on/off stopped part-way")
	}
	fmt.Print(remoteonlyHookAfWarning())
	if doc.Since != "" {
		fmt.Println("since: " + doc.Since)
	} else {
		fmt.Println("since: no on recorded")
	}
	printRemoteonlyEvents("refused since last on", doc.Refused, false)
	printRemoteonlyEvents("delivered since last on", doc.Delivered, false)
	printRemoteonlyEvents("workflows ended since last on", doc.Workflows, true)
	fmt.Printf("guard errors since last on: %d\n", doc.GuardErrors)
	if r.heldErr != nil {
		fmt.Printf("held improvement edits: unknown (cannot be listed: %v)\n", r.heldErr)
	} else {
		fmt.Printf("held improvement edits: %d\n", len(doc.Held))
	}
	for _, p := range doc.Held {
		fmt.Println("  " + p)
	}
	switch {
	case doc.MarkedNotes == nil:
		fmt.Println("marked notes: unknown (agent roster unreadable)")
	case doc.State == "on":
		fmt.Println("marked notes: 0 (marking applies while the mode is off)")
	default:
		fmt.Printf("marked notes: %d\n", *doc.MarkedNotes)
	}
	if doc.PRListCommand != "" {
		fmt.Println("pull requests opened since the last on: " + doc.PRListCommand)
	} else {
		fmt.Println("pull requests opened since the last on: none (no on recorded)")
	}
}

func printRemoteonlyEvents(header string, events []remoteonlyEventDoc, workflow bool) {
	fmt.Printf("%s: %d\n", header, len(events))
	for _, ev := range events {
		fields := ev.Fields
		if workflow {
			fields = []string{fields[0], fields[1], "ended-after", fields[2], "not-run", fields[3]}
		}
		fmt.Println("  " + ev.At + " " + strings.Join(fields, " "))
	}
}
