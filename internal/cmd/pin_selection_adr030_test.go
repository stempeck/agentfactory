package cmd

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// adr030Selected are the pins whose version ADR-030's rule selected and the resolver would not reach on
// its own: seeded `make lock` resolves an unpinned or floored package to its newest compatible release.
// It is a lower bound; adr030Names adds every lock-input line whose comment cites ADR-030.
var adr030Selected = []string{"litellm", "idna", "httpx2", "httpcore2", "simpleeval", "mcp", "semver", "sqlalchemy", "mako", "protobuf", "filelock", "a2a-sdk"}

var lockInputs = []string{"py/requirements.in", "py/litellm-requirements.in"}

// A selection's comment names the advisory it clears or the pin whose requirement forces it.
var adr030Witness = regexp.MustCompile(`GHSA(-[0-9a-z]{4}){3}|PYSEC-[0-9]+-[0-9]+|\brequires\b`)

// adr030SelectionViolations checks that each selected name is stated once across the lock inputs, as an
// exact `==` pin whose comment cites ADR-030 and a witness, and that every lock pinning it agrees.
func adr030SelectionViolations(inputs map[string]string, locks map[string]map[string]lockPin, names []string) []string {
	var out []string
	for _, name := range names {
		var found []string
		version, comment := "", ""
		for _, rel := range lockInputs {
			for _, line := range strings.Split(inputs[rel], "\n") {
				req, note, _ := strings.Cut(line, "#")
				m := adInRequirementRe.FindStringSubmatch(strings.TrimSpace(req))
				if m == nil || normalizePyName(m[1]) != name {
					continue
				}
				found = append(found, rel)
				spec := adSpecifierRe.FindStringSubmatch(strings.TrimSpace(m[3]))
				if spec == nil || spec[1] != "==" || !adReleaseRe.MatchString(spec[2]) {
					out = append(out, rel+": "+name+" is "+strings.TrimSpace(m[3])+", not an exact == pin: the resolver would pick the newest compatible release")
					continue
				}
				version, comment = spec[2], note
			}
		}
		if len(found) != 1 {
			out = append(out, name+" is stated "+strconv.Itoa(len(found))+" times in "+strings.Join(lockInputs, ", ")+", want once")
			continue
		}
		if version == "" {
			continue
		}
		if !strings.Contains(comment, "ADR-030") {
			out = append(out, found[0]+": "+name+"=="+version+" does not cite ADR-030, the rule that selected it")
		}
		if !adr030Witness.MatchString(comment) {
			out = append(out, found[0]+": "+name+"=="+version+" names neither the advisory it clears nor the requirement that forces it")
		}
		pinned := 0
		for rel, pins := range locks {
			if p, ok := pins[name]; ok {
				pinned++
				if p.version != version {
					out = append(out, rel+" pins "+name+"=="+p.version+", the input selects "+version)
				}
			}
		}
		if pinned == 0 {
			out = append(out, "no lock pins "+name)
		}
	}
	return out
}

