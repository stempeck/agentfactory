package cost

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const perfevalScript = "../cmd/install_skills/perfeval-agent/scripts/perfeval.py"

// requirePython3 skips without python3, except in CI's unit lane, which sets AF_REQUIRE_PYTHON3=1
// so the reference recount can never be skipped there unnoticed (RL-30).
func requirePython3(t *testing.T) string {
	t.Helper()
	fail := t.Skipf
	if os.Getenv("AF_REQUIRE_PYTHON3") == "1" {
		fail = t.Fatalf
	}
	py, err := exec.LookPath("python3")
	if err != nil {
		fail("python3 not on PATH: %v", err)
	}
	return py
}

type recountClasses map[string]int64

// reducerFigures is the JSON perfeval's reconcile compares: per corpus file, per stored model, the
// request count and every usage class, built from the reducer's own per-request output.
func reducerFigures(t *testing.T, s Scan) map[string]map[string]recountClasses {
	t.Helper()
	files := map[string]map[string]recountClasses{}
	for _, f := range corpusFiles(t) {
		files[f] = map[string]recountClasses{}
	}
	for _, r := range s.Requests {
		byModel, ok := files[r.File]
		if !ok {
			t.Fatalf("request %s is counted in %q, which is not a corpus file", r.ID, r.File)
		}
		c := byModel[r.Model]
		if c == nil {
			c = recountClasses{}
			byModel[r.Model] = c
		}
		c["requests"]++
		c["input"] += r.Usage.Input
		c["output"] += r.Usage.Output
		c["cache_read"] += r.Usage.CacheRead
		c["cache_write_5m"] += r.Usage.CacheWrite5m
		c["cache_write_1h"] += r.Usage.CacheWrite1h
		c["thinking"] += r.Usage.Thinking
	}
	return files
}

func runReconcile(t *testing.T, py, script string, figures map[string]map[string]recountClasses) (string, int) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"files": figures})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "reducer.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	corpus, err := filepath.Abs(corpusRoot)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(py, "-I", script, "reconcile", "--corpus", corpus, "--reducer", path).CombinedOutput()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return string(out), 0
	case errors.As(err, &exit):
		return string(out), exit.ExitCode()
	default:
		t.Fatalf("running reconcile: %v", err)
	}
	return "", -1
}

