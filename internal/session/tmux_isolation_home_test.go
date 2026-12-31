//go:build !integration

package session

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestTmuxIsolationHomeIsPrivate(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not on PATH")
	}
	dir := os.Getenv("TMUX_TMPDIR")
	if dir == "" {
		t.Fatal("TMUX_TMPDIR is unset: tmuxisolation.Setup did not run")
	}
	out, err := exec.Command("tmux", "show-environment", "-g", "HOME").CombinedOutput()
	if err != nil {
		t.Fatalf("no private tmux server answers show-environment; Setup must start it with HOME=%s: %v\n%s", dir, err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "HOME="+dir {
		t.Fatalf("private tmux server has %q, want HOME=%s: its panes are login shells and would run the operator's login guards", got, dir)
	}
	opt, err := exec.Command("tmux", "show-options", "-s", "exit-empty").CombinedOutput()
	if err != nil || strings.TrimSpace(string(opt)) != "exit-empty off" {
		t.Fatalf("private tmux server exit-empty = %q (err %v), want off: an empty server would exit and a later command would restart it with the real HOME", opt, err)
	}
}
