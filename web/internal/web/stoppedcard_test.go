package web

import (
	"path/filepath"
	"strings"
	"testing"
)

// TestStoppedCard_Wiring holds what web/conformance/test-stopped-card.js cannot see: that the shipped
// card calls the helpers the script drives, that the lit card offers no Up, that wire() binds the
// report's Dismiss, and that index.html carries the report's ids once each and ships the report hidden.
func TestStoppedCard_Wiring(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))

	dark := body(t, appJS, "darkCard(")
	for _, call := range []string{"openStepOf(", "upAgent("} {
		if !strings.Contains(dark, call) {
			t.Errorf("darkCard must call %s", call)
		}
	}
	if strings.Contains(body(t, appJS, "card("), "upAgent(") {
		t.Errorf("card (the running agent's card) calls upAgent(; Up belongs to the stopped card only")
	}

	wire := body(t, appJS, "wire(")
	for _, want := range []string{"start-report-dismiss", "dismissStartReport("} {
		if !strings.Contains(wire, want) {
			t.Errorf("wire() must bind %s", want)
		}
	}

	indexHTML := readAsset(t, filepath.Join(staticDir, "index.html"))
	for _, id := range []string{"start-report", "start-report-title", "start-report-text", "start-report-dismiss"} {
		if n := strings.Count(indexHTML, `id="`+id+`"`); n != 1 {
			t.Errorf(`index.html has id="%s" %d times, want 1`, id, n)
		}
	}
	if tag := tagWithID(indexHTML, "start-report"); !tagHasAttr(tag, "hidden") {
		t.Errorf(`index.html: #start-report must ship hidden, or an empty report shows on every page load: %q`, tag)
	}
}
