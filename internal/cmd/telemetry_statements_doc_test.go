//go:build !integration

package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/pflag"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/cost"
	"github.com/stempeck/agentfactory/internal/telemetry"
)

// stmSentences splits flattened prose into sentences. Abbreviations are rare enough in the
// manuals that a sentence end is any '.', '!' or '?' followed by a space, except after "e.g"/"i.e".
func stmSentences(flat string) []string {
	var out []string
	start := 0
	for i := 0; i+1 < len(flat); i++ {
		c := flat[i]
		if (c != '.' && c != '!' && c != '?') || flat[i+1] != ' ' {
			continue
		}
		if strings.HasSuffix(flat[:i], "e.g") || strings.HasSuffix(flat[:i], "i.e") {
			continue
		}
		out = append(out, flat[start:i+1])
		start = i + 2
	}
	return append(out, flat[start:])
}

// stmWantSentence demands one sentence of text that matches every pattern: a statement is a
// claim, and the parts of a claim spread across unrelated sentences do not make it.
func stmWantSentence(t *testing.T, what, text string, patterns ...string) {
	t.Helper()
	res := make([]*regexp.Regexp, len(patterns))
	for i, p := range patterns {
		res[i] = regexp.MustCompile(p)
	}
	for _, s := range stmSentences(dcFlat(text)) {
		ok := true
		for _, re := range res {
			if !re.MatchString(s) {
				ok = false
				break
			}
		}
		if ok {
			return
		}
	}
	t.Errorf("%s: no sentence matches all of %q", what, patterns)
}

func stmSection(t *testing.T, doc, file, heading string) string {
	t.Helper()
	body, ok := dcSectionTitled(doc, heading)
	if !ok {
		t.Fatalf("%s has no %q section", file, heading)
	}
	return body
}

// stmReportFilters is every flag that narrows `af telemetry report`: the two it always had, and
// every flag whose usage says it is a report filter, so a filter added later is demanded too.
func stmReportFilters(t *testing.T) []string {
	t.Helper()
	filters := []string{"agent", "instance"}
	telemetryCmd.Flags().VisitAll(func(f *pflag.Flag) {
		if strings.HasPrefix(f.Usage, "report: only") {
			filters = append(filters, f.Name)
		}
	})
	if len(filters) < 6 {
		t.Fatalf("found only %v as report filters; the --model/--step/--since/--until usages no longer "+
			"start \"report: only\", so this test cannot tell which flags filter", filters)
	}
	return filters
}

// stmRetention reads the retention figures from internal/telemetry's source: they are unexported
// there (D-23 makes them non-configurable), and the manual must state the values the store uses.
func stmRetention(t *testing.T) (months, guardMiB int) {
	t.Helper()
	src := dcReadRepoFile(t, "internal/telemetry/store.go")
	m := regexp.MustCompile(`recordRetentionMonths\s*=\s*(\d+)`).FindStringSubmatch(src)
	g := regexp.MustCompile(`recordRetentionGuardBytes\s*=\s*(\d+)\s*<<\s*20`).FindStringSubmatch(src)
	if m == nil || g == nil {
		t.Fatal("internal/telemetry/store.go no longer declares recordRetentionMonths = N and " +
			"recordRetentionGuardBytes = N << 20; the manual's retention sentence cannot be checked")
	}
	months, _ = strconv.Atoi(m[1])
	guardMiB, _ = strconv.Atoi(g[1])
	return months, guardMiB
}

// stmConsolePanes reads the telemetry view's pane titles off index.html.
func stmConsolePanes(t *testing.T) []string {
	t.Helper()
	html := dcReadRepoFile(t, "web/internal/web/static/index.html")
	at := strings.Index(html, `<section id="view-telemetry"`)
	if at < 0 {
		t.Fatal("index.html has no view-telemetry section; the telemetry view moved")
	}
	view := html[at+1:]
	if end := strings.Index(view, `<section id="view-`); end >= 0 {
		view = view[:end]
	}
	var panes []string
	for _, m := range regexp.MustCompile(`<h2>([^<]+)</h2>`).FindAllStringSubmatch(view, -1) {
		panes = append(panes, m[1])
	}
	if len(panes) < 4 {
		t.Fatalf("index.html's telemetry view has panes %v; expected the four of Phase 4", panes)
	}
	return panes
}

var stmNumberWords = map[int]string{3: "three", 4: "four", 5: "five", 6: "six"}

