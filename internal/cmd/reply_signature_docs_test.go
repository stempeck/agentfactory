package cmd

import (
	"strings"
	"testing"
)

const rsgAmendmentHeading = "## Amendment (2026-12-24): One enumerated exception — the reply-signature guard (#889)"

func rsgADR007Amendment(t *testing.T) string {
	t.Helper()
	doc := p724a1ReadDoc(t, p724a1ADR007)
	start := strings.Index(doc, rsgAmendmentHeading)
	if start < 0 {
		t.Fatalf("ADR-007 has no %q section", rsgAmendmentHeading)
	}
	prev := strings.Index(doc, "## Amendment (2026-12-22)")
	corpus := strings.Index(doc, "## Corpus links")
	if prev < 0 || corpus < 0 || !(prev < start && start < corpus) {
		t.Fatalf("the reply-signature amendment must follow the 2026-12-22 amendment and precede Corpus links")
	}
	rest := doc[start+len(rsgAmendmentHeading):]
	if end := strings.Index(rest, "\n## "); end >= 0 {
		rest = rest[:end]
	}
	return p724a1Flat(rest)
}

func TestReplySignatureDocs_ADR007Amendment(t *testing.T) {
	section := rsgADR007Amendment(t)
	for _, want := range []string{
		"af-e1f4aedf",
		"af containment-check",
		"[agent: <role>]",
		"no evaluator",
		"input-resolution error",
		"never a non-zero exit",
	} {
		if !strings.Contains(section, want) {
			t.Errorf("ADR-007 reply-signature amendment lacks %q", want)
		}
	}
	header := p724a1Flat(p724a1ReadDoc(t, p724a1ADR007))
	header = header[:strings.Index(header, "## Context")]
	for _, want := range []string{"amended 2026-12-24 — one enumerated exception: the reply-signature guard", "af-e1f4aedf"} {
		if !strings.Contains(header, want) {
			t.Errorf("ADR-007 Status/Date header lacks %q", want)
		}
	}
}

func TestReplySignatureDocs_NoDocSaysTheGuardIsAbsent(t *testing.T) {
	for _, row := range []struct{ doc, stale string }{
		{p724a1ADR007, "it refuses only under this exception, and only while the mode reads `on`"},
		{"docs/architecture/adrs/ADR-031-remoteonly-guard.md", "With the mode off its output is unchanged"},
		{"docs/architecture/adrs/ADR-033-pr-reply-settles-by-reference.md", "It follows as FU-1, its own ticket"},
		{"docs/architecture/adrs/ADR-033-pr-reply-settles-by-reference.md", "the reply-signature guard (K17) is not built here"},
		{"docs/architecture/adrs/ADR-033-pr-reply-settles-by-reference.md", "It is not part of this change."},
	} {
		if strings.Contains(p724a1Flat(p724a1ReadDoc(t, row.doc)), row.stale) {
			t.Errorf("%s still says %q", row.doc, row.stale)
		}
	}
	for _, row := range []struct{ doc, want string }{
		{"USING_AGENTFACTORY.md", "review-thread reply"},
		{"docs/architecture/subsystems/embedded-assets.md", "review-thread reply"},
		{"docs/architecture/adrs/ADR-033-pr-reply-settles-by-reference.md", "ADR-007](ADR-007-hooks-never-block.md) — amended"},
	} {
		if !strings.Contains(p724a1Flat(p724a1ReadDoc(t, row.doc)), row.want) {
			t.Errorf("%s does not say %q", row.doc, row.want)
		}
	}
}
