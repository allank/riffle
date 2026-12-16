package store

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/vector"
)

// ErrUnsupportedVersion is returned by Open/readFrom when a file's stored
// format version doesn't match the version this build knows how to read.
// Callers treat this the same as a missing index (os.ErrNotExist) — it
// triggers a full reindex rather than a hard failure, since the most
// common cause is an index built by an older or newer Riffle binary
// (including one using a different embedding model, since Version 2 is
// where the Model field was introduced).
var ErrUnsupportedVersion = errors.New("index format version unsupported")

// NoVectorID marks a Node or Chunk with no entry in its vector index.
// Vector IDs are dense from 0, so 0 cannot double as "none": before
// format Version 7 it did, and a vectorless note aliased the real owner
// of vector 0 (review C4).
const NoVectorID = ^uint32(0)

// Node is one indexed note (file) — despite the name, retained from the
// original folder-level design. Since Version 3, RelPath is a note's
// path, not a directory's; MerkleHash is a per-file hash (see
// merkle.FileHash), not a directory hash.
type Node struct {
	RelPath    string
	MerkleHash [32]byte
	// VectorID is the note's ID in the note-level vector index, or
	// NoVectorID when the note has no summary vector (an empty or
	// frontmatter-only note).
	VectorID uint32
	MTime    int64
	// Tags and HasFrontmatter come from the note's YAML frontmatter block
	// (see internal/parser.Note) — used for the untagged/no-frontmatter
	// hygiene signals, and (Tags) reserved for Phase 2's tag-edge graph.
	Tags           []string
	HasFrontmatter bool
	// Hygiene is informational vault-quality metadata, computed at index
	// time. Never used to block indexing or exclude a note from
	// retrieval — see docs/riffle-architecture-v2.md's Content Hygiene
	// Framework.
	Hygiene HygieneFlags
	// CentralityScore is this note's PageRank centrality, computed once
	// per Reindex over the full graph adjacency (see
	// internal/indexbuild.ComputePageRank). Not yet applied at query
	// time — see ADR-0004 for how a future query-time boost should
	// combine it with the RRF score (additive, never multiplicative).
	CentralityScore float32
}

// HygieneFlags are per-note, informational vault-quality signals.
type HygieneFlags struct {
	// Isolated: no inbound or outbound wikilinks (unreachable by graph
	// traversal in Phase 2; still findable via BM25/vector search).
	Isolated bool
	// Untagged: no frontmatter tags.
	Untagged bool
	// NoFrontmatter: no frontmatter block at all.
	NoFrontmatter bool
	// Short: note body under 100 words.
	Short bool
	// BrokenLink: at least one wikilink target doesn't resolve to any
	// known note in the vault (matched by filename, per Obsidian
	// convention — see resolveWikilinkTargets).
	BrokenLink bool
	// Stub: no outbound wikilinks and under 200 words — likely
	// incomplete.
	Stub bool
}

const (
	hygieneBitHasFrontmatter uint16 = 1 << iota
	hygieneBitIsolated
	hygieneBitUntagged
	hygieneBitNoFrontmatter
	hygieneBitShort
	hygieneBitBrokenLink
	hygieneBitStub
)

func packHygiene(hasFrontmatter bool, h HygieneFlags) uint16 {
	var bits uint16
	setBit := func(cond bool, bit uint16) {
		if cond {
			bits |= bit
		}
	}
	setBit(hasFrontmatter, hygieneBitHasFrontmatter)
	setBit(h.Isolated, hygieneBitIsolated)
	setBit(h.Untagged, hygieneBitUntagged)
	setBit(h.NoFrontmatter, hygieneBitNoFrontmatter)
	setBit(h.Short, hygieneBitShort)
	setBit(h.BrokenLink, hygieneBitBrokenLink)
	setBit(h.Stub, hygieneBitStub)
	return bits
}

func unpackHygiene(bits uint16) (hasFrontmatter bool, h HygieneFlags) {
	hasFrontmatter = bits&hygieneBitHasFrontmatter != 0
	h.Isolated = bits&hygieneBitIsolated != 0
	h.Untagged = bits&hygieneBitUntagged != 0
	h.NoFrontmatter = bits&hygieneBitNoFrontmatter != 0
	h.Short = bits&hygieneBitShort != 0
	h.BrokenLink = bits&hygieneBitBrokenLink != 0
	h.Stub = bits&hygieneBitStub != 0
	return hasFrontmatter, h
}

