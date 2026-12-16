# Riffle whole-project review — 2026-12-16

**Scope:** whole repository at `6430d3e` (`main`), reviewed against `AGENTS.md`, `README.md`, `docs/riffle-prd.md` and `docs/adr/0001`–`0004`.
**Reviewer:** Claude Opus 5.5 (Claude Code), at the owner's request.
**Method:** read every non-test Go file plus the test inventory; ran the suite (unit, `-race`, `-tags integration`, `go vet`, `gofmt -l`, coverage); built a dev binary and exercised it against a synthetic vault to confirm suspected bugs; measured the store and graph hot spots with a throwaway benchmark in a scratch copy of the repo (5,000 synthetic notes, 20,000 chunks, random vectors). No code in this repo was changed.

**Severity scale:** **Critical**: silently wrong results for common vaults. **High**: wrong behaviour or a broken contract that users or agents will hit. **Medium**: a real defect with narrower reach, or a performance problem that scales badly. **Low**: hygiene, polish, latent risk.

"Confirmed" means reproduced against a built binary or a test run. Everything else comes from reading the code.

---

## Summary

The core idea is carefully reasoned and well documented in the ADRs: chunk-level hybrid recall, RRF fusion, a bounded additive PageRank nudge. The code is readable and heavily commented. The unit suite is fast and race-clean. The single-file store's atomic tmp+rename write holds up as ADR-0001 intends.

The problems sit at the edges, where the walker meets a real filesystem, where the parser meets real Obsidian notes, and where the CLI meets an agent:

1. **The walker loses notes.** Notes at the vault root are never indexed, and one repeated symlink can stop the walk of every later sibling directory. Both confirmed.
2. **The docs don't match the code.** The PRD describes v1. The v2 architecture doc that the code cites is not in the repo. The "HNSW" index is always a flat index at runtime. The agent output contract changed (murli JSON envelope) without an ADR or README update.
3. **The graph is polluted.** Empty notes alias vector ID 0 and get weight-1.0 semantic edges to an unrelated note. Wikilinks with `.`, `!` or `?` in the target are dropped. Tag edges grow as O(df²). All confirmed or measured.
4. **There is no CI, and the integration tests have been failing since the murli switch.**
5. **The repo is public with no LICENSE file** (flagged only; see §4).

### Test result at a glance

