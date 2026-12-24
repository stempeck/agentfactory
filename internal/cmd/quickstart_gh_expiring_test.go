package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The stub resolves its config dir exactly as gh does, so a pin that checks one directory and lets
// gh write another fails here as it would in the field. `config get` answers `enabled` for an unset
// key, as gh 2.108.0 does: it cannot tell "unset" from "saved enabled".
const qgGhConfigBody = `if [ -n "${GH_CONFIG_DIR-}" ]; then d="$GH_CONFIG_DIR"
elif [ -n "${XDG_CONFIG_HOME-}" ]; then d="$XDG_CONFIG_HOME/gh"
else d="$HOME/.config/gh"; fi
f="$d/config.yml"
case "$1 ${2-}" in
"--version "*) printf 'gh version %s (2026-04-16)\nhttps://github.com/cli/cli/releases/tag/v%s\n' "@VERSION@" "@VERSION@" ;;
"config get")
	echo "gh config get $3 dir=$d" >>"$CV_LOG"
	v="$(sed -n "s/^$3:[ ]*//p" "$f" 2>/dev/null | head -1)"
	if grep -q "^$3:" "$f" 2>/dev/null; then echo "$v"; else echo enabled; fi ;;
"config set")
	echo "gh config set $3 $4 dir=$d GH_CONFIG_DIR=${GH_CONFIG_DIR-}" >>"$CV_LOG"
	[ "${QG_GH_SET_RC:-0}" = 0 ] || exit "$QG_GH_SET_RC"
	mkdir -p "$d" || exit 1
	if grep -q "^$3:" "$f" 2>/dev/null; then
		sed "s|^$3:.*|$3: $4|" "$f" >"$f.new" && mv "$f.new" "$f"
	else
		echo "$3: $4" >>"$f"
	fi ;;
*) echo "gh $*" >>"$CV_LOG"; exit 1 ;;
esac
`

func qgGhConfigScript(version string) string {
	return "#!/bin/sh\n" + strings.ReplaceAll(qgGhConfigBody, "@VERSION@", version)
}

const qgPreExpiringConfig = "version: 1\ngit_protocol: https\neditor:\nprompt: enabled\npager:\naliases:\n    co: pr checkout\n"

const qgFakeHosts = "github.com:\n    user: operator\n    oauth_token: gho_FIXTURE\n    git_protocol: https\n"

const qgPinnedLine = "expiring_credentials: disabled\n"

func newQgGhPin(t *testing.T) *qgGh {
	t.Helper()
	g := newQgGh(t)
	g.s.writeFile(filepath.Join(g.s.base, "gh-template"), qgGhConfigScript(g.pin), 0o755)
	return g
}

func (g *qgGh) seedLocalConfigGh() { g.s.writeFile(g.localGh, qgGhConfigScript(g.pin), 0o755) }
func (g *qgGh) seedPathConfigGh(v string) {
	g.s.stub("gh", strings.TrimPrefix(qgGhConfigScript(v), "#!/bin/sh\n"))
}
func (g *qgGh) homeDir() string { return filepath.Join(g.s.home, ".config/gh") }
func (g *qgGh) homeCfg() string { return filepath.Join(g.homeDir(), "config.yml") }

func qgSetCalls(log string) []string { return qgLines(log, "gh config set ", "") }

func qgWantSetCall(t *testing.T, log, dir string) {
	t.Helper()
	want := "gh config set expiring_credentials disabled dir=" + dir + " GH_CONFIG_DIR=" + dir
	if c := qgSetCalls(log); len(c) != 1 || c[0] != want {
		t.Errorf("want exactly one `%s` (the write told which directory was checked); got %q", want, c)
	}
}

func qgWantFile(t *testing.T, p, want string) {
	t.Helper()
	got, ok := qgReadFile(t, p)
	if !ok {
		t.Errorf("%s does not exist; want %q", p, want)
		return
	}
	if got != want {
		t.Errorf("%s = %q, want %q", p, got, want)
	}
}

func qgWantNoPath(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); err == nil {
		t.Errorf("%s was created", p)
	}
}

func qgLogLine(t *testing.T, out, level string) string {
	t.Helper()
	m := regexp.MustCompile(`(?m)^\[` + level + `\] .*expiring_credentials.*$`).FindString(out)
	if m == "" {
		t.Errorf("stdout lacks a [%s] line naming expiring_credentials\n%s", level, out)
	}
	return m
}

