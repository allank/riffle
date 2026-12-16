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
2. Run `riffle status`. If it fails with `no .riffle index found`, the vault needs a first build (see the rule below).
3. After notes change, refresh with `riffle index <vault>`. It is incremental and cheap. Skip this when `riffle watch` is running; it reindexes on change.

**Ask the user first** before a full build or a delete: `riffle index <vault>` with no index yet, `riffle index <vault> --full`, or `riffle clean`. A full build embeds every note and takes minutes of full CPU on a large vault.

Release binaries embed the model. A dev build needs both `RIFFLE_MODEL_PATH` and `RIFFLE_TOKENIZER_PATH` set.

## Two access paths

**CLI.** When stdout is not a terminal, every command prints the JSON envelope `{"status":"ok","result":{...}}`. `--format plain` prints the terse human text instead (for `query`, one path per line), `--format yaml` the envelope as YAML. Errors go to stderr as a JSON object `{code, error, message, suggestion, recoverable}`; parse stderr as JSON whenever stdout is not a terminal, whatever `--format` says. Exit codes: 0 ok, 1 no results or user error, 2 tool error.

**MCP.** `riffle watch <vault> --stdio` serves MCP over stdio and is the right choice for an agent host. Without `--stdio` it serves HTTP on `127.0.0.1:7424` (config `[watch] listen`). The HTTP server has no authentication, so bind `--listen` to `127.0.0.1:<port>`. `watch` builds the index itself if none exists, so the first start is a full build.

Tools and arguments (CLI equivalent in brackets):

- `riffle_query`: `q` (required), `top` (default 5), `threshold` [`riffle query <text> --top --threshold`]
- `riffle_graph`: `seed` (required), `depth` (default 2), `edge_types` (array) [`riffle graph <path> --depth --edge-types`]
- `riffle_status`: no arguments [`riffle status`]

Tool results are the same objects the CLI puts in `result`, as JSON in one text block. A tool failure arrives as a JSON-RPC error (code `-32603`) carrying the message, not as a tool result.

## Reading the output

`riffle <command> --schema` lists every result field. What the schema doesn't tell you:

- `query` results are in rank order, and rank fuses keyword and semantic rank plus a small centrality boost. `score` is cosine similarity only, so scores need not decrease down the list.
- `chunk_text` is the best-matching chunk, often enough to answer without opening the note. It is cut from the current file using offsets from the last index, so if the note changed since, it can be the wrong span: reindex, or open the note.
- `reached_via` is a path of `{edge_type, path}` steps whose last `path` is the nearest hub note.
- `--threshold` filters only semantic hits; keyword-only hits always pass.
- `status` `hygiene` counts are informational, not a list of problems to fix.

## Recipes

**Answer a question from the vault**

1. `riffle query "<question in plain words>" --top 3`
2. Answer from `chunk_text`. Open the note at `path` only when the chunk lacks the context you need.
3. To orient in an unfamiliar area, open the hub at the end of a result's `reached_via` rather than browsing folders.

**What links to this note?** `riffle graph <path> --edge-types explicit --depth 1`, then keep the edges whose `target` is the seed. The path is vault-relative and includes the extension, e.g. `notes/hub.md`.

**Is the vault healthy?** `riffle status` and report the `hygiene` block.

## When something fails

Read an MCP error message the same way as a CLI one.

- `no_results` (exit 1): rephrase or broaden the query, drop `--threshold`, then check `riffle status`.
- `no .riffle index found` or `open index ... (run riffle index first)`: first build; ask first.
- `index was built with model ...`: the model changed; ask first, then `riffle index <vault> --full`.
- `graph_error` `note not found`: the seed must be vault-relative with its extension. Find the right path with `riffle query` first.

## Known gaps

Fall back to reading or grepping files when you hit one of these:

- A `# comment` line inside a fenced code block counts as a heading, so `relevant_chunk` and chunk boundaries can be wrong in notes with code.
- The graph doesn't resolve `[[Note#Heading]]`, `[[folder/Note]]`, frontmatter `aliases` or inline `#tags`. Missing backlinks may exist under those forms.
- A symlinked directory has only its top-level files indexed.
- Semantic matching sees roughly the first 512 tokens of a long chunk; the rest is found by keyword only.