| Run | Result |
|---|---|
| `go test ./...` (fresh checkout, model not fetched) | 14 packages pass; **`internal/tokenizer` FAILS** (needs `data/tokenizer.json`; it doesn't skip the way `internal/embedder` does) |
| `go test ./...` after `make fetch-model` | **All 15 packages pass**, 3.5 s wall |
| `go test -race ./...` | **Pass**, 26.6 s wall |
| `go vet ./...` | Clean |
| `gofmt -l .` | 5 files unformatted: `internal/embedder/bert.go`, `internal/mcpserver/server.go`, `internal/mcpserver/stdio.go`, `internal/parser/parser.go`, `internal/vector/vector.go` |
| `go test -tags integration .` (model env vars set) | **Both FAIL.** `TestEndToEnd` expects pre-murli `key=value` output and gets the JSON envelope. `TestWatchEndToEnd` panics at `watch_integration_test.go:139` reading `st["dirs"]`, a v1 field. |
| Coverage | `cmd` 0%, `vector` 21%, `watcher` 56%, `safetensors` 66%, `store` 70%; everything else 75–93% |

---

## 1. Architecture: code vs ADRs and PRD

### A1 — High: the vector index is always flat; HNSW never runs in production

`vector.New` picks HNSW only when the caller's *expected* size is ≥ 2000 (`internal/vector/vector.go:527-540`). Both index builders pass `1000`: `cmd/index.go:161,165` and `internal/indexer/indexer.go:156,160`. `Load` restores whatever type the file recorded, so readers that pass `5000` still get a flat index back. Confirmed: a reloaded store reports `ChunkVector.Type() == "flat"`.

This contradicts:

- **ADR-0003**, which justifies k-NN discovery as "the note-level HNSW index (already built, O(log n))". With a flat index, each k-NN query is a full scan plus a full sort, so a full build is O(N² log N). That is the cost ADR-0003 rejected. Measured: `BuildGraph` takes **15.6 s** for 5,000 notes, almost all of it in semantic k-NN.
- **README**, which repeats "chunk-level HNSW" in the `query` section, "How the Index Works" and the colophon.

Flat brute force is probably the *right* choice at personal-vault scale: it is exact, and query-time chunk search over 20k chunks costs milliseconds. But that is an undocumented decision. The HNSW code is also untested (21% package coverage) and has latent bugs that would surface if it were switched on: `Search` returns at most `efSearch = 32` results, so `candidateK = max(top*4, 20)` is truncated for `top > 8`; `Add` stores the caller's slice without copying it; `flatIndex.Get` is a linear scan (`vector.go:47-54`) and is called once per note and once per chunk during carry-over.

**Needs a new ADR:** "Flat brute-force vector search at personal-vault scale" (or wire in HNSW properly), plus an ADR-0003 addendum that restates the real cost of semantic-edge discovery.

### A2 — High: the agent output contract changed without an ADR

Since `6d3ca65` (murli integration, 2026-05-23), the output mode depends on whether stdout is a TTY, not on `--format`:

- **TTY:** the human text (plain paths for `query`, `key=value` for `status`).
- **Not a TTY (every agent, pipe or subprocess):** always a JSON envelope `{"status":"ok","result":{...}}` on stdout, with errors as JSON on stderr. `--agent` forces this mode.

The PRD (§5, "LLM Mode (default)… one result per line") and the README ("The Output Design Decision": "default output mode is deliberately terse… one path per line") both promise the opposite. `--format plain|json|yaml` is parsed and then ignored (`cmd/query.go:73` sets `cfg.Format`; nothing reads it). Confirmed: non-TTY `--format plain` and `--format yaml` both emit JSON, and TTY `--format json` emits plain paths.

**Needs a new ADR:** "CLI output mode is chosen by TTY detection / `--agent`; the agent contract is the murli JSON envelope." The decision record should also settle whether `--format` is kept (and wired up) or removed, and whether agents should ever get the token-cheap plain-path list the README advertises.

### A3 — High: the governing design docs are missing or stale

- `docs/riffle-prd.md` (v0.4, "Status: Draft") describes the **v1** product: folder-level summaries, USearch over CGo, ONNX Runtime, Bubble Tea/Glamour, a mmap-able fixed-stride node table, and `riffle diff` / `riffle explain` commands that don't exist. Its Non-Goals rule out file-level retrieval and watch mode, both of which have shipped. It reads as current but contradicts almost every ADR.
- `docs/riffle-architecture-v2.md` is cited by ADR-0001, the README ("Upgrading" section) and six code comments (for example `internal/indexbuild/indexbuild.go:306`, `internal/store/store.go:42,184`). **It is not in the repo.** `docs/riffle-prior-art-and-positioning.md` (cited at `indexbuild.go:28`) is also missing.

An agent or contributor following AGENTS.md ("read `docs/adr/`") and the code comments reaches dead links, and the one product doc that is present is the wrong one.

**Recommendation:** commit the v2 architecture doc (or a v2 PRD), and mark `riffle-prd.md` as superseded at the top. Don't silently rewrite it, because the ADRs refer to it by version.

### A4 — Medium: the ADR-0002 addendum says work was ported that wasn't

The 2026-07-18 addendum says the raw-slice rewrite was "**Ported to `internal/embedder/bert.go`: riffle#15**". The code still uses the bounds-checked accessors (`bert.go:143` uses `At`, `bert.go:214` uses `y.Set(i, j, y.At(i, j)+b[j])`). Issue #15 is still **open**, and the README's "Performance, honestly" section says the optimisation is "planned but not done yet". Three sources, two different stories. Fix the addendum to say "to be ported (riffle#15)".

### A5 — Medium: semantic edges go stale in one direction (undocumented trade-off)

`BuildGraph` (`internal/indexbuild/graph.go:261-289`) re-runs k-NN only for dirty notes and carries over edges for every other note:

- A **new** note gets edges *to* existing notes, but no existing note ever gains an edge *to* the new note until that existing note is edited.
- When a note's content changes, every unchanged note's edge *to* it keeps its old weight, even if similarity has since dropped below 0.75.
- In-degree is uncapped (the comment on `graph.go:11-19` acknowledges this).

Traversal is bidirectional, so `riffle graph` hides some of this. PageRank is directional and does not. Over months of incremental use, centrality drifts away from what a `--full` rebuild would produce.

**Needs:** an ADR-0003 addendum that accepts the drift, or a policy such as "re-run k-NN for the dirty notes' previous neighbours too", or a periodic full graph rebuild.

### A6 — Medium: tag edges have no degree cap, so edge count grows as O(df²)

`BuildTagEdges` (`graph.go:104-159`) emits an edge for every ordered pair of notes that share a tag. IDF weighting lowers each edge's *weight*. It does not reduce the edge *count*, so ADR-0003's claim that tag edges "already got IDF-weighting specifically to prevent dense-clique distortion" covers PageRank mass but not cost. Measured on the synthetic vault (5,000 notes), where one tag sits on 40% of notes (think `#daily` or `#meeting`):

| Metric | 50 tags × 100 notes each | Same, plus one tag on 40% of notes |
|---|---|---|
| Edges | 495,000 | **4,576,344** |
| Index size | 48.8 MB | **134.5 MB** |
| `Save` | 26 s | **54 s** |
| `Open` | 0.95 s | 7.4 s |
| Incremental `BuildGraph` (1 dirty note) | 2.2 s | **18.3 s** |
| `ReachedVia` for one query's 5 results | 185 ms | **1.8 s** |

**Needs a decision (ADR):** cap tag edges per note at top-K by weight, skip tags above a df ceiling, or model each tag as a hub node.

### A7 — Low: the directory Merkle tree is computed but never used

The walker builds a full bottom-up directory Merkle tree (`internal/walker/walker.go:234-266`). The fast-skip that would consume it (`Config.IsUnchanged`, `walker.go:290`) is never set by either caller, and `Store.SetRootHash` is never called. Change detection is purely per note (path+mtime+size), and README "Why Merkle Hashing?" correctly describes it that way. The PRD §6.2 ("O(depth) re-embeddings") and the `riffle index` agent description ("bottom-up Merkle Tree propagation for incremental O(1) change detection", `cmd/index.go:36`) describe the unused design. Either delete the tree or record per-note hashing as the decision.

### A8 — Low: the CLI and watch build paths have already diverged

The `indexbuild` package comment acknowledges that `cmd/index.go` and `indexer.Manager.Reindex` are two independent "Reindex-shaped" implementations. They now differ in behaviour: watch ignores `[index] ext` and `concurrency` and has no `--ext`/`--depth` flags (see C10). A single build function would prevent the next divergence.

### New ADRs that should exist (summary)

1. Flat vector search at personal-vault scale, or a fixed HNSW (A1).
2. The CLI output contract: TTY detection plus the murli JSON envelope; the fate of `--format` (A2).
3. Tag-edge fan-out cap (A6).
4. Semantic-edge carry-over and staleness policy, as an ADR-0003 addendum (A5).
5. Per-note hashing instead of the directory Merkle tree (A7).
6. The hand-rolled MCP server: protocol version, transport scope, authentication and Origin policy (see C14 and D3).

---

## 2. Correctness and code quality

### C1 — Critical: notes at the vault root are never indexed (confirmed)

`walker.go:163-165` returns early when `rel == "."`, before the directory's files are read, so the root directory's own files never get a `dirInfo`. Reproduced with a vault of `root.md` and `a/n.md`: `changed=1` and only `a/n.md` is indexed. Many Obsidian vaults keep home pages, MOCs and inbox notes at the root.

### C2 — High: one symlink can stop the rest of the walk (confirmed)

For a symlink to a directory, the callback returns `filepath.SkipDir` when the target's inode has already been seen (`walker.go:153-156`). The same happens when a symlink's name matches an exclude or exceeds the depth limit (`walker.go:168-174`). To `WalkDir` a symlink is a *non-directory* entry, and `SkipDir` returned for a non-directory **skips all remaining entries in the parent directory**. Reproduced: a vault with `link1` and `link2`, both pointing at `security/`, indexed **0 notes**. `link2` sorts before `projects/`, `security/` and `zzz/`, which were all skipped.

Symlinked directories are also not followed recursively: only their top-level files are read, via `os.ReadDir`. That doesn't meet PRD decision #2 ("follow with cycle detection").

### C3 — High: cancelling a walk mid-flight can panic, and watch shutdown is not graceful

When `ctx` is cancelled, the walk goroutine returns from inside the dispatch loop (`walker.go:282-301`) without calling `wg.Wait()`. The deferred `close(results)` then runs while workers may still be in `select { case results <- result: case <-ctx.Done(): }`. A send on a closed channel panics even inside `select` if that case is chosen. In `riffle watch`, SIGINT/SIGTERM cancels the context during an in-progress reindex (`cmd/watch.go:183-185`), and `runWatch` then returns without waiting for the reindex goroutine. The README promises "finish any in-progress re-index, write the index, exit 0". The actual behaviour is "abort, possibly panic". `riffle index` has no cancellation wired up (cobra's default background context), so it isn't affected.

### C4 — High: notes without an embedding alias vector ID 0 and get bogus edges (confirmed)

`AddNote` leaves `noteVID = 0` when `r.NoteVector == nil` (`internal/indexbuild/indexbuild.go:53-57`). That happens for every empty or frontmatter-only note, whose summary is empty. `CarryOverNote` does the same when `Get` fails (`indexbuild.go:111-117`, and for chunks at `:130-136`). Vector ID 0 belongs to a real note, so:

- `BuildSemanticEdgesForDirty` calls `s.Vector.Get(0)` for the empty note and gives it the real note's neighbours.
- `vidToNote` (`graph.go:173-176`) is overwritten by the last vectorless note, so edges *to* the real owner of ID 0 are attributed to an empty note.

Reproduced: two empty notes each got a **weight-1.0 semantic edge** to an unrelated note. This pollutes `riffle graph`, PageRank and `reached_via`. Empty "Untitled.md" notes are common in Obsidian.

### C5 — High: `riffle index --exclude` ignores relative paths (confirmed)

The walker only glob-matches basenames (`walker.go:385-392`). The flag help on both `index` and `watch` says "Directory names **or relative paths**", and the watcher does support relative paths (`internal/watcher/watcher.go:83-102`). Reproduced: `riffle index . --exclude work/monorepo` still indexed `work/monorepo/excluded.md`. In `watch`, an excluded subtree is not *watched* but is still *indexed* on every reindex.

### C6 — High: wikilinks containing `.`, `!` or `?` are dropped (confirmed)

`extractWikiLinks` splits the body into sentences with `[^.!?\n]+…` (`internal/parser/parser.go:56`) and only then matches `[[…]]` within each sentence (`parser.go:269-294`). A link target containing sentence punctuation is cut in half and never matched. Reproduced: `[[v1.2 notes]]` (target exists) produced no explicit edge, and `[[What is X?]]` (target missing) wasn't counted as broken. The note was reported `isolated`. Embeds such as `![[diagram.png]]` are lost the same way. These are not edge cases in Obsidian: version numbers, "St. Louis", questions as titles and every attachment embed are affected.

Related, lower-impact resolution gaps (some already noted in code comments): `[[Note#Heading]]` and `[[folder/Note]]` never resolve; frontmatter `aliases` aren't parsed even though the README says they are; inline `#tags` in the body are ignored.

### C7 — Medium: the parser doesn't know about fenced code blocks (confirmed)

A `# comment` line inside a fenced bash block is treated as a heading (`parser.go:201`). Reproduced: a query returned `relevant_chunk: "not a heading"`, which came from inside a code fence. That one line also moves the chunk boundary and can become the note's title. Wikilinks inside code are extracted too.

### C8 — Medium: `chunk_text` is read live from disk using byte offsets stored at index time

`ReadChunkText` slices the *current* file with the offsets recorded at index time (`indexbuild.go:297-303`). If a note was edited after the last index (normal for CLI use without `watch`), the result returns the wrong span, half-words or text from another section, with no signal to the caller. The only guard is a bounds check. Cheap fix: compare the file's current mtime/size with `Node.MerkleHash` and return empty text or a `stale: true` flag.

### C9 — Medium: `--format` and the config `[defaults]` are ignored; exit codes depend on the TTY (confirmed)

- `--format` does nothing (see A2). `cfg.Format`, `cfg.Pretty` and `cfg.Relative` are loaded and never read, so README "Configuration" documents three dead keys.
- With a TTY, murli's `Execute` wraps *every* error as `command_error`, **exit 1**, and replaces the command's own suggestion with the generic "Check command usage with --schema or --help." Confirmed: a missing index exits 1 with that hint. Without a TTY, the same missing index exits **2** with `recoverable: false`, even though running `riffle index` fixes it. The README's "0 success, 1 no results, 2 error" holds only without a TTY, and only partly.

### C10 — Medium: `riffle watch` ignores `[index] ext` and `concurrency`

A fresh `watch` builds with `[".md"]` regardless of config (`internal/indexer/indexer.go:146`), always uses `runtime.NumCPU()` (`indexer.go:175`), and `indexer.Options` (`cmd/watch.go:82`) has no Ext or Concurrency field. It does inherit the ext list from an existing index, which hides the problem when `riffle index` ran first.

### C11 — Medium: oversized fields write a corrupt index

The store writes a count, then writes the items without checking the count fits its field:

- Tag count as `uint8` (`internal/store/store.go:367`): a note with more than 255 tags wraps the count.
- Extension count as `uint8` (`store.go:331`).
- Every string length as `uint16` (`store.go:560-566`): headings, wikilink targets and wikilink contexts. The context is "±1 sentence", and in an unpunctuated paragraph, table or pasted log a sentence can exceed 64 KB.

In each case all the bytes are still written, so the next `Open` misparses. `riffle index` silently treats an unreadable index as absent and rebuilds. `riffle watch` only rebuilds on `ErrNotExist`/`ErrUnsupportedVersion`, so it refuses to start with `load index: …` until the user runs `riffle clean`. `readFrom` also trusts counts from the file (`make([]Node, NoteCount)`, edge and chunk counts), so a corrupt file can trigger a huge allocation instead of a clean error.

### C12 — Medium: long passages are silently truncated before embedding

The merge rule keeps merging while the current chunk is under 50 words (`parser.go:253`), and a single long paragraph is never split, so chunks can run well past 400 words. `Embed` truncates at 512 tokens (`internal/embedder/embedder.go`, `tok.Encode(text, 512)`), so the tail of a long chunk is never represented semantically. BM25 still covers it. Nothing flags this.

### C13 — Medium (performance): the store does unbuffered, per-value I/O

`Save` passes the raw `*os.File` to `writeTo` (`store.go:311-317`). The flat index writes **each float32 with its own `binary.Write`** (`vector.go:90-94`), which costs a reflection call and a `write(2)` syscall per value. BM25 postings and graph edges are written the same way. Measured: a 49 MB index (5,000 notes, 20,000 chunks) takes **26 s to save** and about 1 s to open. `watch` rewrites the whole file after every debounced change, and every 30 s in polling mode (C17). Wrapping the file in a `bufio.Writer`/`bufio.Reader` and bulk-writing vector slices should bring this down by orders of magnitude.

### C14 — Medium (security): the HTTP MCP server has no Origin check or auth

`POST /mcp` (`internal/mcpserver/server.go:107-141`) accepts any request. The MCP Streamable HTTP spec requires servers to validate `Origin` to prevent DNS-rebinding attacks. Without that check, a web page the user visits can rebind a hostname to `127.0.0.1:7424` and read query results, which means vault content. Non-loopback binds only log a warning. The `watch --schema` example is `riffle watch . --listen :8080`, which **binds every interface** (see D6). There is also no request-size limit (`http.MaxBytesReader`).

### C15 — Medium (performance): semantic-edge build and carry-over scale quadratically

- Full build: one flat k-NN (full scan and sort) per note. **15.6 s at 5,000 notes**, growing as N².
- Incremental with one dirty note: `CarryOverSemanticEdges` scans *all* existing edges once per unchanged note (`graph.go:225-251`, called at `:278-284`), which is O(notes × edges) with tag edges included in the scan. **2.2 s** at 495k edges and **18.3 s** with a common tag, for one edited note. That defeats README's "editing one note costs re-embedding that note… regardless of vault size" for everything after the embedding step.
- `ChunksForNote` (`store.go:262-270`) and the wikilink loop in `CarryOverNote` (`indexbuild.go:146-150`) are also linear per note. Measured at about 150 ms for 5,000 notes, so acceptable for now.

Index the edges by source once per build and these drop to linear.

### C16 — Medium (performance): query-time work is O(edges) per result

`ReachedVia` calls `bfsFrom`, which **rebuilds the whole adjacency map from `s.Edges` on every call** (`internal/indexbuild/subgraph.go:155-164`). It runs once per result. `recallByChunk` builds a `chunkByVID` map over every chunk on every query (`indexbuild.go:378-381`), and `centralityLogRange` scans every node twice per query (once in `fuseRRF`, once per `ReachedVia`). Measured: 185 ms per 5-result query at 495k edges, **1.8 s** at 4.6M edges. That is above the PRD's <200 ms target before the embedding cost (~150 ms per ADR-0002) is added. In `watch` mode these structures can be built once per index swap.

### C17 — Low: watcher behaviour

- Polling mode sends a reindex signal every 30 s unconditionally (`watcher.go:198-209`), which means a full walk, graph rebuild and 26 s-class save even when nothing changed. It never tries to return to events mode.
- Any event triggers a reindex, including non-matching extensions, `.DS_Store` and editor swap files.
- README says "inotify / FSEvents". On macOS fsnotify uses **kqueue**, which holds a file descriptor per watched file. That explains the EMFILE-to-polling fallback that large vaults will hit.

### C18 — Low: errors are swallowed in the walker

Unreadable directories are skipped silently (`walker.go:139-141,185-187`). An unreadable file is indexed as an empty record with a valid hash, so it isn't retried until its mtime changes (`walker.go:339-342`). Embedding errors drop a chunk silently (`walker.go:366-370`). A count of skipped or failed files in the `index` result would make these visible.

### C19 — Low: other correctness and hygiene items

- `status` hard-codes `stale_entries: 0` and `relative_paths: true` (`cmd/status.go:90-92`, `indexer.go:289`), but the agent schema describes the field as "count of stale entries waiting for re-index".
- `riffle clean` walks up from CWD and deletes the *nearest ancestor's* `.riffle` with no confirmation. Its agent metadata says `Idempotent: true`, but a second run errors with "no .riffle index found".
- `Save` doesn't `fsync` before `rename`, so a crash can leave a zero-length index on some filesystems.
- Note IDs follow Go map iteration order (`walker.go:282`), so two identical builds produce differently ordered files. That makes debugging and diffing harder.
- Gonum oversubscription: the walker runs NumCPU goroutines, each calling gonum, which starts its own parallel-matmul goroutines. The ADR-0002 addendum measured gonum dispatch at 40–55% of runtime. Worth benchmarking with gonum's parallelism disabled while indexing.

### C20 — Low: code quality

- The HTTP and stdio MCP servers duplicate the tool list and every handler verbatim, about 150 lines (`server.go:143-299`, `stdio.go:101-235`). Extract one dispatcher.
- Dead code: `output.WriteJSONQuery`, `output.WriteIndexLLM`, `Store.SetRootHash`, `Store.AddEdge`, `walker.Config.IsUnchanged`, and in practice the whole HNSW implementation.
- Stale comments: `store.Node.CentralityScore` says "Not yet applied at query time" (it is); `store.WikiLink` and `parser.WikiLink` say "not yet turned into a graph edge" (they are).
- Run `gofmt -w` on the 5 files listed above.

---

## 3. Tests

### Result

See the table in the summary. Short version: **unit and race suites green, integration red, no CI.**

### T1 — High: there is no CI, and the integration tests have failed unnoticed since May

The repo has no `.github/` directory. `make test` runs `go test ./...` without `-tags integration`, so `TestEndToEnd` and `TestWatchEndToEnd` have probably been failing since the murli switch (`6d3ca65`, 2026-05-23) or the v3 store pivot. `TestEndToEnd` asserts on `indexed path=… skipped=0` text; `TestWatchEndToEnd` reads `riffle_status.dirs`. A minimal workflow (fetch the model with a cache, then `go test ./...`, `-race`, `-tags integration`, and `gofmt -l`) would have caught this, plus the gofmt drift.

### T2 — High: the `cmd` package has 0% coverage, and that's where the contract bugs are

C5 (exclude wiring), C9 (`--format`, exit codes), C10 (watch ignores config) and A2 (output envelope) all live in `cmd/`. The two best ways to cover it: rewrite the integration tests to assert on the JSON envelope (and on TTY output via a pty), or test the cobra commands in-process with injected stdout/stderr.

### T3 — High: the walker has no tests for real filesystem shapes

Missing: notes at the vault root (C1), symlinks (one, two pointing at the same directory, a cycle) (C2), relative-path excludes (C5), and context cancellation mid-walk, ideally under `-race` (C3). Each would have caught a confirmed bug.

### T4 — Medium: graph and parser edge cases

- **indexbuild:** notes with no note vector (C4); the direction of semantic-edge carry-over (A5); large tag fan-out (A6); `ReadChunkText` after the file changed (C8).
- **parser:** link targets containing `.`, `!` or `?`, embeds `![[…]]`, `[[a#b]]`, `[[dir/a]]`, fenced code, CRLF frontmatter, and paragraphs over 400 words.

### T5 — Medium: the store and vector packages are thinly tested

`vector` is at 21%: HNSW is essentially untested. `store` has no round-trip test for oversized fields (C11) and no fuzz test for `Open`. `go test -fuzz` over `readFrom` would quickly find the unbounded allocations from corrupt counts.

### T6 — Medium: MCP protocol coverage

There are no tests for `ping`, notifications other than `initialized`, batched requests, tool errors as `isError` results, the Origin check, or protocol-version negotiation (see D3).

### T7 — Low: inconsistent model-dependent skips

`internal/tokenizer` tests hard-fail without the model, while `internal/embedder` skips. The integration `skipIfNoModel` checks only `RIFFLE_MODEL_PATH`, but `loadEmbedder` requires both env vars, so setting only one fails confusingly instead of skipping.

### T8 — Low: timing-sensitive tests

`internal/watcher/watcher_test.go` and `watch_integration_test.go` rely on `time.Sleep` and wall-clock deadlines around a 500 ms debounce. They pass locally but are flake candidates on a loaded CI runner. Prefer an injectable clock, or polling with generous deadlines. No test is slow: the slowest packages are `embedder` and `indexer` at about 1.5 s, or about 14 s under `-race`.

### T9 — Low: no benchmarks

README and ADR performance claims (154 ms per embedding, <200 ms queries, the incremental cost guarantee) aren't tracked. `BenchmarkSave`, `BenchmarkBuildGraph`, `BenchmarkQuery` and `BenchmarkEmbed` would turn C13, C15 and C16 into numbers that are watched over time.

---

## 4. Docs and agent-facing surface

### LICENSE — flagged, not fixed

**[Fixed in the fix pass below: MIT.]** **The repository is public (`gh repo view`: `visibility: PUBLIC`, `licenseInfo: null`) and has no LICENSE file.** By default that means all rights reserved: nobody can legally use, modify or redistribute the code, which undercuts publishing it. The README has no license section either. The owner needs to choose a license; this review does not add one.

### D1 — High: README describes an output contract agents never see

An agent invoking the CLI (stdout not a TTY) gets the murli envelope (A2):

```json
{ "status": "ok", "result": { "query": "…", "root": "/abs/vault", "relative": true, "results": [ … ] } }
```

Errors arrive on **stderr** as `{"code":1|2,"error":"no_results|execution_error|…","message":…,"suggestion":…,"recoverable":…}`. The README's plain-path example, its `--format json` example (no envelope), and the "Output Design Decision" section all describe something else. `--schema`'s `returns.shape` for `query` describes a *single result object*, with no envelope and no `results` array.

### D2 — High: the CLI and MCP return different shapes for the same data

| Data | CLI (`riffle status`, non-TTY) | MCP (`riffle_status`) |
|---|---|---|
| Index path | `index_path` | `index` |
| Note count | `notes_count` | `notes` |
| Size | `index_size_mb` (float MB) | `size` (string, `"8.4MB"`) |
| Build time | `last_built` | `built` |
| Extensions | `extensions` | `ext` |
| Watch mode | — | `mode` |

For queries, the CLI wraps results with `query`, `root` and `relative`, while MCP returns a **bare array with no root**, so an MCP agent needs a separate `riffle_status` call to turn relative paths into absolute ones. In both, `reached_via` is *omitted* when empty, but the README shows `"reached_via": []`. An agent skill would have to teach two vocabularies. Pick one.

### D3 — Medium: MCP protocol conformance (confirmed over stdio)

- `initialize` always answers `protocolVersion: "2024-11-05"`, even when the client asks for `2025-06-18`. The HTTP server only accepts single POSTs, which is neither the 2024-11-05 HTTP+SSE transport nor full Streamable HTTP (no `Mcp-Session-Id`, no GET stream).
- **`ping` → `-32601 method not found`.** Clients use `ping` for liveness.
- **Notifications get error responses:** `notifications/cancelled` produced an error object with no `id`. JSON-RPC forbids replying to notifications, and strict clients log or choke on it.
- **Tool failures are protocol errors:** `riffle_graph` with an unknown seed returns JSON-RPC `-32603`. The spec expects a successful result with `isError: true` and the message as text content, so the model can read "note not found" and correct itself. Many clients don't show protocol errors to the model.
- `serverInfo.version` is hard-coded `"2.0"` rather than the build's `cmd.Version`. There is no `structuredContent`/`outputSchema`, so results are JSON-encoded inside a text block.

### D4 — Medium: tool and flag descriptions leave out what an agent needs

`riffle_query` / `riffle query` don't say:

- `score` is the cosine similarity of the *best chunk*, but results are **ordered by fused RRF rank plus the centrality boost**. Scores in the output need not decrease monotonically.
- `threshold` filters only semantically recalled hits; **BM25-only hits bypass it** (deliberately, per `resolveHits`).
- `chunk_text` is read from disk at query time and can be stale (C8). `token_estimate` is `len/4`.
- Paths are relative to the vault root; `graph` seeds must be vault-relative and include the extension.

`riffle_status` says only "Return health and statistics": no field list, and no mention of `mode`.

### D5 — Medium: README inaccuracies (beyond D1)

- "chunk-level HNSW" throughout: the index is flat (A1).
- "Each note is parsed for YAML frontmatter (tags, aliases)": aliases aren't parsed.
- "PageRank centrality is computed once per full reindex": it runs on every reindex.
- "`isolated` notes… unreachable via `riffle graph` traversal": they're reachable through semantic and tag edges.
- "inotify / FSEvents": macOS uses kqueue (C17).
- Watch `SIGINT/SIGTERM` "finish any in-progress re-index": not true (C3).
- Exit codes "0/1/2": TTY-dependent (C9).
- `--format`, and config keys `format`, `pretty`, `relative`: no effect (C9).
- `--exclude`: described as names only. The flag help says relative paths, and the indexer doesn't honour them (C5).
- "Performance, honestly" contradicts the ADR-0002 addendum (A4).
- "Upgrading" links `docs/riffle-architecture-v2.md`, which is missing (A3).

Stale v1 wording in the CLI itself:

- Root help: "Semantic **directory** index CLI" (`cmd/root.go:14`).
- `status` agent description: "semantic **summary** index".
- `clean` agent description: "the **summary** and vector index files".
- `index` agent description: "bottom-up Merkle Tree propagation… O(1)" (A7).

### D6 — Low: CLI help and schema details

- The `watch` schema example `riffle watch . --listen :8080` teaches agents to bind every interface. Use `127.0.0.1:8080`.
- `--relative` defaults to true and can only be switched off with `--relative=false`; neither the help text nor the schema says so.
- `--threshold` help ("Minimum similarity score") omits the BM25 exception (D4).
- No command's `--help` shows examples; they appear only in `--schema`.
- The 0–1 `centrality_score` range in the README example (`0.26`) is a raw PageRank probability. Its scale depends on vault size, so it isn't comparable across vaults.

### What a Riffle `SKILL.md` needs to cover (next task)

Write it against the contract as it stands today, and revise it after A2/D1/D2 are resolved. It should be short, procedural, and should tell the agent how to read each field.

1. **When to use Riffle, and when not to.** Use `query` for concept or keyword search across a vault, when you don't know which note holds the answer. Use `graph` for structure ("what links to X", neighbours by edge type). Use `status` to check an index exists and to see vault hygiene. Don't use it for exact-string search inside a file you already know: read the file.
2. **Preconditions and setup.** Where the index lives (`<vault>/.riffle/index.bin`). Discovery walks up from CWD; otherwise pass `--index <vault>`. Release binaries embed the model; dev builds need both `RIFFLE_MODEL_PATH` and `RIFFLE_TOKENIZER_PATH`. A first `riffle index <vault>` is CPU-heavy, minutes on a large vault, so warn the user before starting one. After editing notes, re-run `riffle index <vault>` (incremental) or rely on `riffle watch`. Use `--full` after a model change.
3. **The two access paths.** CLI: non-TTY output is always the JSON envelope; pass `--agent` to be explicit; errors go to stderr as JSON; exit 0 = ok, 1 = no results or user error, 2 = tool error. MCP: `riffle watch <vault> --stdio` (preferred for agent hosts) or HTTP on `127.0.0.1:7424`. Never suggest `--listen :port`, `0.0.0.0` or another non-loopback address (no auth). Tools are `riffle_query`, `riffle_graph` and `riffle_status`, with their exact argument names (`q`, `top`, `threshold`; `seed`, `depth`, `edge_types`).
4. **Exact output shapes and field meanings.** The envelope; per-result `path` (vault-relative), `score` (cosine of the best chunk, not the sort key), `relevant_chunk` (heading), `chunk_text` (live from disk, may be stale), `token_estimate` (≈ chars/4), `centrality_score`, `reached_via` (absent when empty). Graph `nodes[].hop` and `edges[]` with `type`, `weight` and `context`. Status hygiene counts. Spell out where the CLI and MCP shapes differ (D2) until that is fixed.
5. **Recipes.** Query → read only the returned chunk → open the note by path only when more context is needed (this is the token-saving point of the tool). Keep `top` small (3–5). "What references this note?" → `graph <path> --edge-types explicit --depth 1`. Vault-health questions → `status` hygiene block. Use `reached_via` to find the hub note for orientation.
6. **Failure handling.** `no_results` → broaden or rephrase, lower `--threshold`, check `status`. "No .riffle index found" → ask before running `riffle index`. Model-mismatch error → `riffle index --full`. `graph` "note not found" → the path must be vault-relative and include `.md`. Treat `riffle clean` as destructive: it deletes the index, which is expensive to rebuild, so never run it without the user's consent.
7. **Known limitations to work around until fixed.** Root-level notes aren't indexed (C1). Links with `.`, `!` or `?` are missing from the graph (C6). Headings inside code fences pollute `relevant_chunk` (C7). `--exclude` matches basenames only (C5). `chunk_text` can be stale after edits (C8). Use plain file search as a fallback for notes Riffle can't see.

---

## Suggested order of work

1. **C1, C2, C4, C5, C6.** Small, contained fixes that make the index see the vault correctly. Each needs a regression test (T3, T4).
2. **CI plus repaired integration tests (T1, T2).** Prevents the next silent rot.
3. **Decide the output contract (A2), then align the README, `--schema` and MCP shapes (D1, D2, D3, D4).** Do this before writing SKILL.md, or write SKILL.md against the current contract and revise it afterwards.
4. **Doc hygiene: restore the v2 architecture doc, supersede the PRD, correct the ADR-0002 addendum (A3, A4); write the ADRs listed under §1.**
5. **Performance: buffered store I/O (C13); edges indexed by source (C15); per-index caches for query (C16); a tag fan-out cap (A6).**
6. **The LICENSE decision (owner).**

## Environment notes for whoever picks this up

- `td` (required by AGENTS.md) is not installed on this machine, so the session couldn't run `td usage --new-session`.
- Running the review added the model files to the gitignored paths `internal/embedder/model/` and `internal/tokenizer/data/` via `make fetch-model`. The working tree is otherwise unchanged.
- The benchmark numbers in A6, C13, C15 and C16 come from a synthetic store with random vectors, on Apple Silicon. Treat them as orders of magnitude, not as exact values.

---

## Fix pass — 2026-12-16

Branch `fix/review-2026-12-16`, cut from `main` after `review/2026-12-16` was fast-forwarded into it. Not pushed, not merged. One commit per work item. Each bug fix got a regression test that failed before the fix.

### Fixed

| Finding | Commit | What changed |
|---|---|---|
| LICENSE (§4) | `c17e4a5` | MIT `LICENSE`, copyright 2026 Allan Kent. README "Licence" section credits the embedded BAAI/bge-small-en-v1.5 model (MIT). |
| C1 | `14caedf` | The walker reads the vault root's own files. The root is depth 0, so its notes survive any `--depth`. |
| C2 | `14caedf` | A symlink entry never returns `filepath.SkipDir`. A repeated, excluded or too-deep symlink is skipped by itself and no longer stops the walk of its later siblings. |
| C4 | `14caedf` | A note or chunk with no vector gets `store.NoVectorID` (MaxUint32) instead of 0. Semantic-edge discovery and carry-over skip it. **Store format bumped to v7**: a v6 file can hold aliased IDs that can't be told apart, so it is refused and rebuilt by a full walk (`index` and `watch` do this automatically). |
| C5 | `14caedf` | `--exclude` matches vault-relative paths and globs as well as basenames, with the same rules as the watcher. This covers `index` and `watch`, which share the walker. README flag tables updated. |
| C6 | `14caedf` | Wikilinks are matched over the whole body, and link text is masked before sentence splitting, so `[[v1.2 notes]]`, `[[What is X?]]` and `[[St. Louis]]` survive. Note embeds (`![[Note]]`) count as links. Attachment embeds (`![[x.png]]`) are skipped so they don't flag notes as having broken links. |
| T1 | `5bef1a2` | `TestEndToEnd` and `TestWatchEndToEnd` assert on the JSON envelope and JSON errors. The test vault has a root-level note (C1 end to end). |
| T7 | `5bef1a2` | Tokenizer tests skip when `data/tokenizer.json` is absent. Integration `skipIfNoModel` requires both model env vars. |
| CI (T1) | `5bef1a2` | `.github/workflows/ci.yml` runs a gofmt check, `go vet` (including the integration tag), `go test`, `go test -race` and the integration tests, with the model cached. |
| C20 (gofmt) | `5bef1a2` | `gofmt -w` on the five files listed in the summary. |
| A2 | step 5 commit (last on the branch) | `docs/adr/0005-cli-output-contract.md`. The murli envelope stays the default for non-terminal callers. `--format plain\|json\|yaml` now works on `index`, `query`, `status`, `graph` and `clean`, and overrides terminal detection. `json`/`yaml` also switch errors to JSON. An unknown value fails early with `invalid_argument`. |
| D2 | step 5 commit | One vocabulary, with the payload types in `internal/output`. `riffle_query` returns `{query, root, relative, results}` like the CLI. `riffle_status` uses the CLI's names (`index_path`, `notes_count`, `index_size_mb` as a float, `last_built`, …) plus `mode`. `reached_via` is always present (`[]` when empty). `root` is always absolute. The HTTP and stdio transports share one query/status handler. |
| D1 | step 5 commit | README "Output Design Decision" rewritten. Each command's terminal and envelope output is documented. New "Output contract" section (modes, error object, exit codes). Upgrade notes cover the MCP field renames and the v7 store. `--schema` `returns` now describes the envelope and the full `query` result object, including the `results` array. |
| C9 (partial) | step 5 commit | `cmd.Execute` replaces `murlicobra.Execute`: an `AgentError` keeps its type, exit code and suggestion on a terminal too (for example, `no_results` exits 1 with its own hint). The config keys `format`, `pretty` and `relative` are documented as not read. |
| D4, D5, D6 (partial) | step 5 commit | Tool and flag descriptions say what `score` is and that it isn't the sort key, about the threshold's BM25 exception, that `--relative=false` exists, that graph seeds include the extension, and what `stale_entries` is. Stale v1 wording removed from the root help and the `index`, `status` and `clean` agent descriptions. |

Suite before the last commit: `go test ./...` (154 tests, 17 packages), `go test -race ./...` and `go test -tags integration .` with the model all pass. `go vet` and `gofmt -l` are clean.

### Deferred, and why

- **C2, recursive symlink following.** A symlinked directory still has only its top-level files read. Following it recursively (PRD decision #2) changes which paths notes are indexed under, and it needs a policy for a directory that is reachable both directly and through a link. That is a behaviour decision, not a bug fix.
- **C6, related resolution gaps.** `[[Note#Heading]]`, `[[folder/Note]]`, frontmatter `aliases` and inline `#tags` are still unresolved. Each one changes graph and hygiene semantics and needs its own tests.
- **C9, the rest.** Errors that aren't `AgentError` still exit 1 on a terminal and 2 otherwise, because murli's middleware decides this. The dead config keys are documented, not removed, so existing config files don't break.
- **D3 (MCP protocol conformance), C14 (Origin check and auth).** Out of scope for this pass. These are the next most important agent-facing fixes.
- **README "HNSW" wording (A1, D5).** It depends on the A1 decision (an ADR for flat search, or wiring HNSW in properly).
- **Not in this pass's scope:** A1, A3–A8, C3, C7, C8, C10–C19, the rest of C20, T2–T6, T8 and T9. The suggested order of work above still applies; next are doc hygiene (A3, A4) and the C3 watch-shutdown race.

### Notes for whoever picks this up

- **Breaking for MCP clients:** `riffle_query` now returns an object instead of a bare array, and `riffle_status` fields are renamed. See ADR-0005 for the mapping.
- `--format plain` called from a non-terminal still writes errors to stderr as JSON (murli decides this). ADR-0005 records it.
- The CI workflow has not run on GitHub yet, because the branch isn't pushed. Action versions are `actions/checkout@v4`, `actions/setup-go@v5` and `actions/cache@v4`.
