//go:build unix

package tmuxisolation

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// openLifeline opens the FIFO the holder reads read-write, so this process is its only writer and
// the open never blocks. Go opens it close-on-exec, so no child inherits it, and the kernel closes
// it however this process ends.
func openLifeline(dir string) (*os.File, error) {
	fifo := filepath.Join(dir, lifelineName)
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		return nil, err
	}
	return os.OpenFile(fifo, os.O_RDWR, 0)
}

// serverGone counts a zombie as gone, so the end-of-run wait never depends on PID 1 reaping the
// daemonized server. A server's comm, "(tmux: server)", contains a space, so the state is read
// after the last ')'.
func serverGone(pid int) bool {
	if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
		return true
	}
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	return i >= 0 && strings.HasPrefix(strings.TrimSpace(s[i+1:]), "Z")
}
