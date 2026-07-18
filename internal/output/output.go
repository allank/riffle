package output

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/lipgloss"

	"github.com/allank/riffle/internal/indexbuild"
)

type QueryResult struct {
	Path          string  `json:"path"`
	Score         float32 `json:"score"`
	RelevantChunk string  `json:"relevant_chunk"`
	ChunkText     string  `json:"chunk_text"`
	TokenEstimate int     `json:"token_estimate"`
	// CentralityScore is the note's stored PageRank centrality — see
	// ADR-0004.
	CentralityScore float32 `json:"centrality_score"`
	// ReachedVia is the edge path connecting this result to the nearest
	// sufficiently-central note within a small hop bound — see
	// indexbuild.ReachedVia.
	ReachedVia []ReachedViaStep `json:"reached_via,omitempty"`
}

// ReachedViaStep is one hop in a QueryResult's ReachedVia path, JSON-
// tagged for direct CLI consumption.
type ReachedViaStep struct {
	EdgeType string `json:"edge_type"`
	Path     string `json:"path"`
}

// ReachedViaFromIndexbuild converts indexbuild.Hit's ReachedVia steps
// into this package's JSON-tagged ReachedViaStep, the same conversion
// internal/indexer does for the MCP path — kept here too since
// cmd/query.go builds output.QueryResult directly from indexbuild.Hit,
// not via indexer.QueryResult.
func ReachedViaFromIndexbuild(steps []indexbuild.ReachedViaStep) []ReachedViaStep {
	if len(steps) == 0 {
		return nil
	}
	out := make([]ReachedViaStep, len(steps))
	for i, s := range steps {
		out[i] = ReachedViaStep{EdgeType: s.EdgeType.String(), Path: s.Path}
	}
	return out
}

// WritePlainQuery writes one path per line (default LLM output) — kept
// terse and unchanged even though results now carry chunk detail, so
// existing token-efficient consumers aren't affected.
func WritePlainQuery(w io.Writer, results []QueryResult) {
	for _, r := range results {
		fmt.Fprintln(w, r.Path)
	}
}

// WriteJSONQuery writes structured JSON for LLM consumption.
func WriteJSONQuery(w io.Writer, query, root string, relative bool, results []QueryResult) {
	type jsonResult struct {
		Path            string           `json:"path"`
		Score           float32          `json:"score"`
		RelevantChunk   string           `json:"relevant_chunk"`
		ChunkText       string           `json:"chunk_text"`
		TokenEstimate   int              `json:"token_estimate"`
		CentralityScore float32          `json:"centrality_score"`
		ReachedVia      []ReachedViaStep `json:"reached_via,omitempty"`
	}
	payload := struct {
		Query    string       `json:"query"`
		Root     string       `json:"root"`
		Relative bool         `json:"relative"`
		Results  []jsonResult `json:"results"`
	}{
		Query:    query,
		Root:     root,
		Relative: relative,
	}
	for _, r := range results {
		payload.Results = append(payload.Results, jsonResult{
			Path:            r.Path,
			Score:           r.Score,
			RelevantChunk:   r.RelevantChunk,
			ChunkText:       r.ChunkText,
			TokenEstimate:   r.TokenEstimate,
			CentralityScore: r.CentralityScore,
			ReachedVia:      r.ReachedVia,
		})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	enc.Encode(payload)
}

// WriteIndexLLM writes the LLM-mode index completion line.
func WriteIndexLLM(w io.Writer, path string, changed, skipped int, exts []string, durSecs float64) {
	fmt.Fprintf(w, "indexed path=%s changed=%d skipped=%d ext=%s duration=%.1fs\n",
		path, changed, skipped, strings.Join(exts, ","), durSecs)
}

// StatusInfo bundles riffle status's display fields — extracted after
// WriteStatusLLM/WritePrettyStatus's positional parameter list grew past
// the point of readability (10 values of similar-looking types).
type StatusInfo struct {
	IndexPath  string
	Notes      int
	Chunks     int
	SizeMB     float64
	Stale      int
	Extensions []string
	Relative   bool
	Model      string
	BuiltAt    string
	Hygiene    indexbuild.HygieneCounts
}

// WriteStatusLLM writes the LLM-mode status line.
func WriteStatusLLM(w io.Writer, info StatusInfo) {
	fmt.Fprintf(w, "index=%s notes=%d chunks=%d size=%.1fMB stale=%d ext=%s relative=%v model=%s built=%s hygiene=%s\n",
		info.IndexPath, info.Notes, info.Chunks, info.SizeMB, info.Stale, strings.Join(info.Extensions, ","),
		info.Relative, info.Model, info.BuiltAt, hygieneLLM(info.Hygiene))
}

// hygieneLLM renders hygiene counts as compact key=value pairs, matching
// the rest of the LLM-mode line's format. Zero-count flags are omitted
// to keep a healthy vault's status line short.
func hygieneLLM(h indexbuild.HygieneCounts) string {
	if h.TotalNotes == 0 {
		return "n/a"
	}
	var parts []string
	add := func(name string, n int) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%s=%d", name, n))
		}
	}
	add("isolated", h.Isolated)
	add("untagged", h.Untagged)
	add("no-frontmatter", h.NoFrontmatter)
	add("short", h.Short)
	add("broken-link", h.BrokenLink)
	add("stub", h.Stub)
	if len(parts) == 0 {
		return "clean"
	}
	return strings.Join(parts, ",")
}

