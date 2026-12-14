package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/stempeck/agentfactory/internal/memory"
)

// remoteonlyFlagNames lists every flag on remoteonlyCmd: the command is a package singleton, so a
// --json left set by one test silently reroutes every later human-path test through JSON.
var remoteonlyFlagNames = []string{"json"}

func roResetFlags(t *testing.T) {
	t.Helper()
	for _, name := range remoteonlyFlagNames {
		f := remoteonlyCmd.Flags().Lookup(name)
		if f == nil {
			continue
		}
		if err := f.Value.Set(f.DefValue); err != nil {
			t.Fatalf("resetting --%s: %v", name, err)
		}
		f.Changed = false
	}
}

// roEnableJSON registers the reset before it sets the flag, so a t.Fatal between the two cannot
// leak --json into a sibling test.
func roEnableJSON(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { roResetFlags(t) })
	if err := remoteonlyCmd.Flags().Set("json", "true"); err != nil {
		t.Fatalf("set --json: %v", err)
	}
}

func forceGuardWired(t *testing.T, v bool) {
	t.Helper()
	orig := remoteonlyGuardWired
	t.Cleanup(func() { remoteonlyGuardWired = orig })
	remoteonlyGuardWired = v
}

// roFactory is a factory.json-only factory at a symlink-resolved path, so the root the verb
// resolves compares equal to the one the test holds.
func roFactory(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(setupTestFactoryForFidelity(t))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// roEnter moves the process into root and proves the verb will resolve exactly root. The test
// binary's own cwd sits inside a real factory, so a verb test that skipped this would toggle it.
func roEnter(t *testing.T, root string) {
	t.Helper()
	t.Chdir(root)
	t.Setenv("AF_ROOT", "")
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got, err := resolveInvokerRoot(wd)
	if err != nil || got != root {
		t.Fatalf("fixture would resolve %q (err %v), want the temp factory %q", got, err, root)
	}
}

// roEnterNoFactory moves the process into a directory no factory encloses.
func roEnterNoFactory(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	t.Setenv("AF_ROOT", "")
	if got, err := resolveInvokerRoot(dir); err == nil {
		t.Fatalf("fixture %q resolves to factory %q; the unresolvable-root case would be vacuous", dir, got)
	}
}

func roRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	rootCmd.SetOut(nil)
	rootCmd.SetErr(nil)
	var runErr error
	out := captureStdout(t, func() {
		runErr = runRemoteonly(remoteonlyCmd, args)
	})
	return out, runErr
}

func roStatePath(root string) string { return filepath.Join(root, ".agentfactory", ".remoteonly") }
func roLogPath(root string) string   { return filepath.Join(root, ".agentfactory", ".remoteonly.log") }
func roEventsPath(root string) string {
	return filepath.Join(root, ".agentfactory", ".remoteonly-events.log")
}
func roHeldDir(root string) string { return filepath.Join(root, ".agentfactory", "remoteonly-held") }
func roMarkerPath(root string) string {
	return filepath.Join(root, ".runtime", "remoteonly_guard_degraded")
}

func roWriteState(t *testing.T, root, s string) {
	t.Helper()
	writeFixtureFile(t, roStatePath(root), s)
}

func roLogLine(at time.Time, actor, state string) string {
	return at.UTC().Format(time.RFC3339Nano) + " " + actor + " " + remoteonlySourceCLI + " " + state
}

func roWriteLines(t *testing.T, path string, lines ...string) {
	t.Helper()
	writeFixtureFile(t, path, strings.Join(lines, "\n")+"\n")
}

func roEventLine(at time.Time, rest string) string {
	return at.UTC().Format(time.RFC3339Nano) + " " + rest
}

func roWriteMarker(t *testing.T, root string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, ".runtime"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFixtureFile(t, roMarkerPath(root), "")
}

func roWriteHeld(t *testing.T, root, name string) string {
	t.Helper()
	if err := os.MkdirAll(roHeldDir(root), 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(roHeldDir(root), name)
	writeFixtureFile(t, p, "[formula]\n")
	return p
}

func roMkdirState(t *testing.T, root string) {
	t.Helper()
	if err := os.Mkdir(roStatePath(root), 0o755); err != nil {
		t.Fatal(err)
	}
}

func roLines(out string) []string {
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimRight(out, "\n"), "\n")
}

func roFirstLine(out string) string {
	if ls := roLines(out); len(ls) > 0 {
		return ls[0]
	}
	return ""
}

func roIndexOfPrefix(lines []string, prefix string) int {
	for i, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

func roHasLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

func roExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func roReadOrAbsent(t *testing.T, path string) (string, bool) {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b), true
}

// roDecodeOneLineJSON requires the whole stdout to be exactly one newline-terminated JSON object.
func roDecodeOneLineJSON(t *testing.T, out string) map[string]json.RawMessage {
	t.Helper()
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\n") {
		t.Fatalf("status --json must print exactly one line on stdout, got %q", out)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("status --json output %q is not a JSON object: %v", out, err)
	}
	return doc
}

func roJSONString(t *testing.T, doc map[string]json.RawMessage, key string) string {
	t.Helper()
	raw, ok := doc[key]
	if !ok {
		t.Fatalf("status --json has no %q key: %v", key, doc)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("status --json %q = %s is not a string: %v", key, raw, err)
	}
	return s
}

var roSchemaKeys = []string{
	"delivered", "error", "guard_errors", "held", "log_mismatch", "log_missing", "marked_notes",
	"pr_list_command", "refused", "set_at", "set_by", "set_source", "set_to", "since", "state",
	"workflows",
}

func roKeys(doc map[string]json.RawMessage) []string {
	keys := make([]string, 0, len(doc))
	for k := range doc {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// roRich is the fixture every status surface is asserted against: state off, one closed
// on-interval [t1, t3], events on both sides of t1, one held edit, and one pull-request note per
// vault inside the interval (plus decoys that must not be counted or shown).
type roRich struct {
	root     string
	t1, t3   time.Time
	heldPath string
}

const (
	roRefusedRoute  = "gh-pr-create"
	roDelivered     = "alice inst-1 feature/x 0123abcd"
	roOldBranch     = "old/branch"
	roWorkflowRepo  = "o/r#12"
	roWorkflowLabel = "needs-review"
	roHeldName      = "myformula-inst1.formula.toml"
)

func roRichFixture(t *testing.T) roRich {
	t.Helper()
	unresolved, _ := setupMemoryFixture(t)
	root, err := filepath.EvalSymlinks(unresolved)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	t1 := time.Date(2026, 11, 30, 10, 0, 0, 123456789, time.UTC)
	t2 := time.Date(2026, 11, 30, 10, 30, 0, 0, time.UTC)
	t3 := time.Date(2026, 11, 30, 11, 0, 0, 987654321, time.UTC)

	roWriteState(t, root, "off\n")
	roWriteLines(t, roLogPath(root), roLogLine(t1, "operator", "on"), roLogLine(t3, "operator", "off"))
	roWriteLines(t, roEventsPath(root),
		roEventLine(t0, "delivered bob inst-0 "+roOldBranch+" deadbeef"),
		roEventLine(t1.Add(time.Minute), "refused alice "+roRefusedRoute),
		roEventLine(t1.Add(2*time.Minute), "delivered "+roDelivered),
		roEventLine(t1.Add(3*time.Minute), "workflow "+roWorkflowRepo+" "+roWorkflowLabel+" ended-after implement not-run review,merge"),
		roEventLine(t1.Add(4*time.Minute), "guard-error bob E1"),
		roEventLine(t1.Add(5*time.Minute), "guard-error bob E2"),
	)
	held := roWriteHeld(t, root, roHeldName)

	prBody := "When the step is done, open a pull request with gh pr create."
	seedNote(t, root, "alice", memory.Note{ID: "alice-pr", Type: memory.TypeGotcha, Created: t2, Body: prBody})
	seedNote(t, root, "bob", memory.Note{ID: "bob-pr", Type: memory.TypeGotcha, Created: t2, Body: prBody})
	seedNote(t, root, "alice", memory.Note{ID: "alice-plain", Type: memory.TypeGotcha, Created: t2, Body: "the build needs jq on PATH"})
	seedNote(t, root, "bob", memory.Note{ID: "bob-early-pr", Type: memory.TypeGotcha, Created: t0, Body: prBody})

	return roRich{root: root, t1: t1, t3: t3, heldPath: held}
}

// roMemoryFactory is setupMemoryFixture resolved through symlinks: a factory WITH a roster.
func roMemoryFactory(t *testing.T) string {
	t.Helper()
	unresolved, _ := setupMemoryFixture(t)
	root, err := filepath.EvalSymlinks(unresolved)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRemoteonlyState_AbsentIsOff(t *testing.T) {
	root := roFactory(t)
	asOperator(t)
	roEnter(t, root)

	pins := []struct{ name, got, want string }{
		{"remoteonlyFile", remoteonlyFile(root), filepath.Join(root, ".agentfactory", ".remoteonly")},
		{"remoteonlyLogFile", remoteonlyLogFile(root), filepath.Join(root, ".agentfactory", ".remoteonly.log")},
		{"remoteonlyEventsFile", remoteonlyEventsFile(root), filepath.Join(root, ".agentfactory", ".remoteonly-events.log")},
		{"remoteonlyHeldDir", remoteonlyHeldDir(root), filepath.Join(root, ".agentfactory", "remoteonly-held")},
		{"remoteonlyDegradedMarker", remoteonlyDegradedMarker(root), filepath.Join(root, ".runtime", "remoteonly_guard_degraded")},
	}
	for _, p := range pins {
		if p.got != p.want {
			t.Errorf("%s(root) = %q, want %q", p.name, p.got, p.want)
		}
	}

	if roExists(filepath.Join(root, ".agentfactory", "agents.json")) {
		t.Fatal("fixture must have no agents.json: status has to exit 0 without a roster")
	}
	if remoteonlyEnabled(root) {
		t.Error("remoteonlyEnabled with no state file = true, want false")
	}
	kind, err := remoteonlyState(root)
	if kind != remoteonlyStateAbsent || err != nil {
		t.Errorf("remoteonlyState with no state file = (%q, %v), want (%q, nil)", kind, err, remoteonlyStateAbsent)
	}

	for _, args := range [][]string{{}, {"status"}} {
		out, err := roRun(t, args...)
		if err != nil {
			t.Errorf("status %v: err = %v, want nil (status always exits 0)", args, err)
		}
		if got := roFirstLine(out); got != "remoteonly: off" {
			t.Errorf("status %v: first line = %q, want %q (full output %q)", args, got, "remoteonly: off", out)
		}
	}
	if roExists(roStatePath(root)) || roExists(roLogPath(root)) {
		t.Error("status is read-only, but a state or toggle-log file now exists")
	}
}

func TestRemoteonlyState_UnrecognisedValueReportedAsOff(t *testing.T) {
	const errLine = "error: unrecognised value in the mode setting; treated as off"
	cases := []struct {
		name, content string
		enabled       bool
		kind          remoteonlyStateKind
		firstLine     string
		wantErrLine   bool
	}{
		{"Yes", "Yes\n", false, remoteonlyStateUnrecognised, "remoteonly: off", true},
		{"upper ON", "ON\n", false, remoteonlyStateUnrecognised, "remoteonly: off", true},
		{"padded on", " on \n", true, remoteonlyStateOn, "remoteonly: on", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := roFactory(t)
			asOperator(t)
			roEnter(t, root)
			roWriteState(t, root, tc.content)

			if got := remoteonlyEnabled(root); got != tc.enabled {
				t.Errorf("remoteonlyEnabled(%q) = %v, want %v", tc.content, got, tc.enabled)
			}
			kind, err := remoteonlyState(root)
			if kind != tc.kind || err != nil {
				t.Errorf("remoteonlyState(%q) = (%q, %v), want (%q, nil)", tc.content, kind, err, tc.kind)
			}
			out, err := roRun(t, "status")
			if err != nil {
				t.Errorf("status: err = %v, want nil", err)
			}
			lines := roLines(out)
			if got := roFirstLine(out); got != tc.firstLine {
				t.Errorf("status first line = %q, want %q (full output %q)", got, tc.firstLine, out)
			}
			if has := roHasLine(lines, errLine); has != tc.wantErrLine {
				t.Errorf("status has line %q = %v, want %v (full output %q)", errLine, has, tc.wantErrLine, out)
			}
			if tc.wantErrLine && strings.Contains(out, strings.TrimSpace(tc.content)) {
				t.Errorf("status echoes the unrecognised value %q; an agent-writable value must not be echoed: %q", tc.content, out)
			}
		})
	}
}

func TestRemoteonlyStatusJSON_AlwaysExitsZero(t *testing.T) {
	cases := []struct {
		name      string
		arrange   func(t *testing.T, root string)
		wantState string
	}{
		{"absent", func(t *testing.T, root string) {}, "off"},
		{"on", func(t *testing.T, root string) { roWriteState(t, root, "on\n") }, "on"},
		{"off", func(t *testing.T, root string) { roWriteState(t, root, "off\n") }, "off"},
		{"unrecognised", func(t *testing.T, root string) { roWriteState(t, root, "Yes\n") }, "off"},
		{"unreadable", func(t *testing.T, root string) { roMkdirState(t, root) }, "off"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := roFactory(t)
			asOperator(t)
			roEnter(t, root)
			tc.arrange(t, root)
			roEnableJSON(t)

			out, err := roRun(t, "status")
			if err != nil {
				t.Errorf("status --json: err = %v, want nil (always exit 0)", err)
			}
			doc := roDecodeOneLineJSON(t, out)
			if got := roJSONString(t, doc, "state"); got != tc.wantState {
				t.Errorf("state = %q, want %q (doc %s)", got, tc.wantState, out)
			}
			errText := roJSONString(t, doc, "error")
			switch tc.name {
			case "unreadable":
				if !strings.Contains(errText, "is a directory") {
					t.Errorf("error = %q, want the syscall text %q", errText, "is a directory")
				}
				if strings.Contains(errText, ".remoteonly") || strings.Contains(errText, root) {
					t.Errorf("error = %q names the state file or the factory root", errText)
				}
				kind, rerr := remoteonlyState(root)
				if kind != remoteonlyStateUnreadable || !errors.Is(rerr, syscall.EISDIR) {
					t.Errorf("remoteonlyState(dir) = (%q, %v), want (%q, EISDIR)", kind, rerr, remoteonlyStateUnreadable)
				}
				if rerr != nil && strings.Contains(rerr.Error(), ".remoteonly") {
					t.Errorf("remoteonlyState error %q carries the path; it must be the bare syscall error", rerr)
				}
			case "unrecognised":
				if !strings.Contains(errText, "treated as off") {
					t.Errorf("error = %q, want it to say %q", errText, "treated as off")
				}
			default:
				if errText != "" {
					t.Errorf("error = %q, want empty", errText)
				}
			}

			bare, err := roRun(t)
			if err != nil {
				t.Errorf("bare --json: err = %v, want nil", err)
			}
			if bare != out {
				t.Errorf("bare --json printed %q, status --json printed %q; want the same document", bare, out)
			}
		})
	}

	t.Run("unresolvable root", func(t *testing.T) {
		asOperator(t)
		roEnterNoFactory(t)
		roEnableJSON(t)

		for _, args := range [][]string{{"status"}, {}} {
			out, err := roRun(t, args...)
			if err != nil {
				t.Errorf("status --json %v outside a factory: err = %v, want nil", args, err)
			}
			doc := roDecodeOneLineJSON(t, out)
			if got := roJSONString(t, doc, "state"); got != "error" {
				t.Errorf("state = %q, want %q", got, "error")
			}
			if roJSONString(t, doc, "error") == "" {
				t.Error("error is empty for an unresolvable root")
			}
		}
	})
}

func TestRemoteonlyStatusJSON_SchemaSnapshot(t *testing.T) {
	t.Run("empty factory carries every key with zero values", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		roEnableJSON(t)

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("err = %v, want nil", err)
		}
		doc := roDecodeOneLineJSON(t, out)
		if got := roKeys(doc); !reflect.DeepEqual(got, roSchemaKeys) {
			t.Errorf("key set = %v, want %v", got, roSchemaKeys)
		}
		for _, k := range []string{"refused", "delivered", "workflows", "held"} {
			if raw, ok := doc[k]; !ok || string(raw) != "[]" {
				t.Errorf("%s = %s, want [] (an empty list, never null)", k, raw)
			}
		}
		if raw := doc["marked_notes"]; string(raw) != "null" {
			t.Errorf("marked_notes without an agent roster = %s, want null", raw)
		}
		if got := roJSONString(t, doc, "pr_list_command"); got != "" {
			t.Errorf("pr_list_command with no on recorded = %q, want empty", got)
		}
	})

	t.Run("rich fixture", func(t *testing.T) {
		fx := roRichFixture(t)
		asOperator(t)
		roEnter(t, fx.root)
		roEnableJSON(t)

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("err = %v, want nil", err)
		}
		doc := roDecodeOneLineJSON(t, out)
		if got := roKeys(doc); !reflect.DeepEqual(got, roSchemaKeys) {
			t.Errorf("key set = %v, want %v", got, roSchemaKeys)
		}
		if got := roJSONString(t, doc, "state"); got != "off" {
			t.Errorf("state = %q, want off", got)
		}
		for k, want := range map[string]string{"set_by": "operator", "set_source": "cli", "set_to": "off"} {
			if got := roJSONString(t, doc, k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		if at, perr := time.Parse(time.RFC3339Nano, roJSONString(t, doc, "set_at")); perr != nil || !at.Equal(fx.t3) {
			t.Errorf("set_at = %s, want %s", doc["set_at"], fx.t3.Format(time.RFC3339Nano))
		}
		if at, perr := time.Parse(time.RFC3339Nano, roJSONString(t, doc, "since")); perr != nil || !at.Equal(fx.t1) {
			t.Errorf("since = %s, want %s", doc["since"], fx.t1.Format(time.RFC3339Nano))
		}
		for k, want := range map[string]int{"refused": 1, "delivered": 1, "workflows": 1} {
			var events []map[string]json.RawMessage
			if err := json.Unmarshal(doc[k], &events); err != nil || len(events) != want {
				t.Errorf("%s = %s, want %d event object(s)", k, doc[k], want)
				continue
			}
			for _, ev := range events {
				if got := roKeys(ev); !reflect.DeepEqual(got, []string{"at", "fields"}) {
					t.Errorf("%s event keys = %v, want [at fields]", k, got)
				}
			}
		}
		var held []json.RawMessage
		if err := json.Unmarshal(doc["held"], &held); err != nil || len(held) != 1 || !strings.Contains(string(held[0]), roHeldName) {
			t.Errorf("held = %s, want one entry naming %s", doc["held"], roHeldName)
		}
		for k, want := range map[string]string{"guard_errors": "2", "marked_notes": "2", "log_missing": "false", "log_mismatch": "false"} {
			if got := string(doc[k]); got != want {
				t.Errorf("%s = %s, want %s", k, got, want)
			}
		}
		if got := roJSONString(t, doc, "pr_list_command"); !strings.HasPrefix(got, `gh pr list --state all --search "created:>=`) {
			t.Errorf("pr_list_command = %q, want the gh pr list command", got)
		}
	})

	t.Run("unresolvable root", func(t *testing.T) {
		asOperator(t)
		roEnterNoFactory(t)
		roEnableJSON(t)

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("err = %v, want nil", err)
		}
		doc := roDecodeOneLineJSON(t, out)
		if got := roKeys(doc); !reflect.DeepEqual(got, roSchemaKeys) {
			t.Errorf("key set = %v, want %v", got, roSchemaKeys)
		}
	})
}

