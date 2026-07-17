// Package indexbuild holds the note/chunk store-building and query logic
// shared between internal/indexer.Manager and cmd/index.go/cmd/query.go's
// independent Reindex/Query-shaped implementations. AddNote/CarryOverNote
// were extracted after both grew near-identical ~60-line vector-ID
// remapping logic for carrying unchanged notes' chunks over into a
// freshly built store. Query was designed shared from the start — its
// BM25 + chunk-HNSW + Reciprocal Rank Fusion logic is materially riskier
// to keep in sync across two copies than the simpler carry-over logic
// was.
package indexbuild

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
)

// rrfK is Reciprocal Rank Fusion's rank-damping constant. 60 is the
// standard default from Cormack et al. (2009) — see
// docs/riffle-prior-art-and-positioning.md.
const rrfK = 60

// Indexes bundles the three per-store index handles that always travel
// together when building or carrying over a note. Collapsed into one
// type after AddNote/CarryOverNote's positional parameter list grew a
// third time (note vector, chunk vector, BM25) — the next new recall
// structure adds a field here instead of a fourth parameter everywhere.
type Indexes struct {
	Note  vector.Index
	Chunk vector.Index
	BM25  *bm25.Index
}

// AddNote appends a freshly parsed-and-embedded note, its chunks, and its
// wikilinks to newStore, registering each chunk's vector, the note's
// summary vector, and its body text in the corresponding idx member.
func AddNote(newStore *store.Store, idx Indexes, r walker.NoteResult) {
	var noteVID uint32
	if r.NoteVector != nil {
		noteVID = uint32(idx.Note.Len())
		_ = idx.Note.Add(uint64(noteVID), r.NoteVector)
	}
	newStore.AddNode(store.Node{
		RelPath:    r.RelPath,
		MerkleHash: r.FileHash,
		VectorID:   noteVID,
	})
	noteID := uint32(len(newStore.Nodes) - 1)

	for _, c := range r.Chunks {
		vid := uint32(idx.Chunk.Len())
		_ = idx.Chunk.Add(uint64(vid), c.Vector)
		newStore.AddChunk(store.Chunk{
			NoteID:    noteID,
			Heading:   c.Heading,
			StartByte: uint32(c.StartByte),
			EndByte:   uint32(c.EndByte),
			WordCount: uint32(c.WordCount),
			VectorID:  vid,
		})
	}
	for _, l := range r.WikiLinks {
		newStore.AddWikiLink(store.WikiLink{NoteID: noteID, Target: l.Target, Context: l.Context})
	}
	if idx.BM25 != nil {
		idx.BM25.AddDocument(noteID, r.BodyText)
	}
}

// CarryOverNote copies an unchanged note's record, chunks, wikilinks, and
// BM25 postings from existing into newStore, remapping vector/note IDs
// into the freshly built idx (a full reindex still swaps in fresh
// instances, so old IDs aren't valid in the new ones).
func CarryOverNote(existing *store.Store, relPath string, newStore *store.Store, idx Indexes) {
	oldNode, ok := existing.NodeByPath(relPath)
	if !ok {
		return
	}
	oldNodeIdx, _ := existing.NodeIndexByPath(relPath)

	var noteVID uint32
	if existing.Vector != nil {
		if vec, ok := existing.Vector.Get(uint64(oldNode.VectorID)); ok {
			noteVID = uint32(idx.Note.Len())
			_ = idx.Note.Add(uint64(noteVID), vec)
		}
	}
	newStore.AddNode(store.Node{
		RelPath:    oldNode.RelPath,
		MerkleHash: oldNode.MerkleHash,
		VectorID:   noteVID,
		MTime:      oldNode.MTime,
	})
	noteID := uint32(len(newStore.Nodes) - 1)

	for _, c := range existing.ChunksForNote(uint32(oldNodeIdx)) {
		var vid uint32
		if existing.ChunkVector != nil {
			if vec, ok := existing.ChunkVector.Get(uint64(c.VectorID)); ok {
				vid = uint32(idx.Chunk.Len())
				_ = idx.Chunk.Add(uint64(vid), vec)
			}
		}
		newStore.AddChunk(store.Chunk{
			NoteID:    noteID,
			Heading:   c.Heading,
			StartByte: c.StartByte,
			EndByte:   c.EndByte,
			WordCount: c.WordCount,
			VectorID:  vid,
		})
	}
	for _, l := range existing.WikiLinks {
		if l.NoteID == uint32(oldNodeIdx) {
			newStore.AddWikiLink(store.WikiLink{NoteID: noteID, Target: l.Target, Context: l.Context})
		}
	}
	if idx.BM25 != nil && existing.BM25 != nil {
		idx.BM25.CopyDocument(noteID, existing.BM25, uint32(oldNodeIdx))
	}
}

