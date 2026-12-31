package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type gate6Case struct {
	name string
	cmd  string
	pass bool
}

// The cases are #860's table: red runs whose output still says pass or ok, a run in which no target
// test ran, and green runs from each runner the formula ships to, plus the other runners' own words for
// a run that collected or ran no test. Runners other than go are stand-ins that print that runner's own
// summary and exit as it does.
func gate6StandInCases(t *testing.T, dir string) []gate6Case {
	t.Helper()
	runner := func(name, out string, rc int) string {
		p := filepath.Join(dir, name+".sh")
		body := "cat <<'EOF'\n" + out + "\nEOF\nexit " + strconv.Itoa(rc) + "\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return "sh " + p
	}
	pytestRed := runner("pytest-red", "tests/test_x.py .....F\n1 failed, 5 passed in 0.12s", 1)
	bigGreen := gate6BigGreenRun(t, dir)
	return []gate6Case{
		{"G1 pytest 1 failed 5 passed", pytestRed, false},
		{"G1 pytest red through a pipe", pytestRed + " | tail -n 20", false},
		{"G2 jest 1 failed 5 passed", runner("jest-red", "Tests:       1 failed, 5 passed, 6 total\nTest Suites: 1 failed, 1 total", 1), false},
		{"G3 cargo FAILED 5 passed", runner("cargo-red", "running 6 tests\ntest result: FAILED. 5 passed; 1 failed; 0 ignored", 1), false},
		{"G4 TAP not ok", runner("tap-red", "1..2\nok 1 - protective\nnot ok 2 - target", 1), false},
		{"cargo ran zero tests", runner("cargo-zero", "running 0 tests\ntest result: ok. 0 passed; 0 failed; 0 ignored", 0), false},
		{"J pytest 6 passed", runner("pytest-green", "tests/test_x.py ......\n6 passed in 0.10s", 0), true},
		{"J jest 6 passed", runner("jest-green", "Tests:       6 passed, 6 total\nTest Suites: 1 passed, 1 total", 0), true},
		{"J cargo ok 6 passed", runner("cargo-green", "running 6 tests\ntest result: ok. 6 passed; 0 failed; 0 ignored", 0), true},
		{"J TAP all ok", runner("tap-green", "1..2\nok 1 - protective\nok 2 - target", 0), true},
		{"J pytest green through a pipe", runner("pytest-green-piped", "6 passed in 0.10s", 0) + " | tail -n 20", true},
		{"jest -t matches no test name", runner("jest-t-nomatch", "Tests:       3 skipped, 3 total\nTest Suites: 1 skipped, 0 of 1 total", 0), false},
		{"jest --passWithNoTests matches no test file", runner("jest-pass-with-no-tests", "No tests found, exiting with code 0", 0), false},
		{"pytest -k selects only a skipped test", runner("pytest-skip-only", "======================= 1 skipped, 3 deselected in 0.00s =======================", 0), false},
		{"pytest -q -k selects only a skipped test", runner("pytest-q-skip-only", "1 skipped, 3 deselected in 0.00s", 0), false},
		{"pytest -k selects only a skipped test that warns", runner("pytest-skip-only-warn", "================ 1 skipped, 3 deselected, 2 warnings in 0.01s =================", 0), false},
		{"go -cover stand-in on a package with no test", runner("go-cover-none", "\texample.com/gate6/notests\t\tcoverage: 0.0% of statements", 0), false},
		{"pytest -k deselected every test and exited 5", runner("pytest-k-typo", "============================ 4 deselected in 0.00s =============================", 5), false},
		{"jest a skipped test beside one that passed", runner("jest-skip-pass", "Tests:       2 skipped, 1 passed, 3 total\nTest Suites: 1 passed, 1 total", 0), true},
		{"pytest a skipped test beside one that passed", runner("pytest-pass-skip", "================= 1 passed, 1 skipped, 2 deselected in 0.00s ==================", 0), true},
		{"pytest -q a skipped test beside one that passed with a warning", runner("pytest-q-pass-skip-warn", "1 passed, 1 skipped, 1 warning in 0.01s", 0), true},
		{"go -cover stand-in the target passes beside a package with no test", runner("go-cover-mixed", "ok  \texample.com/gate6/plain\t0.002s\tcoverage: 100.0% of statements\n\texample.com/gate6/notests\t\tcoverage: 0.0% of statements", 0), true},
		{"cargo the lib ran a test and the other binaries ran none", runner("cargo-multi-binary", cargoMultiBinary, 0), true},
		{"a large green run, bare", bigGreen, true},
		{"a reader that closes early fails a large green run", bigGreen + " | head -n 1", false},
	}
}

// A writer that ends in `exit` hides the SIGPIPE that kills it, and a short one finishes before an
// early-closing reader can kill it, so only an exec'd writer past the pipe buffer dies as a runner does.
// The writer is gocat, not cat, because the system cat need not die of SIGPIPE.
func gate6BigGreenRun(t *testing.T, dir string) string {
	t.Helper()
	p := filepath.Join(dir, "go-v-green.out")
	big := strings.Repeat("=== RUN   TestTarget\n--- PASS: TestTarget (0.00s)\n", 20000) + "PASS\nok  \texample.com/gate6/plain\t0.004s\n"
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	return "exec " + buildPortableTool(t, "gocat") + " " + p
}

const cargoMultiBinary = "running 1 test\ntest tests::target ... ok\n\ntest result: ok. 1 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s\n\n" +
	"     Running tests/it.rs (target/debug/deps/it-0123)\n\nrunning 0 tests\n\ntest result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 1 filtered out; finished in 0.00s\n\n" +
	"   Doc-tests rs\n\nrunning 0 tests\n\ntest result: ok. 0 passed; 0 failed; 0 ignored; 0 measured; 0 filtered out; finished in 0.00s"

