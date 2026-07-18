package store_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/merkle"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRoundtrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")

	noteIdx, err := vector.New(4, 5)
	require.NoError(t, err)
	require.NoError(t, noteIdx.Add(0, []float32{1, 0, 0, 0}))
	require.NoError(t, noteIdx.Add(1, []float32{0, 1, 0, 0}))

	mtime := time.Unix(1000, 0)
	h1 := merkle.FileHash("a.md", mtime, 100)
	h2 := merkle.FileHash("b.md", mtime, 200)

	s := store.New("/tmp/root", []string{".md"})
	s.SetModel("bge-small-en-v1.5")
	s.AddNode(store.Node{
		RelPath:        "security/oauth2/token.md",
		MerkleHash:     h1,
		VectorID:       0,
		MTime:          mtime.Unix(),
		Tags:           []string{"security", "oauth"},
		HasFrontmatter: true,
		Hygiene: store.HygieneFlags{
			BrokenLink: true,
			Short:      true,
		},
	})
	s.AddNode(store.Node{
		RelPath:    "projects/auth/readme.md",
		MerkleHash: h2,
		VectorID:   1,
		MTime:      mtime.Unix(),
		Hygiene: store.HygieneFlags{
			Isolated:      true,
			Untagged:      true,
			NoFrontmatter: true,
			Stub:          true,
		},
	})
	s.SetRootHash([32]byte{0xAB})
	s.Vector = noteIdx

	chunkIdx, err := vector.New(4, 5)
	require.NoError(t, err)
	require.NoError(t, chunkIdx.Add(0, []float32{1, 1, 0, 0}))
	require.NoError(t, chunkIdx.Add(1, []float32{0, 0, 1, 1}))
	s.ChunkVector = chunkIdx

	s.AddChunk(store.Chunk{
		NoteID:    0,
		Heading:   "Token Refresh",
		StartByte: 10,
		EndByte:   120,
		WordCount: 55,
		VectorID:  0,
	})
	s.AddChunk(store.Chunk{
		NoteID:    0,
		Heading:   "PKCE Flow",
		StartByte: 121,
		EndByte:   300,
		WordCount: 80,
		VectorID:  1,
	})
	s.AddWikiLink(store.WikiLink{
		NoteID:  0,
		Target:  "PKCE Flow",
		Context: "See PKCE Flow for the recommended pattern.",
	})

	bmIdx := bm25.New()
	bmIdx.AddDocument(0, "OAuth 2.0 token refresh and PKCE flows for single page applications")
	bmIdx.AddDocument(1, "Authentication service readme")
	s.BM25 = bmIdx

	s.AddEdge(store.Edge{
		SourceID: 0,
		TargetID: 1,
		Type:     store.EdgeExplicit,
		Weight:   1.0,
		Context:  "See PKCE Flow for the recommended pattern.",
	})
	s.AddEdge(store.Edge{
		SourceID: 1,
		TargetID: 0,
		Type:     store.EdgeSemantic,
		Weight:   0.82,
	})
	s.Nodes[0].CentralityScore = 0.6
	s.Nodes[1].CentralityScore = 0.1

	require.NoError(t, s.Save(path))

	loadedNoteIdx := vector.NewFlat(4)
	loadedChunkIdx := vector.NewFlat(4)
	loaded, err := store.Open(path, loadedNoteIdx, loadedChunkIdx)
	require.NoError(t, err)
	assert.Equal(t, uint32(2), loaded.Header.NoteCount)
	assert.Equal(t, []string{".md"}, loaded.ExtList)
	assert.Equal(t, "bge-small-en-v1.5", loaded.Model)
	assert.Equal(t, "security/oauth2/token.md", loaded.Nodes[0].RelPath)
	assert.Equal(t, "projects/auth/readme.md", loaded.Nodes[1].RelPath)
	assert.Equal(t, [32]byte{0xAB}, loaded.Header.RootHash)

	assert.ElementsMatch(t, []string{"security", "oauth"}, loaded.Nodes[0].Tags)
	assert.True(t, loaded.Nodes[0].HasFrontmatter)
	assert.Equal(t, store.HygieneFlags{BrokenLink: true, Short: true}, loaded.Nodes[0].Hygiene)

	assert.Empty(t, loaded.Nodes[1].Tags)
	assert.False(t, loaded.Nodes[1].HasFrontmatter)
	assert.Equal(t, store.HygieneFlags{Isolated: true, Untagged: true, NoFrontmatter: true, Stub: true}, loaded.Nodes[1].Hygiene)

	require.Len(t, loaded.Chunks, 2)
	assert.Equal(t, uint32(0), loaded.Chunks[0].NoteID)
	assert.Equal(t, "Token Refresh", loaded.Chunks[0].Heading)
	assert.Equal(t, uint32(10), loaded.Chunks[0].StartByte)
	assert.Equal(t, uint32(120), loaded.Chunks[0].EndByte)
	assert.Equal(t, uint32(55), loaded.Chunks[0].WordCount)
	assert.Equal(t, "PKCE Flow", loaded.Chunks[1].Heading)

	notesForZero := loaded.ChunksForNote(0)
	assert.Len(t, notesForZero, 2)

	require.Len(t, loaded.WikiLinks, 1)
	assert.Equal(t, "PKCE Flow", loaded.WikiLinks[0].Target)
	assert.Contains(t, loaded.WikiLinks[0].Context, "recommended pattern")

	chunkVec, ok := loaded.ChunkVector.Get(0)
	require.True(t, ok)
	assert.Equal(t, []float32{1, 1, 0, 0}, chunkVec)

	require.NotNil(t, loaded.BM25)
	assert.Equal(t, 2, loaded.BM25.Len())
	bmResults := loaded.BM25.Search("PKCE", 5)
	require.Len(t, bmResults, 1)
	assert.Equal(t, uint32(0), bmResults[0].NoteID)

	require.Len(t, loaded.Edges, 2)
	assert.Equal(t, store.Edge{SourceID: 0, TargetID: 1, Type: store.EdgeExplicit, Weight: 1.0, Context: "See PKCE Flow for the recommended pattern."}, loaded.Edges[0])
	assert.Equal(t, store.Edge{SourceID: 1, TargetID: 0, Type: store.EdgeSemantic, Weight: 0.82}, loaded.Edges[1])

	assert.InDelta(t, 0.6, loaded.Nodes[0].CentralityScore, 0.0001)
	assert.InDelta(t, 0.1, loaded.Nodes[1].CentralityScore, 0.0001)
}

func TestOpenRejectsUnsupportedVersion(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")

	s := store.New("/tmp/root", []string{".md"})
	s.SetModel("bge-small-en-v1.5")
	idx, err := vector.New(4, 5)
	require.NoError(t, err)
	s.Vector = idx
	s.ChunkVector, err = vector.New(4, 5)
	require.NoError(t, err)
	require.NoError(t, s.Save(path))

	// Corrupt the on-disk version field (bytes 4-5, right after the 4-byte
	// magic) to simulate a file written by an older/newer build.
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	raw[4] = 0xFF
	raw[5] = 0xFF
	require.NoError(t, os.WriteFile(path, raw, 0644))

	_, err = store.Open(path, vector.NewFlat(4), vector.NewFlat(4))
	require.Error(t, err)
	assert.ErrorIs(t, err, store.ErrUnsupportedVersion)
}

func TestAtomicWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.bin")
	s := store.New("/tmp/root", []string{".md"})
	idx, _ := vector.New(4, 5)
	s.Vector = idx
	require.NoError(t, s.Save(path))
	// No .tmp file should remain
	_, err := os.Stat(path + ".tmp")
	assert.True(t, os.IsNotExist(err), "tmp file must be cleaned up after atomic rename")
}
