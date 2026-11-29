package cmd

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestMakefileSupplyChainInvariants(t *testing.T) {
	root := findModuleRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "Makefile"))
	if err != nil {
		t.Fatalf("reading Makefile: %v", err)
	}
	content := string(data)

	t.Run("pip_require_hashes", func(t *testing.T) {
		if !strings.Contains(content, "--require-hashes") {
			t.Error("Makefile missing --require-hashes in pip install line")
		}
	})
}

// make lock deletes $(LOCK_VENV) and LOCK_VENV is a ?= variable any caller can override, so the recipe
// itself must refuse a path that is not its own throwaway venv. The recipe runs against a copy of the
// Makefile in a sandbox whose python fails right after the venv step, so nothing past it can run.
func TestMakeLockGuardsItsVenvPath(t *testing.T) {
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make not on PATH")
	}
	makefile := readRepoFile(t, "Makefile")

	t.Run("an overridden LOCK_VENV that is not af-lock-venv is refused before any rm", func(t *testing.T) {
		for name, victimOf := range map[string]func(sb adLockSandbox) string{
			"the home directory": func(sb adLockSandbox) string { return sb.home },
			"a source tree":      func(sb adLockSandbox) string { return filepath.Join(sb.root, "src") },
		} {
			t.Run(name, func(t *testing.T) {
				sb := newAdLockSandbox(t, makefile)
				victim := victimOf(sb)
				keep := filepath.Join(victim, "keep")
				if err := os.MkdirAll(victim, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
				out, rc := sb.make(t, makeBin, "lock", "LOCK_VENV="+victim)
				if _, err := os.Stat(keep); err != nil {
					t.Errorf("make lock LOCK_VENV=%s deleted it (%v):\n%s", victim, err, out)
				}
				if rc == 0 {
					t.Errorf("make lock LOCK_VENV=%s exited 0; it must refuse:\n%s", victim, out)
				}
				if calls := sb.calls(); strings.Contains(calls, "-m venv") {
					t.Errorf("make lock went on to build a venv at %s:\n%s", victim, calls)
				}
				// The sandbox path carries the subtest's name, which itself says LOCK_VENV.
				if !strings.Contains(strings.ReplaceAll(out, sb.root, ""), "LOCK_VENV") {
					t.Errorf("the refusal does not name LOCK_VENV:\n%s", out)
				}
			})
		}
	})

	t.Run("the af-lock-venv name passes the guard", func(t *testing.T) {
		sb := newAdLockSandbox(t, makefile)
		venv := filepath.Join(sb.root, "cache", "af-lock-venv")
		out, _ := sb.make(t, makeBin, "lock", "LOCK_VENV="+venv)
		if calls := sb.calls(); !strings.Contains(calls, "-m venv "+venv) {
			t.Errorf("make lock LOCK_VENV=%s never reached the venv build:\n%s\ncalls:\n%s", venv, out, calls)
		}
	})

	t.Run("the wheel caches live outside the venv and the repo", func(t *testing.T) {
		sb := newAdLockSandbox(t, makefile)
		venv := filepath.Join(sb.home, ".cache", "af-lock-venv")
		recipe := sb.dryRun(t, makeBin, "LOCK_VENV="+venv)
		caches := adLockCaches(t, recipe)
		removed := adRemovedPaths(recipe)
		for _, c := range caches {
			if adUnder(c, venv) {
				t.Errorf("cache %s is inside the throwaway venv %s, so every run downloads every wheel again", c, venv)
			}
			if adUnder(c, sb.repo) {
				t.Errorf("cache %s is inside the repository %s", c, sb.repo)
			}
			for _, r := range removed {
				if adUnder(c, r) {
					t.Errorf("the lock recipe's rm of %s deletes the cache %s", r, c)
				}
			}
		}
	})

	t.Run("LOCK_CACHE relocates both caches", func(t *testing.T) {
		sb := newAdLockSandbox(t, makefile)
		custom := filepath.Join(sb.root, "custom-cache")
		recipe := sb.dryRun(t, makeBin, "LOCK_VENV="+filepath.Join(sb.home, ".cache", "af-lock-venv"), "LOCK_CACHE="+custom)
		caches := adLockCaches(t, recipe)
		for _, c := range caches {
			if !adUnder(c, custom) {
				t.Errorf("cache %s ignores LOCK_CACHE=%s", c, custom)
			}
		}
	})
}