// ReadChunkText re-reads a chunk's text from its source note file using
// the stored byte offsets — chunk text itself isn't persisted in the
// index, to keep the format lean.
func ReadChunkText(absNotePath string, c store.Chunk) string {
	content, err := os.ReadFile(absNotePath)
	if err != nil || int(c.EndByte) > len(content) || c.StartByte > c.EndByte {
		return ""
	}
	return string(content[c.StartByte:c.EndByte])
}

// EstimateTokens is a coarse heuristic (not a real tokenizer call) so
// callers can make their own budget decisions — see docs/riffle-architecture-v2.md.
func EstimateTokens(text string) int {
	return len(text) / 4
}

// Hit is one query result — the specific chunk that matched, not just
// its parent note's path.
type Hit struct {
	NoteID        uint32
	Path          string
	Score         float32
	RelevantChunk string
	ChunkText     string
	TokenEstimate int
}

// chunkRecallHit is one note's best-scoring chunk from HNSW recall, plus
// the rank that scoring earned it (for RRF) — the score is the real HNSW
// search score, carried through rather than recomputed later.
type chunkRecallHit struct {
	chunk store.Chunk
	score float32
	rank  int
}

// Query embeds queryText, runs BM25 keyword recall and chunk-level HNSW
// semantic recall, fuses both ranked note lists via Reciprocal Rank
// Fusion, and resolves each fused note's most relevant chunk — reusing
// the chunk that won HNSW recall where available, or (for a note that
// only matched via BM25 keyword recall) comparing the query vector
// directly against that note's own chunk vectors, so a keyword-only hit
// still returns real chunk content rather than an empty relevant_chunk.
func Query(s *store.Store, root string, emb embedder.Embedder, queryText string, top int, threshold float64) ([]Hit, error) {
	if s.ChunkVector == nil {
		return nil, fmt.Errorf("index has no chunk vector data")
	}
	vec, err := emb.Embed(queryText)
	if err != nil {
		return nil, err
	}

	candidateK := max(top*4, 20)

	chunkRecall, err := recallByChunk(s, vec, candidateK)
	if err != nil {
		return nil, err
	}
	bm25Rank := recallByBM25(s, queryText, candidateK)

	fused := fuseRRF(chunkRecall, bm25Rank)
	return resolveHits(s, root, vec, fused, chunkRecall, top, threshold), nil
}

// recallByChunk searches the chunk-level HNSW index and max-pools hits up
// to their parent note, keeping each note's single winning chunk, that
// chunk's real HNSW score, and the note's rank in the chunk-recall list.
func recallByChunk(s *store.Store, queryVec []float32, candidateK int) (map[uint32]chunkRecallHit, error) {
	hits, err := s.ChunkVector.Search(queryVec, candidateK)
	if err != nil {
		return nil, err
	}
	chunkByVID := make(map[uint32]store.Chunk, len(s.Chunks))
	for _, c := range s.Chunks {
		chunkByVID[c.VectorID] = c
	}
	recall := make(map[uint32]chunkRecallHit)
	for _, h := range hits {
		chunk, ok := chunkByVID[uint32(h.ID)]
		if !ok || int(chunk.NoteID) >= len(s.Nodes) {
			continue
		}
		if _, seen := recall[chunk.NoteID]; !seen {
			recall[chunk.NoteID] = chunkRecallHit{chunk: chunk, score: h.Score, rank: len(recall) + 1}
		}
	}
	return recall, nil
}

