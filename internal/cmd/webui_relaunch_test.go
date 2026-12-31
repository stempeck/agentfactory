//go:build !integration

package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// webui-relaunch.sh is run over a fake /proc tree (AF_PROC_ROOT) and stub pgrep/lsof/ps, never over
// a real process: the fake pids are only directory names and stub output, and the launched
// "console" is a script that records the AF_ROOT it was given.
func TestInstallRecipeFindsRunningConsoleRoot(t *testing.T) {
	t.Parallel()
	script := rlScriptPath(t)

	t.Run("linux/AF_ROOT from environ", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.linuxPid(t, 4242, sb.webui, []string{"PATH=/b", "XAF_ROOT=/wrong", "AF_ROOT=" + rootA}, "")
		sb.expect(t, sb.proc, nil, rootA)
	})

	t.Run("linux/after the rename the exe reads (deleted)", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.linuxPid(t, 4242, sb.webui+" (deleted)", []string{"AF_ROOT=" + rootA}, "")
		sb.expect(t, sb.proc, nil, rootA)
	})

	t.Run("linux/no AF_ROOT: cwd walk-up", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootB := sb.factory(t, "rootB")
		sb.record(t, rootB, 4242)
		sb.linuxPid(t, 4242, sb.webui, []string{"PATH=/b", "HOME=/h"}, sb.dir(t, rootB, "a", "b"))
		sb.expect(t, sb.proc, nil, rootB)
	})

	t.Run("linux/.factory-root redirect is followed when its target is a factory", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootC := sb.factory(t, "rootC")
		sb.record(t, rootC, 4242)
		wt := sb.factory(t, "worktree")
		instWrite(t, filepath.Join(wt, ".agentfactory", ".factory-root"), rootC+"\n", 0o644)
		sb.linuxPid(t, 4242, sb.webui, []string{"PATH=/b"}, sb.dir(t, wt, "x"))
		sb.expect(t, sb.proc, nil, rootC)
	})

	t.Run("linux/a stale .factory-root redirect does not stop the walk", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootD := sb.factory(t, "rootD")
		sb.record(t, rootD, 4242)
		wt := sb.dir(t, rootD, "wt", ".agentfactory")
		instWrite(t, filepath.Join(wt, ".factory-root"), sb.dir(t, sb.base, "gone")+"\n", 0o644)
		sb.linuxPid(t, 4242, sb.webui, []string{"PATH=/b"}, sb.dir(t, rootD, "wt", "sub"))
		sb.expect(t, sb.proc, nil, rootD)
	})

	t.Run("linux/environ missing: falls back to cwd", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootB := sb.factory(t, "rootB")
		sb.record(t, rootB, 4242)
		sb.linuxPid(t, 4242, sb.webui, nil, sb.dir(t, rootB, "sub"))
		sb.expect(t, sb.proc, nil, rootB)
	})

	t.Run("linux/another executable is ignored", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.linuxPid(t, 4242, "/opt/other/webui", []string{"AF_ROOT=" + rootA}, rootA)
		sb.expect(t, sb.proc, nil)
	})

	t.Run("linux/record names another pid", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 9999)
		sb.linuxPid(t, 4242, sb.webui, []string{"AF_ROOT=" + rootA}, rootA)
		out := sb.expectOutput(t, sb.proc, nil)
		rlWantLine(t, out, filepath.Join(rootA, ".runtime", "webui_server.json"), "does not name pid 4242")
	})

	t.Run("linux/record absent", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.linuxPid(t, 4242, sb.webui, []string{"AF_ROOT=" + rootA}, rootA)
		out := sb.expectOutput(t, sb.proc, nil)
		rlWantLine(t, out, filepath.Join(rootA, ".runtime", "webui_server.json"), "does not name pid 4242")
	})

	t.Run("linux/root unreadable: no AF_ROOT and no cwd", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.linuxPid(t, 4242, sb.webui, []string{"PATH=/b"}, "")
		out := sb.expectOutput(t, sb.proc, nil)
		rlWantLine(t, out, "could not read the factory root", "pid 4242", "keeps serving the old build")
	})

	t.Run("linux/two consoles, two roots", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA, rootB := sb.factory(t, "rootA"), sb.factory(t, "rootB")
		sb.record(t, rootA, 4242)
		sb.record(t, rootB, 4343)
		sb.linuxPid(t, 4242, sb.webui, []string{"AF_ROOT=" + rootA}, "")
		sb.linuxPid(t, 4343, sb.webui, []string{"AF_ROOT=" + rootB}, "")
		sb.expect(t, sb.proc, nil, rootA, rootB)
	})

	t.Run("linux/nothing to read", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		sb.expect(t, sb.proc, nil)
	})

	t.Run("macos/pgrep + lsof + ps -E", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.macConsole(t, 4242, "n"+sb.webui, sb.webui+" PATH=/b XAF_ROOT=/w AF_ROOT="+rootA, "")
		sb.expect(t, sb.noProc, nil, rootA)
		calls := sb.calls()
		for _, want := range []string{"pgrep -x webui", "lsof -a -p 4242 -d txt -Fn", "ps -E -p 4242 -o command="} {
			if !slices.Contains(strings.Split(calls, "\n"), want) {
				t.Errorf("the macOS reads never ran %q\ncalls:\n%s", want, calls)
			}
		}
	})

	t.Run("macos/no AF_ROOT: lsof cwd walk-up", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootB := sb.factory(t, "rootB")
		sb.record(t, rootB, 4242)
		sb.macConsole(t, 4242, "n"+sb.webui, sb.webui+" PATH=/b HOME=/h", sb.dir(t, rootB, "x"))
		sb.expect(t, sb.noProc, nil, rootB)
	})

	t.Run("macos/root unreadable: no AF_ROOT and no cwd", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.macConsole(t, 4242, "n"+sb.webui, sb.webui+" PATH=/b HOME=/h", "")
		out := sb.expectOutput(t, sb.noProc, nil)
		rlWantLine(t, out, "could not read the factory root", "pid 4242", "keeps serving the old build")
	})

	t.Run("macos/first txt entry is not webui", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.macConsole(t, 4242, "n/usr/lib/dyld\nftxt\nn"+sb.webui, sb.webui+" AF_ROOT="+rootA, "")
		sb.expect(t, sb.noProc, nil)
	})

	t.Run("macos/pgrep finds nothing", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.expect(t, sb.noProc, nil)
	})

	t.Run("macos/lsof absent", func(t *testing.T) {
		sb := newRlSandbox(t, script)
		rootA := sb.factory(t, "rootA")
		sb.record(t, rootA, 4242)
		sb.macConsole(t, 4242, "n"+sb.webui, sb.webui+" AF_ROOT="+rootA, "")
		if err := os.Remove(filepath.Join(sb.bin, "lsof")); err != nil {
			t.Fatal(err)
		}
		sb.expect(t, sb.noProc, nil)
	})

	t.Run("launch is detached", func(t *testing.T) {
		variants := []string{"nohup fallback, no setsid on PATH"}
		setsid, err := exec.LookPath("setsid")
		if err == nil {
			variants = append(variants, "setsid on PATH")
		} else {
			t.Logf("setsid is not on this host's PATH; only the nohup fallback is exercised")
		}
		for _, v := range variants {
			t.Run(v, func(t *testing.T) {
				sb := newRlSandbox(t, script)
				if v == "setsid on PATH" {
					if err := os.Symlink(setsid, filepath.Join(sb.bin, "setsid")); err != nil {
						t.Fatal(err)
					}
				}
				rootA := sb.factory(t, "rootA")
				sb.record(t, rootA, 4242)
				sb.linuxPid(t, 4242, sb.webui, []string{"AF_ROOT=" + rootA}, "")
				elapsed := sb.expect(t, sb.proc, nil, rootA)
				if elapsed >= rlConsoleLifetime {
					t.Errorf("the script took %v; the launched console lives %v, so the script waited on it (or on its output) instead of detaching", elapsed, rlConsoleLifetime)
				}
			})
		}
	})

	t.Run("sends no signal and uses no GNU-only tool", func(t *testing.T) {
		data, err := os.ReadFile(script)
		if err != nil {
			t.Fatal(err)
		}
		code := rlStripComments(string(data))
		for what, re := range map[string]*regexp.Regexp{
			"kill (a signal, even -0, against a pid it did not start)": regexp.MustCompile(`\bkill\b`),
			"readlink -f/-e/-m (GNU only)":                             regexp.MustCompile(`readlink[[:space:]]+-[[:alnum:]]*[efm]`),
			"stat -c (GNU only)":                                       regexp.MustCompile(`\bstat[[:space:]]+-c`),
			"grep -P (GNU only)":                                       regexp.MustCompile(`\bgrep[[:space:]]+(-[[:alnum:]]*P|--perl)`),
			"[[ (not POSIX sh)":                                        regexp.MustCompile(`\[\[`),
			"<<< (not POSIX sh)":                                       regexp.MustCompile(`<<<`),
			"declare (not POSIX sh)":                                   regexp.MustCompile(`\bdeclare\b`),
			"jq (absent on vanilla macOS)":                             regexp.MustCompile(`\bjq\b`),
		} {
			if loc := re.FindStringIndex(code); loc != nil {
				t.Errorf("webui-relaunch.sh uses %s: %q", what, rlLineAt(code, loc[0]))
			}
		}
	})
}

