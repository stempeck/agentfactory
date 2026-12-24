package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const advisoryLoopsDoc = "USING_ADVISORYLOOPS.md"

var guideCitationRe = regexp.MustCompile("`?(USING_[A-Z_]+\\.md)`?,?\\s+\"([^\"]+)\"")

type guideCitation struct{ file, heading string }

func guideCitations(doc string) []guideCitation {
	var cites []guideCitation
	for _, m := range guideCitationRe.FindAllStringSubmatch(strings.Join(strings.Fields(doc), " "), -1) {
		cites = append(cites, guideCitation{file: m[1], heading: m[2]})
	}
	return cites
}

func guideHasHeading(t *testing.T, file, heading string) bool {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(findModuleRoot(t), file))
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatalf("reading %s: %v", file, err)
	}
	inFence := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			inFence = !inFence
			continue
		}
		if !inFence && isATXHeading(line) && strings.TrimSpace(strings.TrimLeft(line, "#")) == heading {
			return true
		}
	}
	return false
}

func TestAdvisoryLoopsGuide(t *testing.T) {
	doc := g4ReadRepoDoc(t, advisoryLoopsDoc)

	t.Run("carries the healing loop under the heading its citations name", func(t *testing.T) {
		if !regexp.MustCompile(`(?m)^## Advisory healing loop$`).MatchString(doc) {
			t.Errorf("%s has no `## Advisory healing loop` heading", advisoryLoopsDoc)
		}
	})

	t.Run("names no particular agentfactory repository", func(t *testing.T) {
		flat := strings.ToLower(strings.Join(strings.Fields(doc), " "))
		for _, banned := range []string{"stempeck/", "agentfactory-pro", "public repository"} {
			if strings.Contains(flat, banned) {
				t.Errorf("%s says %q: agentfactory is agentfactory, whichever repository it comes from", advisoryLoopsDoc, banned)
			}
		}
	})

	t.Run("Stalls says a pull request closed after completion is not seen again", func(t *testing.T) {
		stalls := regexp.MustCompile(`(?s)\*\*Stalls\.\*\*.*?(\n\n|$)`).FindString(doc)
		if stalls == "" {
			t.Fatalf("%s has no **Stalls.** paragraph", advisoryLoopsDoc)
		}
		flat := strings.Join(strings.Fields(stalls), " ")
		if !strings.Contains(flat, "closed after `WORKFLOW_COMPLETE` is not seen again") {
			t.Errorf("the Stalls paragraph promises a stall for every closed pull request; one closed after `WORKFLOW_COMPLETE` never stalls:\n%s", stalls)
		}
		if !regexp.MustCompile(`(?i)\bclos(e|ing) (the|its) issue\b`).MatchString(flat) {
			t.Errorf("the Stalls paragraph does not say closing the issue is what files a fresh one:\n%s", stalls)
		}
	})

	t.Run("#861 KR-4 Holding or moving a pin states ADR-030 as amended on 2026-12-19", func(t *testing.T) {
		const adr030 = "docs/architecture/adrs/ADR-030-pins-move-to-the-lowest-advisory-free-version-and-hold-while-they-meet-the-bar.md"
		if !strings.Contains(strings.Join(strings.Fields(g4ReadRepoDoc(t, adr030)), " "), "The oldest release at or above the current pin with no known advisory against it") {
			t.Fatalf("%s no longer defines the lowest version as the oldest release at or above the current pin; re-derive this paragraph from it", adr030)
		}
		para := regexp.MustCompile(`(?s)\*\*Holding or moving a pin\.\*\*.*?(\n\n|$)`).FindString(doc)
		if para == "" {
			t.Fatalf("%s has no **Holding or moving a pin.** paragraph", advisoryLoopsDoc)
		}
		flat := strings.Join(strings.Fields(para), " ")
		for _, bounded := range []string{
			"an advisory no exception can cover, or another pin's requirement, moves it to the oldest release at or above the current pin that has no known advisory against it and is compatible with every other pin",
			"moves instead to its newest release with no known advisory, never below the current pin.",
			"hold the pin with an exception entry",
			"move the pin by the rule and delete the old version's entries",
		} {
			if n := strings.Count(flat, bounded); n != 1 {
				t.Errorf("the paragraph states %q %d times, want once:\n%s", bounded, n, para)
			}
		}
		for _, unbounded := range []string{"moves it to the lowest version", "its newest release with no known advisory. "} {
			if strings.Contains(flat, unbounded) {
				t.Errorf("the paragraph still states the pin rule without its 2026-12-19 bound at the held version (%q):\n%s", unbounded, para)
			}
		}
	})
}

