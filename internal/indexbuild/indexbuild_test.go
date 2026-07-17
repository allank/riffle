package indexbuild_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAddNoteHygieneWordCountIndependentOfEmbeddingSuccess guards against
// a real bug found in review: word count for hygiene must come from
// BodyText (populated unconditionally by the walker), not from summing
// r.Chunks[].WordCount — Chunks only contains chunks whose embedding
// succeeded, so a note with a long body but zero successfully-embedded
// chunks (e.g. every embed call errored) would otherwise be silently
// undercounted and wrongly flagged Short/Stub regardless of its actual
// length.
func TestAddNoteHygieneWordCountIndependentOfEmbeddingSuccess(t *testing.T) {
	newStore := store.New("/vault", []string{".md"})
	noteIdx, err := vector.New(4, 0)
	require.NoError(t, err)
	chunkIdx, err := vector.New(4, 0)
	require.NoError(t, err)
	idx := indexbuild.Indexes{Note: noteIdx, Chunk: chunkIdx, BM25: bm25.New()}

	longBody := strings.Repeat("word ", 250) // well over both the 100 (short) and 200 (stub) thresholds
	r := walker.NoteResult{
		RelPath:  "long-but-unembedded.md",
		BodyText: longBody,
		Chunks:   nil, // simulates every chunk's Embed() call failing
	}
	indexbuild.AddNote(newStore, idx, r)

	require.Len(t, newStore.Nodes, 1)
	h := newStore.Nodes[0].Hygiene
	assert.False(t, h.Short, "a 250-word body must not be flagged short just because no chunk embedded successfully")
	assert.False(t, h.Stub, "a 250-word body must not be flagged stub just because no chunk embedded successfully")
}

func TestHygieneCountsPercentage(t *testing.T) {
	h := indexbuild.HygieneCounts{TotalNotes: 8, Isolated: 2}
	assert.InDelta(t, 25.0, h.Percentage(h.Isolated), 0.001)
	assert.InDelta(t, 0.0, h.Percentage(0), 0.001)

	empty := indexbuild.HygieneCounts{}
	assert.Zero(t, empty.Percentage(0), "no notes should report 0%, not NaN")
}

func TestHygieneCountsToMapIncludesCountAndPercentage(t *testing.T) {
	h := indexbuild.HygieneCounts{TotalNotes: 4, Isolated: 1, Untagged: 2, Short: 1}
	m := h.ToMap()

	assert.Equal(t, 4, m["total_notes"])

	isolated, ok := m["isolated"].(map[string]any)
	require.True(t, ok, "each flag should be a nested {count, percentage} object")
	assert.Equal(t, 1, isolated["count"])
	assert.InDelta(t, 25.0, isolated["percentage"], 0.001)

	untagged, ok := m["untagged"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 2, untagged["count"])
	assert.InDelta(t, 50.0, untagged["percentage"], 0.001)
}

// fixedEmbedder returns the same vector for every input — Query only
// needs one query embedding, so a real (or content-sensitive mock)
// embedder isn't necessary for testing the fusion/threshold logic in
// isolation from embedding quality.
type fixedEmbedder struct{ vec []float32 }

func (f *fixedEmbedder) Embed(string) ([]float32, error) { return f.vec, nil }
func (f *fixedEmbedder) Close() error                    { return nil }