// Chunk is one heading/paragraph-bounded slice of a note's body — the
// primary retrieval unit (see internal/parser.Chunk, which this mirrors
// for persistence). Text itself isn't stored; StartByte/EndByte let a
// caller re-read the exact chunk text from the note file on disk.
type Chunk struct {
	NoteID    uint32
	Heading   string
	StartByte uint32
	EndByte   uint32
	WordCount uint32
	VectorID  uint32
}

// WikiLink is a [[target]] reference extracted from a note, retained for
// Phase 2's graph layer to consume — not yet turned into a graph edge.
type WikiLink struct {
	NoteID  uint32
	Target  string
	Context string
}

// EdgeType identifies how a graph Edge was derived.
type EdgeType uint8

const (
	// EdgeExplicit edges come from a resolved wikilink — weight 1.0,
	// Context is the link's surrounding sentence.
	EdgeExplicit EdgeType = iota
	// EdgeSemantic edges come from a k-NN query against the note-level
	// vector index (see ADR-0003) — weight is the cosine similarity,
	// Context is empty (no textual context to carry).
	EdgeSemantic
	// EdgeTag edges come from a shared frontmatter tag, IDF-weighted so
	// rare tags approach weight 1.0 and common tags are penalized toward
	// 0 — Context is the shared tag that produced the edge.
	EdgeTag
)

// String returns t's lowercase name ("explicit", "semantic", "tag"), the
// same spelling ParseEdgeType accepts back — used for CLI/MCP edge-type
// filters and for annotating traversal output (see
// internal/indexbuild.Subgraph).
func (t EdgeType) String() string {
	switch t {
	case EdgeExplicit:
		return "explicit"
	case EdgeSemantic:
		return "semantic"
	case EdgeTag:
		return "tag"
	default:
		return "unknown"
	}
}

// ParseEdgeType parses a case-insensitive edge-type name back into its
// EdgeType constant, the inverse of String. Used by callers that filter
// graph traversal to a subset of edge types (e.g. the `riffle graph
// --edge-types` flag).
func ParseEdgeType(s string) (EdgeType, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "explicit":
		return EdgeExplicit, true
	case "semantic":
		return EdgeSemantic, true
	case "tag":
		return EdgeTag, true
	default:
		return 0, false
	}
}

// Edge is one directed graph edge between two notes, discovered at index
// time — see docs/riffle-architecture-v2.md's graph construction step.
// SourceID/TargetID are indexes into Nodes, like Chunk.NoteID /
// WikiLink.NoteID.
type Edge struct {
	SourceID uint32
	TargetID uint32
	Type     EdgeType
	Weight   float32
	Context  string
}

type Store struct {
	Header  Header
	ExtList []string
	// Model identifies the embedding model that produced this index's
	// vectors (see embedder.ModelName). Compared against the running
	// binary's model on load to detect a model change.
	Model string
	Nodes []Node
	// Chunks and WikiLinks are keyed to Nodes by index (Chunk.NoteID /
	// WikiLink.NoteID is an index into Nodes).
	Chunks    []Chunk
	WikiLinks []WikiLink
	// Edges holds the graph layer's directed edges (explicit, semantic,
	// tag) — see internal/indexbuild's graph construction.
	Edges []Edge
	// Vector holds one embedding per note (title + first paragraph + tag
	// list) — used for aggregation and, in Phase 2, as the seed for
	// semantic k-NN graph edges. ChunkVector holds one embedding per
	// Chunk — the primary retrieval index.
	Vector      vector.Index
	ChunkVector vector.Index
	// BM25 is the keyword recall index — runs per note, not per chunk.
	// Fused with ChunkVector search results via Reciprocal Rank Fusion at
	// query time. See ADR-0001 (no SQLite/FTS5).
	BM25    *bm25.Index
	root    string
	pathMap map[string]int
}

func New(root string, exts []string) *Store {
	return &Store{
		Header: Header{
			Magic:   Magic,
			Version: Version,
		},
		ExtList: exts,
		root:    root,
		pathMap: make(map[string]int),
	}
}

func (s *Store) AddNode(n Node) {
	s.Nodes = append(s.Nodes, n)
	s.Header.NoteCount = uint32(len(s.Nodes))
	if s.pathMap == nil {
		s.pathMap = make(map[string]int)
	}
	s.pathMap[n.RelPath] = len(s.Nodes) - 1
}