func TestTelemetryHelpStatements(t *testing.T) {
	long := telemetryCmd.Long

	t.Run("Short names the cost figures", func(t *testing.T) {
		if !regexp.MustCompile(`(?i)\bcost`).MatchString(telemetryCmd.Short) {
			t.Errorf("Short says nothing of cost, which the report now prints per step: %q", telemetryCmd.Short)
		}
	})

	t.Run("Long names every report filter", func(t *testing.T) {
		for _, f := range stmReportFilters(t) {
			if !strings.Contains(long, "--"+f) {
				t.Errorf("Long never names the report filter --%s", f)
			}
		}
	})

	t.Run("Long has one line per breakdown", func(t *testing.T) {
		keys := jsonColumnsOf(t, "telemetry_json.go", "telemetryBreakdownsJSON")
		res := map[string]*regexp.Regexp{}
		for _, k := range keys {
			dim := strings.TrimPrefix(k, "by_")
			res[k] = regexp.MustCompile(`(?i)\bby[ _]` + regexp.QuoteMeta(dim) + `\b`)
		}
		for _, k := range keys {
			own := false
			for _, line := range strings.Split(long, "\n") {
				if !res[k].MatchString(line) {
					continue
				}
				others := 0
				for _, o := range keys {
					if o != k && res[o].MatchString(line) {
						others++
					}
				}
				if others == 0 {
					own = true
				}
			}
			if !own {
				t.Errorf("Long has no line of its own for the %s breakdown", k)
			}
		}
	})

	t.Run("Long says the report's figures are local and include cost", func(t *testing.T) {
		found := false
		for _, s := range stmSentences(dcFlat(long)) {
			if regexp.MustCompile(`(?i)\breport\b`).MatchString(s) &&
				regexp.MustCompile(`(?i)\blocal`).MatchString(s) &&
				regexp.MustCompile(`(?i)\bcost|dollar`).MatchString(s) {
				found = true
			}
		}
		if !found {
			t.Error("no sentence of Long says the report's cost figures come from local records")
		}
		if strings.Contains(long, "per-step timing table") {
			t.Error("Long still calls the report a per-step timing table")
		}
	})

	t.Run("Long's status line names the cost and retention counts", func(t *testing.T) {
		for _, line := range strings.Split(long, "\n") {
			if strings.Contains(line, "af telemetry status") &&
				regexp.MustCompile(`(?i)cost`).MatchString(line) &&
				regexp.MustCompile(`(?i)retention`).MatchString(line) {
				return
			}
		}
		t.Error("Long's `af telemetry status` line does not say it prints the cost settle and retention counts")
	})

	t.Run("Long keeps the usage and rebuild verbs", func(t *testing.T) {
		for _, lit := range []string{"af telemetry usage", "af telemetry rebuild"} {
			if !strings.Contains(long, lit) {
				t.Errorf("Long no longer names %q", lit)
			}
		}
	})

	t.Run("the Phase 3 flags say what they filter", func(t *testing.T) {
		for name, usage := range map[string]string{
			"model":    "report: only the cost of this reported model (a row with no cell of it is left out)",
			"step":     "report: only this step, <formula>/<step label> as stamped at close, or a run-line name",
			"since":    "report: only what closed at or after this RFC 3339 instant",
			"until":    "report: only what closed before this RFC 3339 instant",
			"requests": "report: one row per request of the one --instance, computed from its transcripts while they exist",
		} {
			f := telemetryCmd.Flags().Lookup(name)
			if f == nil {
				t.Errorf("--%s is gone", name)
			} else if f.Usage != usage {
				t.Errorf("--%s usage = %q, want %q", name, f.Usage, usage)
			}
		}
	})

	t.Run("the footer names the token and dollar columns, the as-of date and the backend's own figures", func(t *testing.T) {
		root := setupTestFactoryForPrime(t)
		t.Chdir(root)
		t.Setenv(claudeConfigDirEnv, t.TempDir())
		if err := os.WriteFile(telemetryGateFile(root), []byte("on\n"), 0o644); err != nil {
			t.Fatalf("write gate file: %v", err)
		}
		resetReportFlags(t)
		for _, ev := range []telemetry.StepEvent{
			{V: telemetry.SchemaVersion, Event: telemetry.EventStepStart, TS: "2026-07-22T18:31:04.112Z",
				Agent: "manager", InstanceID: "i1", StepID: "s1", StepSeq: 1, StepTitle: "Phase 1", Verb: "prime"},
			{V: telemetry.SchemaVersion, Event: telemetry.EventStepEnd, TS: "2026-07-22T18:31:10.500Z",
				Agent: "manager", InstanceID: "i1", StepID: "s1", StepSeq: 1, StepTitle: "Phase 1", Verb: "done",
				DurationMS: 6388, Status: telemetry.StatusClosed},
		} {
			if err := telemetry.AppendEvent(config.TelemetryDir(root), ev); err != nil {
				t.Fatalf("AppendEvent: %v", err)
			}
		}
		out := captureStdout(t, func() {
			if err := runTelemetry(telemetryCmd, []string{"report"}); err != nil {
				t.Fatalf("af telemetry report: %v", err)
			}
		})
		lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
		footer := lines[len(lines)-1]
		if len(lines) < 2 || strings.TrimSpace(lines[len(lines)-2]) != "" {
			t.Errorf("the footer is no longer set off by a blank line:\n%s", out)
		}
		for _, want := range []string{"COST", "IN", "OUT", "CACHE_READ", "CACHE_WRITE", "USD",
			cost.Rates.AsOf, "af telemetry usage", "backend"} {
			if !regexp.MustCompile(`(^|[^A-Z_])` + regexp.QuoteMeta(want) + `($|[^A-Z_])`).MatchString(footer) {
				t.Errorf("the footer does not name %q: %q", want, footer)
			}
		}
		for _, gone := range []string{"Latency only", "billed cost lives in the backend"} {
			if strings.Contains(footer, gone) {
				t.Errorf("the footer still says %q: %q", gone, footer)
			}
		}
	})
}

