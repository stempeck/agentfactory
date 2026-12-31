package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// A whole-repository run prints a no-tests line for every package or doc-test binary that holds no
// target test, beside the lines of the ones that do; only a run in which nothing at all ran may fail.
func TestFableImplementGate6_NoTestsLinesBesideTestsThatRan(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	dir := t.TempDir()
	runner := func(name, out string) string {
		p := filepath.Join(dir, name+".sh")
		if err := os.WriteFile(p, []byte("cat <<'EOF'\n"+out+"\nEOF\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return "sh " + p
	}
	cases := []gate6Case{
		{"go package without test files", runner("go-no-files", "?   \texample.com/gate6/notests\t[no test files]"), false},
		{"go packages without test files beside one that ran", runner("go-mixed", "ok  \texample.com/gate6/plain\t0.004s\n?   \texample.com/gate6/notests\t[no test files]"), true},
		{"cargo unit tests ran and doc-tests ran none", runner("cargo-doc", "running 6 tests\ntest result: ok. 6 passed; 0 failed; 0 ignored\n\n   Doc-tests gate6\n\nrunning 0 tests\ntest result: ok. 0 passed; 0 failed; 0 ignored"), true},
	}
	for label, path := range fableImplementCopies {
		block := gate6Block(t, path)
		for _, c := range cases {
			t.Run(label+" copy: "+c.name, func(t *testing.T) {
				run := exec.Command("bash", "-c", strings.ReplaceAll(block, "<TEST_PATTERN_CMD>", c.cmd))
				run.Dir = t.TempDir()
				out, _ := run.CombinedOutput()
				if got := strings.Contains(string(out), "GATE 6 PASS"); got != c.pass {
					t.Errorf("GATE 6 PASS = %v, want %v for `%s`:\n%s", got, c.pass, c.cmd, out)
				}
			})
		}
	}
}

// A run that collected no test at all fails without counting as an attempt, because phase 6's retry
// discards the implementation; a red run must still count, even beside a no-tests line or a failing
// test whose own message says no tests were found.
func TestFableImplementGate6_ZeroCollectionIsNotAnAttempt(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	dir := t.TempDir()
	runner := func(name, out string, rc int) string {
		p := filepath.Join(dir, name+".sh")
		if err := os.WriteFile(p, []byte("cat <<'EOF'\n"+out+"\nEOF\nexit "+strconv.Itoa(rc)+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return "sh " + p
	}
	gomod := filepath.Join(dir, "gomod")
	gate6GoCases(t, gomod)
	const noTarget, attempt, bareHint, closedPipe = "GATE 6 FAIL: no target test ran", "attempt N+1", "uses -json, drop that", "killed the runner (exit 141)"
	cases := []struct{ name, cmd, want string }{
		{"pytest -k deselected every test", runner("pytest-k-typo", "============================ 4 deselected in 0.00s =============================", 5), noTarget},
		{"pytest -q -k deselected every test", runner("pytest-q-k-typo", "4 deselected in 0.00s", 5), noTarget},
		{"pytest -k deselected every test with a warning", runner("pytest-k-typo-warn", "====================== 4 deselected, 1 warning in 0.01s =======================", 5), noTarget},
		{"pytest collected no test", runner("pytest-none", "============================ no tests ran in 0.00s =============================", 5), noTarget},
		{"jest matched no test file", runner("jest-no-file", "No tests found, exiting with code 1\nRun with `--passWithNoTests` to exit with code 0\nPattern: nomatch - 0 matches", 1), noTarget},
		{"go build fails beside a package with no test files", runner("go-broken-mixed", "# example.com/gate6/broken [example.com/gate6/broken.test]\nbroken/broken_test.go:5:43: undefined: lookupToken\n?   \texample.com/gate6/notests\t[no test files]\nFAIL\texample.com/gate6/broken [build failed]\nFAIL", 1), attempt},
		{"cargo an integration test fails beside a lib that ran none", runner("cargo-red-beside-zero", "running 0 tests\n\ntest result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n\n     Running tests/it.rs (target/debug/deps/it-0123)\n\nrunning 1 test\ntest integ ... FAILED\n\ntest result: FAILED. 0 passed; 1 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s", 101), attempt},
		{"pytest a failing test's message says no tests were found", runner("pytest-red-msg", "E   AssertionError: No tests found\n=========================== 1 failed in 0.01s ============================", 1), attempt},
		{"pytest a target fails among deselected tests", runner("pytest-red-desel", "===================== 1 failed, 3 deselected in 0.01s ======================", 1), attempt},
		{"pytest collection error", runner("pytest-collect-error", "!!!!!!!!!!!!!!!!!!!! Interrupted: 1 error during collection !!!!!!!!!!!!!!!!!!!!\n=============================== 1 error in 0.04s ===============================", 2), attempt},
		{"go a failing target test prints no tests found", "cd " + gomod + " && go test -count=1 -run 'TestTarget' ./redmsg", attempt},
		{"pytest a failing test's captured output says no tests were found", runner("pytest-red-captured", "_________________________________ test_target __________________________________\n----------------------------- Captured stdout call -----------------------------\nNo tests found\n=========================== short test summary info ============================\nFAILED test_x.py::test_target - assert 1 == 2\n================= 1 failed, 2 deselected in 0.01s =================", 1), attempt},
		{"a run exits non-zero after a package ran its tests", runner("ran-then-none", "ok  \texample.com/gate6/plain\t0.002s\nNo tests found, exiting with code 1", 1), attempt},
		{"cargo green run trimmed by tail", runner("cargo-multi-binary", cargoMultiBinary, 0) + " | tail -n 5", bareHint},
		{"a reader that closes early kills a large green run", gate6BigGreenRun(t, dir) + " | head -n 1", closedPipe},
	}
	for label, path := range fableImplementCopies {
		block := gate6Block(t, path)
		for _, c := range cases {
			t.Run(label+" copy: "+c.name, func(t *testing.T) {
				run := exec.Command("bash", "-c", strings.ReplaceAll(block, "<TEST_PATTERN_CMD>", c.cmd))
				run.Dir = t.TempDir()
				out, _ := run.CombinedOutput()
				if strings.Contains(string(out), "GATE 6 PASS") {
					t.Fatalf("GATE 6 passed `%s`:\n%s", c.cmd, out)
				}
				if !strings.Contains(string(out), c.want) {
					t.Errorf("GATE 6 FAIL for `%s` does not say %q:\n%s", c.cmd, c.want, out)
				}
			})
		}
	}
}
