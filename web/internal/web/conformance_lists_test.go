package web

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var (
	reMakeConformanceLine = regexp.MustCompile(`^\tnode web/conformance/(\S+\.js)`)
	reCIConformanceLine   = regexp.MustCompile(`^\s*(?:-\s+)?run: node web/conformance/(\S+\.js)`)
	reCIJobHeader         = regexp.MustCompile(`^  \S[^:]*:\s*$`)
)

// makeConformanceScripts returns the scripts run by the recipe of the Makefile's conformance target.
func makeConformanceScripts(makefile string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(makefile, "\n") {
		if !in {
			in = strings.HasPrefix(line, "conformance:")
			continue
		}
		if !strings.HasPrefix(line, "\t") {
			break
		}
		if m := reMakeConformanceLine.FindStringSubmatch(line); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// ciConformanceScripts returns the scripts run by the steps of test.yml's toml-conformance job.
func ciConformanceScripts(workflow string) []string {
	var out []string
	in := false
	for _, line := range strings.Split(workflow, "\n") {
		if !in {
			in = line == "  toml-conformance:"
			continue
		}
		if reCIJobHeader.MatchString(line) {
			break
		}
		if m := reCIConformanceLine.FindStringSubmatch(line); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

// TestConformanceScripts_ListedEverywhere: `make conformance` and the CI job are two hand-kept lists
// of the same scripts, so a script added to one and not the other runs locally or in CI but not both.
func TestConformanceScripts_ListedEverywhere(t *testing.T) {
	root := tripwireRepoRoot(t)
	paths, err := filepath.Glob(filepath.Join(root, "web", "conformance", "*.js"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no scripts in web/conformance (err %v)", err)
	}
	var scripts []string
	for _, p := range paths {
		scripts = append(scripts, filepath.Base(p))
	}
	slices.Sort(scripts)

	read := func(rel string) string {
		b, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(b)
	}
	lists := []struct {
		where   string
		scripts []string
	}{
		{"the Makefile's conformance target", makeConformanceScripts(read("Makefile"))},
		{"test.yml's toml-conformance job", ciConformanceScripts(read(filepath.Join(".github", "workflows", "test.yml")))},
	}

	for _, l := range lists {
		for _, s := range scripts {
			if !slices.Contains(l.scripts, s) {
				t.Errorf("%s does not run %s", l.where, s)
			}
		}
		seen := map[string]bool{}
		for _, s := range l.scripts {
			if !slices.Contains(scripts, s) {
				t.Errorf("%s runs %s, which is not in web/conformance", l.where, s)
			}
			if seen[s] {
				t.Errorf("%s runs %s twice", l.where, s)
			}
			seen[s] = true
		}
	}
	if !slices.Equal(lists[0].scripts, lists[1].scripts) {
		t.Errorf("the two lists differ in order or content:\n  %s: %v\n  %s: %v",
			lists[0].where, lists[0].scripts, lists[1].where, lists[1].scripts)
	}
}
