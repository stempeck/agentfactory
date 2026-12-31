//go:build verifyteardown && linux

// Package stubclaude is the decoy panes' claude. It is a Go test binary rather than a script so
// that tmux reads its pane command as claude, which IsClaudeRunning requires; a script reads as
// bash, and every decoy would then look like a crashed agent.
package stubclaude

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// TestMain never hands control to the testing package, whose flag parsing would reject the
// launch flags a session passes.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "--version" {
		os.Exit(0)
	}
	os.Exit(serve())
}

func serve() int {
	// A Claude session survives one Ctrl-C, and af's Stop sends exactly that before it kills the
	// session. Notify, not Ignore: an ignored signal would be inherited by the hand-off child.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGINT)
	exe, err := os.Executable()
	if err != nil {
		return 1
	}
	reg := filepath.Join(filepath.Dir(exe), "..", "stubs")
	// Outside a stage, for example under a plain go test ./..., there is no registry and nothing
	// to serve.
	if _, err := os.Stat(reg); err != nil {
		return 0
	}
	base := filepath.Join(reg, strconv.Itoa(os.Getpid()))
	ctl := base + ".ctl"
	if err := syscall.Mkfifo(ctl, 0o600); err != nil {
		return 1
	}
	defer os.Remove(ctl)
	argv, err := json.Marshal(os.Args)
	if err != nil {
		return 1
	}
	if err := os.WriteFile(base+".argv", argv, 0o644); err != nil {
		return 1
	}
	// The pid file is written last and renamed into place: the harness takes its appearance to
	// mean the control FIFO is ready.
	if err := os.WriteFile(base+".pid.tmp", []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		return 1
	}
	if err := os.Rename(base+".pid.tmp", base+".pid"); err != nil {
		return 1
	}
	// Opened read-write so the loop never sees EOF between two writers.
	fifo, err := os.OpenFile(ctl, os.O_RDWR, 0)
	if err != nil {
		return 1
	}
	defer fifo.Close()
	lines := bufio.NewScanner(fifo)
	for lines.Scan() {
		verb, arg, _ := strings.Cut(strings.TrimSpace(lines.Text()), " ")
		switch verb {
		case "exit":
			return 0
		case "run":
			child := exec.Command("/bin/bash", "-c", arg)
			// The command runs as this agent's child, as a tool call would, so it carries the
			// pane's environment.
			child.Env = syscall.Environ()
			child.Stdin, child.Stdout, child.Stderr = os.Stdin, os.Stdout, os.Stderr
			_ = child.Run()
		}
	}
	return 0
}
