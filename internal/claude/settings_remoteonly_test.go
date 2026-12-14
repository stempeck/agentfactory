package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

type remoteonlyGuardEntryHook struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

type remoteonlyGuardEntryGroup struct {
	Matcher string                     `json:"matcher"`
	Hooks   []remoteonlyGuardEntryHook `json:"hooks"`
}

func remoteonlyPreToolUseEntries(t *testing.T, role RoleType) []remoteonlyGuardEntryGroup {
	t.Helper()
	dir := t.TempDir()
	if err := EnsureSettings(dir, role); err != nil {
		t.Fatalf("EnsureSettings: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Hooks struct {
			PreToolUse []remoteonlyGuardEntryGroup `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("settings.json is not valid JSON: %v", err)
	}
	return parsed.Hooks.PreToolUse
}

func TestEnsureSettings_RemoteonlyGuardEntry(t *testing.T) {
	const matcher = "mcp__.*__create_pull_request"
	for name, role := range map[string]RoleType{"autonomous": Autonomous, "interactive": Interactive} {
		t.Run(name, func(t *testing.T) {
			entries := remoteonlyPreToolUseEntries(t, role)

			if len(entries) < 1 || entries[0].Matcher != "Bash|Write|Edit" || len(entries[0].Hooks) != 1 ||
				entries[0].Hooks[0].Command != guardHookPrefix+"af containment-check" {
				t.Errorf("PreToolUse[0] = %+v, want Bash|Write|Edit -> %q, the Bash route's carrier",
					entries, guardHookPrefix+"af containment-check")
			}

			if len(entries) < 3 {
				t.Fatalf("PreToolUse holds %d entries, want the remote-only guard at index 2: %+v", len(entries), entries)
			}
			guard := entries[2]
			if guard.Matcher != matcher {
				t.Errorf("PreToolUse[2].matcher = %q, want %q", guard.Matcher, matcher)
			}
			if len(guard.Hooks) != 1 || guard.Hooks[0].Type != "command" || guard.Hooks[0].Command != RemoteonlyGuardCommand {
				t.Errorf("PreToolUse[2].hooks = %+v, want exactly one command hook %q", guard.Hooks, RemoteonlyGuardCommand)
			}

			for i, e := range entries {
				if i == 2 {
					continue
				}
				for _, h := range e.Hooks {
					if strings.Contains(h.Command, "af remoteonly guard") {
						t.Errorf("PreToolUse[%d] (%q) also runs %q; the guard has exactly one entry", i, e.Matcher, h.Command)
					}
				}
			}

			// A matcher that also matched a built-in tool would start a second af process on every such call.
			re, err := regexp.Compile(guard.Matcher)
			if err != nil {
				t.Fatalf("PreToolUse[2].matcher %q does not compile: %v", guard.Matcher, err)
			}
			for _, tool := range []string{"Bash", "Write", "Edit", "Agent", "Task"} {
				if re.MatchString(tool) {
					t.Errorf("PreToolUse[2].matcher %q matches %s", guard.Matcher, tool)
				}
			}
			for _, tool := range []string{"mcp__github__create_pull_request", "mcp__plugin_gh_github__create_pull_request"} {
				if !re.MatchString(tool) {
					t.Errorf("PreToolUse[2].matcher %q does not match %s", guard.Matcher, tool)
				}
			}
		})
	}
}
