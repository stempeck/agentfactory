package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/formula"
)

// fable-secure keeps findings and working exploits in a workspace that must outlive the agent's
// worktree and must never be committable. An agent always runs in a worktree, where `af root`
// answers with the worktree and `.git` is a file, so the step is run here the way an agent runs it.
func TestFableSecure_WorkspaceOutlivesTheWorktree(t *testing.T) {
	f, err := formula.ParseFile("install_formulas/fable-secure.formula.toml")
	if err != nil {
		t.Fatal(err)
	}
	var setup string
	for _, s := range f.Steps {
		if s.ID != "load-context" {
			continue
		}
		for _, m := range regexp.MustCompile("(?s)```bash\n(.*?)```").FindAllStringSubmatch(s.Description, -1) {
			if strings.Contains(m[1], "SEC=") {
				setup = m[1]
			}
		}
	}
	if setup == "" {
		t.Fatal("load-context no longer has the block that creates the workspace")
	}

	tmp := t.TempDir()
	root, worktree, bin := filepath.Join(tmp, "root"), filepath.Join(tmp, "worktree"), filepath.Join(tmp, "bin")
	run := func(dir string, env []string, name string, args ...string) string {
		t.Helper()
		cmd := exec.Command(name, args...)
		cmd.Dir = dir
		cmd.Env = append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + tmp, "GIT_CONFIG_GLOBAL=/dev/null"}, env...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %v in %s: %v\n%s", name, args, dir, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// What the real `af root` answers: the checkout it is run in.
	if err := os.WriteFile(filepath.Join(bin, "af"), []byte("#!/bin/sh\ngit rev-parse --show-toplevel\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run(tmp, nil, "git", "init", "-q", "root")
	run(root, nil, "git", "-c", "user.name=t", "-c", "user.email=t@localhost", "commit", "-q", "--allow-empty", "-m", "start")
	run(root, nil, "git", "worktree", "add", "-q", worktree)

	inSession := []string{"AF_ROOT=" + root, "AF_WORKTREE=" + worktree}
	run(worktree, inSession, "bash", "-c", setup)

	want := filepath.Join(root, ".security")
	if fi, err := os.Stat(want); err != nil || !fi.IsDir() {
		t.Fatalf("workspace is not at the factory root: it is deleted with the worktree")
	}
	if got := run(worktree, inSession, "bash", "-c", `printf %s "`+f.Vars["security_dir"].Default+`"`); got != want {
		t.Errorf("security_dir resolves to %s in a session, want %s: later steps would look elsewhere", got, want)
	}
	for _, dir := range []string{root, worktree} {
		if err := os.MkdirAll(filepath.Join(dir, ".security"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".security", "poc.md"), []byte("exploit"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out := run(dir, nil, "git", "add", "--dry-run", "-A"); strings.Contains(out, ".security") {
			t.Errorf("git would commit the private workspace from %s: %s", dir, out)
		}
	}
}