func TestQuickstartInstallGhPinsExpiringCredentials(t *testing.T) {
	t.Parallel()

	t.Run("P1 no gh config dir at all: pinned to disabled on a kept gh", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		r := g.run(t, "install_gh")
		cvExpectRow(t, r.rows, "gh", g.pin, g.pin, "kept")
		qgWantFile(t, g.homeCfg(), qgPinnedLine)
		qgWantSetCall(t, r.log, g.homeDir())
		if r.ledger != "" {
			t.Errorf("CONVERGE_FAILURES = %q, want empty", r.ledger)
		}
		info := qgLogLine(t, r.out, "INFO")
		for _, want := range []string{g.homeCfg(), "gh config set expiring_credentials enabled"} {
			if !strings.Contains(info, want) {
				t.Errorf("the [INFO] line must name %q so the operator can opt in: %q", want, info)
			}
		}
	})

	t.Run("P1b a config without the key gains exactly that line", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		g.s.writeFile(g.homeCfg(), qgPreExpiringConfig, 0o600)
		g.run(t, "install_gh")
		qgWantFile(t, g.homeCfg(), qgPreExpiringConfig+qgPinnedLine)
	})

	t.Run("P1c a commented-out key is unset", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		g.s.writeFile(g.homeCfg(), "# expiring_credentials: enabled\n", 0o600)
		g.run(t, "install_gh")
		qgWantFile(t, g.homeCfg(), "# expiring_credentials: enabled\n"+qgPinnedLine)
	})

	t.Run("P1d a converged gh is pinned too", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedPathGh("2.90.0")
		r := g.run(t, "install_gh", "QG_GH_DOWNLOAD=ok")
		cvExpectRow(t, r.rows, "gh", g.pin, g.pin, "converged")
		qgWantFile(t, g.homeCfg(), qgPinnedLine)
	})

	for _, saved := range []string{
		"expiring_credentials: enabled",
		"expiring_credentials: disabled",
		`"expiring_credentials": enabled`,
		`'expiring_credentials': enabled`,
		"expiring_credentials : enabled",
	} {
		saved := saved
		t.Run("P2 a saved value is the operator's: "+saved, func(t *testing.T) {
			g := newQgGhPin(t)
			g.seedLocalConfigGh()
			body := qgPreExpiringConfig + saved + "\n"
			g.s.writeFile(g.homeCfg(), body, 0o600)
			r := g.run(t, "install_gh")
			qgWantFile(t, g.homeCfg(), body)
			if c := qgSetCalls(r.log); len(c) != 0 {
				t.Errorf("a saved value was rewritten: %q", c)
			}
		})
	}

	t.Run("P3 a re-run changes nothing", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		g.run(t, "install_gh")
		if err := os.WriteFile(g.s.logPath, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		r := g.run(t, "install_gh")
		qgWantFile(t, g.homeCfg(), qgPinnedLine)
		if c := qgSetCalls(r.log); len(c) != 0 {
			t.Errorf("the second run set it again: %q", c)
		}
	})

	t.Run("P4 --check writes nothing and calls no gh config", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		r := g.run(t, "CHECK_ONLY=true; install_gh")
		qgWantNoPath(t, filepath.Join(g.s.home, ".config"))
		if c := qgLines(r.log, "gh config", ""); len(c) != 0 {
			t.Errorf("--check ran gh config: %q", c)
		}
	})

	t.Run("P5 GH_CONFIG_DIR is the config gh reads", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		dir := filepath.Join(g.s.base, "gh-config-dir")
		g.s.writeFile(filepath.Join(dir, "config.yml"), "expiring_credentials: enabled\n", 0o600)
		r := g.run(t, "install_gh", "GH_CONFIG_DIR="+dir)
		qgWantFile(t, filepath.Join(dir, "config.yml"), "expiring_credentials: enabled\n")
		qgWantNoPath(t, filepath.Join(g.s.home, ".config"))
		if c := qgSetCalls(r.log); len(c) != 0 {
			t.Errorf("GH_CONFIG_DIR's saved value was ignored: %q", c)
		}
	})

	t.Run("P5b GH_CONFIG_DIR without the key is pinned there, not in HOME", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		dir := filepath.Join(g.s.base, "gh-config-dir")
		g.s.writeFile(g.homeCfg(), "expiring_credentials: enabled\n", 0o600)
		r := g.run(t, "install_gh", "GH_CONFIG_DIR="+dir)
		qgWantFile(t, filepath.Join(dir, "config.yml"), qgPinnedLine)
		qgWantFile(t, g.homeCfg(), "expiring_credentials: enabled\n")
		qgWantSetCall(t, r.log, dir)
	})

	t.Run("P6 XDG_CONFIG_HOME is the config gh reads", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		xdg := filepath.Join(g.s.base, "xdg")
		g.s.writeFile(filepath.Join(xdg, "gh/config.yml"), "expiring_credentials: enabled\n", 0o600)
		r := g.run(t, "install_gh", "XDG_CONFIG_HOME="+xdg)
		qgWantFile(t, filepath.Join(xdg, "gh/config.yml"), "expiring_credentials: enabled\n")
		qgWantNoPath(t, filepath.Join(g.s.home, ".config"))
		if c := qgSetCalls(r.log); len(c) != 0 {
			t.Errorf("XDG_CONFIG_HOME's saved value was ignored: %q", c)
		}
	})

	t.Run("P6b empty GH_CONFIG_DIR and XDG_CONFIG_HOME fall through to HOME", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		g.s.writeFile(g.homeCfg(), "expiring_credentials: enabled\n", 0o600)
		r := g.run(t, "install_gh", "GH_CONFIG_DIR=", "XDG_CONFIG_HOME=")
		qgWantFile(t, g.homeCfg(), "expiring_credentials: enabled\n")
		if c := qgSetCalls(r.log); len(c) != 0 {
			t.Errorf("an empty variable was taken as a directory: %q", c)
		}
	})

	t.Run("P6c XDG_CONFIG_HOME without the key is pinned there, not in HOME", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		xdg := filepath.Join(g.s.base, "xdg")
		g.s.writeFile(g.homeCfg(), "expiring_credentials: enabled\n", 0o600)
		r := g.run(t, "install_gh", "XDG_CONFIG_HOME="+xdg)
		qgWantFile(t, filepath.Join(xdg, "gh/config.yml"), qgPinnedLine)
		qgWantFile(t, g.homeCfg(), "expiring_credentials: enabled\n")
		qgWantSetCall(t, r.log, filepath.Join(xdg, "gh"))
	})

	t.Run("P7 hosts.yml is never touched", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		hosts := g.s.writeFile(filepath.Join(g.homeDir(), "hosts.yml"), qgFakeHosts, 0o600)
		g.run(t, "install_gh")
		qgWantFile(t, hosts, qgFakeHosts)
		qgWantFile(t, g.homeCfg(), qgPinnedLine)
	})

	t.Run("P8 a failed set warns and never aborts install_gh", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedLocalConfigGh()
		r := g.run(t, "install_gh", "QG_GH_SET_RC=1")
		cvExpectRow(t, r.rows, "gh", g.pin, g.pin, "kept")
		qgWantNoPath(t, g.homeCfg())
		if r.ledger != "" {
			t.Errorf("CONVERGE_FAILURES = %q; the pin is a config preference, not the gh row", r.ledger)
		}
		warn := qgLogLine(t, r.out, "WARN")
		for _, want := range []string{g.homeCfg(), "gh config set expiring_credentials disabled"} {
			if !strings.Contains(warn, want) {
				t.Errorf("the [WARN] line must name %q so the operator can pin it by hand: %q", want, warn)
			}
		}
		if strings.Contains(warn, "apt gh") {
			t.Errorf("the [WARN] line must not mention `apt gh`, which the apt-retirement tests match on: %q", warn)
		}
	})

	t.Run("P9 no gh at all: install_gh still returns 0, only the gh row fails, the pin warns", func(t *testing.T) {
		g := newQgGhPin(t)
		r := g.run(t, "install_gh")
		if r.ledger != "gh\n" {
			t.Errorf("CONVERGE_FAILURES = %q, want %q", r.ledger, "gh\n")
		}
		qgLogLine(t, r.out, "WARN")
	})

	t.Run("P10 a failed converge still pins through the gh that answers", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedPathConfigGh("2.106.0")
		r := g.run(t, "install_gh")
		if r.ledger != "gh\n" {
			t.Errorf("CONVERGE_FAILURES = %q, want %q", r.ledger, "gh\n")
		}
		qgWantFile(t, g.homeCfg(), qgPinnedLine)
	})

	t.Run("P11 a gh kept on PATH without ~/.local/bin/gh is pinned", func(t *testing.T) {
		g := newQgGhPin(t)
		g.seedPathConfigGh(g.pin)
		r := g.run(t, "install_gh")
		cvExpectRow(t, r.rows, "gh", g.pin, g.pin, "kept")
		qgWantNoPath(t, g.localGh)
		qgWantFile(t, g.homeCfg(), qgPinnedLine)
	})
}

