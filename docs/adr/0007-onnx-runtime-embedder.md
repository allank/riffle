# Run BGE-small through ONNX Runtime, not a pure-Go forward pass

**Status:** accepted (2026-12-17). Supersedes [ADR-0002](0002-pure-go-bge-small-inference.md).

ADR-0002 kept BGE-small-en-v1.5 and ran it through a hand-written pure-Go forward pass (gonum, float64), so that Riffle stayed a CGo-free single static binary. It accepted a ~14x per-embedding slowdown against ONNX Runtime, measured on short input. That figure was wrong for real chunks, and the trade-off no longer holds.

We now run the same model through ONNX Runtime via CGo (`github.com/yalue/onnxruntime_go`, which loads the ONNX Runtime shared library at run time). The model, tokenizer, pooling ([CLS], L2-normalised) and vectors are unchanged. We favour first-build speed over a CGo-free binary.

## Evidence

**Forward pass at real chunk lengths** (riffle#19). Apple M1 (4 performance + 4 efficiency cores), ONNX Runtime 1.32.0 with the fp32 `onnx/model.onnx`, Riffle's `bert.go` at `9046cff`. Forward pass only, median of 9 runs, same token IDs for every runtime. Harness: `onnx_test` local branch `bench/real-lengths` (`inference/bge_bench/cmd/reallen`).

| Tokens | ONNX, 1 thread | ONNX, all cores | Pure Go, 1 core | Pure Go, all cores | Gap, 1 core | Gap, all cores |
|---|---|---|---|---|---|---|
| 16 | 9.3 ms | 3.8 ms | 275.9 ms | 81.3 ms | 30x | 21x |
| 128 | 72.7 ms | 22.1 ms | 2,226.8 ms | 556.0 ms | 31x | 25x |
| 255 | 156.1 ms | 44.4 ms | 4,607.0 ms | 1,123.1 ms | 30x | 25x |
| 512 | 348.2 ms | 103.8 ms | 10,044.2 ms | 2,540.7 ms | 29x | 24x |

The gap is about **29x on one core and 25x on all cores** at real lengths, not 14x. Pure Go costs about 17-20 ms per token on one core against about 0.6 ms for ONNX Runtime. None of the pure-Go levers tried closes it: raw-slice access (+1-2% on one core, slower on all cores), Q/K/V fusion, concurrency settings, dropping the note pass (≤10%). The remaining gap is gonum's float64 compute and dispatch against ONNX Runtime's fp32 SIMD kernels (ADR-0002 addendum).

**Full build of a test vault.** `scripts/bench-vault.sh` builds a non-personal vault: 30 notes, one per Go standard-library package from `go doc -all` (go1.27.5), 256 chunks, so 286 embeddings including the note passes. `riffle index <vault> --full`, release build (`-tags embedmodel`), same M1, default `--concurrency` (8).

| Build | Wall | CPU (user) | Peak RSS |
|---|---|---|---|
| Before: pure Go (`9046cff`), 1 run | 510.8 s | 3,549.7 s | 789 MB |
| After: ONNX Runtime, median of 3 | 23.2 s (22.5-26.3) | 135.3 s | 655 MB |

**About 22x faster wall-clock and 26x less CPU** for the same index. A first build of a vault with a few thousand notes moves from hours to minutes.

Thread configuration, same vault, median of 3 (the shipped setting is the first row):

| ONNX Runtime intra-op threads | `--concurrency` | Wall | CPU (user) |
|---|---|---|---|
| 1 | 8 | 23.2 s | 135.3 s |
| ORT default (all cores) | 8 | 21.9 s | 153.2 s |
| ORT default (all cores) | 1 | 26.8 s | 103.9 s |
| 2 | 4 | 28.8 s | 125.4 s |
| 1 | 1 (serial) | 87.6 s | 86.5 s |

One intra-op thread per Run, with the existing `--concurrency` workers providing the parallelism, is within noise of the fastest wall time and uses about 12% less CPU than letting every Run also spread across all cores. It also keeps `--concurrency` meaningful as the one knob. A query uses one thread too: about 8 ms for a short query against about 4 ms on all cores, well inside the 200 ms budget.

**Correctness.** `TestEmbedMatchesPureGoGolden` compares the ONNX Runtime embedder against vectors from the pure-Go pass (`internal/embedder/testdata/golden_vectors.json`) at 2, 8, 128, 256 and 512 tokens: cosine 1.000000000 everywhere, max abs diff ≤ 1.2e-7.

## Consequences

- **Existing indexes do not need a rebuild.** The vectors match, so `ModelName` stays `bge-small-en-v1.5` and the model-mismatch check does not fire. Checked on the test vault: an index built by the pure-Go binary, opened by the ONNX Runtime binary, gives identical query rankings and scores to a fresh build, and an incremental `riffle index` re-embeds 0 notes.
- **CGo is now required.** Building needs a C toolchain and `CGO_ENABLED=1`. The `CGO_ENABLED=0` cross-compile targets (`build-darwin-*`, `build-linux-*`) are gone; release binaries are built natively per platform (`make build-native`).
- **ONNX Runtime is a run-time dependency.** The binary does not link it; it loads `libonnxruntime` when the embedder starts, from `$RIFFLE_ONNXRUNTIME_LIB`, then Homebrew and `/usr/local/lib`, `/usr/lib`, then the loader's search path. A missing library fails with an error that names the variable. The single-binary story becomes "one binary plus ONNX Runtime".
- **Plain `go install github.com/allank/riffle@latest` no longer gives a working tool on its own.** It never embedded the model (that needs `make fetch-model` and `-tags embedmodel`), and now it also needs ONNX Runtime installed and a C toolchain.
- **The binary embeds `model.onnx` instead of `model.safetensors`.** Same size class (~127 MB); the release binary is about 2 MB smaller. `RIFFLE_MODEL_PATH` now points at `model.onnx`.
- **Per-process start-up is slower.** Creating the ONNX Runtime session costs about 70 ms warm, plus a one-time library load (about 230 ms cold). End-to-end `riffle query` on the test vault went from about 0.17 s to about 0.24 s warm, even though the embedding itself dropped from about 80 ms to about 8 ms. `riffle watch` and the MCP server pay this once per process.
- **Removed:** `internal/embedder/bert.go`, `internal/safetensors`, and the gonum dependency. The pure-Go pass stays in git history at `9046cff`.
- **The ADR-0002 addendum's optimisation leads are closed**; riffle#15 stays closed.

## Open questions

1. **Distribution route — decided 2026-12-18: a Homebrew formula in this repository** (`Formula/riffle.rb`), installed as a tap with `brew tap allank/riffle https://github.com/allank/riffle`. Not submitted to homebrew-core. It builds from the release tag against Homebrew's `onnxruntime`, embeds the model pinned by Hugging Face revision and sha256, and wraps the binary so `RIFFLE_ONNXRUNTIME_LIB` defaults to Homebrew's library. First release: v3.0.0. Each release needs the formula's `url` and `sha256` bumped. The options that were weighed, in the order they were proposed:
   - *Homebrew formula that `depends_on "onnxruntime"`* and builds natively. Fits the target user (macOS, Obsidian), Homebrew already ships a bottled ONNX Runtime 1.32, and the default library path already looks there. Linux users would use Linuxbrew or install ONNX Runtime from Microsoft's release tarball.
   - *Release archives that bundle `libonnxruntime`* (about 22 MB on macOS) next to the binary, found via an rpath-style lookup beside the executable. Self-contained, but Riffle then ships and has to update a third-party native library, and macOS needs both signed.
   - *Download ONNX Runtime on first run* into a cache directory. Smallest install, but it adds a network fetch to an offline tool, which the README argues against.
2. **ONNX Runtime version policy.** The binding (`onnxruntime_go` v1.29.0) requires ONNX Runtime API version 25 or later. CI pins 1.32.0 (`ORT_VERSION` in `ci.yml`). Decide whether to pin a range in the formula and test against Homebrew's version as it moves.
3. **CI** — resolved: the workflow installs Microsoft's `onnxruntime-linux-x64` 1.32.0 tarball and passed on #25.
4. **Start-up cost.** If the ~70 ms session creation matters for one-shot `riffle query`, options are caching the optimised graph on disk (`SetOptimizedModelFilePath`) or a lower graph-optimisation level. Either needs the golden-vector test to keep passing.
5. **Windows** was never a target and is still untested; `onnxruntime_go` supports it, with `onnxruntime.dll`.
6. **Public face still says "one Go binary".** `docs/assets/social-preview.svg` (and its PNG export, uploaded under the repository's social preview setting) and the live GitHub repository description carry the old claim. `docs/assets/GITHUB-SETTINGS.md` has reworded description options; the artwork and the live settings were left unchanged.
