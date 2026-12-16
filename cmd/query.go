package cmd

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/allank/riffle/internal/config"
	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
)

func init() {
	rootCmd.AddCommand(queryCmd)
	queryCmd.Flags().String("index", "", "Path to index root (auto-discovers from CWD if empty)")
	queryCmd.Flags().Int("top", 0, "Number of results (0=use config)")
	queryCmd.Flags().Float64("threshold", 0.0, "Minimum cosine similarity for semantically recalled hits (keyword-only hits are not filtered)")
	addFormatFlag(queryCmd)
	queryCmd.Flags().Bool("relative", true, "Output paths relative to the vault root (use --relative=false for absolute paths)")
	queryCmd.Flags().Bool("pretty", false, "Human-readable table")

	murlicobra.Annotate(queryCmd, murli.Metadata{
		AgentDescription: "Finds the most relevant chunk of content in the indexed vault for a query, combining keyword and semantic matching.",
		WhenToUse:        "Use when you want the specific passage that answers a search query, not just a folder or file to go read. Matches both exact keywords/proper nouns and semantically related phrasing.",
		Idempotent:       true,
		Arguments: []murli.ArgumentMetadata{
			{Name: "text", Type: "string", Required: true, Description: "Natural language query term"},
		},
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "The murli envelope {\"status\":\"ok\",\"result\":{...}} whose result is described by shape. Results are in rank order (fused keyword+semantic rank plus a small centrality boost), so score need not decrease. On no results: exit 1 and a no_results JSON error on stderr. Same shape as the riffle_query MCP tool.",
			Shape: map[string]any{
				"query":    "string (the query text)",
				"root":     "string (absolute path of the vault root)",
				"relative": "bool (true when result paths are relative to root)",
				"results": []any{map[string]any{
					"path":             "string (path to the note containing the match; relative to root unless --relative=false)",
					"score":            "float (cosine similarity of the best chunk, 0.0 to 1.0; not the sort key)",
					"relevant_chunk":   "string (heading of the matching chunk)",
					"chunk_text":       "string (the matching chunk's text, read from disk at query time)",
					"token_estimate":   "int (rough token count of chunk_text, chars/4)",
					"centrality_score": "float (the note's PageRank centrality; already factored into ranking as a small additive boost, see ADR-0004)",
					"reached_via":      "[]object (always present; edge path of {edge_type, path} to the nearest sufficiently-central note within a small hop bound; [] if already central, isolated, or none reachable)",
				}},
			},
		},
		Examples: []string{
			"riffle query \"woodworking projects\"",
			"riffle query \"recipes\" --top 3",
		},
	})
}

var queryCmd = &cobra.Command{
	Use:   "query <text>",
	Short: "Find the most relevant chunk of content",
	Args:  cobra.ExactArgs(1),
	RunE:  runQuery,
}

func runQuery(cmd *cobra.Command, args []string) error {
	queryText := args[0]
	cfg, err := config.Load(config.DefaultPath())
	if err != nil {
		return err
	}
	if top, _ := cmd.Flags().GetInt("top"); top > 0 {
		cfg.Top = top
	}
	pretty, _ := cmd.Flags().GetBool("pretty")
	relative, _ := cmd.Flags().GetBool("relative")
	threshold, _ := cmd.Flags().GetFloat64("threshold")

	indexRoot, _ := cmd.Flags().GetString("index")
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

	noteIdx, err := vector.New(384, 5000)
	if err != nil {
		return err
	}
	chunkIdx, err := vector.New(384, 5000)
	if err != nil {
		return err
	}
	s, err := store.Open(indexPath, noteIdx, chunkIdx)
	if err != nil {
		return fmt.Errorf("open index %s: %w (run riffle index first)", indexPath, err)
	}

	emb, err := loadEmbedder()
	if err != nil {
		return err
	}
	defer emb.Close()

	if s.ModelMismatch(embedder.ModelName) {
		return fmt.Errorf("index was built with model %q, this binary embeds with %q — run riffle index --full to rebuild", s.Model, embedder.ModelName)
	}

	hits, err := indexbuild.Query(s, indexRoot, emb, queryText, cfg.Top, threshold)
	if err != nil {
		return err
	}

	results := make([]output.QueryResult, 0, len(hits))
	for _, h := range hits {
		path := h.Path
		if !relative {
			path = filepath.Join(indexRoot, h.Path)
		}
		results = append(results, output.QueryResult{
			Path:            path,
			Score:           h.Score,
			RelevantChunk:   h.RelevantChunk,
			ChunkText:       h.ChunkText,
			TokenEstimate:   h.TokenEstimate,
			CentralityScore: h.CentralityScore,
			ReachedVia:      output.ReachedViaFromIndexbuild(h.ReachedVia),
		})
	}

	if len(results) == 0 {
		return &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "no_results",
			Message:     "no relevant content found matching the query",
			Suggestion:  "Try a broader natural language query, check the similarity threshold flag, or ensure your vault is indexed.",
			Recoverable: true,
		}
	}

	human := func(w io.Writer) {
		if pretty {
			output.WritePrettyQuery(w, queryText, indexRoot, results)
		} else {
			output.WritePlainQuery(w, results)
		}
	}
	return emit(cmd, human, output.NewQueryPayload(queryText, indexRoot, relative, results))
}