type adLockSandbox struct{ root, repo, home, bin, log string }

func newAdLockSandbox(t *testing.T, makefile string) adLockSandbox {
	t.Helper()
	root := t.TempDir()
	sb := adLockSandbox{root: root, repo: filepath.Join(root, "repo"), home: filepath.Join(root, "home"), bin: filepath.Join(root, "bin"), log: filepath.Join(root, "calls.log")}
	for _, d := range []string{sb.repo, sb.home, sb.bin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(sb.repo, "Makefile"), makefile, 0o644)
	write(filepath.Join(sb.bin, "python3.12"), "#!/bin/sh\necho \"python $*\" >> \"$AD_CALLS\"\n[ \"$1\" = -c ] && exit 0\nexit 1\n", 0o755)
	for _, name := range []string{"python3", "python", "pip", "pip3", "pip-compile", "curl", "jq"} {
		write(filepath.Join(sb.bin, name), "#!/bin/sh\necho \"TRIPWIRE "+name+" $*\" >> \"$AD_CALLS\"\nexit 97\n", 0o755)
	}
	// The real rm, so an unguarded recipe shows what it deletes.
	for _, tool := range []string{"rm", "mkdir", "basename", "dirname", "cat", "sed", "grep", "tr", "expr", "printf", "echo", "test", "[", "true", "false", "env", "date"} {
		if p, err := exec.LookPath(tool); err == nil {
			if err := os.Symlink(p, filepath.Join(sb.bin, tool)); err != nil {
				t.Fatal(err)
			}
		}
	}
	return sb
}

func (sb adLockSandbox) make(t *testing.T, makeBin string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(makeBin, append([]string{"--no-print-directory", "-C", sb.repo, "PYTHON=" + filepath.Join(sb.bin, "python3.12")}, args...)...)
	cmd.Env = []string{"PATH=" + sb.bin, "HOME=" + sb.home, "AD_CALLS=" + sb.log, "LC_ALL=C"}
	out, err := cmd.CombinedOutput()
	rc := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("running make: %v", err)
		}
		rc = exit.ExitCode()
	}
	if calls := sb.calls(); strings.Contains(calls, "TRIPWIRE") {
		t.Errorf("make lock reached a tool the sandbox forbids:\n%s", calls)
	}
	return string(out), rc
}

func (sb adLockSandbox) dryRun(t *testing.T, makeBin string, vars ...string) string {
	t.Helper()
	out, rc := sb.make(t, makeBin, append([]string{"-n", "lock"}, vars...)...)
	if rc != 0 {
		t.Fatalf("make -n lock exited %d:\n%s", rc, out)
	}
	return out
}

func (sb adLockSandbox) calls() string {
	b, _ := os.ReadFile(sb.log)
	return string(b)
}

var adCacheFlagRe = regexp.MustCompile(`(PIP_CACHE_DIR=|--cache-dir[= ])("[^"]*"|'[^']*'|\S+)`)

