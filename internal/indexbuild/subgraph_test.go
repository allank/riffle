package indexbuild_test

import (
	"testing"

	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// chainStore builds a.md -> b.md -> c.md -> d.md as a linear chain of
// explicit edges, plus an isolated e.md with no edges at all -- a small,
// precisely-controlled fixture for depth-limiting and reachability
// tests, mirroring the hand-built-store pattern already used for
// BM25/threshold testing (see indexbuild_test.go).
func chainStore(t *testing.T) *store.Store {
	t.Helper()
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "a.md"})
	s.AddNode(store.Node{RelPath: "b.md"})
	s.AddNode(store.Node{RelPath: "c.md"})
	s.AddNode(store.Node{RelPath: "d.md"})
	s.AddNode(store.Node{RelPath: "e.md"})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0, Context: "a links b"})
	s.AddEdge(store.Edge{SourceID: 1, TargetID: 2, Type: store.EdgeExplicit, Weight: 1.0, Context: "b links c"})
	s.AddEdge(store.Edge{SourceID: 2, TargetID: 3, Type: store.EdgeExplicit, Weight: 1.0, Context: "c links d"})
	return s
}

func pathsOf(nodes []indexbuild.SubgraphNode) []string {
	paths := make([]string, len(nodes))
	for i, n := range nodes {
		paths[i] = n.Path
	}
	return paths
}

func TestSubgraphReturnsSeedAndDirectNeighborsAtDepth1(t *testing.T) {
	s := chainStore(t)
	sg, err := indexbuild.Subgraph(s, "b.md", 1, nil)
	require.NoError(t, err)

	assert.Equal(t, "b.md", sg.Seed)
	assert.ElementsMatch(t, []string{"b.md", "a.md", "c.md"}, pathsOf(sg.Nodes),
		"depth 1 should include the seed plus both its inbound (a) and outbound (c) direct neighbors")
	require.Len(t, sg.Edges, 2)
}

func TestSubgraphRespectsDepthLimit(t *testing.T) {
	s := chainStore(t)

	sg1, err := indexbuild.Subgraph(s, "a.md", 1, nil)
	require.NoError(t, err)
	assert.NotContains(t, pathsOf(sg1.Nodes), "c.md", "c.md is 2 hops from a.md, must not appear at depth 1")

	sg2, err := indexbuild.Subgraph(s, "a.md", 2, nil)
	require.NoError(t, err)
	assert.Contains(t, pathsOf(sg2.Nodes), "c.md", "c.md is exactly 2 hops from a.md, must appear at depth 2")
	assert.NotContains(t, pathsOf(sg2.Nodes), "d.md", "d.md is 3 hops from a.md, must not appear at depth 2")
}

func TestSubgraphTraversesInboundEdgesToo(t *testing.T) {
	s := chainStore(t)
	// d.md has only an inbound edge (c -> d); traversal from d must still
	// discover c, proving edges are followed in both directions, not
	// just Source -> Target.
	sg, err := indexbuild.Subgraph(s, "d.md", 1, nil)
	require.NoError(t, err)
	assert.Contains(t, pathsOf(sg.Nodes), "c.md")
}

func TestSubgraphExcludesUnreachableIsolatedNote(t *testing.T) {
	s := chainStore(t)
	sg, err := indexbuild.Subgraph(s, "a.md", 4, nil)
	require.NoError(t, err)
	assert.NotContains(t, pathsOf(sg.Nodes), "e.md", "e.md has no edges at all and must not appear regardless of depth")
}

