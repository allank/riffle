package indexbuild_test

import (
	"fmt"
	"testing"

	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReachedViaEmptyForIsolatedNote covers ticket #10's core
// consistency requirement: a note flagged isolated by Phase 1's hygiene
// computation must produce an empty ReachedVia even if the graph layer
// happens to give it a stray edge (tag edges only need a shared
// frontmatter tag, independent of wikilinks, so a hygiene-isolated note
// -- no wikilinks in or out -- can still pick one up). ReachedVia must
// not contradict the isolated flag just because such an edge exists.
func TestReachedViaEmptyForIsolatedNote(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "isolated.md", CentralityScore: 0, Hygiene: store.HygieneFlags{Isolated: true}})
	s.AddNode(store.Node{RelPath: "hub.md", CentralityScore: 10})
	// A stray tag edge despite isolated.md having no wikilinks at all --
	// this is exactly the scenario the isolated-flag guard exists for.
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeTag, Weight: 0.9})

	steps := indexbuild.ReachedVia(s, 0)
	assert.Empty(t, steps, "an isolated note must produce an empty ReachedVia regardless of stray graph edges")
}

func TestReachedViaEmptyWhenSeedIsAlreadySufficientlyCentral(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md", CentralityScore: 10})
	s.AddNode(store.Node{RelPath: "other.md", CentralityScore: 0})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})

	steps := indexbuild.ReachedVia(s, 0)
	assert.Empty(t, steps, "a note that's already sufficiently central needs no path to report")
}

func TestReachedViaFindsPathToNearestSufficientlyCentralNote(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md", CentralityScore: 0})
	s.AddNode(store.Node{RelPath: "mid.md", CentralityScore: 0})
	s.AddNode(store.Node{RelPath: "hub.md", CentralityScore: 10})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})
	s.AddEdge(store.Edge{SourceID: 1, TargetID: 2, Type: store.EdgeTag, Weight: 0.8})

	steps := indexbuild.ReachedVia(s, 0)
	require.Len(t, steps, 2, "path should read seed -> mid -> hub, two hops")
	assert.Equal(t, store.EdgeExplicit, steps[0].EdgeType)
	assert.Equal(t, "mid.md", steps[0].Path)
	assert.Equal(t, store.EdgeTag, steps[1].EdgeType)
	assert.Equal(t, "hub.md", steps[1].Path)
}

func TestReachedViaEmptyWhenNoSufficientlyCentralNoteWithinHopBound(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md", CentralityScore: 0})
	s.AddNode(store.Node{RelPath: "neighbor.md", CentralityScore: 0})
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})

	steps := indexbuild.ReachedVia(s, 0)
	assert.Empty(t, steps, "no reachable note clears the centrality bar, so there's nothing to report")
}

// TestReachedViaRespectsHopBound builds a chain where the only
// sufficiently-central note sits one hop beyond ReachedViaHopBound --
// it must not be reported, since ReachedVia is a bounded, cheap
// per-result lookup, not a vault-wide search.
func TestReachedViaRespectsHopBound(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md", CentralityScore: 0})
	for i := 1; i <= indexbuild.ReachedViaHopBound; i++ {
		s.AddNode(store.Node{RelPath: fmt.Sprintf("mid%d.md", i), CentralityScore: 0})
		s.AddEdge(store.Edge{SourceID: uint32(i - 1), TargetID: uint32(i), Type: store.EdgeExplicit, Weight: 1.0})
	}
	// One hop beyond the bound.
	farID := uint32(indexbuild.ReachedViaHopBound + 1)
	s.AddNode(store.Node{RelPath: "far-hub.md", CentralityScore: 10})
	s.AddEdge(store.Edge{SourceID: farID - 1, TargetID: farID, Type: store.EdgeExplicit, Weight: 1.0})

	steps := indexbuild.ReachedVia(s, 0)
	assert.Empty(t, steps, "a sufficiently-central note beyond the hop bound must not be reported")
}

// TestReachedViaPrefersNearestOverMoreCentralButFarther proves "nearest
// sufficiently-central" really means nearest, not most-central-overall:
// a hop-1 note that just clears the centrality bar must win over a
// hop-2 note with a much higher centrality score.
func TestReachedViaPrefersNearestOverMoreCentralButFarther(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md", CentralityScore: 0})
	s.AddNode(store.Node{RelPath: "near-hub.md", CentralityScore: 3}) // clears the bar, but modestly
	s.AddNode(store.Node{RelPath: "far-hub.md", CentralityScore: 10}) // far more central, but farther away
	s.AddEdge(store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0})
	s.AddEdge(store.Edge{SourceID: 1, TargetID: 2, Type: store.EdgeExplicit, Weight: 1.0})

	steps := indexbuild.ReachedVia(s, 0)
	require.Len(t, steps, 1, "the nearer, sufficiently-central note should win even though a more central note exists farther away")
	assert.Equal(t, "near-hub.md", steps[0].Path)
}

func TestReachedViaOutOfRangeNoteIDReturnsEmpty(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.AddNode(store.Node{RelPath: "seed.md"})
	assert.Empty(t, indexbuild.ReachedVia(s, 99))
}