// Under CI the script must not look at processes at all. The decline runs over a fixture that does
// launch without the variable, on both platforms' reads.
func TestInstallRecipeRelaunchDeclinesUnderCI(t *testing.T) {
	t.Parallel()
	script := rlScriptPath(t)

	fixtures := map[string]func(t *testing.T, sb rlSandbox) (procRoot, root string){
		"linux": func(t *testing.T, sb rlSandbox) (string, string) {
			rootA := sb.factory(t, "rootA")
			sb.record(t, rootA, 4242)
			sb.linuxPid(t, 4242, sb.webui, []string{"PATH=/b", "AF_ROOT=" + rootA}, "")
			return sb.proc, rootA
		},
		"macos": func(t *testing.T, sb rlSandbox) (string, string) {
			rootA := sb.factory(t, "rootA")
			sb.record(t, rootA, 4242)
			sb.macConsole(t, 4242, "n"+sb.webui, sb.webui+" PATH=/b AF_ROOT="+rootA, "")
			return sb.noProc, rootA
		},
	}
	declines := []struct {
		name  string
		env   []string
		names *regexp.Regexp
	}{
		{"CI", []string{"CI=true"}, regexp.MustCompile(`\bCI\b`)},
	}
	for _, platform := range []string{"linux", "macos"} {
		for _, d := range declines {
			t.Run(d.name+"/"+platform, func(t *testing.T) {
				sb := newRlSandbox(t, script)
				procRoot, _ := fixtures[platform](t, sb)
				out, rc, _ := sb.run(t, procRoot, d.env)
				if rc != 0 {
					t.Errorf("exit %d under %v, want 0:\n%s", rc, d.env, out)
				}
				if d.names != nil && !d.names.MatchString(strings.ReplaceAll(out, sb.base, "")) {
					t.Errorf("the decline does not name %s:\n%s", d.name, out)
				}
				if got := sb.launches(t, 0); len(got) != 0 {
					t.Errorf("launched under %v: %q", d.env, got)
				}
				if calls := sb.calls(); calls != "" {
					t.Errorf("read processes under %v:\n%s", d.env, calls)
				}
			})
		}
		t.Run("control: neither/"+platform, func(t *testing.T) {
			sb := newRlSandbox(t, script)
			procRoot, root := fixtures[platform](t, sb)
			sb.expect(t, procRoot, nil, root)
		})
		t.Run("empty means unset/"+platform, func(t *testing.T) {
			sb := newRlSandbox(t, script)
			procRoot, root := fixtures[platform](t, sb)
			sb.expect(t, procRoot, []string{"CI="}, root)
		})
		t.Run("an inherited AF_SRC relaunches/"+platform, func(t *testing.T) {
			sb := newRlSandbox(t, script)
			procRoot, root := fixtures[platform](t, sb)
			sb.expect(t, procRoot, []string{"AF_SRC=/src"}, root)
		})
	}
}