func TestTelemetryManualStatements(t *testing.T) {
	const ut = "USING_TELEMETRY.md"
	doc := dcReadRepoFile(t, ut)
	tele := stmSection(t, doc, ut, "## Telemetry")
	console := stmSection(t, doc, ut, "### Reading telemetry from the console")
	decide := stmSection(t, doc, ut, "### Reading the data into a decision")
	normal := stmSection(t, doc, ut, "### Is this run normal?")
	turnOn := stmSection(t, doc, ut, "### Turning it on")
	privacy := stmSection(t, doc, ut, "### Privacy")
	working := stmSection(t, doc, ut, "### If it isn't working")
	endpoints := stmSection(t, doc, ut, "### Costs for non-Anthropic endpoints")
	months, guardMiB := stmRetention(t)

	// --- statement-table rows (DD:569-587) ---

	t.Run("DD:573 five filters and four panes, the panes from local records", func(t *testing.T) {
		panes := stmConsolePanes(t)
		for _, p := range panes {
			if !strings.Contains(console, "**"+p+"**") {
				t.Errorf("the console section never names the %q pane", p)
			}
		}
		stmWantSentence(t, "pane count", console, `(?i)\b`+stmNumberWords[len(panes)]+` panes\b`)
		stmWantSentence(t, "the panes read local records", console, `(?i)panes?\b`, `(?i)local records`)
		stmWantSentence(t, "the banner still asks the backend", console, `(?i)banner`, `(?i)backend`)
		stmWantSentence(t, "filter count", console, `(?i)\bfive filters\b`)
		for _, label := range []string{"Agent", "Formula instance", "Model", "Step", "From", "To"} {
			if !strings.Contains(console, "**"+label+"**") {
				t.Errorf("the console section never names the **%s** filter control", label)
			}
		}
		stmWantSentence(t, "older af disables filters", console, `(?i)older`, `(?i)disabled|greyed|turned off`)
	})

	t.Run("DD:574 the per-step breakdown is local; what it covers and leaves out", func(t *testing.T) {
		stmWantSentence(t, "per-step breakdown is local", console, `(?i)per-step`, `(?i)\blocal\b`)
		for _, covered := range []string{`(?i)sub-agent`, `(?i)nested`, `(?i)grad(ing|er)`} {
			stmWantSentence(t, "the breakdown says what it covers", console, covered)
		}
		stmWantSentence(t, "the backend still lacks the join", console,
			`internal/telemetry/testdata/openobserve-`+regexp.QuoteMeta(quickstartPin(t, "OPENOBSERVE_VERSION"))+`/`)
		stmWantSentence(t, "the backend still lacks the join", console, `(?i)backend`, `(?i)per-step`, `(?i)still|not`)
		stmWantSentence(t, "what it leaves out is pointed at", console, `(?i)leaves? out|limits`)
	})

	t.Run("DD:575 an install replaces the console; an old tab reloads once", func(t *testing.T) {
		stmWantSentence(t, "who replaces the console", console, "`make install`", "`quickstart.sh`", `(?i)replace`)
		stmWantSentence(t, "same executable, older build", console, `(?i)same`, `(?i)older build|earlier build`)
		stmWantSentence(t, "what is not replaced", console, `(?i)loopback`, `(?i)not replaced`)
		stmWantSentence(t, "a running generate job keeps the old console", console,
			`(?i)not replaced`, `(?i)generate job`, `(?i)\b(runs|running)\b`)
		stmWantSentence(t, "only quickstart waits for the job; make install does not", console,
			"`quickstart\\.sh`.*\\bwaits\\b.*\\bthen replaces\\b.*`make install`.*keeps serving until the next upgrade")
		stmWantSentence(t, "a console from another binary is not replaced", console,
			`(?i)not replaced`, `(?i)another binary`)
		stmWantSentence(t, "a non-loopback console is restarted by hand", console,
			`(?i)non-loopback`, `(?i)restarted by hand`, `(?i)each upgrade`)
		stmWantSentence(t, "how to replace it yourself", console, "`\\.runtime/webui_server\\.json`")
		stmWantSentence(t, "the tab from before the first upgrade", console,
			`(?i)\btab\b`, `(?i)reload`, `(?i)first upgrade`)
	})

	t.Run("DD:576 dollars are list-price equivalents computed locally", func(t *testing.T) {
		stmWantSentence(t, "list-price dollars", normal, `(?i)list-price`, `(?i)locally|local`)
		stmWantSentence(t, "not your bill", normal, `(?i)not (your|a) bill`)
		stmWantSentence(t, "as-of date", normal, "`rates\\.as_of`")
		stmWantSentence(t, "no rate is never $0", normal, "`no rate`", `(?i)never`)
		stmWantSentence(t, "the backend's own figures", normal, "`af telemetry usage`", `(?i)backend`)
		if strings.Contains(doc, cost.Rates.AsOf) {
			t.Errorf("%s prints the rate table's as-of date %s; it must name where the date is printed, "+
				"so a rate update does not have to edit the manual", ut, cost.Rates.AsOf)
		}
	})

	t.Run("DD:577 the decision loop reads the Breakdowns pane or af telemetry report", func(t *testing.T) {
		stmWantSentence(t, "decision loop", normal, `\*\*Breakdowns\*\*`, "`af telemetry report")
		stmWantSentence(t, "by step only in --json", normal, "`breakdowns`", `(?i)\bstep\b`)
	})

	t.Run("DD:578 retention: 13 months by age, 250 MiB guard, every deletion counted", func(t *testing.T) {
		stmWantSentence(t, "age", normal, fmt.Sprintf(`\b%d months\b`, months), `(?i)\bage\b`)
		stmWantSentence(t, "guard", normal, fmt.Sprintf(`\b%d MiB\b`, guardMiB), `(?i)oldest`)
		stmWantSentence(t, "every deletion counted", normal, `(?i)every deletion`, `(?i)counted`)
		stmWantSentence(t, "where the counts print", normal, "`af telemetry status`", "`coverage\\.retention`")
		if strings.Contains(dcFlat(tele), fmt.Sprintf("%d MB", guardMiB)) {
			t.Errorf("the guard is %d << 20 bytes: say MiB, not MB", guardMiB)
		}
	})

	t.Run("DD:579 the digest's readers, and that its figures are not the cost figures", func(t *testing.T) {
		stmWantSentence(t, "readers", normal, `(?i)admission`, `(?i)effort`, `(?i)\bband\b`, `(?i)\bcompare\b`)
		stmWantSentence(t, "at close, not cost", normal, `(?i)step close|at close`, `(?i)not the cost figures`)
	})

	t.Run("DD:580 cost figures need nothing after an install", func(t *testing.T) {
		var order []string
		for _, s := range dcSections(doc, 3) {
			order = append(order, s.heading)
		}
		at := slices.Index(order, "### After an install or upgrade")
		if at < 0 {
			t.Fatalf("%s has no `### After an install or upgrade` section", ut)
		}
		if at == 0 || order[at-1] != "### Is this run normal?" || at+1 >= len(order) || order[at+1] != "### Privacy" {
			t.Errorf("`### After an install or upgrade` must sit between `### Is this run normal?` and "+
				"`### Privacy`; the order is %q", order)
		}
		upgrade := stmSection(t, doc, ut, "### After an install or upgrade")
		stmWantSentence(t, "no restart", upgrade, `(?i)cost figures`, `(?i)no (session )?restart`)
		stmWantSentence(t, "why", upgrade, `(?i)records`, `(?i)transcripts`)
		stmWantSentence(t, "steps closed before the upgrade", upgrade, "`"+telemetry.CostStateBeforeUpgrade+"`")
		stmWantSentence(t, "the console bullet keeps the replacement conditions", upgrade,
			`(?i)console`, `(?i)same executable`, `(?i)loopback`, `(?i)not while a generate job runs`)
		stmWantSentence(t, "the console bullet keeps the non-loopback restart", upgrade,
			`(?i)non-loopback`, `(?i)restarted by hand`, `(?i)each upgrade`)
		if strings.Contains(upgrade, "\naf telemetry usage\n") {
			t.Error("the new section holds a bare `af telemetry usage` line; the start_time doc test takes " +
				"the first section holding one, which must stay `### Is this run normal?`")
		}

		pointer := stmSection(t, doc, ut, "### Upgrading an existing factory")
		stmWantSentence(t, "the statusline section points to it", pointer, `(?i)after an install or upgrade`, `(?i)cost`)
		if s := sentenceContaining(dcFlat(pointer), "After an install or upgrade"); strings.Contains(s, `{"elements":[]}`) {
			t.Errorf("the pointer sentence holds the statusline document %q", s)
		}
	})

	t.Run("DD:581 the learning plane is still local, not permanently", func(t *testing.T) {
		tok := tokenomicsContractSection(t, readUsingTokenomicsDoc(t))
		flat := dcFlat(tok)
		at := strings.Index(flat, "The learning plane is local")
		if at < 0 {
			t.Fatal("USING_TOKENOMICS.md no longer says the learning plane is local")
		}
		bullet := flat[at:]
		if end := strings.Index(bullet, " - **"); end >= 0 {
			bullet = bullet[:end]
		}
		for _, gone := range []string{"permanent", "query_failed"} {
			if strings.Contains(bullet, gone) {
				t.Errorf("the learning-plane bullet still says %q: %q", gone, bullet)
			}
		}
	})

	t.Run("DD:583 the CLAUDE.md verb line names the filters and the cost figures", func(t *testing.T) {
		var line string
		for _, l := range strings.Split(dcReadRepoFile(t, "CLAUDE.md"), "\n") {
			if strings.HasPrefix(l, "- `af telemetry [") {
				line = l
			}
		}
		if line == "" {
			t.Fatal("CLAUDE.md has no `af telemetry` verb line")
		}
		for _, f := range stmReportFilters(t) {
			if !strings.Contains(line, "--"+f) {
				t.Errorf("CLAUDE.md's verb line never names --%s", f)
			}
		}
		for _, want := range []string{`(?i)\bcost`, `(?i)dollar`, `(?i)token`} {
			if !regexp.MustCompile(want).MatchString(line) {
				t.Errorf("CLAUDE.md's verb line does not match %s", want)
			}
		}
		scope := ""
		if open := strings.Index(line, "("); open >= 0 {
			if end := strings.Index(line[open:], ")"); end >= 0 {
				scope = line[open : open+end+1]
			}
		}
		if strings.Contains(line, "next session launch") && !regexp.MustCompile(`(?i)backend|export`).MatchString(scope) {
			t.Errorf("CLAUDE.md says recording takes effect at the next session launch without scoping it "+
				"to the backend export; local figures need no restart: %q", line)
		}
	})

	t.Run("DD:585 the link line the manager reads names the cost figures", func(t *testing.T) {
		var line string
		for _, l := range strings.Split(readUsingAgentfactoryDoc(t), "\n") {
			if strings.Contains(l, "[USING_TELEMETRY.md](USING_TELEMETRY.md)") {
				line = l
				break
			}
		}
		for _, want := range []string{`(?i)\btokens\b`, `(?i)\btime\b`, `(?i)\bdollars\b`, `(?i)\bper step\b`,
			`(?i)\brun\b`, `(?i)\bagent\b`, `(?i)\bmodel\b`, "`af telemetry report`"} {
			if !regexp.MustCompile(want).MatchString(line) {
				t.Errorf("the USING_AGENTFACTORY.md link line does not match %s: %q", want, line)
			}
		}
	})

	t.Run("DD:587 the dashboard's dollars come from a different, older table", func(t *testing.T) {
		stmWantSentence(t, "dashboard table", endpoints, "`pricing\\.json`", `(?i)dashboard`, `(?i)different|older`)
		stmWantSentence(t, "gateway no rate", endpoints, "`no rate`", `(?i)gateway`)
	})

	// --- the statements the table omits (RL-172) ---

	t.Run("RL-172 :17-22 installs and the generate job switch recording on", func(t *testing.T) {
		intro := tele
		if end := strings.Index(intro, "\n### "); end >= 0 {
			intro = intro[:end]
		}
		stmWantSentence(t, "install turns it on", intro, "`af install --agents`", "`--no-telemetry`", `(?i)\bon\b`)
		stmWantSentence(t, "generate job", intro, `(?i)generate job`)
		stmWantSentence(t, "bare quickstart leaves it off", intro, "`quickstart\\.sh`", `(?i)\boff\b`)
		stmWantSentence(t, "startup.json re-applied", intro, "`af up`", "`startup\\.json`")
	})

	t.Run("RL-172 Z-7 USING_AGENTFACTORY.md:795 still says a redeploy turns recording on", func(t *testing.T) {
		if !strings.Contains(readUsingAgentfactoryDoc(t), "a successful redeploy turns recording **on**") {
			t.Error("USING_AGENTFACTORY.md no longer says a successful redeploy turns recording **on** (D-26 (b))")
		}
	})

	t.Run("RL-172 :31 the report line names cost", func(t *testing.T) {
		for _, l := range strings.Split(turnOn, "\n") {
			if strings.HasPrefix(strings.TrimSpace(l), "af telemetry report ") && regexp.MustCompile(`(?i)cost`).MatchString(l) {
				return
			}
		}
		t.Error("`### Turning it on`'s `af telemetry report` line does not say it prints cost")
	})

	t.Run("RL-172 :66-78 the next-session-launch rule is the backend's", func(t *testing.T) {
		stmWantSentence(t, "launch rule scoped", turnOn, `(?i)next session launch`, `(?i)backend`)
		stmWantSentence(t, "local figures need no restart", turnOn, `(?i)cost figures`, `(?i)no (session )?restart`)
	})

	t.Run("RL-172 :189-201 every message the pane table quotes is shipped", func(t *testing.T) {
		// Only the pane table: its first column quotes app.js literals, while the banner table's
		// address lines paraphrase summaries the server composes at run time.
		appJS := dcReadRepoFile(t, "web/internal/web/static/app.js")
		code := regexp.MustCompile(`(?m)^\s*//.*$`).ReplaceAllString(appJS, "")
		html := dcReadRepoFile(t, "web/internal/web/static/index.html")
		inPaneTable, n := false, 0
		for _, l := range strings.Split(console, "\n") {
			cells := strings.Split(strings.TrimSpace(l), "|")
			if len(cells) < 3 {
				inPaneTable = false
				continue
			}
			first := strings.TrimSpace(cells[1])
			switch {
			case first == "What the pane says":
				inPaneTable = true
			case !inPaneTable || strings.HasPrefix(first, "---"):
			default:
				n++
				msg := strings.ReplaceAll(first, "`", "")
				if !strings.Contains(code, msg) && !strings.Contains(html, msg) {
					t.Errorf("the pane table quotes %q, which neither app.js (code) nor index.html says", msg)
				}
			}
		}
		if n == 0 {
			t.Error("the console section has no `What the pane says` table quoting the panes' messages")
		}
	})

	t.Run("RL-172 :219-235 every filter, the cost columns and null-not-zero", func(t *testing.T) {
		for _, f := range append(stmReportFilters(t), "requests", "export") {
			if !strings.Contains(decide, "--"+f) {
				t.Errorf("`### Reading the data into a decision` never names --%s", f)
			}
		}
		header := ""
		for _, l := range strings.Split(decide, "\n") {
			if strings.HasPrefix(l, "AGENT ") {
				header = l
			}
		}
		for _, col := range []string{"COST", "IN", "OUT", "CACHE_READ", "CACHE_WRITE", "USD"} {
			if !slices.Contains(strings.Fields(header), col) {
				t.Errorf("the example table's header has no %s column: %q", col, header)
			}
		}
		stmWantSentence(t, "--json carries cost", decide, "`--json`", "`cost`")
		stmWantSentence(t, "no figure is never 0", decide, "`null`", `(?i)never`, "`0`")
	})

	t.Run("RL-172 :309-336 privacy: cost records local, the explicit export list", func(t *testing.T) {
		stmWantSentence(t, "cost records never exported", privacy, `(?i)cost`, `(?i)never exported`)
		stmWantSentence(t, "explicit attribute list", privacy, "`transcript_dir`", "`endpoint`", `(?i)attribute list`)
		stmWantSentence(t, "host path", privacy, "`transcript_dir`", `(?i)host path`)
	})

	t.Run("RL-172 :338-401 the status example shows the cost and retention lines", func(t *testing.T) {
		var cost, retention bool
		for _, l := range strings.Split(working, "\n") {
			cost = cost || strings.HasPrefix(l, "cost: ")
			retention = retention || strings.HasPrefix(l, "retention: ")
		}
		if !cost || !retention {
			t.Errorf("the `af telemetry status` example lacks its cost: (%v) or retention: (%v) lines", cost, retention)
		}
		for _, gone := range []string{"Line three is your settings", "If line two says"} {
			if strings.Contains(dcFlat(working), gone) {
				t.Errorf("the status prose still counts lines as %q; the cost and retention lines moved them", gone)
			}
		}
	})

	t.Run("D12 the state words the manual uses are the shipped ones", func(t *testing.T) {
		for _, v := range []string{telemetry.CostStateBeforeUpgrade, telemetry.CostStateUnverified,
			telemetry.CostReasonOpenedBeforeRecording} {
			if !strings.Contains(tele, "`"+v+"`") {
				t.Errorf("the manual never names the `%s` state it explains", v)
			}
		}
	})

	// --- what the figures leave out and the stated limits (RL-181, DD:587) ---

	limits := []struct {
		name     string
		patterns []string
	}{
		{"requests without a transcript record", []string{`(?i)request`, `(?i)transcript record`}},
		{"per-request tool charges", []string{`(?i)tool`, `(?i)charge`}},
		{"the part of a step before recording was on", []string{`(?i)before recording was (turned|switched) on`}},
		{"a headless session no agent's command launched", []string{`(?i)headless`, `(?i)launch`}},
		{"sessions running no formula", []string{`(?i)no formula`}},
		{"nested sessions tied by evidence", []string{`(?i)nested`, `(?i)\bti(e|ed|es)\b`, `(?i)unattributed`}},
		{"scopes unsettled before the host deleted the transcripts", []string{`(?i)transcripts?`, `(?i)delete`, `(?i)settle`}},
		{"force-horizon commits shown as unverified", []string{"`" + telemetry.CostStateUnverified + "`", `(?i)horizon`}},
		{"list-price dollars", []string{`(?i)list-price`}},
		{"a gateway request shows no rate", []string{"`no rate`", `(?i)gateway`}},
		{"rates as of the table's date", []string{`(?i)as of`, `(?i)rate`}},
		{"a tab open through the first upgrade reloads once", []string{`(?i)\btab\b`, `(?i)reload`, `(?i)first upgrade`}},
		{"a non-loopback console is restarted by hand after each upgrade", []string{`(?i)loopback`, `(?i)by hand`, `(?i)each upgrade`}},
		{"installs and the generate job switch recording on", []string{"`af install --agents`", `(?i)recording`}},
		{"a bare af up re-applies startup.json", []string{"`af up`", "`startup\\.json`"}},
		{"retention", []string{fmt.Sprintf(`\b%d months\b`, months), fmt.Sprintf(`\b%d MiB\b`, guardMiB)}},
		{"a scope in a transcript over the tick's cap", []string{
			fmt.Sprintf(`\b%d MiB\b`, startupTranscriptScanCap>>20), "`af done`", "`af improvement complete`", `(?i)tick`}},
		{"the decision wait at af prime and at launch", []string{"`af prime`", `(?i)launch`, `(?i)wait`}},
	}
	for _, l := range limits {
		t.Run("RL-181 "+l.name, func(t *testing.T) {
			stmWantSentence(t, l.name, tele, l.patterns...)
		})
	}
	t.Run("RL-181 no automated rate check is claimed", func(t *testing.T) {
		for _, s := range stmSentences(dcFlat(tele)) {
			if regexp.MustCompile(`(?i)automat`).MatchString(s) && regexp.MustCompile(`(?i)\brates?\b`).MatchString(s) {
				t.Errorf("the manual claims an automated rate check (issue 784's, not shipped): %q", s)
			}
		}
	})
}

