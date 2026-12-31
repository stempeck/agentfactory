//go:build linux

package tmuxisolation

import (
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestServerGoneTreatsZombieAsGone: the end-of-run wait must not depend on PID 1 reaping the
// daemonized server, so a dead-but-unreaped process counts as gone.
func TestServerGoneTreatsZombieAsGone(t *testing.T) {
	if serverGone(os.Getpid()) {
		t.Fatal("a live process reported gone")
	}
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for {
		if state, _, ok := procStat(pid); ok && state == "Z" {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Wait()
			t.Fatal("child never became a zombie")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !serverGone(pid) {
		t.Error("an unreaped dead process was not reported gone")
	}
	_ = cmd.Wait()
	if !serverGone(pid) {
		t.Error("a reaped process was not reported gone")
	}
}