// recallByBM25 returns each matching note's rank in BM25 keyword-search
// order (1-based), or nil if the store has no BM25 index.
func recallByBM25(s *store.Store, queryText string, candidateK int) map[uint32]int {
	if s.BM25 == nil {
		return nil
	}
	rank := make(map[uint32]int)
	for i, r := range s.BM25.Search(queryText, candidateK) {
		rank[r.NoteID] = i + 1
	}
	return rank
}

// fuseRRF combines the chunk-recall and BM25-recall rankings into one
// note ranking via Reciprocal Rank Fusion, returning note IDs sorted by
// fused score descending (ties broken by note ID for determinism).
func fuseRRF(chunkRecall map[uint32]chunkRecallHit, bm25Rank map[uint32]int) []uint32 {
	fused := make(map[uint32]float64, len(chunkRecall)+len(bm25Rank))
	for noteID, hit := range chunkRecall {
		fused[noteID] += 1.0 / float64(rrfK+hit.rank)
	}
	for noteID, rank := range bm25Rank {
		fused[noteID] += 1.0 / float64(rrfK+rank)
	}

	noteIDs := make([]uint32, 0, len(fused))
	for id := range fused {
		noteIDs = append(noteIDs, id)
	}
	sort.Slice(noteIDs, func(i, j int) bool {
		si, sj := fused[noteIDs[i]], fused[noteIDs[j]]
		if si != sj {
			return si > sj
		}
		return noteIDs[i] < noteIDs[j]
	})
	return noteIDs
}

// resolveHits turns a fused note ranking into displayable Hits, resolving
// each note's relevant chunk and applying the similarity threshold —
// but only to notes that actually went through chunk/vector recall.
// threshold's contract is "minimum semantic similarity"; a note that
// only matched via BM25 keyword recall has no semantic-recall score to
// hold to that bar in the first place; a low cosine score between its
// resolved chunk and the query is expected (an exact keyword match like
// a proprietary codename can be semantically distant), and thresholding
// it away would defeat the entire point of the BM25 rescue.
func resolveHits(s *store.Store, root string, queryVec []float32, fusedNoteIDs []uint32, chunkRecall map[uint32]chunkRecallHit, top int, threshold float64) []Hit {
	var hits []Hit
	for _, noteID := range fusedNoteIDs {
		if len(hits) >= top {
			break
		}
		if int(noteID) >= len(s.Nodes) {
			continue
		}

		var chunk store.Chunk
		var score float32
		if rh, ok := chunkRecall[noteID]; ok {
			chunk, score = rh.chunk, rh.score
			if float64(score) < threshold {
				continue
			}
		} else {
			var ok bool
			chunk, score, ok = bestChunkInNote(s, queryVec, noteID)
			if !ok {
				continue
			}
			// No threshold check here — see doc comment above.
		}

		note := s.Nodes[noteID]
		text := ReadChunkText(filepath.Join(root, note.RelPath), chunk)
		hits = append(hits, Hit{
			NoteID:        noteID,
			Path:          note.RelPath,
			Score:         score,
			RelevantChunk: chunk.Heading,
			ChunkText:     text,
			TokenEstimate: EstimateTokens(text),
		})
	}
	return hits
}

// bestChunkInNote compares queryVec directly against one note's own
// (typically few) chunk vectors — used only for a note that matched via
// BM25 but never appeared in chunk-recall's candidate set, so it still
// gets a real chunk resolved rather than an empty relevant_chunk. Scoped
// to one note's chunks, not a corpus-wide re-search.
func bestChunkInNote(s *store.Store, queryVec []float32, noteID uint32) (store.Chunk, float32, bool) {
	var best store.Chunk
	var bestScore float32
	found := false
	for _, c := range s.ChunksForNote(noteID) {
		cv, ok := s.ChunkVector.Get(uint64(c.VectorID))
		if !ok {
			continue
		}
		score := vector.Cosine(queryVec, cv)
		if !found || score > bestScore {
			best, bestScore, found = c, score, true
		}
	}
	return best, bestScore, found
}
