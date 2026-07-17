package indexer_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/indexer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockEmbedder returns a deterministic 384-dim vector derived from the text hash.
type mockEmbedder struct{}

func (m *mockEmbedder) Embed(text string) ([]float32, error) {
	h := sha256.Sum256([]byte(text))
	v := make([]float32, 384)
	for i := range v {
		v[i] = float32(h[i%32]+1) / 256.0
	}
	return v, nil
}

func (m *mockEmbedder) Close() error { return nil }

func makeVault(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	dirs := map[string]string{
		"security/oauth2": "# OAuth Token Refresh\n\nOAuth 2.0 token refresh and PKCE flows for single page applications.",
		"projects/auth":   "# Auth Service\n\nAuthentication service for the platform, unrelated to gardening.",
	}
	for dir, content := range dirs {
		abs := filepath.Join(root, dir)
		require.NoError(t, os.MkdirAll(abs, 0755))
		require.NoError(t, os.WriteFile(filepath.Join(abs, "notes.md"), []byte(content), 0644))
	}
	return root
}

func TestManagerReindex(t *testing.T) {
	vault := makeVault(t)
	mgr := indexer.New(vault, &mockEmbedder{})

	require.NoError(t, mgr.Reindex(context.Background(), false))

	st := mgr.Status()
	assert.Equal(t, 2, st.Notes, "one note per .md file")
	assert.Equal(t, 2, st.Chunks, "one chunk per note, given each note's body is under the 50-word minimum")
	assert.Equal(t, []string{".md"}, st.Ext)
	assert.Equal(t, "bge-small-en-v1.5", st.Model)
	assert.NotEmpty(t, st.Built)
	assert.NotEmpty(t, st.Index)
}

func TestManagerQuery(t *testing.T) {
	vault := makeVault(t)
	mgr := indexer.New(vault, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	results, err := mgr.Query(context.Background(), "OAuth token", 5, 0.0)
	require.NoError(t, err)
	assert.NotEmpty(t, results)
	// The mock embedder is a content hash, not a semantic model — it can't
	// be trusted to rank the "OAuth" note first. What's under test here is
	// that results surface real chunk content re-read from the actual
	// note file, not that ranking is semantically correct.
	for _, r := range results {
		assert.False(t, filepath.IsAbs(r.Path), "path should be relative: %s", r.Path)
		assert.NotEmpty(t, r.RelevantChunk, "should surface the matching chunk's heading")
		assert.NotEmpty(t, r.ChunkText, "should surface the matching chunk's text")
		assert.True(t,
			strings.Contains(r.ChunkText, "OAuth") || strings.Contains(r.ChunkText, "Authentication"),
			"chunk text should be re-read from one of the actual notes' content, got: %s", r.ChunkText)
		assert.Greater(t, r.TokenEstimate, 0)
	}
}

func TestManagerIncrementalReindex(t *testing.T) {
	vault := makeVault(t)
	mgr := indexer.New(vault, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	st1 := mgr.Status()

	// Reindex again — nothing changed, note/chunk counts should be stable.
	require.NoError(t, mgr.Reindex(context.Background(), false))
	st2 := mgr.Status()

	assert.Equal(t, st1.Notes, st2.Notes)
	assert.Equal(t, st1.Chunks, st2.Chunks)
}

func TestManagerIncrementalReindexPicksUpEditedNote(t *testing.T) {
	vault := makeVault(t)
	mgr := indexer.New(vault, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	// Edit one note's content — an incremental (non-full) reindex should
	// still pick up the change and re-embed just that note, not silently
	// carry over the stale cached vector.
	newChunkText := "Joinery techniques for hand-cut dovetails."
	newContent := "# Woodworking\n\n" + newChunkText
	require.NoError(t, os.WriteFile(filepath.Join(vault, "security/oauth2/notes.md"), []byte(newContent), 0644))

	require.NoError(t, mgr.Reindex(context.Background(), false))

	// The mock embedder is a pure function of its input text, so querying
	// with the new chunk's exact text reproduces its exact embedding —
	// guaranteed top rank if (and only if) the note was actually
	// re-embedded rather than left stale.
	results, err := mgr.Query(context.Background(), newChunkText, 5, 0.0)
	require.NoError(t, err)
	require.NotEmpty(t, results)
	assert.Equal(t, newChunkText, results[0].ChunkText)
}

func TestManagerReindexMultipleChunksPerNote(t *testing.T) {
	root := t.TempDir()
	// Two distinct headings, each with enough words to stand as its own
	// chunk — proves a single note can split into more than one chunk at
	// the Manager level, not just in the parser's own unit tests. Notes
	// directly at the vault root aren't walked (the walker skips rel=="."
	// by design), so this lives in a subdirectory like every other test
	// vault here.
	content := "# Section One\n\n" + strings.Repeat("alpha ", 60) +
		"\n\n# Section Two\n\n" + strings.Repeat("beta ", 60)
	dir := filepath.Join(root, "topics")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte(content), 0644))

	mgr := indexer.New(root, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	st := mgr.Status()
	assert.Equal(t, 1, st.Notes)
	assert.Equal(t, 2, st.Chunks, "one chunk per heading section")
}

func TestManagerReindexEmptyNoteIsMinimalRecord(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "topics")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty.md"), []byte(""), 0644))

	mgr := indexer.New(root, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	st := mgr.Status()
	assert.Equal(t, 1, st.Notes, "an empty note is still indexed as a minimal record")
	assert.Equal(t, 0, st.Chunks, "no extractable content means no chunks")
}

func TestManagerLoad(t *testing.T) {
	vault := makeVault(t)
	mgr := indexer.New(vault, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	// New manager loading from disk should have the same note/chunk counts.
	mgr2 := indexer.New(vault, &mockEmbedder{})
	require.NoError(t, mgr2.Load())
	assert.Equal(t, mgr.Status().Notes, mgr2.Status().Notes)
	assert.Equal(t, mgr.Status().Chunks, mgr2.Status().Chunks)
}

func TestManagerLoadMissing(t *testing.T) {
	vault := t.TempDir()
	mgr := indexer.New(vault, &mockEmbedder{})
	err := mgr.Load()
	assert.True(t, errors.Is(err, os.ErrNotExist), "expected ErrNotExist, got: %v", err)
}
