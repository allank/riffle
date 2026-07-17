package bm25_test

import (
	"bytes"
	"testing"

	"github.com/allank/riffle/internal/bm25"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTokenizeLowercasesAndSplitsOnPunctuation(t *testing.T) {
	got := bm25.Tokenize("OAuth 2.0 Token-Refresh, PKCE!")
	assert.Equal(t, []string{"oauth", "2", "0", "token", "refresh", "pkce"}, got)
}

func TestSearchFindsExactTermOverSemanticNoise(t *testing.T) {
	idx := bm25.New()
	idx.AddDocument(0, "OAuth 2.0 token refresh and PKCE flows for single page applications")
	idx.AddDocument(1, "Authentication service readme, unrelated to gardening or woodworking")
	idx.AddDocument(2, "Woodworking joinery techniques for hand-cut dovetails")

	results := idx.Search("PKCE", 5)
	require.NotEmpty(t, results)
	assert.Equal(t, uint32(0), results[0].NoteID, "the only document containing the exact term should rank first")
}

func TestSearchRanksHigherTermFrequencyHigher(t *testing.T) {
	idx := bm25.New()
	idx.AddDocument(0, "refresh refresh refresh token rotation pattern")
	idx.AddDocument(1, "a single mention of refresh in an otherwise unrelated long document about gardening soil composition and woodworking joinery techniques")

	results := idx.Search("refresh", 5)
	require.Len(t, results, 2)
	assert.Equal(t, uint32(0), results[0].NoteID)
}

func TestSearchNoMatchReturnsEmpty(t *testing.T) {
	idx := bm25.New()
	idx.AddDocument(0, "OAuth token refresh")
	results := idx.Search("gardening", 5)
	assert.Empty(t, results)
}

func TestSearchRespectsTopK(t *testing.T) {
	idx := bm25.New()
	for i := range uint32(10) {
		idx.AddDocument(i, "token refresh pattern shared across every note")
	}
	results := idx.Search("token", 3)
	assert.Len(t, results, 3)
}

func TestCopyDocumentPreservesTermsUnderNewID(t *testing.T) {
	src := bm25.New()
	src.AddDocument(5, "OAuth token refresh rotation")

	dst := bm25.New()
	dst.CopyDocument(0, src, 5)

	results := dst.Search("rotation", 5)
	require.Len(t, results, 1)
	assert.Equal(t, uint32(0), results[0].NoteID)
	assert.Equal(t, 1, dst.Len())
}

func TestRoundtrip(t *testing.T) {
	idx := bm25.New()
	idx.AddDocument(0, "OAuth token refresh and PKCE flows")
	idx.AddDocument(1, "Authentication service readme")

	var buf bytes.Buffer
	require.NoError(t, idx.Save(&buf))

	loaded := bm25.New()
	require.NoError(t, loaded.Load(&buf))

	assert.Equal(t, idx.Len(), loaded.Len())

	results := loaded.Search("PKCE", 5)
	require.Len(t, results, 1)
	assert.Equal(t, uint32(0), results[0].NoteID)

	// A loaded index must still support CopyDocument (proves docTerms is
	// reconstructed from postings on Load, not left empty).
	dst := bm25.New()
	dst.CopyDocument(9, loaded, 0)
	dstResults := dst.Search("PKCE", 5)
	require.Len(t, dstResults, 1)
	assert.Equal(t, uint32(9), dstResults[0].NoteID)
}
