package cmd

import (
	"fmt"
	"os"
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
	queryCmd.Flags().Float64("threshold", 0.0, "Minimum similarity score")
	queryCmd.Flags().String("format", "", "Output format: plain, json, yaml")
	queryCmd.Flags().Bool("relative", true, "Output relative paths")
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
			Description: "Ranked list of matching chunks with their parent note path and similarity score",
			Shape: map[string]any{
				"path":             "string (relative or absolute path to the note containing the match)",
				"score":            "float (cosine similarity score, 0.0 to 1.0)",
				"relevant_chunk":   "string (heading context of the matching chunk)",
				"chunk_text":       "string (the matching chunk's text)",
				"token_estimate":   "int (rough token count of chunk_text)",
				"centrality_score": "float (the note's PageRank centrality; already factored into ranking as a small additive boost, see ADR-0004)",
				"reached_via":      "[]object (edge path -- edge_type, path -- connecting this result to the nearest sufficiently-central note within a small hop bound; empty if already central, isolated, or none reachable)",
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
	if f, _ := cmd.Flags().GetString("format"); f != "" {
		cfg.Format = f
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

	writer := murlicobra.NewWriter(cmd)

	if len(results) == 0 {
		return &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "no_results",
			Message:     "no relevant content found matching the query",
			Suggestion:  "Try a broader natural language query, check the similarity threshold flag, or ensure your vault is indexed.",
			Recoverable: true,
		}
	}

	if writer.IsTTY() {
		switch {
		case pretty:
			output.WritePrettyQuery(os.Stdout, queryText, indexRoot, results)
		default:
			output.WritePlainQuery(os.Stdout, results)
		}
	} else {
		payload := struct {
			Query    string               `json:"query"`
			Root     string               `json:"root"`
			Relative bool                 `json:"relative"`
			Results  []output.QueryResult `json:"results"`
		}{
			Query:    queryText,
			Root:     indexRoot,
			Relative: relative,
			Results:  results,
		}
		writer.WriteSuccess("", payload)
	}
	return nil
}
