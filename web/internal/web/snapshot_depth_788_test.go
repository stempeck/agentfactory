package web

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// reDetailGet captures the URL expression of every API.get call that targets /detail.
var reDetailGet = regexp.MustCompile(`API\.get\(([^;]*?/detail[^;]*?)\)\s*\.then`)

var reLinesParam = regexp.MustCompile(`lines=(\d*)`)

// TestAgentDetailRefresh_RequestsAtLeastDefaultDepth is protective for KR-2 / D21: the agent
// detail refresh asks for no explicit depth (the server's default 120) or at least 120 lines.
func TestAgentDetailRefresh_RequestsAtLeastDefaultDepth(t *testing.T) {
	appJS := readAsset(t, filepath.Join(staticDir, "app.js"))
	vm := strings.Index(appJS, "var AgentDetailViewModel = {")
	if vm < 0 {
		t.Fatal("app.js: AgentDetailViewModel not found")
	}
	rest := appJS[vm:]
	method := strings.Index(rest, "refresh: function")
	if method < 0 {
		t.Fatal("app.js: AgentDetailViewModel.refresh not found")
	}
	body := funcBody(rest[method:], "(")
	if body == "" {
		t.Fatal("app.js: could not extract AgentDetailViewModel.refresh's body")
	}

	gets := reDetailGet.FindAllStringSubmatch(body, -1)
	if len(gets) == 0 {
		t.Fatalf("AgentDetailViewModel.refresh issues no API.get for /detail:\n%s", body)
	}
	for _, g := range gets {
		for _, m := range reLinesParam.FindAllStringSubmatch(g[1], -1) {
			n, err := strconv.Atoi(m[1])
			if err != nil || n < 120 {
				t.Errorf("the /detail refresh requests lines=%q; the snapshot must carry at least 120 lines beyond the screen: %s", m[1], g[1])
			}
		}
	}
}
