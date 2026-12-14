package cmd

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore/memstore"
)

// irPRLine is the one line of irBase the pull-request expression matches; every other line of the
// fixture is free of it, so a line diff that names this line names the only pull-request text.
const irPRLine = `description = "gh pr create --fill"`

const irBase = `formula = "fx"

[[steps]]
id = "s1"
title = "Collect"
description = "Gather the inputs."

[[steps]]
id = "s2"
title = "Publish"
` + irPRLine + `
needs = ["s1"]
`

// irEdited is irBase with its pull-request line deleted: the edit the hold exists to stop.
var irEdited = strings.Replace(irBase, irPRLine+"\n", "", 1)

// irTwiceBase carries the pull-request line twice, so an edit that drops ONE copy is invisible to a
// set difference and visible only to a multiset one.
const irTwiceBase = irBase + `
[[steps]]
id = "s3"
title = "Again"
` + irPRLine + `
needs = ["s2"]
`

var irTwiceEdited = strings.Replace(irTwiceBase, irPRLine+"\n", "", 1)

const irRegexNegativeLine = "# prs and PR_URL APR"

var irSafeBasename = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

const irSubjectChangedPassed = "IMPROVEMENT: fx — changed, validation passed"

type irToggle struct {
	at    time.Time
	state string
}

// irFactory builds a factory whose agent alpha has continuous improvement on and whose store
// formula fx holds body. It also pins every path helper the hold code uses to its literal path,
// because an expectation derived from the constructor cannot detect a fault inside it.
func irFactory(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("AF_ROLE", "alpha")
	root := setupTestFactoryForImprovement(t, map[string]bool{"alpha": true})
	writeSemanticsFormula(t, root, "fx", body)
	if got := improvementBaseFile(config.AgentDir(root, "alpha")); got != irBasePath(root) {
		t.Fatalf("improvementBaseFile = %q, want %q", got, irBasePath(root))
	}
	if got := remoteonlyHeldDir(root); got != irHeldDir(root) {
		t.Fatalf("remoteonlyHeldDir = %q, want %q", got, irHeldDir(root))
	}
	if got := remoteonlyLogFile(root); got != irLogPath(root) {
		t.Fatalf("remoteonlyLogFile = %q, want %q", got, irLogPath(root))
	}
	if got := remoteonlyFile(root); got != irStatePath(root) {
		t.Fatalf("remoteonlyFile = %q, want %q", got, irStatePath(root))
	}
	return root
}

func irStatePath(root string) string {
	return filepath.Join(root, ".agentfactory", ".remoteonly")
}

func irLogPath(root string) string {
	return filepath.Join(root, ".agentfactory", ".remoteonly.log")
}

func irHeldDir(root string) string {
	return filepath.Join(root, ".agentfactory", "remoteonly-held")
}

func irBasePath(root string) string {
	return filepath.Join(config.AgentDir(root, "alpha"), ".runtime", "improvement_base.formula.toml")
}

func irPendingPath(root string) string {
	return filepath.Join(config.AgentDir(root, "alpha"), ".runtime", "improvement_pending")
}

func irStorePath(root string) string {
	return filepath.Join(root, ".agentfactory", "store", "formulas", "fx.formula.toml")
}

func irWriteState(t *testing.T, root, state string) {
	t.Helper()
	if err := os.WriteFile(irStatePath(root), []byte(state+"\n"), 0o644); err != nil {
		t.Fatalf("write state: %v", err)
	}
}

func irWriteLog(t *testing.T, root string, toggles ...irToggle) {
	t.Helper()
	var b strings.Builder
	for _, tg := range toggles {
		fmt.Fprintf(&b, "%s operator cli %s\n", tg.at.UTC().Format(time.RFC3339Nano), tg.state)
	}
	if err := os.WriteFile(irLogPath(root), []byte(b.String()), 0o644); err != nil {
		t.Fatalf("write toggle log: %v", err)
	}
}

// irModeOnNow writes the state "on" and a log whose last line opened the mode two hours ago.
func irModeOnNow(t *testing.T, root string, now time.Time) {
	t.Helper()
	irWriteState(t, root, "on")
	irWriteLog(t, root, irToggle{now.Add(-2 * time.Hour), "on"})
}

func irFire(t *testing.T, root, instance string, terminate bool, runStarted time.Time) (agentDir, instruction string) {
	t.Helper()
	fired, agent, instruction, reason := evaluateImprovementFire(root, root, instance, "manager",
		"Formula: fx", terminate, false, runStarted)
	if !fired {
		t.Fatalf("expected the improvement to fire, got reason=%q", reason)
	}
	if agent != "alpha" {
		t.Fatalf("fire resolved agent %q, want alpha", agent)
	}
	return config.AgentDir(root, agent), instruction
}

func irMarkerKeys(t *testing.T, root string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(irPendingPath(root))
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("marker is not JSON (%v): %s", err, data)
	}
	return m
}

