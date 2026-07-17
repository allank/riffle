package indexer_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/embedder"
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

func TestManagerReindexComputesHygiene(t *testing.T) {
	root := t.TempDir()
	write := func(relPath, content string) {
		abs := filepath.Join(root, relPath)
		require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0755))
		require.NoError(t, os.WriteFile(abs, []byte(content), 0644))
	}

	// A: tagged, has frontmatter, links out to B — not isolated (has an
	// outbound link), not untagged/no-frontmatter. 210 words comfortably
	// clears both the short (100) and stub (200) word thresholds.
	write("notes/a.md", "---\ntags: [reference]\n---\n\n# Note A\n\n"+
		strings.Repeat("word ", 210)+" See [[b]] for more.")

	// B: no frontmatter, no tags, no outbound links, very short — but A
	// links to it, so it has an inbound link and isn't isolated. Short
	// and stub both apply (well under 100 words, no outbound links).
	write("notes/b.md", "# Note B\n\nBrief.")

	// C: nothing points to it and it points nowhere — isolated. No
	// outbound links, so it must also clear 200 words itself or it would
	// additionally (correctly) count as stub, muddying this test's count.
	write("notes/c.md", "# Note C\n\n"+strings.Repeat("word ", 210))

	// D: has a wikilink target that resolves to no known note. Has an
	// outbound link (even though broken), so stub doesn't apply; 210
	// words clears short.
	write("notes/d.md", "# Note D\n\n"+strings.Repeat("word ", 210)+" See [[NonexistentNote]] for details.")

	mgr := indexer.New(root, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	h := mgr.Status().Hygiene
	assert.Equal(t, 4, h.TotalNotes)
	assert.Equal(t, 1, h.Isolated, "only C has neither inbound nor outbound links")
	assert.Equal(t, 3, h.Untagged, "B, C, D have no tags")
	assert.Equal(t, 3, h.NoFrontmatter, "B, C, D have no frontmatter block")
	assert.Equal(t, 1, h.Short, "only B's body is under 100 words")
	assert.Equal(t, 1, h.Stub, "only B has no outbound links and is under 200 words")
	assert.Equal(t, 1, h.BrokenLink, "only D links to a note that doesn't exist")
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

func TestManagerQueryKeywordRecallRescuesNote(t *testing.T) {
	root := t.TempDir()
	// The mock embedder is a content hash, not a semantic model, so
	// vector-only recall has no reason to rank any particular note
	// highly for a given query — its "similarity" is essentially
	// arbitrary noise. A rare, exact term appearing in exactly one note
	// among many decoys is a case BM25 resolves decisively (only one
	// document contains it, so it scores far above the rest) but that
	// vector recall alone can't be trusted to surface. If the fused
	// result reliably surfaces the right note, BM25 is doing real work,
	// not vector recall alone.
	for i := range 8 {
		dir := filepath.Join(root, fmt.Sprintf("notes/decoy%d", i))
		require.NoError(t, os.MkdirAll(dir, 0755))
		content := fmt.Sprintf("# Decoy %d\n\n%s", i, strings.Repeat(fmt.Sprintf("filler%d ", i), 20))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte(content), 0644))
	}
	targetDir := filepath.Join(root, "notes/target")
	require.NoError(t, os.MkdirAll(targetDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(targetDir, "notes.md"),
		[]byte("# Zylophrax Configuration\n\nSetup instructions for the Zylophrax integration module."), 0644))

	mgr := indexer.New(root, &mockEmbedder{})
	require.NoError(t, mgr.Reindex(context.Background(), false))

	results, err := mgr.Query(context.Background(), "Zylophrax", 3, 0.0)
	require.NoError(t, err)
	require.NotEmpty(t, results)
	assert.Equal(t, filepath.Join("notes", "target", "notes.md"), results[0].Path,
		"the only note containing the exact term should rank first via BM25, even though vector recall can't distinguish it")
}

func TestManagerQueryParaphraseUsesSemanticRecall(t *testing.T) {
	modelPath := filepath.Join("..", "embedder", "model", "model.safetensors")
	tokPath := filepath.Join("..", "embedder", "model", "tokenizer.json")
	if _, err := os.Stat(modelPath); os.IsNotExist(err) {
		t.Skip("model/model.safetensors not present; run make fetch-model")
	}
	emb, err := embedder.New(modelPath, tokPath)
	require.NoError(t, err)
	defer emb.Close()

	root := t.TempDir()
	oauthDir := filepath.Join(root, "security")
	require.NoError(t, os.MkdirAll(oauthDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(oauthDir, "notes.md"),
		[]byte("# Access Token Lifecycle\n\nWhen a bearer token expires, the client exchanges its refresh token for a new one without requiring the user to log in again."), 0644))

	gardenDir := filepath.Join(root, "hobbies")
	require.NoError(t, os.MkdirAll(gardenDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(gardenDir, "notes.md"),
		[]byte("# Tomato Pruning\n\nRemove the small shoots that grow between the main stem and a branch to keep the plant's energy focused on fruit."), 0644))

	mgr := indexer.New(root, emb)
	require.NoError(t, mgr.Reindex(context.Background(), false))

	// A paraphrase with zero exact-term overlap against the target note's
	// wording ("how do I get a new access token" vs. "bearer token
	// expires... exchanges its refresh token") — BM25 alone would find
	// little to no shared vocabulary. Only semantic (vector) recall can
	// surface the right note here.
	results, err := mgr.Query(context.Background(), "how do I get a new access token when mine stops working", 2, 0.0)
	require.NoError(t, err)
	require.NotEmpty(t, results)
	assert.Equal(t, filepath.Join("security", "notes.md"), results[0].Path,
		"a semantically related paraphrase should surface the token-lifecycle note via vector recall")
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
