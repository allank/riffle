package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
)

func init() {
	rootCmd.AddCommand(statusCmd)
	statusCmd.Flags().String("index", "", "Path to index root")
	statusCmd.Flags().Bool("pretty", false, "Human-readable output")

	murlicobra.Annotate(statusCmd, murli.Metadata{
		AgentDescription: "Returns status and statistics of the semantic summary index (e.g. file count, size, extensions, build time).",
		WhenToUse:        "Use when you need to inspect if an index is built, its size, the extensions included, or when it was last updated.",
		Idempotent:       true,
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "Index statistics",
			Shape: map[string]any{
				"index_path":        "string (absolute path to index.bin)",
				"directories_count": "int (number of directories indexed)",
				"stale_entries":     "int (count of stale entries waiting for re-index)",
				"index_size_mb":     "float (size of index file in megabytes)",
				"extensions":        "[]string (indexed file extensions)",
				"relative_paths":    "bool (whether paths are relative)",
				"embedding_model":   "string (name of the model used)",
				"last_built":        "string (RFC3339 timestamp)",
			},
		},
		Examples: []string{
			"riffle status",
			"riffle status --pretty",
		},
	})
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show index health and statistics",
	RunE:  runStatus,
}

func runStatus(cmd *cobra.Command, args []string) error {
	pretty, _ := cmd.Flags().GetBool("pretty")

	indexRoot, _ := cmd.Flags().GetString("index")
	var err error
	if indexRoot == "" {
		indexRoot, err = discoverIndexRoot()
		if err != nil {
			return err
		}
	}
	indexPath := filepath.Join(indexRoot, ".riffle", "index.bin")

	idx, _ := vector.New(384, 0)
	s, err := store.Open(indexPath, idx)
	if err != nil {
		return fmt.Errorf("open index: %w", err)
	}

	info, err := os.Stat(indexPath)
	if err != nil {
		return err
	}
	sizeMB := float64(info.Size()) / (1024 * 1024)
	buildTime := time.Unix(s.Header.BuildTime, 0).UTC().Format(time.RFC3339)

	writer := murlicobra.NewWriter(cmd)

	if writer.IsTTY() {
		if pretty {
			output.WritePrettyStatus(os.Stdout, indexPath, int(s.Header.DirCount), sizeMB,
				0, s.ExtList, true, "all-MiniLM-L6-v2", buildTime)
		} else {
			output.WriteStatusLLM(os.Stdout, indexPath, int(s.Header.DirCount), sizeMB,
				0, s.ExtList, true, "all-MiniLM-L6-v2", buildTime)
		}
	} else {
		payload := map[string]any{
			"index_path":        indexPath,
			"directories_count": int(s.Header.DirCount),
			"stale_entries":     0,
			"index_size_mb":     sizeMB,
			"extensions":        s.ExtList,
			"relative_paths":    true,
			"embedding_model":   "all-MiniLM-L6-v2",
			"last_built":        buildTime,
		}
		writer.WriteSuccess("", payload)
	}
	return nil
}
