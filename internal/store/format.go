package store

var Magic = [4]byte{0x53, 0x45, 0x4D, 0x41} // "SEMA"

// Version 7 changes no layout. It changes what a Node or Chunk VectorID
// of "no vector" means: NoVectorID (MaxUint32) instead of 0, which
// aliased the real owner of vector 0 (review C4). A v6 file may hold
// aliased IDs that can't be told apart from real ones, so it is refused
// like any other version mismatch and rebuilt by a full walk.
//
// Version 6 adds the graph layer: an Edges section (explicit wikilink,
// semantic k-NN, and IDF-weighted tag edges between notes — see
// internal/indexbuild's graph construction) and a per-note
// CentralityScore field on NodeEntry (PageRank, computed once per
// Reindex over the full graph adjacency). A v1-v5 file cannot be parsed
// by this reader — Open returns ErrUnsupportedVersion, triggering a full
// walk, same as any other version mismatch.
//
// Version 5 adds per-note hygiene metadata to Node: Tags, HasFrontmatter,
// and HygieneFlags (isolated, untagged, no-frontmatter, short,
// broken-link, stub) — informational vault-quality signals, computed at
// index time and never used to block indexing or exclude a note from
// retrieval.
//
// Version 4 added a BM25 keyword index (see internal/bm25) for hybrid
// retrieval alongside chunk-level vector search.
//
// Version 3 pivoted the index from folder-granularity to note/chunk
// granularity: Header.DirCount became NoteCount (one Node per indexed
// note/file, not per directory), and two sections were added — Chunks
// (heading/paragraph-bounded slices of a note, the primary retrieval
// unit) and WikiLinks — plus a second embedded vector index for
// chunk-level embeddings alongside the existing note-level one.
const Version = uint16(7)

type Header struct {
	Magic     [4]byte
	Version   uint16
	Flags     uint16
	RootHash  [32]byte
	NoteCount uint32
	BuildTime int64
}

type NodeEntry struct {
	PathHash   [32]byte
	MerkleHash [32]byte
	PathOffset uint32
	VectorID   uint32
	MTime      int64
	// HygieneBits packs HasFrontmatter and the six HygieneFlags into one
	// bitmask — see hygieneBit* constants in store.go.
	HygieneBits uint16
	// CentralityScore is this note's PageRank centrality, computed once
	// per Reindex over the full graph adjacency (see
	// internal/indexbuild.ComputePageRank).
	CentralityScore float32
}
