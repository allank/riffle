package store

var Magic = [4]byte{0x53, 0x45, 0x4D, 0x41} // "SEMA"

// Version 4 adds a BM25 keyword index (see internal/bm25) as a new
// section, for hybrid retrieval alongside the existing chunk-level vector
// search — closing the gap where semantic-only recall misses exact
// proper nouns and idiosyncratic phrases. A v1/v2/v3 file cannot be
// parsed by this reader — Open returns ErrUnsupportedVersion, which
// callers treat the same as a missing index (triggering a full walk).
//
// Version 3 pivoted the index from folder-granularity to note/chunk
// granularity: Header.DirCount became NoteCount (one Node per indexed
// note/file, not per directory), and two sections were added — Chunks
// (heading/paragraph-bounded slices of a note, the primary retrieval
// unit) and WikiLinks — plus a second embedded vector index for
// chunk-level embeddings alongside the existing note-level one.
const Version = uint16(4)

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
}
