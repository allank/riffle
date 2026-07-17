package store

var Magic = [4]byte{0x53, 0x45, 0x4D, 0x41} // "SEMA"

// Version 2 adds a persisted Model field (see Store.Model) so a later run
// can detect a model change and force a full reindex instead of mixing
// embeddings from two different models. A v1 file has no Model field and
// cannot be parsed by this reader — Open returns ErrUnsupportedVersion,
// which callers treat the same as a missing index (triggering a full walk).
const Version = uint16(2)

type Header struct {
	Magic     [4]byte
	Version   uint16
	Flags     uint16
	RootHash  [32]byte
	DirCount  uint32
	BuildTime int64
}

type NodeEntry struct {
	PathHash   [32]byte
	MerkleHash [32]byte
	PathOffset uint32
	VectorID   uint32
	MTime      int64
}
