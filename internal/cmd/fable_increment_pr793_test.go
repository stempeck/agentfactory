//go:build !integration

package cmd

import (
	"regexp"
	"strings"
	"testing"
)

func TestFableIncr793_T3_TripwireFileHandListsNoAdvisoryIDs(t *testing.T) {
	src := readRepoFile(t, "internal/cmd/gateway_config_nodb_test.go")
	if ids := regexp.MustCompile(`GHSA(-[0-9a-z]{4}){3}`).FindAllString(src, -1); len(ids) != 0 {
		t.Errorf("the tripwire file hand-lists advisory ids %v; the register is the only list", ids)
	}
}

func TestFableIncr793_T4_TripwireAcceptsTheLaunchScrubAndStillCatchesEveryArm(t *testing.T) {
	consequence := gatewayNoDBConsequence
	bare := strings.ReplaceAll(readQuickstartSh(t), gatewayDBEnvScrub, "")
	scrubbed := strings.ReplaceAll(bare, gatewayLaunchCommand, gatewayDBEnvScrub+gatewayLaunchCommand)

	if v := gatewayConfigNoDBViolations(scrubbed, consequence); len(v) != 0 {
		t.Errorf("with both launch lines behind the scrub, the tripwire still reports: %q", v)
	}
	if v := gatewayConfigNoDBViolations(bare, consequence); len(v) == 0 {
		t.Error("with neither launch line behind the scrub, the tripwire reports nothing")
	}
	for name, mutated := range map[string]string{
		"yaml database_url":      scrubbed + "\n  database_url: os.environ/DATABASE_URL\n",
		"DATABASE_URL export":    scrubbed + "\nDATABASE_URL=postgres://x litellm --config .agentfactory/litellm.yaml\n",
		"a master_key line lost": strings.Replace(scrubbed, gatewayMasterKeyLine, "", 1),
		"a third master_key":     scrubbed + "\n" + gatewayMasterKeyLine + "\n",
	} {
		if len(gatewayConfigNoDBViolations(mutated, consequence)) == 0 {
			t.Errorf("%s, both launch lines scrubbed: the tripwire reports nothing", name)
		}
	}
}
