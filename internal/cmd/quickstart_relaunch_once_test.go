package cmd

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestGatewayRelaunchLaunchesOnceWhenAbsent is T-3 (issue 934 KR-3, C-2): with the gateway session
// absent the generated script launches exactly once, behind its launch lock and port check, and
// every refusal still stops it before the launch.
func TestGatewayRelaunchLaunchesOnceWhenAbsent(t *testing.T) {
	const lock = ".runtime/gateway/relaunch.lock"
	launchedOnce := func(t *testing.T, r *relaunchRig, out string) {
		t.Helper()
		calls := r.calls()
		if n := countLines(calls, "tmux new-session -d -s litellm"); n != 1 {
			t.Errorf("tmux new-session count = %d, want 1\ncalls:\n%s\noutput:\n%s", n, strings.Join(calls, "\n"), out)
		}
		if n := countLines(calls, "litellm --version"); n != 1 {
			t.Errorf("litellm --version count = %d, want 1 (one identity computation per launch)\ncalls:\n%s", n, strings.Join(calls, "\n"))
		}
		if n := countLines(calls, "tmux has-session -t =litellm"); n != 2 {
			t.Errorf("has-session -t =litellm count = %d, want 2 (first act, then again under the launch lock)\ncalls:\n%s", n, strings.Join(calls, "\n"))
		}
		if !r.exists(lock) {
			t.Errorf("no %s after a launch: the launch lock was never taken", lock)
		}
		if !r.exists(".runtime/gateway/launch.json") {
			t.Error("no launch record after a launch")
		}
	}
	refused := func(t *testing.T, r *relaunchRig, out string, wantWarnings int) {
		t.Helper()
		calls := r.calls()
		if n := countLines(calls, "tmux new-session"); n != 0 {
			t.Errorf("tmux new-session count = %d, want 0 (refused)\ncalls:\n%s\noutput:\n%s", n, strings.Join(calls, "\n"), out)
		}
		if r.exists(".runtime/gateway/launch.json") {
			t.Error("a refused run wrote a launch record")
		}
		if n := warningLines(out); n != wantWarnings {
			t.Errorf("warning: line count = %d, want %d; output:\n%s", n, wantWarnings, out)
		}
	}

	for _, mode := range []string{"api-key", "codex-subscription"} {
		for _, via := range []string{"direct", "guard"} {
			t.Run(mode+"_"+via+"_launches_once", func(t *testing.T) {
				r := newRelaunchRig(t)
				r.seedGateway(mode)
				script := r.writeGatewayScript(freeLoopbackPort(t))
				argv := []string{script}
				if via == "guard" {
					argv = []string{"/bin/bash", "-c", shq(script)}
				}
				out, err := r.run(argv)
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				launchedOnce(t, r, out)
				data, err := os.ReadFile(filepath.Join(r.root, ".runtime/gateway/launch.json"))
				if err != nil {
					t.Fatal(err)
				}
				var rec map[string]any
				if err := json.Unmarshal(data, &rec); err != nil {
					t.Fatalf("launch record is not JSON: %v\n%s", err, data)
				}
				if pid, ok := rec["pane_pid"].(float64); !ok || pid != 4242 {
					t.Errorf("launch record pane_pid = %#v, want the JSON number 4242", rec["pane_pid"])
				}
			})
		}
	}

	t.Run("held_listener_refuses", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(l.Addr().(*net.TCPAddr).Port)
		out, _ := r.run([]string{script})
		refused(t, r, out, 1)
	})

	t.Run("concurrent_runs_launch_once", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		block := filepath.Join(r.scr, "block")
		a, aOut := r.start([]string{script}, "STUB_NEW_SESSION_BLOCK="+block)
		waitForFile(t, block+".started", 10*time.Second)
		b, bOut := r.start([]string{script}, "STUB_NEW_SESSION_BLOCK="+block)
		bDone := make(chan struct{})
		go func() { _ = b.Wait(); close(bDone) }()
		select {
		case <-bDone:
		case <-time.After(5 * time.Second):
			t.Error("the second run was still running 5s after it started: it must stop at the held launch lock, not wait for it")
		}
		if err := os.WriteFile(block+".release", nil, 0o644); err != nil {
			t.Fatal(err)
		}
		_ = a.Wait()
		<-bDone
		calls := r.calls()
		if n := countLines(calls, "tmux new-session"); n != 1 {
			aText, _ := os.ReadFile(aOut)
			bText, _ := os.ReadFile(bOut)
			t.Errorf("two concurrent runs issued %d tmux new-session, want 1 (the second must stop at the launch lock)\ncalls:\n%s\nA:\n%s\nB:\n%s",
				n, strings.Join(calls, "\n"), aText, bText)
		}
		if n := countLines(calls, "litellm --version"); n != 1 {
			t.Errorf("two concurrent runs probed litellm %d times, want 1", n)
		}
	})

	t.Run("lock_free_while_launched_child_lives", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		pidFile := filepath.Join(r.scr, "daemon.pid")
		realStub := filepath.Join(r.bin, "tmux")
		stub, err := os.ReadFile(realStub)
		if err != nil {
			t.Fatal(err)
		}
		daemonized := strings.Replace(string(stub), `mkdir "$TMUX_STATE_DIR/$name"`,
			`sleep 30 </dev/null >/dev/null 2>&1 & echo $! > "$STUB_DAEMON_PID"; mkdir "$TMUX_STATE_DIR/$name"`, 1)
		if err := os.WriteFile(realStub, []byte(daemonized), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if data, err := os.ReadFile(pidFile); err == nil {
				if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		})
		if out, err := r.run([]string{script}, "STUB_DAEMON_PID="+pidFile); err != nil {
			t.Fatalf("first run: %v\n%s", err, out)
		}
		waitForFile(t, pidFile, 5*time.Second)
		if !r.exists(lock) {
			t.Fatalf("no %s after the first launch: the launch lock was never taken, so this proves nothing", lock)
		}
		if err := os.RemoveAll(filepath.Join(r.state, "litellm")); err != nil {
			t.Fatal(err)
		}
		r.resetLog()
		out, err := r.run([]string{script}, "STUB_DAEMON_PID="+filepath.Join(r.scr, "daemon2.pid"))
		if err != nil {
			t.Fatalf("second run: %v\n%s", err, out)
		}
		if n := countLines(r.calls(), "tmux new-session"); n != 1 {
			t.Errorf("with the first launch's tmux child still alive, a second run launched %d times, want 1: "+
				"the child kept the launch lock (fd 9 not closed on the tmux command)\ncalls:\n%s", n, strings.Join(r.calls(), "\n"))
		}
		if data, err := os.ReadFile(filepath.Join(r.scr, "daemon2.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})

	t.Run("lock_free_after_run_killed_mid_probe", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		wait := filepath.Join(r.scr, "probe")
		t.Cleanup(func() { _ = os.WriteFile(wait+".release", nil, 0o644) })
		a, _ := r.start([]string{script}, "STUB_LITELLM_PROBE_WAIT="+wait)
		waitForFile(t, wait+".started", 10*time.Second)
		if err := a.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		_ = a.Wait()
		if !r.exists(lock) {
			t.Fatalf("no %s while the probe ran: the probe must run behind the launch lock, or this proves nothing", lock)
		}
		r.resetLog()
		out, err := r.run([]string{script})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if n := countLines(r.calls(), "tmux new-session"); n != 1 {
			t.Errorf("after a run was killed while its probe still ran, the next run launched %d times, want 1: "+
				"the orphaned probe kept the launch lock\ncalls:\n%s\noutput:\n%s", n, strings.Join(r.calls(), "\n"), out)
		}
	})

	t.Run("no_flock_still_launches_once", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		r.dropTool("flock")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, err := r.run([]string{script})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if n := countLines(r.calls(), "tmux new-session"); n != 1 {
			t.Errorf("without flock: tmux new-session count = %d, want 1\n%s", n, out)
		}
		if r.exists(lock) {
			t.Errorf("without flock the script still created %s", lock)
		}
		r.resetLog()
		out, _ = r.run([]string{script})
		if n := countLines(r.calls(), "tmux new-session"); n != 0 {
			t.Errorf("without flock, a run with the session present launched again (%d)\n%s", n, out)
		}
	})

	t.Run("missing_litellm_warns", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		r.dropTool("litellm")
		out, _ := r.run([]string{script})
		refused(t, r, out, 1)
	})

	t.Run("empty_master_key_warns", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		r.write(".agentfactory/secrets/litellm.key", "")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, _ := r.run([]string{script})
		refused(t, r, out, 1)
	})

	t.Run("empty_version_warns_and_records_nothing", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, _ := r.run([]string{script}, "STUB_LITELLM_VERSION=")
		refused(t, r, out, 1)
	})

	t.Run("unopenable_lock_warns", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		r.mkdir(lock)
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, _ := r.run([]string{script})
		refused(t, r, out, 1)
	})

	t.Run("missing_handle_refuses", func(t *testing.T) {
		for mode, handle := range map[string]string{
			"api-key":            ".agentfactory/secrets/openai.key",
			"codex-subscription": ".agentfactory/secrets/chatgpt/auth.json",
		} {
			r := newRelaunchRig(t)
			r.seedGateway(mode)
			if err := os.Remove(filepath.Join(r.root, handle)); err != nil {
				t.Fatal(err)
			}
			script := r.writeGatewayScript(freeLoopbackPort(t))
			out, _ := r.run([]string{script})
			refused(t, r, out, 1)
			if !strings.Contains(out, "missing") {
				t.Errorf("%s: the handle refusal text changed: %s", mode, out)
			}
			if n := countLines(r.calls(), "litellm --version"); n != 0 {
				t.Errorf("%s: litellm --version ran %d time(s) before the handle refusal, want 0\ncalls:\n%s", mode, n, strings.Join(r.calls(), "\n"))
			}
		}
	})

	t.Run("held_lock_without_wait_is_silent_and_prompt", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		holdRelaunchLock(t, r, 8)
		start := time.Now()
		out, err := r.run([]string{script})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if el := time.Since(start); el > 5*time.Second {
			t.Errorf("a run without --wait blocked %v on a held lock; login shells and af up must not wait", el)
		}
		if strings.TrimSpace(out) != "" {
			t.Errorf("a run without --wait printed at a held lock; every login shell and watchdog tick would show it: %q", out)
		}
		if n := countLines(r.calls(), "tmux new-session"); n != 0 {
			t.Errorf("tmux new-session count = %d, want 0", n)
		}
	})

	t.Run("wait_launches_once_the_holder_releases", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		holdRelaunchLock(t, r, 2)
		out, err := r.run([]string{script, "--wait"})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		launchedOnce(t, r, out)
	})

	t.Run("wait_timeout_warns_and_exits_zero", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		r.dropTool("flock")
		writeCodexStub(t, r.bin, "flock", `echo "flock $*" >> "${STUB_LOG:-/dev/null}"
[ "$1" = "-w" ] && exit 1
exit 0
`)
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, err := r.run([]string{script, "--wait"})
		if err != nil {
			t.Fatalf("a --wait timeout must exit 0, or the bootstrap's set -e aborts: %v\n%s", err, out)
		}
		if countLines(r.calls(), "flock -w ") != 1 {
			t.Errorf("--wait did not take the lock with flock -w; calls:\n%s", strings.Join(r.calls(), "\n"))
		}
		refused(t, r, out, 1)
		if !strings.Contains(out, ".runtime/gateway/relaunch.lock") {
			t.Errorf("the timeout warning does not name the held lock: %q", out)
		}
		if n := countLines(r.calls(), "litellm --version"); n != 0 {
			t.Errorf("a timed-out --wait run probed litellm %d time(s)", n)
		}
	})

	t.Run("wait_outlasts_a_draining_listener", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(2*time.Second, func() { _ = l.Close() })
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(l.Addr().(*net.TCPAddr).Port)
		out, err := r.run([]string{script, "--wait"})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		launchedOnce(t, r, out)
		if strings.Contains(out, "foreign") {
			t.Errorf("--wait called the stopped gateway's draining listener foreign: %s", out)
		}
	})

	t.Run("wait_refuses_a_listener_that_stays_without_calling_it_foreign", func(t *testing.T) {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(l.Addr().(*net.TCPAddr).Port)
		out, err := r.run([]string{script, "--wait"})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		refused(t, r, out, 1)
		if !strings.Contains(out, "still in use") || strings.Contains(out, "foreign") {
			t.Errorf("--wait must say the port is still in use after the stop, not name a foreign process: %s", out)
		}
	})

	t.Run("wait_with_session_present_is_one_check", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		r.sessionUp("litellm")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, err := r.run([]string{script, "--wait"})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if calls := r.calls(); len(calls) != 1 || countLines(calls, "tmux has-session -t =litellm") != 1 {
			t.Errorf("--wait with the gateway running must make one session check and nothing else:\n%s", strings.Join(calls, "\n"))
		}
		if r.exists(lock) {
			t.Errorf("--wait with the gateway running took %s", lock)
		}
	})

	t.Run("absent_or_unknown_mode_refuses", func(t *testing.T) {
		for record, want := range map[string]string{
			"":        "warning: no .agentfactory/litellm-auth-mode record; refusing to relaunch the gateway (factory unaffected)",
			"bogus\n": "error: .agentfactory/litellm-auth-mode names an unknown mode 'bogus'; refusing to relaunch",
		} {
			r := newRelaunchRig(t)
			r.seedGateway("api-key")
			if record == "" {
				_ = os.Remove(filepath.Join(r.root, ".agentfactory/litellm-auth-mode"))
			} else {
				r.write(".agentfactory/litellm-auth-mode", record)
			}
			script := r.writeGatewayScript(freeLoopbackPort(t))
			out, _ := r.run([]string{script})
			if !strings.Contains(out, want) {
				t.Errorf("record %q: want %q in output:\n%s", record, want, out)
			}
			if n := countLines(r.calls(), "tmux new-session"); n != 0 {
				t.Errorf("record %q: launched %d times", record, n)
			}
		}
	})

	t.Run("identity_runs_no_tmux_and_no_lock", func(t *testing.T) {
		r := newRelaunchRig(t)
		r.seedGateway("api-key")
		script := r.writeGatewayScript(freeLoopbackPort(t))
		out, err := r.run([]string{script, "--identity"})
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		var id map[string]any
		if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &id); err != nil {
			t.Fatalf("--identity printed no JSON object: %v\n%s", err, out)
		}
		if id["litellm_version"] != "litellm-fake 1.93.0" {
			t.Errorf("--identity litellm_version = %v, want the whole probe line", id["litellm_version"])
		}
		calls := r.calls()
		if countLines(calls, "tmux ") != 0 || countLines(calls, "litellm --version") != 1 || r.exists(lock) {
			t.Errorf("--identity must run one probe and no tmux command or lock; calls:\n%s", strings.Join(calls, "\n"))
		}
	})
}

