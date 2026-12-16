# CLI output contract: TTY detection, the murli envelope, and `--format`

**Status:** accepted (2026-12-16)

Since the murli integration (`6d3ca65`, 2026-05-23) the output mode has been chosen by whether stdout is a terminal, not by `--format`: a terminal gets human text, and anything else (an agent, a pipe, a subprocess) gets the murli JSON envelope. That change shipped without a decision record. The PRD and README still promised a terse one-path-per-line default, `--format` was parsed and then ignored, and the CLI and the MCP tools returned the same data under different field names (review A2, D1, D2).

We are keeping the murli envelope as the default for non-terminal callers, making `--format` work as an explicit override, and giving the CLI and MCP one field vocabulary.

## The contract

**Mode selection**, in order:

1. `--format plain|json|yaml`, when given, wins over everything else.
2. `--agent` forces the JSON envelope.
3. Otherwise: stdout is a terminal → human text; not a terminal → JSON envelope.

**Formats:**

- `plain`: the human text a terminal would get. `query` prints one path per line (the token-cheap list the README has always advertised); `index`, `status` and `graph` print a one-line `key=value` summary; `clean` prints `removed <path>`. `--pretty` still selects the styled view.
- `json`: the murli envelope, `{"status":"ok","result":{...}}`.
- `yaml`: the same envelope with the same field names, encoded as YAML (map keys sorted).
- An unknown value fails before any work starts: exit 1, error type `invalid_argument`.

**Errors** are written by murli: human `Error:`/`Hint:` lines on stderr when stdout is a terminal, and a JSON object (`code`, `error`, `message`, `suggestion`, `recoverable`) on stderr otherwise. `--format json` and `--format yaml` also switch errors to JSON, so a caller that asked for structured output gets structured errors on a terminal too. `--format plain` does not change error output. Exit codes: 0 success, 1 user error or no results, 2 tool error. An error that carries its own type and code (such as `no_results`) now keeps them on a terminal as well.

**One vocabulary for the CLI and MCP.** `riffle query` and `riffle_query` return the same object: `query`, `root` (absolute vault root), `relative`, `results[]`. Each result has `path`, `score`, `relevant_chunk`, `chunk_text`, `token_estimate`, `centrality_score` and `reached_via`; `reached_via` is always present and is `[]` when empty. `riffle status` and `riffle_status` return the same object, using the CLI's existing names (`index_path`, `notes_count`, `chunks_count`, `stale_entries`, `index_size_mb`, `extensions`, `relative_paths`, `embedding_model`, `last_built`, `hygiene`); the MCP tool adds `mode`. `riffle graph` and `riffle_graph` already shared one payload. The payload types live in `internal/output` and both paths use them, so the shapes cannot drift apart again.

## Why

- **The envelope stays the default for agents.** Agents are the primary non-terminal callers. A fixed `status` field and JSON errors on stderr are easier to handle reliably than parsing free text, and murli's `--schema` describes the envelope. Changing the default back to plain paths would break every existing caller of the envelope.
- **`--format` is an explicit override, not removed.** A caller that wants the cheap path list (a shell pipeline, or an agent saving tokens) can ask for `--format plain`. YAML costs nothing extra once the payloads are typed.
- **The config file's `format` key is not read.** A config default that changed what non-terminal callers receive would silently break agents running under that user's config. Only a flag on the command line can override detection.
- **The CLI's field names won** over the MCP ones because they are descriptive (`notes_count`, not `notes`), they were already published in `--schema`, and the CLI has more callers.

## Consequences

- **Breaking for MCP clients:** `riffle_query` now returns an object, not a bare array, and `riffle_status` fields are renamed (`index`→`index_path`, `notes`→`notes_count`, `chunks`→`chunks_count`, `size` (string)→`index_size_mb` (float), `stale`→`stale_entries`, `ext`→`extensions`, `model`→`embedding_model`, `built`→`last_built`).
- **Breaking for CLI JSON consumers that relied on omission:** `reached_via` is now always present. `root` is now always absolute, even when `--index` was given a relative path.
- `--format plain` from a non-terminal still produces JSON errors on stderr. Parse stderr as JSON whenever stdout is not a terminal, whatever `--format` is.
- `riffle watch` has no `--format`: its stdout is a startup log line and its results go over MCP.
