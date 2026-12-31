//go:build !afinert

package tmux

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// effectsFakeTmux is the only `tmux` on PATH: it records argv, answers the copy-mode read with 0,
// and fails everything else as a missing session, so no real server is reachable.
func effectsFakeTmux(t *testing.T) func() [][]string {
	t.Helper()
	bin := t.TempDir()
	log := filepath.Join(t.TempDir(), "argv.log")
	script := "#!/bin/sh\n" +
		"printf '%s\\037' \"$@\" >> '" + log + "'\nprintf '\\n' >> '" + log + "'\n" +
		"if [ \"$1\" = list-panes ]; then echo 0; exit 0; fi\n" +
		"echo \"can't find session: $3\" >&2\nexit 1\n"
	if err := os.WriteFile(filepath.Join(bin, "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	return func() [][]string {
		data, err := os.ReadFile(log)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		var calls [][]string
		for _, line := range strings.Split(strings.TrimSuffix(string(data), "\n"), "\n") {
			calls = append(calls, strings.Split(strings.TrimSuffix(line, "\x1f"), "\x1f"))
		}
		return calls
	}
}

func effectsLogBesideBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(exe), "effects.log")
}

func TestDefaultBuildUsesRealPrimitives(t *testing.T) {
	if inertBuild {
		t.Fatal("inertBuild is true in the default build")
	}
	logPath := effectsLogBesideBinary(t)
	_, statErr := os.Stat(logPath)
	existedBefore := statErr == nil

	tx := &Tmux{guard: false}
	for _, tc := range []struct {
		name string
		call func() error
		want []string
	}{
		{"kill-session", func() error { return tx.KillSession("af-vt-x") }, []string{"kill-session", "-t", "=af-vt-x"}},
		{"respawn-pane", func() error { return tx.RespawnPane("%9", "true") }, []string{"respawn-pane", "-k", "-t", "%9", "true"}},
		{"send-keys", func() error { return tx.SendKeysRaw("af-vt-x", "C-c") }, []string{"send-keys", "-t", "af-vt-x", "C-c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := effectsFakeTmux(t)
			if err := tc.call(); !errors.Is(err, ErrSessionNotFound) {
				t.Errorf("%s returned %v, want the fake's ErrSessionNotFound", tc.name, err)
			}
			if got := calls(); !slices.ContainsFunc(got, func(c []string) bool { return slices.Equal(c, tc.want) }) {
				t.Errorf("the fake tmux never received %q: %q", tc.want, got)
			}
		})
	}

	if _, err := os.Stat(logPath); err == nil && !existedBefore {
		t.Errorf("the default build wrote %s", logPath)
	}
}

// TestEffectRouting pins the three tmux writes the inert build records, and the reads and the
// copy-mode cancel that must stay real in every build.
func TestEffectRouting(t *testing.T) {
	funcs := effectsTmuxFuncs(t)

	t.Run("routes_three_primitives", func(t *testing.T) {
		for name, verb := range map[string]string{"KillSession": "kill-session", "RespawnPane": "respawn-pane", "SendKeysRaw": "send-keys"} {
			if !effectsCallsWith(funcs[name], "effect", verb) {
				t.Errorf("%s does not call t.effect(%q, …)", name, verb)
			}
			if effectsCallsWith(funcs[name], "run", verb) {
				t.Errorf("%s still calls t.run(%q, …)", name, verb)
			}
		}
	})

	t.Run("guard_first", func(t *testing.T) {
		for _, name := range []string{"KillSession", "RespawnPane", "SendKeysRaw"} {
			fd := funcs[name]
			if fd == nil || len(fd.Body.List) == 0 {
				t.Fatalf("%s not found", name)
			}
			first, ok := fd.Body.List[0].(*ast.IfStmt)
			if !ok || !effectsIsMethodCall(first.Cond, "guardOp") {
				t.Errorf("%s: the first statement must be `if t.guardOp(...)`", name)
			}
		}
	})

	t.Run("copy_mode_stays_real", func(t *testing.T) {
		fd := funcs["exitCopyMode"]
		if !effectsCallsWith(fd, "run", "send-keys") {
			t.Error("exitCopyMode must keep its real t.run(\"send-keys\", …) cancel")
		}
		if effectsCallsMethod(fd, "effect") {
			t.Error("exitCopyMode must not be routed through effect")
		}
	})

	t.Run("run_stays_real", func(t *testing.T) {
		fd := funcs["run"]
		if !effectsCallsSelector(fd, "exec", "Command") || !effectsCallsIdent(fd, "recordRealExec") {
			t.Error("run must still exec tmux and record the real exec")
		}
	})
}

func effectsTmuxFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "tmux.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*ast.FuncDecl{}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil {
			out[fd.Name.Name] = fd
		}
	}
	return out
}

func effectsIsMethodCall(e ast.Expr, method string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	sel, ok := call.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == method
}

func effectsCallsMethod(fd *ast.FuncDecl, method string) bool {
	found := false
	if fd != nil {
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if e, ok := n.(ast.Expr); ok && effectsIsMethodCall(e, method) {
				found = true
			}
			return true
		})
	}
	return found
}

func effectsCallsWith(fd *ast.FuncDecl, method, verb string) bool {
	found := false
	if fd != nil {
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || !effectsIsMethodCall(call, method) || len(call.Args) == 0 {
				return true
			}
			if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Value == `"`+verb+`"` {
				found = true
			}
			return true
		})
	}
	return found
}

func effectsCallsSelector(fd *ast.FuncDecl, pkg, name string) bool {
	found := false
	if fd != nil {
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == name {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == pkg {
					found = true
				}
			}
			return true
		})
	}
	return found
}

func effectsCallsIdent(fd *ast.FuncDecl, name string) bool {
	found := false
	if fd != nil {
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if id, ok := call.Fun.(*ast.Ident); ok && id.Name == name {
					found = true
				}
			}
			return true
		})
	}
	return found
}
