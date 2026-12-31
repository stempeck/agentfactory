package tmuxisolation

import (
	"fmt"
	"go/parser"
	"go/token"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestShqRoundTripsThroughSh(t *testing.T) {
	inputs := []string{"plain", "a b", "it's", "$HOME", "`x`", `a\b`, `"q"`, "new\nline", "''", ",comma"}
	for _, s := range inputs {
		out, err := exec.Command("/bin/sh", "-c", "printf %s "+shq(s)).Output()
		if err != nil || string(out) != s {
			t.Errorf("sh read shq(%q) back as %q (err %v)", s, out, err)
		}
	}
	out, err := exec.Command("/bin/sh", "-c", `set -- `+shqAll(inputs)+`; printf '%s\0' "$@"`).Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); fmt.Sprint(got) != fmt.Sprint(inputs) {
		t.Errorf("shqAll round trip = %q, want %q", got, inputs)
	}
}

func TestCheckRemovableRefusesUnsafePaths(t *testing.T) {
	for _, p := range []string{"", "relative/dir", "/", "/a/../b", "/a/b/"} {
		if err := checkRemovable(p); err == nil {
			t.Errorf("checkRemovable(%q) accepted a path the holder's rm -rf must never get", p)
		}
	}
	if err := checkRemovable("/a/b", "/c"); err != nil {
		t.Errorf("checkRemovable refused absolute clean paths: %v", err)
	}
}

// TestRemovablePathsNormalisesAndRefusesRoot runs only the helper: an entry that resolves to / or
// to the cwd must never reach a real Setup, whose removal would then act on it.
func TestRemovablePathsNormalisesAndRefusesRoot(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ in, want string }{
		{"/a//b", "/a/b"},
		{"/a/b/", "/a/b"},
		{"/a/./b", "/a/b"},
		{"/a/x/../b", "/a/b"},
		{"rel", filepath.Join(wd, "rel")},
		{"./rel/", filepath.Join(wd, "rel")},
	} {
		got, err := removablePaths([]string{tc.in})
		if err != nil || len(got) != 1 || got[0] != tc.want {
			t.Errorf("removablePaths(%q) = %q, %v; want [%q]", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"", "/", "//", "///", "/.", "/a/..", "/a/../", "/../.."} {
		if got, err := removablePaths([]string{in}); err == nil {
			t.Errorf("removablePaths(%q) = %q; want a refusal", in, got)
		}
		if got, err := removablePaths([]string{"/ok", in}); err == nil {
			t.Errorf("removablePaths(/ok, %q) = %q; want a refusal", in, got)
		}
	}
	raw := []string{"/a//b"}
	if _, err := removablePaths(raw); err != nil || raw[0] != "/a//b" {
		t.Errorf("removablePaths rewrote its caller's slice to %q (err %v)", raw, err)
	}
}

// TestStopRefusal pins every clause that must hold before Setup may stop a server. It runs only
// the predicate: a broken guard exercised for real could stop the factory's server.
func TestStopRefusal(t *testing.T) {
	base, err := os.MkdirTemp("", "tsr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	base, _ = filepath.Abs(base)
	dir, err := os.MkdirTemp(base, "af-tmux-isolation-")
	if err != nil {
		t.Fatal(err)
	}
	sock := sockPath(dir)
	if len(sock) >= maxSocketPath {
		t.Fatalf("TMPDIR %s is too long for a unix socket path (%d bytes at %s)", os.TempDir(), len(sock), sock)
	}
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	other := filepath.Join(base, "other-dir")
	if err := os.MkdirAll(filepath.Join(other, fmt.Sprintf("tmux-%d", os.Getuid())), 0o700); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(base, "plain")
	if err := os.WriteFile(plain, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	setOriginal := func(tmuxVal, tmpdir string) {
		prevTMUX, prevDir := originalTMUX, originalTMUXTMPDIR
		originalTMUX, originalTMUXTMPDIR = tmuxVal, tmpdir
		t.Cleanup(func() { originalTMUX, originalTMUXTMPDIR = prevTMUX, prevDir })
	}

	if err := stopRefusal(dir, sock); err != nil {
		t.Fatalf("a well-formed private socket was refused: %v", err)
	}
	refused := map[string][2]string{
		"relative dir":            {"af-tmux-isolation-1", filepath.Join("af-tmux-isolation-1", fmt.Sprintf("tmux-%d", os.Getuid()), "default")},
		"dir without the prefix":  {other, sockPath(other)},
		"sock not under dir":      {dir, filepath.Join(base, "default")},
		"sock missing":            {dir + "x", sockPath(dir + "x")},
		"sock not a socket":       {dir, plain},
		"the default tmux socket": {"/tmp", fmt.Sprintf("/tmp/tmux-%d/default", os.Getuid())},
	}
	for name, c := range refused {
		if err := stopRefusal(c[0], c[1]); err == nil {
			t.Errorf("%s: stopRefusal(%q, %q) allowed a stop", name, c[0], c[1])
		}
	}
	setOriginal(sock+",4242,0", "")
	if err := stopRefusal(dir, sock); err == nil {
		t.Error("the socket named by the original TMUX was not refused")
	}
	setOriginal("", dir)
	if err := stopRefusal(dir, sock); err == nil {
		t.Error("the socket under the original TMUX_TMPDIR was not refused")
	}
}

// TestImportsOnlyStdlib keeps the package importable from the four packages without a cycle.
func TestImportsOnlyStdlib(t *testing.T) {
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", func(fi os.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		for name, f := range pkg.Files {
			for _, imp := range f.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				if first, _, _ := strings.Cut(path, "/"); strings.Contains(first, ".") {
					t.Errorf("%s imports %s: the package must import only the standard library", name, path)
				}
			}
		}
	}
}