// stmRemovedPhrases are the false predicates of every statement this phase rewrites (RL-180,
// decision D17): each is the shortest span that is false on its own, so a rewording survivor is
// caught while a true sentence that shares a few words is not.
var stmRemovedPhrases = []string{
	"What the three panes show",
	"it does not honour the time-window control",
	"*Token usage* is what `af telemetry usage` returns from the backend",
	"it is a known, permanent gap",
	"the pane checks before it asks",
	"If your Token usage pane reports a failed query",
	"A rebuilt console does not replace one that is already running",
	"Per-run token figures are local; billed usage comes from the backend",
	"which nothing on disk knows",
	"Open **Tokens per agent, model and step** and **Cost per agent and model**",
	"The local table is bounded by rotation",
	"keeps the current record file plus exactly one previous generation per agent",
	"Nothing reads this summary yet",
	"is being accumulated for a later release",
	"permanently so",
	"billed cost lives in the backend",
	"Latency only in this table",
	"per-step timing table",
	"The Token usage and Session metrics panes speak for themselves",
	"For the Token usage pane, this is almost always the known per-step gap",
	"use the whole-run totals and the bundled dashboards for anything finer",
	"No session metric returned a value, though every one was queried",
	"Narrow it with `--agent NAME` or `--instance ID`, and use `--export`",
	"at open and close, what it cost, and what it generated",
	"per-step timing and occupancy, from local records",
	"Which run an agent's costs are filed under is also fixed when its session starts",
	"Recording stays off until you turn it on",
	"carries neither of those two columns",
	"`cum_tokens_delta`, which *is* a spend figure",
	"the direct answer to what the step cost",
	"what the step *cost* (`cum_tokens_delta`",
	"no per-step figure can be derived honestly",
	"no token data arrived for this step",
	"recorded for this run, not attributable to a step",
	"do not honour the window above",
	"use that backend's own UI for token usage and session metrics",
	"Step timings, token usage, and session metrics for this factory.",
}