func TestRemoteonly_OnOffRequireOperator(t *testing.T) {
	identities := []struct {
		name string
		set  func(t *testing.T)
	}{
		{"AF_ROLE", func(t *testing.T) {
			installFakeTmuxPresent(t)
			t.Setenv("AF_ROLE", "manager")
			t.Setenv("TMUX", "")
		}},
		{"tmux session", func(t *testing.T) { asTmuxSession(t, "af-manager") }},
	}
	for _, wired := range []bool{true, false} {
		for _, id := range identities {
			for _, withFiles := range []bool{true, false} {
				for _, verb := range []string{"on", "off"} {
					name := id.name + "/" + verb
					if wired {
						name += "/wired"
					} else {
						name += "/not-wired"
					}
					if withFiles {
						name += "/with-files"
					} else {
						name += "/no-files"
					}
					t.Run(name, func(t *testing.T) {
						root := roFactory(t)
						roEnter(t, root)
						roWriteMarker(t, root)
						if withFiles {
							roWriteState(t, root, "off\n")
							roWriteLines(t, roLogPath(root), roLogLine(time.Now().Add(-time.Hour), "operator", "off"))
						}
						stateBefore, stateExisted := roReadOrAbsent(t, roStatePath(root))
						logBefore, logExisted := roReadOrAbsent(t, roLogPath(root))
						forceGuardWired(t, wired)
						id.set(t)

						_, err := roRun(t, verb)
						if err == nil {
							t.Fatalf("%s from an agent: err = nil, want the toggle refusal", verb)
						}
						if err.Error() != remoteonlyToggleRefusal {
							t.Errorf("%s from an agent: err = %q, want remoteonlyToggleRefusal", verb, err.Error())
						}
						stateAfter, stateExists := roReadOrAbsent(t, roStatePath(root))
						logAfter, logExists := roReadOrAbsent(t, roLogPath(root))
						if stateExists != stateExisted || stateAfter != stateBefore {
							t.Errorf("state changed on refusal: before (%v) %q, after (%v) %q", stateExisted, stateBefore, stateExists, stateAfter)
						}
						if logExists != logExisted || logAfter != logBefore {
							t.Errorf("toggle log changed on refusal: before (%v) %q, after (%v) %q", logExisted, logBefore, logExists, logAfter)
						}
						if !roExists(roMarkerPath(root)) {
							t.Error("the degraded marker was removed by a refused toggle")
						}
					})
				}
			}
		}
	}

	t.Run("refusal text", func(t *testing.T) {
		for _, banned := range []string{"AF_ROLE", "TMUX", "tmux", "display-message", "#S", "$TMUX",
			"stops the whole factory", "kill YOU", "every sibling agent"} {
			if strings.Contains(remoteonlyToggleRefusal, banned) {
				t.Errorf("remoteonlyToggleRefusal contains %q", banned)
			}
		}
	})
}

func TestRemoteonlyOn_RefusesUntilGuardWired(t *testing.T) {
	t.Run("no files", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		forceGuardWired(t, false)

		out, err := roRun(t, "on")
		if err == nil {
			t.Fatal("on with the guard not wired: err = nil, want a refusal")
		}
		if err.Error() != remoteonlyNotWiredRefusal {
			t.Errorf("err = %q, want remoteonlyNotWiredRefusal %q", err.Error(), remoteonlyNotWiredRefusal)
		}
		if err.Error() == remoteonlyToggleRefusal {
			t.Error("the interlock refusal must be distinct from the agent-context refusal")
		}
		if strings.Contains(err.Error(), ".remoteonly") {
			t.Errorf("refusal %q names the state file", err.Error())
		}
		if strings.Contains(out, "remoteonly: on") {
			t.Errorf("stdout claims the mode is on: %q", out)
		}
		if roExists(roStatePath(root)) || roExists(roLogPath(root)) {
			t.Error("a refused on wrote the state file or the toggle log")
		}
	})

	t.Run("existing files and marker untouched", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		forceGuardWired(t, false)
		roWriteState(t, root, "off\n")
		logLine := roLogLine(time.Now().Add(-time.Hour), "operator", "off")
		roWriteLines(t, roLogPath(root), logLine)
		roWriteMarker(t, root)

		_, err := roRun(t, "on")
		if err == nil || err.Error() != remoteonlyNotWiredRefusal {
			t.Errorf("err = %v, want remoteonlyNotWiredRefusal", err)
		}
		if got, _ := roReadOrAbsent(t, roStatePath(root)); got != "off\n" {
			t.Errorf("state = %q, want it unchanged %q", got, "off\n")
		}
		if got, _ := roReadOrAbsent(t, roLogPath(root)); got != logLine+"\n" {
			t.Errorf("toggle log = %q, want it unchanged", got)
		}
		if !roExists(roMarkerPath(root)) {
			t.Error("a refused on removed the degraded marker")
		}
	})
}

func TestRemoteonlyOn_WritesLogThenState(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		forceGuardWired(t, true)
		roWriteMarker(t, root)
		prior := roLogLine(time.Now().Add(-time.Hour), "operator", "off")
		roWriteLines(t, roLogPath(root), prior)

		before := time.Now().UTC()
		out, err := roRun(t, "on")
		after := time.Now().UTC()
		if err != nil {
			t.Errorf("on: err = %v, want nil", err)
		}
		if got, _ := roReadOrAbsent(t, roStatePath(root)); got != "on\n" {
			t.Errorf("state = %q, want %q", got, "on\n")
		}
		logText, _ := roReadOrAbsent(t, roLogPath(root))
		lines := roLines(logText)
		if len(lines) != 2 || lines[0] != prior {
			t.Fatalf("toggle log = %q, want the prior line kept and one line appended", logText)
		}
		f := strings.Fields(lines[1])
		if len(f) != 4 {
			t.Fatalf("appended line %q has %d fields, want 4", lines[1], len(f))
		}
		at, perr := time.Parse(time.RFC3339Nano, f[0])
		if perr != nil || at.Location() != time.UTC || at.Before(before) || at.After(after) {
			t.Errorf("timestamp %q: want RFC3339Nano UTC within the call (parse err %v)", f[0], perr)
		}
		if f[1] != "operator" || f[2] != "cli" || f[3] != "on" {
			t.Errorf("appended line %q, want <ts> operator cli on", lines[1])
		}
		if roExists(roMarkerPath(root)) {
			t.Error("on left the degraded marker in place; it must re-arm the degraded mail")
		}
		if out != remoteonlyOnText {
			t.Errorf("stdout = %q, want remoteonlyOnText %q", out, remoteonlyOnText)
		}
	})

	t.Run("append fails", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		forceGuardWired(t, true)
		roWriteMarker(t, root)
		if err := os.Mkdir(roLogPath(root), 0o755); err != nil {
			t.Fatal(err)
		}

		out, err := roRun(t, "on")
		if !errors.Is(err, syscall.EISDIR) {
			t.Errorf("on with an unwritable toggle log: err = %v, want the append's EISDIR", err)
		}
		if roExists(roStatePath(root)) {
			t.Error("state file exists after a failed append; the log line must be written first")
		}
		if !roExists(roMarkerPath(root)) {
			t.Error("degraded marker removed although on failed")
		}
		if strings.Contains(out, "remoteonly: on") {
			t.Errorf("stdout claims the mode is on: %q", out)
		}
	})
}

