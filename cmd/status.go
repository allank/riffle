package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
)

func init() {
	rootCmd.AddCommand(statusCmd)
	statusCmd.Flags().String("index", "", "Path to index root")
	statusCmd.Flags().Bool("pretty", false, "Human-readable output")
	addFormatFlag(statusCmd)

	murlicobra.Annotate(statusCmd, murli.Metadata{
		AgentDescription: "Returns status and statistics of the note/chunk index (note and chunk counts, size, extensions, build time, vault hygiene).",
		WhenToUse:        "Use when you need to inspect if an index is built, its size, the extensions included, or when it was last updated.",
		Idempotent:       true,
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "The murli envelope {\"status\":\"ok\",\"result\":{...}} whose result is described by shape. Same shape as the riffle_status MCP tool, which also adds mode.",
			Shape: map[string]any{
				"index_path":      "string (absolute path to index.bin)",
				"notes_count":     "int (number of notes indexed)",
				"chunks_count":    "int (number of chunks indexed)",
				"stale_entries":   "int (reserved; currently always 0)",
				"index_size_mb":   "float (size of index file in megabytes)",
				"extensions":      "[]string (indexed file extensions)",
				"relative_paths":  "bool (whether paths are relative)",
				"embedding_model": "string (name of the model used)",
				"last_built":      "string (RFC3339 timestamp)",
				"mode":            "string (riffle_status MCP tool only: watcher mode, events or polling)",
				"hygiene":         "object (informational vault-quality counts: total_notes, and {count, percentage} for isolated, untagged, no_frontmatter, short, broken_link, stub)",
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
	if indexRoot, err = filepath.Abs(indexRoot); err != nil {
		return err
	}
	indexPath := filepath.Join(indexRoot, ".riffle", "index.bin")

	noteIdx, _ := vector.New(384, 0)
	chunkIdx, _ := vector.New(384, 0)
	s, err := store.Open(indexPath, noteIdx, chunkIdx)
	if err != nil {
		return fmt.Errorf("open index: %w", err)
	}

	fileInfo, err := os.Stat(indexPath)
	if err != nil {
		return err
	}
	sizeMB := float64(fileInfo.Size()) / (1024 * 1024)
	buildTime := time.Unix(s.Header.BuildTime, 0).UTC().Format(time.RFC3339)
	hygiene := indexbuild.SummarizeHygiene(s)

	statusInfo := output.StatusInfo{
		IndexPath:  indexPath,
		Notes:      int(s.Header.NoteCount),
		Chunks:     len(s.Chunks),
		SizeMB:     sizeMB,
		Stale:      0,
		Extensions: s.ExtList,
		Relative:   true,
		Model:      s.Model,
		BuiltAt:    buildTime,
		Hygiene:    hygiene,
	}

	human := func(w io.Writer) {
		if pretty {
			output.WritePrettyStatus(w, statusInfo)
		} else {
			output.WriteStatusLLM(w, statusInfo)
		}
	}
	return emit(cmd, human, statusInfo.Payload(""))
}
