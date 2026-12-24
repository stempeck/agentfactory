package cmd

import (
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// ADR-007's 2026-12-22 amendment cites the sub-agent route by line number; the cite must keep landing on
// the step-label read and the opt-in match it describes, or the record drifts silently from the code.
func TestADR007SubagentRouteCitesLandOnTheirSymbols(t *testing.T) {
	adr, err := os.ReadFile("../../docs/architecture/adrs/ADR-007-hooks-never-block.md")
	if err != nil {
		t.Fatal(err)
	}
	route, err := os.ReadFile("subagent_route.go")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(route), "\n")
	cites := regexp.MustCompile(`subagent_route\.go:(\d+)(?:-(\d+))?`).FindAllStringSubmatch(string(adr), -1)
	if len(cites) == 0 {
		t.Fatal("ADR-007 cites no subagent_route.go line range")
	}
	for _, c := range cites {
		lo, _ := strconv.Atoi(c[1])
		hi := lo
		if c[2] != "" {
			hi, _ = strconv.Atoi(c[2])
		}
		if lo < 1 || hi > len(lines) || lo > hi {
			t.Errorf("ADR-007 cites %s, outside subagent_route.go", c[0])
			continue
		}
		span := strings.Join(lines[lo-1:hi], "\n")
		if !strings.Contains(span, "readStepLabel(") || !strings.Contains(span, "HaikuSubagentStep(") {
			t.Errorf("ADR-007 cites %s, which does not hold both the step-label read and the opt-in match:\n%s", c[0], span)
		}
	}
}

// #883 was opened on 2026-12-23, so a revision made in it cannot carry an earlier date.
func TestADR007DatesThe883RevisionWhenItWasMade(t *testing.T) {
	adr, err := os.ReadFile("../../docs/architecture/adrs/ADR-007-hooks-never-block.md")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`revised\s+by\s+the\s+operator\s+in\s+#883,\s+2026-12-23`).Match(adr) {
		t.Error("ADR-007's status does not date the #883 eligibility revision 2026-12-23")
	}
}