func TestRemoteonlyOff_WritesStateThenLog(t *testing.T) {
	offLine := func(t *testing.T, line string) {
		t.Helper()
		f := strings.Fields(line)
		if len(f) != 4 || f[1] != "operator" || f[2] != "cli" || f[3] != "off" {
			t.Errorf("appended line %q, want <ts> operator cli off", line)
			return
		}
		if _, err := time.Parse(time.RFC3339Nano, f[0]); err != nil {
			t.Errorf("timestamp %q is not RFC3339Nano: %v", f[0], err)
		}
	}

	t.Run("no files", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)

		out, err := roRun(t, "off")
		if err != nil {
			t.Errorf("off: err = %v, want nil", err)
		}
		if got, _ := roReadOrAbsent(t, roStatePath(root)); got != "off\n" {
			t.Errorf("state = %q, want %q", got, "off\n")
		}
		logText, _ := roReadOrAbsent(t, roLogPath(root))
		lines := roLines(logText)
		if len(lines) != 1 {
			t.Fatalf("toggle log = %q, want exactly one off line", logText)
		}
		offLine(t, lines[0])
		if out != remoteonlyOffText {
			t.Errorf("stdout = %q, want exactly remoteonlyOffText %q", out, remoteonlyOffText)
		}
	})

	t.Run("already off still appends", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		t1 := time.Now().Add(-2 * time.Hour)
		prior := []string{roLogLine(t1, "operator", "on"), roLogLine(t1.Add(time.Hour), "operator", "off")}
		roWriteState(t, root, "off\n")
		roWriteLines(t, roLogPath(root), prior...)

		if _, err := roRun(t, "off"); err != nil {
			t.Errorf("off: err = %v, want nil", err)
		}
		logText, _ := roReadOrAbsent(t, roLogPath(root))
		lines := roLines(logText)
		if len(lines) != 3 || lines[0] != prior[0] || lines[1] != prior[1] {
			t.Fatalf("toggle log = %q, want the two prior lines and one appended off line", logText)
		}
		offLine(t, lines[2])
	})

	t.Run("append fails after the state is written", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		roWriteState(t, root, "on\n")
		if err := os.Mkdir(roLogPath(root), 0o755); err != nil {
			t.Fatal(err)
		}

		out, err := roRun(t, "off")
		if got, _ := roReadOrAbsent(t, roStatePath(root)); got != "off\n" {
			t.Errorf("state = %q, want %q: off writes the state before the log", got, "off\n")
		}
		if !errors.Is(err, syscall.EISDIR) {
			t.Errorf("off with an unwritable toggle log: err = %v, want the append's EISDIR returned", err)
		}
		if out != "" {
			t.Errorf("stdout = %q, want nothing printed when the append fails", out)
		}
	})

	t.Run("delivered branches and held edits", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		t1 := time.Date(2026, 11, 30, 10, 0, 0, 123456789, time.UTC)
		roWriteState(t, root, "on\n")
		roWriteLines(t, roLogPath(root), roLogLine(t1, "operator", "on"))
		roWriteLines(t, roEventsPath(root),
			roEventLine(t1.Add(-time.Hour), "delivered bob inst-0 "+roOldBranch+" deadbeef"),
			roEventLine(t1.Add(time.Minute), "refused alice "+roRefusedRoute),
			roEventLine(t1.Add(2*time.Minute), "delivered "+roDelivered),
		)
		held := roWriteHeld(t, root, roHeldName)

		out, err := roRun(t, "off")
		if err != nil {
			t.Errorf("off: err = %v, want nil", err)
		}
		if !strings.HasPrefix(out, remoteonlyOffText) {
			t.Errorf("stdout = %q, want it to start with remoteonlyOffText", out)
		}
		lines := roLines(out)
		bi := roIndexOfPrefix(lines, "Branches delivered since the last on:")
		if bi < 0 || bi+1 >= len(lines) || lines[bi+1] != "  "+roDelivered {
			t.Errorf("stdout = %q, want a %q block listing %q", out, "Branches delivered since the last on:", "  "+roDelivered)
		}
		if strings.Contains(out, roOldBranch) {
			t.Errorf("stdout lists a branch delivered before the last on: %q", out)
		}
		if strings.Contains(out, roRefusedRoute) {
			t.Errorf("off lists refused events; it lists only delivered branches: %q", out)
		}
		hi := roIndexOfPrefix(lines, "Held improvement edits:")
		if hi < 0 || hi+1 >= len(lines) || strings.TrimSpace(lines[hi+1]) != held {
			t.Errorf("stdout = %q, want a %q block listing %q", out, "Held improvement edits:", held)
		}
	})
}

func TestRemoteonlyCommandRegistered(t *testing.T) {
	c, _, err := rootCmd.Find([]string{"remoteonly"})
	if err != nil {
		t.Fatalf("rootCmd.Find(remoteonly): %v — af remoteonly is unreachable from the CLI", err)
	}
	if c != remoteonlyCmd || c.Name() != "remoteonly" || c.Parent() != rootCmd {
		t.Fatalf("rootCmd.Find(remoteonly) = %q (parent %v), want remoteonlyCmd as a child of rootCmd", c.Name(), c.Parent())
	}
	if want := []string{"on", "off", "status"}; !reflect.DeepEqual(c.ValidArgs, want) {
		t.Errorf("ValidArgs = %v, want %v", c.ValidArgs, want)
	}
	if err := c.ValidateArgs([]string{"of"}); err == nil || !strings.Contains(err.Error(), `invalid argument "of" for "af remoteonly"`) {
		t.Errorf("ValidateArgs([of]) = %v, want cobra's invalid-argument error", err)
	}
	if err := c.ValidateArgs([]string{"on", "off"}); err == nil {
		t.Error("ValidateArgs([on off]) = nil, want at most one argument")
	}
	for _, ok := range [][]string{nil, {"on"}, {"off"}, {"status"}} {
		if err := c.ValidateArgs(ok); err != nil {
			t.Errorf("ValidateArgs(%v) = %v, want nil", ok, err)
		}
	}
	if f := c.Flags().Lookup("json"); f == nil || f.Value.Type() != "bool" {
		t.Errorf("--json flag = %v, want a bool flag", f)
	}

	t.Run("Execute routes through argument validation", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)

		var calls [][]string
		origRunE := remoteonlyCmd.RunE
		remoteonlyCmd.RunE = func(_ *cobra.Command, args []string) error {
			calls = append(calls, append([]string(nil), args...))
			return nil
		}
		var buf bytes.Buffer
		t.Cleanup(func() {
			remoteonlyCmd.RunE = origRunE
			rootCmd.SetOut(nil)
			rootCmd.SetErr(nil)
			rootCmd.SetArgs(nil)
			roResetFlags(t)
		})
		rootCmd.SetOut(&buf)
		rootCmd.SetErr(&buf)

		rootCmd.SetArgs([]string{"remoteonly", "of"})
		err := rootCmd.Execute()
		if err == nil || !strings.Contains(err.Error(), `invalid argument "of" for "af remoteonly"`) {
			t.Errorf("Execute(remoteonly of) = %v, want cobra's invalid-argument error", err)
		}
		if len(calls) != 0 {
			t.Errorf("RunE ran for a rejected argument: %v", calls)
		}

		rootCmd.SetArgs([]string{"remoteonly", "status"})
		if err := rootCmd.Execute(); err != nil {
			t.Errorf("Execute(remoteonly status) = %v, want nil", err)
		}
		if len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"status"}) {
			t.Errorf("RunE calls = %v, want exactly one with [status]", calls)
		}
		if roExists(roStatePath(root)) || roExists(roLogPath(root)) {
			t.Error("the recorder must stand in for RunE; a state file or log was written")
		}
	})
}

func TestRemoteonlyStatus_PrintsEveryInterfaceLine(t *testing.T) {
	const (
		r13 = "warning: the toggle history is missing; notes recorded while the mode was on cannot be marked"
		r14 = "warning: the current state has no matching toggle record; it was changed outside af remoteonly, or an af remoteonly on/off stopped part-way"
	)
	forbidden := regexp.MustCompile(`(?i)unguarded|without the guard|launch`)

	t.Run("rich fixture", func(t *testing.T) {
		fx := roRichFixture(t)
		asOperator(t)
		roEnter(t, fx.root)
		t.Setenv("PATH", t.TempDir())

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("status: err = %v, want nil", err)
		}
		lines := roLines(out)
		if got := roFirstLine(out); got != "remoteonly: off" {
			t.Fatalf("first line = %q, want %q (full output %q)", got, "remoteonly: off", out)
		}

		wantSetBy := "set by: operator (cli) at " + fx.t3.Format(time.RFC3339Nano) + " -> off"
		if !roHasLine(lines, wantSetBy) {
			t.Errorf("no line %q in %q", wantSetBy, out)
		}
		if roIndexOfPrefix(lines, "warning:") >= 0 || roIndexOfPrefix(lines, "error:") >= 0 {
			t.Errorf("state off matches the last toggle, yet a warning or error line is printed: %q", out)
		}
		wantSince := "since: " + fx.t1.Format(time.RFC3339Nano)
		if !roHasLine(lines, wantSince) {
			t.Errorf("no line %q in %q", wantSince, out)
		}

		sections := []struct {
			header string
			fields []string
		}{
			{"refused since last on: 1", []string{"alice", roRefusedRoute}},
			{"delivered since last on: 1", strings.Fields(roDelivered)},
			{"workflows ended since last on: 1", []string{roWorkflowRepo, roWorkflowLabel}},
		}
		for _, s := range sections {
			i := roIndexOfPrefix(lines, s.header)
			if i < 0 || lines[i] != s.header {
				t.Errorf("no line %q in %q", s.header, out)
				continue
			}
			if i+1 >= len(lines) || strings.TrimLeft(lines[i+1], " \t") == lines[i+1] {
				t.Errorf("line after %q must be an indented event line: %q", s.header, out)
				continue
			}
			for _, f := range s.fields {
				if !strings.Contains(lines[i+1], f) {
					t.Errorf("event line %q under %q lacks %q", lines[i+1], s.header, f)
				}
			}
		}
		if strings.Contains(out, roOldBranch) {
			t.Errorf("status shows an event from before the last on: %q", out)
		}
		if !roHasLine(lines, "guard errors since last on: 2") {
			t.Errorf("no line %q in %q", "guard errors since last on: 2", out)
		}
		hi := roIndexOfPrefix(lines, "held improvement edits: ")
		if hi < 0 || lines[hi] != "held improvement edits: 1" || hi+1 >= len(lines) || strings.TrimSpace(lines[hi+1]) != fx.heldPath {
			t.Errorf("want %q followed by %q in %q", "held improvement edits: 1", fx.heldPath, out)
		}
		if !roHasLine(lines, "marked notes: 2") {
			t.Errorf("no line %q (one pull-request note per vault inside the interval) in %q", "marked notes: 2", out)
		}
		wantGH := `pull requests opened since the last on: gh pr list --state all --search "created:>=2026-11-30T10:00:00Z"`
		if len(lines) == 0 || lines[len(lines)-1] != wantGH {
			t.Errorf("last line must be %q, output %q", wantGH, out)
		}

		order := []string{"remoteonly: ", "set by: ", "since: ", "refused since last on: ", "delivered since last on: ",
			"workflows ended since last on: ", "guard errors since last on: ", "held improvement edits: ",
			"marked notes: ", "pull requests opened since the last on: "}
		prev := -1
		for _, p := range order {
			i := roIndexOfPrefix(lines, p)
			if i <= prev {
				t.Errorf("line %q at index %d is out of order (previous at %d): %q", p, i, prev, out)
			}
			prev = i
		}
		for _, l := range lines {
			if forbidden.MatchString(l) {
				t.Errorf("status prints a launch/unguarded-session line %q", l)
			}
		}
	})

	t.Run("R-13 state without toggle history", func(t *testing.T) {
		root := roMemoryFactory(t)
		asOperator(t)
		roEnter(t, root)
		roWriteState(t, root, "on\n")

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("status: err = %v, want nil", err)
		}
		lines := roLines(out)
		if got := roFirstLine(out); got != "remoteonly: on" {
			t.Errorf("first line = %q, want %q", got, "remoteonly: on")
		}
		for _, want := range []string{
			r13,
			"set by: no toggle recorded",
			"since: no on recorded",
			"marked notes: 0 (marking applies while the mode is off)",
		} {
			if !roHasLine(lines, want) {
				t.Errorf("no line %q in %q", want, out)
			}
		}
		if roHasLine(lines, r14) {
			t.Errorf("R-14 line printed without a toggle log: %q", out)
		}
		wantGH := "pull requests opened since the last on: none (no on recorded)"
		if len(lines) == 0 || lines[len(lines)-1] != wantGH {
			t.Errorf("last line must be %q, output %q", wantGH, out)
		}
	})

	t.Run("R-14 state disagrees with the last toggle", func(t *testing.T) {
		root := roMemoryFactory(t)
		asOperator(t)
		roEnter(t, root)
		t1 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
		roWriteState(t, root, "on\n")
		roWriteLines(t, roLogPath(root), roLogLine(t1, "operator", "on"), roLogLine(t1.Add(time.Hour), "operator", "off"))

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("status: err = %v, want nil", err)
		}
		lines := roLines(out)
		if !roHasLine(lines, r14) {
			t.Errorf("no line %q in %q", r14, out)
		}
		if roHasLine(lines, r13) {
			t.Errorf("R-13 line printed although the toggle log exists: %q", out)
		}
	})

	t.Run("unrecognised value", func(t *testing.T) {
		root := roMemoryFactory(t)
		asOperator(t)
		roEnter(t, root)
		roWriteState(t, root, "Yes\n")

		out, _ := roRun(t, "status")
		if !roHasLine(roLines(out), "error: unrecognised value in the mode setting; treated as off") {
			t.Errorf("no unrecognised-value error line in %q", out)
		}
	})

	t.Run("unreadable state", func(t *testing.T) {
		root := roMemoryFactory(t)
		asOperator(t)
		roEnter(t, root)
		roMkdirState(t, root)

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("status: err = %v, want nil", err)
		}
		lines := roLines(out)
		if got := roFirstLine(out); got != "remoteonly: off" {
			t.Errorf("first line = %q, want %q", got, "remoteonly: off")
		}
		i := roIndexOfPrefix(lines, "error: the mode setting cannot be read (")
		if i < 0 || !strings.HasSuffix(lines[i], "); treated as off") || !strings.Contains(lines[i], "is a directory") {
			t.Errorf("want an %q line carrying the syscall error, output %q", "error: the mode setting cannot be read (...); treated as off", out)
		} else if strings.Contains(lines[i], ".remoteonly") {
			t.Errorf("error line %q names the state file", lines[i])
		}
	})

	t.Run("no agent roster", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		t1 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
		roWriteState(t, root, "off\n")
		roWriteLines(t, roLogPath(root), roLogLine(t1, "operator", "on"), roLogLine(t1.Add(time.Hour), "operator", "off"))

		out, err := roRun(t, "status")
		if err != nil {
			t.Errorf("status without agents.json: err = %v, want nil", err)
		}
		if !roHasLine(roLines(out), "marked notes: unknown (agent roster unreadable)") {
			t.Errorf("no line %q in %q", "marked notes: unknown (agent roster unreadable)", out)
		}
	})
}