// stmRemovedScan is the list of files a removed phrase must stay out of.
var stmRemovedScan = []string{
	"USING_TELEMETRY.md",
	"USING_TOKENOMICS.md",
	"USING_AGENTFACTORY.md",
	"README.md",
	"CLAUDE.md",
	"web/internal/web/static/app.js",
	"web/internal/web/static/index.html",
}

var (
	stmLeadingComment = regexp.MustCompile(`(?m)^[ \t]*(?://|#)+[ \t]?`)
	stmWhitespaceRun  = regexp.MustCompile(`\s+`)
)

// stmFlattenStatements is the acceptance block's hasntflat reading: a phrase wrapped across two
// comment lines, or across a markdown hard wrap, is still the phrase.
func stmFlattenStatements(src string) string {
	return stmWhitespaceRun.ReplaceAllString(stmLeadingComment.ReplaceAllString(src, ""), " ")
}

func stmRemovedViolations(files map[string]string) []string {
	var v []string
	for _, rel := range stmRemovedScan {
		src := files[rel]
		if strings.TrimSpace(src) == "" {
			v = append(v, rel+" is missing or empty — no statement can be checked in it")
			continue
		}
		flat := stmFlattenStatements(src)
		for _, p := range stmRemovedPhrases {
			if strings.Contains(flat, p) {
				v = append(v, fmt.Sprintf("%s still says %q (comments and line wraps included)", rel, p))
			}
		}
	}
	return v
}