// irRunStarted reports the marker's run_started as written. ok is false when the key is absent.
func irRunStarted(t *testing.T, root string) (raw string, ok bool) {
	t.Helper()
	v, present := irMarkerKeys(t, root)["run_started"]
	if !present {
		return "", false
	}
	if err := json.Unmarshal(v, &raw); err != nil {
		t.Fatalf("run_started is not a JSON string: %s", v)
	}
	return raw, true
}

func irSHA(b string) string {
	sum := sha256.Sum256([]byte(b))
	return fmt.Sprintf("%x", sum[:])
}

func irReadFile(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return string(data), true
}

func irExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func irHeldNames(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(irHeldDir(root))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read held dir: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// irComplete drives the completion core with the teardown and mail seams stubbed, and returns
// what it printed and mailed.
func irComplete(t *testing.T, root, agentDir string, reap bool) (stdout, subject, body string) {
	t.Helper()
	_, _, subj, bod := stubTeardownAndMail(t)
	stdout = captureStdout(t, func() {
		if err := runImprovementCompleteCore(agentDir, root, reap, ""); err != nil {
			t.Errorf("runImprovementCompleteCore: %v", err)
		}
	})
	return stdout, *subj, *bod
}

// irTodayBody is the completion body built only from the helpers that exist without the mode, so
// a body equal to it can carry no remote-only sentence. marker must be read BEFORE completion,
// which consumes it.
func irTodayBody(t *testing.T, root, instance string, marker improvementMarker) (subject, body string) {
	t.Helper()
	abs := config.FormulaStorePath(root, "fx")
	parsed, valErr := formula.ParseFile(abs)
	var after *improvementSemantics
	if valErr == nil {
		after = semanticsOfFormula(parsed)
	}
	changed := true
	if sum, err := formulaSHA256(abs); err == nil {
		changed = sum != marker.FormulaSHA256
	}
	return improvementOutcomeMessage("fx", abs, changed, valErr == nil, false, "",
		improvementContextNote(root, instance, time.Now().UTC()),
		improvementSemanticsNote(marker.Semantics, after),
		improvementWasteNote(root, instance, marker.Semantics, after))
}

func irReadMarker(t *testing.T, root string) improvementMarker {
	t.Helper()
	m, err := readImprovementMarkerFile(irPendingPath(root))
	if err != nil {
		t.Fatalf("read marker: %v", err)
	}
	return m
}

// irWriteMarkerWithRunStarted writes a marker carrying run_started without depending on the
// production field, so the fixture states the on-disk contract itself.
func irWriteMarkerWithRunStarted(t *testing.T, root string, m improvementMarker, runStarted string) {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(data, &obj); err != nil {
		t.Fatal(err)
	}
	obj["run_started"] = runStarted
	out, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(irPendingPath(root)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(irPendingPath(root), append(out, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestImprovementRemoteonly_ByteIdenticalWithoutToggleLog(t *testing.T) {
	todayKeys := []string{"caller", "fired_at", "formula", "formula_path", "formula_sha256",
		"instance_id", "semantics", "terminate_on_complete", "tokenomics_state"}

	assertFireIdentical := func(t *testing.T, root, instruction string) {
		t.Helper()
		var keys []string
		for k := range irMarkerKeys(t, root) {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if strings.Join(keys, ",") != strings.Join(todayKeys, ",") {
			t.Errorf("marker key set changed without the toggle log:\n got  %v\n want %v", keys, todayKeys)
		}
		if irExists(irBasePath(root)) {
			t.Errorf("a base copy was written without the toggle log: %s", irBasePath(root))
		}
		abs := config.FormulaStorePath(root, "fx")
		want := fmt.Sprintf(improvementInstructionTemplate, "fx", abs, "fx", "fx")
		if instruction != want {
			t.Errorf("fire instruction is not the bare template without the toggle log:\n got %q\nwant %q", instruction, want)
		}
	}

	t.Run("state and log absent: marker, instruction and completion are today's", func(t *testing.T) {
		root := irFactory(t, irBase)
		inst := "i-ident"
		agentDir, instruction := irFire(t, root, inst, false, time.Now().UTC().Add(-time.Hour))
		assertFireIdentical(t, root, instruction)

		for _, tokenomicsOn := range []bool{false, true} {
			got, f, ok := improvementInstruction(root, "Formula: fx", tokenomicsOn, false)
			if !ok {
				t.Fatal("improvementInstruction did not resolve")
			}
			want := fmt.Sprintf(improvementInstructionTemplate, f.Name, f.AbsPath, f.Name, f.Name)
			if tokenomicsOn {
				want += improvementEfficiencyClause
			}
			if got != want {
				t.Errorf("overlap=false, tokenomicsOn=%v: instruction changed:\n got %q\nwant %q", tokenomicsOn, got, want)
			}
		}

		writeSemanticsFormula(t, root, "fx", irEdited)
		marker := irReadMarker(t, root)
		wantSubject, wantBody := irTodayBody(t, root, inst, marker)
		stdout, subject, body := irComplete(t, root, agentDir, false)
		if subject != wantSubject || body != wantBody {
			t.Errorf("completion mail changed without the mode:\n got subject %q body %q\nwant subject %q body %q",
				subject, body, wantSubject, wantBody)
		}
		if stdout != wantSubject+"\n"+wantBody+"\n" {
			t.Errorf("completion stdout changed without the mode:\n got %q\nwant %q", stdout, wantSubject+"\n"+wantBody+"\n")
		}
		if store, _ := irReadFile(irStorePath(root)); store != irEdited {
			t.Errorf("the edit must stand without the mode; store now:\n%s", store)
		}
		if names := irHeldNames(t, root); len(names) != 0 {
			t.Errorf("an edit was held without the mode: %v", names)
		}
	})

	// The byte-identity claim is bounded by D20: it holds with the state file AND the log absent.
	// A state reading "on" with the log gone is a degraded state that must surface, so the fire
	// stays identical (no log, no overlap) while the completion says the edit was not checked.
	t.Run("state on with no log: fire identical, completion says not checked", func(t *testing.T) {
		root := irFactory(t, irBase)
		irWriteState(t, root, "on")
		inst := "i-onnolog"
		agentDir, instruction := irFire(t, root, inst, false, time.Now().UTC().Add(-time.Hour))
		assertFireIdentical(t, root, instruction)

		writeSemanticsFormula(t, root, "fx", irEdited)
		marker := irReadMarker(t, root)
		wantSubject, wantBody := irTodayBody(t, root, inst, marker)
		_, subject, body := irComplete(t, root, agentDir, false)
		if subject != wantSubject {
			t.Errorf("subject must never change: got %q want %q", subject, wantSubject)
		}
		if strings.Count(body, remoteonlyNotCheckedNote) != 1 {
			t.Errorf("state on with no log must add the not-checked sentence exactly once:\n%s", body)
		} else if rest := strings.Replace(body, remoteonlyNotCheckedNote, "", 1); rest != wantBody {
			t.Errorf("the not-checked sentence must be the only difference from today's body:\n got %q\nwant %q", rest, wantBody)
		}
		if store, _ := irReadFile(irStorePath(root)); store != irEdited {
			t.Errorf("with no base nothing may be restored; store now:\n%s", store)
		}
	})
}

func TestImprovementInstructionCarriesRemoteonlyClause(t *testing.T) {
	t.Run("direct: the clause follows the efficiency clause", func(t *testing.T) {
		root := irFactory(t, irBase)
		got, f, ok := improvementInstruction(root, "Formula: fx", false, true)
		if !ok {
			t.Fatal("improvementInstruction did not resolve")
		}
		tmpl := fmt.Sprintf(improvementInstructionTemplate, f.Name, f.AbsPath, f.Name, f.Name)
		if got != tmpl+improvementRemoteonlyClause {
			t.Errorf("overlap=true must append the remote-only clause:\n got %q\nwant %q", got, tmpl+improvementRemoteonlyClause)
		}
		both, _, _ := improvementInstruction(root, "Formula: fx", true, true)
		if both != tmpl+improvementEfficiencyClause+improvementRemoteonlyClause {
			t.Errorf("both clauses must follow the template in order efficiency, remote-only:\n got %q", both)
		}
		if n := strings.Count(both, "af improvement complete"); n != 1 {
			t.Errorf("af improvement complete named %d times, want 1", n)
		}
	})

	t.Run("the clause is constant text the expression matches", func(t *testing.T) {
		if strings.Contains(improvementRemoteonlyClause, "%") {
			t.Errorf("the clause carries a formatting verb: %q", improvementRemoteonlyClause)
		}
		if strings.Contains(improvementRemoteonlyClause, "af improvement complete") {
			t.Errorf("the clause names the completion verb: %q", improvementRemoteonlyClause)
		}
		if !remoteonlyPRRE.MatchString(improvementRemoteonlyClause) {
			t.Errorf("the clause uses no word the pull-request expression matches: %q", improvementRemoteonlyClause)
		}
	})

	now := time.Now().UTC()
	t0 := now.Add(-3 * time.Hour)
	t1 := now.Add(-time.Hour)
	cases := []struct {
		name       string
		runStarted time.Time
		wantClause bool
	}{
		{"run started inside the interval", now.Add(-2 * time.Hour), true},
		{"run started exactly at the interval end", t1, true},
		{"run started one nanosecond after the interval end", t1.Add(time.Nanosecond), false},
	}
	for _, tc := range cases {
		t.Run("through the fire: "+tc.name, func(t *testing.T) {
			root := irFactory(t, irBase)
			irWriteState(t, root, "off")
			irWriteLog(t, root, irToggle{t0, "on"}, irToggle{t1, "off"})
			_, instruction := irFire(t, root, "i-clause", false, tc.runStarted)

			abs := config.FormulaStorePath(root, "fx")
			tmpl := fmt.Sprintf(improvementInstructionTemplate, "fx", abs, "fx", "fx")
			want := tmpl
			if tc.wantClause {
				want += improvementRemoteonlyClause
			}
			if instruction != want {
				t.Errorf("instruction (wantClause=%v):\n got %q\nwant %q", tc.wantClause, instruction, want)
			}
			raw, ok := irRunStarted(t, root)
			if !ok {
				t.Fatalf("the toggle log exists, so the marker must carry run_started; keys: %v", irMarkerKeys(t, root))
			}
			parsed, err := time.Parse(time.RFC3339Nano, raw)
			if err != nil || !parsed.Equal(tc.runStarted) {
				t.Errorf("run_started = %q (err %v), want %s", raw, err, tc.runStarted.Format(time.RFC3339Nano))
			}
		})
	}
}

func TestImprovementComplete_HoldsPullRequestEditUnderMode(t *testing.T) {
	if !remoteonlyPRRE.MatchString(irPRLine) {
		t.Fatalf("fixture: %q must match the pull-request expression", irPRLine)
	}

	cases := []struct {
		name     string
		instance string
		base     string
		edited   string
		setup    func(t *testing.T, root string, now time.Time)
		started  func(now time.Time) time.Time
		wantName string
		preHeld  bool
	}{
		{
			name: "mode on now", instance: "i-on", base: irBase, edited: irEdited,
			setup:    irModeOnNow,
			started:  func(now time.Time) time.Time { return now.Add(-time.Hour) },
			wantName: "fx-i-on.formula.toml",
		},
		{
			name: "mode off now but an interval met the run", instance: "i-past", base: irBase, edited: irEdited,
			setup: func(t *testing.T, root string, now time.Time) {
				irWriteState(t, root, "off")
				irWriteLog(t, root, irToggle{now.Add(-3 * time.Hour), "on"}, irToggle{now.Add(-time.Hour), "off"})
			},
			started:  func(now time.Time) time.Time { return now.Add(-2 * time.Hour) },
			wantName: "fx-i-past.formula.toml",
		},
		{
			name: "one of two identical pull-request lines removed", instance: "i-twice", base: irTwiceBase, edited: irTwiceEdited,
			setup:    irModeOnNow,
			started:  func(now time.Time) time.Time { return now.Add(-time.Hour) },
			wantName: "fx-i-twice.formula.toml",
		},
		{
			name: "empty instance is spelled unknown", instance: "", base: irBase, edited: irEdited,
			setup:    irModeOnNow,
			started:  func(now time.Time) time.Time { return now.Add(-time.Hour) },
			wantName: "fx-unknown.formula.toml",
		},
		{
			name: "unsafe instance bytes are replaced", instance: "a/b c", base: irBase, edited: irEdited,
			setup:    irModeOnNow,
			started:  func(now time.Time) time.Time { return now.Add(-time.Hour) },
			wantName: "fx-a_b_c.formula.toml",
		},
		{
			name: "an earlier held edit of the same name is kept", instance: "i-coll", base: irBase, edited: irEdited,
			setup:    irModeOnNow,
			started:  func(now time.Time) time.Time { return now.Add(-time.Hour) },
			wantName: "fx-i-coll-2.formula.toml",
			preHeld:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			root := irFactory(t, tc.base)
			tc.setup(t, root, now)
			runStarted := tc.started(now)

			const preHeldBytes = "an earlier held edit\n"
			preHeldPath := filepath.Join(irHeldDir(root), "fx-"+tc.instance+".formula.toml")
			if tc.preHeld {
				if err := os.MkdirAll(irHeldDir(root), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(preHeldPath, []byte(preHeldBytes), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			agentDir, _ := irFire(t, root, tc.instance, false, runStarted)
			if raw, ok := irRunStarted(t, root); !ok {
				t.Errorf("marker carries no run_started although the toggle log exists")
			} else if p, err := time.Parse(time.RFC3339Nano, raw); err != nil || !p.Equal(runStarted) {
				t.Errorf("run_started = %q (err %v), want %s", raw, err, runStarted.Format(time.RFC3339Nano))
			}
			if base, ok := irReadFile(irBasePath(root)); !ok {
				t.Errorf("the fire wrote no base copy at %s", irBasePath(root))
			} else if base != tc.base {
				t.Errorf("base copy bytes differ from the store formula at fire:\n%s", base)
			} else if sha := irReadMarker(t, root).FormulaSHA256; sha != irSHA(base) {
				t.Errorf("marker formula_sha256 %s is not the sha of the base copy %s", sha, irSHA(base))
			}

			writeSemanticsFormula(t, root, "fx", tc.edited)
			_, subject, body := irComplete(t, root, agentDir, false)

			if store, _ := irReadFile(irStorePath(root)); store != tc.base {
				t.Errorf("the store formula was not restored to its pre-edit bytes; store now:\n%s", store)
			}
			heldPath := filepath.Join(irHeldDir(root), tc.wantName)
			if held, ok := irReadFile(heldPath); !ok {
				t.Errorf("no held copy at %s; held dir holds %v", heldPath, irHeldNames(t, root))
			} else if held != tc.edited {
				t.Errorf("held copy is not the edited file:\n%s", held)
			}
			for _, name := range irHeldNames(t, root) {
				info, err := os.Lstat(filepath.Join(irHeldDir(root), name))
				if !irSafeBasename.MatchString(name) || err != nil || !info.Mode().IsRegular() {
					t.Errorf("held dir entry %q is not a regular file with a safe name", name)
				}
			}
			if tc.preHeld {
				if pre, _ := irReadFile(preHeldPath); pre != preHeldBytes {
					t.Errorf("an earlier held edit was overwritten; it now reads %q", pre)
				}
			}
			if subject != irSubjectChangedPassed {
				t.Errorf("subject = %q, want %q (the verdict is taken before the hold; the subject never changes)",
					subject, irSubjectChangedPassed)
			}
			if !strings.HasSuffix(body, remoteonlyHeldNote(heldPath)) {
				t.Errorf("body must end with the held sentence naming %s:\n%s", heldPath, body)
			}
			if !strings.HasPrefix(remoteonlyHeldNote(heldPath), " ") {
				t.Errorf("the held sentence must start with a space: %q", remoteonlyHeldNote(heldPath))
			}
			if irExists(irBasePath(root)) {
				t.Errorf("the base copy survived completion: %s", irBasePath(root))
			}
		})
	}
}

func TestImprovementComplete_EditStandsWithoutOverlap(t *testing.T) {
	now := time.Now().UTC()
	root := irFactory(t, irBase)
	irWriteState(t, root, "off")
	t1 := now.Add(-2 * time.Hour)
	irWriteLog(t, root, irToggle{now.Add(-3 * time.Hour), "on"}, irToggle{t1, "off"})
	inst := "i-stands"
	agentDir, _ := irFire(t, root, inst, false, t1.Add(time.Hour))

	if _, ok := irRunStarted(t, root); !ok {
		t.Errorf("marker carries no run_started although the toggle log exists")
	}
	if base, ok := irReadFile(irBasePath(root)); !ok || base != irBase {
		t.Errorf("the fire must write the base copy whenever the toggle log exists (present=%v)", ok)
	}

	writeSemanticsFormula(t, root, "fx", irEdited)
	marker := irReadMarker(t, root)
	wantSubject, wantBody := irTodayBody(t, root, inst, marker)
	_, subject, body := irComplete(t, root, agentDir, false)

	if store, _ := irReadFile(irStorePath(root)); store != irEdited {
		t.Errorf("an edit whose run met no interval must stand; store now:\n%s", store)
	}
	if names := irHeldNames(t, root); len(names) != 0 {
		t.Errorf("nothing may be held; held dir holds %v", names)
	}
	if subject != wantSubject || body != wantBody {
		t.Errorf("completion mail must be today's:\n got %q / %q\nwant %q / %q", subject, body, wantSubject, wantBody)
	}
	if irExists(irBasePath(root)) {
		t.Errorf("the base copy survived completion: %s", irBasePath(root))
	}
}

func TestImprovementComplete_NonPullRequestEditStands(t *testing.T) {
	if remoteonlyPRRE.MatchString(irRegexNegativeLine) {
		t.Fatalf("fixture: %q must NOT match the pull-request expression", irRegexNegativeLine)
	}
	cases := []struct {
		name   string
		edited string
	}{
		{"prose edit beside a kept pull-request line", strings.Replace(irBase, `title = "Collect"`, `title = "Gather"`, 1)},
		{"added line the expression does not match", irBase + irRegexNegativeLine + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			root := irFactory(t, irBase)
			irModeOnNow(t, root, now)
			agentDir, _ := irFire(t, root, "i-nonpr", false, now.Add(-time.Hour))
			if !irExists(irBasePath(root)) {
				t.Errorf("the fire must write the base copy whenever the toggle log exists")
			}

			writeSemanticsFormula(t, root, "fx", tc.edited)
			_, _, body := irComplete(t, root, agentDir, false)

			if store, _ := irReadFile(irStorePath(root)); store != tc.edited {
				t.Errorf("a non-pull-request edit must stand; store now:\n%s", store)
			}
			if names := irHeldNames(t, root); len(names) != 0 {
				t.Errorf("nothing may be held; held dir holds %v", names)
			}
			if strings.Contains(body, "Held:") || strings.Contains(body, remoteonlyNotCheckedNote) {
				t.Errorf("no remote-only sentence belongs in this body:\n%s", body)
			}
			if irExists(irBasePath(root)) {
				t.Errorf("the base copy survived completion: %s", irBasePath(root))
			}
		})
	}
}

func TestImprovementComplete_NoBaseUnderModeSaysUnchecked(t *testing.T) {
	legacyMarker := func(root, inst string) improvementMarker {
		return improvementMarker{
			InstanceID:    inst,
			Formula:       "fx",
			FormulaPath:   config.FormulaStorePath(root, "fx"),
			Caller:        "manager",
			FormulaSHA256: irSHA(irBase),
			FiredAt:       time.Now().UTC().Format(time.RFC3339),
		}
	}

	t.Run("state on with the log", func(t *testing.T) {
		root := irFactory(t, irBase)
		irModeOnNow(t, root, time.Now().UTC())
		if err := writeImprovementMarker(root, "alpha", legacyMarker(root, "i-a")); err != nil {
			t.Fatal(err)
		}
		writeSemanticsFormula(t, root, "fx", irEdited)
		_, _, body := irComplete(t, root, config.AgentDir(root, "alpha"), false)
		if !strings.Contains(body, remoteonlyNotCheckedNote) {
			t.Errorf("no base with the mode on must say the edit was not checked:\n%s", body)
		}
		if store, _ := irReadFile(irStorePath(root)); store != irEdited {
			t.Errorf("with no base nothing may be restored; store now:\n%s", store)
		}
	})

	t.Run("state on with no log", func(t *testing.T) {
		root := irFactory(t, irBase)
		irWriteState(t, root, "on")
		if err := writeImprovementMarker(root, "alpha", legacyMarker(root, "i-b")); err != nil {
			t.Fatal(err)
		}
		writeSemanticsFormula(t, root, "fx", irEdited)
		_, _, body := irComplete(t, root, config.AgentDir(root, "alpha"), false)
		if !strings.Contains(body, remoteonlyNotCheckedNote) {
			t.Errorf("state on with the log deleted must still say the edit was not checked:\n%s", body)
		}
		if store, _ := irReadFile(irStorePath(root)); store != irEdited {
			t.Errorf("with no base nothing may be restored; store now:\n%s", store)
		}
	})

	t.Run("log exists, state off, run met no interval", func(t *testing.T) {
		now := time.Now().UTC()
		root := irFactory(t, irBase)
		irWriteState(t, root, "off")
		t1 := now.Add(-2 * time.Hour)
		irWriteLog(t, root, irToggle{now.Add(-3 * time.Hour), "on"}, irToggle{t1, "off"})
		irWriteMarkerWithRunStarted(t, root, legacyMarker(root, "i-c"), t1.Add(time.Hour).Format(time.RFC3339Nano))
		writeSemanticsFormula(t, root, "fx", irEdited)
		_, _, body := irComplete(t, root, config.AgentDir(root, "alpha"), false)
		if strings.Contains(body, remoteonlyNotCheckedNote) {
			t.Errorf("a run the mode never applied to must not say not checked:\n%s", body)
		}
	})

	t.Run("a failed base write does not stop the fire", func(t *testing.T) {
		now := time.Now().UTC()
		root := irFactory(t, irBase)
		irModeOnNow(t, root, now)
		if err := os.MkdirAll(irBasePath(root), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(irBasePath(root), "occupant"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		agentDir, _ := irFire(t, root, "i-d", false, now.Add(-time.Hour))
		m := irReadMarker(t, root)
		if m.Formula != "fx" || m.FormulaSHA256 != irSHA(irBase) {
			t.Errorf("the marker must be complete despite the failed base write: %+v", m)
		}

		writeSemanticsFormula(t, root, "fx", irEdited)
		_, _, body := irComplete(t, root, agentDir, false)
		if !strings.Contains(body, remoteonlyNotCheckedNote) {
			t.Errorf("an unusable base with the mode on must say the edit was not checked:\n%s", body)
		}
		if store, _ := irReadFile(irStorePath(root)); store != irEdited {
			t.Errorf("an unusable base must never be restored; store now:\n%s", store)
		}
	})

	// The planted base holds the very bytes the marker hashed, so only the missing run_started, the
	// proof that this run's fire wrote it, keeps it from being restored over the store formula.
	t.Run("a base matching the marker without run_started is not trusted", func(t *testing.T) {
		root := irFactory(t, irBase)
		irModeOnNow(t, root, time.Now().UTC())
		if err := writeImprovementMarker(root, "alpha", legacyMarker(root, "i-e")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(irBasePath(root), []byte(irBase), 0o644); err != nil {
			t.Fatalf("plant base: %v", err)
		}
		writeSemanticsFormula(t, root, "fx", irEdited)
		_, _, body := irComplete(t, root, config.AgentDir(root, "alpha"), false)
		if !strings.Contains(body, remoteonlyNotCheckedNote) {
			t.Errorf("a base no fire of this run vouches for must say the edit was not checked:\n%s", body)
		}
		if store, _ := irReadFile(irStorePath(root)); store != irEdited {
			t.Errorf("an untrusted base must never be restored; store now:\n%s", store)
		}
		if names := irHeldNames(t, root); len(names) != 0 {
			t.Errorf("nothing may be held on an untrusted base; held dir holds %v", names)
		}
	})
}

// A base left over from an earlier fire holds bytes this run's marker never hashed; restoring it
// would put an older formula over the store, so a sha mismatch must leave the edit in place.
func TestImprovementComplete_MismatchedBaseIsNotRestored(t *testing.T) {
	now := time.Now().UTC()
	root := irFactory(t, irBase)
	irModeOnNow(t, root, now)
	agentDir, _ := irFire(t, root, "i-sha", false, now.Add(-time.Hour))
	if _, ok := irRunStarted(t, root); !ok {
		t.Fatalf("fixture: the fire wrote no run_started, so the sha check would not be the only guard")
	}
	if err := os.WriteFile(irBasePath(root), []byte(irTwiceBase), 0o644); err != nil {
		t.Fatalf("replace base: %v", err)
	}
	if sha := irReadMarker(t, root).FormulaSHA256; sha == irSHA(irTwiceBase) {
		t.Fatalf("fixture: the replaced base still matches the marker's sha %s", sha)
	}
	writeSemanticsFormula(t, root, "fx", irEdited)

	_, _, body := irComplete(t, root, agentDir, false)

	if !strings.Contains(body, remoteonlyNotCheckedNote) {
		t.Errorf("a base whose sha differs from the marker must say the edit was not checked:\n%s", body)
	}
	if store, _ := irReadFile(irStorePath(root)); store != irEdited {
		t.Errorf("a mismatched base must never be restored; store now:\n%s", store)
	}
	if names := irHeldNames(t, root); len(names) != 0 {
		t.Errorf("nothing may be held on a mismatched base; held dir holds %v", names)
	}
}

// A zero run start is what af done passes when it cannot read the instance; recording it would
// let completion trust a base for a run whose overlap with the mode was never known.
func TestImprovementFire_ZeroRunStartedRecordsNoRunStarted(t *testing.T) {
	root := irFactory(t, irBase)
	irModeOnNow(t, root, time.Now().UTC())

	irFire(t, root, "i-zero", false, time.Time{})

	if raw, ok := irRunStarted(t, root); ok {
		t.Errorf("a zero run start was recorded as run_started %q; the key must be absent", raw)
	}
}

func TestImprovementComplete_RemovesBaseOnEveryPath(t *testing.T) {
	modeOn := irModeOnNow
	pastInterval := func(t *testing.T, root string, now time.Time) {
		irWriteState(t, root, "off")
		irWriteLog(t, root, irToggle{now.Add(-3 * time.Hour), "on"}, irToggle{now.Add(-2 * time.Hour), "off"})
	}
	noMode := func(t *testing.T, root string, now time.Time) {}
	cases := []struct {
		name      string
		setup     func(t *testing.T, root string, now time.Time)
		edited    string
		reap      bool
		terminate bool
	}{
		{name: "held", setup: modeOn, edited: irEdited},
		{name: "stands, no overlap", setup: pastInterval, edited: irEdited},
		{name: "non-pull-request edit", setup: modeOn, edited: strings.Replace(irBase, `title = "Collect"`, `title = "Gather"`, 1)},
		{name: "validation failed", setup: modeOn, edited: "this is not valid toml {{{ ]]] === \n"},
		{name: "mode on, nothing edited", setup: modeOn},
		{name: "log absent, base planted by hand", setup: noMode, edited: irEdited},
		{name: "reap", setup: modeOn, edited: irEdited, reap: true},
		{name: "terminate on complete", setup: modeOn, edited: irEdited, terminate: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Now().UTC()
			root := irFactory(t, irBase)
			tc.setup(t, root, now)
			agentDir, _ := irFire(t, root, "i-rm", tc.terminate, now.Add(-time.Hour))
			// The same bytes the fire writes when the log exists; with it absent this is the
			// stray copy a crashed earlier run could leave behind.
			if err := os.WriteFile(irBasePath(root), []byte(irBase), 0o644); err != nil {
				t.Fatalf("plant base: %v", err)
			}
			if tc.edited != "" {
				writeSemanticsFormula(t, root, "fx", tc.edited)
			}

			_, _, _, _ = stubTeardownAndMail(t)
			probed, baseAtTeardown := false, false
			origFinish := finishDispatchedSessionFn
			finishDispatchedSessionFn = func(cwd, fr string) {
				probed = true
				baseAtTeardown = irExists(irBasePath(root))
			}
			t.Cleanup(func() { finishDispatchedSessionFn = origFinish })

			captureStdout(t, func() {
				if err := runImprovementCompleteCore(agentDir, root, tc.reap, ""); err != nil {
					t.Errorf("runImprovementCompleteCore: %v", err)
				}
			})
			if irExists(irBasePath(root)) {
				t.Errorf("the base copy survived completion: %s", irBasePath(root))
			}
			if tc.terminate {
				if !probed {
					t.Fatalf("terminate_on_complete did not reach the teardown")
				}
				if baseAtTeardown {
					t.Errorf("the base copy still existed when the teardown ran; it must be removed before it")
				}
			}
		})
	}
}

func TestDone_ImprovementFireCarriesInstanceCreatedAt(t *testing.T) {
	t.Setenv("AF_ROLE", "alpha")
	root := setupImprovementFiringFactory(t)
	cwd := config.AgentDir(root, "alpha")
	writeRuntimeFile(t, cwd, "formula_caller", "supervisor")

	created := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Microsecond)
	irWriteState(t, root, "on")
	irWriteLog(t, root, irToggle{created.Add(-time.Hour), "on"})

	mem := memstore.New()
	mem.SetClock(func() time.Time { return created })
	instanceID := seedCompletedFormula(t, mem, "Formula: widget")

	origMail := sendWorkDoneMail
	sendWorkDoneMail = func(caller, instanceID, formulaName string, stepCount int) error { return nil }
	t.Cleanup(func() { sendWorkDoneMail = origMail })

	stdout, _ := captureOutErr(t, func() {
		if err := sendWorkDoneAndCleanup(t.Context(), mem, cwd, root, instanceID, false); err != nil {
			t.Errorf("sendWorkDoneAndCleanup: %v", err)
		}
	})

	if raw, ok := irRunStarted(t, root); !ok {
		t.Errorf("af done fired with the toggle log present but the marker carries no run_started")
	} else if p, err := time.Parse(time.RFC3339Nano, raw); err != nil || !p.Equal(created) {
		t.Errorf("run_started = %q (err %v), want the instance's CreatedAt %s", raw, err, created.Format(time.RFC3339Nano))
	}
	basePath := filepath.Join(cwd, ".runtime", "improvement_base.formula.toml")
	if base, ok := irReadFile(basePath); !ok {
		t.Errorf("no base copy after af done (never written at fire, or swept by the runtime cleanup): %s", basePath)
	} else if base != widgetFormulaTOML {
		t.Errorf("base copy is not the store formula at fire:\n%s", base)
	}
	if !strings.Contains(stdout, improvementRemoteonlyClause) {
		t.Errorf("the run met an on-interval, so the delivered instruction must carry the remote-only clause:\n%s", stdout)
	}
}

func TestCleanupRuntimeArtifacts_DoesNotNameTheBase(t *testing.T) {
	src, err := os.ReadFile("done.go")
	if err != nil {
		t.Fatalf("read done.go: %v", err)
	}
	body := functionBody(t, string(src), "func cleanupRuntimeArtifacts(")
	for _, name := range []string{"improvement_base", "improvementBaseFile"} {
		if strings.Contains(body, name) {
			t.Errorf("cleanupRuntimeArtifacts names %q; the base copy must survive af done for the completion verb", name)
		}
	}
}

// The base is removed on the corrupt-marker return (the consume succeeded, so this actor owns the
// completion) but never on the pre-consume return, where this actor may be the loser of the
// agent-vs-reap race and the base belongs to the winner.
func TestImprovementComplete_BaseRemovalFollowsTheConsume(t *testing.T) {
	t.Run("corrupt marker after consume removes the base", func(t *testing.T) {
		now := time.Now().UTC()
		root := irFactory(t, irBase)
		irModeOnNow(t, root, now)
		agentDir, _ := irFire(t, root, "i-corrupt", false, now.Add(-time.Hour))
		if !irExists(irBasePath(root)) {
			t.Fatalf("fixture: the fire wrote no base copy")
		}
		pending := filepath.Join(agentDir, ".runtime", "improvement_pending")
		if err := os.WriteFile(pending, []byte("{not json"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, _, _, _ = stubTeardownAndMail(t)
		var err error
		captureStdout(t, func() { err = runImprovementCompleteCore(agentDir, root, false, "") })
		if err == nil || !strings.Contains(err.Error(), "reading consumed improvement marker") {
			t.Fatalf("err = %v, want the corrupt-marker error", err)
		}
		if irExists(irBasePath(root)) {
			t.Errorf("the base copy survived the corrupt-marker return: %s", irBasePath(root))
		}
	})

	t.Run("no pending marker leaves the base alone", func(t *testing.T) {
		now := time.Now().UTC()
		root := irFactory(t, irBase)
		irModeOnNow(t, root, now)
		agentDir, _ := irFire(t, root, "i-race", false, now.Add(-time.Hour))
		pending := filepath.Join(agentDir, ".runtime", "improvement_pending")
		if err := os.Rename(pending, pending+".consumed"); err != nil {
			t.Fatal(err)
		}
		_, _, _, _ = stubTeardownAndMail(t)
		var err error
		captureStdout(t, func() { err = runImprovementCompleteCore(agentDir, root, true, "") })
		if err == nil || !strings.Contains(err.Error(), "no pending improvement") {
			t.Fatalf("err = %v, want the no-pending-improvement error", err)
		}
		if !irExists(irBasePath(root)) {
			t.Errorf("the losing actor removed the base the winning actor still needs: %s", irBasePath(root))
		}
	})
}
