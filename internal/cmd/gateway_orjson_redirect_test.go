package cmd

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

const gatewayOrjsonRedirectTest = "TestGatewayLockCarriesTheOrjsonRedirect"

// The orjson register entries rest on this: meteorjson-orjson's startup hook resolves every
// `import orjson` in the gateway's interpreter to meteorjson, so the orjson the lock also installs
// (litellm requires it) is never imported.
var gatewayOrjsonRedirectConsequence = "the LiteLLM gateway imports meteorjson wherever it imports orjson only while " +
	installLocks[1] + " pins meteorjson and meteorjson-orjson; re-review every orjson entry in " + advisoryRegisterPath +
	" whose evidence rests on that before either leaves the lock or the orjson pin moves; dropping those pins does not" +
	" uninstall them, because bootstrap only installs, so meteorjson-orjson's startup hook keeps binding `import orjson`" +
	" to meteorjson on every factory that installed it: the change that drops them must also uninstall" +
	" meteorjson-orjson from those factories, then meteorjson"

func gatewayOrjsonRedirectViolations(gatewayLock map[string]lockPin, register []advisoryException, consequence string) []string {
	var resting []string
	for _, e := range register {
		if normalizePyName(e.Package) == "orjson" {
			resting = append(resting, e.ID)
		}
	}
	if len(resting) == 0 {
		return nil
	}
	named := strings.Join(resting, ", ")
	var out []string
	for _, shim := range []string{"meteorjson", "meteorjson-orjson"} {
		if _, ok := gatewayLock[shim]; !ok {
			out = append(out, fmt.Sprintf("%s pins no %s, yet %s rest on it: %s", installLocks[1], shim, named, consequence))
		}
	}
	_, pinned := gatewayLock["orjson"]
	for _, e := range register {
		if normalizePyName(e.Package) != "orjson" {
			continue
		}
		if !pinned {
			out = append(out, fmt.Sprintf("%s excuses orjson@%s, but %s pins no orjson: %s", e.ID, e.Version, installLocks[1], consequence))
		}
		for _, cite := range []string{"meteorjson-orjson", gatewayOrjsonRedirectTest} {
			if !strings.Contains(e.Evidence, cite) {
				out = append(out, fmt.Sprintf("%s's evidence does not name %s: %s", e.ID, cite, consequence))
			}
		}
	}
	return out
}

func TestGatewayLockCarriesTheOrjsonRedirect(t *testing.T) {
	consequence := gatewayOrjsonRedirectConsequence
	rawLock := readRepoFile(t, installLocks[1])
	register, err := decodeAdvisoryExceptions([]byte(readRepoFile(t, advisoryRegisterPath)))
	if err != nil {
		t.Fatalf("decoding %s: %v", advisoryRegisterPath, err)
	}
	var resting []advisoryException
	for _, e := range register {
		if normalizePyName(e.Package) == "orjson" {
			resting = append(resting, e)
		}
	}
	if len(resting) == 0 {
		t.Fatalf("%s has no orjson entry to seed the arms from: %s", advisoryRegisterPath, consequence)
	}

	t.Run("each way the evidence can break is caught", func(t *testing.T) {
		lock := func(raw string) map[string]lockPin {
			pins, errs := parsePipLock(raw)
			if len(errs) != 0 {
				t.Fatalf("the mutated lock does not parse: %v", errs)
			}
			return pins
		}
		dropPin := func(name string) string {
			re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + `==[^\n]*\n(?:[ \t]+[^\n]*\n)*`)
			if !re.MatchString(rawLock) {
				t.Fatalf("%s has no %s pin to drop", installLocks[1], name)
			}
			return re.ReplaceAllString(rawLock, "")
		}
		uncite := func(cite string) []advisoryException {
			uncited := append([]advisoryException(nil), register...)
			for i := range uncited {
				if normalizePyName(uncited[i].Package) == "orjson" {
					uncited[i].Evidence = strings.ReplaceAll(uncited[i].Evidence, cite, "")
					break
				}
			}
			return uncited
		}
		arms := map[string]struct {
			v        []string
			namesAll bool
		}{
			"the lock dropped meteorjson-orjson":        {gatewayOrjsonRedirectViolations(lock(dropPin("meteorjson-orjson")), register, consequence), true},
			"the lock dropped meteorjson":               {gatewayOrjsonRedirectViolations(lock(dropPin("meteorjson")), register, consequence), true},
			"the lock dropped orjson":                   {gatewayOrjsonRedirectViolations(lock(dropPin("orjson")), register, consequence), true},
			"an entry stopped citing meteorjson-orjson": {gatewayOrjsonRedirectViolations(lock(rawLock), uncite("meteorjson-orjson"), consequence), false},
			"an entry stopped citing this test":         {gatewayOrjsonRedirectViolations(lock(rawLock), uncite(gatewayOrjsonRedirectTest), consequence), false},
		}
		for name, arm := range arms {
			joined := strings.Join(arm.v, "\n")
			if !strings.Contains(joined, consequence) {
				t.Errorf("%s: violation missing or does not state its consequence: %q", name, joined)
			}
			if arm.namesAll {
				for _, e := range resting {
					if !strings.Contains(joined, e.ID) {
						t.Errorf("%s: violation does not name %s, which rests on the redirect: %q", name, e.ID, joined)
					}
				}
			}
		}
	})

	t.Run("a register with no orjson entry asks nothing of the lock", func(t *testing.T) {
		var others []advisoryException
		for _, e := range register {
			if normalizePyName(e.Package) != "orjson" {
				others = append(others, e)
			}
		}
		if v := gatewayOrjsonRedirectViolations(map[string]lockPin{}, others, consequence); len(v) != 0 {
			t.Errorf("violations without an orjson entry: %q", v)
		}
	})

	for _, v := range gatewayOrjsonRedirectViolations(readInstallLocks(t)[installLocks[1]], register, consequence) {
		t.Error(v)
	}
}