// AddChunk appends a chunk record and returns its index, which callers
// use as the chunk's vector ID when adding its embedding to ChunkVector.
func (s *Store) AddChunk(c Chunk) int {
	s.Chunks = append(s.Chunks, c)
	return len(s.Chunks) - 1
}

func (s *Store) AddWikiLink(l WikiLink) {
	s.WikiLinks = append(s.WikiLinks, l)
}

func (s *Store) AddEdge(e Edge) {
	s.Edges = append(s.Edges, e)
}

// ChunksForNote returns every chunk belonging to the note at nodeIdx, in
// document order.
func (s *Store) ChunksForNote(nodeIdx uint32) []Chunk {
	var out []Chunk
	for _, c := range s.Chunks {
		if c.NoteID == nodeIdx {
			out = append(out, c)
		}
	}
	return out
}

func (s *Store) SetRootHash(h [32]byte) { s.Header.RootHash = h }

func (s *Store) SetModel(name string) { s.Model = name }

// ModelMismatch reports whether this store's vectors were produced by a
// different embedding model than currentModel. Callers use this to decide
// whether an existing index is safe to build on incrementally, or query
// against at all — see ADR-0002.
func (s *Store) ModelMismatch(currentModel string) bool {
	return s != nil && s.Model != currentModel
}

func (s *Store) NodeByPath(relPath string) (Node, bool) {
	if s.pathMap == nil {
		return Node{}, false
	}
	idx, ok := s.pathMap[relPath]
	if !ok {
		return Node{}, false
	}
	return s.Nodes[idx], true
}

// NodeIndexByPath returns a note's index into Nodes (its "note ID" for
// Chunk.NoteID / WikiLink.NoteID purposes).
func (s *Store) NodeIndexByPath(relPath string) (int, bool) {
	if s.pathMap == nil {
		return 0, false
	}
	idx, ok := s.pathMap[relPath]
	return idx, ok
}

// Save writes the store atomically to path (writes to path+".tmp", then renames).
func (s *Store) Save(path string) error {
	s.Header.BuildTime = time.Now().Unix()
	s.Header.NoteCount = uint32(len(s.Nodes))

	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	defer func() { os.Remove(tmp) }()

	if err := s.writeTo(f); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Store) writeTo(w io.Writer) error {
	if err := binary.Write(w, binary.LittleEndian, s.Header); err != nil {
		return fmt.Errorf("write header: %w", err)
	}
	if err := binary.Write(w, binary.LittleEndian, uint8(len(s.ExtList))); err != nil {
		return err
	}
	for _, e := range s.ExtList {
		b := []byte(e)
		if err := binary.Write(w, binary.LittleEndian, uint16(len(b))); err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	modelBytes := []byte(s.Model)
	if err := binary.Write(w, binary.LittleEndian, uint16(len(modelBytes))); err != nil {
		return err
	}
	if _, err := w.Write(modelBytes); err != nil {
		return err
	}
	for _, n := range s.Nodes {
		ph := sha256.Sum256([]byte(n.RelPath))
		entry := NodeEntry{
			PathHash:        ph,
			MerkleHash:      n.MerkleHash,
			VectorID:        n.VectorID,
			MTime:           n.MTime,
			PathOffset:      uint32(len(n.RelPath)),
			HygieneBits:     packHygiene(n.HasFrontmatter, n.Hygiene),
			CentralityScore: n.CentralityScore,
		}
		if err := binary.Write(w, binary.LittleEndian, entry); err != nil {
			return fmt.Errorf("write node: %w", err)
		}
		if _, err := w.Write([]byte(n.RelPath)); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, uint8(len(n.Tags))); err != nil {
			return err
		}
		for _, tag := range n.Tags {
			if err := writeString(w, tag); err != nil {
				return err
			}
		}
	}
	if err := writeChunks(w, s.Chunks); err != nil {
		return err
	}
	if err := writeWikiLinks(w, s.WikiLinks); err != nil {
		return err
	}
	if err := writeEdges(w, s.Edges); err != nil {
		return err
	}
	if s.Vector != nil {
		if err := s.Vector.Save(w); err != nil {
			return fmt.Errorf("save note vector index: %w", err)
		}
	}
	if s.ChunkVector != nil {
		if err := s.ChunkVector.Save(w); err != nil {
			return fmt.Errorf("save chunk vector index: %w", err)
		}
	}
	// Unlike Vector/ChunkVector (whose presence in the byte stream is
	// controlled by whether the caller supplied a destination Index to
	// Open), BM25 is always loaded unconditionally on read — so it must
	// always be written, even if empty, to keep the two sides in sync.
	bm25Idx := s.BM25
	if bm25Idx == nil {
		bm25Idx = bm25.New()
	}
	if err := bm25Idx.Save(w); err != nil {
		return fmt.Errorf("save bm25 index: %w", err)
	}
	return nil
}