// adr030Names is every requirement a lock-input comment says ADR-030 selected, plus the hand list, so
// a new selection is checked without anyone extending the list and a selection whose comment is lost
// still reports. A citing line the requirement grammar cannot read is returned, never skipped.
func adr030Names(inputs map[string]string) (names, unparsed []string) {
	names = append([]string{}, adr030Selected...)
	for _, rel := range lockInputs {
		for _, line := range strings.Split(inputs[rel], "\n") {
			req, note, _ := strings.Cut(line, "#")
			req = strings.TrimSpace(req)
			if req == "" || strings.HasPrefix(req, "-") || !strings.Contains(note, "ADR-030") {
				continue
			}
			m := adInRequirementRe.FindStringSubmatch(req)
			if m == nil {
				unparsed = append(unparsed, rel+": "+strings.TrimSpace(line))
				continue
			}
			if name := normalizePyName(m[1]); !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
	}
	return names, unparsed
}

func readLockInputs(t *testing.T) map[string]string {
	t.Helper()
	inputs := map[string]string{}
	for _, rel := range lockInputs {
		inputs[rel] = readRepoFile(t, rel)
	}
	return inputs
}

// TestKR3LockInputsPinTheADR030Selection pins the selection, not its correctness: whether each version is
// still the lowest with no known advisory is a fact about OSV, BerriAI and PyPI on the day, which the
// advisory-decay job measures and an offline test cannot. A selection can also rest on an advisory source
// the job does not audit.
func TestKR3LockInputsPinTheADR030Selection(t *testing.T) {
	t.Run("the shipped inputs and locks", func(t *testing.T) {
		inputs := readLockInputs(t)
		names, unparsed := adr030Names(inputs)
		for _, line := range unparsed {
			t.Errorf("%q cites ADR-030 but is not a requirement the check can read", line)
		}
		for _, v := range adr030SelectionViolations(inputs, readInstallLocks(t), names) {
			t.Error(v)
		}
	})

	t.Run("every line that cites ADR-030 is checked", func(t *testing.T) {
		const h2Witness = "  # ADR-030: lowest release clearing GHSA-6hr6-w5qg-qmwg (httpx2 requires h2>=3,<5)\n"
		h2Lock := map[string]map[string]lockPin{"py/litellm-requirements.txt": {"h2": {version: "4.4.1"}}}
		aboutH2 := regexp.MustCompile(`\bh2\b`)
		for _, c := range []struct {
			name, line   string
			lock         map[string]map[string]lockPin
			want         string
			wantUnparsed bool
		}{
			{"a floor the hand list does not name", "h2>=4.4.1" + h2Witness, h2Lock, "h2 is >=4.4.1, not an exact == pin", false},
			{"a selection no lock pins", "h2==4.4.1" + h2Witness, map[string]map[string]lockPin{}, "no lock pins h2", false},
			{"a hand-listed selection whose line is gone", "", h2Lock, "httpx2 is stated 0 times", false},
			{"a citing line the check cannot read", "h2==4.4.1 ; python_version >= \"3.12\"" + h2Witness, h2Lock, "", true},
		} {
			t.Run(c.name, func(t *testing.T) {
				inputs := map[string]string{"py/requirements.in": "", "py/litellm-requirements.in": c.line}
				names, unparsed := adr030Names(inputs)
				if got := strings.Join(adr030SelectionViolations(inputs, c.lock, names), "\n"); c.want != "" && !strings.Contains(got, c.want) {
					t.Errorf("violations %q lack %q", got, c.want)
				}
				if c.wantUnparsed && len(unparsed) != 1 {
					t.Errorf("unreadable ADR-030 lines = %q, want the one in %q", unparsed, c.line)
				}
			})
		}
		inputs := map[string]string{"py/requirements.in": "", "py/litellm-requirements.in": "h2==4.4.1" + h2Witness}
		names, unparsed := adr030Names(inputs)
		for _, v := range adr030SelectionViolations(inputs, h2Lock, names) {
			if aboutH2.MatchString(v) {
				t.Errorf("a conforming derived selection is reported: %q", v)
			}
		}
		if len(unparsed) != 0 {
			t.Errorf("a readable ADR-030 line is reported unreadable: %q", unparsed)
		}
	})

	t.Run("the shipped inputs cite ADR-030 on exactly the hand-listed selections", func(t *testing.T) {
		names, _ := adr030Names(readLockInputs(t))
		if !equalStrs(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(adr030Selected))) {
			t.Errorf("checked names %q, want exactly %q", names, adr030Selected)
		}
	})

	t.Run("the check rejects each drift", func(t *testing.T) {
		const witness = "  # ADR-030: lowest release clearing GHSA-8xx6-hgc6-gc2m\n"
		lock := map[string]map[string]lockPin{"py/litellm-requirements.txt": {"httpx2": {version: "2.12.0"}}}
		for _, c := range []struct {
			name, line string
			lock       map[string]map[string]lockPin
			want       string
		}{
			{"a floor the resolver drifts past", "httpx2>=2.10.0" + witness, map[string]map[string]lockPin{"py/litellm-requirements.txt": {"httpx2": {version: "2.16.2"}}}, "not an exact == pin"},
			{"no ADR-030 citation", "httpx2==2.12.0  # GHSA-8xx6-hgc6-gc2m\n", lock, "does not cite ADR-030"},
			{"no witness", "httpx2==2.12.0  # ADR-030\n", lock, "names neither"},
			{"no line", "", lock, "stated 0 times"},
			{"a lock that disagrees", "httpx2==2.12.0" + witness, map[string]map[string]lockPin{"py/litellm-requirements.txt": {"httpx2": {version: "2.16.2"}}}, "the input selects 2.12.0"},
			{"no lock pins it", "httpx2==2.12.0" + witness, map[string]map[string]lockPin{}, "no lock pins httpx2"},
		} {
			t.Run(c.name, func(t *testing.T) {
				inputs := map[string]string{"py/requirements.in": "", "py/litellm-requirements.in": c.line}
				got := strings.Join(adr030SelectionViolations(inputs, c.lock, []string{"httpx2"}), "\n")
				if !strings.Contains(got, c.want) {
					t.Errorf("violations %q lack %q", got, c.want)
				}
			})
		}
		if got := adr030SelectionViolations(map[string]string{"py/litellm-requirements.in": "httpx2==2.12.0" + witness}, lock, []string{"httpx2"}); len(got) != 0 {
			t.Errorf("a conforming pin is reported: %q", got)
		}
	})
}