const rlConsoleLifetime = 2 * time.Second

func rlScriptPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(findModuleRoot(t), "webui-relaunch.sh")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("webui-relaunch.sh missing at the repository root (%v): RL-156 puts every relaunch decision in that script", err)
	}
	return path
}

type rlSandbox struct {
	base, home, bin, proc, noProc, launchLog, callsLog, canned string
	webui, script                                              string
}

// newRlSandbox builds the from-scratch world the script runs in. The fake console records the
// AF_ROOT it was launched with, publishes a record naming its own pid (so a script that waits for
// the launched console's outcome sees one), then lives rlConsoleLifetime. Its log path is baked in
// rather than read from the environment, so a launch that scrubs the environment is still seen.
func newRlSandbox(t *testing.T, script string) rlSandbox {
	t.Helper()
	base, err := tryExecCapableDir(t, "af-test-relaunch")
	if err != nil {
		t.Fatalf("no exec-capable directory for the stub commands: %v", err)
	}
	sb := rlSandbox{
		base: base, home: filepath.Join(base, "home"), bin: filepath.Join(base, "bin"),
		proc: filepath.Join(base, "proc"), noProc: filepath.Join(base, "no-proc"),
		launchLog: filepath.Join(base, "launch.log"), callsLog: filepath.Join(base, "calls.log"),
		canned: filepath.Join(base, "canned"), script: script,
	}
	sb.webui = filepath.Join(sb.home, ".local", "bin", "webui")
	for _, d := range []string{filepath.Dir(sb.webui), sb.bin, sb.proc, sb.canned} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"sed", "tr", "cat", "grep", "ls", "readlink", "dirname", "basename", "mkdir", "nohup", "sleep", "head", "cut", "env",
		"sh", "test", "[", "printf", "echo", "true", "false", "expr", "wc", "sort", "uniq", "tail", "awk", "od", "rm", "date", "mktemp", "id", "uname", "find", "xargs", "touch"} {
		if p, err := exec.LookPath(tool); err == nil {
			if err := os.Symlink(p, filepath.Join(sb.bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	instWrite(t, filepath.Join(sb.bin, "jq"), "#!/bin/sh\necho \"TRIPWIRE jq $*\" >> "+rlQuote(sb.callsLog)+"\nexit 97\n", 0o755)
	instWrite(t, sb.webui, fmt.Sprintf(`#!/bin/sh
printf 'launch AF_ROOT=%%s\n' "${AF_ROOT-<unset>}" >> %s
if [ -n "${AF_ROOT:-}" ] && [ -d "$AF_ROOT/.runtime" ]; then
	printf '{\n  "transport": "tcp",\n  "address": "127.0.0.1:47831",\n  "pid": %%s,\n  "started_at": "2026-11-23T00:00:00Z"\n}' "$$" > "$AF_ROOT/.runtime/webui_server.json"
fi
sleep %d
`, rlQuote(sb.launchLog), int(rlConsoleLifetime/time.Second)), 0o755)
	for _, name := range []string{"pgrep", "lsof", "ps"} {
		sb.stub(t, name, nil)
	}
	return sb
}

// stub writes a command that logs its argv and prints canned output for an exact argv match;
// any other argv prints nothing and exits 1, as pgrep, lsof and ps do when they find nothing.
func (sb rlSandbox) stub(t *testing.T, name string, canned map[string]string) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "#!/bin/sh\nprintf '%%s\\n' \"%s $*\" >> %s\ncase \"$*\" in\n", name, rlQuote(sb.callsLog))
	i := 0
	for argv, out := range canned {
		i++
		file := filepath.Join(sb.canned, fmt.Sprintf("%s.%d", name, i))
		instWrite(t, file, out, 0o644)
		fmt.Fprintf(&b, "%s) cat %s; exit 0 ;;\n", rlQuote(argv), rlQuote(file))
	}
	b.WriteString("esac\nexit 1\n")
	instWrite(t, filepath.Join(sb.bin, name), b.String(), 0o755)
}

func (sb rlSandbox) dir(t *testing.T, parts ...string) string {
	t.Helper()
	d := filepath.Join(parts...)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	return d
}

func (sb rlSandbox) factory(t *testing.T, name string) string {
	t.Helper()
	root := filepath.Join(sb.base, "roots", name)
	instWrite(t, filepath.Join(sb.dir(t, root, ".agentfactory"), "factory.json"), `{"name":"`+name+`"}`+"\n", 0o644)
	return root
}

// record writes .runtime/webui_server.json in WriteEndpoint's MarshalIndent layout.
func (sb rlSandbox) record(t *testing.T, root string, pid int) {
	t.Helper()
	data, err := json.MarshalIndent(struct {
		Transport string `json:"transport"`
		Address   string `json:"address"`
		PID       int    `json:"pid"`
		StartedAt string `json:"started_at"`
		Build     string `json:"build,omitempty"`
	}{"tcp", "127.0.0.1:47831", pid, "2026-11-23T00:00:00Z", strings.Repeat("a", 64)}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	instWrite(t, filepath.Join(sb.dir(t, root, ".runtime"), "webui_server.json"), string(data), 0o644)
}

// linuxPid lays out <proc>/<pid>/exe (a symlink whose target need not exist, as for "(deleted)"),
// an environ file (nil: absent) and a cwd symlink ("": absent).
func (sb rlSandbox) linuxPid(t *testing.T, pid int, exe string, environ []string, cwd string) {
	t.Helper()
	dir := sb.dir(t, sb.proc, fmt.Sprint(pid))
	if err := os.Symlink(exe, filepath.Join(dir, "exe")); err != nil {
		t.Fatal(err)
	}
	if environ != nil {
		instWrite(t, filepath.Join(dir, "environ"), strings.Join(environ, "\x00")+"\x00", 0o400)
	}
	if cwd != "" {
		if err := os.Symlink(cwd, filepath.Join(dir, "cwd")); err != nil {
			t.Fatal(err)
		}
	}
}

// macConsole answers the three macOS reads for one pid: txtEntries are the `n` lines after the
// first ftxt, psCommand is `ps -E`'s command-plus-environment line, cwd ("": none) is lsof's cwd.
func (sb rlSandbox) macConsole(t *testing.T, pid int, txtEntries, psCommand, cwd string) {
	t.Helper()
	p := fmt.Sprint(pid)
	sb.stub(t, "pgrep", map[string]string{"-x webui": p + "\n"})
	lsof := map[string]string{"-a -p " + p + " -d txt -Fn": "p" + p + "\nftxt\n" + txtEntries + "\n"}
	if cwd != "" {
		lsof["-a -p "+p+" -d cwd -Fn"] = "p" + p + "\nfcwd\nn" + cwd + "\n"
	}
	sb.stub(t, "lsof", lsof)
	sb.stub(t, "ps", map[string]string{"-E -p " + p + " -o command=": psCommand + "\n"})
}

func (sb rlSandbox) run(t *testing.T, procRoot string, env []string) (string, int, time.Duration) {
	t.Helper()
	cmd := exec.Command("/bin/sh", sb.script)
	cmd.Dir = sb.home
	cmd.Env = append([]string{"HOME=" + sb.home, "TMPDIR=" + sb.home, "PATH=" + sb.bin, "AF_PROC_ROOT=" + procRoot, "RL_LOG=" + sb.launchLog, "LC_ALL=C"}, env...)
	cmd.WaitDelay = 2 * rlConsoleLifetime
	start := time.Now()
	out, err := cmd.CombinedOutput()
	elapsed := time.Since(start)
	rc := 0
	if err != nil {
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			rc = exit.ExitCode()
		case errors.Is(err, exec.ErrWaitDelay):
			rc = cmd.ProcessState.ExitCode()
		default:
			t.Fatalf("running webui-relaunch.sh: %v", err)
		}
	}
	if strings.Contains(sb.calls(), "TRIPWIRE") {
		t.Errorf("webui-relaunch.sh ran a tool vanilla macOS lacks:\n%s", sb.calls())
	}
	return string(out), rc, elapsed
}

// expect runs the script and asserts exit 0 and exactly one launch per root, each reported as
// relaunched; with no roots, no launch and the "no running console was replaced" report.
func (sb rlSandbox) expect(t *testing.T, procRoot string, env []string, roots ...string) time.Duration {
	t.Helper()
	out, rc, elapsed := sb.run(t, procRoot, env)
	if rc != 0 {
		t.Errorf("exit %d, want 0", rc)
	}
	var want []string
	for _, r := range roots {
		want = append(want, "launch AF_ROOT="+r)
	}
	slices.Sort(want)
	if got := sb.launches(t, len(roots)); !slices.Equal(got, want) {
		t.Errorf("launches %q, want %q", got, want)
	}
	if len(roots) == 0 && !strings.Contains(out, "no running console was replaced") {
		t.Errorf("relaunched nothing but did not say \"no running console was replaced\"")
	}
	for _, r := range roots {
		if !slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool {
			return strings.Contains(l, "relaunched") && strings.Contains(l, r)
		}) {
			t.Errorf("no output line reports %s as relaunched", r)
		}
	}
	if t.Failed() {
		t.Logf("output:\n%s\ncalls:\n%s", out, sb.calls())
	}
	return elapsed
}

