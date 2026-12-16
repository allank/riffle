package cmd

import (
	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
)

// Version is set at build time via -ldflags "-X github.com/allank/riffle/cmd.Version=vX.Y.Z".
var Version = "dev"

var rootCmd = &cobra.Command{
	Use:   "riffle",
	Short: "Local semantic and keyword search over a Markdown vault",
	// Runs before every subcommand: reject an unknown --format before
	// any work starts (see cmd/format.go and ADR-0005).
	PersistentPreRunE: func(c *cobra.Command, _ []string) error {
		return validateFormat(c)
	},
}

func init() {
	rootCmd.Version = Version
	rootCmd.SetVersionTemplate("riffle {{.Version}}\n")
}

// Execute runs the CLI. It replaces murlicobra.Execute, which rewrites
// every error that reaches it (an unknown --format from
// PersistentPreRunE, or any error on a terminal) as a generic
// command_error with a generic hint. Here an *murli.AgentError keeps its
// own type, exit code and suggestion; any other error is reported the
// way murlicobra.Execute reports it.
func Execute() {
	murlicobra.Enable(rootCmd)
	err := rootCmd.Execute()
	if err == nil {
		return
	}
	agentErr, ok := err.(*murli.AgentError)
	if !ok {
		agentErr = &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "command_error",
			Message:     err.Error(),
			Suggestion:  "Check command usage with --schema or --help.",
			Recoverable: true,
		}
	}
	murlicobra.NewWriter(rootCmd).WriteError(agentErr)
}