func gate6GoCases(t *testing.T, dir string) []gate6Case {
	t.Helper()
	files := map[string]string{
		"go.mod":                   "module example.com/gate6\n\ngo 1.24\n",
		"tokenstore/store.go":      "package tokenstore\n\nfunc Lookup() int { return 1 }\n",
		"tokenstore/store_test.go": "package tokenstore\n\nimport \"testing\"\n\nfunc TestProtective(t *testing.T) {}\nfunc TestTarget(t *testing.T) { if Lookup() != 2 { t.Fatal(\"want 2\") } }\nfunc TestHookFires(t *testing.T) { t.Fatal(\"no hook\") }\n",
		"plain/plain.go":           "package plain\n\nfunc Two() int { return 2 }\n",
		"plain/plain_test.go":      "package plain\n\nimport \"testing\"\n\nfunc TestTarget(t *testing.T) { if Two() != 2 { t.Fatal(\"want 2\") } }\n",
		"broken/broken.go":         "package broken\n",
		"broken/broken_test.go":    "package broken\n\nimport \"testing\"\n\nfunc TestTarget(t *testing.T) { _ = lookupToken() }\n",
		"other/other.go":           "package other\n",
		"other/other_test.go":      "package other\n\nimport \"testing\"\n\nfunc TestUnrelated(t *testing.T) {}\n",
		"notests/notests.go":       "package notests\n\nfunc One() int { return 1 }\n",
		"redmsg/redmsg_test.go":    "package redmsg\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestTarget(t *testing.T) { fmt.Println(\"No tests found\"); t.Fatal(\"boom\") }\n",
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gt := "cd " + dir + " && go test -count=1 "
	return []gate6Case{
		{"A go -v a protective test passes and the target fails", gt + "-v -run 'TestProtective|TestTarget' ./tokenstore", false},
		{"B go every target fails in a package named tokenstore", gt + "-run 'TestTarget' ./tokenstore", false},
		{"C go the failing target is TestHookFires", gt + "-run 'TestHookFires' ./tokenstore", false},
		{"E go -run matches no test", gt + "-run 'TestNoSuchTest' ./plain", false},
		{"E go -v -run matches no test", gt + "-v -run 'TestNoSuchTest' ./plain", false},
		{"F go the target test does not compile", gt + "-run 'TestTarget' ./broken", false},
		{"F go red through a pipe", gt + "-run 'TestTarget' ./broken 2>&1 | tail -n 5", false},
		{"H go -v every target passes", gt + "-v -run 'TestTarget' ./plain", true},
		{"I go every target passes", gt + "-run 'TestTarget' ./plain", true},
		{"I go the target passes in one package and other packages have none", gt + "-run 'TestTarget' ./plain ./other", true},
		{"go -cover on a package with no test", gt + "-cover -run 'TestTarget' ./notests", false},
		{"go -cover the target passes beside a package with no test", gt + "-cover -run 'TestTarget' ./plain ./notests", true},
	}
}

func gate6Block(t *testing.T, path string) string {
	t.Helper()
	desc := fableImplementStep(t, path, "gate-6-target-tests-pass").Description
	var found []string
	for _, b := range fencedBlocks(desc) {
		if strings.Contains(b.body, "<TEST_PATTERN_CMD>") {
			found = append(found, b.body)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s gate-6-target-tests-pass has %d blocks running <TEST_PATTERN_CMD>, want 1", path, len(found))
	}
	return found[0]
}

// GATE 6 is the formula's mechanical check that the target tests are green before the work moves on,
// so its verdict must follow the test runner's outcome, not the words in the runner's output.
func TestFableImplementGate6_VerdictFollowsTheTestRunner(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	scratch := t.TempDir()
	cases := append(gate6StandInCases(t, scratch), gate6GoCases(t, filepath.Join(scratch, "gomod"))...)

	for label, path := range fableImplementCopies {
		block := gate6Block(t, path)
		for _, c := range cases {
			t.Run(label+" copy: "+c.name, func(t *testing.T) {
				work := t.TempDir()
				run := exec.Command("bash", "-c", strings.ReplaceAll(block, "<TEST_PATTERN_CMD>", c.cmd))
				run.Dir = work
				run.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
				out, _ := run.CombinedOutput()
				passed := strings.Contains(string(out), "GATE 6 PASS")
				failed := strings.Contains(string(out), "GATE 6 FAIL")
				switch {
				case passed == failed:
					t.Fatalf("the gate gave no single verdict for `%s`:\n%s", c.cmd, out)
				case c.pass && !passed:
					t.Errorf("GATE 6 failed a green run (`%s`):\n%s", c.cmd, out)
				case !c.pass && passed:
					t.Errorf("GATE 6 passed a red or zero-test run (`%s`):\n%s", c.cmd, out)
				}
			})
		}
	}
}

// The gate reads the runner's whole output: a reader that closes early kills a green run, and trimmed or
// -json output hides the tests that ran, so the text before the command must ask for the bare runner.
func TestFableImplementGate6_AsksForTheBareRunner(t *testing.T) {
	for label, path := range fableImplementCopies {
		desc := fableImplementStep(t, path, "gate-6-target-tests-pass").Description
		prose, _, _ := strings.Cut(desc, "```")
		for _, want := range []string{"<TEST_PATTERN_CMD>", "bare runner", "| head", "| tail", "| grep", "-json"} {
			if !strings.Contains(prose, want) {
				t.Errorf("%s copy: GATE 6's text before its command does not say %q", label, want)
			}
		}
	}
}
