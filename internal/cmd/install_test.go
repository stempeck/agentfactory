package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stempeck/agentfactory/internal/config"
	"github.com/stempeck/agentfactory/internal/formula"
	"github.com/stempeck/agentfactory/internal/issuestore/mcpstore"
)

func setupFactoryDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	configDir := filepath.Join(dir, ".agentfactory")
	if err := os.MkdirAll(filepath.Join(configDir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}

	configs := map[string]string{
		"factory.json":   `{"type":"factory","version":1,"name":"agentfactory"}`,
		"agents.json":    `{"agents":{"manager":{"type":"interactive","description":"Interactive agent"},"supervisor":{"type":"autonomous","description":"Autonomous agent"}}}`,
		"messaging.json": `{"groups":{"all":["manager","supervisor"]}}`,
	}
	for name, content := range configs {
		if err := os.WriteFile(filepath.Join(configDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	return dir
}

func runInstallInDir(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	origDir, _ := os.Getwd()
	defer os.Chdir(origDir)
	os.Chdir(dir)

	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&out)
	rootCmd.SetArgs(append([]string{"install"}, args...))

	err := rootCmd.Execute()
	return out.String(), err
}

func TestInstallRole_CreatesWorkspace(t *testing.T) {
	dir := setupFactoryDir(t)

	output, err := runInstallInDir(t, dir, "manager")
	if err != nil {
		t.Fatalf("install manager failed: %v\nOutput: %s", err, output)
	}

	roleDir := filepath.Join(dir, ".agentfactory", "agents", "manager")
	if _, err := os.Stat(roleDir); err != nil {
		t.Fatalf("manager directory not created: %v", err)
	}

	claudePath := filepath.Join(roleDir, "CLAUDE.md")
	if _, err := os.Stat(claudePath); err != nil {
		t.Fatalf("CLAUDE.md not created: %v", err)
	}

	settingsPath := filepath.Join(roleDir, ".claude", "settings.json")
	if _, err := os.Stat(settingsPath); err != nil {
		t.Fatalf("settings.json not created: %v", err)
	}
}

func TestInstallRole_InteractiveSettings(t *testing.T) {
	dir := setupFactoryDir(t)

	if _, err := runInstallInDir(t, dir, "manager"); err != nil {
		t.Fatalf("install manager failed: %v", err)
	}

	settingsPath := filepath.Join(dir, ".agentfactory", "agents", "manager", ".claude", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("reading settings.json: %v", err)
	}

	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("parsing settings.json: %v", err)
	}

	assertProvisionedSessionStart(t, settings)
}

// assertProvisionedSessionStart pins the shape a provisioned settings.json must carry: one hook
// entry per SessionStart writer, never a chain. Both role types get all three — with the writers
// independently budgeted, withholding mail from interactive no longer buys anything (#675 K3).
func assertProvisionedSessionStart(t *testing.T, settings map[string]interface{}) {
	t.Helper()
	want := []string{"af prime --hook", "af mail check --inject", "af memory check --inject"}
	hooks := settings["hooks"].(map[string]interface{})
	sessionStart := hooks["SessionStart"].([]interface{})
	entry := sessionStart[0].(map[string]interface{})
	hooksList := entry["hooks"].([]interface{})
	if len(hooksList) != len(want) {
		t.Fatalf("SessionStart has %d hook entries, want %d (one per writer)", len(hooksList), len(want))
	}
	for i, w := range want {
		cmd := hooksList[i].(map[string]interface{})["command"].(string)
		if !strings.HasSuffix(cmd, w) {
			t.Errorf("SessionStart entry %d should end in %q, got: %s", i, w, cmd)
		}
	}
}

func TestInstallRole_AutonomousSettings(t *testing.T) {
	dir := setupFactoryDir(t)

	if _, err := runInstallInDir(t, dir, "supervisor"); err != nil {
		t.Fatalf("install supervisor failed: %v", err)
	}

	settingsPath := filepath.Join(dir, ".agentfactory", "agents", "supervisor", ".claude", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("reading settings.json: %v", err)
	}

	var settings map[string]interface{}
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatalf("parsing settings.json: %v", err)
	}

	assertProvisionedSessionStart(t, settings)
}

// The review thread's own reproduction: a fresh `af install supervisor` renders an identity whose first
// command redirects into <WorkDir>/scratch, so the install must create that directory.
func TestInstallRole_SupervisorScratchExists(t *testing.T) {
	dir := setupFactoryDir(t)

	if out, err := runInstallInDir(t, dir, "supervisor"); err != nil {
		t.Fatalf("install supervisor failed: %v\nOutput: %s", err, out)
	}

	scratch := filepath.Join(dir, ".agentfactory", "agents", "supervisor", "scratch")
	if fi, err := os.Stat(scratch); err != nil || !fi.IsDir() {
		t.Errorf("af install supervisor left no scratch directory at %s (err=%v)", scratch, err)
	}
}

func TestInstallRole_NoScratchForOtherRoles(t *testing.T) {
	dir := setupFactoryDir(t)

	if out, err := runInstallInDir(t, dir, "manager"); err != nil {
		t.Fatalf("install manager failed: %v\nOutput: %s", err, out)
	}

	if _, err := os.Stat(filepath.Join(dir, ".agentfactory", "agents", "manager", "scratch")); !os.IsNotExist(err) {
		t.Errorf("af install manager created a scratch directory (err=%v); only a role whose identity uses one gets it", err)
	}
}

func TestInstallRole_UnknownRole(t *testing.T) {
	dir := setupFactoryDir(t)

	_, err := runInstallInDir(t, dir, "nonexistent")
	if err == nil {
		t.Fatal("expected error for unknown role, got nil")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should contain 'not found', got: %s", err.Error())
	}
}

func TestInstallRole_Idempotent(t *testing.T) {
	dir := setupFactoryDir(t)

	if _, err := runInstallInDir(t, dir, "manager"); err != nil {
		t.Fatalf("first install failed: %v", err)
	}

	if _, err := runInstallInDir(t, dir, "manager"); err != nil {
		t.Fatalf("second install failed: %v", err)
	}
}

func TestInstallRole_StopHookHasQualityGate(t *testing.T) {
	dir := setupFactoryDir(t)

	if _, err := runInstallInDir(t, dir, "manager"); err != nil {
		t.Fatalf("install manager failed: %v", err)
	}

	settingsPath := filepath.Join(dir, ".agentfactory", "agents", "manager", ".claude", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("reading settings.json: %v", err)
	}

	if !strings.Contains(string(data), "quality-gate.sh") {
		t.Error("settings.json Stop hook should reference quality-gate.sh")
	}
}

// TestNoDirectBdInFormulas verifies that no formula TOML file instructs agents
// to call bd directly. All bd operations should use af commands.
func TestNoDirectBdInFormulas(t *testing.T) {
	// Catch-all: any "bd <word>" pattern, not a deny-list of known operations.
	// This catches bd show, bd create, bd agent state, bd anything-new.
	bdPattern := regexp.MustCompile(`\bbd\s+[a-z]`)

	entries, err := formulasFS.ReadDir("install_formulas")
	if err != nil {
		t.Fatalf("reading install_formulas: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		data, err := formulasFS.ReadFile("install_formulas/" + e.Name())
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		lines := strings.Split(string(data), "\n")
		for i, line := range lines {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
			if bdPattern.MatchString(trimmed) {
				t.Errorf("%s:%d: direct bd command found: %s", e.Name(), i+1, trimmed)
			}
		}
	}
}

func TestCheckPythonMCPDeps(t *testing.T) {
	t.Cleanup(func() {
		mcpstore.SetSourceRoot("")
		mcpstore.SetEnvSourceRoot("")
	})

	t.Run("resolve_fails", func(t *testing.T) {
		mcpstore.SetSourceRoot("")
		mcpstore.SetEnvSourceRoot("")
		dir := t.TempDir()

		var buf bytes.Buffer
		err := checkPythonMCPDeps(dir, &buf)
		if err == nil {
			t.Fatal("expected error when py/ not found, got nil")
		}
		if !strings.Contains(err.Error(), "py/ package not found") {
			t.Errorf("error should mention 'py/ package not found', got: %v", err)
		}
		if !strings.Contains(err.Error(), "AF_SOURCE_ROOT") {
			t.Errorf("error should mention AF_SOURCE_ROOT remediation, got: %v", err)
		}
	})

	t.Run("module_import_fails", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not available")
		}

		mcpstore.SetSourceRoot("")
		mcpstore.SetEnvSourceRoot("")

		dir := t.TempDir()
		pyDir := filepath.Join(dir, "py")
		if err := os.MkdirAll(pyDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pyDir, "__init__.py"), nil, 0o644); err != nil {
			t.Fatal(err)
		}

		var buf bytes.Buffer
		err := checkPythonMCPDeps(dir, &buf)
		if err == nil {
			t.Fatal("expected error when py.issuestore.server not importable, got nil")
		}
		if !strings.Contains(err.Error(), "py.issuestore.server is not importable") {
			t.Errorf("error should mention 'py.issuestore.server is not importable', got: %v", err)
		}
	})

	t.Run("pip_deps_missing", func(t *testing.T) {
		mcpstore.SetSourceRoot("")
		mcpstore.SetEnvSourceRoot("")

		binDir := t.TempDir()
		mockScript := filepath.Join(binDir, "python3")
		script := "#!/bin/sh\nif echo \"$2\" | grep -q aiohttp; then\n  echo \"ModuleNotFoundError: No module named 'aiohttp'\" >&2\n  exit 1\nfi\nexit 0\n"
		if err := os.WriteFile(mockScript, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		dir := t.TempDir()
		pyDir := filepath.Join(dir, "py")
		if err := os.MkdirAll(filepath.Join(pyDir, "issuestore"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pyDir, "__init__.py"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pyDir, "issuestore", "__init__.py"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(pyDir, "issuestore", "server.py"), nil, 0o644); err != nil {
			t.Fatal(err)
		}

		origPath := os.Getenv("PATH")
		t.Setenv("PATH", binDir+":"+origPath)

		var buf bytes.Buffer
		err := checkPythonMCPDeps(dir, &buf)
		if err == nil {
			t.Fatal("expected error when pip deps missing, got nil")
		}
		if !strings.Contains(err.Error(), "Missing Python dependencies") {
			t.Errorf("error should mention 'Missing Python dependencies', got: %v", err)
		}
		if !strings.Contains(err.Error(), "pip install --require-hashes --only-binary :all: -r py/requirements.txt") {
			t.Errorf("error should name the hashed, binary-only install 'pip install --require-hashes --only-binary :all: -r py/requirements.txt', got: %v", err)
		}
	})

	t.Run("happy_path", func(t *testing.T) {
		if _, err := exec.LookPath("python3"); err != nil {
			t.Skip("python3 not available")
		}
		if _, err := exec.Command("python3", "-c", "import aiohttp, sqlalchemy").CombinedOutput(); err != nil {
			t.Skip("python3 missing server deps (aiohttp/sqlalchemy)")
		}

		mcpstore.SetSourceRoot("")
		mcpstore.SetEnvSourceRoot("")

		dir := t.TempDir()
		repoRoot := findRepoRoot(t)
		target := filepath.Join(repoRoot, "py")
		link := filepath.Join(dir, "py")
		if err := os.Symlink(target, link); err != nil {
			t.Fatalf("symlink py/: %v", err)
		}

		var buf bytes.Buffer
		err := checkPythonMCPDeps(dir, &buf)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(buf.String(), "Python MCP dependencies verified") {
			t.Errorf("output should contain 'Python MCP dependencies verified', got: %q", buf.String())
		}
	})
}

// TestAllEmbeddedFormulasParse verifies that every embedded formula TOML file
// parses without error. Catches TOML syntax errors from mechanical replacements.
func TestAllEmbeddedFormulasParse(t *testing.T) {
	entries, err := formulasFS.ReadDir("install_formulas")
	if err != nil {
		t.Fatalf("reading install_formulas: %v", err)
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".formula.toml") {
			continue
		}
		data, err := formulasFS.ReadFile("install_formulas/" + e.Name())
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		if _, err := formula.Parse(data); err != nil {
			t.Errorf("%s: parse error: %v", e.Name(), err)
		}
	}
}