func TestRemovedCostPhrasesAbsent(t *testing.T) {
	t.Run("the normaliser joins comment-wrapped and hard-wrapped phrases", func(t *testing.T) {
		for src, want := range map[string]string{
			"    // no token data arrived for this\n    // step":                            "no token data arrived for this step",
			"keeps the current record file plus exactly one\nprevious generation per agent": "keeps the current record file plus exactly one previous generation per agent",
			"# Recording stays off\n#   until you turn it on":                               "Recording stays off until you turn it on",
		} {
			if got := stmFlattenStatements(src); !strings.Contains(got, want) {
				t.Errorf("flatten(%q) = %q, want it to contain %q", src, got, want)
			}
		}
	})

	t.Run("the checker reports a removed phrase and a missing file", func(t *testing.T) {
		files := map[string]string{}
		for _, rel := range stmRemovedScan {
			files[rel] = "nothing removed here\n"
		}
		if v := stmRemovedViolations(files); len(v) != 0 {
			t.Fatalf("clean files reported %v", v)
		}
		files["README.md"] = "af telemetry report  # per-step\n# timing table\n"
		files["CLAUDE.md"] = ""
		if v := stmRemovedViolations(files); len(v) != 2 {
			t.Errorf("want the wrapped phrase and the empty file reported, got %v", v)
		}
	})

	t.Run("no scanned file says a removed statement", func(t *testing.T) {
		root := findModuleRoot(t)
		files := map[string]string{}
		for _, rel := range stmRemovedScan {
			data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if err == nil {
				files[rel] = string(data)
			}
		}
		for _, e := range stmRemovedViolations(files) {
			t.Error(e)
		}
	})
}
