//go:build verifyteardown && linux

package verifyteardown

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func shLine(argv []string) string {
	q := make([]string, len(argv))
	for i, a := range argv {
		q[i] = shQuote(a)
	}
	return strings.Join(q, " ")
}

// wrapperScript records the exit status of the binary it runs and never execs it, so the line
// is written after af has finished. Cells are attributed by the harness's markers, because
// env -i removes any cell id from the environment.
func wrapperScript(target, wrapperLog string) string {
	return "#!/bin/sh\n" +
		shQuote(target) + ` "$@"; rc=$?` + "\n" +
		`printf '%s\t%s\t%s\t%s\t%s\n' "$$" "$rc" "${TMUX_TMPDIR-}" "${TMUX-}" "$*" >> ` + shQuote(wrapperLog) + "\n" +
		`exit "$rc"` + "\n"
}

// shimScript stands in for the merge base's bare-name pgrep/pkill sweep. It never forwards.
func shimScript(name, log string) string {
	return "#!/bin/sh\nprintf '%s %s\\n' " + shQuote(name) + ` "$*" >> ` + shQuote(log) + "\nexit 0\n"
}

// standInScript is an agent the cell starts from. It waits for the harness's go-ahead so its
// launch environ can be read before the route runs, and it never execs, so that environ stays in
// the lineage of everything the route starts.
const standInScript = "#!/bin/bash\nIFS= read -r go && [ \"$go\" = run ] || exit 125\n\"$@\"; exit $?\n"

func recorderScript(name, log string) string {
	return "#!/bin/sh\nprintf '%s %s\\n' " + shQuote(name) + ` "$*" >> ` + shQuote(log) + "\nexit 0\n"
}

func writeFile(path, content string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), mode)
}

func (st *stage) panePATH(venvBin string) string {
	dirs := []string{filepath.Join(st.dir, "panebin"), filepath.Join(st.dir, "stubbin")}
	if st.name == stageBaseline {
		dirs = append(dirs, filepath.Join(st.dir, "bin"))
	}
	return strings.Join(append(dirs, venvBin, "/usr/bin", "/bin"), ":")
}

// writeHome comes before any git call: the allowlisted env carries no GIT_* and the stage HOME
// would otherwise have no identity for git commit.
func (h *harness) writeHome(st *stage) error {
	profileDirs := []string{filepath.Join(st.dir, "panebin"), filepath.Join(st.dir, "stubbin")}
	if st.name == stageBaseline {
		profileDirs = append(profileDirs, filepath.Join(st.dir, "bin"))
	}
	if err := writeFile(filepath.Join(st.dir, "home", ".bash_profile"),
		"export PATH="+shQuote(strings.Join(profileDirs, ":"))+`:"$PATH"`+"\n", 0o644); err != nil {
		return err
	}
	return writeFile(filepath.Join(st.dir, "home", ".gitconfig"), "[user]\n\tname = vt\n\temail = vt@invalid\n", 0o644)
}

func (h *harness) writeFixtures(st *stage) error {
	bin := filepath.Join(st.dir, "bin")
	files := map[string]string{
		filepath.Join(bin, "af"):                      wrapperScript(filepath.Join(bin, "af.real"), h.wrapperLog),
		filepath.Join(st.dir, "panebin", "gh"):        "#!/bin/sh\nexit 1\n",
		filepath.Join(st.dir, "standin.sh"):           standInScript,
		filepath.Join(st.dir, "src", "quickstart.sh"): recorderScript("quickstart", st.srcCalls),
	}
	if st.name == stageBaseline {
		for _, name := range []string{"pgrep", "pkill"} {
			files[filepath.Join(bin, name)] = shimScript(name, filepath.Join(st.dir, "shims.log"))
		}
	}
	for path, content := range files {
		if err := writeFile(path, content, 0o755); err != nil {
			return err
		}
	}
	makefile := "install:\n\tprintf 'install\\n' >> " + shQuote(st.srcCalls) + "\n"
	if err := writeFile(filepath.Join(st.dir, "src", "Makefile"), makefile, 0o644); err != nil {
		return err
	}
	// The panes run af through a link, so they write no wrapper lines, and os.Executable resolves
	// to bin/, so every effect lands in one effects.log.
	return os.Symlink(filepath.Join("..", "bin", "af.real"), filepath.Join(st.dir, "panebin", "af"))
}

// writeSource is the stage's recording copy of the af source: the compiled source root and
// every --af-src point here, never at a checkout whose quickstart.sh and Makefile are real.
func (h *harness) writeSource(st *stage) error {
	src := filepath.Join(st.dir, "src")
	tarPath := filepath.Join(st.dir, "src.tar")
	if o := runBounded(harnessCmd(h.hostEnv, h.repo, "git", "archive", "--format=tar", "-o", tarPath, st.rev), "", setupBound); !o.ok() {
		return fmt.Errorf("git archive %s: %s", st.rev, o)
	}
	if err := os.MkdirAll(src, 0o755); err != nil {
		return err
	}
	if o := runBounded(harnessCmd(h.hostEnv, src, "tar", "-xf", tarPath), "", setupBound); !o.ok() {
		return fmt.Errorf("tar -xf %s: %s", tarPath, o)
	}
	if err := os.Remove(tarPath); err != nil {
		return err
	}
	// Only the worker's formula is kept, so a redeploy cell regenerates one agent, not every one.
	formulas, err := filepath.Glob(filepath.Join(src, "internal", "cmd", "install_formulas", "*.formula.toml"))
	if err != nil {
		return err
	}
	for _, f := range formulas {
		if filepath.Base(f) != workerRole+".formula.toml" {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	return nil
}