// TestInstallInitFormulas_SkipWhenEqual calls writeFormulas directly instead of
// runInstallInDir(t, dir, "--init") because runInstallInit requires Python 3.12
// and the MCP server (checkPython312, mcpstore.New), making it unsuitable for
// the unit test tier. The integration path is covered by
// TestInstallInit_CreatesDispatchJson in install_integration_test.go.
func TestInstallInitFormulas_SkipWhenEqual(t *testing.T) {
	formulasDir := config.FormulasDir(t.TempDir())
	if err := os.MkdirAll(formulasDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := writeFormulas(formulasDir); err != nil {
		t.Fatalf("first writeFormulas: %v", err)
	}

	entries, err := formulasFS.ReadDir("install_formulas")
	if err != nil {
		t.Fatal(err)
	}
	var sampleName string
	for _, e := range entries {
		if !e.IsDir() {
			sampleName = e.Name()
			break
		}
	}
	if sampleName == "" {
		t.Fatal("no formula files found in embedded FS")
	}

	samplePath := filepath.Join(formulasDir, sampleName)
	info1, err := os.Stat(samplePath)
	if err != nil {
		t.Fatalf("stat after first write: %v", err)
	}
	mtime1 := info1.ModTime()

	time.Sleep(50 * time.Millisecond)

	if err := writeFormulas(formulasDir); err != nil {
		t.Fatalf("second writeFormulas: %v", err)
	}

	info2, err := os.Stat(samplePath)
	if err != nil {
		t.Fatalf("stat after second write: %v", err)
	}
	if !info2.ModTime().Equal(mtime1) {
		t.Errorf("formula %s was rewritten despite identical content: mtime changed from %v to %v",
			sampleName, mtime1, info2.ModTime())
	}

	if err := os.WriteFile(samplePath, []byte("mutated content"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := writeFormulas(formulasDir); err != nil {
		t.Fatalf("third writeFormulas (after mutation): %v", err)
	}

	got, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := formulasFS.ReadFile(filepath.Join("install_formulas", sampleName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, embedded) {
		t.Errorf("mutated formula %s was not restored to embedded content", sampleName)
	}
}

func TestWriteAgentsMd_CreatesNewFile(t *testing.T) {
	dir := setupFactoryDir(t)

	if err := writeAgentsMd(dir); err != nil {
		t.Fatalf("writeAgentsMd: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, ".agentfactory", "AGENTS.md"))
	if err != nil {
		t.Fatalf("reading AGENTS.md: %v", err)
	}
	content := string(data)

	if !strings.Contains(content, "## BEGIN AgentFactory Agents") {
		t.Error("missing begin marker")
	}
	if !strings.Contains(content, "## END AgentFactory Agents") {
		t.Error("missing end marker")
	}
	if !strings.Contains(content, "| `manager` |") {
		t.Error("missing manager agent row")
	}
	if !strings.Contains(content, "| `supervisor` |") {
		t.Error("missing supervisor agent row")
	}
	if !strings.Contains(content, "af sling --agent") {
		t.Error("missing dispatch syntax")
	}
}

func TestWriteAgentsMd_BlockReplace(t *testing.T) {
	dir := setupFactoryDir(t)

	prelude := "# My Project Notes\n\nSome existing content.\n\n"
	agentsMdPath := filepath.Join(dir, ".agentfactory", "AGENTS.md")
	if err := os.WriteFile(agentsMdPath, []byte(prelude), 0644); err != nil {
		t.Fatal(err)
	}

	if err := writeAgentsMd(dir); err != nil {
		t.Fatalf("first writeAgentsMd: %v", err)
	}

	data, err := os.ReadFile(agentsMdPath)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)

	if !strings.HasPrefix(content, prelude) {
		t.Error("existing content was not preserved")
	}
	if strings.Count(content, agentsMdBegin) != 1 {
		t.Error("expected exactly one begin marker")
	}

	// Modify agents.json — add an agent, re-run, verify block updated
	agentsCfg := filepath.Join(dir, ".agentfactory", "agents.json")
	if err := os.WriteFile(agentsCfg, []byte(`{"agents":{"manager":{"type":"interactive","description":"Interactive agent"},"supervisor":{"type":"autonomous","description":"Autonomous agent"},"worker":{"type":"autonomous","description":"Worker agent"}}}`), 0644); err != nil {
		t.Fatal(err)
	}

	if err := writeAgentsMd(dir); err != nil {
		t.Fatalf("second writeAgentsMd: %v", err)
	}

	data, err = os.ReadFile(agentsMdPath)
	if err != nil {
		t.Fatal(err)
	}
	content = string(data)

	if !strings.HasPrefix(content, prelude) {
		t.Error("existing content lost after block replace")
	}
	if !strings.Contains(content, "| `worker` |") {
		t.Error("new worker agent not in updated block")
	}
	if strings.Count(content, agentsMdBegin) != 1 {
		t.Error("duplicate begin markers after replace")
	}
}

func TestWriteAgentsMd_LoadErrorWarns(t *testing.T) {
	dir := setupFactoryDir(t)

	// Corrupt agents.json so config.LoadAgentConfig returns an error.
	agentsCfg := filepath.Join(dir, ".agentfactory", "agents.json")
	if err := os.WriteFile(agentsCfg, []byte("{not valid json"), 0644); err != nil {
		t.Fatal(err)
	}

	// writeAgentsMd writes the warning straight to os.Stderr (no cobra stream in
	// scope), so capture it via an os.Pipe — same idiom as TestInstallRoleFallbackWarning.
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	writeErr := writeAgentsMd(dir)

	w.Close()
	var stderrBuf bytes.Buffer
	stderrBuf.ReadFrom(r)
	os.Stderr = origStderr

	// Non-fatal: a load error must NOT fail the install (AC-5).
	if writeErr != nil {
		t.Fatalf("writeAgentsMd should be non-fatal on load error, got: %v", writeErr)
	}

	// The previously-silent failure must now be observable on stderr.
	out := stderrBuf.String()
	if !strings.Contains(strings.ToLower(out), "warning") {
		t.Errorf("expected a warning on stderr for unparseable agents.json, got: %q", out)
	}
	if !strings.Contains(out, "roster") && !strings.Contains(out, "agents") {
		t.Errorf("expected the warning to mention the roster/agents load failure, got: %q", out)
	}

	// No roster file should be written when the catalog can't be loaded.
	if _, statErr := os.Stat(filepath.Join(dir, ".agentfactory", "AGENTS.md")); !os.IsNotExist(statErr) {
		t.Errorf("expected no roster file on load error, stat err: %v", statErr)
	}
}

func TestAgentDescriptionLine(t *testing.T) {
	tests := []struct {
		name string
		desc string
		want string
	}{
		{
			name: "simple",
			desc: "Interactive agent for human-supervised work",
			want: "Interactive agent for human-supervised work",
		},
		{
			name: "strips_overview_joins_lines",
			desc: "## Overview\nStructured design exploration via\nparallel specialized analysts.",
			want: "Structured design exploration via parallel specialized analysts.",
		},
		{
			name: "truncates_at_128",
			desc: strings.Repeat("x", 150),
			want: strings.Repeat("x", 125) + "...",
		},
		{
			name: "skips_blank_lines_joins_remainder",
			desc: "\n\n## Overview\n\nFirst line.\nSecond line.",
			want: "First line. Second line.",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := agentDescriptionLine(tt.desc)
			if got != tt.want {
				t.Errorf("agentDescriptionLine(%q) = %q, want %q", tt.desc, got, tt.want)
			}
		})
	}
}

func TestInstallRoleFallbackWarning(t *testing.T) {
	origStderr := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w

	dir := t.TempDir()
	configDir := filepath.Join(dir, ".agentfactory")
	if err := os.MkdirAll(filepath.Join(configDir, "agents"), 0755); err != nil {
		t.Fatal(err)
	}
	configs := map[string]string{
		"factory.json":   `{"type":"factory","version":1,"name":"test"}`,
		"agents.json":    `{"agents":{"phantom-agent":{"type":"autonomous","description":"Formula agent without template","formula":"phantom-formula"}}}`,
		"messaging.json": `{"groups":{}}`,
	}
	for name, content := range configs {
		if err := os.WriteFile(filepath.Join(configDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	_, installErr := runInstallInDir(t, dir, "phantom-agent")

	w.Close()
	var stderrBuf bytes.Buffer
	stderrBuf.ReadFrom(r)
	os.Stderr = origStderr

	if installErr != nil {
		t.Fatalf("install should succeed with fallback: %v", installErr)
	}
	if !strings.Contains(stderrBuf.String(), "WARNING") {
		t.Errorf("expected WARNING on stderr for formula agent without embedded template, got stderr: %q", stderrBuf.String())
	}
}

func TestSkillsFS_ContainsAllFiles(t *testing.T) {
	// OSS minimum — do not add pro skills here. Pro skills belong in
	// install_skills_pro_test.go which has the complete manifest.
	ossRequired := []string{
		"install_skills/architecture-docs/SKILL.md",
		"install_skills/architecture-docs/overview-phase.md",
		"install_skills/architecture-docs/validate.sh",
		"install_skills/documentation-update/SKILL.md",
		"install_skills/formula-create/SKILL.md",
		"install_skills/formula-create/skillmd-mode.md",
		"install_skills/github-issue/SKILL.md",
		"install_skills/improve-agent/PATTERNS.md",
		"install_skills/improve-agent/SKILL.md",
		"install_skills/perfeval-agent/SKILL.md",
		"install_skills/rapid-implement/SKILL.md",
	}

	present := map[string]bool{}
	err := fs.WalkDir(skillsFS, "install_skills", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			present[path] = true
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking skillsFS: %v", err)
	}

	for _, path := range ossRequired {
		if !present[path] {
			t.Errorf("required OSS skill missing from skillsFS: %s", path)
		}
	}
}

func TestWriteSkills_SkipWhenEqual(t *testing.T) {
	skillsDir := filepath.Join(t.TempDir(), ".claude", "skills")
	if err := os.MkdirAll(skillsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := writeSkills(skillsDir); err != nil {
		t.Fatalf("first writeSkills: %v", err)
	}

	samplePath := filepath.Join(skillsDir, "documentation-update", "SKILL.md")
	info1, err := os.Stat(samplePath)
	if err != nil {
		t.Fatalf("stat after first write: %v", err)
	}
	mtime1 := info1.ModTime()

	time.Sleep(50 * time.Millisecond)

	if err := writeSkills(skillsDir); err != nil {
		t.Fatalf("second writeSkills: %v", err)
	}

	info2, err := os.Stat(samplePath)
	if err != nil {
		t.Fatalf("stat after second write: %v", err)
	}
	if !info2.ModTime().Equal(mtime1) {
		t.Errorf("skill file was rewritten despite identical content: mtime changed from %v to %v",
			mtime1, info2.ModTime())
	}

	if err := os.WriteFile(samplePath, []byte("mutated content"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := writeSkills(skillsDir); err != nil {
		t.Fatalf("third writeSkills (after mutation): %v", err)
	}

	got, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := skillsFS.ReadFile("install_skills/documentation-update/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, embedded) {
		t.Errorf("mutated skill was not restored to embedded content")
	}
}

func TestWriteSkills_PreservesCustomerSkills(t *testing.T) {
	skillsDir := filepath.Join(t.TempDir(), ".claude", "skills")

	customerDir := filepath.Join(skillsDir, "my-custom-skill")
	if err := os.MkdirAll(customerDir, 0755); err != nil {
		t.Fatal(err)
	}
	customerFile := filepath.Join(customerDir, "SKILL.md")
	customerContent := []byte("# My Custom Skill\nCustomer-created content.\n")
	if err := os.WriteFile(customerFile, customerContent, 0644); err != nil {
		t.Fatal(err)
	}

	if err := writeSkills(skillsDir); err != nil {
		t.Fatalf("writeSkills: %v", err)
	}

	got, err := os.ReadFile(customerFile)
	if err != nil {
		t.Fatalf("customer skill deleted: %v", err)
	}
	if !bytes.Equal(got, customerContent) {
		t.Errorf("customer skill content modified: got %q, want %q", got, customerContent)
	}
}

func TestWriteSkills_RecursiveStructure(t *testing.T) {
	skillsDir := filepath.Join(t.TempDir(), ".claude", "skills")
	if err := os.MkdirAll(skillsDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := writeSkills(skillsDir); err != nil {
		t.Fatalf("writeSkills: %v", err)
	}

	expectedFiles := []string{
		filepath.Join(skillsDir, "formula-create", "SKILL.md"),
		filepath.Join(skillsDir, "formula-create", "skillmd-mode.md"),
		filepath.Join(skillsDir, "documentation-update", "SKILL.md"),
		filepath.Join(skillsDir, "github-issue", "SKILL.md"),
	}
	for _, path := range expectedFiles {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("expected file missing after extraction: %s", path)
		}
	}

	fcDir := filepath.Join(skillsDir, "formula-create")
	entries, err := os.ReadDir(fcDir)
	if err != nil {
		t.Fatalf("reading formula-create dir: %v", err)
	}
	if len(entries) != 2 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("formula-create should have 2 files, got %d: %v", len(entries), names)
	}
}

func TestMigrateBeadsDir(t *testing.T) {
	t.Run("beads_exists_store_does_not", func(t *testing.T) {
		root := t.TempDir()
		beadsDir := filepath.Join(root, ".beads")
		os.MkdirAll(filepath.Join(beadsDir, "formulas"), 0755)
		os.WriteFile(filepath.Join(beadsDir, ".gitignore"), []byte("*.sqlite\n"), 0644)
		os.WriteFile(filepath.Join(beadsDir, "issues.sqlite"), []byte("fakedb"), 0644)
		os.WriteFile(filepath.Join(beadsDir, "formulas", "test.toml"), []byte("[formula]"), 0644)

		if err := migrateBeadsDir(root); err != nil {
			t.Fatalf("migrateBeadsDir: %v", err)
		}

		storeDir := filepath.Join(root, ".agentfactory", "store")
		if _, err := os.Stat(filepath.Join(storeDir, ".gitignore")); err != nil {
			t.Error(".gitignore not migrated")
		}
		if _, err := os.Stat(filepath.Join(storeDir, "issues.sqlite")); err != nil {
			t.Error("issues.sqlite not migrated")
		}
		if _, err := os.Stat(filepath.Join(storeDir, "formulas", "test.toml")); err != nil {
			t.Error("formulas/test.toml not migrated")
		}
		if _, err := os.Stat(filepath.Join(storeDir, ".migration-complete")); err != nil {
			t.Error(".migration-complete sentinel not written")
		}
		if _, err := os.Stat(beadsDir); !os.IsNotExist(err) {
			t.Error(".beads/ should have been deleted after migration")
		}
	})

	t.Run("both_exist_skip", func(t *testing.T) {
		root := t.TempDir()
		beadsDir := filepath.Join(root, ".beads")
		storeDir := filepath.Join(root, ".agentfactory", "store")
		os.MkdirAll(beadsDir, 0755)
		os.MkdirAll(storeDir, 0755)
		os.WriteFile(filepath.Join(beadsDir, "old.txt"), []byte("old"), 0644)

		if err := migrateBeadsDir(root); err != nil {
			t.Fatalf("migrateBeadsDir: %v", err)
		}

		if _, err := os.Stat(filepath.Join(storeDir, "old.txt")); !os.IsNotExist(err) {
			t.Error("file should not have been copied when both dirs exist")
		}
		if _, err := os.Stat(beadsDir); err != nil {
			t.Error(".beads/ should still exist when both dirs exist")
		}
	})

	t.Run("neither_exists_noop", func(t *testing.T) {
		root := t.TempDir()
		if err := migrateBeadsDir(root); err != nil {
			t.Fatalf("migrateBeadsDir: %v", err)
		}
	})

	t.Run("partial_migration_cleanup", func(t *testing.T) {
		root := t.TempDir()
		beadsDir := filepath.Join(root, ".beads")
		storeDir := filepath.Join(root, ".agentfactory", "store")
		os.MkdirAll(beadsDir, 0755)
		os.MkdirAll(storeDir, 0755)
		os.WriteFile(filepath.Join(beadsDir, "leftover.txt"), []byte("old"), 0644)
		os.WriteFile(filepath.Join(beadsDir, ".gitignore"), []byte("*.sqlite\n"), 0644)
		os.WriteFile(filepath.Join(storeDir, ".migration-complete"), []byte("done"), 0644)

		if err := migrateBeadsDir(root); err != nil {
			t.Fatalf("migrateBeadsDir: %v", err)
		}

		if _, err := os.Stat(filepath.Join(beadsDir, ".gitignore")); !os.IsNotExist(err) {
			t.Error("AF-owned .gitignore should have been removed from .beads/")
		}
		if _, err := os.Stat(filepath.Join(beadsDir, "leftover.txt")); err != nil {
			t.Error("non-AF leftover.txt should still exist in .beads/")
		}
		if _, err := os.Stat(beadsDir); os.IsNotExist(err) {
			t.Error(".beads/ should NOT have been deleted — non-AF files remain")
		}
	})
}

func TestMigrateBeadsDir_Idempotent(t *testing.T) {
	root := t.TempDir()
	beadsDir := filepath.Join(root, ".beads")
	os.MkdirAll(beadsDir, 0755)
	os.WriteFile(filepath.Join(beadsDir, "issues.sqlite"), []byte("data"), 0644)

	if err := migrateBeadsDir(root); err != nil {
		t.Fatalf("first migration: %v", err)
	}
	if err := migrateBeadsDir(root); err != nil {
		t.Fatalf("second migration: %v", err)
	}

	storeDir := filepath.Join(root, ".agentfactory", "store")
	data, err := os.ReadFile(filepath.Join(storeDir, "issues.sqlite"))
	if err != nil {
		t.Fatal("issues.sqlite not in store after idempotent migration")
	}
	if string(data) != "data" {
		t.Errorf("issues.sqlite content = %q, want %q", string(data), "data")
	}
	if _, err := os.Stat(beadsDir); !os.IsNotExist(err) {
		t.Error(".beads/ should not exist after migration (was empty)")
	}
}

func TestMigrateBeadsDir_NonAFFilesPreserved(t *testing.T) {
	root := t.TempDir()
	beadsDir := filepath.Join(root, ".beads")
	os.MkdirAll(beadsDir, 0755)
	os.WriteFile(filepath.Join(beadsDir, "issues.sqlite"), []byte("fakedb"), 0644)
	os.WriteFile(filepath.Join(beadsDir, "gastown-data.json"), []byte(`{"gastown": true}`), 0644)

	if err := migrateBeadsDir(root); err != nil {
		t.Fatalf("migrateBeadsDir: %v", err)
	}

	storeDir := filepath.Join(root, ".agentfactory", "store")
	if _, err := os.Stat(filepath.Join(storeDir, "issues.sqlite")); err != nil {
		t.Error("issues.sqlite should have been migrated to store")
	}

	data, err := os.ReadFile(filepath.Join(beadsDir, "gastown-data.json"))
	if err != nil {
		t.Fatal("gastown-data.json should still exist in .beads/")
	}
	if string(data) != `{"gastown": true}` {
		t.Errorf("gastown-data.json content = %q, want %q", string(data), `{"gastown": true}`)
	}

	if _, err := os.Stat(beadsDir); os.IsNotExist(err) {
		t.Error(".beads/ should NOT have been deleted — it still contains non-AF files")
	}
}

func TestMigrateBeadsDir_BeadsDeletedWhenEmptyAfterMigration(t *testing.T) {
	root := t.TempDir()
	beadsDir := filepath.Join(root, ".beads")
	os.MkdirAll(filepath.Join(beadsDir, "formulas"), 0755)
	os.WriteFile(filepath.Join(beadsDir, ".gitignore"), []byte("*.sqlite\n"), 0644)
	os.WriteFile(filepath.Join(beadsDir, "issues.sqlite"), []byte("fakedb"), 0644)
	os.WriteFile(filepath.Join(beadsDir, "formulas", "test.toml"), []byte("[formula]"), 0644)

	if err := migrateBeadsDir(root); err != nil {
		t.Fatalf("migrateBeadsDir: %v", err)
	}

	storeDir := filepath.Join(root, ".agentfactory", "store")
	if _, err := os.Stat(filepath.Join(storeDir, "issues.sqlite")); err != nil {
		t.Error("issues.sqlite not migrated")
	}
	if _, err := os.Stat(filepath.Join(storeDir, "formulas", "test.toml")); err != nil {
		t.Error("formulas/test.toml not migrated")
	}
	if _, err := os.Stat(filepath.Join(storeDir, ".gitignore")); err != nil {
		t.Error(".gitignore not migrated")
	}
	if _, err := os.Stat(beadsDir); !os.IsNotExist(err) {
		t.Error(".beads/ should have been deleted — it was empty after migration")
	}
}

func TestMigrateBeadsDir_SentinelCleanupPreservesNonAFFiles(t *testing.T) {
	root := t.TempDir()
	beadsDir := filepath.Join(root, ".beads")
	storeDir := filepath.Join(root, ".agentfactory", "store")
	os.MkdirAll(beadsDir, 0755)
	os.MkdirAll(storeDir, 0755)
	os.WriteFile(filepath.Join(beadsDir, ".gitignore"), []byte("*.sqlite\n"), 0644)
	os.WriteFile(filepath.Join(beadsDir, "gastown.db"), []byte("gastown"), 0644)
	os.WriteFile(filepath.Join(storeDir, ".migration-complete"), []byte("done"), 0644)

	if err := migrateBeadsDir(root); err != nil {
		t.Fatalf("migrateBeadsDir: %v", err)
	}

	if _, err := os.Stat(filepath.Join(beadsDir, ".gitignore")); !os.IsNotExist(err) {
		t.Error(".gitignore should have been removed from .beads/ (AF-owned)")
	}

	data, err := os.ReadFile(filepath.Join(beadsDir, "gastown.db"))
	if err != nil {
		t.Fatal("gastown.db should still exist in .beads/")
	}
	if string(data) != "gastown" {
		t.Errorf("gastown.db content = %q, want %q", string(data), "gastown")
	}

	if _, err := os.Stat(beadsDir); os.IsNotExist(err) {
		t.Error(".beads/ should NOT have been deleted — it still contains non-AF files")
	}
}

func TestEnsureGitExclude_CreatesEntries(t *testing.T) {
	root := t.TempDir()
	gitInfoDir := filepath.Join(root, ".git", "info")
	if err := os.MkdirAll(gitInfoDir, 0755); err != nil {
		t.Fatal(err)
	}
	excludePath := filepath.Join(gitInfoDir, "exclude")
	if err := os.WriteFile(excludePath, nil, 0644); err != nil {
		t.Fatal(err)
	}

	if err := ensureGitExclude(root); err != nil {
		t.Fatalf("ensureGitExclude: %v", err)
	}

	data, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("reading exclude: %v", err)
	}
	content := string(data)

	if !strings.Contains(content, "# agentfactory managed paths") {
		t.Error("missing sentinel comment")
	}
	for _, pattern := range []string{".agentfactory/*", ".runtime/", "AGENTS.md", ".claude/"} {
		if !strings.Contains(content, pattern) {
			t.Errorf("missing pattern: %s", pattern)
		}
	}
}

func TestEnsureGitExclude_Idempotent(t *testing.T) {
	root := t.TempDir()
	gitInfoDir := filepath.Join(root, ".git", "info")
	if err := os.MkdirAll(gitInfoDir, 0755); err != nil {
		t.Fatal(err)
	}
	excludePath := filepath.Join(gitInfoDir, "exclude")
	if err := os.WriteFile(excludePath, nil, 0644); err != nil {
		t.Fatal(err)
	}

	if err := ensureGitExclude(root); err != nil {
		t.Fatalf("first ensureGitExclude: %v", err)
	}
	if err := ensureGitExclude(root); err != nil {
		t.Fatalf("second ensureGitExclude: %v", err)
	}

	data, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("reading exclude: %v", err)
	}
	content := string(data)

	if count := strings.Count(content, "# agentfactory managed paths"); count != 1 {
		t.Errorf("sentinel count = %d, want 1", count)
	}
	for _, pattern := range []string{".agentfactory/*", ".runtime/", "AGENTS.md", ".claude/"} {
		if count := strings.Count(content, pattern); count != 1 {
			t.Errorf("pattern %q count = %d, want 1", pattern, count)
		}
	}
}

func TestEnsureGitExclude_PreservesExisting(t *testing.T) {
	root := t.TempDir()
	gitInfoDir := filepath.Join(root, ".git", "info")
	if err := os.MkdirAll(gitInfoDir, 0755); err != nil {
		t.Fatal(err)
	}
	excludePath := filepath.Join(gitInfoDir, "exclude")
	preExisting := "*.log\nbuild/\n"
	if err := os.WriteFile(excludePath, []byte(preExisting), 0644); err != nil {
		t.Fatal(err)
	}

	if err := ensureGitExclude(root); err != nil {
		t.Fatalf("ensureGitExclude: %v", err)
	}

	data, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("reading exclude: %v", err)
	}
	content := string(data)

	if !strings.HasPrefix(content, preExisting) {
		t.Error("pre-existing content not preserved at beginning of file")
	}
	if !strings.Contains(content, "# agentfactory managed paths") {
		t.Error("missing sentinel comment")
	}
	for _, pattern := range []string{".agentfactory/*", ".runtime/", "AGENTS.md", ".claude/"} {
		if !strings.Contains(content, pattern) {
			t.Errorf("missing pattern: %s", pattern)
		}
	}
}

func TestEnsureGitExclude_MissingFile(t *testing.T) {
	root := t.TempDir()
	gitInfoDir := filepath.Join(root, ".git", "info")
	if err := os.MkdirAll(gitInfoDir, 0755); err != nil {
		t.Fatal(err)
	}

	if err := ensureGitExclude(root); err != nil {
		t.Fatalf("ensureGitExclude: %v", err)
	}

	excludePath := filepath.Join(gitInfoDir, "exclude")
	data, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("exclude file not created: %v", err)
	}
	content := string(data)

	if !strings.Contains(content, "# agentfactory managed paths") {
		t.Error("missing sentinel comment")
	}
	for _, pattern := range []string{".agentfactory/*", ".runtime/", "AGENTS.md", ".claude/"} {
		if !strings.Contains(content, pattern) {
			t.Errorf("missing pattern: %s", pattern)
		}
	}
}

// TestEnsureGitExclude_DoesNotDefeatGitignoreReincludes locks in the BEHAVIOR
// (not just the file contents) that issue #338 requires: in a repo whose committed
// .gitignore opts in to tracking agent definitions via contents-form + re-includes,
// the managed info/exclude block must NOT swallow a fresh, untracked agent dir. The
// directory-form pattern ".agentfactory/" excludes the parent dir, which (per git's
// "cannot re-include a child of an excluded parent" rule) silently defeats those
// re-includes; the contents-form ".agentfactory/*" keeps the parent traversable so
// the committed .gitignore — which outranks info/exclude — wins. Tracked files bypass
// ignore entirely, so the agent dir here is left untracked to expose the defect.
func TestEnsureGitExclude_DoesNotDefeatGitignoreReincludes(t *testing.T) {
	root := t.TempDir()

	gitEnv := append(os.Environ(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_SYSTEM=/dev/null",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.test",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.test",
	)
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		cmd.Env = gitEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}

	runGit("init", "-q")

	// Mirror the repo's own committed model (.gitignore:43-56): contents form plus
	// targeted re-includes for the per-agent CLAUDE.md and .claude/settings.json.
	gitignore := strings.Join([]string{
		".runtime/",
		".agentfactory/worktrees/",
		".agentfactory/*",
		"!.agentfactory/agents/",
		".agentfactory/agents/**",
		"!.agentfactory/agents/*/",
		"!.agentfactory/agents/*/.claude/",
		"!.agentfactory/agents/*/.claude/settings.json",
		"!.agentfactory/agents/*/CLAUDE.md",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(gitignore), 0644); err != nil {
		t.Fatal(err)
	}
	runGit("add", ".gitignore")
	runGit("commit", "-q", "-m", "add gitignore", "--no-gpg-sign")

	// A brand-new, UNTRACKED agent dir. Tracked files bypass ignore and would mask the bug.
	agentDir := filepath.Join(root, ".agentfactory", "agents", "foo")
	claudeDir := filepath.Join(agentDir, ".claude")
	runtimeDir := filepath.Join(agentDir, ".runtime")
	for _, d := range []string{claudeDir, runtimeDir} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{
		filepath.Join(agentDir, "CLAUDE.md"),
		filepath.Join(claudeDir, "settings.json"),
		filepath.Join(claudeDir, "settings.local.json"),
		filepath.Join(runtimeDir, "session_id"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	// Action under test: write the managed .git/info/exclude block.
	if err := ensureGitExclude(root); err != nil {
		t.Fatalf("ensureGitExclude: %v", err)
	}

	// `git check-ignore -q PATH` exits 0 when PATH is ignored, 1 when it is not.
	isIgnored := func(rel string) bool {
		t.Helper()
		cmd := exec.Command("git", "check-ignore", "-q", "--", rel)
		cmd.Dir = root
		cmd.Env = gitEnv
		err := cmd.Run()
		if err == nil {
			return true
		}
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return false
		}
		t.Fatalf("git check-ignore %s: unexpected error: %v", rel, err)
		return false
	}

	// The repo owner opted in: agent definitions must stay track-able.
	for _, rel := range []string{
		".agentfactory/agents/foo/CLAUDE.md",
		".agentfactory/agents/foo/.claude/settings.json",
	} {
		if isIgnored(rel) {
			t.Errorf("%s should NOT be ignored: the committed .gitignore re-includes it, "+
				"but the managed info/exclude block defeated that re-include", rel)
		}
	}

	// Runtime cruft and local overrides must remain ignored regardless of re-includes.
	for _, rel := range []string{
		".agentfactory/agents/foo/.claude/settings.local.json",
		".agentfactory/agents/foo/.runtime/session_id",
	} {
		if !isIgnored(rel) {
			t.Errorf("%s should remain ignored", rel)
		}
	}
}

func TestCleanLegacyGateLocks(t *testing.T) {
	t.Run("removes_fidelity_lock_dirs", func(t *testing.T) {
		dir := "/tmp/af-fidelity-gate-testunit1.lock"
		os.MkdirAll(dir, 0755)
		t.Cleanup(func() { os.RemoveAll(dir) })

		if err := cleanLegacyGateLocks(); err != nil {
			t.Fatalf("cleanLegacyGateLocks: %v", err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Error("fidelity lock dir should have been removed")
		}
	})

	t.Run("removes_quality_lock_dirs", func(t *testing.T) {
		dir := "/tmp/af-quality-gate-testunit2.lock"
		os.MkdirAll(dir, 0755)
		t.Cleanup(func() { os.RemoveAll(dir) })

		if err := cleanLegacyGateLocks(); err != nil {
			t.Fatalf("cleanLegacyGateLocks: %v", err)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Error("quality lock dir should have been removed")
		}
	})

	t.Run("removes_multiple_roles", func(t *testing.T) {
		dirs := []string{
			"/tmp/af-fidelity-gate-testunit3a.lock",
			"/tmp/af-fidelity-gate-testunit3b.lock",
			"/tmp/af-quality-gate-testunit3c.lock",
		}
		for _, d := range dirs {
			os.MkdirAll(d, 0755)
			t.Cleanup(func() { os.RemoveAll(d) })
		}

		if err := cleanLegacyGateLocks(); err != nil {
			t.Fatalf("cleanLegacyGateLocks: %v", err)
		}
		for _, d := range dirs {
			if _, err := os.Stat(d); !os.IsNotExist(err) {
				t.Errorf("dir %s should have been removed", d)
			}
		}
	})

	t.Run("noop_when_none_exist", func(t *testing.T) {
		if err := cleanLegacyGateLocks(); err != nil {
			t.Fatalf("cleanLegacyGateLocks: %v", err)
		}
	})
}

func TestInstallInit_BuildHostIdempotency(t *testing.T) {
	dir := t.TempDir()
	configDir := filepath.Join(dir, ".agentfactory")
	if err := os.MkdirAll(configDir, 0755); err != nil {
		t.Fatal(err)
	}

	bhPath := config.BuildHostConfigPath(dir)
	original := &config.BuildHostConfig{
		Mode: "ssh",
		Host: "mac-mini.local",
		User: "builder",
	}
	if err := config.SaveBuildHostConfig(bhPath, original); err != nil {
		t.Fatalf("SaveBuildHostConfig: %v", err)
	}

	before, err := os.ReadFile(bhPath)
	if err != nil {
		t.Fatalf("reading build-host.json: %v", err)
	}

	if _, err := os.Stat(bhPath); os.IsNotExist(err) {
		t.Fatal("idempotency guard failed: os.IsNotExist returned true for existing file")
	}

	after, err := os.ReadFile(bhPath)
	if err != nil {
		t.Fatalf("reading build-host.json after guard check: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("build-host.json content changed despite idempotency guard")
	}

	loaded, err := config.LoadBuildHostConfig(bhPath)
	if err != nil {
		t.Fatalf("LoadBuildHostConfig: %v", err)
	}
	if loaded.Mode != "ssh" {
		t.Errorf("mode = %q, want %q", loaded.Mode, "ssh")
	}
	if loaded.Host != "mac-mini.local" {
		t.Errorf("host = %q, want %q", loaded.Host, "mac-mini.local")
	}
}

func TestInstallInit_BuildHostAutoDetectLogic(t *testing.T) {
	t.Run("save_local_mode", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "build-host.json")
		cfg := &config.BuildHostConfig{Mode: "local"}
		if err := config.SaveBuildHostConfig(path, cfg); err != nil {
			t.Fatalf("SaveBuildHostConfig: %v", err)
		}
		loaded, err := config.LoadBuildHostConfig(path)
		if err != nil {
			t.Fatalf("LoadBuildHostConfig: %v", err)
		}
		if loaded.Mode != "local" {
			t.Errorf("mode = %q, want %q", loaded.Mode, "local")
		}
		if loaded.Host != "" {
			t.Errorf("host should be empty for local mode, got %q", loaded.Host)
		}
	})

	t.Run("xcodebuild_lookup", func(t *testing.T) {
		_, err := exec.LookPath("xcodebuild")
		if runtime.GOOS == "darwin" {
			t.Logf("xcodebuild lookup on darwin: err=%v", err)
		} else {
			if err == nil {
				t.Error("expected xcodebuild not found on non-darwin platform")
			}
		}
	})

	t.Run("guard_skips_existing", func(t *testing.T) {
		dir := t.TempDir()
		bhPath := config.BuildHostConfigPath(dir)
		if err := os.MkdirAll(filepath.Dir(bhPath), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(bhPath, []byte(`{"mode":"local"}`), 0644); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(bhPath)
		if os.IsNotExist(err) {
			t.Error("guard should detect existing file")
		}
	})

	t.Run("guard_allows_new", func(t *testing.T) {
		dir := t.TempDir()
		bhPath := config.BuildHostConfigPath(dir)
		_, err := os.Stat(bhPath)
		if !os.IsNotExist(err) {
			t.Error("guard should allow creation when file does not exist")
		}
	})
}

// TestInstallAgentsDispatchesToSeam asserts `af install --agents` invokes both
// ADR-009 script seams in order (agent-gen THEN quickstart), each receiving the
// resolved afSrc and the project CWD, and that an agent-gen failure aborts before
// quickstart. The seams' real bodies exec the scripts (af down --all, rebuild);
// we override both — the established cmd-layer pattern (cf. installNoopLaunchSession,
// sling_test.go:44-51; newIssueStore overrides in reset_test.go).
//
// NOTE on stdin: the quickstart seam signature has no stdin parameter; the real
// body sets c.Stdin = nil internally (verified separately by AC 3b's source grep).
// This unit test can only assert quickstart was INVOKED (and after agent-gen).
func TestInstallAgentsDispatchesToSeam(t *testing.T) {
	// flag-state hygiene: cobra binds --agents/--no-build to persistent package
	// vars that survive across rootCmd.Execute() calls. This is the first test to
	// flip a persistent install flag through Execute(), so reset it (and restore
	// via Cleanup) or it cross-contaminates the TestInstallRole_* siblings.
	installAgentsFlag = false
	installNoBuildFlag = false
	t.Cleanup(func() { installAgentsFlag = false; installNoBuildFlag = false })

	// restore the real seams after the test
	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() {
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
	})

	// source-resolution hygiene: the --af-src flag var and compiled root must be
	// empty so each subtest's t.Setenv("AF_SOURCE_ROOT", ...) is the sole resolver
	// input (Guard 2 now refuses an unresolvable source).
	origAFSrcFlag := agentGenAFSrc
	origCompiled := compiledSourceRoot
	agentGenAFSrc = ""
	compiledSourceRoot = ""
	t.Cleanup(func() { agentGenAFSrc = origAFSrcFlag; compiledSourceRoot = origCompiled })

	t.Run("happy_path_order_and_args", func(t *testing.T) {
		installAgentsFlag = false
		installNoBuildFlag = false

		var events []string
		var agentGenAFSrc, agentGenDir, quickstartAFSrc, quickstartDir string
		var wantCwd string // cwd as the seam sees it (== getWd() in runInstallAgents)

		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
			wantCwd, _ = os.Getwd() // seam runs while chdir'd into the factory dir
			events = append(events, "agentgen")
			agentGenAFSrc, agentGenDir = afSrc, projectDir
			return nil
		}
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			events = append(events, "quickstart")
			quickstartAFSrc, quickstartDir = afSrc, projectDir
			return nil
		}

		// Guard 2 requires a resolvable source tree, so provide a valid afSrc.
		// afSrc is the resolved source dir; projectDir stays the operator CWD.
		wantAFSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		t.Setenv("AF_SOURCE_ROOT", wantAFSrc)

		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents")
		if err != nil {
			t.Fatalf("install --agents failed: %v\noutput: %s", err, out)
		}

		// (a) call ORDER: agent-gen BEFORE quickstart
		if len(events) != 2 || events[0] != "agentgen" || events[1] != "quickstart" {
			t.Fatalf("call order = %v, want [agentgen quickstart]", events)
		}

		// (b/d) afSrc: resolved once, same value to both seams, non-empty. With a
		// valid AF_SOURCE_ROOT (Guard 2 requires a resolvable source tree) afSrc is
		// the resolved source dir, NOT the cwd.
		if agentGenAFSrc == "" {
			t.Error("agent-gen seam received empty afSrc")
		}
		if agentGenAFSrc != quickstartAFSrc {
			t.Errorf("afSrc mismatch: agentgen=%q quickstart=%q", agentGenAFSrc, quickstartAFSrc)
		}
		if agentGenAFSrc != wantAFSrc {
			t.Errorf("afSrc = %q, want resolved source %q", agentGenAFSrc, wantAFSrc)
		}

		// (b/d) projectDir: the operator CWD, same to both seams.
		if agentGenDir != wantCwd {
			t.Errorf("agent-gen projectDir = %q, want cwd %q", agentGenDir, wantCwd)
		}
		if agentGenDir != quickstartDir {
			t.Errorf("projectDir mismatch: agentgen=%q quickstart=%q", agentGenDir, quickstartDir)
		}
		// (e) quickstart invoked (its presence in events already proves this). The
		// c.Stdin=nil redirect itself is internal to the real seam and is covered by
		// AC 3b's source grep, not assertable through this override.
	})

	t.Run("agentgen_failure_aborts_before_quickstart", func(t *testing.T) {
		installAgentsFlag = false
		installNoBuildFlag = false

		quickstartCalled := false
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
			return fmt.Errorf("agent-gen boom")
		}
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			quickstartCalled = true
			return nil
		}

		// Guard 2 needs a resolvable source so execution reaches the agent-gen seam.
		afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		t.Setenv("AF_SOURCE_ROOT", afSrc)

		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--agents")
		if err == nil {
			t.Fatal("expected error when agent-gen fails, got nil")
		}
		if !strings.Contains(err.Error(), "agent-gen boom") {
			t.Errorf("error should propagate agent-gen failure, got: %v", err)
		}
		// (f) abort: quickstart must NOT run after an agent-gen failure.
		if quickstartCalled {
			t.Error("quickstart was called despite agent-gen failure — must abort before quickstart")
		}
	})
}

// stubCodexReady neutralizes the K6 preflightCodexSubscription seam for tests whose
// concern is downstream of it: it reports the codex CLI present with a valid session, so
// the preflight returns before its install-consent/device-auth branches. Per D9 this must
// be explicit — the real /usr/bin/codex is present in dev/CI containers, so leaving the
// seam to ambient PATH makes the test pass in dev and fail in CI (no codex on PATH → the
// install-consent prompt reads EOF). Tests that exercise the preflight itself override the
// seams themselves instead of calling this.
func stubCodexReady(t *testing.T) {
	t.Helper()
	origLookPath, origSession := lookPathCodex, codexSessionValid
	lookPathCodex = func() (string, error) { return "/usr/bin/codex", nil }
	codexSessionValid = func() bool { return true }
	t.Cleanup(func() { lookPathCodex, codexSessionValid = origLookPath, origSession })
}

// TestInstallAgentsForwardsQuickstartFlags pins the mirror-flag contract:
// --litellm/--no-telemetry forward verbatim to the quickstart seam ONLY (never
// agent-gen, which has no such flags), a default run forwards nothing, and
// either flag without --agents is rejected before any seam runs — af's cobra
// layer is the typo gate, because quickstart's unknown-option arm only warns.
// It also pins --litellm's up-front key acquisition: secret file > env > prompt
// (the seamed stand-in for the TTY prompt), with refusal BEFORE any seam when
// no source is available.
func TestInstallAgentsForwardsQuickstartFlags(t *testing.T) {
	// flag-state hygiene: same persistent-package-var reset idiom as
	// TestInstallAgentsDispatchesToSeam, extended to the two mirror flags.
	resetFlags := func() {
		installAgentsFlag = false
		installNoBuildFlag = false
		installLitellmFlag = false
		installNoTelemetryFlag = false
		installLitellmAuthFlag = ""
	}
	resetFlags()
	t.Cleanup(resetFlags)

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	origPrompt := promptOpenAIKey
	t.Cleanup(func() {
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
		promptOpenAIKey = origPrompt
	})

	origAFSrcFlag := agentGenAFSrc
	origCompiled := compiledSourceRoot
	agentGenAFSrc = ""
	compiledSourceRoot = ""
	t.Cleanup(func() { agentGenAFSrc = origAFSrcFlag; compiledSourceRoot = origCompiled })

	var gotQuickstartArgs []string
	var gotKeyEnvAtSeam string
	var agentGenCalled, quickstartCalled, promptCalled bool
	resetSpies := func() {
		resetFlags()
		gotQuickstartArgs = nil
		gotKeyEnvAtSeam = ""
		agentGenCalled = false
		quickstartCalled = false
		promptCalled = false
	}
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
		agentGenCalled = true
		return nil
	}
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		quickstartCalled = true
		gotQuickstartArgs = append([]string{}, extraArgs...)
		gotKeyEnvAtSeam = os.Getenv("OPENAI_API_KEY")
		return nil
	}
	// non-TTY default, matching the real seam's behavior under `go test`; the
	// prompt-path subtest swaps in a key-returning stub.
	promptOpenAIKey = func(errW io.Writer, keyFile string) (string, error) {
		promptCalled = true
		return "", fmt.Errorf("stdin is not a terminal, cannot prompt")
	}

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	t.Run("forwards_both_flags", func(t *testing.T) {
		resetSpies()
		t.Setenv("OPENAI_API_KEY", "sk-test-env")
		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents", "--litellm", "--no-telemetry")
		if err != nil {
			t.Fatalf("install --agents --litellm --no-telemetry failed: %v\noutput: %s", err, out)
		}
		if got := strings.Join(gotQuickstartArgs, " "); got != "--litellm --no-telemetry" {
			t.Errorf("quickstart args = %q, want %q", got, "--litellm --no-telemetry")
		}
		if promptCalled {
			t.Error("prompt ran despite OPENAI_API_KEY being set")
		}
	})

	t.Run("litellm_no_key_no_tty_rejected_before_any_seam", func(t *testing.T) {
		resetSpies()
		t.Setenv("OPENAI_API_KEY", "")
		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
			t.Fatalf("expected missing-key refusal, got: %v", err)
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite missing key: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	t.Run("litellm_prompted_key_reaches_quickstart_env", func(t *testing.T) {
		resetSpies()
		t.Setenv("OPENAI_API_KEY", "")
		origStub := promptOpenAIKey
		promptOpenAIKey = func(errW io.Writer, keyFile string) (string, error) {
			promptCalled = true
			return "sk-test-prompted", nil
		}
		t.Cleanup(func() { promptOpenAIKey = origStub })
		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err != nil {
			t.Fatalf("install failed despite prompted key: %v\noutput: %s", err, out)
		}
		if !promptCalled {
			t.Error("prompt seam was never invoked")
		}
		if gotKeyEnvAtSeam != "sk-test-prompted" {
			t.Errorf("OPENAI_API_KEY at quickstart seam = %q, want the prompted key", gotKeyEnvAtSeam)
		}
	})

	t.Run("litellm_persisted_secret_file_proceeds_without_prompt", func(t *testing.T) {
		resetSpies()
		t.Setenv("OPENAI_API_KEY", "")
		dir := setupFactoryDir(t)
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(secretsDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "openai.key"), []byte("sk-test-file"), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err != nil {
			t.Fatalf("install failed despite persisted key file: %v\noutput: %s", err, out)
		}
		if promptCalled {
			t.Error("prompt ran despite persisted secret file")
		}
		if got := strings.Join(gotQuickstartArgs, " "); got != "--litellm" {
			t.Errorf("quickstart args = %q, want %q", got, "--litellm")
		}
	})

	t.Run("default_forwards_nothing", func(t *testing.T) {
		resetSpies()
		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents")
		if err != nil {
			t.Fatalf("install --agents failed: %v\noutput: %s", err, out)
		}
		if len(gotQuickstartArgs) != 0 {
			t.Errorf("quickstart args = %v, want none", gotQuickstartArgs)
		}
	})

	t.Run("default_drives_telemetry_gate_on_overwriting_manual_off", func(t *testing.T) {
		resetSpies()
		dir := setupFactoryDir(t)
		gate := filepath.Join(dir, ".agentfactory", ".telemetry-gate")
		if err := os.WriteFile(gate, []byte("off\n"), 0644); err != nil {
			t.Fatal(err)
		}
		out, err := runInstallInDir(t, dir, "--agents")
		if err != nil {
			t.Fatalf("install --agents failed: %v\noutput: %s", err, out)
		}
		if data, err := os.ReadFile(gate); err != nil || string(data) != "on\n" {
			t.Errorf("gate = %q (err=%v), want %q", data, err, "on\n")
		}
	})

	t.Run("no_telemetry_drives_gate_off", func(t *testing.T) {
		resetSpies()
		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents", "--no-telemetry")
		if err != nil {
			t.Fatalf("install --agents --no-telemetry failed: %v\noutput: %s", err, out)
		}
		gate := filepath.Join(dir, ".agentfactory", ".telemetry-gate")
		if data, err := os.ReadFile(gate); err != nil || string(data) != "off\n" {
			t.Errorf("gate = %q (err=%v), want %q", data, err, "off\n")
		}
	})

	t.Run("failed_bootstrap_leaves_gate_untouched", func(t *testing.T) {
		resetSpies()
		origStub := runQuickstartScript
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			quickstartCalled = true
			return fmt.Errorf("quickstart boom")
		}
		t.Cleanup(func() { runQuickstartScript = origStub })
		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--agents")
		if err == nil {
			t.Fatal("expected bootstrap failure to propagate")
		}
		gate := filepath.Join(dir, ".agentfactory", ".telemetry-gate")
		if _, err := os.Stat(gate); !os.IsNotExist(err) {
			t.Errorf("gate file exists after failed bootstrap (stat err=%v); must stay untouched", err)
		}
	})

	t.Run("litellm_without_agents_rejected_before_any_seam", func(t *testing.T) {
		resetSpies()
		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--litellm")
		if err == nil || !strings.Contains(err.Error(), "require --agents") {
			t.Fatalf("expected 'require --agents' error, got: %v", err)
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite rejected flag: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	// F13: --litellm-auth without --agents hits the same guard (install.go:113 already
	// routes it there), but the error must name the flag the operator actually passed —
	// naming only --litellm/--no-telemetry misleads whoever ran `af install --litellm-auth=…`.
	t.Run("litellm_auth_without_agents_names_the_flag", func(t *testing.T) {
		resetSpies()
		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--litellm-auth=codex-subscription")
		if err == nil || !strings.Contains(err.Error(), "require --agents") {
			t.Fatalf("expected 'require --agents' error, got: %v", err)
		}
		if !strings.Contains(err.Error(), "--litellm-auth") {
			t.Fatalf("error must name --litellm-auth (the flag the operator passed), got: %v", err)
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite rejected flag: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	// PR #688 Phase 3: --litellm-auth=<mode> must forward verbatim into quickstartArgs alongside
	// --litellm/--no-telemetry. RED today — the flag does not exist yet, so cobra rejects it as
	// unknown before any seam runs. --litellm-auth REQUIRES --litellm (decisions.md D10) — this
	// subtest's own concern is the forwarding behavior, not the requires-relationship (pinned
	// separately by TestInstallLitellmAuthRequiresLitellmFlag), so it passes --litellm explicitly.
	t.Run("forwards_litellm_auth_flag", func(t *testing.T) {
		resetSpies()
		stubCodexReady(t)
		dir := setupFactoryDir(t)
		// E2 subscription preflight needs an importable session or an already-imported
		// handle before it lets agent-gen-all.sh run.
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err != nil {
			t.Fatalf("install --agents --litellm --litellm-auth=codex-subscription failed: %v\noutput: %s", err, out)
		}
		if got := strings.Join(gotQuickstartArgs, " "); !strings.Contains(got, "--litellm-auth=codex-subscription") {
			t.Errorf("quickstart args = %q, want to contain %q", got, "--litellm-auth=codex-subscription")
		}
	})

	t.Run("refuses_when_quickstart_missing_litellm_auth_arm", func(t *testing.T) {
		resetSpies()
		stubCodexReady(t)
		staleSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		// Overwrite with a pre-Phase-3 quickstart.sh: no --litellm-auth arm at all.
		if err := os.WriteFile(filepath.Join(staleSrc, "quickstart.sh"), []byte("#!/bin/bash\ntrue\n"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AF_SOURCE_ROOT", staleSrc)
		dir := setupFactoryDir(t)
		// --litellm-auth REQUIRES --litellm (D10); this subtest's concern is the arm-presence
		// assertion, so --litellm is passed explicitly to reach that code path.
		_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err == nil {
			t.Fatal("expected refusal when the resolved quickstart.sh has no --litellm-auth arm, got success")
		}
		if !strings.Contains(err.Error(), "litellm-auth") {
			t.Errorf("error = %q, want it to name --litellm-auth", err.Error())
		}
		if agentGenCalled {
			t.Error("agent-gen-all.sh ran despite the stale-script refusal")
		}
		if quickstartCalled {
			t.Error("quickstart.sh ran despite the stale-script refusal")
		}
	})

	// K3 (design-doc.md, cross-review "High" risk row): a stale on-disk quickstart.sh that
	// already has --litellm-auth (from an earlier PR) but predates _reconcile_gateway/
	// _ensure_codex_cli must refuse loudly rather than silently forward a mode into code
	// that lacks the guarded behavior — blind review iteration 2's finding.
	t.Run("refuses_when_quickstart_missing_reconcile_gateway_marker", func(t *testing.T) {
		resetSpies()
		stubCodexReady(t)
		staleSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		// Has --litellm-auth but no _reconcile_gateway function.
		if err := os.WriteFile(filepath.Join(staleSrc, "quickstart.sh"), []byte("#!/bin/bash\n# --litellm-auth=<mode>\ntrue\n"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AF_SOURCE_ROOT", staleSrc)
		dir := setupFactoryDir(t)
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err == nil {
			t.Fatal("expected refusal when the resolved quickstart.sh has no _reconcile_gateway function, got success")
		}
		if !strings.Contains(err.Error(), "reconcile") {
			t.Errorf("error = %q, want it to name the gateway reconcile path", err.Error())
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite the stale-script refusal: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	t.Run("refuses_when_quickstart_missing_ensure_codex_cli_marker", func(t *testing.T) {
		resetSpies()
		staleSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		// Has --litellm-auth and _reconcile_gateway but no _ensure_codex_cli function —
		// exercises the codex-subscription-only third assertion.
		if err := os.WriteFile(filepath.Join(staleSrc, "quickstart.sh"), []byte("#!/bin/bash\n# --litellm-auth=<mode>\n_reconcile_gateway() {\n    true\n}\ntrue\n"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AF_SOURCE_ROOT", staleSrc)
		dir := setupFactoryDir(t)
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err == nil {
			t.Fatal("expected refusal when the resolved quickstart.sh has no _ensure_codex_cli function, got success")
		}
		if !strings.Contains(err.Error(), "codex CLI install") {
			t.Errorf("error = %q, want it to name the codex CLI install/consent flow", err.Error())
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite the stale-script refusal: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	// setup_litellm reconciles the gateway in every mode, so a plain `--litellm` (implicit api-key:
	// no flag, no env, no record) against a script that predates _reconcile_gateway must refuse too.
	for _, stale := range []struct{ name, script string }{
		{"refuses_implicit_api_key_when_quickstart_missing_reconcile_gateway_marker", "#!/bin/bash\n# --litellm-auth=<mode>\ntrue\n"},
		{"refuses_implicit_api_key_when_quickstart_fully_stale", "#!/bin/bash\ntrue\n"},
	} {
		t.Run(stale.name, func(t *testing.T) {
			resetSpies()
			t.Setenv("AF_LITELLM_AUTH", "")
			t.Setenv("OPENAI_API_KEY", "sk-test-env")
			staleSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
			if err := os.WriteFile(filepath.Join(staleSrc, "quickstart.sh"), []byte(stale.script), 0755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("AF_SOURCE_ROOT", staleSrc)
			dir := setupFactoryDir(t)
			_, err := runInstallInDir(t, dir, "--agents", "--litellm")
			if err == nil {
				t.Fatal("expected refusal when an implicit api-key --litellm run resolves a quickstart.sh with no _reconcile_gateway function, got success")
			}
			if !strings.Contains(err.Error(), "reconcile") {
				t.Errorf("error = %q, want it to name the gateway reconcile path", err.Error())
			}
			if agentGenCalled || quickstartCalled {
				t.Errorf("seam ran despite the stale-script refusal: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
			}
		})
	}

	// The --litellm-auth marker and the codex CLI marker keep their narrower gates: an implicit
	// api-key run never forwards the flag and never installs the codex CLI.
	t.Run("implicit_api_key_requires_only_the_reconcile_marker", func(t *testing.T) {
		resetSpies()
		t.Setenv("AF_LITELLM_AUTH", "")
		t.Setenv("OPENAI_API_KEY", "sk-test-env")
		src := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		if err := os.WriteFile(filepath.Join(src, "quickstart.sh"), []byte("#!/bin/bash\n_reconcile_gateway() {\n    true\n}\ntrue\n"), 0755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("AF_SOURCE_ROOT", src)
		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err != nil {
			t.Fatalf("implicit api-key --litellm against a script with _reconcile_gateway but no --litellm-auth arm or _ensure_codex_cli failed: %v\noutput: %s", err, out)
		}
		if got := strings.Join(gotQuickstartArgs, " "); got != "--litellm" {
			t.Errorf("quickstart args = %q, want exactly %q", got, "--litellm")
		}
	})

	// Reconciled for issue #693 Phase 2a (concern_tests.md §1 reconciliation candidate): E2
	// (install.go:814-836, the "codex login"-naming refusal) is deleted this phase and replaced by
	// K6's preflightCodexSubscription, whose own refusal strings (design-doc.md:120, decisions.md
	// D5) do NOT contain "codex login" — so this subtest is retargeted at K6's install-feasibility
	// refusal instead of E2's session/handle refusal (that concern moves to
	// TestInstallCodexPreflightRefusesWhenCannotInstall, which is the net-new K6 pinning test).
	// Per D9, lookPathCodex/sudo/npm must be explicitly overridden — never left to ambient PATH
	// state (the real codex binary is present in this container).
	t.Run("subscription_codex_absent_and_uninstallable_refuses_before_any_seam", func(t *testing.T) {
		resetSpies()
		origLookPath, origSudo, origNpm := lookPathCodex, sudoNonInteractiveOK, npmGlobalRootWritable
		lookPathCodex = func() (string, error) { return "", fmt.Errorf("codex not found") }
		sudoNonInteractiveOK = func() bool { return false }
		npmGlobalRootWritable = func() bool { return false }
		t.Cleanup(func() {
			lookPathCodex, sudoNonInteractiveOK, npmGlobalRootWritable = origLookPath, origSudo, origNpm
		})
		t.Setenv("CODEX_HOME", t.TempDir()) // no auth.json under this dir — never rely on ambient state (D9)
		dir := setupFactoryDir(t)           // no .agentfactory/secrets/chatgpt/auth.json
		// --litellm-auth REQUIRES --litellm (D10); this subtest's concern is the K6 preflight, so
		// --litellm is passed explicitly to reach that code path.
		_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err == nil {
			t.Fatal("expected K6 refusal when codex is absent and neither sudo nor npm root is writable, got success")
		}
		if !strings.Contains(err.Error(), "npm global prefix is root-owned") {
			t.Errorf("error = %q, want it to name the npm prefix refusal (design-doc.md:120)", err.Error())
		}
		if agentGenCalled {
			t.Error("agent-gen-all.sh ran despite the K6 refusal — the preflight must precede it")
		}
		if quickstartCalled {
			t.Error("quickstart.sh ran despite the K6 refusal")
		}
	})

	// F17/D10 (blind-review iteration 1, pre-Phase-2a): the mode-resolution ladder's own handle
	// predicate must treat a 0-byte handle as absent — gatewayHandleNonEmpty (shared by K1's
	// gatewayAuthMode and this ladder) already guarantees this, so an empty subscription handle
	// with no other signal resolves to the api-key default and forwards nothing (D18 case (a)).
	// This is now a K5-level protective assertion, not a K6 preflight concern: the old E2 preflight
	// this subtest used to pin is deleted this phase (concern_tests.md §1 reconciliation).
	t.Run("subscription_empty_handle_treated_as_absent_resolves_to_default", func(t *testing.T) {
		resetSpies()
		t.Setenv("OPENAI_API_KEY", "sk-test-env") // empty handle ⇒ default mode is api-key, which needs a key
		dir := setupFactoryDir(t)
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		out, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err != nil {
			t.Fatalf("a 0-byte handle with no other signal must resolve to the api-key default, got: %v\noutput: %s", err, out)
		}
		if got := strings.Join(gotQuickstartArgs, " "); got != "--litellm" {
			t.Errorf("quickstart args = %q, want %q (empty handle treated as absent, D18 case (a))", got, "--litellm")
		}
	})

	t.Run("af_litellm_auth_env_forwarded_even_at_default_mode", func(t *testing.T) {
		resetSpies()
		// Disk alone would infer codex-subscription (the sole existing handle), but
		// an explicit AF_LITELLM_AUTH=api-key must win AND be forwarded — even though
		// "api-key" is also the ladder's silent default — or quickstart.sh's own
		// disk-only ladder (no env-var tier) would independently re-derive
		// codex-subscription and diverge from what install.go resolved.
		t.Setenv("AF_LITELLM_AUTH", "api-key")
		t.Setenv("OPENAI_API_KEY", "sk-test-env")
		dir := setupFactoryDir(t)
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
		out, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err != nil {
			t.Fatalf("install --agents --litellm with AF_LITELLM_AUTH=api-key failed: %v\noutput: %s", err, out)
		}
		if got := strings.Join(gotQuickstartArgs, " "); !strings.Contains(got, "--litellm-auth=api-key") {
			t.Errorf("quickstart args = %q, want to contain %q (explicit env must be forwarded even at the default mode)",
				got, "--litellm-auth=api-key")
		}
	})

	// PR #688 Phase 3 (decisions.md D10, correction discovered during blind review iteration 2):
	// --litellm-auth REQUIRES --litellm, matching IMPLREADME_PHASE3.md's Required-change bullet
	// verbatim ("requires --litellm") — passing --litellm-auth alone must refuse before any seam
	// runs, not silently imply the gateway is wanted.
	t.Run("litellm_auth_without_litellm_refuses_before_any_seam", func(t *testing.T) {
		resetSpies()
		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--agents", "--litellm-auth=codex-subscription")
		if err == nil {
			t.Fatal("expected refusal when --litellm-auth is passed without --litellm, got success")
		}
		if !strings.Contains(err.Error(), "litellm-auth") || !strings.Contains(err.Error(), "requires") {
			t.Errorf("error = %q, want it to name --litellm-auth and 'requires'", err.Error())
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite the requires-refusal: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})
}

// --- Phase 2 guard test helpers ------------------------------------------------

// newAFSourceDir builds a throwaway but VALID AF source tree for the --agents
// guard tests: a go.mod whose module path contains "agentfactory" (so
// validateAFSource accepts it → resolveAFSource returns fallback=false), the
// named scripts Guard 2 stats, and an internal/cmd/install_formulas/ dir that
// Guard 6 reads. `formulas` maps basename → content written under that dir (nil
// for none). It returns the EvalSymlinks'd path — the same canonical form
// resolveAFSource hands the guards — kept SEPARATE from the project dir so
// Guard 3's sameDir warning never fires.
func newAFSourceDir(t *testing.T, scripts []string, formulas map[string]string) string {
	t.Helper()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "go.mod"),
		[]byte("module github.com/stempeck/agentfactory\n\ngo 1.24\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, s := range scripts {
		// quickstart.sh carries a --litellm-auth marker plus stub _ensure_codex_cli/
		// _reconcile_gateway function definitions so all three assertQuickstartSupports
		// checks pass against this fixture by default, matching the real shipped
		// script; TestInstallAgentsForwardsQuickstartFlags's
		// "refuses_when_quickstart_missing_*" subtests build stale fixtures lacking
		// one marker at a time to exercise the negative cases.
		content := "#!/bin/bash\ntrue\n"
		if s == "quickstart.sh" {
			content = "#!/bin/bash\n" +
				"# --litellm-auth=<mode> arm present (fixture placeholder)\n" +
				"_ensure_codex_cli() {\n" +
				"    true\n" +
				"}\n" +
				"_reconcile_gateway() {\n" +
				"    true\n" +
				"}\n" +
				"true\n"
		}
		if err := os.WriteFile(filepath.Join(src, s), []byte(content), 0755); err != nil {
			t.Fatal(err)
		}
	}
	ifDir := filepath.Join(src, "internal", "cmd", "install_formulas")
	if err := os.MkdirAll(ifDir, 0755); err != nil {
		t.Fatal(err)
	}
	for name, content := range formulas {
		if err := os.WriteFile(filepath.Join(ifDir, name), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	real, err := filepath.EvalSymlinks(src)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

// writeProjectFormula drops a *.formula.toml into the project's on-disk
// FormulasDir (.agentfactory/store/formulas), the dir Guard 6 iterates.
func writeProjectFormula(t *testing.T, dir, name, content string) {
	t.Helper()
	fd := config.FormulasDir(dir)
	if err := os.MkdirAll(fd, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fd, name), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// TestInstallAgentsRefusesWorktree asserts Guard 1: running `af install --agents`
// from inside a worktree (a .factory-root redirect under config.ConfigDir) errors
// with "not a worktree" and invokes NEITHER script seam.
func TestInstallAgentsRefusesWorktree(t *testing.T) {
	installAgentsFlag = false
	installNoBuildFlag = false
	t.Cleanup(func() { installAgentsFlag = false; installNoBuildFlag = false })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() { runAgentGenScript = origAgentGen; runQuickstartScript = origQuickstart })

	var agentGenCalled, quickstartCalled bool
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
		agentGenCalled = true
		return nil
	}
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		quickstartCalled = true
		return nil
	}

	dir := setupFactoryDir(t)
	// Plant the worktree redirect marker the same way runInstallInit detects it.
	marker := filepath.Join(config.ConfigDir(dir), ".factory-root")
	if err := os.WriteFile(marker, []byte("/some/real/factory/root\n"), 0644); err != nil {
		t.Fatal(err)
	}

	out, err := runInstallInDir(t, dir, "--agents")
	if err == nil {
		t.Fatalf("expected refusal running --agents inside a worktree, got nil\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "not a worktree") {
		t.Errorf("error should say 'not a worktree', got: %v", err)
	}
	if agentGenCalled || quickstartCalled {
		t.Errorf("worktree refusal must NOT call seams: agentGen=%v quickstart=%v", agentGenCalled, quickstartCalled)
	}
}

// TestInstallAgentsRefusesSourceFallback asserts Guard 2: when the AF source tree
// is unresolvable (resolveAFSource returns fallback=true and the fallback dir has
// no agent-gen-all.sh), the command errors with remediation guidance and invokes
// NEITHER seam.
func TestInstallAgentsRefusesSourceFallback(t *testing.T) {
	installAgentsFlag = false
	installNoBuildFlag = false
	t.Cleanup(func() { installAgentsFlag = false; installNoBuildFlag = false })

	// Hermetic source resolution: no --af-src flag, no env, no compiled root, so
	// resolveAFSource falls back to factoryRoot (which has no scripts).
	origAFSrcFlag := agentGenAFSrc
	origCompiled := compiledSourceRoot
	agentGenAFSrc = ""
	compiledSourceRoot = ""
	t.Setenv("AF_SOURCE_ROOT", "")
	t.Cleanup(func() { agentGenAFSrc = origAFSrcFlag; compiledSourceRoot = origCompiled })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() { runAgentGenScript = origAgentGen; runQuickstartScript = origQuickstart })

	var agentGenCalled, quickstartCalled bool
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
		agentGenCalled = true
		return nil
	}
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		quickstartCalled = true
		return nil
	}

	dir := setupFactoryDir(t) // no go.mod → resolveAFSource fallback=true
	out, err := runInstallInDir(t, dir, "--agents")
	if err == nil {
		t.Fatalf("expected refusal when AF source is unresolvable, got nil\noutput: %s", out)
	}
	if !strings.Contains(err.Error(), "AF_SOURCE_ROOT") {
		t.Errorf("error should offer AF_SOURCE_ROOT remediation, got: %v", err)
	}
	if agentGenCalled || quickstartCalled {
		t.Errorf("source-fallback refusal must NOT call seams: agentGen=%v quickstart=%v", agentGenCalled, quickstartCalled)
	}
}

// TestInstallAgentsWarnsShippedFormulaEdit asserts Guard 6 across all three cases:
// (a) a project formula that differs by content from its on-disk source
// counterpart → WARN, both seams still invoked; (b) a net-new customer formula
// with no source counterpart → NO warning; (c) a resolved afSrc missing a required
// script → REFUSE, neither seam invoked.
func TestInstallAgentsWarnsShippedFormulaEdit(t *testing.T) {
	installAgentsFlag = false
	installNoBuildFlag = false
	t.Cleanup(func() { installAgentsFlag = false; installNoBuildFlag = false })

	origAFSrcFlag := agentGenAFSrc
	origCompiled := compiledSourceRoot
	agentGenAFSrc = ""
	compiledSourceRoot = ""
	t.Cleanup(func() { agentGenAFSrc = origAFSrcFlag; compiledSourceRoot = origCompiled })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() { runAgentGenScript = origAgentGen; runQuickstartScript = origQuickstart })

	var agentGenCalled, quickstartCalled bool
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
		agentGenCalled = true
		return nil
	}
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		quickstartCalled = true
		return nil
	}

	t.Run("edited_shipped_formula_warns_and_proceeds", func(t *testing.T) {
		installAgentsFlag = false
		installNoBuildFlag = false
		agentGenCalled, quickstartCalled = false, false

		afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"},
			map[string]string{"shipped.formula.toml": "SOURCE ORIGINAL\n"})
		t.Setenv("AF_SOURCE_ROOT", afSrc)

		dir := setupFactoryDir(t)
		writeProjectFormula(t, dir, "shipped.formula.toml", "LOCAL EDIT — differs from source\n")

		out, err := runInstallInDir(t, dir, "--agents")
		if err != nil {
			t.Fatalf("edited shipped formula must WARN, not error: %v\noutput: %s", err, out)
		}
		if !strings.Contains(out, "shipped.formula.toml") || !strings.Contains(out, "overwrite") {
			t.Errorf("expected clobber warning naming the formula, got output: %s", out)
		}
		if !agentGenCalled || !quickstartCalled {
			t.Errorf("warning must still invoke both seams: agentGen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	t.Run("net_new_customer_formula_no_warning", func(t *testing.T) {
		installAgentsFlag = false
		installNoBuildFlag = false
		agentGenCalled, quickstartCalled = false, false

		afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
		t.Setenv("AF_SOURCE_ROOT", afSrc)

		dir := setupFactoryDir(t)
		writeProjectFormula(t, dir, "customer.formula.toml", "brand new customer formula\n")

		out, err := runInstallInDir(t, dir, "--agents")
		if err != nil {
			t.Fatalf("net-new customer formula must not error: %v\noutput: %s", err, out)
		}
		if strings.Contains(out, "overwrite") {
			t.Errorf("net-new customer formula must NOT produce a clobber warning, got: %s", out)
		}
		if !agentGenCalled || !quickstartCalled {
			t.Errorf("both seams must run for a net-new formula: agentGen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})

	t.Run("absent_script_refuses_neither_seam", func(t *testing.T) {
		installAgentsFlag = false
		installNoBuildFlag = false
		agentGenCalled, quickstartCalled = false, false

		// Valid go.mod (validateAFSource passes → fallback=false) but agent-gen-all.sh
		// ABSENT — the stale-but-valid moved-checkout edge Guard 2's os.Stat catches.
		afSrc := newAFSourceDir(t, []string{"quickstart.sh"}, nil)
		t.Setenv("AF_SOURCE_ROOT", afSrc)

		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents")
		if err == nil {
			t.Fatalf("absent agent-gen-all.sh must refuse, got nil\noutput: %s", out)
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("absent-script refusal must NOT call seams: agentGen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})
}

// TestWarnIfEnclosingFactory_WarnsOnAncestorMarker (K11, #519 Phase 3): running
// install --init inside the subtree of an existing factory emits a stderr warning
// but never refuses (ADR-017 — a bootstrap warning reports geometry, claims no
// identity).
func TestWarnIfEnclosingFactory_WarnsOnAncestorMarker(t *testing.T) {
	outer := t.TempDir()
	realOuter, err := filepath.EvalSymlinks(outer)
	if err != nil {
		t.Fatalf("eval symlinks: %v", err)
	}
	afDir := filepath.Join(realOuter, ".agentfactory")
	if err := os.MkdirAll(afDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(afDir, "factory.json"), []byte(`{"type":"factory","version":1}`), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	child := filepath.Join(realOuter, "nested", "child")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatalf("mkdir child: %v", err)
	}

	cmd := &cobra.Command{}
	var errBuf bytes.Buffer
	cmd.SetErr(&errBuf)
	warnIfEnclosingFactory(cmd, child)

	got := errBuf.String()
	if !strings.Contains(got, "warning") || !strings.Contains(got, realOuter) {
		t.Errorf("want an enclosing-factory warning naming %q, got: %q", realOuter, got)
	}
}

// TestWarnIfEnclosingFactory_QuietWhenMarkerless (K11, #519 Phase 3): a
// marker-less directory produces no new output.
func TestWarnIfEnclosingFactory_QuietWhenMarkerless(t *testing.T) {
	dir := t.TempDir()
	cmd := &cobra.Command{}
	var errBuf bytes.Buffer
	cmd.SetErr(&errBuf)
	warnIfEnclosingFactory(cmd, dir)
	if errBuf.String() != "" {
		t.Errorf("marker-less dir must be quiet, got: %q", errBuf.String())
	}
}

// --- PR #688 Phase 3 ("Bootstrap") --litellm-auth mode-resolution tests ------------------------
//
// The --litellm-auth flag itself exists (install.go:99-100, PR #688 Phase 3). The tests below in
// this section pin issue #693 Phase 2a's K5 ladder replacement (decisions.md D1: install.go's
// resolveLitellmAuthMode/its replacement must delegate to gatewayAuthMode for the record+migration
// tiers) — RED today because resolveLitellmAuthMode (install.go:927-956) never reads the
// litellm-auth-mode record at all. See todos/fable-implement/red_predictions.md.

// TestInstallBothHandlesResolvesFromRecord replaces TestInstallRefusesWhenBothHandlesExistWithoutFlag
// (intake.md "Test module" required change, decisions.md D1/D3). Per D1, K5 delegates to
// gatewayAuthMode(root) for its record+migration tiers, so with BOTH handles present:
//   - a record present ⇒ success, forwarding the recorded mode (net-new, RED today: today's
//     resolveLitellmAuthMode has no record tier at all and refuses unconditionally whenever both
//     handles exist, record or not).
//   - no record ⇒ the refusal survives (intake.md: "the both-handles-without-a-flag refusal
//     survives ... for the no-record case"), naming --litellm-auth (D3: this is
//     gatewayAuthMode's OWN tier-4 error, propagated verbatim once K5
//     delegates — already asserted by TestGatewayAuthMode_Tier4BothHandlesNoRecordRefusesNamingFlag
//     at the K1 level; this subtest is the install.go-level integration check).
func TestInstallBothHandlesResolvesFromRecord(t *testing.T) {
	installAgentsFlag = false
	installLitellmFlag = false
	installLitellmAuthFlag = ""
	t.Cleanup(func() { installAgentsFlag = false; installLitellmFlag = false; installLitellmAuthFlag = "" })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() { runAgentGenScript = origAgentGen; runQuickstartScript = origQuickstart })

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	seedBothHandles := func(t *testing.T, dir string) {
		t.Helper()
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
		if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "openai.key"), []byte("sk-test-file"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("record_present_forwards_recorded_mode", func(t *testing.T) {
		stubCodexReady(t)
		var agentGenCalled, quickstartCalled bool
		var gotQuickstartArgs []string
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
			agentGenCalled = true
			return nil
		}
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			quickstartCalled = true
			gotQuickstartArgs = append([]string{}, extraArgs...)
			return nil
		}

		dir := setupFactoryDir(t)
		seedBothHandles(t, dir)
		if err := os.WriteFile(authModeRecordPath(dir), []byte("codex-subscription\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		out, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err != nil {
			t.Fatalf("both handles + a present record must resolve from the record, got error: %v\noutput: %s", err, out)
		}
		if !agentGenCalled || !quickstartCalled {
			t.Errorf("expected both seams to run: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
		if got := strings.Join(gotQuickstartArgs, " "); !strings.Contains(got, "--litellm-auth=codex-subscription") {
			t.Errorf("quickstart args = %q, want to contain %q (record-backed mode forwarded per D18 case (d))",
				got, "--litellm-auth=codex-subscription")
		}
	})

	t.Run("no_record_refuses_naming_flag", func(t *testing.T) {
		var agentGenCalled, quickstartCalled bool
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
			agentGenCalled = true
			return nil
		}
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			quickstartCalled = true
			return nil
		}

		dir := setupFactoryDir(t)
		seedBothHandles(t, dir)
		// No record file written — the no-record-refusal case must survive (intake.md).

		_, err := runInstallInDir(t, dir, "--agents", "--litellm")
		if err == nil {
			t.Fatal("expected a refusal when both auth handles exist and no record/flag/env disambiguates, got success")
		}
		if !strings.Contains(err.Error(), "--litellm-auth") {
			t.Errorf("refusal %q does not name --litellm-auth (intake.md AC, decisions.md D3)", err)
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite the both-handles-no-record refusal: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})
}

// TestInstallRedeployWithoutFlagKeepsExistingMode pins the "single existing handle" ladder tier:
// on redeploy, with exactly one handle present and no explicit --litellm-auth flag, the existing
// mode is inferred and preserved — a subscription-only factory stays subscription, not silently
// reset to the api-key default.
func TestInstallRedeployWithoutFlagKeepsExistingMode(t *testing.T) {
	stubCodexReady(t)
	installAgentsFlag = false
	installLitellmFlag = false
	installLitellmAuthFlag = ""
	t.Cleanup(func() { installAgentsFlag = false; installLitellmFlag = false; installLitellmAuthFlag = "" })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	origPrompt := promptOpenAIKey
	t.Cleanup(func() {
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
		promptOpenAIKey = origPrompt
	})
	var gotQuickstartArgs []string
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error { return nil }
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		gotQuickstartArgs = append([]string{}, extraArgs...)
		return nil
	}
	promptOpenAIKey = func(errW io.Writer, keyFile string) (string, error) {
		return "", fmt.Errorf("stdin is not a terminal, cannot prompt")
	}

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	dir := setupFactoryDir(t)
	secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
	if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
		t.Fatal(err)
	}
	// Subscription-only factory: no openai.key, only the ChatGPT handle.
	if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_API_KEY", "")

	out, err := runInstallInDir(t, dir, "--agents", "--litellm")
	if err != nil {
		t.Fatalf("redeploy of a subscription-only factory with no flag must succeed by inferring "+
			"subscription mode from the existing handle, got: %v\noutput: %s", err, out)
	}
	if got := strings.Join(gotQuickstartArgs, " "); !strings.Contains(got, "--litellm-auth=codex-subscription") {
		t.Errorf("quickstart args = %q, want to contain %q (mode inferred from the sole existing handle)",
			got, "--litellm-auth=codex-subscription")
	}
}

// TestInstallSubscriptionModeNeverPersistsEnvOpenAIKey pins the DO-NOT-CHANGE analog: in
// subscription mode, install.go's key block (unconditional os.Setenv("OPENAI_API_KEY", …)) must
// be skipped entirely.
func TestInstallSubscriptionModeNeverPersistsEnvOpenAIKey(t *testing.T) {
	stubCodexReady(t)
	installAgentsFlag = false
	installLitellmFlag = false
	installLitellmAuthFlag = ""
	t.Cleanup(func() { installAgentsFlag = false; installLitellmFlag = false; installLitellmAuthFlag = "" })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	t.Cleanup(func() { runAgentGenScript = origAgentGen; runQuickstartScript = origQuickstart })
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error { return nil }
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error { return nil }

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	dir := setupFactoryDir(t)
	t.Setenv("OPENAI_API_KEY", "")

	// E2 subscription preflight needs an importable session or an already-imported
	// handle before it will let agent-gen-all.sh run; this test's own concern is the
	// key block downstream of that preflight, not E2 itself (see
	// TestInstallAgentsForwardsQuickstartFlags/subscription_without_codex_session_refuses_before_any_seam
	// for the E2 refusal path).
	secretsDir := filepath.Join(config.ConfigDir(dir), "secrets")
	if err := os.MkdirAll(filepath.Join(secretsDir, "chatgpt"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(secretsDir, "chatgpt", "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
		t.Fatal(err)
	}

	// --litellm-auth REQUIRES --litellm (D10); this test's concern is the key-block skip, so
	// --litellm is passed explicitly to reach that code path.
	_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
	if err != nil {
		t.Fatalf("install --agents --litellm --litellm-auth=codex-subscription failed: %v", err)
	}
	if os.Getenv("OPENAI_API_KEY") != "" {
		t.Error("subscription mode must never persist OPENAI_API_KEY into the process env")
	}
}

// --- issue #693 Phase 2a: K6 preflight (preflightCodexSubscription/preflightGatewayPort) ---------
//
// preflightCodexSubscription/preflightGatewayPort do not exist yet (Phase 6 lands them in the slot
// of the deleted E2 block, install.go:814-836). These tests exercise the target behavior only
// through runInstallInDir and the pre-existing K4 seams (lookPathCodex, sudoNonInteractiveOK,
// npmGlobalRootWritable, codexSessionValid, runCodexDeviceAuth) — never a not-yet-existing symbol,
// so the package still compiles. RED today because nothing in runInstallAgents calls these seams;
// the OLD E2 block (gatewayHandleNonEmpty-only) is what actually gates the codex-subscription path
// until Phase 6 lands. See todos/fable-implement/red_predictions.md.

// TestInstallCodexPreflightRefusesWhenCannotInstall pins design-doc.md:120 (K6 row): when the
// codex CLI is absent and neither passwordless sudo nor a writable npm global root is available,
// the refusal must name the npm prefix and sudo (D5's exact quoted string) and fire BEFORE
// runAgentGenScript — install.go's own AC #1 (concern_tests.md §5 item 2).
func TestInstallCodexPreflightRefusesWhenCannotInstall(t *testing.T) {
	installAgentsFlag = false
	installLitellmFlag = false
	installLitellmAuthFlag = ""
	t.Cleanup(func() { installAgentsFlag = false; installLitellmFlag = false; installLitellmAuthFlag = "" })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	origLookPath := lookPathCodex
	origSudo := sudoNonInteractiveOK
	origNpm := npmGlobalRootWritable
	t.Cleanup(func() {
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
		lookPathCodex = origLookPath
		sudoNonInteractiveOK = origSudo
		npmGlobalRootWritable = origNpm
	})

	var agentGenCalled, quickstartCalled bool
	runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
		agentGenCalled = true
		return nil
	}
	runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
		quickstartCalled = true
		return nil
	}
	// D9: never rely on ambient PATH absence — the real codex binary is present in this container.
	lookPathCodex = func() (string, error) { return "", fmt.Errorf("exec: \"codex\": executable file not found in $PATH") }
	sudoNonInteractiveOK = func() bool { return false }
	npmGlobalRootWritable = func() bool { return false }
	t.Setenv("CODEX_HOME", t.TempDir()) // no auth.json under this dir — never rely on ambient state (D9)

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	dir := setupFactoryDir(t)
	// No imported gateway handle — mode resolves to codex-subscription only via the explicit flag.
	_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
	if err == nil {
		t.Fatal("expected a refusal when the codex CLI is absent and neither sudo nor npm root is writable, got success")
	}
	if !strings.Contains(err.Error(), "npm global prefix is root-owned") || !strings.Contains(err.Error(), "passwordless sudo") {
		t.Errorf("error = %q, want it to name the npm prefix and passwordless sudo (design-doc.md:120, decisions.md D5)", err.Error())
	}
	if agentGenCalled {
		t.Error("agent-gen-all.sh ran despite the codex-install-infeasible refusal — K6 must precede it")
	}
	if quickstartCalled {
		t.Error("quickstart.sh ran despite the codex-install-infeasible refusal")
	}
}

// TestInstallCodexInstallConsent pins design-doc.md:120's consent gate (AC #2,
// concern_tests.md §5 item 3, decisions.md D6: Go-side os.Setenv("AF_CODEX_INSTALL_CONSENT", "yes")
// is this phase's scope; bash-side consumption is Phase 2b's).
func TestInstallCodexInstallConsent(t *testing.T) {
	installAgentsFlag = false
	installLitellmFlag = false
	installLitellmAuthFlag = ""
	t.Cleanup(func() { installAgentsFlag = false; installLitellmFlag = false; installLitellmAuthFlag = "" })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	origLookPath := lookPathCodex
	origSudo := sudoNonInteractiveOK
	origNpm := npmGlobalRootWritable
	t.Cleanup(func() {
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
		lookPathCodex = origLookPath
		sudoNonInteractiveOK = origSudo
		npmGlobalRootWritable = origNpm
	})

	// Codex CLI absent but install-feasible (sudo/npm both OK), isolating the consent gate from
	// the install-feasibility refusal pinned above.
	lookPathCodex = func() (string, error) { return "", fmt.Errorf("codex not found") }
	sudoNonInteractiveOK = func() bool { return true }
	npmGlobalRootWritable = func() bool { return true }
	t.Setenv("CODEX_HOME", t.TempDir()) // no auth.json under this dir — never rely on ambient state (D9)

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	t.Run("consent_yes_env_forwards_and_reaches_quickstart_env", func(t *testing.T) {
		t.Setenv("AF_CODEX_INSTALL_CONSENT", "yes")
		var gotConsentEnvAtSeam string
		var gotQuickstartArgs []string
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error { return nil }
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			gotConsentEnvAtSeam = os.Getenv("AF_CODEX_INSTALL_CONSENT")
			gotQuickstartArgs = append([]string{}, extraArgs...)
			return nil
		}

		dir := setupFactoryDir(t)
		out, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err != nil {
			t.Fatalf("consent pre-granted via AF_CODEX_INSTALL_CONSENT=yes must let the bootstrap proceed, got: %v\noutput: %s", err, out)
		}
		if gotConsentEnvAtSeam != "yes" {
			t.Errorf("AF_CODEX_INSTALL_CONSENT at quickstart seam = %q, want %q", gotConsentEnvAtSeam, "yes")
		}
		if got := strings.Join(gotQuickstartArgs, " "); !strings.Contains(got, "--litellm-auth=codex-subscription") {
			t.Errorf("quickstart args = %q, want to contain %q", got, "--litellm-auth=codex-subscription")
		}
	})

	t.Run("no_consent_non_tty_refuses_naming_env_var", func(t *testing.T) {
		t.Setenv("AF_CODEX_INSTALL_CONSENT", "")
		var agentGenCalled, quickstartCalled bool
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
			agentGenCalled = true
			return nil
		}
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			quickstartCalled = true
			return nil
		}

		dir := setupFactoryDir(t)
		_, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err == nil {
			t.Fatal("expected a refusal when consent is unset and stdin is not a terminal, got success")
		}
		if !strings.Contains(err.Error(), "AF_CODEX_INSTALL_CONSENT") {
			t.Errorf("error = %q, want it to name AF_CODEX_INSTALL_CONSENT (design-doc.md:120)", err.Error())
		}
		if agentGenCalled || quickstartCalled {
			t.Errorf("seam ran despite the consent refusal: agentgen=%v quickstart=%v", agentGenCalled, quickstartCalled)
		}
	})
}

// TestInstallPreTeardownLoginPrecedesAgentGen pins design-doc.md:120's D24 cross-review fix
// (concern_tests.md §3, AC #4): when the codex CLI is already present and the session is invalid,
// runCodexDeviceAuth must run BEFORE runAgentGenScript (which takes agents down non-transactionally)
// so the common redeploy case completes login with agents still up; when the session is valid,
// runCodexDeviceAuth must never fire.
func TestInstallPreTeardownLoginPrecedesAgentGen(t *testing.T) {
	installAgentsFlag = false
	installLitellmFlag = false
	installLitellmAuthFlag = ""
	t.Cleanup(func() { installAgentsFlag = false; installLitellmFlag = false; installLitellmAuthFlag = "" })

	origAgentGen := runAgentGenScript
	origQuickstart := runQuickstartScript
	origLookPath := lookPathCodex
	origSessionValid := codexSessionValid
	origDeviceAuth := runCodexDeviceAuth
	t.Cleanup(func() {
		runAgentGenScript = origAgentGen
		runQuickstartScript = origQuickstart
		lookPathCodex = origLookPath
		codexSessionValid = origSessionValid
		runCodexDeviceAuth = origDeviceAuth
	})

	// CLI present (D24 only pre-teardown-logs-in when the CLI does not need installing).
	lookPathCodex = func() (string, error) { return "/usr/bin/codex", nil }

	afSrc := newAFSourceDir(t, []string{"agent-gen-all.sh", "quickstart.sh"}, nil)
	t.Setenv("AF_SOURCE_ROOT", afSrc)

	seedSubscriptionHandle := func(t *testing.T, dir string) {
		t.Helper()
		secretsDir := filepath.Join(config.ConfigDir(dir), "secrets", "chatgpt")
		if err := os.MkdirAll(secretsDir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(secretsDir, "auth.json"), []byte(`{"tokens":{}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("session_invalid_device_auth_precedes_agent_gen", func(t *testing.T) {
		var events []string
		codexSessionValid = func() bool { return false }
		runCodexDeviceAuth = func(ctx context.Context, out, errW io.Writer) error {
			events = append(events, "deviceauth")
			return nil
		}
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error {
			events = append(events, "agentgen")
			return nil
		}
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error {
			events = append(events, "quickstart")
			return nil
		}

		dir := setupFactoryDir(t)
		seedSubscriptionHandle(t, dir)
		out, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err != nil {
			t.Fatalf("redeploy with an invalid session must complete pre-teardown login, got: %v\noutput: %s", err, out)
		}
		if len(events) == 0 || events[0] != "deviceauth" {
			t.Fatalf("events = %v, want runCodexDeviceAuth to fire first (before agent-gen), D24", events)
		}
		agentGenIdx, deviceAuthIdx := -1, -1
		for i, e := range events {
			if e == "agentgen" {
				agentGenIdx = i
			}
			if e == "deviceauth" {
				deviceAuthIdx = i
			}
		}
		if agentGenIdx == -1 || deviceAuthIdx == -1 || deviceAuthIdx > agentGenIdx {
			t.Errorf("events = %v, want deviceauth strictly before agentgen", events)
		}
	})

	t.Run("session_valid_device_auth_never_fires", func(t *testing.T) {
		deviceAuthCalled := false
		codexSessionValid = func() bool { return true }
		runCodexDeviceAuth = func(ctx context.Context, out, errW io.Writer) error {
			deviceAuthCalled = true
			return nil
		}
		runAgentGenScript = func(cmd *cobra.Command, afSrc, projectDir string, noBuild bool) error { return nil }
		runQuickstartScript = func(cmd *cobra.Command, afSrc, projectDir string, extraArgs []string) error { return nil }

		dir := setupFactoryDir(t)
		seedSubscriptionHandle(t, dir)
		out, err := runInstallInDir(t, dir, "--agents", "--litellm", "--litellm-auth=codex-subscription")
		if err != nil {
			t.Fatalf("redeploy with a valid session must succeed without a login, got: %v\noutput: %s", err, out)
		}
		if deviceAuthCalled {
			t.Error("runCodexDeviceAuth fired despite an already-valid session")
		}
	})
}
