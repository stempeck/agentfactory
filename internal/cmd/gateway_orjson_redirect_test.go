package cmd

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// litellm 1.114.0 no longer requires orjson, but bootstrap only installs: every factory that installed
// an earlier gateway lock still holds orjson 3.13.0, which no release fixes (#836), and fastapi still
// tries `import orjson`. meteorjson-orjson's startup hook is what binds that import to meteorjson.
var gatewayOrjsonRedirectConsequence = "the LiteLLM gateway's `import orjson` loads meteorjson only while " +
	installLocks[1] + " pins meteorjson and meteorjson-orjson; factories that installed a gateway lock before litellm" +
	" 1.114.0 still hold orjson 3.13.0, and because bootstrap only installs, dropping either pin does not uninstall it," +
	" but a factory that never installed meteorjson-orjson and still holds orjson 3.13.0 would load it: the change that" +
	" drops them must first uninstall orjson from every factory, then meteorjson-orjson, then meteorjson"

func gatewayOrjsonRedirectViolations(gatewayLock map[string]lockPin, consequence string) []string {
	var out []string
	for _, shim := range []string{"meteorjson", "meteorjson-orjson"} {
		if _, ok := gatewayLock[shim]; !ok {
			out = append(out, fmt.Sprintf("%s pins no %s: %s", installLocks[1], shim, consequence))
		}
	}
	return out
}

func TestGatewayLockCarriesTheOrjsonRedirect(t *testing.T) {
	consequence := gatewayOrjsonRedirectConsequence
	rawLock := readRepoFile(t, installLocks[1])

	t.Run("dropping either pin is caught", func(t *testing.T) {
		for _, name := range []string{"meteorjson", "meteorjson-orjson"} {
			re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + `==[^\n]*\n(?:[ \t]+[^\n]*\n)*`)
			if !re.MatchString(rawLock) {
				t.Fatalf("%s has no %s pin to drop", installLocks[1], name)
			}
			pins, errs := parsePipLock(re.ReplaceAllString(rawLock, ""))
			if len(errs) != 0 {
				t.Fatalf("the lock without %s does not parse: %v", name, errs)
			}
			joined := strings.Join(gatewayOrjsonRedirectViolations(pins, consequence), "\n")
			if !strings.Contains(joined, "pins no "+name+":") || !strings.Contains(joined, consequence) {
				t.Errorf("dropping %s: violation missing or does not state its consequence: %q", name, joined)
			}
		}
	})

	t.Run("the consequence gives the removal order", func(t *testing.T) {
		if !strings.Contains(consequence, "does not uninstall") {
			t.Errorf("the consequence must say that dropping a pin does not uninstall it: %s", consequence)
		}
		if !regexp.MustCompile(`uninstall orjson\b.*, then meteorjson-orjson, then meteorjson$`).MatchString(consequence) {
			t.Errorf("the consequence must end with the removal order orjson, then meteorjson-orjson, then meteorjson: %s", consequence)
		}
	})

	for _, v := range gatewayOrjsonRedirectViolations(readInstallLocks(t)[installLocks[1]], consequence) {
		t.Error(v)
	}
}