// roStatusJSON runs `af remoteonly status --json` and unsets --json again, so the next run in the
// same test takes the human path.
func roStatusJSON(t *testing.T) remoteonlyStatusDoc {
	t.Helper()
	roEnableJSON(t)
	out, err := roRun(t, "status")
	roResetFlags(t)
	if err != nil {
		t.Fatalf("status --json: err = %v, want nil", err)
	}
	roDecodeOneLineJSON(t, out)
	var doc remoteonlyStatusDoc
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("status --json output %q: %v", out, err)
	}
	return doc
}

func roEventFields(events []remoteonlyEventDoc) []string {
	joined := []string{}
	for _, ev := range events {
		joined = append(joined, strings.Join(ev.Fields, " "))
	}
	return joined
}

func roDec1(h, m int) time.Time { return time.Date(2026, 12, 1, h, m, 0, 0, time.UTC) }

func roPRListCommand(since string) string {
	return fmt.Sprintf(`gh pr list --state all --search "created:>=%s"`, since)
}

const (
	roBranchZero = "alice inst-0 af/branch-zero 0000"
	roBranchOne  = "alice inst-1 af/branch-one aaaa"
	roBranchTwo  = "alice inst-2 af/branch-two bbbb"
)

// roOnSinceTenFixture puts a delivery and a refusal before 12:00 and a delivery after it, so a
// window that restarts at a 12:00 on loses the first two.
func roOnSinceTenFixture(t *testing.T, toggles ...string) string {
	t.Helper()
	root := roFactory(t)
	roEnter(t, root)
	roWriteState(t, root, "on\n")
	roWriteLines(t, roLogPath(root), toggles...)
	roWriteLines(t, roEventsPath(root),
		roEventLine(roDec1(10, 30), "delivered "+roBranchOne),
		roEventLine(roDec1(10, 45), "refused alice pr-create"),
		roEventLine(roDec1(12, 30), "delivered "+roBranchTwo),
	)
	return root
}

// A repeated on is how an operator re-arms the guard-degraded mail; the mode never went off, so the
// window that status and off report must still open at the first on.
func TestRemoteonlyStatus_RepeatedOnCountsFromTheIntervalStart(t *testing.T) {
	arms := []struct {
		name    string
		toggles []string
	}{
		{"on twice without an off", []string{roLogLine(roDec1(10, 0), "operator", "on"), roLogLine(roDec1(12, 0), "operator", "on")}},
		{"on once", []string{roLogLine(roDec1(10, 0), "operator", "on")}},
	}
	const since = "2026-12-01T10:00:00Z"
	for _, arm := range arms {
		t.Run(arm.name, func(t *testing.T) {
			roOnSinceTenFixture(t, arm.toggles...)

			doc := roStatusJSON(t)
			if doc.Since != since {
				t.Errorf("since = %q, want %q: the mode has been on since the first on", doc.Since, since)
			}
			if got, want := roEventFields(doc.Delivered), []string{roBranchOne, roBranchTwo}; !reflect.DeepEqual(got, want) {
				t.Errorf("delivered = %q, want %q", got, want)
			}
			if got, want := roEventFields(doc.Refused), []string{"alice pr-create"}; !reflect.DeepEqual(got, want) {
				t.Errorf("refused = %q, want %q", got, want)
			}
			if doc.PRListCommand != roPRListCommand(since) {
				t.Errorf("pr_list_command = %q, want %q", doc.PRListCommand, roPRListCommand(since))
			}

			out, err := roRun(t, "status")
			if err != nil {
				t.Errorf("status: err = %v, want nil", err)
			}
			lines := roLines(out)
			for _, want := range []string{
				"since: " + since,
				"refused since last on: 1",
				"delivered since last on: 2",
				"pull requests opened since the last on: " + roPRListCommand(since),
			} {
				if !roHasLine(lines, want) {
					t.Errorf("no line %q in %q", want, out)
				}
			}
		})
	}
}

func TestRemoteonlyOff_RepeatedOnListsTheWholeStretch(t *testing.T) {
	roOnSinceTenFixture(t, roLogLine(roDec1(10, 0), "operator", "on"), roLogLine(roDec1(12, 0), "operator", "on"))
	asOperator(t)

	out, err := roRun(t, "off")
	if err != nil {
		t.Fatalf("off: err = %v, want nil", err)
	}
	lines := roLines(out)
	want := []string{"Branches delivered since the last on:", "  " + roBranchOne, "  " + roBranchTwo}
	if bi := roIndexOfPrefix(lines, want[0]); bi < 0 || !reflect.DeepEqual(lines[bi:], want) {
		t.Errorf("stdout = %q, want it to end with %q", out, want)
	}
}

func TestRemoteonlyStatus_SinceIsTheCurrentIntervalStart(t *testing.T) {
	events := []string{
		roEventLine(roDec1(9, 15), "delivered "+roBranchZero),
		roEventLine(roDec1(10, 30), "delivered "+roBranchOne),
		roEventLine(roDec1(12, 15), "delivered "+roBranchTwo),
	}
	cases := []struct {
		name          string
		state         string
		toggles       []string
		wantSince     string
		wantDelivered []string
	}{
		{
			name:  "on twice after an off",
			state: "on\n",
			toggles: []string{
				roLogLine(roDec1(10, 0), "operator", "on"), roLogLine(roDec1(11, 0), "operator", "off"),
				roLogLine(roDec1(12, 0), "operator", "on"), roLogLine(roDec1(12, 30), "operator", "on"),
			},
			wantSince:     "2026-12-01T12:00:00Z",
			wantDelivered: []string{roBranchTwo},
		},
		{
			name:  "on again after an off",
			state: "on\n",
			toggles: []string{
				roLogLine(roDec1(10, 0), "operator", "on"), roLogLine(roDec1(11, 0), "operator", "off"),
				roLogLine(roDec1(12, 0), "operator", "on"),
			},
			wantSince:     "2026-12-01T12:00:00Z",
			wantDelivered: []string{roBranchTwo},
		},
		{
			name:  "alternating, last interval closed",
			state: "off\n",
			toggles: []string{
				roLogLine(roDec1(9, 0), "operator", "on"), roLogLine(roDec1(9, 30), "operator", "off"),
				roLogLine(roDec1(10, 0), "operator", "on"), roLogLine(roDec1(13, 0), "operator", "off"),
			},
			wantSince:     "2026-12-01T10:00:00Z",
			wantDelivered: []string{roBranchOne, roBranchTwo},
		},
		{
			// With no on recorded every event counts: a delivery recorded without an on must still surface.
			name:          "no on recorded",
			state:         "off\n",
			toggles:       []string{roLogLine(roDec1(11, 0), "operator", "off")},
			wantSince:     "",
			wantDelivered: []string{roBranchZero, roBranchOne, roBranchTwo},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			root := roFactory(t)
			roEnter(t, root)
			roWriteState(t, root, c.state)
			roWriteLines(t, roLogPath(root), c.toggles...)
			roWriteLines(t, roEventsPath(root), events...)

			doc := roStatusJSON(t)
			if doc.Since != c.wantSince {
				t.Errorf("since = %q, want %q", doc.Since, c.wantSince)
			}
			wantQuery := ""
			if c.wantSince != "" {
				wantQuery = roPRListCommand(c.wantSince)
			}
			if doc.PRListCommand != wantQuery {
				t.Errorf("pr_list_command = %q, want %q", doc.PRListCommand, wantQuery)
			}
			if got := roEventFields(doc.Delivered); !reflect.DeepEqual(got, c.wantDelivered) {
				t.Errorf("delivered = %q, want %q", got, c.wantDelivered)
			}
			if doc.LogMismatch || doc.LogMissing {
				t.Errorf("control: log_mismatch %v, log_missing %v; the state matches the last toggle", doc.LogMismatch, doc.LogMissing)
			}
		})
	}
}

// A toggle log that exists but records no toggle cannot vouch for any state: only a factory with no
// state file at all has nothing to disagree with. With the state on, the last-toggle comparison
// already reports the mismatch, so on is a control here and off or an unrecognised value decide.
func TestRemoteonlyStatus_ToggleLogWithoutAToggleIsAMismatch(t *testing.T) {
	const mismatchWarning = "warning: the current state has no matching toggle record; it was changed outside af remoteonly, or an af remoteonly on/off stopped part-way"
	logs := []struct{ name, content string }{
		{"empty", ""},
		{"every line malformed", "garbage\nnot-a-time operator cli on\n2026-12-01T10:00:00Z operator cli maybe\n"},
	}
	states := []struct {
		name, content string
		wantMismatch  bool
	}{
		{"off", "off\n", true},
		{"unrecognised", "Yes\n", true},
		{"on", "on\n", true},
		{"no state file", "", false},
	}
	for _, log := range logs {
		for _, state := range states {
			t.Run(log.name+"/"+state.name, func(t *testing.T) {
				root := roFactory(t)
				roEnter(t, root)
				if state.content != "" {
					roWriteState(t, root, state.content)
				}
				writeFixtureFile(t, roLogPath(root), log.content)
				if toggles := readRemoteonlyToggles(root); len(toggles) != 0 {
					t.Fatalf("control: the log must hold no valid toggle, read %v", toggles)
				}

				doc := roStatusJSON(t)
				if doc.LogMissing {
					t.Errorf("log_missing = true, but the toggle log exists")
				}
				if doc.LogMismatch != state.wantMismatch {
					t.Errorf("log_mismatch = %v, want %v", doc.LogMismatch, state.wantMismatch)
				}

				out, err := roRun(t, "status")
				if err != nil {
					t.Errorf("status: err = %v, want nil", err)
				}
				if got := roHasLine(roLines(out), mismatchWarning); got != state.wantMismatch {
					t.Errorf("mismatch warning printed = %v, want %v:\n%s", got, state.wantMismatch, out)
				}
			})
		}
	}
}

