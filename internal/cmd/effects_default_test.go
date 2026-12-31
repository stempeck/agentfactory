//go:build !afinert

package cmd

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestDefaultBuildUsesRealPrimitives(t *testing.T) {
	if inertBuild {
		t.Fatal("inertBuild is true in the default build")
	}

	child := exec.Command("true")
	if err := child.Run(); err != nil {
		t.Fatal(err)
	}
	if err := deliverSignal(child.Process.Pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Errorf("deliverSignal(reaped pid, 0) = %v, want ESRCH from a real kill(2)", err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(filepath.Dir(exe), "effects.log")
	_, statErr := os.Stat(logPath)
	existedBefore := statErr == nil
	noteRefusalEffect([]string{"down", "--all"}, "test")
	if _, err := os.Stat(logPath); err == nil && !existedBefore {
		t.Errorf("the default build's noteRefusalEffect wrote %s", logPath)
	}
}

// TestSignalProcessDefaultIsDeliverSignal: TestMain replaces signalProcess, so only the source
// shows its production default.
func TestSignalProcessDefaultIsDeliverSignal(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "orphan_sweep.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		gd, ok := d.(*ast.GenDecl)
		if !ok || gd.Tok != token.VAR {
			continue
		}
		for _, s := range gd.Specs {
			vs := s.(*ast.ValueSpec)
			if len(vs.Names) != 1 || vs.Names[0].Name != "signalProcess" {
				continue
			}
			if len(vs.Values) != 1 {
				t.Fatalf("signalProcess has %d values", len(vs.Values))
			}
			if id, ok := vs.Values[0].(*ast.Ident); !ok || id.Name != "deliverSignal" {
				t.Errorf("signalProcess's production default must be deliverSignal")
			}
			return
		}
	}
	t.Fatal("var signalProcess not found in orphan_sweep.go")
}

// TestRefusalSitesNoteBeforeReturn: each teardown refusal records its inert effect on the
// statement immediately before it returns.
func TestRefusalSitesNoteBeforeReturn(t *testing.T) {
	const want = "noteRefusalEffect(os.Args[1:], observedTeardownSignals())"
	sites, noted := 0, 0
	for _, file := range []string{"authority.go", "helpers.go"} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			block, ok := n.(*ast.BlockStmt)
			if !ok {
				return true
			}
			for i, stmt := range block.List {
				if !returnsTeardownRefusal(stmt) {
					continue
				}
				sites++
				if i > 0 {
					var b strings.Builder
					_ = printer.Fprint(&b, fset, block.List[i-1])
					if b.String() == want {
						noted++
						continue
					}
				}
				t.Errorf("%s:%d: the refusal return is not preceded by %s", file, fset.Position(stmt.Pos()).Line, want)
			}
			return true
		})
	}
	if sites != 2 || noted != 2 {
		t.Errorf("refusal sites = %d, noted = %d; want 2 and 2", sites, noted)
	}
}

func returnsTeardownRefusal(stmt ast.Stmt) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	if !ok || len(ret.Results) != 1 {
		return false
	}
	u, ok := ret.Results[0].(*ast.UnaryExpr)
	if !ok || u.Op != token.AND {
		return false
	}
	lit, ok := u.X.(*ast.CompositeLit)
	if !ok {
		return false
	}
	id, ok := lit.Type.(*ast.Ident)
	return ok && id.Name == "teardownRefusedError"
}
