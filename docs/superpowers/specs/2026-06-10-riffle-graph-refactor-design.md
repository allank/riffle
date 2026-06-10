# Riffle Graph Refactor — Design Spec

**Date:** 2026-06-10  
**Status:** Approved  
**Author:** Design session (Allan Kent + Claude)

---

## Overview

Refactor Riffle from a folder-level semantic index into a multi-granularity knowledge graph over a markdown vault. The core change is generalising the current "folder node" abstraction to a typed `Node` (folder, file, chunk), building a graph over those nodes using structural signals (wikilinks, tags) and classical ML (LDA topic modelling), and using Personalised PageRank (PPR) to produce routing signals alongside direct search hits.

**Constraints:**
- Offline-only. No GPU, no external API calls. MiniLM via ONNX Runtime (CPU) is retained.
- Pure-Go where possible. New packages (LDA, graph, parser, chunker) have no CGo.
- Backward compatible output. `riffle query` plain output is unchanged; new fields are additive.
- Single binary distribution preserved.

---

## 1. Core Abstraction — The Node Model

Every indexed entity is a `Node` with a `Kind`:

```go
type NodeKind uint8
const (
    KindFolder NodeKind = iota
    KindFile
    KindChunk
)

type Node struct {
    ID       uint32
    Kind     NodeKind
    Path     string   // relative to vault root; chunks: "path/file.md#Heading-Text"
    ParentID uint32   // file→folder, chunk→file; root folders have ParentID=0
    Hash     [32]byte // Merkle hash
}
```

Embeddings and topic distributions are stored in the index files, not the struct.

### Summary Construction per Kind

| Kind | Summary content |
|---|---|
| `KindFolder` | Unchanged from current: path + child filenames + first 5 lines per file |
| `KindFile` | Path + title (H1 or filename) + first 500 tokens of body |
| `KindChunk` | Heading + full section content (up to 512 tokens) |

### Chunking Strategy

Files are split at heading boundaries (`##`, `###`). Chunks below ~50 words are merged into the previous chunk. Maximum 512 tokens. Chunk path format: `path/to/file.md#Heading-Text` — stable as long as the heading name doesn't change.

---

## 2. Index Format

Two files in `.riffle/`, split along lifecycle boundaries.

### `.riffle/index.bin` — rebuilt incrementally on every `riffle index`

```
Header
├── Magic, Version, BuildTime, RootHash
├── NodeCounts: folder_count, file_count, chunk_count
└── ExtList

Node Table (all kinds, fixed-stride)
└── per entry: ID, Kind, ParentID, PathHash, MerkleHash, PathOffset, VectorID, MTime

String Heap (null-terminated paths)

Structural Edge List
├── EdgeContains  (folder→file, file→chunk)
├── EdgeLink      (resolved [[wikilinks]] and [md](links))
└── EdgeTag       (files sharing frontmatter tags; weight = Jaccard similarity)

HNSW Blob (covers all node IDs: folders, files, chunks)
```

### `.riffle/topics.bin` — written only on `riffle index --retrain-topics`

```
Header
├── TopicCount (K, default 50), VocabSize, FileCount, TrainedTime
└── VaultDriftScore (reserved for future threshold-based auto-retrain)

LDA Model
└── Topic-word matrix: float32[K × vocab]

Per-file Topic Distributions
└── file_node_id → float32[K]

Topic Edge List
└── EdgeTopic: file_a → file_b, weight = 1 − normalised_KL_divergence
    (only edges with weight ≥ min_edge_weight, default 0.3)
```

**Folder topic distributions** = weighted average of file children (no separate inference).  
**Chunk topic distributions** = inherited from parent file.

**Migration**: version field in header triggers re-index prompt on format mismatch. No silent corruption.

---

## 3. Graph Construction

### Pass 1 — Structural Edges (every `riffle index`, incremental)

- `EdgeContains` — emitted by the walker as it descends. Free.
- `EdgeLink` — markdown parser scans changed files for `[[wikilinks]]` and `[text](url)`. Resolved to node IDs via path lookup. Unresolvable links stored as dangling (not errors).
- `EdgeTag` — frontmatter `tags:` extracted per file. Files sharing tags get edges; weight = Jaccard similarity of tag sets. Only files with at least one tag participate.

Only edges touching changed nodes are recomputed; the rest carry forward.

### Pass 2 — Topic Edges (`riffle index --retrain-topics` only)

- LDA trained on file nodes via pure-Go Gibbs sampler (K=50 topics, configurable).
- Vocabulary: TF-IDF weighted unigrams, stop words and Obsidian punctuation stripped.
- Topic edges: pairs of files with KL-divergence below threshold get `EdgeTopic` with weight `1 − normalised_KL`. Only edges ≥ 0.3 stored.
- Written to `topics.bin`, not `index.bin` — structural edges survive a retrain.

### Edge Weight Normalisation (configurable)

| Edge type | Default base weight |
|---|---|
| `EdgeLink` | 1.0 |
| `EdgeTag` | 0.8 |
| `EdgeTopic` | 0.6 |

---

## 4. Query Pipeline — PPR Routing

Five stages, applied identically for `riffle query` and `riffle graph`:

1. **Embed query** — MiniLM produces a 384-dim vector (unchanged).

2. **HNSW candidate retrieval** — search across all node kinds, return top-50 candidates with cosine similarity scores. (50 is a hardcoded internal constant; tunable in a future config iteration.)

