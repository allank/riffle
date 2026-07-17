package store

var Magic = [4]byte{0x53, 0x45, 0x4D, 0x41} // "SEMA"

// Version 3 pivots the index from folder-granularity to note/chunk
// granularity: Header.DirCount becomes NoteCount (one Node per indexed
// note/file, not per directory), and two new sections are added — Chunks
// (heading/paragraph-bounded slices of a note, the primary retrieval
// unit) and WikiLinks — plus a second embedded vector index for
// chunk-level embeddings alongside the existing note-level one. A v1/v2
// file cannot be parsed by this reader — Open returns
// ErrUnsupportedVersion, which callers treat the same as a missing index
// (triggering a full walk).
const Version = uint16(3)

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