func TestTrustBoundariesGuideCitationsResolve(t *testing.T) {
	const path = "docs/architecture/trust-boundaries.md"
	cites := guideCitations(dcReadRepoFile(t, path))
	if len(cites) == 0 {
		t.Fatalf("%s cites no guide heading, so a renamed or moved heading would go unnoticed", path)
	}
	for _, c := range cites {
		if !guideHasHeading(t, c.file, c.heading) {
			t.Errorf("%s cites %s %q, which carries no such heading", path, c.file, c.heading)
		}
	}
}

// #803: a finding is raised by every red run of main's head (a merge, an operator's `gh workflow run
// test.yml`, the schedule), and a run whose commit is no longer the head raises nothing. Every shipped
// statement about when and how a finding is raised says so; none still says only the clock raises.
func TestAdvisoryRaiseStatementsMatchTheJob(t *testing.T) {
	flat := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	const onDemand = "`gh workflow run test.yml`"
	lineCite := regexp.MustCompile(`workflows/test\.yml:[0-9]`)
	workflowComments := func() string {
		var b strings.Builder
		for _, l := range strings.Split(readRepoFile(t, ".github/workflows/test.yml"), "\n") {
			if i := strings.Index(l, "#"); i != -1 && strings.TrimSpace(l[:i]) == "" {
				b.WriteString(l[i+1:] + "\n")
			}
		}
		return b.String()
	}
	stalls := regexp.MustCompile(`(?s)\*\*Stalls\.\*\*.*?(\n\n|$)`).FindString(g4ReadRepoDoc(t, advisoryLoopsDoc))
	adrRow := ""
	for _, l := range strings.Split(readRepoFile(t, "docs/architecture/adrs/README.md"), "\n") {
		if strings.Contains(l, "](ADR-027-") {
			adrRow = l
		}
	}
	docs := []struct {
		name, text       string
		required, banned []string
		noLineCites      bool
	}{
		{advisoryLoopsDoc, flat(g4ReadRepoDoc(t, advisoryLoopsDoc)),
			[]string{"a red `advisory-decay` run of the default branch", onDemand, "no longer the head"},
			[]string{"When a scheduled run of that job fails", "the next scheduled run files a fresh one", "makes the next scheduled run file a fresh one", "never files", "cannot file", "red daily", "leaves the filing to a run of the head"}, false},
		{"the guide's Stalls paragraph", flat(stalls), []string{onDemand}, nil, false},
		{"ADR-027", flat(readRepoFile(t, "docs/architecture/adrs/ADR-027-bootstrap-convergence-contract.md")),
			[]string{onDemand, "or stop a red run of the head of `main` from filing"},
			[]string{"When a scheduled run of", "within a day: the failed scheduled run", "stop a red run of `main` from filing"}, true},
		{"the ADR index row for ADR-027", adrRow, nil, nil, true},
		{"trust-boundaries.md §advisory-heal", flat(section(readRepoFile(t, "docs/architecture/trust-boundaries.md"), "### GitHub issue → dispatcher → healing agents (advisory-heal)", "\n### ")),
			[]string{onDemand}, []string{"A red scheduled `advisory-decay` run"}, true},
		{"the workflow's comments", flat(workflowComments()),
			[]string{"gh workflow run test.yml", "no longer the head"},
			[]string{"When a daily run", "files none", "a scheduled run from cancelling", "the run on the head files"}, false},
	}
	for _, d := range docs {
		if d.text == "" {
			t.Errorf("%s: nothing to read", d.name)
			continue
		}
		for _, want := range d.required {
			if !strings.Contains(d.text, want) {
				t.Errorf("%s lacks %q", d.name, want)
			}
		}
		for _, banned := range d.banned {
			if strings.Contains(d.text, banned) {
				t.Errorf("%s still says %q", d.name, banned)
			}
		}
		if m := lineCite.FindString(d.text); d.noLineCites && m != "" {
			t.Errorf("%s cites the workflow by line number (%q); lines move and nothing checks them, so cite the job or step by name", d.name, m)
		}
	}
}
