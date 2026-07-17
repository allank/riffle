// Package indexbuild holds the note/chunk store-building logic shared
// between internal/indexer.Manager and cmd/index.go's independent
// Reindex-shaped implementation. It was extracted after both grew
// near-identical ~60-line vector-ID remapping logic for carrying
// unchanged notes' chunks over into a freshly built store — small enough
// to tolerate briefly as copy-paste, risky enough (two vector indices,
// ID remapping) to diverge silently if left duplicated.
package indexbuild

import (
	"os"

	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
)

// AddNote appends a freshly parsed-and-embedded note, its chunks, and its
// wikilinks to newStore, registering each chunk's vector in chunkIdx and
// the note's summary vector in noteIdx.
func AddNote(newStore *store.Store, noteIdx, chunkIdx vector.Index, r walker.NoteResult) {
	var noteVID uint32
	if r.NoteVector != nil {
		noteVID = uint32(noteIdx.Len())
		_ = noteIdx.Add(uint64(noteVID), r.NoteVector)
	}
	newStore.AddNode(store.Node{
		RelPath:    r.RelPath,
		MerkleHash: r.FileHash,
		VectorID:   noteVID,
	})
	noteID := uint32(len(newStore.Nodes) - 1)

	for _, c := range r.Chunks {
		vid := uint32(chunkIdx.Len())
		_ = chunkIdx.Add(uint64(vid), c.Vector)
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
}

// CarryOverNote copies an unchanged note's record, chunks, and wikilinks
// from existing into newStore, remapping vector IDs into the freshly
// built noteIdx/chunkIdx (a full reindex still swaps in new vector.Index
// instances, so old vector IDs aren't valid in the new one).
func CarryOverNote(existing *store.Store, relPath string, newStore *store.Store, noteIdx, chunkIdx vector.Index) {
	oldNode, ok := existing.NodeByPath(relPath)
	if !ok {
		return
	}
	oldNodeIdx, _ := existing.NodeIndexByPath(relPath)

	var noteVID uint32
	if existing.Vector != nil {
		if vec, ok := existing.Vector.Get(uint64(oldNode.VectorID)); ok {
			noteVID = uint32(noteIdx.Len())
			_ = noteIdx.Add(uint64(noteVID), vec)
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
				vid = uint32(chunkIdx.Len())
				_ = chunkIdx.Add(uint64(vid), vec)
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
