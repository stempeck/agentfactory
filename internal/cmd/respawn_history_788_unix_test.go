//go:build unix && !integration

package cmd

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
)

const c788DeadStderrChildRoot = "AF_TEST_C788_DEAD_STDERR_ROOT"

// TestRespawnSession_FailedClearOnADeadHookStderrStillRecordsTheRecycle reproduces the compact-handoff route,
// where af runs as Claude's PreCompact hook with fd 2 on a socket to the claude process that respawn-pane -k
// kills. A child af gets such a socket as fd 2, and its peer closes at the instant of the respawn.
func TestRespawnSession_FailedClearOnADeadHookStderrStillRecordsTheRecycle(t *testing.T) {
	if root := os.Getenv(c788DeadStderrChildRoot); root != "" {
		c788RespawnWithDeadStderr(t, root)
		return
	}
	root := t.TempDir()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatalf("socketpair: %v", err)
	}
	// Without close-on-exec the child inherits a second copy of the peer, which keeps the socket readable
	// after the child closes fd 3: no write would SIGPIPE and the test would pass vacuously.
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	stderr, peer := os.NewFile(uintptr(fds[0]), "child-stderr"), os.NewFile(uintptr(fds[1]), "child-stderr-peer")
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.timeout=60s")
	cmd.Env = append(os.Environ(), c788DeadStderrChildRoot+"="+root)
	cmd.Stderr, cmd.ExtraFiles = stderr, []*os.File{peer}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the child: %v", err)
	}
	_ = stderr.Close()
	_ = peer.Close()
	waitErr := cmd.Wait()
	if ws, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		t.Fatalf("af was killed by %v after the respawn, so the recycle went unrecorded", ws.Signal())
	}
	if waitErr != nil {
		t.Fatalf("child af: %v", waitErr)
	}
	lines := c788RecordLines(t, root)
	if len(lines) != 1 || lines[0]["outcome"] != "respawned" {
		t.Fatalf("recovery log = %v, want exactly one respawned recycle", lines)
	}
	if got, _ := lines[0]["clear_history_error"].(string); got == "" {
		t.Errorf("the recycle record does not carry the clear error: %v", lines[0])
	}
}

func c788RespawnWithDeadStderr(t *testing.T, root string) {
	// fd 3 is the parent's ExtraFiles peer; close-on-exec keeps a copy out of anything the respawn path
	// execs, so closing it here leaves fd 2 with no reader.
	syscall.CloseOnExec(3)
	peer := os.NewFile(3, "child-stderr-peer")
	mock := &mockTmux{clearErr: errors.New("c788 clear-history failed"), onRespawn: func() { _ = peer.Close() }}
	opts := c788RespawnOpts(t, mock)
	opts.FactoryRoot = root
	if err := respawnSession(opts); err != nil {
		t.Fatalf("respawnSession: %v", err)
	}
}
