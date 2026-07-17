package embedder

import (
	"fmt"

	"github.com/allank/riffle/internal/safetensors"
	"github.com/allank/riffle/internal/tokenizer"
)

// ModelName identifies the embedding model in use, persisted in the index
// so a later run can detect a model change and force a full reindex rather
// than mixing embeddings from two different models. See ADR-0002.
const ModelName = "bge-small-en-v1.5"

// Embedder is the interface for embedding text to a float32 vector.
type Embedder interface {
	Embed(text string) ([]float32, error)
	Close() error
}

// PureGoEmbedder runs BAAI/bge-small-en-v1.5 via a hand-written, CGo-free
// forward pass — no ONNX Runtime, no native shared library dependency.
type PureGoEmbedder struct {
	model *bertModel
	tok   *tokenizer.Tokenizer
}

// New loads a PureGoEmbedder from a safetensors model file and a
// tokenizer.json file on disk.
func New(modelPath, tokenizerPath string) (*PureGoEmbedder, error) {
	f, err := safetensors.Load(modelPath)
	if err != nil {
		return nil, fmt.Errorf("load safetensors: %w", err)
	}
	model, err := loadBertModel(f)
	if err != nil {
		return nil, fmt.Errorf("load bert model: %w", err)
	}
	tok, err := tokenizer.LoadFile(tokenizerPath)
	if err != nil {
		return nil, fmt.Errorf("load tokenizer: %w", err)
	}
	return &PureGoEmbedder{model: model, tok: tok}, nil
}

// NewFromBytes creates an embedder from in-memory safetensors and
// tokenizer bytes (e.g. go:embed'd at build time).
func NewFromBytes(modelData, tokenizerData []byte) (*PureGoEmbedder, error) {
	f, err := safetensors.Parse(modelData)
	if err != nil {
		return nil, fmt.Errorf("parse safetensors: %w", err)
	}
	model, err := loadBertModel(f)
	if err != nil {
		return nil, fmt.Errorf("load bert model: %w", err)
	}
	tok, err := tokenizer.Load(tokenizerData)
	if err != nil {
		return nil, fmt.Errorf("load tokenizer: %w", err)
	}
	return &PureGoEmbedder{model: model, tok: tok}, nil
}

// Embed tokenizes text and returns the L2-normalized [CLS] sentence
// embedding — BGE's documented pooling method, not the BERT pooler head.
func (e *PureGoEmbedder) Embed(text string) ([]float32, error) {
	enc := e.tok.Encode(text, 512)
	return e.model.embed(enc.InputIDs), nil
}

// Close is a no-op — there is no native runtime/session to release.
func (e *PureGoEmbedder) Close() error { return nil }

// EmbeddedModel returns the model bytes embedded at build time (empty in dev builds).
func EmbeddedModel() []byte { return embeddedModel }

// EmbeddedTokenizer returns the tokenizer bytes embedded at build time (empty in dev builds).
func EmbeddedTokenizer() []byte { return embeddedTokenizer }
