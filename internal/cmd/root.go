package cmd

import (
	"errors"

	"github.com/spf13/cobra"
)

// Version information set via ldflags at build time.
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)

var rootCmd = &cobra.Command{
	Use:     "af",
	Short:   "Agentfactory - Multi-agent workspace manager",
	Version: Version,
	Long: `Agentfactory (af) manages multi-agent workspaces called factories.

It coordinates agent spawning, work distribution, and communication
across distributed teams of AI agents working on shared codebases.`,
	SilenceErrors: true,
	SilenceUsage:  true,
}

// A refusal exits with the code the web console's launch guard declines with, so a script
// tells "refused: agent context" apart from a failure.
const teardownRefusedExitCode = 3

func Execute() int {
	err := rootCmd.Execute()
	if err == nil {
		return 0
	}
	var noMail errNoMail
	if !errors.As(err, &noMail) {
		rootCmd.PrintErrln("Error:", err)
	}
	return exitCode(err)
}

func exitCode(err error) int {
	var refused *teardownRefusedError
	if errors.As(err, &refused) {
		return teardownRefusedExitCode
	}
	return 1
}
