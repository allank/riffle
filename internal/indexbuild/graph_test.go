package indexbuild_test

import (
	"testing"

	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildExplicitEdgesResolvesAndSkipsBroken(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "notes/a.md"})
	s.AddNode(store.Node{RelPath: "notes/b.md"})
	s.AddWikiLink(store.WikiLink{NoteID: 0, Target: "b", Context: "See b for more."})
	s.AddWikiLink(store.WikiLink{NoteID: 0, Target: "nonexistent", Context: "See nonexistent."})

	edges := indexbuild.BuildExplicitEdges(s, indexbuild.BuildNoteKeyIndex(s))

	require.Len(t, edges, 1, "the broken-link wikilink must produce no edge")
	assert.Equal(t, uint32(0), edges[0].SourceID)
	assert.Equal(t, uint32(1), edges[0].TargetID)
	assert.Equal(t, store.EdgeExplicit, edges[0].Type)
	assert.Equal(t, float32(1.0), edges[0].Weight)
	assert.Equal(t, "See b for more.", edges[0].Context)
}

// TestExplicitEdgesAgreeWithBrokenLinkHygiene guards against the two
// signals (edge construction, hygiene) diverging on what counts as a
// resolvable wikilink target — both must reuse the same resolution
// logic, not two independently maintained copies of it.
func TestExplicitEdgesAgreeWithBrokenLinkHygiene(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "notes/a.md"})
	s.AddWikiLink(store.WikiLink{NoteID: 0, Target: "nonexistent", Context: "ctx"})

	indexbuild.ComputeCrossNoteHygiene(s)
	edges := indexbuild.BuildExplicitEdges(s, indexbuild.BuildNoteKeyIndex(s))

	assert.True(t, s.Nodes[0].Hygiene.BrokenLink, "hygiene should flag the unresolved link")
	assert.Empty(t, edges, "no edge should be created for the same unresolved link")
}

func TestTagEdgeWeightApproachesOneForRareTagAndZeroForCommonTag(t *testing.T) {
	rare := indexbuild.TagEdgeWeight(2, 20)    // shared by only the minimum possible pair
	common := indexbuild.TagEdgeWeight(20, 20) // shared by every note - no discriminating signal

	assert.InDelta(t, 1.0, rare, 0.0001, "a tag shared by only 2 of 20 notes should weight close to 1.0")
	assert.InDelta(t, 0.0, common, 0.0001, "a tag shared by every note should weight 0")

	mid := indexbuild.TagEdgeWeight(10, 20)
	assert.Greater(t, rare, mid)
	assert.Greater(t, mid, common)
}

func TestBuildTagEdgesConnectsNotesSharingRareTagButNotUniversalTag(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	// All four notes carry the universal tag - zero discriminating
	// signal, must not produce edges. Two of them additionally share a
	// rare tag, which must produce an edge between exactly that pair.
	s.AddNode(store.Node{RelPath: "notes/a.md", Tags: []string{"notes", "zaru"}})
	s.AddNode(store.Node{RelPath: "notes/b.md", Tags: []string{"notes", "zaru"}})
	s.AddNode(store.Node{RelPath: "notes/c.md", Tags: []string{"notes"}})
	s.AddNode(store.Node{RelPath: "notes/d.md", Tags: []string{"notes"}})

	edges := indexbuild.BuildTagEdges(s)

	require.Len(t, edges, 2, "one edge in each direction between the rare-tag pair; the universal tag produces none")
	for _, e := range edges {
		assert.Equal(t, store.EdgeTag, e.Type)
		assert.Equal(t, "zaru", e.Context)
		assert.Greater(t, e.Weight, float32(0.9))
	}
}

func TestBuildSemanticEdgesBoundedByK(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	noteIdx, err := vector.New(4, 0)
	require.NoError(t, err)

	// One dirty note plus far more than SemanticEdgeK identical-vector
	// neighbors (cosine similarity 1.0, comfortably above threshold) --
	// out-degree must still be capped at SemanticEdgeK, not equal to the
	// number of qualifying neighbors.
	const numNeighbors = indexbuild.SemanticEdgeK + 15
	for i := range numNeighbors + 1 {
		require.NoError(t, noteIdx.Add(uint64(i), []float32{1, 0, 0, 0}))
		s.AddNode(store.Node{RelPath: "note.md", VectorID: uint32(i)})
	}
	s.Vector = noteIdx

	edges, err := indexbuild.BuildSemanticEdgesForDirty(s, []uint32{0})
	require.NoError(t, err)

	assert.LessOrEqual(t, len(edges), indexbuild.SemanticEdgeK, "semantic out-degree must never exceed SemanticEdgeK")
	assert.NotEmpty(t, edges)
	for _, e := range edges {
		assert.Equal(t, uint32(0), e.SourceID)
		assert.NotEqual(t, uint32(0), e.TargetID, "must not link a note to itself")
		assert.Equal(t, store.EdgeSemantic, e.Type)
		assert.InDelta(t, 1.0, e.Weight, 0.0001)
	}
}

func TestBuildSemanticEdgesRespectsThreshold(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	noteIdx, err := vector.New(4, 0)
	require.NoError(t, err)

	require.NoError(t, noteIdx.Add(0, []float32{1, 0, 0, 0}))
	require.NoError(t, noteIdx.Add(1, []float32{0, 1, 0, 0})) // orthogonal - cosine 0, well below threshold
	s.AddNode(store.Node{RelPath: "a.md", VectorID: 0})
	s.AddNode(store.Node{RelPath: "b.md", VectorID: 1})
	s.Vector = noteIdx

	edges, err := indexbuild.BuildSemanticEdgesForDirty(s, []uint32{0})
	require.NoError(t, err)
	assert.Empty(t, edges, "a neighbor below the similarity threshold must not become an edge")
}

func TestComputePageRankFavorsWellLinkedNoteOverIsolatedNote(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	for range 6 {
		s.AddNode(store.Node{RelPath: "note.md"})
	}
	// Notes 1-4 all link to (and are linked from) the hub, note 0. Note 5
	// is isolated - no edges at all.
	for i := uint32(1); i <= 4; i++ {
		s.AddEdge(store.Edge{SourceID: i, TargetID: 0, Type: store.EdgeExplicit, Weight: 1.0})
		s.AddEdge(store.Edge{SourceID: 0, TargetID: i, Type: store.EdgeExplicit, Weight: 1.0})
	}

	indexbuild.ComputePageRank(s)

	assert.Greater(t, s.Nodes[0].CentralityScore, s.Nodes[5].CentralityScore,
		"the well-linked hub must score higher centrality than the isolated note")
}
