# Adopt BGE-small-en-v1.5 via a hand-rolled pure-Go forward pass, not ONNX Runtime

**Status:** accepted

The v2 architecture draft proposed switching from `all-MiniLM-L6-v2` to `BAAI/bge-small-en-v1.5` (better-suited retrieval objective) while keeping ONNX Runtime for inference. Separately, we verified `onnxruntime_go` breaks the project's own `CGO_ENABLED=0` release build targets today (reproducible `go build` failure — "build constraints exclude all Go files").

We're adopting BGE-small on its retrieval-quality merits, decoupled from the runtime question, and resolving the runtime side by hand-writing the BERT forward pass in pure Go (embeddings, 12-layer self-attention, FFN, CLS-token pooling + L2 norm) rather than fixing ONNX's CGo/distribution story. This was validated with a spike (`../onnx_test/inference/bge_bench`) that loads BGE-small's weights directly from its `model.safetensors` file and runs inference via `gonum/mat`.

**Verified before deciding, not assumed:**
- **Correctness:** cosine similarity of `1.000000` against ONNX Runtime's output across a representative test set (short queries through ~400-word chunks) — the pure-Go forward pass is numerically equivalent, not just architecturally plausible.
- **Speed:** pure-Go is ~14x slower per embedding than ONNX Runtime (154ms vs 11ms, unoptimized — float64 arithmetic via gonum, bounds-checked accessors, no goroutine parallelism). This is accepted as good enough for now; optimizing toward ONNX's speed (float32 arithmetic, raw slice access, parallel attention heads) is deferred to post-build, not blocking.

## Consequences

- Query-time embedding latency (~154ms as benchmarked) consumes most of the PRD's <200ms end-to-end query budget until the pure-Go path is optimized. This is an accepted, known cost — not a silent regression.
- Index-time throughput (~6.5 embeddings/sec single-threaded as benchmarked) is parallelizable across goroutines during batch indexing, unlike query-time latency which is inherently serial for a single query.
- No CGo, no native ONNX Runtime shared library dependency, no platform-specific `.dylib`/`.so` distribution problem — the single-binary story holds without qualification.
