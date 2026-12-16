package output_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlainQuery(t *testing.T) {
	results := []output.QueryResult{
		{Path: "security/oauth2", Score: 0.91},
		{Path: "projects/auth", Score: 0.87},
	}
	var buf bytes.Buffer
	output.WritePlainQuery(&buf, results)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	assert.Equal(t, "security/oauth2", lines[0])
	assert.Equal(t, "projects/auth", lines[1])
}

// TestQueryPayloadShape pins the query result vocabulary shared by the
// CLI and MCP (ADR-0005, review D2).
func TestQueryPayloadShape(t *testing.T) {
	results := []output.QueryResult{
		{
			Path:          "security/oauth2/notes.md",
			Score:         0.91,
			RelevantChunk: "Token Rotation",
			ChunkText:     "Every refresh issues a new access token.",
			TokenEstimate: 12,
			ReachedVia:    output.ReachedViaFromIndexbuild(nil),
		},
	}
	raw, err := json.Marshal(output.NewQueryPayload("OAuth", "/vault", true, results))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "OAuth", got["query"])
	assert.Equal(t, "/vault", got["root"])
	assert.Equal(t, true, got["relative"])
	r := got["results"].([]any)[0].(map[string]any)
	assert.Equal(t, "security/oauth2/notes.md", r["path"])
	assert.Equal(t, "Token Rotation", r["relevant_chunk"])
	assert.Equal(t, "Every refresh issues a new access token.", r["chunk_text"])
	assert.Equal(t, float64(12), r["token_estimate"])
	assert.Contains(t, r, "centrality_score")
	assert.Equal(t, []any{}, r["reached_via"], "reached_via is always present, [] when empty")
}

// TestQueryPayloadResultsNeverNull: an empty result list is [], not null.
func TestQueryPayloadResultsNeverNull(t *testing.T) {
	raw, err := json.Marshal(output.NewQueryPayload("q", "/vault", true, nil))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"results":[]`)
}

// TestStatusPayloadShape pins the status vocabulary shared by the CLI and
// MCP (ADR-0005, review D2). mode is present only when set (watch/MCP).
func TestStatusPayloadShape(t *testing.T) {
	raw, err := json.Marshal(testStatusInfo().Payload(""))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, "/vault/.riffle/index.bin", got["index_path"])
	assert.Equal(t, float64(42), got["notes_count"])
	assert.Equal(t, float64(130), got["chunks_count"])
	assert.Equal(t, float64(0), got["stale_entries"])
	assert.Equal(t, 1.2, got["index_size_mb"])
	assert.Equal(t, []any{".md"}, got["extensions"])
	assert.Equal(t, true, got["relative_paths"])
	assert.Equal(t, "bge-small-en-v1.5", got["embedding_model"])
	assert.Equal(t, "2026-05-02T10:00:00Z", got["last_built"])
	assert.Contains(t, got, "hygiene")
	assert.NotContains(t, got, "mode")

	raw, err = json.Marshal(testStatusInfo().Payload("events"))
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"mode":"events"`)
}

func TestPrettyQueryShowsChunkSnippet(t *testing.T) {
	results := []output.QueryResult{
		{
			Path:          "security/oauth2/notes.md",
			Score:         0.91,
			RelevantChunk: "Token Rotation",
			ChunkText:     "Every refresh issues a new access token.",
			TokenEstimate: 12,
		},
	}
	var buf bytes.Buffer
	output.WritePrettyQuery(&buf, "OAuth", "/vault", results)
	out := buf.String()
	assert.Contains(t, out, "security/oauth2/notes.md")
	assert.Contains(t, out, "Token Rotation")
	assert.Contains(t, out, "Every refresh issues a new access token.")
}