// Pretty styles (Lip Gloss)
var (
	scoreStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true)
	pathStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("12"))
	headerStyle  = lipgloss.NewStyle().Bold(true).Underline(true)
	snippetStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

// WritePrettyQuery renders a human-readable scored table with a snippet
// of each matching chunk.
func WritePrettyQuery(w io.Writer, query, root string, results []QueryResult) {
	fmt.Fprintf(w, "\n Query: %q   root: %s\n\n", query, root)
	for _, r := range results {
		heading := r.RelevantChunk
		if heading == "" {
			heading = "(no heading)"
		}
		fmt.Fprintf(w, " %s  %s  %s\n",
			scoreStyle.Render(fmt.Sprintf("%.2f", r.Score)),
			pathStyle.Render(r.Path),
			headerStyle.Render(heading))
		fmt.Fprintf(w, "   %s\n\n", snippetStyle.Render(truncateSnippet(r.ChunkText, 200)))
	}
}

func truncateSnippet(s string, maxLen int) string {
	s = strings.TrimSpace(s)
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "…"
}

// WriteGraphLLM writes the LLM-mode graph completion line — a compact
// summary, matching WriteIndexLLM/WriteStatusLLM's terse one-line style
// for TTY use without --pretty.
func WriteGraphLLM(w io.Writer, sg indexbuild.SubgraphResult) {
	fmt.Fprintf(w, "graph seed=%s nodes=%d edges=%d\n", sg.Seed, len(sg.Nodes), len(sg.Edges))
}

// WritePrettyGraph renders a human-readable, hop-grouped node list plus
// an edge list annotated with type and weight.
func WritePrettyGraph(w io.Writer, sg indexbuild.SubgraphResult) {
	fmt.Fprintf(w, "\n Seed: %s\n\n", pathStyle.Render(sg.Seed))

	byHop := make(map[int][]string)
	maxHop := 0
	for _, n := range sg.Nodes {
		byHop[n.Hop] = append(byHop[n.Hop], n.Path)
		if n.Hop > maxHop {
			maxHop = n.Hop
		}
	}
	for hop := 0; hop <= maxHop; hop++ {
		paths, ok := byHop[hop]
		if !ok {
			continue
		}
		fmt.Fprintf(w, " %s\n", headerStyle.Render(fmt.Sprintf("Hop %d", hop)))
		for _, p := range paths {
			fmt.Fprintf(w, "   %s\n", pathStyle.Render(p))
		}
		fmt.Fprintln(w)
	}

	if len(sg.Edges) > 0 {
		fmt.Fprintf(w, " %s\n", headerStyle.Render("Edges"))
		for _, e := range sg.Edges {
			fmt.Fprintf(w, "   %s  %s -> %s  %s\n",
				scoreStyle.Render(fmt.Sprintf("%.2f", e.Weight)),
				e.Source, e.Target,
				snippetStyle.Render("["+e.Type.String()+"]"))
		}
		fmt.Fprintln(w)
	}
}

