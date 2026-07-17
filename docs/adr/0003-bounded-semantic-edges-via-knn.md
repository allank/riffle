# Discover semantic graph edges via k-NN against the note index, not corpus-wide pairwise comparison

**Status:** accepted

The v2 architecture draft specifies computing pairwise cosine similarity between *all* note embeddings on every dirty-node update to build semantic edges (`cosine > 0.75`, unbounded degree). This is O(N²) per incremental update, which contradicts the doc's own stated incremental cost model (O(depth + changed_files)) and Riffle's core marketed property (editing one note costs ~4-8 re-embeddings regardless of vault size). It also has no degree cap, unlike tag edges, which already got IDF-weighting specifically to prevent dense-clique distortion of PageRank — semantic edges had no equivalent safeguard.

We're fixing both with one mechanism: when a note is dirty, discover its semantic edges via a k-NN query against the note-level HNSW index (already built, O(log n)) instead of exhaustive pairwise comparison, capped at the top-K neighbors above the similarity threshold.

## Consequences

- Semantic edge discovery is bounded per dirty note, restoring the incremental cost guarantee.
- Semantic edge degree is bounded by K, giving PageRank the same protection against clique-driven distortion that tag edges already have via IDF-weighting.
- Trade-off accepted: a note's true nearest semantic neighbor in the full corpus could in theory fall outside its top-K approximate-nearest-neighbor results. Not considered a material risk at personal-vault scale.
