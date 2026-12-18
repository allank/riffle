package embedder

// Runs BAAI/bge-small-en-v1.5 through ONNX Runtime (via CGo and
// github.com/yalue/onnxruntime_go, which loads the ONNX Runtime shared
// library at run time). Sentence embedding is the [CLS] token (position 0)
// of the final hidden state, L2-normalized — BGE's documented pooling
// method, not the BERT pooler head. Replaces the pure-Go forward pass; see
// docs/adr/0007-onnx-runtime-embedder.md (supersedes ADR-0002).

import (
	"fmt"
	"math"
	"os"
	"runtime"
	"sync"

	ort "github.com/yalue/onnxruntime_go"

	"github.com/allank/riffle/internal/tokenizer"
)

// ModelName identifies the embedding model in use, persisted in the index
// so a later run can detect a model change and force a full reindex rather
// than mixing embeddings from two different models. The ONNX Runtime
// embedder produces the same vectors as the earlier pure-Go forward pass
// (cosine 1.0, see TestEmbedMatchesPureGoGolden), so the name is unchanged
// and existing indexes stay valid.
const ModelName = "bge-small-en-v1.5"

// LibraryEnv names the environment variable that overrides where the ONNX
// Runtime shared library is loaded from.
const LibraryEnv = "RIFFLE_ONNXRUNTIME_LIB"

const (
	hiddenSize = 384
	maxTokens  = 512
)

// Embedder is the interface for embedding text to a float32 vector.
type Embedder interface {
	Embed(text string) ([]float32, error)
	Close() error
}

// ONNXEmbedder runs BGE-small through an ONNX Runtime session. Embed is
// safe for concurrent use: ONNX Runtime sessions allow concurrent Run calls.
type ONNXEmbedder struct {
	session *ort.DynamicAdvancedSession
	tok     *tokenizer.Tokenizer
}

var (
	initOnce sync.Once
	initErr  error
)

// initRuntime loads the ONNX Runtime shared library once per process.
func initRuntime() error {
	initOnce.Do(func() {
		lib := LibraryPath()
		ort.SetSharedLibraryPath(lib)
		if err := ort.InitializeEnvironment(ort.WithLogLevelError()); err != nil {
			initErr = fmt.Errorf("load ONNX Runtime from %q (install it, e.g. `brew install onnxruntime`, or set %s): %w", lib, LibraryEnv, err)
		}
	})
	return initErr
}

// LibraryPath returns the ONNX Runtime shared library Riffle will load:
// $RIFFLE_ONNXRUNTIME_LIB if set, else the first well-known install
// location that exists, else the bare library name for the dynamic
// loader's own search path.
func LibraryPath() string {
	if p := os.Getenv(LibraryEnv); p != "" {
		return p
	}
	var candidates []string
	name := "libonnxruntime.so"
	if runtime.GOOS == "darwin" {
		name = "libonnxruntime.dylib"
		candidates = []string{"/opt/homebrew/lib/" + name, "/usr/local/lib/" + name}
	} else {
		candidates = []string{"/usr/local/lib/" + name, "/usr/lib/" + name, "/home/linuxbrew/.linuxbrew/lib/" + name}
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return name
}

var (
	inputNames  = []string{"input_ids", "attention_mask", "token_type_ids"}
	outputNames = []string{"last_hidden_state"}
)

// sessionOptions pins each Run to one intra-op thread. Index builds call
// Embed from --concurrency workers at once, so parallelism comes from the
// workers; letting every Run also spread across all cores oversubscribes
// the CPU. See ADR-0007 for the measurement.
func sessionOptions() (*ort.SessionOptions, error) {
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return nil, err
	}
	if err := opts.SetIntraOpNumThreads(1); err != nil {
		opts.Destroy()
		return nil, err
	}
	if err := opts.SetInterOpNumThreads(1); err != nil {
		opts.Destroy()
		return nil, err
	}
	return opts, nil
}

