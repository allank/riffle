# Embedder test data

`golden_vectors.json` holds BGE-small-en-v1.5 vectors produced by the
pure-Go forward pass (`internal/embedder/bert.go` at commit `9046cff`),
which ONNX Runtime replaced in ADR-0007. `TestEmbedMatchesPureGoGolden`
checks the ONNX Runtime embedder against them, so a pass means indexes built
by the pure-Go versions stay valid.

Inputs: a short query, the empty string, and prefixes of the README's
"The Hypothesis" section at 128, 256 and 512 tokens (the 512 case overflows
and is truncated, as Riffle does for long chunks). Token counts include
`[CLS]` and `[SEP]`.

The generator was a one-off test run against the pure-Go embedder before it
was deleted; regenerate by checking out `9046cff` if ever needed.
