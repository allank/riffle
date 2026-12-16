---
name: riffle
description: Search a local Markdown or Obsidian vault with Riffle instead of listing or grepping files. Use when you need the note or passage that answers a question and don't know which file holds it, when you need a note's backlinks or neighbours, or when you need to check whether a vault's Riffle index exists and is healthy.
---

# Riffle

Riffle keeps a semantic and keyword index of a Markdown vault in `<vault>/.riffle/index.bin`. One query returns the best-matching chunk of each note, so you read a passage instead of opening files.

Reach for it when the question is about content or structure:

- `query`: concept or keyword search when you don't know which note holds the answer.
- `graph`: structure. What links to a note, and its neighbours by edge type.
- `status`: whether an index exists, how big it is, and vault hygiene counts.

When you already know the file and want an exact string in it, read or grep that file directly.

## Setup

1. Find the index. Commands walk up from the current directory looking for `.riffle/`. From elsewhere, pass `--index <vault>`.
2. Run `riffle status`. Success means the index is ready. If it fails with `no .riffle index found`, ask the user before running `riffle index <vault>`: the first build embeds every note and takes minutes of full CPU on a large vault.
3. After notes change, refresh with `riffle index <vault>`. It is incremental and cheap. Skip this when `riffle watch` is running; it reindexes on change.

Release binaries embed the model. A dev build needs both `RIFFLE_MODEL_PATH` and `RIFFLE_TOKENIZER_PATH` set.

## Two access paths

**CLI.** When stdout is not a terminal, every command prints the JSON envelope `{"status":"ok","result":{...}}`. `--format plain` prints the terse human text instead (for `query`, one path per line), `--format yaml` the envelope as YAML. Errors go to stderr as a JSON object `{code, error, message, suggestion, recoverable}`; parse stderr as JSON whenever stdout is not a terminal, whatever `--format` says. Exit codes: 0 ok, 1 no results or user error, 2 tool error. `riffle <command> --schema` describes a command's result shape.

**MCP.** `riffle watch <vault> --stdio` serves MCP over stdio and is the right choice for an agent host. Without `--stdio` it serves HTTP on `127.0.0.1:7424` (config `[watch] listen`). The HTTP server has no authentication: keep `--listen` on a loopback address such as `127.0.0.1:<port>`, and never suggest `0.0.0.0`, `:<port>` or a LAN address. `watch` builds the index itself if none exists, so the first start is as slow as `riffle index`.

Tools and arguments (CLI equivalent in brackets):

- `riffle_query`: `q` (required), `top` (default 5), `threshold` [`riffle query <text> --top --threshold`]
- `riffle_graph`: `seed` (required), `depth` (default 2), `edge_types` (array) [`riffle graph <path> --depth --edge-types`]
- `riffle_status`: no arguments [`riffle status`]

Tool results are the same objects the CLI puts in `result`, as JSON in one text block. `riffle_status` adds `mode` (`events` or `polling`).

## Reading the output

**query** → `query`, `root` (absolute vault root), `relative`, `results[]`, in rank order. Each result:

- `path`: the note, relative to `root` (absolute with `--relative=false`).
- `relevant_chunk`: heading of the best-matching chunk.
- `chunk_text`: that chunk's text. Often enough to answer without opening the note.
- `token_estimate`: rough token count of `chunk_text` (chars/4).
- `score`: cosine similarity of the best chunk. It is not the sort key (rank fuses keyword and semantic rank plus a small centrality boost), so scores need not decrease down the list.
- `centrality_score`: the note's PageRank in the link graph. Higher means more of a hub.
- `reached_via`: always present. A short path of `{edge_type, path}` steps to the nearest hub note; `[]` when the note is already central or nothing central is near.

`--threshold` filters only semantic hits; keyword-only hits always pass.

**graph** → `seed`, `depth`, `edge_types`, `nodes[]` (`path`, `hop` from the seed), `edges[]` (`source`, `target`, `type` = `explicit` | `semantic` | `tag`, `weight`, `context` = the sentence around the link).

**status** → `index_path`, `notes_count`, `chunks_count`, `index_size_mb`, `extensions`, `relative_paths`, `embedding_model`, `last_built`, `stale_entries` (reserved, always 0), and `hygiene`: `total_notes` plus `{count, percentage}` for `isolated`, `untagged`, `no_frontmatter`, `short`, `broken_link`, `stub`. Hygiene is informational, not a list of problems to fix.

## Recipes

**Answer a question from the vault**

1. `riffle query "<question in plain words>" --top 3`
2. Answer from `chunk_text`. Open the note at `path` only when the chunk lacks the context you need.
3. To orient in an unfamiliar area, open the last `path` in a result's `reached_via` (the hub) rather than browsing folders.

**What links to this note?** `riffle graph <path> --edge-types explicit --depth 1`, then keep the edges whose `target` is the seed. The path is vault-relative and includes the extension, e.g. `notes/hub.md`.

**Is the vault healthy?** `riffle status` and report the `hygiene` block.

## When something fails

- `no_results` (exit 1): rephrase or broaden the query, drop `--threshold`, then check `riffle status`.
- `no .riffle index found` or `open index ... (run riffle index first)`: ask the user before running `riffle index <vault>`.
- `index was built with model ...`: the model changed. Ask, then run `riffle index <vault> --full`.
- `graph_error` `note not found`: the seed must be vault-relative with its extension. Find the right path with `riffle query` first.
- Over MCP, a tool failure arrives as a JSON-RPC error (code `-32603`) with the message, not as a tool result. Read the message the same way.
- `riffle clean` deletes the whole index, which is slow to rebuild. Run it only when the user asks for it.

## Known gaps

Fall back to reading or grepping files when you hit one of these:

- `chunk_text` is cut from the current file using offsets from the last index. If the note changed since, the text can be the wrong span. Reindex, or open the note.
- A `# comment` line inside a fenced code block counts as a heading, so `relevant_chunk` and chunk boundaries can be wrong in notes with code.
- The graph doesn't resolve `[[Note#Heading]]`, `[[folder/Note]]`, frontmatter `aliases` or inline `#tags`. Missing backlinks may exist under those forms.
- A symlinked directory has only its top-level files indexed.
- Semantic matching sees roughly the first 512 tokens of a long chunk; the rest is found by keyword only.