func TestReferenceRecountMatchesReducer(t *testing.T) {
	py := requirePython3(t)
	// Read in-process so the test cache keys on the script's bytes: an edit to reconcile must
	// re-run this test, never replay a cached pass.
	if _, err := os.ReadFile(perfevalScript); err != nil {
		t.Fatalf("reading perfeval: %v", err)
	}
	figures := reducerFigures(t, ScanTranscripts(corpusAll(t)))
	if want := corpusFiles(t); len(figures) != len(want) || len(want) < 15 {
		t.Fatalf("the reducer JSON lists %d files of the corpus's %d", len(figures), len(want))
	}
	counted := 0
	for _, byModel := range figures {
		for _, c := range byModel {
			counted += int(c["requests"])
		}
	}
	if counted == 0 {
		t.Fatal("the reducer counted no request on the corpus; agreement would be vacuous")
	}

	out, code := runReconcile(t, py, perfevalScript, figures)
	if code != 0 || !slices.Contains(strings.Split(strings.TrimSpace(out), "\n"), "reconcile: 0 differences") {
		t.Fatalf("reconcile exited %d, want 0 with \"reconcile: 0 differences\":\n%s", code, out)
	}

	t.Run("a one-token difference is reported", func(t *testing.T) {
		file := forkCountingFile
		var model string
		for m := range figures[file] {
			model = m
		}
		if model == "" {
			t.Fatalf("%s holds no counted request to perturb", file)
		}
		bumped := cloneFigures(figures)
		bumped[file][model]["output"]++
		out, code := runReconcile(t, py, perfevalScript, bumped)
		if code != 1 {
			t.Errorf("a perturbed figure exited %d, want 1:\n%s", code, out)
		}
		want := []string{file, model + "/output", "reducer=" + itoa(figures[file][model]["output"]+1), "recount=" + itoa(figures[file][model]["output"])}
		found := false
		for _, line := range strings.Split(out, "\n") {
			if containsAll(line, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no difference line names %v:\n%s", want, out)
		}
	})

	t.Run("a file the reducer never read is reported", func(t *testing.T) {
		missing := cloneFigures(figures)
		delete(missing, forkCountingFile)
		if out, code := runReconcile(t, py, perfevalScript, missing); code != 1 || !strings.Contains(out, forkCountingFile) {
			t.Errorf("a missing file exited %d, want 1 naming %s:\n%s", code, forkCountingFile, out)
		}
	})
}

func cloneFigures(in map[string]map[string]recountClasses) map[string]map[string]recountClasses {
	out := map[string]map[string]recountClasses{}
	for f, byModel := range in {
		out[f] = map[string]recountClasses{}
		for m, c := range byModel {
			cc := recountClasses{}
			for k, v := range c {
				cc[k] = v
			}
			out[f][m] = cc
		}
	}
	return out
}

func containsAll(s string, parts []string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// floorChecker walks a script's AST for the constructs that parse on 3.9 but fail there at run
// time or import time, which ast.parse(feature_version=(3, 9)) alone does not catch (RL-32).
const floorChecker = `
import ast, sys
src = open(sys.argv[1]).read()
tree = ast.parse(src, feature_version=(3, 9))
bad = []
parents = {}
for node in ast.walk(tree):
    for child in ast.iter_child_nodes(node):
        parents[child] = node
def guarded(node):
    while node in parents:
        node = parents[node]
        if isinstance(node, ast.Try):
            for h in node.handlers:
                names = []
                if isinstance(h.type, ast.Name):
                    names = [h.type.id]
                elif isinstance(h.type, ast.Tuple):
                    names = [e.id for e in h.type.elts if isinstance(e, ast.Name)]
                if "ImportError" in names or "ModuleNotFoundError" in names:
                    return True
    return False
def annotations(node):
    out = []
    if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)):
        a = node.args
        for arg in a.posonlyargs + a.args + a.kwonlyargs + [a.vararg, a.kwarg]:
            if arg is not None and arg.annotation is not None:
                out.append(arg.annotation)
        if node.returns is not None:
            out.append(node.returns)
    if isinstance(node, ast.AnnAssign):
        out.append(node.annotation)
    return out
for node in ast.walk(tree):
    if type(node).__name__ == "Match":
        bad.append("match statement at line %d" % node.lineno)
    for ann in annotations(node):
        for sub in ast.walk(ann):
            if isinstance(sub, ast.BinOp) and isinstance(sub.op, ast.BitOr):
                bad.append("X | Y annotation at line %d" % sub.lineno)
    if isinstance(node, ast.Import) and any(a.name == "tomllib" for a in node.names) and not guarded(node):
        bad.append("unguarded tomllib import at line %d" % node.lineno)
    if isinstance(node, ast.ImportFrom) and node.module == "tomllib" and not guarded(node):
        bad.append("unguarded tomllib import at line %d" % node.lineno)
    if isinstance(node, ast.Attribute) and node.attr in ("fromisoformat", "UTC"):
        bad.append("%s at line %d" % (node.attr, node.lineno))
    if isinstance(node, ast.Name) and node.id == "fromisoformat":
        bad.append("fromisoformat at line %d" % node.lineno)
if len(sys.argv) > 2 and not any(isinstance(n, ast.FunctionDef) and n.name == sys.argv[2] for n in ast.walk(tree)):
    bad.append("no function %s: the code this floor protects is absent" % sys.argv[2])
for b in bad:
    print(b)
sys.exit(1 if bad else 0)
`

func TestPerfevalPython39Floor(t *testing.T) {
	py := requirePython3(t)
	if _, err := os.ReadFile(perfevalScript); err != nil {
		t.Fatalf("reading perfeval: %v", err)
	}
	check := func(script string, extra ...string) (string, int) {
		args := append([]string{"-I", "-c", floorChecker, script}, extra...)
		out, err := exec.Command(py, args...).CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		}
		if err != nil {
			t.Fatalf("running the floor checker: %v", err)
		}
		return string(out), 0
	}

	t.Run("the checker flags every construct it exists for", func(t *testing.T) {
		dir := t.TempDir()
		for name, src := range map[string]string{
			"match":         "match x:\n    case 1:\n        pass\n",
			"union arg":     "def f(a: int | None):\n    pass\n",
			"union return":  "def f() -> int | None:\n    pass\n",
			"union kwonly":  "def f(*, a: 'x' | None = None):\n    pass\n",
			"union assign":  "a: int | None = None\n",
			"bare tomllib":  "import tomllib\n",
			"from tomllib":  "from tomllib import loads\n",
			"wrong guard":   "try:\n    import tomllib\nexcept KeyError:\n    pass\n",
			"fromisoformat": "import datetime\ndatetime.datetime.fromisoformat('x')\n",
			"datetime.UTC":  "import datetime\ndatetime.UTC\n",
		} {
			p := filepath.Join(dir, strings.ReplaceAll(name, " ", "_")+".py")
			if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, code := check(p); code == 0 {
				t.Errorf("%s passed the 3.9 floor:\n%s", name, out)
			}
		}
		ok := filepath.Join(dir, "ok.py")
		if err := os.WriteFile(ok, []byte("try:\n    import tomllib\nexcept ModuleNotFoundError:\n    tomllib = None\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, code := check(ok); code != 0 {
			t.Errorf("a guarded tomllib import failed the floor:\n%s", out)
		}
	})

	if out, code := check(perfevalScript, "cmd_reconcile"); code != 0 {
		t.Errorf("perfeval.py breaks the Python 3.9 floor:\n%s", out)
	}

	t.Run("python3.9 runs the selftest and the recount", func(t *testing.T) {
		py39, err := exec.LookPath("python3.9")
		if err != nil {
			t.Skip("python3.9 not on PATH; the AST floor above is the check on this host")
		}
		if out, err := exec.Command(py39, "-I", perfevalScript, "selftest").CombinedOutput(); err != nil || !bytes.Contains(out, []byte("selftest: all checks passed")) {
			t.Errorf("selftest under 3.9: %v\n%s", err, out)
		}
		figures := reducerFigures(t, ScanTranscripts(corpusAll(t)))
		if out, code := runReconcile(t, py39, perfevalScript, figures); code != 0 {
			t.Errorf("reconcile under 3.9 exited %d:\n%s", code, out)
		}
	})
}