func testSubgraph() indexbuild.SubgraphResult {
	return indexbuild.SubgraphResult{
		Seed: "notes/hub.md",
		Nodes: []indexbuild.SubgraphNode{
			{Path: "notes/hub.md", Hop: 0},
			{Path: "notes/leaf.md", Hop: 1},
		},
		Edges: []indexbuild.SubgraphEdge{
			{Source: "notes/hub.md", Target: "notes/leaf.md", Type: store.EdgeExplicit, Weight: 1.0, Context: "See leaf for detail."},
		},
	}
}

func TestGraphLLMShowsSeedAndCounts(t *testing.T) {
	var buf bytes.Buffer
	output.WriteGraphLLM(&buf, testSubgraph())
	out := buf.String()
	assert.Contains(t, out, "seed=notes/hub.md")
	assert.Contains(t, out, "nodes=2")
	assert.Contains(t, out, "edges=1")
}

func TestPrettyGraphShowsHopsAndEdges(t *testing.T) {
	var buf bytes.Buffer
	output.WritePrettyGraph(&buf, testSubgraph())
	out := buf.String()
	assert.Contains(t, out, "notes/hub.md")
	assert.Contains(t, out, "notes/leaf.md")
	assert.Contains(t, out, "Hop 0")
	assert.Contains(t, out, "Hop 1")
	assert.Contains(t, out, "explicit")
	assert.Contains(t, out, "1.00")
}

func testStatusInfo() output.StatusInfo {
	return output.StatusInfo{
		IndexPath:  "/vault/.riffle/index.bin",
		Notes:      42,
		Chunks:     130,
		SizeMB:     1.2,
		Stale:      0,
		Extensions: []string{".md"},
		Relative:   true,
		Model:      "bge-small-en-v1.5",
		BuiltAt:    "2026-05-02T10:00:00Z",
		Hygiene: indexbuild.HygieneCounts{
			TotalNotes: 42,
			Isolated:   5,
			Untagged:   10,
			BrokenLink: 2,
		},
	}
}

func TestPrettyStatusShowsNotesAndChunks(t *testing.T) {
	var buf bytes.Buffer
	output.WritePrettyStatus(&buf, testStatusInfo())
	out := buf.String()
	assert.Contains(t, out, "Notes indexed")
	assert.Contains(t, out, "42")
	assert.Contains(t, out, "Chunks indexed")
	assert.Contains(t, out, "130")
}

func TestPrettyStatusShowsHygieneSummary(t *testing.T) {
	var buf bytes.Buffer
	output.WritePrettyStatus(&buf, testStatusInfo())
	out := buf.String()
	assert.Contains(t, out, "Hygiene")
	assert.Contains(t, out, "Isolated")
	assert.Contains(t, out, "5 (12%)")
	assert.Contains(t, out, "Untagged")
	assert.Contains(t, out, "10 (24%)")
	assert.Contains(t, out, "Broken links")
}

func TestStatusLLM(t *testing.T) {
	var buf bytes.Buffer
	output.WriteStatusLLM(&buf, testStatusInfo())
	out := buf.String()
	assert.Contains(t, out, "notes=42")
	assert.Contains(t, out, "chunks=130")
	assert.Contains(t, out, "isolated=5")
	assert.Contains(t, out, "untagged=10")
	assert.Contains(t, out, "broken-link=2")
}

func TestStatusLLMHygieneOmitsZeroCounts(t *testing.T) {
	info := testStatusInfo()
	info.Hygiene = indexbuild.HygieneCounts{TotalNotes: 5}
	var buf bytes.Buffer
	output.WriteStatusLLM(&buf, info)
	assert.Contains(t, buf.String(), "hygiene=clean")
}

func TestIndexLLM(t *testing.T) {
	var buf bytes.Buffer
	output.WriteIndexLLM(&buf, output.IndexPayload{Path: "/vault", Changed: 14, Skipped: 312, Extensions: []string{".md"}, DurationSeconds: 2.1})
	out := buf.String()
	assert.Contains(t, out, "path=/vault")
	assert.Contains(t, out, "changed=14")
	assert.Contains(t, out, "skipped=312")
	assert.Contains(t, out, "ext=.md")
}
