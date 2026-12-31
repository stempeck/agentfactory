package tmuxisolation

import (
	"os"
	"testing"
)

// The parent run of this package must never own a private server, so only a re-exec'd child
// selected by childModeEnv runs Setup. Both names keep the AF_TEST_ prefix because
// NeutralizeAFEnv wipes every other AF_* variable before the child's tests read it.
const (
	childModeEnv = "AF_TEST_TMUXISOLATION_CHILD"
	childAlsoEnv = "AF_TEST_TMUXISOLATION_ALSO"
)

func TestMain(m *testing.M) {
	if os.Getenv(childModeEnv) == "" {
		os.Exit(m.Run())
	}
	os.Exit(Setup(m, os.Getenv(childAlsoEnv)))
}
