//go:build afinert

package tmux

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func effectsFakeTmux(t *testing.T) func() [][]string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "argv.log")
	script := "#!/bin/sh\n" +
		"printf '%s\\037' \"$@\" >> '" + log + "'\nprintf '\\n' >> '" + log + "'\n" +
		"if [ \"$1\" = list-panes ]; then echo 0; exit 0; fi\n" +
		"echo \"can't find session: $3\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	return func() [][]string {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var calls [][]string
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			calls = append(calls, strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f"))
		}
		return calls
	}
}

func effectsLogBesideBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(exe), "effects.log")
}

// effectsLinesAfter returns the effects.log lines appended after offset, and removes the file at
// cleanup when this test created it.
func effectsLinesAfter(t *testing.T, path string, offset int64) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSuffix(data[offset:], []byte("\n")), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("effects.log line is not JSON: %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func effectsLogOffset(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if os.IsNotExist(err) {
		t.Cleanup(func() { _ = os.Remove(path) })
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

func TestInertBuildRecordsEffects(t *testing.T) {
	if !inertBuild {
		t.Fatal("inertBuild is false in the afinert build")
	}
	calls := effectsFakeTmux(t)
	logPath := effectsLogBesideBinary(t)
	offset := effectsLogOffset(t, logPath)

	tx := &Tmux{}
	if err := tx.KillSession("af-vt-x"); err != nil {
		t.Errorf("KillSession: %v", err)
	}
	if err := tx.RespawnPane("%9", "true"); err != nil {
		t.Errorf("RespawnPane: %v", err)
	}
	if err := tx.SendKeysRaw("af-vt-x", "C-c"); err != nil {
		t.Errorf("SendKeysRaw: %v", err)
	}

	lines := effectsLinesAfter(t, logPath, offset)
	want := [][2]string{{"kill-session", "af-vt-x"}, {"respawn-pane", "%9"}, {"send-keys", "af-vt-x"}}
	if len(lines) != len(want) {
		t.Fatalf("effects.log gained %d lines, want %d: %v", len(lines), len(want), lines)
	}
	for i, w := range want {
		if lines[i]["op"] != w[0] || lines[i]["target"] != w[1] {
			t.Errorf("line %d = op %v target %v, want %s %s", i, lines[i]["op"], lines[i]["target"], w[0], w[1])
		}
		if lines[i]["v"] != float64(1) || lines[i]["pid"] != float64(os.Getpid()) {
			t.Errorf("line %d lacks v=1 and this process's pid: %v", i, lines[i])
		}
	}

	for _, c := range calls() {
		if c[0] == "kill-session" || c[0] == "respawn-pane" || slices.Equal(c, []string{"send-keys", "-t", "af-vt-x", "C-c"}) {
			t.Errorf("the inert build performed %q", c)
		}
	}
}
