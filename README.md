<p align="center">
  <img src="docs/assets/logo.svg" width="128" height="128" alt="Riffle logo: a fanned stack of notes with one highlighted passage">
</p>

# Riffle

A Go CLI that builds and queries a semantic index of a local Markdown vault — primarily aimed at Obsidian vaults and other large note collections.

Riffle lets a coding agent ask for the one passage it needs instead of walking the file tree. None of its parts are new: BM25 keyword search, sentence embeddings, Reciprocal Rank Fusion, a wikilink and tag graph with PageRank, and an MCP server all have prior art. What Riffle tries is the combination, for a personal note graph: offline, with the embedding model inside the binary, plus an agent skill (`riffle skill`) that tells the agent how to use it.

---

## The Hypothesis

If you use an LLM agent to explore a large wiki or Obsidian vault, you have a token problem.

The naive approach is to hand the agent a file tree and let it figure out where to look. On a vault of any real size — a few hundred folders, a few thousand notes — that file listing alone costs hundreds of tokens before the agent has read a single word of actual content. The agent then has to reason about paths it has never seen, make guesses, open wrong files, backtrack. Each round trip burns context.

The underlying issue is that **the agent is doing navigation work it shouldn't have to do**. The vault's structure is stable, its semantic content changes infrequently, and the cost of navigating it is paid over and over on every conversation.

Riffle's hypothesis is: **pre-compute the navigation layer offline, keep it cheap to maintain, and let agents skip straight to the relevant passage.**