// GraphNodeJSON is one note in a subgraph's JSON output.
type GraphNodeJSON struct {
	Path string `json:"path"`
	Hop  int    `json:"hop"`
}

// GraphEdgeJSON is one edge in a subgraph's JSON output.
type GraphEdgeJSON struct {
	Source  string  `json:"source"`
	Target  string  `json:"target"`
	Type    string  `json:"type"`
	Weight  float32 `json:"weight"`
	Context string  `json:"context,omitempty"`
}

// GraphResultJSON is the full JSON payload for a subgraph, shared by the
// `riffle graph` CLI command and the riffle_graph MCP tool so a future
// change to this shape doesn't need to land in two places.
type GraphResultJSON struct {
	Seed      string          `json:"seed"`
	Depth     int             `json:"depth"`
	EdgeTypes []string        `json:"edge_types,omitempty"`
	Nodes     []GraphNodeJSON `json:"nodes"`
	Edges     []GraphEdgeJSON `json:"edges"`
}

// GraphPayload converts a SubgraphResult into the JSON-tagged shape both
// riffle graph and riffle_graph document as their output — built as its
// own tagged type (not the bare indexbuild.SubgraphNode/SubgraphEdge
// structs) so field casing is correct regardless of whether those
// internal types carry json tags.
func GraphPayload(sg indexbuild.SubgraphResult, depth int, edgeTypes []string) GraphResultJSON {
	nodes := make([]GraphNodeJSON, 0, len(sg.Nodes))
	for _, n := range sg.Nodes {
		nodes = append(nodes, GraphNodeJSON{Path: n.Path, Hop: n.Hop})
	}
	edges := make([]GraphEdgeJSON, 0, len(sg.Edges))
	for _, e := range sg.Edges {
		edges = append(edges, GraphEdgeJSON{
			Source:  e.Source,
			Target:  e.Target,
			Type:    e.Type.String(),
			Weight:  e.Weight,
			Context: e.Context,
		})
	}
	return GraphResultJSON{
		Seed:      sg.Seed,
		Depth:     depth,
		EdgeTypes: edgeTypes,
		Nodes:     nodes,
		Edges:     edges,
	}
}

// WritePrettyStatus renders human-readable index stats, including a
// vault-level hygiene summary (count and percentage per flag) — purely
// informational, never a warning that something needs fixing.
func WritePrettyStatus(w io.Writer, info StatusInfo) {
	label := lipgloss.NewStyle().Bold(true)
	row := func(k, v string) {
		fmt.Fprintf(w, " %-24s %s\n", label.Render(k), v)
	}
	fmt.Fprintf(w, "\n Index: %s\n %s\n", info.IndexPath, strings.Repeat("─", 37))
	row("Notes indexed", fmt.Sprintf("%d", info.Notes))
	row("Chunks indexed", fmt.Sprintf("%d", info.Chunks))
	row("Stale entries", fmt.Sprintf("%d", info.Stale))
	row("Index size", fmt.Sprintf("%.1f MB", info.SizeMB))
	row("Extensions", strings.Join(info.Extensions, ", "))
	row("Relative paths", fmt.Sprintf("%v", info.Relative))
	row("Embedding model", info.Model)
	row("Last built", info.BuiltAt)
	fmt.Fprintln(w)

	if info.Hygiene.TotalNotes > 0 {
		fmt.Fprintf(w, " %s\n %s\n", label.Render("Hygiene"), strings.Repeat("─", 37))
		hygieneRow := func(name string, n int) {
			row(name, fmt.Sprintf("%d (%.0f%%)", n, info.Hygiene.Percentage(n)))
		}
		hygieneRow("Isolated", info.Hygiene.Isolated)
		hygieneRow("Untagged", info.Hygiene.Untagged)
		hygieneRow("No frontmatter", info.Hygiene.NoFrontmatter)
		hygieneRow("Short (<100 words)", info.Hygiene.Short)
		hygieneRow("Broken links", info.Hygiene.BrokenLink)
		hygieneRow("Stub", info.Hygiene.Stub)
		fmt.Fprintln(w)
	}
}
