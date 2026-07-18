package indexer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clusterEmbedder returns one of a small set of fixed, orthogonal
// vectors keyed on a marker word in the input text -- giving
// deterministic, controllable cosine similarity for exercising semantic
// edge discovery (identical-vector notes above threshold, orthogonal
// notes below it) without depending on a real embedding model.
type clusterEmbedder struct{}

func (c *clusterEmbedder) Embed(text string) ([]float32, error) {
	v := make([]float32, 384)
	switch {
	case strings.Contains(text, "CLUSTER_A"):
		v[0] = 1
	case strings.Contains(text, "SOLO"):
		v[2] = 1
	default:
		v[1] = 1
	}
	return v, nil
}

func (c *clusterEmbedder) Close() error { return nil }

func writeGraphNote(t *testing.T, root, relPath, content string) {
	t.Helper()
	abs := filepath.Join(root, relPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0755))
	require.NoError(t, os.WriteFile(abs, []byte(content), 0644))
}

// TestReindexBuildsGraphEdgesPerType covers ticket #7's "edge presence
// per type" acceptance criterion: explicit (wikilink), tag (shared rare
// frontmatter tag), and semantic (k-NN above the similarity threshold)
// edges must all appear in the built graph.
func TestReindexBuildsGraphEdgesPerType(t *testing.T) {
	root := t.TempDir()
	writeGraphNote(t, root, "notes/hub.md",
		"---\ntags: [raretag]\n---\n\n# Hub\n\n"+strings.Repeat("word ", 60)+" See [[leaf]] for detail.")
	writeGraphNote(t, root, "notes/leaf.md",
		"---\ntags: [raretag]\n---\n\n# Leaf\n\n"+strings.Repeat("word ", 60))
	writeGraphNote(t, root, "notes/clustera1.md", "# CLUSTER_A One\n\n"+strings.Repeat("alpha ", 60))
	writeGraphNote(t, root, "notes/clustera2.md", "# CLUSTER_A Two\n\n"+strings.Repeat("alpha ", 60))

	mgr := New(root, &clusterEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	seen := map[store.EdgeType]bool{}
	for _, e := range mgr.current.Edges {
		seen[e.Type] = true
	}
	assert.True(t, seen[store.EdgeExplicit], "expected at least one explicit edge from the hub -> leaf wikilink")
	assert.True(t, seen[store.EdgeTag], "expected at least one tag edge from the shared raretag")
	assert.True(t, seen[store.EdgeSemantic], "expected at least one semantic edge between the two CLUSTER_A notes")
}

// TestReindexBoundsSemanticEdgeDegree covers ticket #7's "no note's
// semantic-edge degree exceeds K" acceptance criterion as a direct
// regression test at the Manager level, not just an implicit property of
// BuildSemanticEdgesForDirty's unit test.
func TestReindexBoundsSemanticEdgeDegree(t *testing.T) {
	root := t.TempDir()
	const total = indexbuild.SemanticEdgeK + 5
	for i := range total {
		writeGraphNote(t, root, fmt.Sprintf("notes/cluster%d.md", i),
			fmt.Sprintf("# CLUSTER_A %d\n\n%s", i, strings.Repeat("alpha ", 60)))
	}

	mgr := New(root, &clusterEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	outDegree := make(map[uint32]int)
	for _, e := range mgr.current.Edges {
		if e.Type == store.EdgeSemantic {
			outDegree[e.SourceID]++
		}
	}
	require.NotEmpty(t, outDegree, "expected semantic edges among the identical-vector cluster notes")
	for noteID, degree := range outDegree {
		assert.LessOrEqualf(t, degree, indexbuild.SemanticEdgeK,
			"note %d's semantic out-degree must not exceed SemanticEdgeK", noteID)
	}
}

// TestReindexPageRankFavorsWellLinkedNoteOverIsolated covers ticket #7's
// "a deliberately well-linked note having a higher centrality_score than
// an isolated one" acceptance criterion.
func TestReindexPageRankFavorsWellLinkedNoteOverIsolated(t *testing.T) {
	root := t.TempDir()
	writeGraphNote(t, root, "notes/hub.md", "# Hub\n\n"+strings.Repeat("word ", 60)+
		" See [[leaf1]], [[leaf2]], [[leaf3]], [[leaf4]] for detail.")
	for i := 1; i <= 4; i++ {
		writeGraphNote(t, root, fmt.Sprintf("notes/leaf%d.md", i),
			fmt.Sprintf("# Leaf %d\n\n%s See [[hub]] for background.", i, strings.Repeat("word ", 60)))
	}
	// SOLO gives this note its own orthogonal embedding, so it doesn't
	// pick up an unintended semantic edge to the hub/leaf cluster (which
	// all share the embedder's default vector) — genuinely zero edges of
	// any type, not just zero explicit/tag edges.
	writeGraphNote(t, root, "notes/isolated.md", "# Isolated SOLO\n\n"+strings.Repeat("solitary ", 60))

	mgr := New(root, &clusterEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	hub, ok := mgr.current.NodeByPath(filepath.Join("notes", "hub.md"))
	require.True(t, ok)
	isolated, ok := mgr.current.NodeByPath(filepath.Join("notes", "isolated.md"))
	require.True(t, ok)

	assert.True(t, isolated.Hygiene.Isolated, "sanity check: the isolated note should carry the isolated hygiene flag")
	assert.Greater(t, hub.CentralityScore, isolated.CentralityScore,
		"the well-linked hub must score higher centrality than the isolated note")
}