3. **Topic affinity boost** *(only if `topics.bin` exists)*  
   `combined = 0.8 × vector_sim + 0.2 × topic_sim`  
   Topic similarity = cosine on 50-dim LDA distributions.

4. **Personalised PageRank (PPR)**  
   ```
   seed(v) = combined_score(v)  for candidates, 0 elsewhere
   PPR(v)  = (1−α) × Σ_u  w(u,v) × PPR(u) / deg(u)  +  α × seed(v)
   ```
   `α = 0.15` (restart probability). ~20 power-iteration steps. Pure Go, no solver dependency.  
   PPR surfaces nodes that are both *similar to the query* and *central in the local neighbourhood* of relevant content.

5. **Output assembly**  
   - `hits` — top-K nodes by PPR score, all kinds, sorted descending  
   - `route` — folder nodes only; score = sum of PPR scores of contained descendants

**Future**: if hard constraints are needed (e.g. "only route through `#canonical` nodes"), PPR objective becomes a constrained QP — OSQP is the natural upgrade path at that point.

---

## 5. Command Surface

### Modified commands

**`riffle query <text>`** — unchanged signature, PPR-upgraded internals.

```
# plain (default, backward compatible)
security/oauth2/token-refresh.md#Rotation
security/oauth2/token-refresh.md
security/oauth2/

# --format json gains route field
{ "hits": [...], "route": ["security/oauth2", "projects/auth-service"] }
```

New flags: `--route` (show route section in plain output), `--kinds folder|file|chunk` (filter result kinds).

**`riffle index`** — gains `--retrain-topics` flag. Runs LDA pass 2 after normal incremental update.

### New commands

**`riffle graph <text>`** — subgraph JSON for UI / MCP consumption.
```bash
riffle graph "OAuth token refresh" --depth 2 --top 10
```
`--depth` controls neighbourhood hop count (default 1).

**`riffle related <path>`** — seeds PPR at a file node, returns graph neighbourhood ranked by proximity.
```bash
riffle related security/oauth2/token-refresh.md
# pkce-flow.md (link, 1.0)
# session-storage.md (topic, 0.73)
```

### MCP server additions (`riffle watch`)

Two new tools:
- `riffle_graph` — same as CLI `riffle graph`, returns JSON subgraph
- `riffle_related` — same as CLI `riffle related`

### `config.toml` additions

```toml
[graph]
link_weight     = 1.0   # EdgeLink base weight
tag_weight      = 0.8   # EdgeTag base weight
topic_weight    = 0.6   # EdgeTopic base weight
topic_k         = 50    # LDA topic count
ppr_alpha       = 0.15  # PPR restart probability
ppr_steps       = 20    # power iteration steps
min_edge_weight = 0.3   # prune topic edges below this
```

---

## 6. LDA Lifecycle

- **Normal index run**: LDA is not touched. New/changed files get MiniLM embeddings; structural edges recompute for changed files. If `topics.bin` exists, changed files get topic distributions inferred from the existing model via LDA forward inference (multiply the document's bag-of-words against the topic-word matrix — fast, no retraining).
- **`--retrain-topics`**: full LDA retrain on all file nodes. Topic edges recomputed. `VaultDriftScore` reset.
- **Future (v-next)**: track a vault drift score (fraction of file nodes changed since last retrain). Auto-trigger LDA retrain when drift crosses a configurable threshold.

---

## 7. Package Changes

### New packages

| Package | Responsibility |
|---|---|
| `internal/chunker` | Split markdown files at heading boundaries into chunk nodes |
| `internal/lda` | Pure-Go Gibbs sampler — train, infer, serialise/deserialise topic model |
| `internal/graph` | Edge construction (link, tag, topic), PPR walker, subgraph extraction |
| `internal/parser` | Markdown wikilink + frontmatter tag extraction |

### Modified packages

| Package | Change |
|---|---|
| `internal/store` | Redesigned node table (multi-kind); two-file format (index + topics) |
| `internal/indexer` | Extended to index file + chunk nodes alongside folders |
| `internal/walker` | Yields files as well as directories; feeds chunker |
| `internal/summary` | Generalised: folder summary unchanged; adds file + chunk constructors |
| `internal/merkle` | Extend file-level hashing (directory logic unchanged) |
| `internal/vector` | HNSW extended to more node IDs; API surface unchanged |
| `internal/output` | New formatters: hits+route dual output, graph JSON |
| `internal/mcpserver` | Two new MCP tools |
| `internal/config` | Gains `[graph]` section |

### Unchanged packages

| Package | Reason |
|---|---|
| `internal/embedder` | MiniLM is node-agnostic — feed it any text string |
| `internal/tokenizer` | No change |
| `internal/watcher` | FSEvents/inotify, no change |

### New command files

- `cmd/graph.go`
- `cmd/related.go`

### Modified command files

- `cmd/index.go` — `--retrain-topics` flag
- `cmd/query.go` — dual output assembly, `--route` and `--kinds` flags

---

## 8. Phasing

### Phase 1 — Node abstraction + file/chunk indexing
Refactor store and indexer around the Node model. Add chunker and parser. `riffle query` gains file/chunk hits. No graph yet.

### Phase 2 — Structural graph + PPR routing
Add graph package. Build EdgeContains, EdgeLink, EdgeTag. Implement PPR walker. `riffle query` gains route output. Add `riffle related`.

### Phase 3 — LDA + topic edges
Add LDA package. `riffle index --retrain-topics`. Topic edges in graph. `riffle graph` command.

### Phase 4 — MCP + config
New MCP tools. `[graph]` config section. Drift score groundwork.