func TestQuickstartInstallGhPinShape(t *testing.T) {
	content := readQuickstart(t)
	install := cvCode(topLevelShellFunction(content, "install_gh"))
	t.Run("S1 install_gh pins after converging and retiring, outside _install_gh", func(t *testing.T) {
		cvSequence(t, "install_gh", install, []cvAnchor{
			cvLit(`_converge gh "$GH_VERSION"`),
			cvLit(`_retire_apt_gh /usr/local/bin`),
			cvLine("the pin call", `^[ \t]+_pin_gh_expiring_credentials\b`),
		})
		if inner := extractShellFunction(content, "_install_gh"); strings.Contains(inner, "expiring") {
			t.Error("_install_gh only runs on drift; a pin there never reaches a kept gh")
		}
	})
	t.Run("S2 the pin helper is top level, CHECK_ONLY-guarded first, bash-3.2 clean", func(t *testing.T) {
		helper := topLevelShellFunction(content, "_pin_gh_expiring_credentials")
		if helper == "" {
			t.Fatal("_pin_gh_expiring_credentials() is not defined at top level")
		}
		body := cvCode(helper)
		cvSequence(t, "_pin_gh_expiring_credentials", body, []cvAnchor{
			cvLit(`[ "$CHECK_ONLY" = true ] && return 0`),
			cvLit(`config set expiring_credentials disabled`),
		})
		for _, re := range cvBash32Avoid {
			if m := re.FindString(body); m != "" {
				t.Errorf("uses %q, which macOS's bash 3.2 lacks (D-11)", strings.TrimSpace(m))
			}
		}
	})
}

