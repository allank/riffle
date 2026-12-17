# Adopt BGE-small-en-v1.5 via a hand-rolled pure-Go forward pass, not ONNX Runtime

**Status:** superseded by [ADR-0007](0007-onnx-runtime-embedder.md) (2026-12-17)

The v2 architecture draft proposed switching from `all-MiniLM-L6-v2` to `BAAI/bge-small-en-v1.5` (better-suited retrieval objective) while keeping ONNX Runtime for inference. Separately, we verified `onnxruntime_go` breaks the project's own `CGO_ENABLED=0` release build targets today (reproducible `go build` failure — "build constraints exclude all Go files").

We're adopting BGE-small on its retrieval-quality merits, decoupled from the runtime question, and resolving the runtime side by hand-writing the BERT forward pass in pure Go (embeddings, 12-layer self-attention, FFN, CLS-token pooling + L2 norm) rather than fixing ONNX's CGo/distribution story. This was validated with a spike (`../onnx_test/inference/bge_bench`) that loads BGE-small's weights directly from its `model.safetensors` file and runs inference via `gonum/mat`.

**Verified before deciding, not assumed:**
- **Correctness:** cosine similarity of `1.000000` against ONNX Runtime's output across a representative test set (short queries through ~400-word chunks) — the pure-Go forward pass is numerically equivalent, not just architecturally plausible.
- **Speed:** pure-Go is ~14x slower per embedding than ONNX Runtime (154ms vs 11ms, unoptimized — float64 arithmetic via gonum, bounds-checked accessors, no goroutine parallelism). This is accepted as good enough for now; optimizing toward ONNX's speed (float32 arithmetic, raw slice access, parallel attention heads) is deferred to post-build, not blocking.

## Consequences

- Query-time embedding latency (~154ms as benchmarked) consumes most of the PRD's <200ms end-to-end query budget until the pure-Go path is optimized. This is an accepted, known cost — not a silent regression.
- Index-time throughput (~6.5 embeddings/sec single-threaded as benchmarked) is parallelizable across goroutines during batch indexing, unlike query-time latency which is inherently serial for a single query.
- No CGo, no native ONNX Runtime shared library dependency, no platform-specific `.dylib`/`.so` distribution problem — the single-binary story holds without qualification.

## Addendum: the deferred optimization work (2026-07-18)

The three levers named above ("float32 arithmetic, raw slice access, parallel attention heads") were picked back up once the ~14x gap started costing real time on every production index build. Full investigation: `onnx_test`#2, tickets #3-#6.

**Raw slice access — validated in the proving ground, not ported.** Rewriting the elementwise operations (layernorm, softmax, GELU, bias-add, residual-add) and the attention head split/merge against raw float64 slices instead of gonum's bounds-checked `Dense.At`/`Set` accessors, while *keeping* gonum's `Dense.Mul` for the actual matmuls, measured a real (if modest) improvement — roughly 14.1x → ~10-13x versus ONNX Runtime across runs. The port to `internal/embedder/bert.go` was tracked in riffle#15 and never done; `bert.go` still uses the bounds-checked accessors. #15 was closed as not planned on 2026-12-16. First-build speed is now tracked in riffle#19, starting from the possibility that worker concurrency on top of gonum's own parallel dispatch (below) costs more than the arithmetic.

A costly false start along the way, worth recording: fully replacing `Dense.Mul` with a hand-rolled raw-slice matmul (to also avoid bounds-checked accessors in the matmul itself) measured **8x slower**, not faster — gonum's `Dgemm` kernel is hand-written per-architecture SIMD assembly, which a naive Go loop cannot approximate, since Go's compiler doesn't auto-vectorize float64 FMA loops. Don't attempt this again without a vetted SIMD-capable replacement kernel.

**Parallel attention heads — not attempted, disconfirmed by a related finding.** Profiling showed gonum's own internal automatic parallel-matmul dispatch (goroutine scheduling overhead) is the dominant remaining cost at this model's matrix sizes (hidden size 384) — ~40-55% of runtime, exceeding the real compute. That's gonum's own auto-parallelism already losing at this granularity; deliberately adding another layer of small-granularity goroutine parallelism (explicit per-head) was judged very likely to repeat the same failure mode and wasn't implemented.

**Q/K/V weight fusion (a lever not in the original three, found during profiling) — explored, shelved.** Fusing Q/K/V into one wider matmul (to cut gonum dispatch calls per layer from 6 to 4) was implemented and measured in a controlled back-to-back A/B: no meaningful difference (144.9ms/15.3x pre-fusion vs 143.7ms/15.2x post-fusion). gonum's scheduling overhead appears to scale with total dispatched blocks (proportional to output width processed), not call count, so consolidating calls without reducing total output width doesn't help. Not ported.

**float32 arithmetic — shelved without implementation.** Current gonum ships no float32 BLAS backend, so any float32-stored data would need conversion to float64 before reaching the fast matmul path — a real cost with no compensating benefit in the matmul step, since the multiply still happens in float64 either way. Combined with profiling showing the dominant costs (gonum's dispatch overhead and its float64 compute) are both untouched by storage width, this lever's ceiling is bounded below what would justify the implementation cost. Revisit only if a float32-capable fast matmul kernel becomes available.

**Net effect on this ADR's original framing:** the "accepted, deferred" posture holds, refined rather than overturned — the raw-slice lever narrowed the gap in the proving ground (not in Riffle, where it was never ported) but did not close it, and the remaining gap is now understood to be structural (gonum's own dispatch overhead at these matrix sizes) rather than something the three originally-named levers alone could fully resolve.
