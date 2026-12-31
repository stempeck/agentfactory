// Command flock takes an flock(2) lock the way util-linux flock(1) does, for the forms the
// generated relaunch scripts and their tests use: `flock [-n | -w secs] <fd>` and
// `flock [-n | -w secs] <file> -c <command>`. Vanilla macOS ships no flock(1), so the quickstart
// tests put this build on their hermetic PATH there, and the scripts' lock paths run on every OS.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	exitConflict = 1
	exitUsage    = 64
	exitNoInput  = 66
	exitOSErr    = 71
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	how := syscall.LOCK_EX
	var timeout time.Duration
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "-n", "--nonblock":
			how |= syscall.LOCK_NB
		case "-w", "--timeout":
			if len(args) < 2 {
				return usage("-w needs a number of seconds")
			}
			secs, err := strconv.ParseFloat(args[1], 64)
			if err != nil || secs < 0 {
				return usage("invalid timeout " + strconv.Quote(args[1]))
			}
			timeout = time.Duration(secs * float64(time.Second))
			if timeout == 0 {
				how |= syscall.LOCK_NB
			}
			args = args[1:]
		default:
			return usage("unsupported option " + args[0])
		}
		args = args[1:]
	}
	switch len(args) {
	case 0:
		return usage("missing file descriptor or file")
	case 1:
		fd, err := strconv.Atoi(args[0])
		if err != nil {
			return usage("missing command for lock file " + args[0])
		}
		return lock(fd, how, timeout)
	}
	command := args[1:]
	if command[0] == "-c" {
		if len(command) != 2 {
			return usage("-c takes exactly one command string")
		}
		command = []string{shell(), "-c", command[1]}
	}
	f, err := os.OpenFile(args[0], os.O_RDONLY|os.O_CREATE, 0o666)
	if err != nil {
		fmt.Fprintf(os.Stderr, "flock: cannot open lock file %s: %v\n", args[0], err)
		return exitNoInput
	}
	if rc := lock(int(f.Fd()), how, timeout); rc != 0 {
		return rc
	}
	return runHoldingLock(command)
}

// lock waits on the flock in a goroutine so the -w deadline can end the process while the
// request is still blocked; the kernel drops the pending request when the process exits.
func lock(fd, how int, timeout time.Duration) int {
	done := make(chan error, 1)
	go func() {
		for {
			err := syscall.Flock(fd, how)
			// The Go runtime's preemption signal interrupts a blocking flock.
			if !errors.Is(err, syscall.EINTR) {
				done <- err
				return
			}
		}
	}()
	var expired <-chan time.Time
	if timeout > 0 {
		expired = time.After(timeout)
	}
	select {
	case err := <-done:
		switch {
		case err == nil:
			return 0
		case errors.Is(err, syscall.EWOULDBLOCK):
			return exitConflict
		default:
			fmt.Fprintf(os.Stderr, "flock: %d: %v\n", fd, err)
			return exitOSErr
		}
	case <-expired:
		return exitConflict
	}
}

func runHoldingLock(command []string) int {
	cmd := exec.Command(command[0], command[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exitErr):
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			return 128 + int(status.Signal())
		}
		return exitErr.ExitCode()
	default:
		fmt.Fprintf(os.Stderr, "flock: failed to execute %s: %v\n", command[0], err)
		return exitOSErr
	}
}

func shell() string {
	if sh := os.Getenv("SHELL"); sh != "" {
		return sh
	}
	return "/bin/sh"
}

func usage(msg string) int {
	fmt.Fprintf(os.Stderr, "flock: %s\n", msg)
	return exitUsage
}