func TestRemoteonlyText_NamesNoStateFile(t *testing.T) {
	texts := map[string]string{
		"remoteonlyCmd.Short":         remoteonlyCmd.Short,
		"remoteonlyCmd.Long":          remoteonlyCmd.Long,
		"remoteonlyToggleRefusal":     remoteonlyToggleRefusal,
		"remoteonlyNotWiredRefusal":   remoteonlyNotWiredRefusal,
		"remoteonlyRefusal":           remoteonlyRefusal,
		"remoteonlyOnText":            remoteonlyOnText,
		"remoteonlyOffText":           remoteonlyOffText,
		"improvementRemoteonlyClause": improvementRemoteonlyClause,
		"remoteonlyNoteMarker":        remoteonlyNoteMarker,
		"remoteonlyNotCheckedNote":    remoteonlyNotCheckedNote,
		"remoteonlyHeldNote":          remoteonlyHeldNote("/f/.agentfactory/remoteonly-held/x-y.formula.toml"),
		"remoteonlyNotice":            remoteonlyNotice,
		"effectRemoteonly":            effectRemoteonly,
		"remoteonlyDeliveryRejection": remoteonlyDeliveryRejection,
		"branchDeliveredWorkflowBody": branchDeliveredWorkflowBody("feature-workflow", "owner/repo#7", "soldesign-engineer", []string{"pr-review", "pr-iterate"}),
	}
	jsonErrors := map[string]string{}
	var roots []string

	asOperator(t)

	t.Run("collect", func(t *testing.T) {
		root := roFactory(t)
		roots = append(roots, root)
		roEnter(t, root)

		forceGuardWired(t, false)
		_, err := roRun(t, "on")
		if err != nil {
			texts["interlock refusal (captured)"] = err.Error()
		} else {
			texts["interlock refusal (captured)"] = ""
		}

		forceGuardWired(t, true)
		texts["on stdout"], _ = roRun(t, "on")
		texts["off stdout"], _ = roRun(t, "off")
	})

	t.Run("collect off with blocks", func(t *testing.T) {
		root := roFactory(t)
		roots = append(roots, root)
		roEnter(t, root)
		t1 := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
		roWriteState(t, root, "on\n")
		roWriteLines(t, roLogPath(root), roLogLine(t1, "operator", "on"))
		roWriteLines(t, roEventsPath(root), roEventLine(t1.Add(time.Minute), "delivered "+roDelivered))
		roWriteHeld(t, root, roHeldName)
		texts["off stdout with blocks"], _ = roRun(t, "off")
	})

	t.Run("collect status", func(t *testing.T) {
		fx := roRichFixture(t)
		roots = append(roots, fx.root)
		roEnter(t, fx.root)
		texts["status rich"], _ = roRun(t, "status")

		for name, arrange := range map[string]func(root string){
			"status R-13": func(root string) { roWriteState(t, root, "on\n") },
			"status R-14": func(root string) {
				roWriteState(t, root, "on\n")
				roWriteLines(t, roLogPath(root), roLogLine(time.Now(), "operator", "off"))
			},
			"status Yes":        func(root string) { roWriteState(t, root, "Yes\n") },
			"status unreadable": func(root string) { roMkdirState(t, root) },
		} {
			root := roMemoryFactory(t)
			roots = append(roots, root)
			roEnter(t, root)
			arrange(root)
			texts[name], _ = roRun(t, "status")
		}
	})

	t.Run("collect hook PATH", func(t *testing.T) {
		differs := roHookAfNewFx(t)
		roHookAfWrite(t, differs.home+"/go/bin/af", roHookAfStaleBytes, 0o755)
		noneFound := roHookAfNewFx(t)
		noneFound.pathList = t.TempDir()
		for _, p := range []string{differs.home, differs.self, noneFound.home, noneFound.pathList, noneFound.self} {
			if strings.Contains(p, ".remoteonly") {
				t.Fatalf("fixture path %q contains .remoteonly; the check below would blame the text", p)
			}
		}

		for name, fx := range map[string]roHookAfFx{"differs": differs, "none found": noneFound} {
			root := roFactory(t)
			roots = append(roots, root)
			roEnter(t, root)
			forceGuardWired(t, true)
			roHookAfFake(t, fx)
			if _, err := roRun(t, "on"); err != nil {
				texts["RL-17(b) "+name+" refusal (captured)"] = err.Error()
			} else {
				texts["RL-17(b) "+name+" refusal (captured)"] = ""
			}

			statusRoot := roFactory(t)
			roots = append(roots, statusRoot)
			roEnter(t, statusRoot)
			out, _ := roRun(t, "status")
			texts["status hook-af warning ("+name+")"] = strings.Join(roHookAfLines(out), "\n")
		}
	})

	t.Run("collect json errors", func(t *testing.T) {
		root := roFactory(t)
		roots = append(roots, root)
		roEnter(t, root)
		roMkdirState(t, root)
		roEnableJSON(t)
		out, _ := roRun(t, "status")
		var doc struct{ Error string }
		_ = json.Unmarshal([]byte(out), &doc)
		jsonErrors["unreadable"] = doc.Error

		roEnterNoFactory(t)
		out, _ = roRun(t, "status")
		doc.Error = ""
		_ = json.Unmarshal([]byte(out), &doc)
		jsonErrors["unresolvable"] = doc.Error
	})

	for name, text := range texts {
		if text == "" {
			t.Errorf("%s is empty; the no-state-file check on it would pass vacuously", name)
			continue
		}
		if strings.Contains(text, ".remoteonly") {
			t.Errorf("%s names the state file or a log file: %q", name, text)
		}
	}
	for name, text := range jsonErrors {
		if text == "" {
			t.Errorf("status --json error for %s is empty; the check on it would pass vacuously", name)
			continue
		}
		if strings.Contains(text, ".remoteonly") {
			t.Errorf("status --json error for %s names the state file: %q", name, text)
		}
		for _, r := range roots {
			if strings.Contains(text, r) {
				t.Errorf("status --json error for %s names the factory root %q: %q", name, r, text)
			}
		}
	}
}

func rrFactory(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	afDir := filepath.Join(root, ".agentfactory")
	if err := os.MkdirAll(afDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(afDir, "factory.json"), []byte(`{"type":"factory","version":1}`), 0o644); err != nil {
		t.Fatalf("write factory.json: %v", err)
	}
	return root
}

// rrEnterFactory makes root the invoker's factory and proves it, so a verb run by the test can
// never resolve the live factory the test binary sits inside.
func rrEnterFactory(t *testing.T, root string) {
	t.Helper()
	t.Chdir(root)
	t.Setenv("AF_ROOT", "")
	asOperator(t)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	got, err := resolveInvokerRoot(wd)
	if err != nil || got != root {
		t.Fatalf("fixture escaped the temp factory: resolveInvokerRoot(%q) = %q, %v; want %q", wd, got, err, root)
	}
}

func rrForceGuardWired(t *testing.T, v bool) {
	t.Helper()
	orig := remoteonlyGuardWired
	t.Cleanup(func() { remoteonlyGuardWired = orig })
	remoteonlyGuardWired = v
}

func rrStatePath(root string) string { return filepath.Join(root, ".agentfactory", ".remoteonly") }
func rrLogPath(root string) string   { return filepath.Join(root, ".agentfactory", ".remoteonly.log") }
func rrEventsPath(root string) string {
	return filepath.Join(root, ".agentfactory", ".remoteonly-events.log")
}
func rrMarkerPath(root string) string {
	return filepath.Join(root, ".runtime", "remoteonly_guard_degraded")
}

func rrWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func rrToggleLine(at time.Time, actor, state string) string {
	return at.UTC().Format(time.RFC3339Nano) + " " + actor + " cli " + state
}

func rrExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat %s: %v", path, err)
	}
	return false
}

func rrIntervalsString(ivs []remoteonlyInterval) string {
	parts := make([]string, len(ivs))
	for i, iv := range ivs {
		parts[i] = "{" + iv.Start.UTC().Format(time.RFC3339Nano) + " .. " + iv.End.UTC().Format(time.RFC3339Nano) + "}"
	}
	return "[" + strings.Join(parts, " ") + "]"
}

func rrAssertIntervals(t *testing.T, got []remoteonlyInterval, want []remoteonlyInterval) {
	t.Helper()
	ok := len(got) == len(want)
	for i := 0; ok && i < len(want); i++ {
		ok = got[i].Start.Equal(want[i].Start) && got[i].End.Equal(want[i].End)
	}
	if !ok {
		t.Errorf("remoteonlyOnIntervals = %s, want %s", rrIntervalsString(got), rrIntervalsString(want))
	}
}

func TestRemoteonlyOnIntervals(t *testing.T) {
	base := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	at := func(minutes int, ns int) time.Time {
		return base.Add(time.Duration(minutes)*time.Minute + time.Duration(ns))
	}
	t1, t2, t3, t4, t5 := at(1, 123456789), at(2, 987654321), at(3, 1), at(4, 500), at(5, 999999999)
	t0 := at(0, 42)
	now := at(60, 7)

	t.Run("paths are the literal files", func(t *testing.T) {
		root := rrFactory(t)
		if got := remoteonlyFile(root); got != rrStatePath(root) {
			t.Errorf("remoteonlyFile = %q, want %q", got, rrStatePath(root))
		}
		if got := remoteonlyLogFile(root); got != rrLogPath(root) {
			t.Errorf("remoteonlyLogFile = %q, want %q", got, rrLogPath(root))
		}
	})

	t.Run("1 no log", func(t *testing.T) {
		root := rrFactory(t)
		if got := remoteonlyOnIntervals(root, now); len(got) != 0 {
			t.Errorf("no log: remoteonlyOnIntervals = %s, want none", rrIntervalsString(got))
		}
		if remoteonlyLogExists(root) {
			t.Error("no log: remoteonlyLogExists = true, want false")
		}
	})

	t.Run("2 empty log", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrLogPath(root), "")
		if got := remoteonlyOnIntervals(root, now); len(got) != 0 {
			t.Errorf("empty log: remoteonlyOnIntervals = %s, want none", rrIntervalsString(got))
		}
		if !remoteonlyLogExists(root) {
			t.Error("empty log: remoteonlyLogExists = false, want true (an empty log is a log, not \"no log\")")
		}
	})

	t.Run("3 one pair, inclusive to the nanosecond", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "off\n")
		rrWrite(t, rrLogPath(root), rrToggleLine(t1, "operator", "on")+"\n"+rrToggleLine(t2, "operator", "off")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: t2}})
	})

	t.Run("4 two pairs in order", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "off\n")
		rrWrite(t, rrLogPath(root), strings.Join([]string{
			rrToggleLine(t1, "operator", "on"),
			rrToggleLine(t2, "operator", "off"),
			rrToggleLine(t3, "operator", "on"),
			rrToggleLine(t4, "operator", "off"),
		}, "\n")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: t2}, {Start: t3, End: t4}})
	})

	t.Run("5 trailing on with state on is open to now", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "on\n")
		rrWrite(t, rrLogPath(root), rrToggleLine(t1, "operator", "on")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: now}})
	})

	for _, state := range []struct {
		name    string
		content *string
	}{
		{"off", rrStrPtr("off\n")},
		{"absent", nil},
		{"Yes", rrStrPtr("Yes\n")},
	} {
		t.Run("6 trailing on with state "+state.name+" is closed at now, not dropped", func(t *testing.T) {
			root := rrFactory(t)
			if state.content != nil {
				rrWrite(t, rrStatePath(root), *state.content)
			}
			rrWrite(t, rrLogPath(root), rrToggleLine(t1, "operator", "on")+"\n")
			rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: now}})
		})
	}

	t.Run("7 consecutive ons merge from the first on", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "off\n")
		rrWrite(t, rrLogPath(root), strings.Join([]string{
			rrToggleLine(t1, "operator", "on"),
			rrToggleLine(t2, "operator", "on"),
			rrToggleLine(t3, "operator", "off"),
		}, "\n")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: t3}})
	})

	t.Run("8 an off with no open on is ignored", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "off\n")
		rrWrite(t, rrLogPath(root), strings.Join([]string{
			rrToggleLine(t0, "operator", "off"),
			rrToggleLine(t1, "operator", "on"),
			rrToggleLine(t2, "operator", "off"),
			rrToggleLine(t3, "operator", "off"),
		}, "\n")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: t2}})
	})

	t.Run("9 malformed lines are skipped and the rest still pairs", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "off\n")
		ts := func(x time.Time) string { return x.UTC().Format(time.RFC3339Nano) }
		// Each malformed line would change the answer if a lenient parser accepted it.
		rrWrite(t, rrLogPath(root), strings.Join([]string{
			rrToggleLine(t1, "operator", "on"),
			ts(t1.Add(time.Second)) + " operator off",
			"garbage",
			"",
			"notatime operator cli off",
			ts(t1.Add(2*time.Second)) + " operator cli maybe",
			rrToggleLine(t2, "operator", "off"),
			ts(t3) + " operator cli on extra",
			"   ",
			rrToggleLine(t4, "operator", "on"),
			"2026-13-45T99:99:99Z operator cli off",
			rrToggleLine(t5, "operator", "off"),
		}, "\n")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: t2}, {Start: t4, End: t5}})
	})

	t.Run("10 an agent actor is accepted", func(t *testing.T) {
		root := rrFactory(t)
		rrWrite(t, rrStatePath(root), "off\n")
		rrWrite(t, rrLogPath(root), rrToggleLine(t1, "agent:alpha", "on")+"\n"+rrToggleLine(t2, "agent:alpha", "off")+"\n")
		rrAssertIntervals(t, remoteonlyOnIntervals(root, now), []remoteonlyInterval{{Start: t1, End: t2}})
	})
}

func rrStrPtr(s string) *string { return &s }

type rrSnapshot struct {
	exists bool
	data   string
}

func rrSnap(t *testing.T, path string) rrSnapshot {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rrSnapshot{}
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return rrSnapshot{exists: true, data: string(b)}
}

