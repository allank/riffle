# Keep the single-file custom store; don't reintroduce SQLite

**Status:** accepted

The v2 architecture draft (`docs/riffle-architecture-v2.md`) specified SQLite (`modernc.org/sqlite`) for all structured metadata (notes, chunks, graph, FTS5, hygiene) alongside USearch for vectors. The shipped code (commit `1f013b3`) had already superseded this with a single-file, atomically-written custom store (header + node table + string heap + embedded pure-Go HNSW index).

We're keeping the single-file store. `modernc.org/sqlite` is pure-Go, so CGo-freeness isn't the deciding factor. The deciding factor is consistency: SQLite would still need a *separate* vector store alongside it (SQLite's own vector search, `sqlite-vec`, isn't fast enough at Riffle's scale), which reintroduces the cross-store desync problem the architecture debate spent two rounds on (orphaned USearch vectors with no rollback, requiring query-time join validation and periodic compaction). The current single-file design avoids that entire bug class by construction — one atomic write, one file, no split-brain state possible.

## Considered options

- **SQLite + USearch/HNSW** — production-grade components, but two write paths and a real, already-identified desync failure mode. Main benefit: FTS5's native `bm25()` and ad-hoc SQL inspectability.
- **Single custom file (chosen)** — extend the existing format with a small pure-Go BM25 index and in-memory graph structures. The "wheel" being avoided is a full-text inverted index (small, well-understood), not a database engine.

## Consequences

- Full-text search (BM25) and graph traversal (PageRank, subgraph queries) must be hand-implemented in Go rather than delegated to SQLite.
- Lose SQLite's ad-hoc inspectability (opening the index with a generic DB browser) as a debugging convenience.
- `riffle graph <note-id>` and hygiene aggregation become in-memory operations over loaded structures rather than SQL queries — fine at personal-vault scale (thousands, not millions, of notes).
