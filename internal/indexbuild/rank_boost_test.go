package indexbuild_test

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPageRankBoostMathPreservesLargeGap covers ticket #8's acceptance
// criterion that a large base-score (RRF) gap survives a large
// centrality difference — the boost is capped at PageRankBoostMax, so
// it cannot flip an ordering whose gap exceeds that cap in the other
// direction.
func TestPageRankBoostMathPreservesLargeGap(t *testing.T) {
	minLog, maxLog := 0.0, math.Log1p(10.0)

	const strongBase = 0.5
	const weakBase = 0.1 // gap of 0.4, comfortably larger than PageRankBoostMax

	strongScore := strongBase + indexbuild.PageRankBoost(0, minLog, maxLog) // no centrality help at all
	weakScore := weakBase + indexbuild.PageRankBoost(10, minLog, maxLog)    // maximum possible centrality boost

	assert.Greater(t, strongScore, weakScore,
		"a genuinely large base-score gap must survive even the maximum possible centrality boost on the weaker side")
}

// TestPageRankBoostMathAtTheCapBoundary probes the boundary itself rather
// than an obviously-oversized gap: a base-score gap just larger than
// PageRankBoostMax must still survive the maximum possible boost, and a
// gap just smaller must not.
func TestPageRankBoostMathAtTheCapBoundary(t *testing.T) {
	minLog, maxLog := 0.0, math.Log1p(10.0)
	const base = 0.5

	survivingGap := base - (indexbuild.PageRankBoostMax + 0.001)
	survives := survivingGap + indexbuild.PageRankBoost(10, minLog, maxLog)
	assert.Less(t, survives, base,
		"a gap just larger than PageRankBoostMax must survive even the maximum boost")

	flippableGap := base - (indexbuild.PageRankBoostMax - 0.001)
	flips := flippableGap + indexbuild.PageRankBoost(10, minLog, maxLog)
	assert.Greater(t, flips, base,
		"a gap just smaller than PageRankBoostMax must be flippable by the maximum boost")
}

// TestPageRankBoostMathNudgesNearTie covers ticket #8's acceptance
// criterion that a near-tied base score can be flipped by centrality —
// the whole point of an additive (not multiplicative) boost per
// ADR-0004: it only ever matters when the base scores are already close.
func TestPageRankBoostMathNudgesNearTie(t *testing.T) {
	minLog, maxLog := 0.0, math.Log1p(10.0)

	const baseA = 0.02
	const baseB = 0.02 // exactly tied base score

	scoreA := baseA + indexbuild.PageRankBoost(10, minLog, maxLog) // well-linked hub
	scoreB := baseB + indexbuild.PageRankBoost(0, minLog, maxLog)  // isolated note

	assert.Greater(t, scoreA, scoreB,
		"on a genuine tie, the more central note's boost should nudge it ahead")
}

// TestPageRankBoostBounds checks the two ends of the normalization range
// directly: the least-central note in the corpus gets no boost at all,
// and the most-central gets exactly PageRankBoostMax.
func TestPageRankBoostBounds(t *testing.T) {
	minLog, maxLog := 0.0, math.Log1p(10.0)

	assert.InDelta(t, 0.0, indexbuild.PageRankBoost(0, minLog, maxLog), 0.0001,
		"the least central note (log1p(0)==minLog) should get no boost at all")
	assert.InDelta(t, indexbuild.PageRankBoostMax, indexbuild.PageRankBoost(10, minLog, maxLog), 0.0001,
		"the most central note (log1p(10)==maxLog) should get exactly the maximum boost")
}

func TestPageRankBoostDegenerateRangeIsZero(t *testing.T) {
	// Every note has the same centrality (or there's only one note) --
	// minLog==maxLog, so there's no meaningful range to scale into.
	assert.Equal(t, 0.0, indexbuild.PageRankBoost(5, 1.0, 1.0))
}

// TestQueryBoostsCentralityOnNearTie is the full-pipeline counterpart to
// the focused math tests above: it hand-constructs a store where two
// notes' chunk-recall and BM25 ranks are exactly swapped (note A wins
// chunk recall, note B wins BM25, by the same margin), producing an
// identical RRF sum for both -- then gives A much higher centrality than
// B. Without the boost, a tie is broken by ascending note ID, which
// would put B (added first, ID 0) ahead; with the boost wired into
// fuseRRF, A's centrality should win instead, proving the boost is
// actually applied inside Query, not just correct in isolation.
func TestQueryBoostsCentralityOnNearTie(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.SetModel("test-model")

	chunkIdx, err := vector.New(2, 0)
	require.NoError(t, err)

	// Note B: ID 0, low centrality. Chunk vector less aligned with the
	// query than A's (chunk rank 2), but its BM25 document scores higher
	// than A's (bm25 rank 1) -- the swapped counterpart of A below.
	s.AddNode(store.Node{RelPath: "b.md", CentralityScore: 0})
	bVID := uint32(chunkIdx.Len())
	require.NoError(t, chunkIdx.Add(uint64(bVID), []float32{1, 0.5}))
	bContent := "keyword keyword keyword short"
	s.AddChunk(store.Chunk{NoteID: 0, Heading: "B", WordCount: 4, EndByte: uint32(len(bContent)), VectorID: bVID})

	// Note A: ID 1, high centrality. Chunk vector exactly aligned with
	// the query (chunk rank 1), but a single dilute keyword match gives
	// it a lower BM25 score than B (bm25 rank 2).
	s.AddNode(store.Node{RelPath: "a.md", CentralityScore: 5})
	aVID := uint32(chunkIdx.Len())
	require.NoError(t, chunkIdx.Add(uint64(aVID), []float32{1, 0}))
	aContent := "keyword " + strings.Repeat("filler ", 20)
	s.AddChunk(store.Chunk{NoteID: 1, Heading: "A", WordCount: 21, EndByte: uint32(len(aContent)), VectorID: aVID})

	s.ChunkVector = chunkIdx

	bmIdx := bm25.New()
	bmIdx.AddDocument(0, bContent)
	bmIdx.AddDocument(1, aContent)
	s.BM25 = bmIdx

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "b.md"), []byte(bContent), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.md"), []byte(aContent), 0644))

	emb := &fixedEmbedder{vec: []float32{1, 0}}
	hits, err := indexbuild.Query(s, root, emb, "keyword", 2, 0.0)
	require.NoError(t, err)
	require.Len(t, hits, 2)

	assert.Equal(t, "a.md", hits[0].Path,
		"on a genuine RRF tie, the higher-centrality note should rank first")
	assert.InDelta(t, 5.0, hits[0].CentralityScore, 0.0001, "the ranked hit should report its real centrality score")
}