func TestRemoteonlyEvents_ClosedVocabularyAndFields(t *testing.T) {
	t.Run("events file is the literal path", func(t *testing.T) {
		root := rrFactory(t)
		if got := remoteonlyEventsFile(root); got != rrEventsPath(root) {
			t.Errorf("remoteonlyEventsFile = %q, want %q", got, rrEventsPath(root))
		}
	})

	t.Run("each kind writes one timestamped line and reads back", func(t *testing.T) {
		root := rrFactory(t)
		writes := []struct {
			kind   remoteonlyEventKind
			fields []string
			tail   string
		}{
			{remoteonlyEventRefused, []string{"alpha", "pr-create"}, "refused alpha pr-create"},
			{remoteonlyEventDelivered, []string{"alpha", "inst-7", "af/feature-x", "0123abcd"}, "delivered alpha inst-7 af/feature-x 0123abcd"},
			{remoteonlyEventWorkflow, []string{"o/r#12", "bug", "implement", "review,merge"}, "workflow o/r#12 bug ended-after implement not-run review,merge"},
			{remoteonlyEventGuardError, []string{"beta_2", "E1"}, "guard-error beta_2 E1"},
		}
		before := time.Now()
		for _, w := range writes {
			if err := appendRemoteonlyEvent(root, w.kind, w.fields...); err != nil {
				t.Errorf("appendRemoteonlyEvent(%s, %q) = %v, want nil", w.kind, w.fields, err)
			}
		}
		after := time.Now()

		snap := rrSnap(t, rrEventsPath(root))
		lines := strings.Split(strings.TrimSuffix(snap.data, "\n"), "\n")
		if !snap.exists || !strings.HasSuffix(snap.data, "\n") || len(lines) != len(writes) {
			t.Fatalf("events file: want %d newline-terminated lines, got exists=%v content %q", len(writes), snap.exists, snap.data)
		}
		stamps := make([]time.Time, len(lines))
		for i, line := range lines {
			w := writes[i]
			m := regexp.MustCompile(`^(\S+) ` + regexp.QuoteMeta(string(w.kind)) + ` `).FindStringSubmatch(line)
			if m == nil {
				t.Errorf("line %d %q does not match ^\\S+ %s ", i, line, w.kind)
				continue
			}
			ts, err := time.Parse(time.RFC3339Nano, m[1])
			if err != nil {
				t.Errorf("line %d timestamp %q is not RFC3339Nano: %v", i, m[1], err)
				continue
			}
			if !strings.HasSuffix(m[1], "Z") {
				t.Errorf("line %d timestamp %q is not UTC", i, m[1])
			}
			if ts.Before(before.Add(-time.Second)) || ts.After(after.Add(time.Second)) {
				t.Errorf("line %d timestamp %s is not the time of the append (%s .. %s)", i, ts, before, after)
			}
			stamps[i] = ts
			if got := line[len(m[1])+1:]; got != w.tail {
				t.Errorf("line %d = %q after the timestamp, want %q", i, got, w.tail)
			}
		}

		got := remoteonlyEventsSince(root, time.Time{})
		if len(got) != len(writes) {
			t.Fatalf("remoteonlyEventsSince(zero) returned %d events, want %d: %+v", len(got), len(writes), got)
		}
		for i, ev := range got {
			w := writes[i]
			if ev.Kind != w.kind {
				t.Errorf("event %d Kind = %q, want %q", i, ev.Kind, w.kind)
			}
			if strings.Join(ev.Fields, "\x00") != strings.Join(w.fields, "\x00") || len(ev.Fields) != len(w.fields) {
				t.Errorf("event %d Fields = %q, want exactly what was written %q", i, ev.Fields, w.fields)
			}
			if !ev.At.Equal(stamps[i]) {
				t.Errorf("event %d At = %s, want the line's timestamp %s", i, ev.At, stamps[i])
			}
		}
	})

	t.Run("rejections leave the events file byte-unchanged", func(t *testing.T) {
		root := rrFactory(t)
		if err := appendRemoteonlyEvent(root, remoteonlyEventRefused, "alpha", "seed"); err != nil {
			t.Errorf("seed append: %v", err)
		}
		type rej struct {
			name   string
			kind   remoteonlyEventKind
			fields []string
		}
		var cases []rej
		cases = append(cases, rej{"unknown kind", remoteonlyEventKind("merged"), []string{"alpha", "x"}})
		cases = append(cases, rej{"empty kind", remoteonlyEventKind(""), []string{"alpha", "x"}})
		badAgents := []string{"", "bad name", "../x", "operator", "9lives", "alpha\n"}
		for _, a := range badAgents {
			cases = append(cases,
				rej{"refused agent " + strconv.Quote(a), remoteonlyEventRefused, []string{a, "route"}},
				rej{"delivered agent " + strconv.Quote(a), remoteonlyEventDelivered, []string{a, "i", "b", "s"}},
				rej{"guard-error agent " + strconv.Quote(a), remoteonlyEventGuardError, []string{a, "E1"}},
			)
		}
		for _, bad := range []string{" ", "\t", "\n", "\r", "a b", "a\tb", "a\nb", "a\rb", "x\n2026-11-30T10:00:00Z refused beta forged", ""} {
			q := strconv.Quote(bad)
			cases = append(cases,
				rej{"refused route " + q, remoteonlyEventRefused, []string{"alpha", bad}},
				rej{"delivered instance " + q, remoteonlyEventDelivered, []string{"alpha", bad, "b", "s"}},
				rej{"delivered branch " + q, remoteonlyEventDelivered, []string{"alpha", "i", bad, "s"}},
				rej{"delivered sha " + q, remoteonlyEventDelivered, []string{"alpha", "i", "b", bad}},
				rej{"workflow repo " + q, remoteonlyEventWorkflow, []string{bad, "l", "p", "q"}},
				rej{"workflow label " + q, remoteonlyEventWorkflow, []string{"o/r#1", bad, "p", "q"}},
				rej{"workflow phase " + q, remoteonlyEventWorkflow, []string{"o/r#1", "l", bad, "q"}},
				rej{"workflow phases " + q, remoteonlyEventWorkflow, []string{"o/r#1", "l", "p", bad}},
				rej{"guard-error code " + q, remoteonlyEventGuardError, []string{"alpha", bad}},
			)
		}
		arity := map[remoteonlyEventKind]int{
			remoteonlyEventRefused:    2,
			remoteonlyEventDelivered:  4,
			remoteonlyEventWorkflow:   4,
			remoteonlyEventGuardError: 2,
		}
		for kind, n := range arity {
			for _, m := range []int{0, n - 1, n + 1} {
				fields := []string{"alpha"}
				for len(fields) < m {
					fields = append(fields, "f"+strconv.Itoa(len(fields)))
				}
				fields = fields[:m]
				cases = append(cases, rej{fmt.Sprintf("%s with %d fields", kind, m), kind, fields})
			}
		}

		for _, c := range cases {
			before := rrSnap(t, rrEventsPath(root))
			err := appendRemoteonlyEvent(root, c.kind, c.fields...)
			if err == nil {
				t.Errorf("%s: appendRemoteonlyEvent(%q, %q) = nil, want an error", c.name, c.kind, c.fields)
			}
			if after := rrSnap(t, rrEventsPath(root)); after != before {
				t.Errorf("%s: events file changed by a rejected append: %q -> %q", c.name, before.data, after.data)
			}
		}

		fresh := rrFactory(t)
		if err := appendRemoteonlyEvent(fresh, remoteonlyEventRefused, "bad name", "x"); err == nil {
			t.Error("fresh factory: invalid agent accepted")
		}
		if rrExists(t, rrEventsPath(fresh)) {
			t.Error("fresh factory: a rejected append created the events file")
		}
	})

	t.Run("reader cut is inclusive and skips malformed and unknown lines", func(t *testing.T) {
		root := rrFactory(t)
		base := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
		t1 := base.Add(1*time.Minute + 111)
		t2 := base.Add(2*time.Minute + 222222222)
		t3 := base.Add(3*time.Minute + 333)
		t4 := base.Add(4 * time.Minute)
		ts := func(x time.Time) string { return x.Format(time.RFC3339Nano) }
		rrWrite(t, rrEventsPath(root), strings.Join([]string{
			ts(t1) + " refused alpha r1",
			"garbage",
			"",
			ts(t2) + " delivered alpha i1 b1 s1",
			ts(t2.Add(time.Second)) + " merged alpha x",
			"notatime refused alpha r2",
			ts(t2.Add(2*time.Second)) + " refused alpha",
			ts(t2.Add(3*time.Second)) + " delivered alpha i b s extra",
			ts(t2.Add(4*time.Second)) + " workflow o/r#1 lbl ENDED p not-run q",
			ts(t2.Add(5*time.Second)) + " workflow o/r#1 lbl ended-after p skipped q",
			ts(t3) + " guard-error alpha E1",
			ts(t4) + " workflow o/r#9 lbl ended-after build not-run test,ship",
		}, "\n")+"\n")

		type want struct {
			at     time.Time
			kind   remoteonlyEventKind
			fields []string
		}
		check := func(since time.Time, wants []want) {
			t.Helper()
			got := remoteonlyEventsSince(root, since)
			ok := len(got) == len(wants)
			for i := 0; ok && i < len(wants); i++ {
				ok = got[i].At.Equal(wants[i].at) && got[i].Kind == wants[i].kind &&
					strings.Join(got[i].Fields, "\x00") == strings.Join(wants[i].fields, "\x00")
			}
			if !ok {
				t.Errorf("remoteonlyEventsSince(%s) = %+v, want %+v", ts(since), got, wants)
			}
		}
		delivered := want{t2, remoteonlyEventDelivered, []string{"alpha", "i1", "b1", "s1"}}
		guard := want{t3, remoteonlyEventGuardError, []string{"alpha", "E1"}}
		workflow := want{t4, remoteonlyEventWorkflow, []string{"o/r#9", "lbl", "build", "test,ship"}}

		check(t2, []want{delivered, guard, workflow})
		check(t1, []want{{t1, remoteonlyEventRefused, []string{"alpha", "r1"}}, delivered, guard, workflow})
		check(t2.Add(1), []want{guard, workflow})
		check(t4.Add(1), nil)
	})
}

type rrMail struct{ root, to, subject, body string }

func rrCaptureDegradedMail(t *testing.T, fail error) *[]rrMail {
	t.Helper()
	var sent []rrMail
	orig := sendRemoteonlyDegradedMail
	sendRemoteonlyDegradedMail = func(root, to, subject, body string) error {
		sent = append(sent, rrMail{root, to, subject, body})
		return fail
	}
	t.Cleanup(func() { sendRemoteonlyDegradedMail = orig })
	return &sent
}

func TestRemoteonlyEvents_GuardDegradedMailOncePerOn(t *testing.T) {
	if err := sendRemoteonlyDegradedMail("/nonexistent", remoteonlyDegradedRecipient, remoteonlyDegradedSubject, "body"); err != nil {
		t.Fatalf("the production seam must be a no-op under the test binary, got %v", err)
	}

	t.Run("once per on", func(t *testing.T) {
		root := rrFactory(t)
		rrEnterFactory(t, root)
		rrForceGuardWired(t, true)
		mails := rrCaptureDegradedMail(t, nil)

		if err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "bad name", "E0"); err == nil {
			t.Error("guard-error with an invalid agent was accepted")
		}
		if len(*mails) != 0 || rrExists(t, rrMarkerPath(root)) {
			t.Errorf("a rejected guard-error mailed (%d) or created the marker (%v); only a successful append may",
				len(*mails), rrExists(t, rrMarkerPath(root)))
		}

		err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "alpha", "E1")
		if len(*mails) != 1 {
			t.Fatalf("first guard-error: %d degraded mails sent, want 1 (append err: %v)", len(*mails), err)
		}
		if err != nil {
			t.Errorf("first guard-error append = %v, want nil", err)
		}
		m := (*mails)[0]
		if m.to != "manager" {
			t.Errorf("degraded mail recipient = %q, want %q", m.to, "manager")
		}
		if m.subject != "REMOTEONLY_GUARD_DEGRADED" {
			t.Errorf("degraded mail subject = %q, want %q", m.subject, "REMOTEONLY_GUARD_DEGRADED")
		}
		if m.root != root {
			t.Errorf("degraded mail root = %q, want %q", m.root, root)
		}
		if strings.TrimSpace(m.body) == "" {
			t.Error("degraded mail body is empty")
		}
		if strings.Contains(m.body, ".remoteonly") {
			t.Errorf("degraded mail body names the state file: %q", m.body)
		}
		if !rrExists(t, rrMarkerPath(root)) {
			t.Errorf("marker %s not created by the first guard-error", rrMarkerPath(root))
		}

		if err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "alpha", "E2"); err != nil {
			t.Errorf("second guard-error append = %v", err)
		}
		if err := appendRemoteonlyEvent(root, remoteonlyEventRefused, "alpha", "pr-create"); err != nil {
			t.Errorf("refused append = %v", err)
		}
		if err := appendRemoteonlyEvent(root, remoteonlyEventDelivered, "alpha", "i1", "b1", "s1"); err != nil {
			t.Errorf("delivered append = %v", err)
		}
		if len(*mails) != 1 {
			t.Errorf("after a second guard-error, a refused and a delivered: %d mails, want still 1", len(*mails))
		}

		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
		var onErr error
		captureStdout(t, func() { onErr = runRemoteonly(remoteonlyCmd, []string{"on"}) })
		if onErr != nil {
			t.Fatalf("af remoteonly on (operator, guard wired) = %v, want nil", onErr)
		}
		if rrExists(t, rrMarkerPath(root)) {
			t.Error("on did not remove the degraded marker")
		}

		if err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "alpha", "E3"); err != nil {
			t.Errorf("guard-error after on: %v", err)
		}
		if len(*mails) != 2 {
			t.Errorf("first guard-error after on: %d mails total, want 2 (on re-arms the mail)", len(*mails))
		}
		if err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "alpha", "E4"); err != nil {
			t.Errorf("second guard-error after on: %v", err)
		}
		if len(*mails) != 2 {
			t.Errorf("second guard-error after on: %d mails total, want still 2", len(*mails))
		}
	})

	t.Run("refused and delivered never mail", func(t *testing.T) {
		root := rrFactory(t)
		mails := rrCaptureDegradedMail(t, nil)
		if err := appendRemoteonlyEvent(root, remoteonlyEventRefused, "alpha", "pr-create"); err != nil {
			t.Errorf("refused append = %v", err)
		}
		if err := appendRemoteonlyEvent(root, remoteonlyEventDelivered, "alpha", "i1", "b1", "s1"); err != nil {
			t.Errorf("delivered append = %v", err)
		}
		if err := appendRemoteonlyEvent(root, remoteonlyEventWorkflow, "o/r#1", "l", "p", "q"); err != nil {
			t.Errorf("workflow append = %v", err)
		}
		if len(*mails) != 0 || rrExists(t, rrMarkerPath(root)) {
			t.Errorf("non-guard-error events mailed %d times / created the marker", len(*mails))
		}
		if got := len(remoteonlyEventsSince(root, time.Time{})); got != 3 {
			t.Errorf("events appended = %d, want 3", got)
		}
	})

	t.Run("a failed send leaves no marker so the next guard-error retries", func(t *testing.T) {
		root := rrFactory(t)
		failing := rrCaptureDegradedMail(t, errors.New("mail store down"))
		if err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "alpha", "E1"); err != nil {
			t.Errorf("guard-error append with a failing mail seam = %v, want nil (the append error is the only return)", err)
		}
		if len(*failing) != 1 {
			t.Errorf("failing seam called %d times, want 1", len(*failing))
		}
		if rrExists(t, rrMarkerPath(root)) {
			t.Error("marker remains after a failed send; the degraded alarm would stay silent until the next on")
		}

		mails := rrCaptureDegradedMail(t, nil)
		if err := appendRemoteonlyEvent(root, remoteonlyEventGuardError, "alpha", "E2"); err != nil {
			t.Errorf("retry guard-error append = %v", err)
		}
		if len(*mails) != 1 {
			t.Errorf("guard-error after a failed send: %d mails, want 1 (retry)", len(*mails))
		}
		if !rrExists(t, rrMarkerPath(root)) {
			t.Error("marker not created after the successful retry send")
		}
	})
}

