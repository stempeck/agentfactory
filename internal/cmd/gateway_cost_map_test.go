package cmd

import (
	"regexp"
	"strings"
	"testing"
)

// LiteLLM fetches its remote model cost map while it imports, through an embedded Rust TLS client
// the advisory audit cannot see (PR #798 review). The bundled map carries every model af routes.
const gatewayBundledCostMap = "LITELLM_LOCAL_MODEL_COST_MAP=True"

func TestGatewayLoadsTheBundledCostMap(t *testing.T) {
	src := readQuickstartSh(t)

	t.Run("both gateway launches", func(t *testing.T) {
		for _, mode := range []string{"api-key", "codex-subscription"} {
			obs := gatewayLaunchUnderInheritedDBEnv(t, src, mode)
			if got := obs.env["LITELLM_LOCAL_MODEL_COST_MAP"]; got != "True" {
				t.Errorf("%s launch: LITELLM_LOCAL_MODEL_COST_MAP = %q, want \"True\": without it LiteLLM fetches the remote cost map through its embedded Rust TLS client", mode, got)
			}
		}
	})

	t.Run("every litellm process quickstart.sh starts", func(t *testing.T) {
		runsLitellm := regexp.MustCompile(`\blitellm --(port|version)\b|\bimport litellm\b`)
		found := 0
		for i, line := range strings.Split(src, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "#") || !runsLitellm.MatchString(line) {
				continue
			}
			found++
			if !strings.Contains(line, gatewayBundledCostMap) {
				t.Errorf("quickstart.sh:%d starts litellm without %s:\n%s", i+1, gatewayBundledCostMap, strings.TrimSpace(line))
			}
		}
		if found < 5 {
			t.Errorf("found %d litellm command lines, want the 5 bootstrap runs (two launches, two version reads, one import check); the pattern no longer matches them", found)
		}
	})
}