func writeChunks(w io.Writer, chunks []Chunk) error {
	if err := binary.Write(w, binary.LittleEndian, uint32(len(chunks))); err != nil {
		return err
	}
	for _, c := range chunks {
		fixed := struct {
			NoteID    uint32
			StartByte uint32
			EndByte   uint32
			WordCount uint32
			VectorID  uint32
		}{c.NoteID, c.StartByte, c.EndByte, c.WordCount, c.VectorID}
		if err := binary.Write(w, binary.LittleEndian, fixed); err != nil {
			return fmt.Errorf("write chunk: %w", err)
		}
		if err := writeString(w, c.Heading); err != nil {
			return err
		}
	}
	return nil
}

func readChunks(r io.Reader) ([]Chunk, error) {
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return nil, err
	}
	chunks := make([]Chunk, n)
	for i := range chunks {
		var fixed struct {
			NoteID    uint32
			StartByte uint32
			EndByte   uint32
			WordCount uint32
			VectorID  uint32
		}
		if err := binary.Read(r, binary.LittleEndian, &fixed); err != nil {
			return nil, fmt.Errorf("read chunk %d: %w", i, err)
		}
		heading, err := readString(r)
		if err != nil {
			return nil, err
		}
		chunks[i] = Chunk{
			NoteID:    fixed.NoteID,
			Heading:   heading,
			StartByte: fixed.StartByte,
			EndByte:   fixed.EndByte,
			WordCount: fixed.WordCount,
			VectorID:  fixed.VectorID,
		}
	}
	return chunks, nil
}

func writeEdges(w io.Writer, edges []Edge) error {
	if err := binary.Write(w, binary.LittleEndian, uint32(len(edges))); err != nil {
		return err
	}
	for _, e := range edges {
		fixed := struct {
			SourceID uint32
			TargetID uint32
			Type     uint8
			Weight   float32
		}{e.SourceID, e.TargetID, uint8(e.Type), e.Weight}
		if err := binary.Write(w, binary.LittleEndian, fixed); err != nil {
			return fmt.Errorf("write edge: %w", err)
		}
		if err := writeString(w, e.Context); err != nil {
			return err
		}
	}
	return nil
}

func readEdges(r io.Reader) ([]Edge, error) {
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return nil, err
	}
	edges := make([]Edge, n)
	for i := range edges {
		var fixed struct {
			SourceID uint32
			TargetID uint32
			Type     uint8
			Weight   float32
		}
		if err := binary.Read(r, binary.LittleEndian, &fixed); err != nil {
			return nil, fmt.Errorf("read edge %d: %w", i, err)
		}
		context, err := readString(r)
		if err != nil {
			return nil, err
		}
		edges[i] = Edge{
			SourceID: fixed.SourceID,
			TargetID: fixed.TargetID,
			Type:     EdgeType(fixed.Type),
			Weight:   fixed.Weight,
			Context:  context,
		}
	}
	return edges, nil
}

func writeWikiLinks(w io.Writer, links []WikiLink) error {
	if err := binary.Write(w, binary.LittleEndian, uint32(len(links))); err != nil {
		return err
	}
	for _, l := range links {
		if err := binary.Write(w, binary.LittleEndian, l.NoteID); err != nil {
			return err
		}
		if err := writeString(w, l.Target); err != nil {
			return err
		}
		if err := writeString(w, l.Context); err != nil {
			return err
		}
	}
	return nil
}

func readWikiLinks(r io.Reader) ([]WikiLink, error) {
	var n uint32
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return nil, err
	}
	links := make([]WikiLink, n)
	for i := range links {
		var noteID uint32
		if err := binary.Read(r, binary.LittleEndian, &noteID); err != nil {
			return nil, fmt.Errorf("read wikilink %d: %w", i, err)
		}
		target, err := readString(r)
		if err != nil {
			return nil, err
		}
		context, err := readString(r)
		if err != nil {
			return nil, err
		}
		links[i] = WikiLink{NoteID: noteID, Target: target, Context: context}
	}
	return links, nil
}