// TestSubgraphIncludesLateralEdgesWithinDiscoveredNodeSet guards a real
// design question: a Subgraph is an induced subgraph (every edge between
// two included nodes appears), not just the BFS spanning tree used to
// discover them. Two direct neighbors of the seed that are ALSO directly
// connected to each other must have that connecting edge included even
// at depth 1, since both endpoints are already in the node set.
func TestSubgraphIncludesLateralEdgesWithinDiscoveredNodeSet(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md"})
	s.AddNode(store.Node{RelPath: "a.md"})
	s.AddNode(store.Node{RelPath: "b.md"})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 2, Type: store.EdgeExplicit, Weight: 1.0})
	// The lateral edge: connects two hop-1 neighbors directly, not
	// discovered via BFS expansion from the seed.
	s.AddEdge(store.Edge{SourceID: 1, TargetID: 2, Type: store.EdgeTag, Weight: 0.5, Context: "shared-tag"})

	sg, err := indexbuild.Subgraph(s, "seed.md", 1, nil)
	require.NoError(t, err)

	require.Len(t, sg.Edges, 3, "both spoke edges plus the lateral a<->b edge must all be included")
	var sawLateral bool
	for _, e := range sg.Edges {
		if e.Type == store.EdgeTag {
			sawLateral = true
			assert.ElementsMatch(t, []string{"a.md", "b.md"}, []string{e.Source, e.Target})
		}
	}
	assert.True(t, sawLateral, "the lateral tag edge between the two hop-1 neighbors must be included")
}

func TestSubgraphFiltersByEdgeType(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md"})
	s.AddNode(store.Node{RelPath: "explicit-neighbor.md"})
	s.AddNode(store.Node{RelPath: "tag-neighbor.md"})
	s.AddNode(store.Node{RelPath: "semantic-neighbor.md"})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 2, Type: store.EdgeTag, Weight: 0.8})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 3, Type: store.EdgeSemantic, Weight: 0.9})

	sg, err := indexbuild.Subgraph(s, "seed.md", 1, []string{"tag"})
	require.NoError(t, err)

	assert.ElementsMatch(t, []string{"seed.md", "tag-neighbor.md"}, pathsOf(sg.Nodes),
		"filtering to 'tag' must exclude the explicit and semantic neighbors")
	require.Len(t, sg.Edges, 1)
	assert.Equal(t, store.EdgeTag, sg.Edges[0].Type)
}

func TestSubgraphDefaultsToAllEdgeTypesWhenUnspecified(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md"})
	s.AddNode(store.Node{RelPath: "a.md"})
	s.AddNode(store.Node{RelPath: "b.md"})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 2, Type: store.EdgeSemantic, Weight: 0.9})

	sgNil, err := indexbuild.Subgraph(s, "seed.md", 1, nil)
	require.NoError(t, err)
	assert.Len(t, sgNil.Nodes, 3, "nil edgeTypes should include every edge type")

	sgEmpty, err := indexbuild.Subgraph(s, "seed.md", 1, []string{})
	require.NoError(t, err)
	assert.Len(t, sgEmpty.Nodes, 3, "empty edgeTypes should include every edge type")
}

func TestSubgraphAnnotatesEdgeTypeAndWeight(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md"})
	s.AddNode(store.Node{RelPath: "a.md"})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeSemantic, Weight: 0.83})

	sg, err := indexbuild.Subgraph(s, "seed.md", 1, nil)
	require.NoError(t, err)
	require.Len(t, sg.Edges, 1)
	assert.Equal(t, store.EdgeSemantic, sg.Edges[0].Type)
	assert.InDelta(t, 0.83, sg.Edges[0].Weight, 0.0001)
	assert.Equal(t, "seed.md", sg.Edges[0].Source)
	assert.Equal(t, "a.md", sg.Edges[0].Target)
}

func TestSubgraphErrorsOnUnknownSeedPath(t *testing.T) {
	s := chainStore(t)
	_, err := indexbuild.Subgraph(s, "nonexistent.md", 1, nil)
	assert.Error(t, err)
}

func TestSubgraphErrorsOnUnknownEdgeType(t *testing.T) {
	s := chainStore(t)
	_, err := indexbuild.Subgraph(s, "a.md", 1, []string{"bogus"})
	assert.Error(t, err)
}

func TestSubgraphZeroDepthReturnsOnlySeed(t *testing.T) {
	s := chainStore(t)
	sg, err := indexbuild.Subgraph(s, "b.md", 0, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"b.md"}, pathsOf(sg.Nodes))
	assert.Empty(t, sg.Edges)
}