const (
	qdPinCmd    = `docker exec -u dev "$CONTAINER_NAME" gh config set expiring_credentials disabled`
	qdLoginLine = `echo "$GH_TOKEN" | docker exec -i -u dev "$CONTAINER_NAME" gh auth login --with-token`
)

func qdStep4(t *testing.T) string {
	t.Helper()
	content := readRepoFile(t, "quickdocker.sh")
	start := strings.Index(content, "# ─── Step 4:")
	end := strings.Index(content, "# ─── Step 5:")
	if start < 0 || end < start {
		t.Fatal("quickdocker.sh has no Step 4 section ahead of Step 5")
	}
	return content[start:end]
}

// qdPinBlock returns the whole statement that runs the pin: an if…fi, or the line and its continuations.
func qdPinBlock(t *testing.T, step4 string) string {
	t.Helper()
	lines := strings.Split(step4, "\n")
	for i, l := range lines {
		if !strings.Contains(l, qdPinCmd) {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(l), "if ") {
			for j := i + 1; j < len(lines); j++ {
				if strings.TrimSpace(lines[j]) == "fi" {
					return strings.Join(lines[i:j+1], "\n")
				}
			}
			t.Fatalf("the pin's if has no fi:\n%s", strings.Join(lines[i:], "\n"))
		}
		j := i
		for j+1 < len(lines) && strings.HasSuffix(strings.TrimRight(lines[j], " \t"), `\`) {
			j++
		}
		return strings.Join(lines[i:j+1], "\n")
	}
	t.Fatalf("quickdocker.sh Step 4 never runs `%s`", qdPinCmd)
	return ""
}

func TestQuickdockerPinsGhExpiringCredentialsBeforeLogin(t *testing.T) {
	step4 := qdStep4(t)

	t.Run("the PAT login is unchanged", func(t *testing.T) {
		if strings.Count(step4, qdLoginLine) != 1 {
			t.Errorf("Step 4 must still log in exactly once with `%s`", qdLoginLine)
		}
	})

	t.Run("the pin runs as dev in the fresh container before the login", func(t *testing.T) {
		pin, login := strings.Index(step4, qdPinCmd), strings.Index(step4, qdLoginLine)
		if pin < 0 || login < 0 || pin > login {
			t.Errorf("`%s` must precede `%s` in Step 4 (pin at %d, login at %d): the login on a gh >= 2.108.0 image saves its template's `enabled` first", qdPinCmd, qdLoginLine, pin, login)
		}
	})

	for _, tc := range []struct {
		name, rc, want, notWant string
	}{
		{"a successful pin names the opt-in", "0", "gh config set expiring_credentials enabled", "WARNING"},
		{"a failed pin warns and quickdocker carries on", "1", "WARNING", ""},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			block := qdPinBlock(t, step4)
			bin := t.TempDir()
			log := filepath.Join(bin, "docker.log")
			if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\necho \"docker $*\" >>\""+log+"\"\nexit "+tc.rc+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", "-c", "set -euo pipefail\nCONTAINER_NAME=af-test\n"+block+"\necho REACHED\n")
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + bin, "LANG=C"}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "REACHED") {
				t.Fatalf("the pin must never abort quickdocker under set -euo pipefail: %v\n%s", err, out)
			}
			calls, _ := os.ReadFile(log)
			if got := strings.TrimSpace(string(calls)); got != "docker exec -u dev af-test gh config set expiring_credentials disabled" {
				t.Errorf("docker was called as %q", got)
			}
			if !strings.Contains(string(out), tc.want) {
				t.Errorf("output lacks %q:\n%s", tc.want, out)
			}
			if tc.notWant != "" && strings.Contains(string(out), tc.notWant) {
				t.Errorf("output has %q:\n%s", tc.notWant, out)
			}
		})
	}
}
