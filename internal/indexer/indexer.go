package indexer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
)

// QueryResult is one hit from a query. It is the CLI's result type, so
// `riffle query` and the riffle_query MCP tool share one vocabulary
// (ADR-0005).
type QueryResult = output.QueryResult

// ReachedViaStep is one hop in a QueryResult's ReachedVia path.
type ReachedViaStep = output.ReachedViaStep

// Status holds index health information returned to callers.
type Status struct {
	Index   string
	Notes   int
	Chunks  int
	SizeMB  float64
	Stale   int
	Ext     []string
	Model   string
	Built   string
	Hygiene indexbuild.HygieneCounts
}

// Options holds optional walker settings for the Manager.
type Options struct {
	Excludes []string
	MaxDepth int
}

// Manager holds the in-memory index and coordinates reads and writes via RWMutex.
type Manager struct {
	mu        sync.RWMutex
	current   *store.Store
	root      string
	indexPath string
	emb       embedder.Embedder
	excludes  []string
	maxDepth  int
}

// New creates a Manager for the vault at root. Call Load or Reindex before querying.
func New(root string, emb embedder.Embedder, opts ...Options) *Manager {
	m := &Manager{
		root:      root,
		indexPath: filepath.Join(root, ".riffle", "index.bin"),
		emb:       emb,
	}
	if len(opts) > 0 {
		m.excludes = opts[0].Excludes
		m.maxDepth = opts[0].MaxDepth
	}
	return m
}

// Load reads the existing index from disk into memory.
// Returns an error (wrapping os.ErrNotExist) if no index file exists.
func (m *Manager) Load() error {
	noteIdx, err := vector.New(384, 5000)
	if err != nil {
		return err
	}
	chunkIdx, err := vector.New(384, 5000)
	if err != nil {
		return err
	}
	s, err := store.Open(m.indexPath, noteIdx, chunkIdx)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.current = s
	m.mu.Unlock()
	return nil
}

// Reindex walks the vault and builds a new in-memory index, swapping it in under
// a write lock. When full is true, the existing store is ignored and everything
// is re-embedded from scratch.
func (m *Manager) Reindex(ctx context.Context, full bool) error {
	m.mu.RLock()
	existing := m.current
	if full {
		existing = nil
	}
	// An index built with a different embedding model has vectors that
	// aren't comparable to what the current model would produce. Treat it
	// the same as no existing index — this forces every note to be seen
	// as dirty (IsNoteUnchanged below has nothing to compare against),
	// i.e. a full re-embed, without erroring or requiring the caller to
	// know to pass --full.
	if existing.ModelMismatch(embedder.ModelName) {
		existing = nil
	}
	var exts []string
	if existing != nil {
		exts = existing.ExtList
	} else {
		exts = []string{".md"}
	}
	m.mu.RUnlock()

	if err := os.MkdirAll(filepath.Join(m.root, ".riffle"), 0755); err != nil {
		return err
	}

	newStore := store.New(m.root, exts)
	newStore.SetModel(embedder.ModelName)
	noteIdx, err := vector.New(384, 1000)
	if err != nil {
		return err
	}
	chunkIdx, err := vector.New(384, 1000)
	if err != nil {
		return err
	}
	newStore.Vector = noteIdx
	newStore.ChunkVector = chunkIdx
	bm25Idx := bm25.New()
	newStore.BM25 = bm25Idx
	idx := indexbuild.Indexes{Note: noteIdx, Chunk: chunkIdx, BM25: bm25Idx}

	wCfg := walker.Config{
		Root:        m.root,
		Extensions:  exts,
		Excludes:    m.excludes,
		MaxDepth:    m.maxDepth,
		Concurrency: runtime.NumCPU(),
		IsNoteUnchanged: func(relNotePath string, fileHash [32]byte) bool {
			if existing == nil {
				return false
			}
			node, ok := existing.NodeByPath(relNotePath)
			return ok && node.MerkleHash == fileHash
		},
	}
	w := walker.New(wCfg, m.emb)

	results, errs := w.Walk(ctx)

	var dirtyNoteIDs []uint32
	for r := range results {
		if r.Unchanged {
			indexbuild.CarryOverNote(existing, r.RelPath, newStore, idx)
			continue
		}
		dirtyNoteIDs = append(dirtyNoteIDs, indexbuild.AddNote(newStore, idx, r))
	}

	for e := range errs {
		return e
	}

	indexbuild.ComputeCrossNoteHygiene(newStore)
	if err := indexbuild.BuildGraph(newStore, existing, dirtyNoteIDs); err != nil {
		return fmt.Errorf("build graph: %w", err)
	}
	indexbuild.ComputePageRank(newStore)

	if err := newStore.Save(m.indexPath); err != nil {
		return fmt.Errorf("save index: %w", err)
	}

	m.mu.Lock()
	m.current = newStore
	m.mu.Unlock()

	return nil
}

// Query embeds the query text, fuses BM25 keyword recall with chunk-level
// HNSW semantic recall via Reciprocal Rank Fusion, and returns the top-k
// results above threshold, each carrying its matching chunk.
func (m *Manager) Query(ctx context.Context, q string, top int, threshold float64) ([]QueryResult, error) {
	m.mu.RLock()
	s := m.current
	m.mu.RUnlock()

	if s == nil {
		return nil, fmt.Errorf("no index loaded")
	}

	hits, err := indexbuild.Query(s, m.root, m.emb, q, top, threshold)
	if err != nil {
		return nil, err
	}

	results := make([]QueryResult, 0, len(hits))
	for _, h := range hits {
		results = append(results, QueryResult{
			Path:            h.Path,
			Score:           h.Score,
			RelevantChunk:   h.RelevantChunk,
			ChunkText:       h.ChunkText,
			TokenEstimate:   h.TokenEstimate,
			CentralityScore: h.CentralityScore,
			ReachedVia:      output.ReachedViaFromIndexbuild(h.ReachedVia),
		})
	}
	return results, nil
}

// Graph returns the note at seedPath plus its neighbors out to depth
// hops, filtered to edgeTypes — see indexbuild.Subgraph, which this
// simply calls under the read lock. Shared by the `riffle graph` CLI
// command and the riffle_graph MCP tool, no independent traversal logic
// in either.
func (m *Manager) Graph(seedPath string, depth int, edgeTypes []string) (indexbuild.SubgraphResult, error) {
	m.mu.RLock()
	s := m.current
	m.mu.RUnlock()

	if s == nil {
		return indexbuild.SubgraphResult{}, fmt.Errorf("no index loaded")
	}
	return indexbuild.Subgraph(s, seedPath, depth, edgeTypes)
}

// Status returns a snapshot of the current index statistics. Safe to call concurrently.
func (m *Manager) Status() Status {
	m.mu.RLock()
	s := m.current
	m.mu.RUnlock()

	if s == nil {
		return Status{Index: m.indexPath}
	}

	var sizeMB float64
	if info, err := os.Stat(m.indexPath); err == nil {
		sizeMB = float64(info.Size()) / (1024 * 1024)
	}

	built := time.Unix(s.Header.BuildTime, 0).UTC().Format(time.RFC3339)

	return Status{
		Index:   m.indexPath,
		Notes:   int(s.Header.NoteCount),
		Chunks:  len(s.Chunks),
		SizeMB:  sizeMB,
		Stale:   0,
		Ext:     s.ExtList,
		Model:   s.Model,
		Built:   built,
		Hygiene: indexbuild.SummarizeHygiene(s),
	}
}
