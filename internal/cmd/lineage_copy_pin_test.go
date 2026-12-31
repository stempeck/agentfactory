package cmd

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// The web console is a separate module that may not import this one, so it carries a copy of the
// caller-lineage reader. The pin compares tokens, not bytes: the package clauses differ and
// comments are free to.
var lineageCopyPairs = []string{"agent_lineage.go", "agent_lineage_linux.go", "agent_lineage_other.go"}

func lineageCopyPaths(t *testing.T, file string) (root, web string) {
	t.Helper()
	mod := findModuleRoot(t)
	return filepath.Join(mod, "internal", "cmd", file), filepath.Join(mod, "web", "internal", "rendezvous", file)
}

// declTokens returns, per top-level declaration name (imports excluded), the go/scanner
// token stream of that declaration with comments dropped.
func declTokens(t *testing.T, path string) map[string][]string {
	t.Helper()
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	off := func(p token.Pos) int { return fset.Position(p).Offset }

	decls := map[string][]string{}
	add := func(name string, lead []string, from, to token.Pos) {
		key := name
		for n := 2; decls[key] != nil; n++ {
			key = fmt.Sprintf("%s#%d", name, n)
		}
		decls[key] = append(lead, scanTokens(t, path, src[off(from):off(to)])...)
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				recv := d.Recv.List[0].Type
				name = string(src[off(recv.Pos()):off(recv.End())]) + "." + name
			}
			add(name, nil, d.Pos(), d.End())
		case *ast.GenDecl:
			if d.Tok == token.IMPORT {
				continue
			}
			// A grouped declaration's keyword sits outside each spec, so it is carried in front of
			// every spec: turning a var into a const must still differ.
			for _, s := range d.Specs {
				switch s := s.(type) {
				case *ast.TypeSpec:
					add(s.Name.Name, []string{d.Tok.String()}, s.Pos(), s.End())
				case *ast.ValueSpec:
					names := make([]string, len(s.Names))
					for i, n := range s.Names {
						names[i] = n.Name
					}
					add(strings.Join(names, ","), []string{d.Tok.String()}, s.Pos(), s.End())
				}
			}
		}
	}
	return decls
}

func scanTokens(t *testing.T, path string, seg []byte) []string {
	t.Helper()
	file := token.NewFileSet().AddFile(path, -1, len(seg))
	var s scanner.Scanner
	s.Init(file, seg, func(pos token.Position, msg string) { t.Fatalf("scan %s: %s", path, msg) }, 0)
	var toks []string
	for {
		_, tok, lit := s.Scan()
		if tok == token.EOF {
			return toks
		}
		// An inserted semicolon's literal is "\n"; an explicit one is ";". Both end the statement.
		if tok == token.SEMICOLON {
			lit = ";"
		}
		if lit == "" {
			lit = tok.String()
		}
		toks = append(toks, lit)
	}
}

func declDiffs(root, web map[string][]string) []string {
	var diffs []string
	for name, toks := range root {
		other, ok := web[name]
		switch {
		case !ok:
			diffs = append(diffs, name+": missing from the web copy")
		case !reflect.DeepEqual(toks, other):
			diffs = append(diffs, fmt.Sprintf("%s: tokens differ\n    root: %s\n    web:  %s",
				name, strings.Join(toks, " "), strings.Join(other, " ")))
		}
	}
	for name := range web {
		if _, ok := root[name]; !ok {
			diffs = append(diffs, name+": missing from internal/cmd")
		}
	}
	sort.Strings(diffs)
	return diffs
}

func TestLineageCopyPin(t *testing.T) {
	for _, file := range lineageCopyPairs {
		t.Run(file, func(t *testing.T) {
			rootPath, webPath := lineageCopyPaths(t, file)
			root, web := declTokens(t, rootPath), declTokens(t, webPath)
			if len(root) == 0 || len(web) == 0 {
				t.Fatalf("%s: no declarations (internal/cmd %d, web %d)", file, len(root), len(web))
			}
			for _, d := range declDiffs(root, web) {
				t.Errorf("%s: %s", file, d)
			}
		})
	}
}

func TestLineageCopyPin_DetectsOneSidedEdit(t *testing.T) {
	rootPath, webPath := lineageCopyPaths(t, "agent_lineage_linux.go")
	src, err := os.ReadFile(rootPath)
	if err != nil {
		t.Fatalf("read %s: %v", rootPath, err)
	}
	const literal = `"/proc"`
	if !strings.Contains(string(src), literal) {
		t.Fatalf("%s has no %s literal to edit; pick another code token", rootPath, literal)
	}
	const pkgClause = "package cmd\n"
	if !strings.Contains(string(src), pkgClause) {
		t.Fatalf("%s has no %q clause to anchor a comment on", rootPath, pkgClause)
	}

	dir := t.TempDir()
	codeEdit := filepath.Join(dir, "code_edit.go")
	commentEdit := filepath.Join(dir, "comment_edit.go")
	writeFile := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}
	writeFile(codeEdit, strings.Replace(string(src), literal, `"/prod"`, 1))
	writeFile(commentEdit, strings.Replace(string(src), pkgClause,
		pkgClause+"\n// A comment-only edit: the pin must not fail on it.\n", 1))

	web := declTokens(t, webPath)
	if diffs := declDiffs(declTokens(t, codeEdit), web); len(diffs) == 0 {
		t.Errorf("changing %s to %q in one copy left the pin green; it compares nothing", literal, "/prod")
	}
	if diffs := declDiffs(declTokens(t, commentEdit), web); len(diffs) != 0 {
		t.Errorf("a comment-only edit failed the pin:\n  %s", strings.Join(diffs, "\n  "))
	}
}
