package cmd

import "github.com/spf13/cobra"

var decisionCmd = &cobra.Command{
	Use:   "decision",
	Short: "Operator decisions: raise, list, answer and deliver",
}

func init() {
	rootCmd.AddCommand(decisionCmd)
}
