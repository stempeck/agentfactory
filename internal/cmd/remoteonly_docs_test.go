package cmd

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	remoteonlyDocsADR007   = "docs/architecture/adrs/ADR-007-hooks-never-block.md"
	remoteonlyDocsADR031   = "docs/architecture/adrs/ADR-031-remoteonly-guard.md"
	remoteonlyDocsADRIndex = "docs/architecture/adrs/README.md"

	remoteonlyDocsAmendmentHeading = "## Amendment (2026-12-01): One enumerated exception — the remote-only guard"
	remoteonlyDocsUncoveredHeading = "### Routes the guard does not cover"
)

func remoteonlyDocsHeadingLevel(line string) int {
	level := len(line) - len(strings.TrimLeft(line, "#"))
	if level == 0 || !strings.HasPrefix(line[level:], " ") {
		return 0
	}
	return level
}

// remoteonlyDocsSection returns the lines from the heading that starts with prefix up to, not
// including, the next heading of the same or a higher level.
func remoteonlyDocsSection(t *testing.T, rel, prefix string) string {
	t.Helper()
	lines := strings.Split(p724a1ReadDoc(t, rel), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		level := remoteonlyDocsHeadingLevel(line)
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			if next := remoteonlyDocsHeadingLevel(lines[j]); next > 0 && next <= level {
				end = j
				break
			}
		}
		return strings.Join(lines[i:end], "\n")
	}
	t.Fatalf("%s has no heading starting %q", rel, prefix)
	return ""
}

func remoteonlyDocsADR031Header(t *testing.T) string {
	t.Helper()
	doc := p724a1ReadDoc(t, remoteonlyDocsADR031)
	end := strings.Index(doc, "\n## Context\n")
	if end < 0 {
		t.Fatalf("%s has no `## Context` heading", remoteonlyDocsADR031)
	}
	return doc[:end]
}

func remoteonlyDocsStatusLine(t *testing.T, name, region string) string {
	t.Helper()
	for _, line := range strings.Split(region, "\n") {
		if strings.HasPrefix(line, "**Status:**") {
			return line
		}
	}
	t.Fatalf("%s has no `**Status:**` line", name)
	return ""
}

type remoteonlyDocsRegion struct {
	name string
	text string
}

func remoteonlyDocsRulingRegions(t *testing.T) []remoteonlyDocsRegion {
	t.Helper()
	return []remoteonlyDocsRegion{
		{"ADR-007's remote-only amendment", remoteonlyDocsSection(t, remoteonlyDocsADR007, remoteonlyDocsAmendmentHeading)},
		{"ADR-031's header", remoteonlyDocsADR031Header(t)},
	}
}

func TestRemoteonlyDocs_RulingCarriesTheDateTheOperatorRuled(t *testing.T) {
	for _, region := range remoteonlyDocsRulingRegions(t) {
		flat := p724a1Flat(region.text)
		if strings.Contains(flat, "operator decision, 2026-12-01") {
			t.Errorf("%s still dates the operator decision 2026-12-01; the operator ruled on 2026-12-02", region.name)
		}
		if !strings.Contains(flat, "2026-12-02") {
			t.Errorf("%s does not carry 2026-12-02, the date the operator ruled", region.name)
		}
	}
}

// Correcting the ruling's date must not demote the decision itself.
func TestRemoteonlyDocs_RulingStaysAccepted(t *testing.T) {
	for _, region := range remoteonlyDocsRulingRegions(t) {
		if status := remoteonlyDocsStatusLine(t, region.name, region.text); !strings.HasPrefix(status, "**Status:** Accepted") {
			t.Errorf("%s status is no longer Accepted: %q", region.name, status)
		}
		if strings.Contains(region.text, "Proposed") {
			t.Errorf("%s says Proposed; the operator's ruling accepted it", region.name)
		}
	}

	index := p724a1ReadDoc(t, remoteonlyDocsADRIndex)
	statusColumn := -1
	var row []string
	for _, line := range strings.Split(index, "\n") {
		cells := strings.Split(line, "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if statusColumn < 0 {
			statusColumn = slices.Index(cells, "Status")
			continue
		}
		if len(cells) > 1 && strings.HasPrefix(cells[1], "[031]") {
			row = cells
			break
		}
	}
	switch {
	case statusColumn < 0:
		t.Fatalf("%s has no table with a Status column", remoteonlyDocsADRIndex)
	case row == nil:
		t.Fatalf("%s has no row for ADR 031", remoteonlyDocsADRIndex)
	case len(row) <= statusColumn || row[statusColumn] != "Accepted":
		t.Errorf("%s row 031 does not say Accepted: %q", remoteonlyDocsADRIndex, row)
	}
}

func TestRemoteonlyDocs_UncoveredRoutesNameCommandsAnotherProgramRuns(t *testing.T) {
	section := p724a1Flat(remoteonlyDocsSection(t, remoteonlyDocsADR031, remoteonlyDocsUncoveredHeading))
	if !strings.Contains(section, "xargs") {
		t.Errorf("%s %q names no xargs route", remoteonlyDocsADR031, remoteonlyDocsUncoveredHeading)
	}
	if !regexp.MustCompile(`\bfind\b.{0,40}?-exec\b`).MatchString(section) {
		t.Errorf("%s %q names no find -exec route", remoteonlyDocsADR031, remoteonlyDocsUncoveredHeading)
	}
}

func remoteonlyDocsRecipe(t *testing.T, target string) []string {
	t.Helper()
	lines := strings.Split(readRepoFile(t, "Makefile"), "\n")
	for i, line := range lines {
		if !strings.HasPrefix(line, target+":") {
			continue
		}
		var recipe []string
		for _, l := range lines[i+1:] {
			if !strings.HasPrefix(l, "\t") {
				break
			}
			if cmd := strings.TrimSpace(l); !strings.HasPrefix(strings.TrimPrefix(cmd, "@"), "#") {
				recipe = append(recipe, cmd)
			}
		}
		return recipe
	}
	t.Fatalf("the Makefile has no %s target", target)
	return nil
}

// The live deny probe's nested-session leg only logs its verdict, and go test prints a passing
// test's log only under -v, so the probe runs alone with -v instead of inside the quiet suite run.
func TestRemoteonlyDocs_IntegrationRecipeRunsTheLiveDenyProbeAloneWithVerbose(t *testing.T) {
	const probe = `'^TestRemoteonlyGuardLiveDenyProbe$$'`
	var suiteRuns, probeRuns int
	for _, cmd := range remoteonlyDocsRecipe(t, "test-integration") {
		if strings.HasPrefix(cmd, "cd ") || !strings.Contains(cmd, "go test -tags=integration") {
			continue
		}
		fields := strings.Fields(cmd)
		switch {
		case strings.Contains(cmd, "-run "+probe):
			probeRuns++
			if !slices.Contains(fields, "-v") {
				t.Errorf("test-integration runs the live deny probe without -v, so its verdict never reaches the log: %s", cmd)
			}
		case slices.Contains(fields, "./..."):
			suiteRuns++
			if !strings.Contains(cmd, "-skip "+probe) {
				t.Errorf("test-integration's suite run does not skip the live deny probe: %s", cmd)
			}
		}
	}
	if suiteRuns == 0 {
		t.Error("test-integration has no root integration suite run over ./...")
	}
	if probeRuns == 0 {
		t.Errorf("test-integration never runs the live deny probe on its own with -run %s", probe)
	}
}