// writeString/readString use the same uint16-length-prefixed framing as
// ExtList/Model, factored out once a third and fourth call site needed it.
func writeString(w io.Writer, s string) error {
	b := []byte(s)
	if err := binary.Write(w, binary.LittleEndian, uint16(len(b))); err != nil {
		return err
	}
	_, err := w.Write(b)
	return err
}

func readString(r io.Reader) (string, error) {
	var l uint16
	if err := binary.Read(r, binary.LittleEndian, &l); err != nil {
		return "", err
	}
	buf := make([]byte, l)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

// Open reads an index file. Pass pre-constructed vector.Index instances
// to load the note-level and chunk-level embeddings into.
func Open(path string, noteIdx, chunkIdx vector.Index) (*Store, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readFrom(f, noteIdx, chunkIdx)
}

func readFrom(r io.Reader, noteIdx, chunkIdx vector.Index) (*Store, error) {
	s := &Store{
		pathMap: make(map[string]int),
	}
	if err := binary.Read(r, binary.LittleEndian, &s.Header); err != nil {
		return nil, fmt.Errorf("read header: %w", err)
	}
	if s.Header.Magic != Magic {
		return nil, fmt.Errorf("invalid magic bytes")
	}
	if s.Header.Version != Version {
		return nil, fmt.Errorf("%w: file is version %d, this build reads version %d", ErrUnsupportedVersion, s.Header.Version, Version)
	}
	var extCount uint8
	if err := binary.Read(r, binary.LittleEndian, &extCount); err != nil {
		return nil, err
	}
	s.ExtList = make([]string, extCount)
	for i := range s.ExtList {
		v, err := readString(r)
		if err != nil {
			return nil, err
		}
		s.ExtList[i] = v
	}
	model, err := readString(r)
	if err != nil {
		return nil, err
	}
	s.Model = model
	s.Nodes = make([]Node, s.Header.NoteCount)
	for i := range s.Nodes {
		var entry NodeEntry
		if err := binary.Read(r, binary.LittleEndian, &entry); err != nil {
			return nil, fmt.Errorf("read node %d: %w", i, err)
		}
		pathBytes := make([]byte, entry.PathOffset)
		if _, err := io.ReadFull(r, pathBytes); err != nil {
			return nil, err
		}
		var tagCount uint8
		if err := binary.Read(r, binary.LittleEndian, &tagCount); err != nil {
			return nil, err
		}
		tags := make([]string, tagCount)
		for t := range tags {
			tag, err := readString(r)
			if err != nil {
				return nil, err
			}
			tags[t] = tag
		}
		hasFrontmatter, hygiene := unpackHygiene(entry.HygieneBits)
		s.Nodes[i] = Node{
			RelPath:         string(pathBytes),
			MerkleHash:      entry.MerkleHash,
			VectorID:        entry.VectorID,
			MTime:           entry.MTime,
			Tags:            tags,
			HasFrontmatter:  hasFrontmatter,
			Hygiene:         hygiene,
			CentralityScore: entry.CentralityScore,
		}
		s.pathMap[s.Nodes[i].RelPath] = i
	}
	chunks, err := readChunks(r)
	if err != nil {
		return nil, fmt.Errorf("read chunks: %w", err)
	}
	s.Chunks = chunks
	links, err := readWikiLinks(r)
	if err != nil {
		return nil, fmt.Errorf("read wikilinks: %w", err)
	}
	s.WikiLinks = links
	edges, err := readEdges(r)
	if err != nil {
		return nil, fmt.Errorf("read edges: %w", err)
	}
	s.Edges = edges
	if noteIdx != nil {
		if err := noteIdx.Load(r); err != nil {
			return nil, fmt.Errorf("load note vector index: %w", err)
		}
		s.Vector = noteIdx
	}
	if chunkIdx != nil {
		if err := chunkIdx.Load(r); err != nil {
			return nil, fmt.Errorf("load chunk vector index: %w", err)
		}
		s.ChunkVector = chunkIdx
	}
	bm25Idx := bm25.New()
	if err := bm25Idx.Load(r); err != nil {
		return nil, fmt.Errorf("load bm25 index: %w", err)
	}
	s.BM25 = bm25Idx
	return s, nil
}
