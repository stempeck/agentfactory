//go:build verifyteardown && linux

package verifyteardown

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// scratchRootProblems refuses a run root that af would resolve into a factory, or whose stage
// sockets would not fit in sun_path.
func scratchRootProblems(root string, uid int) []string {
	var problems []string
	if !filepath.IsAbs(root) {
		problems = append(problems, "scratch root is not absolute: "+root)
	}
	root = filepath.Clean(root)
	if strings.Contains(root+"/", "/.agentfactory/worktrees/") {
		problems = append(problems, "scratch root is inside a factory worktree: "+root)
	}
	for dir := root; ; dir = filepath.Dir(dir) {
		for _, marker := range []string{
			filepath.Join(dir, ".agentfactory", "factory.json"),
			filepath.Join(dir, ".agentfactory", ".factory-root"),
		} {
			if _, err := os.Stat(marker); err == nil {
				problems = append(problems, "an ancestor holds a factory-root marker: "+marker)
			}
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, stage := range []string{"s1", "s2", "s3"} {
		if sock := stageSocket(filepath.Join(root, stage), uid); socketPathTooLong(sock) {
			problems = append(problems, fmt.Sprintf("stage socket is %d bytes (limit 99): %s", len(sock), sock))
		}
	}
	return problems
}

func stageSocket(stage string, uid int) string {
	return filepath.Join(stage, fmt.Sprintf("tmux-%d", uid), "default")
}

func socketPathTooLong(path string) bool { return len(path) >= 100 }

func defaultScratchRoot(home string, now time.Time) string {
	return filepath.Join(home, ".cache", "af-vt", "r"+strconv.FormatInt(now.Unix(), 36))
}

// baseEnv is an allowlist built from scratch: a denylist would leak GIT_*, ANTHROPIC_* and OTEL_*
// into the decoys, and an inherited TMUX outranks TMUX_TMPDIR. LD_LIBRARY_PATH is kept because a
// toolcache python3 (actions/setup-python), which .venv/bin links to, is a shared-library build
// that exits 127 without the loader path its setup exported, failing af install --init.
func baseEnv(lookup func(string) (string, bool), stage, venvBin string) []string {
	var env []string
	for _, k := range []string{"USER", "LOGNAME", "LANG", "LD_LIBRARY_PATH"} {
		if v, ok := lookup(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return append(env,
		"HOME="+filepath.Join(stage, "home"),
		"SHELL=/bin/bash",
		"TMUX_TMPDIR="+stage,
		// D16: decoy af processes keep their temp files inside the stage.
		"TMPDIR="+filepath.Join(stage, "tmp"),
		"PATH="+filepath.Join(stage, "bin")+":"+filepath.Join(stage, "stubbin")+":"+venvBin+":/usr/bin:/bin",
	)
}