// TestKR12LitellmPinReasonsCiteTheDecisionInForce: D21 held litellm at 1.93.2 until ADR-030 superseded it.
func TestKR12LitellmPinReasonsCiteTheDecisionInForce(t *testing.T) {
	d21 := regexp.MustCompile(`\bD21\b`)
	for _, rel := range lockInputs {
		if d21.MatchString(readRepoFile(t, rel)) {
			t.Errorf("%s still cites D21 as a reason for a pin; ADR-030 is the decision in force", rel)
		}
	}
	litellmHeld := regexp.MustCompile(`(?i)\blitellm\b[^.]*\bpin moves only on a session-shaped probe`)
	for _, rel := range operatorManuals(t) {
		if m := litellmHeld.FindString(readRepoFile(t, rel)); m != "" {
			t.Errorf("%s states a litellm-only pin rule (%q); ADR-030's rule is the same for every component", rel, m)
		}
	}
}

func operatorManuals(t *testing.T) []string {
	t.Helper()
	root := findModuleRoot(t)
	matches, err := filepath.Glob(filepath.Join(root, "USING_*.md"))
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for _, m := range append(matches, filepath.Join(root, "README.md")) {
		if _, err := os.Stat(m); err == nil {
			rels = append(rels, filepath.Base(m))
		}
	}
	return rels
}

// TestKR11ManualsStateTheLitellmVersionBootstrapInstalls reads every statement, where the
// USING_LITELLM.md parity subtest reads only the first one.
func TestKR11ManualsStateTheLitellmVersionBootstrapInstalls(t *testing.T) {
	m := quickstartLitellmVersion.FindStringSubmatch(readQuickstartSh(t))
	if m == nil {
		t.Fatal("quickstart.sh declares no LITELLM_VERSION")
	}
	statement := regexp.MustCompile(`(?i)\blitellm(?:\[[^\]]*\])?(?:==|\s+v?)([0-9]+\.[0-9]+\.[0-9]+)`)
	found := 0
	for _, rel := range operatorManuals(t) {
		for i, line := range strings.Split(readRepoFile(t, rel), "\n") {
			for _, s := range statement.FindAllStringSubmatch(line, -1) {
				found++
				if s[1] != m[1] {
					t.Errorf("%s:%d states litellm %s; bootstrap installs %s", rel, i+1, s[1], m[1])
				}
			}
		}
	}
	if found == 0 {
		t.Error("no operator manual states the litellm version; the statement this test reads has moved or been reworded")
	}
}

// TestRegisterExcusesOnlyThePinnedPythonVersions: ADR-030 "No exception outlives the version it was
// written for" — once a Python pin moves, the old version's entries go with it.
func TestRegisterExcusesOnlyThePinnedPythonVersions(t *testing.T) {
	entries, err := decodeAdvisoryExceptions([]byte(readRepoFile(t, advisoryRegisterPath)))
	if err != nil {
		t.Fatal(err)
	}
	locks := readInstallLocks(t)
	for _, e := range entries {
		for rel, pins := range locks {
			if p, ok := pins[normalizePyName(e.Package)]; ok && p.version != e.Version {
				t.Errorf("%s entry %s excuses %s@%s, but %s pins %s==%s", advisoryRegisterPath, e.ID, e.Package, e.Version, rel, e.Package, p.version)
			}
		}
	}
}
