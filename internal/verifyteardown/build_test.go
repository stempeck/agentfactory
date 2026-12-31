//go:build verifyteardown && linux

package verifyteardown

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// harnessCmd is the one constructor of every process the harness starts. The environment is
// always explicit, because a nil Env would hand the implementer's agent environment to a decoy.
// Each process leads its own group, so a bound can end it with everything it started.
func harnessCmd(env []string, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.Command(name, args...)
	cmd.Env = append([]string{}, env...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func killGroup(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

type outcome struct {
	Code     int
	TimedOut bool
	Out      string
	Err      error
}

func (o outcome) ok() bool { return o.Err == nil && !o.TimedOut && o.Code == 0 }

func (o outcome) String() string {
	switch {
	case o.Err != nil:
		return fmt.Sprintf("error %v; output: %s", o.Err, o.Out)
	case o.TimedOut:
		return "timed out; output: " + o.Out
	}
	return fmt.Sprintf("exit %d; output: %s", o.Code, o.Out)
}

// finish waits for a started command under a bound; past it the command's whole group is killed.
func finish(cmd *exec.Cmd, out *bytes.Buffer, bound time.Duration) outcome {
	var timedOut atomic.Bool
	timer := time.AfterFunc(bound, func() {
		timedOut.Store(true)
		_ = killGroup(cmd)
	})
	err := cmd.Wait()
	timer.Stop()
	o := outcome{Code: cmd.ProcessState.ExitCode(), TimedOut: timedOut.Load(), Out: out.String()}
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		o.Err = err
	}
	return o
}

func runBounded(cmd *exec.Cmd, stdin string, bound time.Duration) outcome {
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if err := cmd.Start(); err != nil {
		return outcome{Code: -1, Err: err}
	}
	return finish(cmd, &out, bound)
}

// lookPathIn is `command -v` under a given PATH, without the harness's own.
func lookPathIn(path, name string) string {
	for _, dir := range filepath.SplitList(path) {
		candidate := filepath.Join(dir, name)
		if fi, err := os.Stat(candidate); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

// goEnv is the base env plus the pins that keep builds on the shared caches and off the stage's
// scratch HOME.
func (h *harness) goEnv(st *stage) []string {
	return append(slices.Clone(st.env),
		"GOMODCACHE="+h.goModCache, "GOCACHE="+h.goCache,
		"GOTMPDIR="+filepath.Join(h.run, "gotmp"), "CGO_ENABLED=0")
}

func (h *harness) goRun(st *stage, dir string, args ...string) (string, error) {
	o := runBounded(harnessCmd(h.goEnv(st), dir, h.goBin, args...), "", buildBound)
	if !o.ok() {
		return o.Out, fmt.Errorf("go %s in %s: %s", strings.Join(args, " "), dir, o)
	}
	return o.Out, nil
}

// buildStage builds the stage's af, its c6route test binary and its stub claude. The test
// binaries come from the tested checkout for every stage: the merge base has no harness.
func (h *harness) buildStage(st *stage) error {
	afReal := filepath.Join(st.dir, "bin", "af.real")
	if st.installedBin != "" {
		if err := os.Symlink(st.installedBin, afReal); err != nil {
			return err
		}
	} else {
		args := []string{"build"}
		if st.inert {
			args = append(args, "-tags", "afinert")
		}
		args = append(args, "-ldflags", "-X main.sourceRoot="+filepath.Join(st.dir, "src"), "-o", afReal, "./cmd/af")
		if _, err := h.goRun(st, st.checkout, args...); err != nil {
			return err
		}
	}
	m, err := h.goRun(st, st.dir, "version", "-m", afReal)
	if err != nil {
		return err
	}
	st.goVersionM = m
	st.facts = parseGoVersionM(m)
	switch st.name {
	case stageInert:
		err = checkBinaryRevision(m, h.rev, true)
	case stageLive:
		err = checkBinaryRevision(m, h.rev, false)
	}
	if err != nil {
		return fmt.Errorf("%s binary %s: %w", st.name, afReal, err)
	}
	for out, pkg := range map[string]string{
		filepath.Join(st.dir, "bin", "c6route.test"): "./internal/verifyteardown/c6route",
		filepath.Join(st.dir, "stubbin", "claude"):   "./internal/verifyteardown/stubclaude",
	} {
		if _, err := h.goRun(st, h.revCheckout, "test", "-c", "-tags", "verifyteardown", "-o", out, pkg); err != nil {
			return err
		}
	}
	return nil
}

type binFacts struct {
	Revision, Modified string
	Tags               []string
}

func parseGoVersionM(out string) binFacts {
	var f binFacts
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(strings.TrimSpace(line), "\t")
		if len(fields) < 2 || fields[0] != "build" {
			continue
		}
		kv := fields[1]
		if v, ok := strings.CutPrefix(kv, "vcs.revision="); ok {
			f.Revision = v
		} else if v, ok := strings.CutPrefix(kv, "vcs.modified="); ok {
			f.Modified = v
		} else if v, ok := strings.CutPrefix(kv, "-tags="); ok {
			f.Tags = strings.Split(v, ",")
		}
	}
	return f
}

// checkBinaryRevision is what the default-server cells' safety rests on: the afinert tag decides
// whether a stop is recorded or performed.
func checkBinaryRevision(goVersionM, wantRev string, wantInert bool) error {
	f := parseGoVersionM(goVersionM)
	switch {
	case f.Revision == "":
		return fmt.Errorf("no vcs.revision in go version -m")
	case f.Modified != "false":
		return fmt.Errorf("vcs.modified=%q, want false", f.Modified)
	case f.Revision != wantRev:
		return fmt.Errorf("vcs.revision=%s, want %s", f.Revision, wantRev)
	}
	if inert := slices.Contains(f.Tags, "afinert"); inert != wantInert {
		return fmt.Errorf("afinert tag present=%v, want %v", inert, wantInert)
	}
	return nil
}
