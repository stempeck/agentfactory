package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func telemetryArgv(script, via string) []string {
	if via == "guard" {
		return []string{"/bin/bash", "-c", `[ -x ` + shq(script) + ` ] && ` + shq(script)}
	}
	return []string{script}
}

// TestTelemetryRelaunchLaunchesOnceWhenAbsent is T-4 (issue 934 KR-4): with the telemetry session
// absent, in a factory that has no .runtime/telemetry/ yet, the generated script launches once,
// through the login guard and directly, behind its launch lock.
func TestTelemetryRelaunchLaunchesOnceWhenAbsent(t *testing.T) {
	for _, via := range []string{"direct", "guard"} {
		t.Run(via, func(t *testing.T) {
			r := newRelaunchRig(t)
			r.seedTelemetry("v1.2.0")
			script := r.writeTelemetryScript(freeLoopbackPort(t))
			if r.exists(".runtime/telemetry") {
				t.Fatal("fixture: .runtime/telemetry must not exist before the run")
			}
			out, err := r.run(telemetryArgv(script, via))
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			calls := r.calls()
			if n := countLines(calls, "tmux new-session -s telemetry -d"); n != 1 {
				t.Errorf("tmux new-session count = %d, want 1\ncalls:\n%s\noutput:\n%s", n, strings.Join(calls, "\n"), out)
			}
			if n := countLines(calls, "tmux has-session -t =telemetry"); n != 2 {
				t.Errorf("has-session -t =telemetry count = %d, want 2 (first act, then again under the launch lock)\ncalls:\n%s", n, strings.Join(calls, "\n"))
			}
			if n := countLines(calls, "openobserve --version"); n != 1 {
				t.Errorf("openobserve --version count = %d, want 1", n)
			}
			if !r.exists(".runtime/telemetry/relaunch.lock") {
				t.Error("no .runtime/telemetry/relaunch.lock after a launch: the script must create its lock directory and take the lock")
			}
		})
	}

	t.Run("no_telemetry_run_rewrites_existing_script", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedTelemetry("v1.2.0")
		old := "#!/bin/bash\necho stale telemetry relaunch script\n"
		r.write(".agentfactory/telemetry/relaunch.sh", old)
		if err := os.Chmod(filepath.Join(r.root, ".agentfactory/telemetry/relaunch.sh"), 0o755); err != nil {
			t.Fatal(err)
		}
		out := runRefreshRelaunchScripts(t, r, "WITH_TELEMETRY=false", freePortAssignment(t, "TELEMETRY_PORT"))
		script := filepath.Join(r.root, ".agentfactory/telemetry/relaunch.sh")
		data, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) == old {
			t.Fatalf("a --no-telemetry run left the old telemetry script in place; output:\n%s", out)
		}
		r.resetLog()
		runOut, err := r.run([]string{script})
		if err != nil {
			t.Fatalf("%v\n%s", err, runOut)
		}
		if n := countLines(r.calls(), "tmux new-session -s telemetry -d"); n != 1 {
			t.Errorf("the rewritten script launched %d times, want 1\n%s", n, runOut)
		}
	})
}

// TestTelemetryRelaunchRefusesOlderOrUnreadableVersion is T-5 (issue 934 KR-5, C-5): an installed
// OpenObserve older than the data directory's marker, or one whose version cannot be read, is never
// started. The equal and newer cases are the controls that prove the comparison itself runs.
func TestTelemetryRelaunchRefusesOlderOrUnreadableVersion(t *testing.T) {
	cases := []struct {
		name, installed string
		launches        int
	}{
		{"older", "v1.2.0", 0},
		{"unreadable", "", 0},
		{"equal", "v9.9.9", 1},
		{"newer", "v10.0.0", 1},
	}
	for _, c := range cases {
		for _, via := range []string{"direct", "guard"} {
			t.Run(c.name+"_"+via, func(t *testing.T) {
				r := newRelaunchRig(t)
				r.seedTelemetry("v9.9.9")
				script := r.writeTelemetryScript(freeLoopbackPort(t))
				out, err := r.run(telemetryArgv(script, via), "STUB_OO_VERSION="+c.installed)
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				if n := countLines(r.calls(), "tmux new-session"); n != c.launches {
					t.Errorf("installed %q against marker v9.9.9: %d launches, want %d\noutput:\n%s", c.installed, n, c.launches, out)
				}
				if c.launches == 0 && !strings.Contains(out, "is older than v9.9.9, the build that last opened the telemetry data dir — refusing to relaunch (factory unaffected)") {
					t.Errorf("the refusal text changed:\n%s", out)
				}
			})
		}
	}
}

// TestTelemetryRelaunchExactSessionMatch pins the exact-match session check: a session whose name
// merely starts with "telemetry" must not stop the relaunch of the real one.
func TestTelemetryRelaunchExactSessionMatch(t *testing.T) {
	r := newRelaunchRig(t)
	r.seedTelemetry("")
	r.sessionUp("telemetry-foo")
	script := r.writeTelemetryScript(freeLoopbackPort(t))
	out, err := r.run([]string{script})
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := countLines(r.calls(), "tmux new-session -s telemetry -d"); n != 1 {
		t.Errorf("with only telemetry-foo running, the telemetry script launched %d times, want 1 (a prefix match "+
			"took telemetry-foo for the backend)\ncalls:\n%s", n, strings.Join(r.calls(), "\n"))
	}
}