Instead of asking "where might information about OAuth token refresh live?", an agent asks Riffle — receives the exact chunk of `security/oauth2/token-refresh.md` that discusses rotation, its similarity score, and (if it's a well-connected note) a path back to the vault's most central related note — and reads from there. The semantic work was already done at index time, amortised across every future query.

### Why Chunks, Not Whole Files?

Returning a whole note wastes tokens on the parts that aren't relevant; returning a bare file path makes the agent do a second round trip to actually read it. Riffle splits each note into heading- and paragraph-bounded chunks at index time, embeds each one independently, and returns the specific chunk that matched — heading context, chunk text, and its parent note's path together in one result. The agent gets exactly the passage it needs plus enough surrounding context (`relevant_chunk`, the note path) to go read more if it wants to.

### Why a Graph Layer?

A vault's own structure — wikilinks, shared tags, topical similarity between notes — already encodes judgements the vault owner has made about what's important and what's related. Riffle builds a graph over these signals at index time: explicit edges from `[[wikilinks]]`, semantic edges from bounded k-NN similarity between note embeddings (not corpus-wide pairwise comparison — see `docs/adr/0003-bounded-semantic-edges-via-knn.md`), and IDF-weighted edges from shared frontmatter tags (rare tags carry more signal than a tag on every note). PageRank centrality is computed over that graph once per index build and folded into query ranking as a small, bounded additive nudge — never large enough to override genuine relevance, only enough to break a close tie in favour of a well-linked note over an isolated one (see `docs/adr/0004-additive-pagerank-boost.md`). The graph itself is directly explorable via `riffle graph`.

### Why Merkle Hashing?

A vault changes incrementally — you update a few notes, add a new file. Re-embedding the entire vault on every change would make the tool unusable at scale. Riffle hashes each note from its metadata (path, mtime, size) and only re-parses and re-embeds notes whose hash has actually changed since the last index — editing one note costs re-embedding that note (and its chunks), not the whole vault, regardless of vault size.

### Why an Embedded Offline Model?

Sending note content to an external embedding API at index time creates a dependency, a cost, and a privacy concern. Riffle embeds `BAAI/bge-small-en-v1.5` — a 384-dimensional, ~127MB sentence-transformers model — directly into the binary at build time, run locally through [ONNX Runtime](https://onnxruntime.ai/). No network call, no API key, no data leaving the machine. The binary is large (~145MB with the model embedded) and needs the ONNX Runtime shared library installed alongside it (`brew install onnxruntime`). An earlier version ran the model through a pure-Go forward pass to avoid that dependency; it was about 25x slower on real notes, so it was dropped. See `docs/adr/0007-onnx-runtime-embedder.md`.

### The Output Design Decision

Riffle picks its output for whoever is reading it (see `docs/adr/0005-cli-output-contract.md`):

- **An agent, pipe or script** (stdout is not a terminal) gets a JSON envelope: `{"status":"ok","result":{...}}` on stdout, and errors as a JSON object on stderr. `--agent` forces this mode on a terminal.
- **A person at a terminal** gets terse text: one path per line for `query`, a one-line `key=value` summary for the other commands. Scored tables, chunk snippets, progress bars and styled panels are opt-in via `--pretty`.
- **An explicit `--format plain|json|yaml`** overrides both. Use `--format plain` to get the token-cheap path list from a script or agent:

```
$ riffle query "OAuth token refresh" --format plain
security/oauth2/token-refresh.md
security/oauth2/pkce-flow.md
projects/auth-service/notes.md
```

The CLI and the MCP tools (`riffle watch`) return the same fields, so an agent learns one vocabulary.

---

> [!WARNING]
> ## This is a vibe coded experiment
>
> This project was designed and built almost entirely through conversational AI — prompting, reviewing, and iterating with Claude rather than writing code by hand. It is being **dog-fooded**: I am currently running Riffle against my own Obsidian vault to see how well the hypothesis holds in practice.
>
> **No claims are being made about the effectiveness of this approach.** Whether semantic indexing meaningfully reduces token usage, improves agent navigation quality, or is worth the overhead of maintaining an index is an open question I am trying to answer through use.
>
> **No claims are being made that a better solution doesn't already exist.** It probably does. This is an experiment of my own choosing, built to satisfy my own curiosity about the problem space and about what it feels like to vibe-code a non-trivial Go project from scratch.
>
> Use accordingly.

---

## Install

With [Homebrew](https://brew.sh) (tested on macOS; Linuxbrew should work but is untested):

```bash
brew tap allank/riffle https://github.com/allank/riffle
brew trust --formula allank/riffle/riffle
brew install allank/riffle/riffle
```

Current Homebrew refuses formulae from third-party taps until you trust them; the `trust` line grants that for this one formula only. The formula lives in this repository (`Formula/riffle.rb`), not in homebrew-core. It builds Riffle from source with the model embedded, and pulls in ONNX Runtime as a dependency. To build it yourself instead, see [Building from Source](#building-from-source).

## Upgrading from an Earlier Build

Riffle went through a significant rebuild (see `docs/riffle-architecture-v2.md` and `docs/adr/`). If you have an index from before that rebuild, a few things to know before you reindex.

**What changed.** The index moved from folder-level summaries to note/chunk-level retrieval — each note is parsed, chunked at heading/paragraph boundaries, and embedded individually rather than summarised as part of its containing folder. Keyword search (BM25) now runs alongside semantic search, fused via Reciprocal Rank Fusion. A graph layer (explicit wikilinks, semantic k-NN, shared tags) and PageRank centrality now inform ranking, explorable directly via `riffle graph`. The embedding model changed too: `all-MiniLM-L6-v2` via ONNX Runtime was replaced with `BAAI/bge-small-en-v1.5` For a while it ran through a hand-written pure-Go forward pass; it now runs through ONNX Runtime again ([ADR-0007](docs/adr/0007-onnx-runtime-embedder.md)). The vectors are identical, so an index built by the pure-Go versions does not need a rebuild for that change.

**Clean and reindex.** The on-disk index format has changed repeatedly across this rebuild (store format is now version 7). An incompatible old index is auto-detected and triggers a full rebuild on its own when you run `riffle index` or `riffle watch`; `query`, `status` and `graph` report the version mismatch until you do. The cleanest migration path is still to start fresh rather than rely on that fallback:

```bash
riffle clean
riffle index ~/vault --full
```

**Performance, honestly.** A first full index is CPU-bound: its time follows the total amount of text embedded. It runs at `--concurrency` (default: all your CPU cores), so expect it to use everything it can get. On an Apple M1, a 30-note, 256-chunk test vault (`scripts/bench-vault.sh`) builds in about 23 seconds; one embedding costs about 0.6 ms per token on one core. The earlier pure-Go embedder took 511 seconds for the same vault, about 22x longer, which is why Riffle moved to ONNX Runtime and gave up its CGo-free single binary ([ADR-0007](docs/adr/0007-onnx-runtime-embedder.md), [#19](https://github.com/allank/riffle/issues/19)). Each one-shot `riffle query` pays about 70 ms to start the ONNX Runtime session; `riffle watch` and the MCP server pay it once. Subsequent index runs only re-embed changed notes, so build cost is mostly a one-time tax per full rebuild.

**Vault hygiene.** Riffle only embeds files matching `--ext` (default `.md`), but it still has to *walk* every directory in the tree to find them — including ones full of non-Markdown content. If you have code repositories, large binary asset dumps, or other non-Markdown projects sitting inside the vault, the most effective fix is to move them out entirely (nothing to walk, nothing to reindex). If something genuinely needs to stay, exclude it explicitly:

```bash
riffle index ~/vault --exclude my-project,large-attachments-folder
```

**Output and MCP changes (2026-12).** `--format plain|json|yaml` now works and overrides terminal detection. The `riffle_query` MCP tool now returns an object (`query`, `root`, `relative`, `results`) instead of a bare array, and `riffle_status` uses the CLI's field names (`notes_count`, `index_size_mb`, `last_built` and so on). See the [Output contract](#output-contract) and ADR-0005.

Excluded directories are skipped entirely during the walk — no directory listing, no stat calls on their contents — not just filtered out afterward.

---

## Commands

### `riffle index <path>`

Builds or incrementally updates the semantic index for the vault rooted at `<path>`. The index is written to `<path>/.riffle/index.bin`.

```bash
riffle index ~/vault
```

On first run, every note is parsed, chunked, and embedded, and a graph (explicit/semantic/tag edges) plus PageRank centrality are computed over the whole vault. On subsequent runs, only notes whose content hash has changed are re-parsed and re-embedded — everything else is carried over.

On a terminal (or with `--format plain`):
```
indexed path=/home/user/vault changed=14 skipped=312 ext=.md duration=2.1s
```

For agents and pipes (or with `--format json`):
```json
{
  "status": "ok",
  "result": {
    "path": "/home/user/vault",
    "changed": 14,
    "skipped": 312,
    "extensions": [".md"],
    "duration_seconds": 2.1
  }
}
```

With `--pretty`, the progress bar tracks files (not directories), and shows the note currently being embedded plus a running chunk count:
```
 Indexing ~/vault  [ext: .md]
 ████████████████████░░░░  83%  326 / 394 files
 Changed: 14   Skipped: 312   Chunks: 1042   Elapsed: 2.1s
 Encoding: security/oauth2/token-refresh.md
```

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--full` | false | Force full re-index, ignore existing hashes |
| `--depth <n>` | unlimited | Maximum directory depth to index |
| `--ext <list>` | `.md` | Comma-separated file extensions (e.g. `.md,.txt`) |
| `--exclude <list>` | none | Comma-separated directory names or vault-relative paths (globs allowed, e.g. `work/monorepo`, `work/*/vendor`) to exclude from the walk entirely |
| `--concurrency <n>` | NumCPU | Goroutine count for parallel embedding |
| `--pretty` | false | Show progress bar |
| `--format <fmt>` | auto | `plain`, `json` or `yaml`; see [Output contract](#output-contract) |

---

### `riffle watch <path>`

Starts a foreground daemon that watches `<path>` for filesystem changes and automatically re-indexes on change. Also exposes a Model Context Protocol (MCP) Streamable HTTP server (or stdio) so LLM agents can query the live index directly.

```bash
riffle watch ~/vault
```

On startup, loads the existing index from `<path>/.riffle/index.bin`. If no index exists, or it's incompatible with the current store format or embedding model, performs a full initial index first. Once running:

```
watching path=/home/user/vault listen=127.0.0.1:7424 mode=events
```

**File changes** are debounced with a 500ms quiet window before triggering a re-index. Only notes whose content hash has changed are re-embedded — the same incremental logic as `riffle index`.

**MCP server** listens on `127.0.0.1:7424` (configurable) — or run with `--stdio` for stdin/stdout JSON-RPC instead — and exposes three tools:

- **`riffle_query`** — find semantically relevant chunks for a natural-language query, fused from keyword (BM25) and semantic (chunk HNSW) recall
- **`riffle_graph`** — return a note's subgraph: its neighbours out to a given depth, annotated with edge type and weight
- **`riffle_status`** — return index statistics, hygiene summary, and watcher health (including `mode: events|polling`)

**Health endpoint** — `GET /health` for liveness checks from scripts, launchd, and systemd:
```json
{ "ok": true, "watching": "/home/user/vault", "mode": "events" }
```

**Watcher modes:**

| Mode | Meaning |
|---|---|
| `events` | Kernel event subscription active (inotify / FSEvents); changes delivered in real time |
| `polling` | Subscription lost; watcher polls every 30 seconds |

If the event subscription is lost, the daemon logs a warning and falls back to polling automatically — no restart needed.

**Signals:**
- `SIGINT` / `SIGTERM` — graceful shutdown: finish any in-progress re-index, write the index, exit 0
- `SIGHUP` — force a full re-index (equivalent to `riffle index --full`)

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--listen <addr:port>` | `127.0.0.1:7424` | MCP server bind address |
| `--exclude <list>` | none | Comma-separated directory names or vault-relative paths (globs allowed) to exclude from watching and indexing |
| `--stdio` | false | Serve MCP over stdin/stdout instead of HTTP |

**MCP tool schemas:**

`riffle_query`:
```json
{
  "q":         { "type": "string",  "description": "Natural-language search query" },
  "top":       { "type": "integer", "default": 5 },
  "threshold": { "type": "number",  "default": 0.0, "description": "Minimum similarity score (0.0–1.0)" }
}
```

`riffle_graph`:
```json
{
  "seed":       { "type": "string", "description": "Path to the seed note, relative to the vault root" },
  "depth":      { "type": "integer", "default": 2, "description": "Number of hops to traverse from the seed note" },
  "edge_types": { "type": "array", "items": { "type": "string" }, "description": "Edge type filter: explicit, semantic, tag (default: all)" }
}
```

`riffle_status`: no parameters.

**MCP results.** Each tool returns one text content block holding JSON, with the same fields as the CLI's `result` object (no `status` envelope): `riffle_query` returns the [`riffle query`](#riffle-query-text) object (`query`, `root`, `relative`, `results`), `riffle_graph` the [`riffle graph`](#riffle-graph-path) object, and `riffle_status` the [`riffle status`](#riffle-status) object plus `mode` (`events` or `polling`). Result paths are relative to `root`.

**No daemonisation.** `riffle watch` is a foreground process. For background operation, use your OS process supervisor. Sample unit files:

<details>
<summary>macOS launchd plist</summary>

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>         <string>com.riffle.watch</string>
  <key>ProgramArguments</key>
  <array>
    <string>/usr/local/bin/riffle</string>
    <string>watch</string>
    <string>/Users/you/vault</string>
  </array>
  <key>RunAtLoad</key>     <true/>
  <key>KeepAlive</key>     <true/>
  <key>StandardOutPath</key> <string>/tmp/riffle.log</string>
  <key>StandardErrorPath</key> <string>/tmp/riffle.log</string>
</dict>
</plist>
```

Save to `~/Library/LaunchAgents/com.riffle.watch.plist` and run `launchctl load ~/Library/LaunchAgents/com.riffle.watch.plist`.
</details>

<details>
<summary>Linux systemd unit</summary>

```ini
[Unit]
Description=Riffle vault watcher
After=network.target

[Service]
ExecStart=/usr/local/bin/riffle watch /home/you/vault
Restart=on-failure
RestartSec=5s

[Install]
WantedBy=default.target
```

Save to `~/.config/systemd/user/riffle-watch.service` and run `systemctl --user enable --now riffle-watch`.
</details>

---

### `riffle query <text>`

Finds the most relevant chunk of content for a natural-language query, combining keyword (BM25) and semantic (chunk-level HNSW) matching, fused via Reciprocal Rank Fusion, with a small additive PageRank boost toward well-linked notes. Auto-discovers the nearest `.riffle` index by walking up from CWD.

```bash
riffle query "OAuth token refresh"
```

On a terminal (or with `--format plain`), one path per line, relative to the vault root:
```
security/oauth2/token-refresh.md
security/oauth2/pkce-flow.md
projects/auth-service/notes.md
```

For agents and pipes (or with `--format json`; `--format yaml` gives the same fields as YAML):
```json
{
  "status": "ok",
  "result": {
    "query": "OAuth token refresh",
    "root": "/home/user/vault",
    "relative": true,
    "results": [
      {
        "path": "security/oauth2/token-refresh.md",
        "score": 0.91,
        "relevant_chunk": "Token Rotation",
        "chunk_text": "Every refresh issues a new access token...",
        "token_estimate": 42,
        "centrality_score": 0.26,
        "reached_via": []
      }
    ]
  }
}
```

- `root` is the absolute vault root; `path` is relative to it unless `--relative=false`.
- Results are in rank order: fused keyword + semantic rank plus a small centrality boost. `score` is the cosine similarity of the best-matching chunk, not the sort key, so it need not decrease down the list.
- `chunk_text` is read from the note on disk at query time; `token_estimate` is roughly characters ÷ 4.
- `centrality_score` is the note's stored PageRank centrality (already factored into ranking, not just informational).
- `reached_via` is always present. It lists the edge path (`edge_type`, `path`) connecting this result to the nearest sufficiently-central note within a small hop bound, and is `[]` if the result is already central, isolated, or has no such note nearby.

When nothing matches, stdout is empty, the exit code is `1`, and stderr carries the error (JSON for agents and pipes):
```json
{ "code": 1, "error": "no_results", "message": "no relevant content found matching the query", "suggestion": "...", "recoverable": true }
```

Pretty table (`--pretty`):
```
 Query: "OAuth token refresh"   root: ~/vault

 0.91  security/oauth2/token-refresh.md  Token Rotation
   Every refresh issues a new access token without requiring the user to log in again.

 0.87  security/oauth2/pkce-flow.md  PKCE Flow
   ...
```

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--index <path>` | Auto-discover from CWD | Path to index root |
| `--top <n>` | 5 | Number of results |
| `--threshold <f>` | 0.0 | Minimum cosine similarity (0.0–1.0) for semantically recalled hits; keyword-only hits are not filtered |
| `--format <fmt>` | auto | `plain`, `json` or `yaml`; see [Output contract](#output-contract) |
| `--relative` | true | Relative paths (vault-portable); `--relative=false` for absolute |
| `--pretty` | false | Human-readable scored table with chunk snippets |

**Exit codes:** `0` success, `1` no results above threshold or a usage error, `2` tool error.

---

### `riffle status`

Shows health and statistics for the current index, including a vault-level hygiene summary.

On a terminal (or with `--format plain`):
```
index=/home/user/vault/.riffle/index.bin notes=684 chunks=2130 size=8.4MB stale=0 ext=.md relative=true model=bge-small-en-v1.5 built=2026-07-18T10:22:01Z hygiene=isolated=12,untagged=88
```

For agents and pipes (or with `--format json`). `riffle_status` over MCP returns the same fields plus `mode`:
```json
{
  "status": "ok",
  "result": {
    "index_path": "/home/user/vault/.riffle/index.bin",
    "notes_count": 684,
    "chunks_count": 2130,
    "stale_entries": 0,
    "index_size_mb": 8.4,
    "extensions": [".md"],
    "relative_paths": true,
    "embedding_model": "bge-small-en-v1.5",
    "last_built": "2026-07-18T10:22:01Z",
    "hygiene": {
      "total_notes": 684,
      "isolated": { "count": 12, "percentage": 1.75 },
      "untagged": { "count": 88, "percentage": 12.87 },
      "no_frontmatter": { "count": 4, "percentage": 0.58 },
      "short": { "count": 31, "percentage": 4.53 },
      "broken_link": { "count": 2, "percentage": 0.29 },
      "stub": { "count": 9, "percentage": 1.32 }
    }
  }
}
```

`stale_entries` is reserved and currently always `0`.

With `--pretty`:
```
 Index: vault/.riffle/index.bin
 ─────────────────────────────────────
 Notes indexed          684
 Chunks indexed        2130
 Stale entries            0
 Index size            8.4 MB
 Extensions             .md
 Relative paths          true
 Embedding model  bge-small-en-v1.5
 Last built    2026-07-18 10:22

 Hygiene
 ─────────────────────────────────────
 Isolated                12 (2%)
 Untagged                88 (13%)
 No frontmatter           4 (1%)
 Short (<100 words)      31 (5%)
 Broken links              2 (0%)
 Stub                      9 (1%)
```

Hygiene flags are purely informational vault-quality signals — never a warning that something needs fixing, and never used to exclude a note from retrieval. `isolated` notes (no inbound/outbound wikilinks) are still fully findable via BM25/semantic search, just unreachable via `riffle graph` traversal.

---

### `riffle graph <path>`

Returns a note's subgraph — its neighbours out to a given depth, following explicit (wikilink), semantic (k-NN), and tag edges in either direction, each annotated with type and weight. Useful for structured multi-hop reasoning ("what else references this note?"), not content search — use `riffle query` for that.

```bash
riffle graph notes/hub.md
riffle graph notes/hub.md --depth 3 --edge-types explicit,tag
```

The seed path is relative to the vault root and includes the extension.

On a terminal (or with `--format plain`), a one-line summary:
```
graph seed=notes/hub.md nodes=2 edges=2
```

For agents and pipes (or with `--format json`). `riffle_graph` over MCP returns the same `result` object:
```json
{
  "status": "ok",
  "result": {
    "seed": "notes/hub.md",
    "depth": 2,
    "nodes": [
      { "path": "notes/hub.md", "hop": 0 },
      { "path": "notes/leaf.md", "hop": 1 }
    ],
    "edges": [
      { "source": "notes/hub.md", "target": "notes/leaf.md", "type": "explicit", "weight": 1.0, "context": "See leaf for detail." },
      { "source": "notes/hub.md", "target": "notes/leaf.md", "type": "semantic", "weight": 0.89 }
    ]
  }
}
```

`edge_types` appears only when `--edge-types` was given; `context` only on explicit and tag edges. With `--pretty`, a hop-grouped node list plus an edge list annotated with type and weight.

The result is an *induced* subgraph, not just a traversal tree: every edge between two notes that both end up within `--depth` hops is included, even a connection discovered via a different path than the one used to reach either note.

**Flags:**

| Flag | Default | Description |
|---|---|---|
| `--index <path>` | Auto-discover from CWD | Path to index root |
| `--depth <n>` | 2 | Number of hops to traverse from the seed note |
| `--edge-types <list>` | all | Comma-separated filter: `explicit`, `semantic`, `tag` |
| `--pretty` | false | Human-readable hop-grouped view |
| `--format <fmt>` | auto | `plain`, `json` or `yaml`; see [Output contract](#output-contract) |

---

### `riffle clean`

Removes the `.riffle/` directory entirely. Accepts `--index <path>` and `--format`.

```bash
riffle clean
# removed /home/user/vault/.riffle
```

For agents and pipes: `{"status":"ok","result":{"path":"/home/user/vault/.riffle","removed":true}}`.

---

### Output contract

Every command except `watch` takes `--format` (decision record: `docs/adr/0005-cli-output-contract.md`).

| Situation | stdout | Errors (stderr) |
|---|---|---|
| Terminal, no `--format` | Human text (`--pretty` for the styled view) | `Error:` / `Hint:` lines |
| Not a terminal, or `--agent`, no `--format` | JSON envelope `{"status":"ok","result":{...}}` | JSON object |
| `--format plain` | Human text, whatever stdout is | As above, by terminal |
| `--format json` | JSON envelope | JSON object |
| `--format yaml` | The same envelope as YAML | JSON object |

An error object has `code` (the exit code), `error` (a type such as `no_results`, `invalid_argument` or `execution_error`), `message`, `suggestion` and `recoverable`. Exit codes: `0` success, `1` no results or a usage error, `2` tool error. `riffle <command> --schema` prints a machine-readable description of each command's arguments, flags and result shape.

---

## Agent skill

The binary carries an agent skill (`SKILL.md`) that tells an LLM agent when to use Riffle, how to read its output, and what to avoid. It is embedded at build time, so it always matches the installed version ([ADR-0006](docs/adr/0006-embedded-agent-skill.md)). Install it into your agent's skills directory, for example Claude Code's:

```bash
riffle skill --install ~/.claude/skills    # writes ~/.claude/skills/riffle/SKILL.md
```

`--install` refuses to replace a `SKILL.md` that differs from this version's; add `--force` to replace it. Re-run it after upgrading Riffle. To read the skill, run `riffle skill`; to save it elsewhere, use `riffle skill --format plain > SKILL.md` (without `--format plain`, redirected output is the JSON envelope). The source is [`skills/riffle/SKILL.md`](skills/riffle/SKILL.md).

---

## Configuration

`~/.config/riffle/config.toml` — all settings can be overridden per-invocation with flags:

```toml
[defaults]
top = 5

[index]
exclude = ["__pycache__", ".DS_Store", ".trash"]
ext = [".md"]
depth = 0           # 0 = unlimited
concurrency = 0     # 0 = NumCPU

[watch]
listen      = "127.0.0.1:7424"   # bind address; "0.0.0.0:7424" for network access
debounce_ms = 500                 # quiet window before triggering re-index after FS events
```

The `[defaults]` keys `format`, `pretty` and `relative` are accepted for compatibility but not read: use the flags. Output format is deliberately not configurable, because a config default would change what agents receive (see ADR-0005).

The following directories are **always excluded** regardless of config or flags:

| Directory | Reason |
|---|---|
| `.git` | Version control internals |
| `node_modules` | Dependency trees |
| `.riffle` | The index itself |
| `.obsidian` | Obsidian application config |

---

## How the Index Works

### Note and Chunk Parsing

Each note is parsed for YAML frontmatter (tags, aliases), `[[wikilinks]]` with ±1 sentence of surrounding context, and split into chunks at heading and paragraph boundaries (roughly 50–400 words each, not fixed token counts). Each chunk is embedded independently — this is the primary retrieval unit — alongside a note-level summary embedding (title + first paragraph + tags) used for aggregation and as the seed for semantic graph edges.

### Keyword Recall (BM25)

A pure-Go inverted index (no SQLite, no FTS5) runs alongside vector search, indexed per note rather than per chunk. At query time, BM25 keyword recall and chunk-level HNSW semantic recall are fused via Reciprocal Rank Fusion (RRF), so an exact proper noun or idiosyncratic phrase a semantic-only search might miss still surfaces correctly.

### Graph Construction

At index time, three kinds of edges are derived from data Riffle already has:

- **Explicit edges** — from resolved `[[wikilinks]]`, weight 1.0, carrying the link's surrounding sentence as context. A wikilink that doesn't resolve to a known note produces no edge (consistent with it being flagged `broken-link` by hygiene, not a separate, potentially-contradicting signal).
- **Semantic edges** — a bounded k-NN query against the note-level vector index for each changed note (not corpus-wide pairwise comparison), capped at the top 10 neighbours above a 0.75 similarity threshold. This keeps semantic edge discovery — and the incremental reindex cost guarantee — bounded regardless of vault size.
- **Tag edges** — IDF-weighted shared-tag co-occurrence: a tag shared by only two notes carries a strong edge; a tag on every note in the vault carries none.

PageRank centrality is computed once per full reindex over the combined graph (damping factor 0.85) and stored per note as `centrality_score`.

### Query-Time Ranking

`centrality_score` is folded into query ranking as a small, bounded additive term on top of the fused RRF score — never a multiplier, and small enough that it can only nudge a close call, never override a genuine relevance gap. `reached_via` traces the shortest path from a result back to the nearest sufficiently-central note within a small hop bound, reusing the same graph-traversal machinery as `riffle graph`.

### Merkle-Driven Incremental Updates

Each note is hashed from its filename, mtime, and size — fast to compute, though it means Riffle trusts the filesystem's mtime; touching a file without changing it still triggers a re-embed. Only files matching the active extension filter contribute a hash at all, so changing a `.png` in a `.md`-only index is a no-op. A note whose hash hasn't changed since the last index has its chunks, embeddings, and BM25 postings carried over unchanged rather than reprocessed.

### Vector Search

Riffle's vector index is hand-written pure Go — no external vector-search library. It can run as either a flat brute-force cosine similarity search or an HNSW (Hierarchical Navigable Small World) index, chosen by expected corpus size at construction time; HNSW trades exact results for sub-linear query time at larger scale.

---

## Building from Source

### Prerequisites

- Go 1.26+ with CGo enabled (the default) and a C toolchain (Xcode Command Line Tools on macOS, `gcc` on Linux)
- ONNX Runtime 1.25 or later, tested with 1.32.0:
  - macOS: `brew install onnxruntime`
  - Linux: Linuxbrew, or unpack Microsoft's `onnxruntime-linux-<arch>-<version>.tgz` [release](https://github.com/microsoft/onnxruntime/releases) and put `lib/libonnxruntime.so` in `/usr/local/lib`

Riffle loads the library at run time from `$RIFFLE_ONNXRUNTIME_LIB` if set, otherwise from `/opt/homebrew/lib`, `/usr/local/lib`, `/usr/lib` (and Linuxbrew), otherwise from the system loader's search path. The binary is not linked against it, so the same binary works with any compatible install. Plain `go install` gives a binary without the model, so it needs `RIFFLE_MODEL_PATH` (below) as well as ONNX Runtime; use `make install` instead.

Cross-compiling with `CGO_ENABLED=0` no longer works ([ADR-0007](docs/adr/0007-onnx-runtime-embedder.md)). Build on each target platform; `make build-native` writes `riffle-<os>-<arch>`.

### 1. Fetch the embedding model (one-time)

```bash
make fetch-model
```

This downloads `BAAI/bge-small-en-v1.5`'s ONNX export (~127MB) and its tokenizer from HuggingFace into:

```
internal/embedder/model/model.onnx
internal/embedder/model/tokenizer.json
internal/tokenizer/data/tokenizer.json
```

All gitignored. They must be present before any build.

### 2. Dev build

```bash
go build -o riffle .
# or
make build
```

The dev binary does **not** embed the model. You must tell it where the files are at runtime via environment variables:

```bash
export RIFFLE_MODEL_PATH=internal/embedder/model/model.onnx
export RIFFLE_TOKENIZER_PATH=internal/embedder/model/tokenizer.json
./riffle index ~/vault
```

### 3. Release build (model embedded in binary)

```bash
make build-release
```

This compiles with `-tags embedmodel`, which activates `//go:embed` directives for the model and tokenizer files. The result is a binary (~145MB) that carries the model and tokenizer, so it needs no environment variables and no model files at runtime. It still needs ONNX Runtime installed (see Prerequisites).

```bash
./riffle index ~/vault   # just works, no env vars needed
```

### 4. Install

```bash
make install                        # installs to $(go env GOPATH)/bin
make install PREFIX=/usr/local/bin  # or a custom location
```

Builds the release (model-embedded) binary and copies it to `PREFIX`. `make uninstall` removes it from the same location.

### Versioning

The version string is injected at build time from the current git tag:

```bash
./riffle --version
# riffle v2.0.0
```

Untagged builds report the nearest tag with a commit suffix (e.g. `v2.0.0-3-gabcdef1`) or `dev` if there are no tags. To cut a release:

```bash
make tag VERSION=v2.0.0   # creates an annotated git tag
git push origin v2.0.0
make build-release
```

---

## Roadmap

### Shipped

- **Phase 1 — Note/chunk-level hybrid retrieval.** Note/chunk parsing, pure-Go BGE-small embedding, chunk-first HNSW recall fused with BM25 keyword recall via RRF, Merkle-tree incremental reindexing, hygiene scoring, `riffle index`/`query`/`status`.
- **Phase 2 — Graph layer + PageRank.** Explicit/semantic/tag graph edges, PageRank centrality, additive query-time boost, `centrality_score` and `reached_via` in query output, shared subgraph traversal exposed via `riffle graph` (CLI) and `riffle_graph` (MCP).

### Deferred

**Phase 3 — Compression + knapsack token-budget control** (per-result token estimation, note-summary fallback, `token_budget`/`resolution` query parameters, 0/1 knapsack-style packing) is designed but deliberately not scheduled yet. Per the architecture doc's own evaluation approach, it's gated on real dogfooding of Phase 2 first — writing a token-budgeting spec before knowing how retrieval actually behaves with the graph layer live risks solving the wrong problem. Tracked as a future spec, not a promised near-term item.

---

## Licence

Riffle is released under the [MIT License](LICENSE), copyright 2026 Allan Kent.

Release binaries embed the [BAAI/bge-small-en-v1.5](https://huggingface.co/BAAI/bge-small-en-v1.5) embedding model and its tokenizer, which are published by BAAI under the MIT License. The model weights are not stored in this repository; `make fetch-model` downloads them from HuggingFace.

## Colophon

Riffle was designed and built through conversational AI — specifically through an extended session with **Claude** (Anthropic), using Claude Code as the development environment. The project went from a problem statement to a working, tested Go binary without writing code by hand in the conventional sense. The experience of doing this is part of what the project is testing.

**Language & runtime**
- [Go](https://go.dev/) 1.26+ — chosen for simple distribution and good concurrency primitives; CGo is used only to call ONNX Runtime

**Embedding**
- [BAAI/bge-small-en-v1.5](https://huggingface.co/BAAI/bge-small-en-v1.5) — 384-dimensional sentence embedding model, trained for asymmetric search (short queries against longer documents); run from its ONNX export
- [ONNX Runtime](https://onnxruntime.ai/) via [onnxruntime_go](https://github.com/yalue/onnxruntime_go) — inference engine, loaded as a shared library at run time (see ADR-0007, which supersedes ADR-0002's pure-Go forward pass)

**Vector & keyword search**
- Hand-written pure-Go vector index — no external vector-search library; can run as flat brute-force cosine search or HNSW (Hierarchical Navigable Small World), chosen by expected corpus size at construction time
- Hand-written pure-Go BM25 inverted index — no SQLite, no FTS5 (see ADR-0001)

**Watch mode**
- [fsnotify](https://github.com/fsnotify/fsnotify) — cross-platform filesystem event notifications (inotify on Linux, FSEvents on macOS); used by `riffle watch` to trigger incremental re-indexing

**CLI & terminal UI**
- [Cobra](https://github.com/spf13/cobra) — command structure and flag parsing
- [Lip Gloss](https://github.com/charmbracelet/lipgloss) — styled terminal output (scored query tables, graph views, status panels)
- [murli](https://github.com/allank/murli) — structured agent-facing command output (JSON envelopes, error codes, tool metadata annotations) shared across every command

**Configuration & testing**
- [BurntSushi/toml](https://github.com/BurntSushi/toml) — TOML config file parsing
- [testify](https://github.com/stretchr/testify) — test assertions and requirements

**Development tooling**
- [Claude Code](https://claude.ai/code) — the AI coding environment in which this project was built
- [Claude Sonnet 5](https://www.anthropic.com/) — the model that wrote the code