func adLockCaches(t *testing.T, recipe string) []string {
	t.Helper()
	var out []string
	flags := map[string]bool{}
	for _, m := range adCacheFlagRe.FindAllStringSubmatch(recipe, -1) {
		flags[strings.TrimRight(m[1], "= ")] = true
		out = append(out, filepath.Clean(strings.Trim(m[2], `"'`)))
	}
	if !flags["PIP_CACHE_DIR"] || !flags["--cache-dir"] {
		t.Fatalf("the lock recipe must give pip a PIP_CACHE_DIR= and pip-compile a --cache-dir:\n%s", recipe)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func adRemovedPaths(recipe string) []string {
	var out []string
	for _, line := range strings.Split(recipe, "\n") {
		words := strings.Fields(line)
		for i, w := range words {
			if w != "rm" {
				continue
			}
			for _, arg := range words[i+1:] {
				if arg == ";" || arg == "&&" || arg == "||" || arg == "|" {
					break
				}
				if !strings.HasPrefix(arg, "-") {
					out = append(out, filepath.Clean(strings.Trim(arg, `"';`)))
				}
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func adUnder(path, dir string) bool {
	return path == dir || strings.HasPrefix(path, dir+string(filepath.Separator))
}

// A running console maps its executable, so `make install` must replace each installed binary's
// directory entry and never write the old inode. The old installed file is a hardlink of a sentinel:
// only a rename leaves the sentinel holding the old bytes, on Linux and macOS alike.
func TestInstallRecipeInstallsByRename(t *testing.T) {
	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Fatalf("make not on PATH: the install recipe cannot be exercised")
	}
	makefile := readRepoFile(t, "Makefile")
	relaunch, err := os.ReadFile(filepath.Join(findModuleRoot(t), "webui-relaunch.sh"))
	if err != nil {
		t.Errorf("webui-relaunch.sh missing at the repository root (%v): the install recipe has no relaunch to call", err)
	}
	install := []string{"-s", "-o", "build", "-o", "install-hooks", "install"}

	t.Run("af goes in by rename", func(t *testing.T) {
		sb := newInstSandbox(t, makefile, relaunch)
		sentinel := sb.linkOld(t, "af", "OLD-AF")
		out, rc := sb.run(t, makeBin, nil, install...)
		if rc != 0 {
			t.Fatalf("make install exited %d:\n%s", rc, out)
		}
		sb.wantInstalled(t, "af", "NEW-AF")
		instWantFile(t, sentinel, "OLD-AF", "the old af was written in place, not replaced by rename")
		sb.wantEntries(t, "af")
	})

	t.Run("an installed console is rebuilt and goes in by rename", func(t *testing.T) {
		sb := newInstSandbox(t, makefile, relaunch)
		sb.linkOld(t, "af", "OLD-AF")
		sentinel := sb.linkOld(t, "webui", "OLD-WEBUI")
		out, rc := sb.run(t, makeBin, nil, install...)
		if rc != 0 {
			t.Fatalf("make install exited %d:\n%s", rc, out)
		}
		sb.wantInstalled(t, "webui", "NEW-WEBUI")
		instWantFile(t, sentinel, "OLD-WEBUI", "the old webui was written in place, not replaced by rename")
		if builds := sb.webBuilds(t); len(builds) != 1 || !instBuildsConsole(builds[0]) {
			t.Errorf("want one `go build -o ../webui ./cmd/afweb` run in web/, got %q\ncalls:\n%s", builds, sb.calls())
		}
		sb.wantRelaunchAfterInstall(t, out)
		sb.wantEntries(t, "af", "webui")
	})

	t.Run("no console installed: a stale ./webui is installed by rename, none is built", func(t *testing.T) {
		sb := newInstSandbox(t, makefile, relaunch)
		sb.writeRepo(t, "webui", "STALE-WEBUI")
		out, rc := sb.run(t, makeBin, nil, install...)
		if rc != 0 {
			t.Fatalf("make install exited %d:\n%s", rc, out)
		}
		sb.wantInstalled(t, "webui", "STALE-WEBUI")
		if builds := sb.webBuilds(t); len(builds) != 0 {
			t.Errorf("no console was installed, yet the recipe built one: %q", builds)
		}
		if !strings.Contains(out, "no running console was replaced") {
			t.Errorf("webui-relaunch.sh did not run (or did not report) after the install:\n%s", out)
		}
		sb.wantEntries(t, "af", "webui")
	})

	t.Run("a failed console build warns and leaves the installed console as it was", func(t *testing.T) {
		sb := newInstSandbox(t, makefile, relaunch)
		sb.linkOld(t, "af", "OLD-AF")
		sentinel := sb.linkOld(t, "webui", "OLD-WEBUI")
		sb.writeRepo(t, "webui", "STALE-WEBUI")
		out, rc := sb.run(t, makeBin, []string{"GO_FAIL=1"}, install...)
		if rc != 0 {
			t.Errorf("make install exited %d: a console that does not build must not fail the af install:\n%s", rc, out)
		}
		if !strings.Contains(out, "could not be rebuilt") {
			t.Errorf("the failed console build was not reported:\n%s", out)
		}
		if len(sb.webBuilds(t)) == 0 {
			t.Errorf("the recipe never tried to rebuild the installed console\ncalls:\n%s", sb.calls())
		}
		sb.wantInstalled(t, "af", "NEW-AF")
		sb.wantInstalled(t, "webui", "OLD-WEBUI")
		instWantFile(t, sentinel, "OLD-WEBUI", "a failed rebuild still wrote over the running console's inode")
	})

	t.Run("an inherited AF_SRC still rebuilds and relaunches the console", func(t *testing.T) {
		sb := newInstSandbox(t, makefile, relaunch)
		sb.linkOld(t, "af", "OLD-AF")
		sentinel := sb.linkOld(t, "webui", "OLD-WEBUI")
		out, rc := sb.run(t, makeBin, []string{"AF_SRC=" + sb.repo}, install...)
		if rc != 0 {
			t.Fatalf("make install exited %d:\n%s", rc, out)
		}
		sb.wantInstalled(t, "webui", "NEW-WEBUI")
		instWantFile(t, sentinel, "OLD-WEBUI", "the old webui was written in place, not replaced by rename")
		sb.wantRelaunchAfterInstall(t, out)
	})

	t.Run("dry run shows no cp onto an installed name", func(t *testing.T) {
		static := regexp.MustCompile(`cp([[:space:]]+-[[:alnum:]-]+)*[[:space:]]+[^[:space:]]+[[:space:]]+[^[:space:]]*/(\$\(BINARY\)|webui)[[:space:]]*($|[;&|])`)
		for i, line := range strings.Split(makefile, "\n") {
			if static.MatchString(line) {
				t.Errorf("Makefile:%d copies onto an installed name: %s", i+1, line)
			}
		}
		sb := newInstSandbox(t, makefile, relaunch)
		sb.linkOld(t, "webui", "OLD-WEBUI")
		sb.writeRepo(t, "webui", "STALE-WEBUI")
		out, rc := sb.run(t, makeBin, nil, "-n", "-o", "build", "-o", "install-hooks", "install")
		if rc != 0 {
			t.Fatalf("make -n install exited %d:\n%s", rc, out)
		}
		expanded := regexp.MustCompile(`cp([[:space:]]+-[[:alnum:]-]+)*[[:space:]]+[^[:space:]]+[[:space:]]+[^[:space:]]*/(af|webui)[[:space:]]*($|[;&|\\])`)
		for _, line := range strings.Split(out, "\n") {
			if expanded.MatchString(line) {
				t.Errorf("make -n install copies onto an installed name: %s", line)
			}
		}
	})
}

type instSandbox struct {
	adLockSandbox
	installed, procRoot string
}

// newInstSandbox runs a copy of the real Makefile with `go` stubbed: it logs its argv and working
// directory, and for `build -o ../webui` writes NEW-WEBUI (or fails when GO_FAIL is set). pgrep, lsof
// and ps log every call with the installed webui's content at that moment, so a test sees both
// whether the relaunch read anything and whether it read after the install.
func newInstSandbox(t *testing.T, makefile string, relaunch []byte) instSandbox {
	t.Helper()
	sb := instSandbox{adLockSandbox: newAdLockSandbox(t, makefile)}
	sb.installed = filepath.Join(sb.home, ".local", "bin")
	sb.procRoot = filepath.Join(sb.root, "proc")
	for _, d := range []string{sb.procRoot, filepath.Join(sb.repo, "web", "cmd", "afweb")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range []string{"install", "mv", "cp", "chmod", "ls", "readlink", "nohup", "sleep", "sh", "head", "cut", "wc", "sort", "tail", "awk", "od", "id", "uname", "mktemp", "touch", "ln", "xargs", "find"} {
		dst := filepath.Join(sb.bin, tool)
		if _, err := os.Lstat(dst); err == nil {
			continue
		}
		if p, err := exec.LookPath(tool); err == nil {
			if err := os.Symlink(p, dst); err != nil {
				t.Fatal(err)
			}
		}
	}
	instWrite(t, filepath.Join(sb.bin, "go"), `#!/bin/sh
echo "go $(pwd -P) $*" >> "$AD_CALLS"
if [ -n "${GO_FAIL:-}" ]; then echo "go: stub build failure" >&2; exit 1; fi
prev=
for a in "$@"; do
	if [ "$prev" = -o ] && [ "$a" = ../webui ]; then printf 'NEW-WEBUI\n' > ../webui; fi
	prev=$a
done
exit 0
`, 0o755)
	for _, name := range []string{"pgrep", "lsof", "ps"} {
		instWrite(t, filepath.Join(sb.bin, name), "#!/bin/sh\nw=$(cat \"$HOME/.local/bin/webui\" 2>/dev/null || echo ABSENT)\necho \"relaunch-read "+name+" $* webui=$w\" >> \"$AD_CALLS\"\nexit 1\n", 0o755)
	}
	instWrite(t, filepath.Join(sb.repo, "af"), "NEW-AF\n", 0o755)
	if relaunch != nil {
		instWrite(t, filepath.Join(sb.repo, "webui-relaunch.sh"), string(relaunch), 0o755)
	}
	return sb
}

func (sb instSandbox) run(t *testing.T, makeBin string, env []string, args ...string) (string, int) {
	t.Helper()
	cmd := exec.Command(makeBin, append([]string{"--no-print-directory", "-C", sb.repo}, args...)...)
	cmd.Env = append([]string{"PATH=" + sb.bin, "HOME=" + sb.home, "TMPDIR=" + sb.home, "AD_CALLS=" + sb.log, "AF_PROC_ROOT=" + sb.procRoot, "LC_ALL=C"}, env...)
	out, err := cmd.CombinedOutput()
	rc := 0
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatalf("running make: %v", err)
		}
		rc = exit.ExitCode()
	}
	if calls := sb.calls(); strings.Contains(calls, "TRIPWIRE") {
		t.Errorf("make install reached a tool the sandbox forbids:\n%s", calls)
	}
	return string(out), rc
}

func (sb instSandbox) linkOld(t *testing.T, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(sb.installed, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(sb.root, name+".sentinel")
	instWrite(t, sentinel, content+"\n", 0o755)
	if err := os.Link(sentinel, filepath.Join(sb.installed, name)); err != nil {
		t.Fatal(err)
	}
	return sentinel
}

func (sb instSandbox) writeRepo(t *testing.T, name, content string) {
	t.Helper()
	instWrite(t, filepath.Join(sb.repo, name), content+"\n", 0o755)
}

func (sb instSandbox) wantInstalled(t *testing.T, name, content string) {
	t.Helper()
	path := filepath.Join(sb.installed, name)
	instWantFile(t, path, content, "~/.local/bin/"+name)
	if info, err := os.Stat(path); err == nil && info.Mode().Perm()&0o100 == 0 {
		t.Errorf("~/.local/bin/%s is not executable: %v", name, info.Mode())
	}
}

func (sb instSandbox) wantEntries(t *testing.T, names ...string) {
	t.Helper()
	entries, err := os.ReadDir(sb.installed)
	if err != nil {
		t.Fatalf("reading ~/.local/bin: %v", err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	slices.Sort(names)
	if !slices.Equal(got, names) {
		t.Errorf("~/.local/bin holds %q, want exactly %q (a temporary name was left behind)", got, names)
	}
}

func (sb instSandbox) webBuilds(t *testing.T) [][]string {
	t.Helper()
	web, err := filepath.EvalSymlinks(filepath.Join(sb.repo, "web"))
	if err != nil {
		t.Fatal(err)
	}
	var builds [][]string
	for _, line := range strings.Split(sb.calls(), "\n") {
		if rest, ok := strings.CutPrefix(line, "go "+web+" "); ok {
			builds = append(builds, strings.Fields(rest))
		}
	}
	return builds
}

func instBuildsConsole(argv []string) bool {
	if len(argv) == 0 || argv[0] != "build" || argv[len(argv)-1] != "./cmd/afweb" {
		return false
	}
	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "-o" && argv[i+1] == "../webui" {
			return true
		}
	}
	return false
}

func (sb instSandbox) relaunchReads() []string {
	var reads []string
	for _, line := range strings.Split(sb.calls(), "\n") {
		if strings.HasPrefix(line, "relaunch-read ") {
			reads = append(reads, line)
		}
	}
	return reads
}

// AF_PROC_ROOT is an empty directory, so the relaunch takes the pgrep/lsof/ps reads; each read
// recorded the installed webui, which proves the relaunch ran after the new console was in place.
func (sb instSandbox) wantRelaunchAfterInstall(t *testing.T, out string) {
	t.Helper()
	if !strings.Contains(out, "no running console was replaced") {
		t.Errorf("webui-relaunch.sh did not run (or did not report) after the install:\n%s", out)
	}
	reads := sb.relaunchReads()
	if len(reads) == 0 {
		t.Errorf("the relaunch looked for no running console at all\ncalls:\n%s", sb.calls())
	}
	for _, r := range reads {
		if !strings.HasSuffix(r, "webui=NEW-WEBUI") {
			t.Errorf("the relaunch ran before the rebuilt console was installed: %s", r)
		}
	}
}

func instWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func instWantFile(t *testing.T, path, content, what string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if strings.TrimSpace(string(got)) != content {
		t.Errorf("%s: holds %q, want %q", what, strings.TrimSpace(string(got)), content)
	}
}
