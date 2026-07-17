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
				"index_path":      "string (absolute path to index.bin)",
				"notes_count":     "int (number of notes indexed)",
				"chunks_count":    "int (number of chunks indexed)",
				"stale_entries":   "int (count of stale entries waiting for re-index)",
				"index_size_mb":   "float (size of index file in megabytes)",
				"extensions":      "[]string (indexed file extensions)",
				"relative_paths":  "bool (whether paths are relative)",
				"embedding_model": "string (name of the model used)",
				"last_built":      "string (RFC3339 timestamp)",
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

	noteIdx, _ := vector.New(384, 0)
	chunkIdx, _ := vector.New(384, 0)
	s, err := store.Open(indexPath, noteIdx, chunkIdx)
	if err != nil {
		return fmt.Errorf("open index: %w", err)
	}

	info, err := os.Stat(indexPath)
	if err != nil {
		return err
	}
	sizeMB := float64(info.Size()) / (1024 * 1024)
	buildTime := time.Unix(s.Header.BuildTime, 0).UTC().Format(time.RFC3339)
	notes := int(s.Header.NoteCount)
	chunks := len(s.Chunks)

	writer := murlicobra.NewWriter(cmd)

	if writer.IsTTY() {
		if pretty {
			output.WritePrettyStatus(os.Stdout, indexPath, notes, chunks, sizeMB,
				0, s.ExtList, true, s.Model, buildTime)
		} else {
			output.WriteStatusLLM(os.Stdout, indexPath, notes, chunks, sizeMB,
				0, s.ExtList, true, s.Model, buildTime)
		}
	} else {
		payload := map[string]any{
			"index_path":      indexPath,
			"notes_count":     notes,
			"chunks_count":    chunks,
			"stale_entries":   0,
			"index_size_mb":   sizeMB,
			"extensions":      s.ExtList,
			"relative_paths":  true,
			"embedding_model": s.Model,
			"last_built":      buildTime,
		}
		writer.WriteSuccess("", payload)
	}
	return nil
}