type rrWriteSite struct {
	owner string
	pos   token.Position
	call  string
}

// rrWriteArgs names, per write primitive, which argument positions change the file at that path.
var rrWriteArgs = map[string][]int{
	"os.WriteFile":           {0},
	"os.Create":              {0},
	"os.OpenFile":            {0},
	"os.Truncate":            {0},
	"os.Remove":              {0},
	"os.RemoveAll":           {0},
	"os.Rename":              {0, 1},
	"os.Link":                {1},
	"os.Symlink":             {1},
	"fsutil.WriteFileAtomic": {0},
	"ioutil.WriteFile":       {0},
}

func rrIsStateLiteral(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return false
	}
	s, err := strconv.Unquote(lit.Value)
	if err != nil {
		return false
	}
	return s == ".remoteonly" || strings.HasSuffix(s, "/.remoteonly")
}

func rrCallName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		if x, ok := f.X.(*ast.Ident); ok {
			return x.Name + "." + f.Sel.Name
		}
		return f.Sel.Name
	}
	return ""
}

func rrIsStatePath(e ast.Expr, tainted map[string]bool) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return rrIsStatePath(x.X, tainted)
	case *ast.Ident:
		return tainted[x.Name]
	case *ast.BasicLit:
		return rrIsStateLiteral(x)
	case *ast.BinaryExpr:
		return x.Op == token.ADD && rrIsStateLiteral(x.Y)
	case *ast.CallExpr:
		switch rrCallName(x) {
		case "remoteonlyFile", "cmd.remoteonlyFile":
			return true
		case "filepath.Join", "path.Join":
			return len(x.Args) > 0 && rrIsStateLiteral(x.Args[len(x.Args)-1])
		}
	}
	return false
}

func rrTaintedIdents(decl ast.Decl) map[string]bool {
	tainted := map[string]bool{}
	for changed := true; changed; {
		changed = false
		mark := func(lhs []*ast.Ident, rhs []ast.Expr) {
			if len(lhs) != len(rhs) {
				return
			}
			for i, id := range lhs {
				if id != nil && !tainted[id.Name] && rrIsStatePath(rhs[i], tainted) {
					tainted[id.Name] = true
					changed = true
				}
			}
		}
		ast.Inspect(decl, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.AssignStmt:
				ids := make([]*ast.Ident, len(s.Lhs))
				for i, l := range s.Lhs {
					ids[i], _ = l.(*ast.Ident)
				}
				mark(ids, s.Rhs)
			case *ast.ValueSpec:
				mark(s.Names, s.Values)
			}
			return true
		})
	}
	return tainted
}

func rrStateWriteSites(fset *token.FileSet, file *ast.File) []rrWriteSite {
	var sites []rrWriteSite
	for _, decl := range file.Decls {
		tainted := rrTaintedIdents(decl)
		owner := declOwnerName(decl)
		ast.Inspect(decl, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := rrCallName(call)
			for _, i := range rrWriteArgs[name] {
				if i < len(call.Args) && rrIsStatePath(call.Args[i], tainted) {
					sites = append(sites, rrWriteSite{owner: owner, pos: fset.Position(call.Pos()), call: name})
					break
				}
			}
			return true
		})
	}
	return sites
}

func TestRemoteonlyStateFileHasOneWriter(t *testing.T) {
	t.Run("classifier self-test", func(t *testing.T) {
		const src = `package p

func w1(r string) { os.WriteFile(remoteonlyFile(r), nil, 0o644) }
func w2(r string) error { return fsutil.WriteFileAtomic(remoteonlyFile(r), nil, 0o644) }
func w3(r string) { p := remoteonlyFile(r); os.Remove(p) }
func w4(r string) { os.Rename("tmp", filepath.Join(r, ".agentfactory", ".remoteonly")) }
func w5(r string) { os.Create(r + "/.agentfactory/.remoteonly") }
func w6(r string) { os.RemoveAll(remoteonlyFile(r)) }
func w7(r string) { f, _ := os.OpenFile((remoteonlyFile(r)), os.O_WRONLY, 0); _ = f }
func w8(r string) { os.Truncate(".remoteonly", 0) }
func w9(r string) { ioutil.WriteFile(remoteonlyFile(r), nil, 0) }
func w10(r string) { var p = remoteonlyFile(r); q := p; os.Symlink("x", q) }
var w11 = func(r string) { os.WriteFile(remoteonlyFile(r), nil, 0) }
func w12(r string) { os.Rename(remoteonlyFile(r), "elsewhere") }

func n1(r string) { os.WriteFile(remoteonlyFile(r)+".log", nil, 0o644) }
func n2(r string) { os.WriteFile(remoteonlyLogFile(r), nil, 0o644) }
func n3(r string) { os.ReadFile(remoteonlyFile(r)) }
func n4(r string) { os.WriteFile(remoteonlyEventsFile(r), nil, 0) }
func n5(r string) { os.WriteFile(filepath.Join(r, ".remoteonly-events.log"), nil, 0) }
func n6(r string) { os.Stat(remoteonlyFile(r)) }
func n7(r string) { os.WriteFile(filepath.Join(r, ".remoteonly", "x"), nil, 0) }
func n8(r string) { p := remoteonlyLogFile(r); os.WriteFile(p, nil, 0) }
func n9(r string) string { return filepath.Join(r, ".remoteonly") }
func n10(r string) { os.Symlink(remoteonlyFile(r), "link") }
`
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "synthetic.go", src, 0)
		if err != nil {
			t.Fatalf("parse synthetic source: %v", err)
		}
		got := map[string]int{}
		for _, s := range rrStateWriteSites(fset, f) {
			got[s.owner]++
		}
		for i := 1; i <= 12; i++ {
			name := "w" + strconv.Itoa(i)
			if got[name] != 1 {
				t.Errorf("classifier: %s has %d state writes, want 1", name, got[name])
			}
		}
		for name, n := range got {
			if strings.HasPrefix(name, "n") {
				t.Errorf("classifier: %s counted as %d state write(s); it is not a write of the state path", name, n)
			}
		}
	})

	t.Run("the tree", func(t *testing.T) {
		mod := findModuleRoot(t)
		fset := token.NewFileSet()
		scanned := 0
		var sites []rrWriteSite
		for _, top := range []string{"cmd", "internal"} {
			start := filepath.Join(mod, top)
			err := filepath.WalkDir(start, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				if d.IsDir() {
					name := d.Name()
					if p != start {
						if strings.HasPrefix(name, ".") || name == "testdata" || name == "vendor" || name == "todos" {
							return filepath.SkipDir
						}
						if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
							return filepath.SkipDir
						}
					}
					return nil
				}
				if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
					return nil
				}
				f, err := parser.ParseFile(fset, p, nil, 0)
				if err != nil {
					return fmt.Errorf("parse %s: %w", p, err)
				}
				scanned++
				sites = append(sites, rrStateWriteSites(fset, f)...)
				return nil
			})
			if err != nil {
				t.Fatalf("walk %s: %v", start, err)
			}
		}

		if scanned == 0 {
			t.Fatal("scanned 0 Go files under cmd/ and internal/; the scan is broken")
		}
		describe := func() string {
			var out []string
			for _, s := range sites {
				rel, _ := filepath.Rel(mod, s.pos.Filename)
				out = append(out, fmt.Sprintf("%s:%d %s in %s", rel, s.pos.Line, s.call, s.owner))
			}
			sort.Strings(out)
			return strings.Join(out, "\n  ")
		}
		if len(sites) == 0 {
			t.Fatalf("scanned %d files and found 0 writers of the remote-only state path; either "+
				"writeRemoteonlyState was renamed or this scan is broken", scanned)
		}
		if len(sites) != 1 || sites[0].owner != "writeRemoteonlyState" {
			t.Errorf("want exactly one write of the remote-only state path, in writeRemoteonlyState; found %d:\n  %s",
				len(sites), describe())
		}
	})
}

const (
	roHookAfSelfBytes  = "this build"
	roHookAfStaleBytes = "an older build"
)

var roHookAfForbidden = regexp.MustCompile(`(?i)unguarded|without the guard|launch`)

// roHookAfFx holds the inputs the pure resolver is called with; every file in it is test-written,
// so no test reads a real binary.
type roHookAfFx struct {
	home     string
	pathList string
	self     string
}

func roHookAfWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func roHookAfNewFx(t *testing.T) roHookAfFx {
	t.Helper()
	self := filepath.Join(t.TempDir(), "self-af")
	roHookAfWrite(t, self, roHookAfSelfBytes, 0o755)
	return roHookAfFx{home: t.TempDir(), self: self}
}

// roHookAfSetSeam replaces the RL-17(b) seam for one test and counts its calls, so a test can tell
// a check that ran and passed from a check that never ran.
func roHookAfSetSeam(t *testing.T, fn func() (remoteonlyHookAf, error)) *int {
	t.Helper()
	calls := new(int)
	orig := remoteonlyHookAfCheck
	t.Cleanup(func() { remoteonlyHookAfCheck = orig })
	remoteonlyHookAfCheck = func() (remoteonlyHookAf, error) {
		*calls++
		return fn()
	}
	return calls
}

func roHookAfFake(t *testing.T, fx roHookAfFx) *int {
	t.Helper()
	return roHookAfSetSeam(t, func() (remoteonlyHookAf, error) {
		return remoteonlyResolveHookAf(fx.home, fx.pathList, fx.self)
	})
}

func roHookAfSame(t *testing.T) *int {
	t.Helper()
	return roHookAfSetSeam(t, func() (remoteonlyHookAf, error) {
		return remoteonlyHookAf{path: "/hook/go/bin/af", found: true, same: true}, nil
	})
}

func roHookAfResolve(t *testing.T, fx roHookAfFx, want remoteonlyHookAf) {
	t.Helper()
	got, err := remoteonlyResolveHookAf(fx.home, fx.pathList, fx.self)
	if err != nil {
		t.Errorf("remoteonlyResolveHookAf: err = %v, want nil", err)
	}
	if got != want {
		t.Errorf("remoteonlyResolveHookAf = %+v, want %+v", got, want)
	}
}

// roHookAfArm is an operator in a temp factory with the interlock open and the degraded marker
// present, so a refused on can be told apart from one that wrote and re-armed.
func roHookAfArm(t *testing.T) string {
	t.Helper()
	root := roFactory(t)
	asOperator(t)
	roEnter(t, root)
	forceGuardWired(t, true)
	roWriteMarker(t, root)
	return root
}

func roHookAfAssertRefused(t *testing.T, root, out string, err error, want string) {
	t.Helper()
	if err == nil {
		t.Errorf("on: err = nil, want the refusal %q", want)
	} else {
		if err.Error() != want {
			t.Errorf("on: err = %q, want %q", err.Error(), want)
		}
		if strings.Contains(err.Error(), ".remoteonly") {
			t.Errorf("refusal %q names the state file", err.Error())
		}
	}
	if roExists(roStatePath(root)) {
		t.Error("a refused on wrote the state file")
	}
	if roExists(roLogPath(root)) {
		t.Error("a refused on wrote the toggle log")
	}
	if !roExists(roMarkerPath(root)) {
		t.Error("a refused on removed the degraded marker")
	}
	if strings.Contains(out, "remoteonly: on") {
		t.Errorf("stdout claims the mode is on: %q", out)
	}
}

func roHookAfAssertOn(t *testing.T, root, out string, err error) {
	t.Helper()
	if err != nil {
		t.Errorf("on: err = %v, want nil", err)
	}
	if got, _ := roReadOrAbsent(t, roStatePath(root)); got != "on\n" {
		t.Errorf("state = %q, want %q", got, "on\n")
	}
	logText, _ := roReadOrAbsent(t, roLogPath(root))
	lines := roLines(logText)
	if len(lines) != 1 {
		t.Errorf("toggle log = %q, want exactly one line", logText)
	} else if f := strings.Fields(lines[0]); len(f) != 4 || f[1] != "operator" || f[2] != "cli" || f[3] != "on" {
		t.Errorf("toggle log line %q, want <ts> operator cli on", lines[0])
	}
	if roExists(roMarkerPath(root)) {
		t.Error("on left the degraded marker in place")
	}
	if out != remoteonlyOnText {
		t.Errorf("stdout = %q, want remoteonlyOnText %q", out, remoteonlyOnText)
	}
}

func roHookAfStatus(t *testing.T) string {
	t.Helper()
	root := roFactory(t)
	asOperator(t)
	roEnter(t, root)
	out, err := roRun(t, "status")
	if err != nil {
		t.Errorf("status: err = %v, want nil", err)
	}
	if got := roFirstLine(out); got != "remoteonly: off" {
		t.Errorf("first status line = %q, want %q (output %q)", got, "remoteonly: off", out)
	}
	return out
}

func roHookAfLines(out string) []string {
	var hook []string
	for _, l := range roLines(out) {
		if strings.Contains(l, "refuses until the hook's af is this build") {
			hook = append(hook, l)
		}
	}
	return hook
}

func roHookAfAssertWarning(t *testing.T, out, want string) {
	t.Helper()
	want = strings.TrimSuffix(want, "\n")
	hook := roHookAfLines(out)
	if len(hook) != 1 || hook[0] != want {
		t.Errorf("status hook-af lines = %q, want exactly [%q]; output %q", hook, want, out)
	}
	for _, l := range hook {
		if roHookAfForbidden.MatchString(l) {
			t.Errorf("hook-af warning %q matches %s", l, roHookAfForbidden)
		}
		if !strings.HasPrefix(l, "warning: ") {
			t.Errorf("hook-af line %q does not begin %q", l, "warning: ")
		}
	}
	lines := roLines(out)
	if len(lines) == 0 || !strings.HasPrefix(lines[len(lines)-1], "pull requests opened since the last on: ") {
		t.Errorf("the pull-request list line must stay last: %q", out)
	}
}

