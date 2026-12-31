//go:build verifyteardown && !linux

package verifyteardown

import (
	"flag"
	"testing"
)

// The flags make verify-teardown passes are declared here too, so the run reaches the stated
// failure instead of a flag-parse error.
var (
	_ = flag.Bool("vt.run", false, "run the verification harness")
	_ = flag.String("vt.rev", "", "revision under test")
	_ = flag.String("vt.base", "", "baseline revision")
	_ = flag.String("vt.installed", "", "verify the installed af")
	_ = flag.String("vt.scratch", "", "scratch root override")
)

func TestVerifyTeardown(t *testing.T) {
	t.Fatal("verify-teardown requires Linux (/proc)")
}
