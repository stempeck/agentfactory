package cmd

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stempeck/agentfactory/internal/session"
)

// stringLiteralsInFunc returns every string-literal value inside the top-level function
// funcName in the Go source file at path (go/parser mode 0, so comments are excluded). It
// reads the "af-"/"af-test-" literals hardcoded inside tmux.isProductionIdentity without
// importing that unexported function (internal/tmux exports no equivalent symbol).
func stringLiteralsInFunc(t *testing.T, path, funcName string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var lits []string
	for _, decl := range f.Decls {
		fd, isFunc := decl.(*ast.FuncDecl)
		if !isFunc || fd.Name.Name != funcName {
			continue
		}
		ast.Inspect(fd, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if s, err := strconv.Unquote(lit.Value); err == nil {
					lits = append(lits, s)
				}
			}
			return true
		})
	}
	return lits
}

// TestKillScopeDrift pins the hand-coupled kill-scope values that six_sigma_gaps.md Gap 8 flagged
// as silent-drift risks. They are not linked by any production code path and already mutated once
// together (edaecb2c); this test IS the enforcing link. It lives in package cmd because only cmd
// imports BOTH internal/session (the launch constant + Prefix) and internal/tmux (the
// isProductionIdentity prefix literal) — session imports tmux, so an import cycle forbids a single
// shared const for the prefix.
//
// It fails red if ANY one value is changed in isolation:
//   - session/session.go   the launch line must be built from session.LaunchCommand, and the
//     orphan sweep must recognise that constant's argv
//   - internal/session/names.go Prefix ("af-"), mirrored by tmux.isProductionIdentity
func TestKillScopeDrift(t *testing.T) {
	root := findModuleRoot(t)

	// Coupling 1: the sweep matches whatever session.LaunchCommand says, so the launch line must
	// come from that constant and nothing else.
	if drift := launchDriftIn(filepath.Join(root, "internal", "session", "session.go")); drift != "" {
		t.Errorf("kill-scope drift in internal/session/session.go: %s", drift)
	}
	if !isClaudeLaunch(nulArgv(session.LaunchCommand)) {
		t.Errorf("kill-scope drift: the orphan sweep does not recognise the NUL-separated argv of session.LaunchCommand %q", session.LaunchCommand)
	}
	if !strings.HasPrefix(session.LaunchCommand, "claude ") {
		t.Errorf("session.LaunchCommand = %q, want it to start with \"claude \"", session.LaunchCommand)
	}

	// Coupling 2: isProductionIdentity hardcodes the session prefix instead of referencing
	// session.Prefix (an import cycle forbids the reference), so the two must be asserted to
	// agree here. session.Prefix is read as the exported symbol; the tmux.go literal is read
	// from source.
	lits := stringLiteralsInFunc(t, filepath.Join(root, "internal", "tmux", "tmux.go"), "isProductionIdentity")
	if len(lits) == 0 {
		t.Fatal("drift scan found no string literals in tmux.isProductionIdentity — the scan matches nothing and guards nothing")
	}
	found := false
	for _, l := range lits {
		if l == session.Prefix {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("kill-scope drift: session.Prefix = %q is not among the literals hardcoded in tmux.isProductionIdentity (%q).\n"+
			"names.go's Prefix and tmux.go's isProductionIdentity prefix must stay in lockstep (six_sigma_gaps.md Gap 8).",
			session.Prefix, lits)
	}

	// Coupling 3 (PR 544 N1): the "af-test-" hermetic-namespace exclusion is a raw literal duplicated in
	// BOTH tmux.isProductionIdentity AND its cmd-package reimplementation cmd.isAfProductionSession
	// (authority.go) — neither can reference a shared constant (import cycle / unexported symbol). A
	// rename of the hermetic prefix must be caught here, or the two production-session classifiers
	// silently diverge. Coupling 1/2 above pin only the "af-" half and only tmux.go; this pins "af-test-"
	// in both functions.
	const hermeticPrefix = "af-test-"
	for _, fn := range []struct{ path, name string }{
		{filepath.Join(root, "internal", "tmux", "tmux.go"), "isProductionIdentity"},
		{filepath.Join(root, "internal", "cmd", "authority.go"), "isAfProductionSession"},
	} {
		fnLits := stringLiteralsInFunc(t, fn.path, fn.name)
		has := false
		for _, l := range fnLits {
			if l == hermeticPrefix {
				has = true
				break
			}
		}
		if !has {
			t.Errorf("kill-scope drift: %s no longer hardcodes the hermetic test prefix %q (literals: %q).\n"+
				"tmux.isProductionIdentity and cmd.isAfProductionSession must exclude the SAME hermetic namespace, "+
				"or the production-session classifier diverges (six_sigma_gaps.md Gap 8; PR 544 N1).",
				fn.name, hermeticPrefix, fnLits)
		}
	}
}

func nulArgv(s string) []byte { return []byte(strings.ReplaceAll(s, " ", "\x00")) }

// launchDriftIn returns "" when the first `claude :=` in the Go file at path is assigned the
// LaunchCommand identifier, and a description of the drift otherwise.
func launchDriftIn(path string) string {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		return fmt.Sprintf("cannot parse %s: %v", path, err)
	}
	var rhs ast.Expr
	ast.Inspect(f, func(n ast.Node) bool {
		if rhs != nil {
			return false
		}
		asn, ok := n.(*ast.AssignStmt)
		if !ok || asn.Tok != token.DEFINE || len(asn.Lhs) != 1 || len(asn.Rhs) != 1 {
			return true
		}
		if id, ok := asn.Lhs[0].(*ast.Ident); ok && id.Name == "claude" {
			rhs = asn.Rhs[0]
			return false
		}
		return true
	})
	if rhs == nil {
		return "no `claude :=` assignment found, so the launch line is no longer checked"
	}
	if id, ok := rhs.(*ast.Ident); ok && id.Name == "LaunchCommand" {
		return ""
	}
	return fmt.Sprintf("`claude :=` is assigned %s, not LaunchCommand", types.ExprString(rhs))
}

func TestKillScopeDrift_DetectsLiteralLaunch(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name, src string
		drift     bool
	}{
		{"literal", "package s\n\nfunc build() string {\n\tclaude := \"claude --x\"\n\treturn claude\n}\n", true},
		{"constant", "package s\n\nconst LaunchCommand = \"claude --x\"\n\nfunc build() string {\n\tclaude := LaunchCommand\n\treturn claude\n}\n", false},
		{"missing", "package s\n\nfunc build() string {\n\treturn \"claude --x\"\n}\n", true},
	} {
		path := filepath.Join(dir, tc.name+".go")
		if err := os.WriteFile(path, []byte(tc.src), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := launchDriftIn(path); (got != "") != tc.drift {
			t.Errorf("%s: launchDriftIn = %q, want drift=%v", tc.name, got, tc.drift)
		}
	}
}