// TestReconcileGatewayNoRestartAfterScriptRewrite is T-7 (issue 934 KR-8): rewriting the gateway
// script with nothing else changed leaves the running gateway alone, because the identity the
// script reports is unchanged. The rewrite must replace the file by rename, so a shell already
// executing the old script keeps reading the old bytes.
func TestReconcileGatewayNoRestartAfterScriptRewrite(t *testing.T) {
	r := newRelaunchRig(t)
	r.seedGateway("api-key")
	port := freeLoopbackPort(t)
	script := r.writeGatewayScript(port)
	idOut, err := r.run([]string{script, "--identity"})
	if err != nil {
		t.Fatalf("%v\n%s", err, idOut)
	}
	r.write(".runtime/gateway/launch.json", strings.TrimSuffix(strings.TrimSpace(idOut), "}")+`,"launched_at":1,"pane_pid":4242}`)
	r.sessionUp("litellm")

	before, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	r.writeGatewayScript(port)
	after, err := os.Stat(script)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(before, after) {
		t.Error("the writer rewrote gateway-relaunch.sh in place; it must write a temp file and rename it over the script")
	}
	if after.Mode().Perm() != 0o700 {
		t.Errorf("gateway-relaunch.sh mode = %o after the rewrite, want 0700", after.Mode().Perm())
	}

	r.resetLog()
	harness := reconcileHarness(t, readQuickstart(t))
	cmd := exec.Command("bash", "-c", harness+"\ncd "+shq(r.root)+"\n_reconcile_gateway "+shq(script)+"\n")
	cmd.Env = r.env("LITELLM_PORT=" + strconv.Itoa(port))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("_reconcile_gateway: %v\n%s", err, out)
	}
	calls := r.calls()
	if countLines(calls, "tmux kill-session") != 0 || countLines(calls, "tmux new-session") != 0 {
		t.Errorf("a script rewrite with no identity change restarted the gateway\ncalls:\n%s\noutput:\n%s", strings.Join(calls, "\n"), out)
	}
	if !strings.Contains(string(out), "no restart") {
		t.Errorf("_reconcile_gateway did not report a matching identity:\n%s", out)
	}
}

// holdRelaunchLock holds the gateway relaunch lock for secs seconds from a separate process, the
// way a login shell mid-launch holds it, and returns once the lock is held.
func holdRelaunchLock(t *testing.T, r *relaunchRig, secs int) {
	t.Helper()
	flock := r.linkedTool("flock")
	r.mkdir(".runtime/gateway")
	held := filepath.Join(r.scr, "lock-held")
	holder := exec.Command(flock, filepath.Join(r.root, ".runtime/gateway/relaunch.lock"), "-c", "touch "+shq(held)+"; sleep "+strconv.Itoa(secs))
	holder.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-holder.Process.Pid, syscall.SIGKILL); _ = holder.Wait() })
	waitForFile(t, held, 10*time.Second)
}
