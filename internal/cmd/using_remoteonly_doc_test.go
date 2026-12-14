package cmd

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const remoteonlyPassageHeading = "### Remote-only delivery"

func remoteonlyPassage(t *testing.T) string {
	t.Helper()
	section := usingDocSection(t, readUsingAgentfactoryDoc(t), remoteonlyPassageHeading)
	// An unbalanced fence makes usingDocSection run on into the next section, which would let
	// the checks below pass on text that is not the passage.
	if strings.Contains(section, "### Dispatch Commands & Configuration") {
		t.Fatalf("the %q section ran past its end: an unbalanced fence", remoteonlyPassageHeading)
	}
	return section
}

func TestUsingAgentfactory_RemoteonlyPassageCommandsRun(t *testing.T) {
	section := remoteonlyPassage(t)

	var bash []fencedBlock
	for _, b := range fencedBlocks(section) {
		if b.lang == "bash" {
			bash = append(bash, b)
		}
	}
	if len(bash) != 1 {
		t.Fatalf("want exactly one bash block in the %q section, got %d", remoteonlyPassageHeading, len(bash))
	}

	seen := map[string]bool{}
	for _, line := range strings.Split(bash[0].body, "\n") {
		cmdText, _, _ := strings.Cut(line, "#")
		fields := strings.Fields(cmdText)
		if len(fields) == 0 {
			continue
		}
		if fields[0] != "af" {
			t.Errorf("the fence holds a line that is not an af command: %q", line)
			continue
		}
		c, rest, err := rootCmd.Find(fields[1:])
		if err != nil || c != remoteonlyCmd {
			t.Errorf("%q does not resolve to af remoteonly (err %v)", line, err)
			continue
		}
		if err := c.ValidateArgs(rest); err != nil {
			t.Errorf("af rejects the arguments of %q: %v", line, err)
		}
		if len(rest) == 1 {
			seen[rest[0]] = true
		}
	}
	for _, verb := range []string{"on", "off", "status"} {
		if !seen[verb] {
			t.Errorf("the fence does not show af remoteonly %s", verb)
		}
	}

	if err := remoteonlyCmd.ValidateArgs([]string{"onn"}); err == nil {
		t.Error("positive control: af remoteonly accepted the misspelt argument \"onn\", so the checks above prove nothing")
	}
}

func TestUsingAgentfactory_RemoteonlyPassageNamesNoInternals(t *testing.T) {
	flat := p724a1Flat(remoteonlyPassage(t))

	if m := regexp.MustCompile(`(#|issue |PR |design )[0-9]{3,}`).FindString(flat); m != "" {
		t.Errorf("the passage cites %q; the manual is for operators", m)
	}
	if m := regexp.MustCompile(`(?i)\bADR[- ]?\d`).FindString(flat); m != "" {
		t.Errorf("the passage cites %q; the manual is for operators", m)
	}
	for _, banned := range []string{"internal/", "ADR-", ".agentfactory/"} {
		if strings.Contains(flat, banned) {
			t.Errorf("the passage names %q; the manual is for operators", banned)
		}
	}
	// The directory ban alone would let a bare state-file name through.
	for _, path := range []string{
		remoteonlyFile("r"), remoteonlyLogFile("r"), remoteonlyEventsFile("r"),
		remoteonlyHeldDir("r"), remoteonlyDegradedMarker("r"),
	} {
		if base := filepath.Base(path); strings.Contains(flat, base) {
			t.Errorf("the passage names the state file %q; the manual is for operators", base)
		}
	}

	for _, required := range []string{
		"never a security boundary",
		"checks that run only on pull requests do not run",
		"They take effect at once, for sessions already running too",
	} {
		if !strings.Contains(flat, required) {
			t.Errorf("the passage lacks %q", required)
		}
	}
}
