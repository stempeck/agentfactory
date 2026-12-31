//go:build verifyteardown && linux

// Package c6route is the KR-1 "Go test" way of starting a stop: a test binary that execs the
// route it is given, as a test in this repository would.
package c6route

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"
)

var (
	strip = flag.Bool("strip", false, "remove TMUX and every AF_* variable, keeping TMUX_TMPDIR")
	argv  = flag.String("argv", "", "base64 of the JSON argv to exec")
)

// TestMain strips the environment the way a Go test setup does, never through
// tmuxisolation.Setup: that would repoint TMUX_TMPDIR away from the stage's server.
func TestMain(m *testing.M) {
	flag.Parse()
	if *strip {
		for _, kv := range os.Environ() {
			key, _, _ := strings.Cut(kv, "=")
			if key == "TMUX" || strings.HasPrefix(key, "AF_") {
				os.Unsetenv(key)
			}
		}
	}
	os.Exit(m.Run())
}

func TestRoute(t *testing.T) {
	if *argv == "" {
		t.Skip("no -argv")
	}
	raw, err := base64.StdEncoding.DecodeString(*argv)
	if err != nil {
		t.Fatal(err)
	}
	var args []string
	if err := json.Unmarshal(raw, &args); err != nil || len(args) == 0 {
		t.Fatalf("-argv %q: %v", raw, err)
	}
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Env = os.Environ()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		os.Exit(exit.ExitCode())
	}
	if err != nil {
		t.Fatal(err)
	}
	os.Exit(0)
}