func TestRemoteonlyOn_SucceedsWithTheShippedInterlock(t *testing.T) {
	t.Run("a interlock shipped open", func(t *testing.T) {
		if !remoteonlyGuardWired {
			t.Error("remoteonlyGuardWired = false; the guard ships in this build, so the interlock must be open")
		}
	})

	t.Run("b on with the hook's af the same", func(t *testing.T) {
		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		roWriteMarker(t, root)
		calls := roHookAfSame(t)

		out, err := roRun(t, "on")
		roHookAfAssertOn(t, root, out, err)
		if *calls == 0 {
			t.Error("on never consulted the hook-af check")
		}
	})

	t.Run("c real resolver on a matching go-bin af", func(t *testing.T) {
		fx := roHookAfNewFx(t)
		goBin := fx.home + "/go/bin/af"
		roHookAfWrite(t, goBin, roHookAfSelfBytes, 0o755)
		roHookAfResolve(t, fx, remoteonlyHookAf{path: goBin, found: true, same: true})

		root := roFactory(t)
		asOperator(t)
		roEnter(t, root)
		roWriteMarker(t, root)
		calls := roHookAfFake(t, fx)

		out, err := roRun(t, "on")
		roHookAfAssertOn(t, root, out, err)
		if *calls == 0 {
			t.Error("on never consulted the hook-af check")
		}
	})
}

func TestRemoteonlyOn_RefusesWhenHookPathResolvesAnotherAf(t *testing.T) {
	t.Run("a differs", func(t *testing.T) {
		fx := roHookAfNewFx(t)
		goBin := fx.home + "/go/bin/af"
		roHookAfWrite(t, goBin, roHookAfStaleBytes, 0o755)
		roHookAfResolve(t, fx, remoteonlyHookAf{path: goBin, found: true, same: false})

		root := roHookAfArm(t)
		calls := roHookAfFake(t, fx)
		out, err := roRun(t, "on")
		roHookAfAssertRefused(t, root, out, err, fmt.Sprintf(remoteonlyHookAfDiffersRefusal, goBin))
		if err != nil {
			for _, want := range []string{goBin, "this build", "remove the stale earlier af"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q lacks %q", err.Error(), want)
				}
			}
		}
		if *calls == 0 {
			t.Error("on never consulted the hook-af check")
		}
	})

	t.Run("b order", func(t *testing.T) {
		t.Run("first match wins", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			goBin := fx.home + "/go/bin/af"
			roHookAfWrite(t, goBin, roHookAfStaleBytes, 0o755)
			roHookAfWrite(t, fx.home+"/.local/bin/af", roHookAfSelfBytes, 0o755)
			roHookAfResolve(t, fx, remoteonlyHookAf{path: goBin, found: true, same: false})

			root := roHookAfArm(t)
			roHookAfFake(t, fx)
			out, err := roRun(t, "on")
			roHookAfAssertRefused(t, root, out, err, fmt.Sprintf(remoteonlyHookAfDiffersRefusal, goBin))
		})

		t.Run("home bin third", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			homeBin := fx.home + "/bin/af"
			roHookAfWrite(t, homeBin, roHookAfStaleBytes, 0o755)
			tail := t.TempDir()
			roHookAfWrite(t, tail+"/af", roHookAfSelfBytes, 0o755)
			fx.pathList = tail
			roHookAfResolve(t, fx, remoteonlyHookAf{path: homeBin, found: true, same: false})

			root := roHookAfArm(t)
			roHookAfFake(t, fx)
			out, err := roRun(t, "on")
			roHookAfAssertRefused(t, root, out, err, fmt.Sprintf(remoteonlyHookAfDiffersRefusal, homeBin))
		})

		skips := map[string]func(t *testing.T, goBin string){
			"non-executable go-bin af": func(t *testing.T, goBin string) {
				roHookAfWrite(t, goBin, roHookAfStaleBytes, 0o644)
			},
			"directory go-bin af": func(t *testing.T, goBin string) {
				if err := os.MkdirAll(goBin, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			"dangling link go-bin af": func(t *testing.T, goBin string) {
				if err := os.MkdirAll(filepath.Dir(goBin), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), goBin); err != nil {
					t.Fatal(err)
				}
			},
		}
		for name, arrange := range skips {
			t.Run(name+" is skipped", func(t *testing.T) {
				fx := roHookAfNewFx(t)
				arrange(t, fx.home+"/go/bin/af")
				localBin := fx.home + "/.local/bin/af"
				roHookAfWrite(t, localBin, roHookAfSelfBytes, 0o755)
				roHookAfResolve(t, fx, remoteonlyHookAf{path: localBin, found: true, same: true})

				root := roHookAfArm(t)
				calls := roHookAfFake(t, fx)
				out, err := roRun(t, "on")
				roHookAfAssertOn(t, root, out, err)
				if *calls == 0 {
					t.Error("on never consulted the hook-af check")
				}
			})
		}
	})

	t.Run("c PATH tail", func(t *testing.T) {
		fx := roHookAfNewFx(t)
		empty, tail := t.TempDir(), t.TempDir()
		roHookAfWrite(t, tail+"/af", roHookAfStaleBytes, 0o755)
		fx.pathList = empty + string(os.PathListSeparator) + tail
		roHookAfResolve(t, fx, remoteonlyHookAf{path: tail + "/af", found: true, same: false})

		root := roHookAfArm(t)
		roHookAfFake(t, fx)
		out, err := roRun(t, "on")
		roHookAfAssertRefused(t, root, out, err, fmt.Sprintf(remoteonlyHookAfDiffersRefusal, tail+"/af"))
	})

	t.Run("d none found", func(t *testing.T) {
		fx := roHookAfNewFx(t)
		fx.pathList = t.TempDir()
		got, rerr := remoteonlyResolveHookAf(fx.home, fx.pathList, fx.self)
		if rerr != nil || got.found {
			t.Errorf("remoteonlyResolveHookAf = %+v, %v; want found=false and no error", got, rerr)
		}

		root := roHookAfArm(t)
		roHookAfFake(t, fx)
		out, err := roRun(t, "on")
		roHookAfAssertRefused(t, root, out, err, remoteonlyHookAfMissingRefusal)
		if err != nil && !strings.Contains(err.Error(), "no af was found on the hook's PATH") {
			t.Errorf("refusal %q does not say no af was found on the hook's PATH", err.Error())
		}
	})

	t.Run("e ordering", func(t *testing.T) {
		t.Run("agent context before the hook-af check", func(t *testing.T) {
			root := roHookAfArm(t)
			asTmuxSession(t, "af-manager")
			calls := roHookAfSetSeam(t, func() (remoteonlyHookAf, error) {
				return remoteonlyHookAf{path: "/hook/go/bin/af", found: true, same: false}, nil
			})
			out, err := roRun(t, "on")
			roHookAfAssertRefused(t, root, out, err, remoteonlyToggleRefusal)
			if *calls != 0 {
				t.Errorf("the hook-af check ran %d times for an agent; authority comes first", *calls)
			}
		})

		t.Run("interlock before the hook-af check", func(t *testing.T) {
			root := roHookAfArm(t)
			forceGuardWired(t, false)
			calls := roHookAfSetSeam(t, func() (remoteonlyHookAf, error) {
				return remoteonlyHookAf{path: "/hook/go/bin/af", found: true, same: false}, nil
			})
			out, err := roRun(t, "on")
			roHookAfAssertRefused(t, root, out, err, remoteonlyNotWiredRefusal)
			if *calls != 0 {
				t.Errorf("the hook-af check ran %d times with the interlock closed; the interlock comes first", *calls)
			}
		})
	})

	t.Run("f status", func(t *testing.T) {
		t.Run("differs", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			goBin := fx.home + "/go/bin/af"
			roHookAfWrite(t, goBin, roHookAfStaleBytes, 0o755)
			roHookAfFake(t, fx)
			out := roHookAfStatus(t)
			roHookAfAssertWarning(t, out, fmt.Sprintf(remoteonlyHookAfDiffersWarning, goBin))
			if hook := roHookAfLines(out); len(hook) == 1 && !strings.Contains(hook[0], goBin) {
				t.Errorf("warning %q does not name %s", hook[0], goBin)
			}
		})

		t.Run("none found", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			fx.pathList = t.TempDir()
			roHookAfFake(t, fx)
			out := roHookAfStatus(t)
			roHookAfAssertWarning(t, out, remoteonlyHookAfMissingWarning)
			if hook := roHookAfLines(out); len(hook) == 1 && !strings.Contains(hook[0], "no af was found") {
				t.Errorf("warning %q does not say no af was found", hook[0])
			}
		})

		t.Run("same", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			roHookAfWrite(t, fx.home+"/go/bin/af", roHookAfSelfBytes, 0o755)
			calls := roHookAfFake(t, fx)
			out := roHookAfStatus(t)
			if hook := roHookAfLines(out); len(hook) != 0 {
				t.Errorf("status prints hook-af lines %q although the hook's af is this build", hook)
			}
			if *calls == 0 {
				t.Error("human status never consulted the hook-af check")
			}
		})

		t.Run("json unchanged under differs", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			roHookAfWrite(t, fx.home+"/go/bin/af", roHookAfStaleBytes, 0o755)
			calls := roHookAfFake(t, fx)
			root := roFactory(t)
			asOperator(t)
			roEnter(t, root)
			roEnableJSON(t)
			out, _ := roRun(t, "status")
			doc := roDecodeOneLineJSON(t, out)
			if got := roKeys(doc); !reflect.DeepEqual(got, roSchemaKeys) {
				t.Errorf("status --json keys = %v, want %v", got, roSchemaKeys)
			}
			if *calls != 0 {
				t.Errorf("status --json ran the hook-af check %d times; it is human-only", *calls)
			}
		})
	})

	t.Run("g check error", func(t *testing.T) {
		const hookPath = "/hook/go/bin/af"
		checkErr := errors.New("forced read failure")
		failing := func() (remoteonlyHookAf, error) {
			return remoteonlyHookAf{path: hookPath, found: true}, checkErr
		}

		t.Run("on refuses", func(t *testing.T) {
			root := roHookAfArm(t)
			roHookAfSetSeam(t, failing)
			out, err := roRun(t, "on")
			roHookAfAssertRefused(t, root, out, err, fmt.Sprintf(remoteonlyHookAfUnknownRefusal, hookPath, checkErr))
		})

		t.Run("status warns", func(t *testing.T) {
			roHookAfSetSeam(t, failing)
			out := roHookAfStatus(t)
			roHookAfAssertWarning(t, out, fmt.Sprintf(remoteonlyHookAfUnknownWarning, hookPath, checkErr))
		})

		t.Run("resolver read failure is an error", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			roHookAfWrite(t, fx.home+"/go/bin/af", roHookAfSelfBytes, 0o755)
			fx.self = filepath.Join(t.TempDir(), "missing-self")
			if got, err := remoteonlyResolveHookAf(fx.home, fx.pathList, fx.self); err == nil {
				t.Errorf("remoteonlyResolveHookAf with an unreadable self = %+v, nil; want an error", got)
			}
		})
	})

	t.Run("resolver PATH and HOME edges", func(t *testing.T) {
		// cwd holds a stale af at every place a relative lookup could reach, so any entry resolved
		// against the process cwd shows up as a wrong path.
		plantCwd := func(t *testing.T) string {
			t.Helper()
			cwd := t.TempDir()
			for _, rel := range []string{"af", "rel/af", "go/bin/af", ".local/bin/af", "bin/af"} {
				roHookAfWrite(t, filepath.Join(cwd, rel), roHookAfStaleBytes, 0o755)
			}
			t.Chdir(cwd)
			return cwd
		}
		sep := string(os.PathListSeparator)

		t.Run("empty and relative PATH entries skipped", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			plantCwd(t)
			tail := t.TempDir()
			roHookAfWrite(t, tail+"/af", roHookAfSelfBytes, 0o755)
			fx.pathList = sep + "rel" + sep + sep + tail + sep
			roHookAfResolve(t, fx, remoteonlyHookAf{path: tail + "/af", found: true, same: true})
		})

		// An empty HOME yields /go/bin, /.local/bin and /bin, which are real host directories. Only
		// the hermetic half is always asserted: nothing resolves against the cwd. The full result is
		// asserted only when the host has no af in any of those three.
		t.Run("empty HOME is never cwd-relative", func(t *testing.T) {
			fx := roHookAfNewFx(t)
			fx.home = ""
			cwd := plantCwd(t)
			tail := t.TempDir()
			roHookAfWrite(t, tail+"/af", roHookAfSelfBytes, 0o755)
			fx.pathList = "rel" + sep + tail

			got, err := remoteonlyResolveHookAf(fx.home, fx.pathList, fx.self)
			if err != nil {
				t.Errorf("remoteonlyResolveHookAf: err = %v, want nil", err)
			}
			if !filepath.IsAbs(got.path) || strings.HasPrefix(got.path, cwd) {
				t.Errorf("resolved path %q with an empty HOME: want an absolute path outside the cwd %s", got.path, cwd)
			}
			hostHasAf := false
			for _, p := range []string{"/go/bin/af", "/.local/bin/af", "/bin/af"} {
				if _, err := os.Lstat(p); err == nil {
					hostHasAf = true
				}
			}
			if !hostHasAf {
				want := remoteonlyHookAf{path: tail + "/af", found: true, same: true}
				if got != want {
					t.Errorf("remoteonlyResolveHookAf = %+v, want %+v", got, want)
				}
			}
		})
	})
}
