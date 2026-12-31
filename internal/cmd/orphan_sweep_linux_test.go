//go:build linux

package cmd

import (
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stempeck/agentfactory/internal/session"
)

// TestReadClaudeLaunches_RealChild drives the real /proc reader against a child of this test whose
// argv carries the launch command. The child blocks on a builtin read, so closing its stdin ends
// it without a signal and without leaving a grandchild behind.
func TestReadClaudeLaunches_RealChild(t *testing.T) {
	root := sweepFactory(t)
	child := exec.Command("/bin/sh", append([]string{"-c", "read -r _"}, strings.Fields(session.LaunchCommand)...)...)
	child.Env = []string{"AF_ROOT=" + root}
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatalf("starting the child: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan struct{})
		go func() { _ = child.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = child.Process.Kill()
			<-done
		}
	})

	cands, err := readClaudeLaunches()
	if err != nil {
		t.Fatalf("readClaudeLaunches: %v", err)
	}
	if got := selectFactoryLaunches(cands, root); !slices.Equal(got, []int{child.Process.Pid}) {
		t.Fatalf("selected %v from %d candidate(s), want exactly the child [%d]", got, len(cands), child.Process.Pid)
	}
}
