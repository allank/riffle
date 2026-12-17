package embedder_test

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/allank/riffle/internal/embedder"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	testModel     = "model/model.onnx"
	testTokenizer = "../tokenizer/data/tokenizer.json"
)

func newTestEmbedder(t *testing.T) *embedder.ONNXEmbedder {
	t.Helper()
	if _, err := os.Stat(testModel); os.IsNotExist(err) {
		t.Skip("model/model.onnx not present; run make fetch-model")
	}
	emb, err := embedder.New(testModel, testTokenizer)
	require.NoError(t, err, "ONNX Runtime must be installed; see README")
	t.Cleanup(func() { emb.Close() })
	return emb
}

func TestEmbedDimensions(t *testing.T) {
	emb := newTestEmbedder(t)
	vec, err := emb.Embed("hello world")
	require.NoError(t, err)
	assert.Len(t, vec, 384, "bge-small-en-v1.5 outputs 384-dim vectors")
}

func TestEmbedNormalized(t *testing.T) {
	emb := newTestEmbedder(t)
	vec, err := emb.Embed("OAuth token refresh")
	require.NoError(t, err)

	var norm float32
	for _, v := range vec {
		norm += v * v
	}
	assert.InDelta(t, 1.0, norm, 0.01)
}

func TestEmbedSimilarTextsCloser(t *testing.T) {
	emb := newTestEmbedder(t)
	a, _ := emb.Embed("OAuth token authentication")
	b, _ := emb.Embed("OAuth access token refresh")
	c, _ := emb.Embed("gardening soil composition")

	assert.Greater(t, cosine(a, b), cosine(a, c), "semantically similar texts should score higher")
}

// TestEmbedMatchesPureGoGolden checks the ONNX Runtime embedder against
// vectors produced by the pure-Go forward pass it replaced (bert.go at
// 9046cff), at 2 to 512 tokens. A match means indexes built by earlier
// versions stay valid without a rebuild. See testdata/README.md.
func TestEmbedMatchesPureGoGolden(t *testing.T) {
	emb := newTestEmbedder(t)
	raw, err := os.ReadFile("testdata/golden_vectors.json")
	require.NoError(t, err)
	var cases []struct {
		Name   string    `json:"name"`
		Tokens int       `json:"tokens"`
		Text   string    `json:"text"`
		Vec    []float32 `json:"vec"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)

	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			got, err := emb.Embed(c.Text)
			require.NoError(t, err)
			require.Len(t, got, len(c.Vec))
			cos := cosine(got, c.Vec)
			var maxDiff float64
			for i := range got {
				maxDiff = math.Max(maxDiff, math.Abs(float64(got[i]-c.Vec[i])))
			}
			t.Logf("%d tokens: cosine %.9f, max abs diff %.2e", c.Tokens, cos, maxDiff)
			assert.Greater(t, cos, 0.99999, "cosine against pure-Go golden vector")
			assert.Less(t, maxDiff, 1e-4, "max abs diff against pure-Go golden vector")
		})
	}
}

func TestEmbedConcurrent(t *testing.T) {
	emb := newTestEmbedder(t)
	want, err := emb.Embed("concurrent embedding")
	require.NoError(t, err)
	errs := make(chan error, 8)
	for range 8 {
		go func() {
			got, err := emb.Embed("concurrent embedding")
			if err == nil && cosine(got, want) < 0.999999 {
				err = assert.AnError
			}
			errs <- err
		}()
	}
	for range 8 {
		require.NoError(t, <-errs)
	}
}

func cosine(a, b []float32) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / math.Sqrt(na*nb)
}