// TestQueryThresholdDoesNotFilterBM25OnlyRescue hand-constructs a store
// where a note is deliberately excluded from chunk-recall's top-K (its
// chunk vector is orthogonal to the query, cosine similarity 0) but
// uniquely matched by BM25 keyword search. A threshold high enough to
// filter that note's real (low) cosine score must not filter it away,
// since threshold is a semantic-similarity bar and this note never
// claimed to clear it semantically — it matched on keyword relevance.
// This is deliberately a hand-built store test, not an indexer.Manager
// integration test: reproducing "BM25-only, definitely excluded from
// chunk recall's top-K" through a real embedder and a real vault is
// unreliable (a real semantic model tends to rank literal term matches
// reasonably even without keyword search, so the two recall paths don't
// stay cleanly separated) — this needs exact control over both signals.
func TestQueryThresholdDoesNotFilterBM25OnlyRescue(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.SetModel("test-model")

	chunkIdx, err := vector.New(2, 0)
	require.NoError(t, err)

	// 25 decoy notes, each with one chunk vector identical to the query
	// direction (cosine similarity 1.0) — enough to fill every slot in
	// chunk recall's top-20 candidates ahead of the target.
	const numDecoys = 25
	for i := range numDecoys {
		s.AddNode(store.Node{RelPath: "decoy.md"})
		noteID := uint32(i)
		vid := uint32(chunkIdx.Len())
		require.NoError(t, chunkIdx.Add(uint64(vid), []float32{1, 0}))
		s.AddChunk(store.Chunk{NoteID: noteID, Heading: "Decoy", WordCount: 1, VectorID: vid})
	}

	// Target note: chunk vector orthogonal to the query (cosine 0) —
	// guaranteed excluded from chunk recall's top-20 candidates.
	targetContent := "raretoken appears only in this document"
	targetNoteID := uint32(numDecoys)
	s.AddNode(store.Node{RelPath: "target.md"})
	targetVID := uint32(chunkIdx.Len())
	require.NoError(t, chunkIdx.Add(uint64(targetVID), []float32{0, 1}))
	s.AddChunk(store.Chunk{
		NoteID: targetNoteID, Heading: "Target", WordCount: 6,
		StartByte: 0, EndByte: uint32(len(targetContent)), VectorID: targetVID,
	})
	s.ChunkVector = chunkIdx

	bmIdx := bm25.New()
	for i := range numDecoys {
		bmIdx.AddDocument(uint32(i), "generic decoy content shared across every note")
	}
	bmIdx.AddDocument(targetNoteID, targetContent)
	s.BM25 = bmIdx

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "target.md"), []byte(targetContent), 0644))

	emb := &fixedEmbedder{vec: []float32{1, 0}}

	// top=5 keeps candidateK (max(top*4,20)=20) below the 26-note corpus
	// size, so chunk recall's Search genuinely truncates rather than
	// returning everything (which would include the target regardless of
	// its score, defeating the point of this test). With 25 decoys all
	// outranking the target, the target is guaranteed excluded from
	// chunk recall's top-20 — but its BM25 rank-1 match still earns it a
	// fused RRF score competitive with the decoys, so it lands well
	// within the top 5 final results. threshold=0.5 sits well above the
	// target's real (0.0) cosine score but below the decoys' (1.0).
	hits, err := indexbuild.Query(s, root, emb, "raretoken", 5, 0.5)
	require.NoError(t, err)

	var target *indexbuild.Hit
	for i := range hits {
		if hits[i].Path == "target.md" {
			target = &hits[i]
			break
		}
	}
	require.NotNil(t, target, "the BM25-rescued note must survive a threshold above its own semantic score")
	assert.Equal(t, targetContent, target.ChunkText)
	assert.InDelta(t, 0.0, target.Score, 0.0001, "the resolved chunk's real cosine score should still be reported, just not used to filter it")
}

// TestQueryThresholdStillFiltersLowScoringChunkRecall confirms the fix
// didn't remove thresholding altogether — a note that DID go through
// chunk recall, with a genuinely low score, must still be filtered.
func TestQueryThresholdStillFiltersLowScoringChunkRecall(t *testing.T) {
	s := store.New("/vault", []string{".md"})
	s.SetModel("test-model")

	chunkIdx, err := vector.New(2, 0)
	require.NoError(t, err)

	s.AddNode(store.Node{RelPath: "weak.md"})
	vid := uint32(chunkIdx.Len())
	require.NoError(t, chunkIdx.Add(uint64(vid), []float32{0, 1})) // orthogonal to query
	weakContent := "weakly related content"
	s.AddChunk(store.Chunk{NoteID: 0, Heading: "Weak", EndByte: uint32(len(weakContent)), VectorID: vid})
	s.ChunkVector = chunkIdx
	s.BM25 = bm25.New() // no keyword index data at all

	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "weak.md"), []byte(weakContent), 0644))

	emb := &fixedEmbedder{vec: []float32{1, 0}}
	hits, err := indexbuild.Query(s, root, emb, "query", 5, 0.5)
	require.NoError(t, err)
	assert.Empty(t, hits, "a note found only via chunk recall with a genuinely low score should still be filtered by threshold")
}