// expectOutput is expect for a run that relaunches nothing, returning the output so the caller can
// assert why each found console was left serving.
func (sb rlSandbox) expectOutput(t *testing.T, procRoot string, env []string) string {
	t.Helper()
	out, rc, _ := sb.run(t, procRoot, env)
	if rc != 0 {
		t.Errorf("exit %d, want 0", rc)
	}
	if got := sb.launches(t, 0); len(got) != 0 {
		t.Errorf("launches %q, want none", got)
	}
	if !strings.Contains(out, "no running console was replaced") {
		t.Errorf("relaunched nothing but did not say \"no running console was replaced\"")
	}
	if t.Failed() {
		t.Logf("output:\n%s\ncalls:\n%s", out, sb.calls())
	}
	return out
}

// rlWantLine asserts one output line holds every part.
func rlWantLine(t *testing.T, out string, parts ...string) {
	t.Helper()
	if !slices.ContainsFunc(strings.Split(out, "\n"), func(l string) bool {
		for _, p := range parts {
			if !strings.Contains(l, p) {
				return false
			}
		}
		return true
	}) {
		t.Errorf("no output line holds all of %q:\n%s", parts, out)
	}
}

// launches waits for the fake console's log to reach want lines, then a moment longer, so a late
// extra launch is counted too.
func (sb rlSandbox) launches(t *testing.T, want int) []string {
	t.Helper()
	read := func() []string {
		data, _ := os.ReadFile(sb.launchLog)
		var lines []string
		for _, l := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(l, "launch ") {
				lines = append(lines, l)
			}
		}
		slices.Sort(lines)
		return lines
	}
	for deadline := time.Now().Add(5 * time.Second); len(read()) < want && time.Now().Before(deadline); {
		time.Sleep(50 * time.Millisecond)
	}
	settle := 300 * time.Millisecond
	if want == 0 {
		settle = 500 * time.Millisecond
	}
	time.Sleep(settle)
	return read()
}

func (sb rlSandbox) calls() string {
	data, _ := os.ReadFile(sb.callsLog)
	return string(data)
}

func rlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

var rlTrailingComment = regexp.MustCompile(`(^|[[:space:]])#.*$`)

func rlStripComments(script string) string {
	var kept []string
	for _, line := range strings.Split(script, "\n") {
		kept = append(kept, rlTrailingComment.ReplaceAllString(line, ""))
	}
	return strings.Join(kept, "\n")
}

func rlLineAt(text string, offset int) string {
	start := strings.LastIndex(text[:offset], "\n") + 1
	end := strings.Index(text[offset:], "\n")
	if end < 0 {
		return strings.TrimSpace(text[start:])
	}
	return strings.TrimSpace(text[start : offset+end])
}
