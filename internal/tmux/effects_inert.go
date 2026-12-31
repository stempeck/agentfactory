//go:build afinert

package tmux

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const inertBuild = true

// EffectsLogPath is located from the binary, not the environment, so an `env -i` caller cannot hide
// it. Only the directory is resolved: install --agents and plugin install re-exec from a copy placed
// beside the binary, and that copy has already removed itself when the refusal is recorded.
func EffectsLogPath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(exe))
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "effects.log"), nil
}

// AppendInertEffect writes rec as one JSON line in one Write, so concurrent af processes never
// interleave a record. A failure is returned rather than swallowed: a missing record must show up
// as a failed call, never as a silent effect.
func AppendInertEffect(rec map[string]any) error {
	path, err := EffectsLogPath()
	if err != nil {
		return err
	}
	exe, _ := os.Executable()
	server := environValues("TMUX_TMPDIR", "TMUX")
	rec["v"] = 1
	rec["time"] = time.Now().UTC().Format(time.RFC3339Nano)
	rec["pid"] = os.Getpid()
	rec["ppid"] = os.Getppid()
	rec["exe"] = exe
	rec["server"] = "tmpdir=" + server[0] + " tmux=" + server[1]
	line, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(line, '\n'))
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// environValues reads the process environment as a whole: the library env-read rule permits
// os.Environ and forbids per-key reads in this package.
func environValues(keys ...string) []string {
	values := make([]string, len(keys))
	for _, kv := range os.Environ() {
		for i, key := range keys {
			if v, ok := strings.CutPrefix(kv, key+"="); ok {
				values[i] = v
			}
		}
	}
	return values
}

func (t *Tmux) effect(args ...string) (string, error) {
	target := targetFromArgs(args)
	return "", AppendInertEffect(map[string]any{"op": args[0], "target": target,
		"owner_root": t.recordedRoot(target), "argv": args})
}

// recordedRoot is read-only. A target starting with % is a pane id, which is what RespawnPane
// receives from TMUX_PANE; anything else is a session name.
func (t *Tmux) recordedRoot(target string) string {
	if target == "" {
		return ""
	}
	session := target
	if strings.HasPrefix(target, "%") {
		name, err := t.run("display-message", "-p", "-t", target, "#{session_name}")
		if err != nil || name == "" {
			return ""
		}
		session = name
	}
	root, err := t.GetEnvironment("="+session, "AF_ROOT")
	if err != nil {
		return ""
	}
	return root
}
