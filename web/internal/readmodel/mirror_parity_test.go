package readmodel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// unmappedAfKeys are the keys af emits that nothing in the console reads. The list is the only
// place a key may be left out of the mirror, so leaving one out is a reviewed decision.
var unmappedAfKeys = []string{"foreign_root", "window_applied", "window_declared"}

// repoRoot walks up from the package dir (the test's CWD) to the directory that holds quickstart.sh.
// Copied from web/internal/exec/validate_test.go: a _test.go helper in another package cannot be
// imported.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		if _, err := os.Stat(filepath.Join(dir, "quickstart.sh")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	t.Fatalf("could not locate quickstart.sh by walking up from %q", dir)
	return ""
}

// afListKeys reads the JSON key of every field of af-core's agentListItem from its source. This
// module may not import af-core, so the struct is parsed rather than reflected.
func afListKeys(t *testing.T) []string {
	t.Helper()
	path := filepath.Join(repoRoot(t), "internal", "cmd", "agents.go")
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var st *ast.StructType
	ast.Inspect(f, func(n ast.Node) bool {
		if ts, ok := n.(*ast.TypeSpec); ok && ts.Name.Name == "agentListItem" {
			st, _ = ts.Type.(*ast.StructType)
			return false
		}
		return st == nil
	})
	if st == nil {
		t.Fatalf("no agentListItem struct in %s: the parity check would guard nothing", path)
	}
	var keys []string
	for _, field := range st.Fields.List {
		if field.Tag == nil {
			t.Fatalf("af-core agentListItem field %v has no json tag", field.Names)
		}
		tag, err := strconv.Unquote(field.Tag.Value)
		if err != nil {
			t.Fatalf("unquote tag %s: %v", field.Tag.Value, err)
		}
		name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		keys = append(keys, name)
	}
	if len(keys) == 0 {
		t.Fatalf("collected zero json tags from af-core agentListItem")
	}
	return keys
}

func mirrorKeys() []string {
	var keys []string
	rt := reflect.TypeOf(agentListItem{})
	for i := 0; i < rt.NumField(); i++ {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		if name == "" || name == "-" {
			continue
		}
		keys = append(keys, name)
	}
	return keys
}

// TestAgentListMirror_KeysMatchAfCore holds the hand-kept mirror to af's row in both directions:
// encoding/json drops a key the mirror does not declare without an error, which is how a new key
// would leave every card without it.
func TestAgentListMirror_KeysMatchAfCore(t *testing.T) {
	af, mirror := afListKeys(t), mirrorKeys()
	for _, k := range af {
		mapped, listed := slices.Contains(mirror, k), slices.Contains(unmappedAfKeys, k)
		switch {
		case !mapped && !listed:
			t.Errorf("af emits %q, which the read-model mirror neither declares nor lists in unmappedAfKeys", k)
		case mapped && listed:
			t.Errorf("%q is mirrored and also listed in unmappedAfKeys; remove it from the list", k)
		}
	}
	for _, k := range unmappedAfKeys {
		if !slices.Contains(af, k) {
			t.Errorf("unmappedAfKeys lists %q, which af no longer emits", k)
		}
	}
	for _, k := range mirror {
		if !slices.Contains(af, k) {
			t.Errorf("the mirror declares %q, which af does not emit", k)
		}
	}
}
