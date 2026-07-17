package indexer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
)

// QueryResult is one hit from a semantic search — the specific chunk
// that matched, not just its parent note's path.
type QueryResult struct {
	Path          string  `json:"path"`
	Score         float32 `json:"score"`
	RelevantChunk string  `json:"relevant_chunk"`
	ChunkText     string  `json:"chunk_text"`
	TokenEstimate int     `json:"token_estimate"`
}

// Status holds index health information returned to callers.
type Status struct {
	Index  string
	Notes  int
	Chunks int
	Size   string
	Stale  int
	Ext    []string
	Model  string
	Built  string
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

	for r := range results {
		if r.Unchanged {
			indexbuild.CarryOverNote(existing, r.RelPath, newStore, noteIdx, chunkIdx)
			continue
		}
		indexbuild.AddNote(newStore, noteIdx, chunkIdx, r)
	}

	for e := range errs {
		return e
	}

	if err := newStore.Save(m.indexPath); err != nil {
		return fmt.Errorf("save index: %w", err)
	}

	m.mu.Lock()
	m.current = newStore
	m.mu.Unlock()

	return nil
}

// Query embeds the query text and returns the top-k nearest chunks above
// threshold, mapped back to their parent note's path.
func (m *Manager) Query(ctx context.Context, q string, top int, threshold float64) ([]QueryResult, error) {
	vec, err := m.emb.Embed(q)
	if err != nil {
		return nil, err
	}

	m.mu.RLock()
	s := m.current
	m.mu.RUnlock()

	if s == nil {
		return nil, fmt.Errorf("no index loaded")
	}
	if s.ChunkVector == nil {
		return nil, fmt.Errorf("index has no chunk vector data")
	}

	hits, err := s.ChunkVector.Search(vec, top)
	if err != nil {
		return nil, err
	}

	chunkByVID := make(map[uint32]store.Chunk, len(s.Chunks))
	for _, c := range s.Chunks {
		chunkByVID[c.VectorID] = c
	}

	var results []QueryResult
	for _, h := range hits {
		if float64(h.Score) < threshold {
			continue
		}
		chunk, ok := chunkByVID[uint32(h.ID)]
		if !ok || int(chunk.NoteID) >= len(s.Nodes) {
			continue
		}
		note := s.Nodes[chunk.NoteID]
		text := indexbuild.ReadChunkText(filepath.Join(m.root, note.RelPath), chunk)
		results = append(results, QueryResult{
			Path:          note.RelPath,
			Score:         h.Score,
			RelevantChunk: chunk.Heading,
			ChunkText:     text,
			TokenEstimate: indexbuild.EstimateTokens(text),
		})
	}
	return results, nil
}

// Status returns a snapshot of the current index statistics. Safe to call concurrently.
func (m *Manager) Status() Status {
	m.mu.RLock()
	s := m.current
	m.mu.RUnlock()

	if s == nil {
		return Status{Index: m.indexPath}
	}

	size := ""
	if info, err := os.Stat(m.indexPath); err == nil {
		mb := float64(info.Size()) / (1024 * 1024)
		size = fmt.Sprintf("%.1fMB", mb)
	}

	built := time.Unix(s.Header.BuildTime, 0).UTC().Format(time.RFC3339)

	return Status{
		Index:  m.indexPath,
		Notes:  int(s.Header.NoteCount),
		Chunks: len(s.Chunks),
		Size:   size,
		Stale:  0,
		Ext:    s.ExtList,
		Model:  s.Model,
		Built:  built,
	}
}