// New loads an ONNXEmbedder from a model.onnx file and a tokenizer.json
// file on disk.
func New(modelPath, tokenizerPath string) (*ONNXEmbedder, error) {
	tok, err := tokenizer.LoadFile(tokenizerPath)
	if err != nil {
		return nil, fmt.Errorf("load tokenizer: %w", err)
	}
	return newSession(tok, func(opts *ort.SessionOptions) (*ort.DynamicAdvancedSession, error) {
		return ort.NewDynamicAdvancedSession(modelPath, inputNames, outputNames, opts)
	})
}

// NewFromBytes creates an embedder from in-memory ONNX model and tokenizer
// bytes (e.g. go:embed'd at build time).
func NewFromBytes(modelData, tokenizerData []byte) (*ONNXEmbedder, error) {
	tok, err := tokenizer.Load(tokenizerData)
	if err != nil {
		return nil, fmt.Errorf("load tokenizer: %w", err)
	}
	return newSession(tok, func(opts *ort.SessionOptions) (*ort.DynamicAdvancedSession, error) {
		return ort.NewDynamicAdvancedSessionWithONNXData(modelData, inputNames, outputNames, opts)
	})
}

func newSession(tok *tokenizer.Tokenizer, create func(*ort.SessionOptions) (*ort.DynamicAdvancedSession, error)) (*ONNXEmbedder, error) {
	if err := initRuntime(); err != nil {
		return nil, err
	}
	opts, err := sessionOptions()
	if err != nil {
		return nil, fmt.Errorf("onnx session options: %w", err)
	}
	defer opts.Destroy()
	session, err := create(opts)
	if err != nil {
		return nil, fmt.Errorf("onnx session: %w", err)
	}
	return &ONNXEmbedder{session: session, tok: tok}, nil
}

// Embed tokenizes text and returns the L2-normalized [CLS] sentence
// embedding.
func (e *ONNXEmbedder) Embed(text string) ([]float32, error) {
	enc := e.tok.Encode(text, maxTokens)
	shape := ort.NewShape(1, int64(len(enc.InputIDs)))

	ids, err := ort.NewTensor(shape, enc.InputIDs)
	if err != nil {
		return nil, err
	}
	defer ids.Destroy()
	mask, err := ort.NewTensor(shape, enc.AttentionMask)
	if err != nil {
		return nil, err
	}
	defer mask.Destroy()
	types, err := ort.NewTensor(shape, enc.TokenTypeIDs)
	if err != nil {
		return nil, err
	}
	defer types.Destroy()

	out, err := ort.NewEmptyTensor[float32](ort.NewShape(1, int64(len(enc.InputIDs)), hiddenSize))
	if err != nil {
		return nil, err
	}
	defer out.Destroy()

	if err := e.session.Run([]ort.Value{ids, mask, types}, []ort.Value{out}); err != nil {
		return nil, fmt.Errorf("onnx run: %w", err)
	}
	return clsNormalized(out.GetData()), nil
}

// clsNormalized copies the [CLS] token's hidden state and L2-normalizes it.
func clsNormalized(hidden []float32) []float32 {
	cls := make([]float32, hiddenSize)
	copy(cls, hidden[:hiddenSize])
	var norm float64
	for _, v := range cls {
		norm += float64(v) * float64(v)
	}
	if norm = math.Sqrt(norm); norm > 0 {
		for i := range cls {
			cls[i] = float32(float64(cls[i]) / norm)
		}
	}
	return cls
}

// Close releases the ONNX Runtime session; a second call is a no-op. The
// runtime itself stays loaded for the life of the process.
func (e *ONNXEmbedder) Close() error {
	if e.session == nil {
		return nil
	}
	err := e.session.Destroy()
	e.session = nil
	return err
}

// EmbeddedModel returns the model bytes embedded at build time (empty in dev builds).
func EmbeddedModel() []byte { return embeddedModel }

// EmbeddedTokenizer returns the tokenizer bytes embedded at build time (empty in dev builds).
func EmbeddedTokenizer() []byte { return embeddedTokenizer }
