package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
)

func init() {
	rootCmd.AddCommand(graphCmd)
	graphCmd.Flags().String("index", "", "Path to index root (auto-discovers from CWD if empty)")
	graphCmd.Flags().Int("depth", 2, "Number of hops to traverse from the seed note")
	graphCmd.Flags().String("edge-types", "", "Comma-separated edge type filter: explicit,semantic,tag (default: all)")
	graphCmd.Flags().Bool("pretty", false, "Human-readable hop-grouped view")

	murlicobra.Annotate(graphCmd, murli.Metadata{
		AgentDescription: "Returns a note's subgraph — its neighbors out to a given depth, annotated with edge type and weight.",
		WhenToUse:        "Use for structured multi-hop reasoning about vault structure (e.g. \"what else references this note?\"), not for content search — use riffle query for that.",
		Idempotent:       true,
		Arguments: []murli.ArgumentMetadata{
			{Name: "path", Type: "string", Required: true, Description: "Path to the seed note, relative to the vault root"},
		},
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "The seed note plus its neighbors out to --depth hops",
			Shape: map[string]any{
				"seed":       "string (the seed note's path)",
				"depth":      "int (hops traversed)",
				"edge_types": "[]string (edge types included)",
				"nodes":      "[]object (path, hop distance from seed)",
				"edges":      "[]object (source, target, type, weight, context)",
			},
		},
		Examples: []string{
			"riffle graph notes/hub.md",
			"riffle graph notes/hub.md --depth 3 --edge-types explicit,tag",
		},
	})
}

var graphCmd = &cobra.Command{
	Use:   "graph <path>",
	Short: "Show a note's subgraph — neighbors, edge types, and weights",
	Args:  cobra.ExactArgs(1),
	RunE:  runGraph,
}

func runGraph(cmd *cobra.Command, args []string) error {
	seedArg := args[0]
	depth, _ := cmd.Flags().GetInt("depth")
	if depth < 0 {
		return &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "invalid_argument",
			Message:     fmt.Sprintf("--depth must be >= 0, got %d", depth),
			Suggestion:  "Use --depth 0 for just the seed note, or a positive number of hops.",
			Recoverable: true,
		}
	}
	edgeTypesRaw, _ := cmd.Flags().GetString("edge-types")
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

	noteIdx, err := vector.New(384, 0)
	if err != nil {
		return err
	}
	chunkIdx, err := vector.New(384, 0)
	if err != nil {
		return err
	}
	s, err := store.Open(indexPath, noteIdx, chunkIdx)
	if err != nil {
		return fmt.Errorf("open index %s: %w (run riffle index first)", indexPath, err)
	}

	seedPath := seedArg
	if filepath.IsAbs(seedPath) {
		rel, err := filepath.Rel(indexRoot, seedPath)
		if err != nil {
			return fmt.Errorf("resolve %s relative to vault root %s: %w", seedPath, indexRoot, err)
		}
		seedPath = rel
	}

	var edgeTypes []string
	if edgeTypesRaw != "" {
		for t := range strings.SplitSeq(edgeTypesRaw, ",") {
			if t = strings.TrimSpace(t); t != "" {
				edgeTypes = append(edgeTypes, t)
			}
		}
	}

	sg, err := indexbuild.Subgraph(s, seedPath, depth, edgeTypes)
	if err != nil {
		return &murli.AgentError{
			Code:        murli.ExitUserError,
			ErrorType:   "graph_error",
			Message:     err.Error(),
			Suggestion:  "Check the seed path is relative to the vault root and matches an indexed note, and that --edge-types only uses explicit, semantic, or tag.",
			Recoverable: true,
		}
	}

	writer := murlicobra.NewWriter(cmd)

	if writer.IsTTY() {
		if pretty {
			output.WritePrettyGraph(os.Stdout, sg)
		} else {
			output.WriteGraphLLM(os.Stdout, sg)
		}
	} else {
		writer.WriteSuccess("", graphPayload(sg, depth, edgeTypes))
	}
	return nil
}

// graphNodeJSON is one note in a subgraph's JSON output.
type graphNodeJSON struct {
	Path string `json:"path"`
	Hop  int    `json:"hop"`
}

// graphEdgeJSON is one edge in a subgraph's JSON output.
type graphEdgeJSON struct {
	Source  string  `json:"source"`
	Target  string  `json:"target"`
	Type    string  `json:"type"`
	Weight  float32 `json:"weight"`
	Context string  `json:"context,omitempty"`
}

// graphResultJSON is the full JSON payload documented in this command's
// Returns.Shape.
type graphResultJSON struct {
	Seed      string          `json:"seed"`
	Depth     int             `json:"depth"`
	EdgeTypes []string        `json:"edge_types,omitempty"`
	Nodes     []graphNodeJSON `json:"nodes"`
	Edges     []graphEdgeJSON `json:"edges"`
}

// graphPayload converts a SubgraphResult into the JSON-tagged shape
// documented in this command's Returns.Shape — built as its own tagged
// type (not the bare indexbuild.SubgraphNode/SubgraphEdge structs)
// so field casing is correct regardless of whether those internal types
// carry json tags.
func graphPayload(sg indexbuild.SubgraphResult, depth int, edgeTypes []string) graphResultJSON {
	nodes := make([]graphNodeJSON, 0, len(sg.Nodes))
	for _, n := range sg.Nodes {
		nodes = append(nodes, graphNodeJSON{Path: n.Path, Hop: n.Hop})
	}
	edges := make([]graphEdgeJSON, 0, len(sg.Edges))
	for _, e := range sg.Edges {
		edges = append(edges, graphEdgeJSON{
			Source:  e.Source,
			Target:  e.Target,
			Type:    e.Type.String(),
			Weight:  e.Weight,
			Context: e.Context,
		})
	}
	return graphResultJSON{
		Seed:      sg.Seed,
		Depth:     depth,
		EdgeTypes: edgeTypes,
		Nodes:     nodes,
		Edges:     edges,
	}
}
