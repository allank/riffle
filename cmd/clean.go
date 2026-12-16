package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
)

func init() {
	rootCmd.AddCommand(cleanCmd)
	cleanCmd.Flags().String("index", "", "Path to index root")
	addFormatFlag(cleanCmd)

	murlicobra.Annotate(cleanCmd, murli.Metadata{
		AgentDescription: "Deletes the `.riffle` directory containing the index file.",
		WhenToUse:        "Use when you want to wipe clean the entire local Riffle search index state or reset the index from scratch.",
		Idempotent:       true,
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "The murli envelope {\"status\":\"ok\",\"result\":{...}} whose result is described by shape",
			Shape: map[string]any{
				"path":    "string (absolute path of the index root)",
				"removed": "bool (always true on success)",
			},
		},
		Examples: []string{
			"riffle clean",
			"riffle clean --index /path/to/vault",
		},
	})
}

var cleanCmd = &cobra.Command{
	Use:   "clean",
	Short: "Remove the .riffle index directory",
	RunE:  runClean,
}

func runClean(cmd *cobra.Command, args []string) error {
	indexRoot, _ := cmd.Flags().GetString("index")
	var err error
	if indexRoot == "" {
		indexRoot, err = discoverIndexRoot()
		if err != nil {
			return err
		}
	}
	if indexRoot, err = filepath.Abs(indexRoot); err != nil {
		return err
	}
	riffleDir := filepath.Join(indexRoot, ".riffle")
	if err := os.RemoveAll(riffleDir); err != nil {
		return err
	}
	payload := map[string]any{
		"path":    riffleDir,
		"removed": true,
	}
	return emit(cmd, func(w io.Writer) { fmt.Fprintf(w, "removed %s\n", riffleDir) }, payload)
}
