# GitHub settings for the public face

Prepared 2026-12-16 against `allank/riffle` at `9cb33c8`. **Nothing here has
been run.** Each command targets the repository explicitly, so it works from
any directory.

Observed on 2026-12-16: visibility public, license MIT, homepage empty,
topics none, default social preview, 0 GitHub Releases (5 git tags).
Visibility, license, homepage and the Releases/Packages sidebar stay as they are.

## 1. Description: choose ONE

**Applied 2026-12-18:** option A, as reworded below for ADR-0007. The social preview PNG was re-rendered with the tagline "Go CLI" at the same time.

Run one block only; each overwrites the last.

**A (recommended).** Names the audience, the mechanisms people search for and the outcome, without claiming novelty.

```bash
gh repo edit https://github.com/allank/riffle --description 'Offline semantic index for Markdown and Obsidian vaults: hybrid keyword + semantic search, a wikilink graph and an MCP server in a Go CLI, so agents read the passage they need.'
```

**B.** Keep the current description. No command. Since [ADR-0007](../adr/0007-onnx-runtime-embedder.md) it is inaccurate: Riffle now needs ONNX Runtime beside the binary, so "single-binary" no longer holds. A and C were reworded for the same reason (2026-12-17).

> A single-binary CLI that builds and queries a semantic index of a local Markdown vault — primarily aimed at Obsidian vaults and other large note collections.

**C.** Outcome first, short.

```bash
gh repo edit https://github.com/allank/riffle --description 'Lets coding agents read the one passage they need from your notes instead of walking files. Offline, in Go.'
```

## 2. Topics (add 14; none exist today)

```bash
gh repo edit https://github.com/allank/riffle \
  --add-topic obsidian --add-topic obsidian-vault --add-topic markdown \
  --add-topic semantic-search --add-topic hybrid-search --add-topic embeddings \
  --add-topic bm25 --add-topic pagerank --add-topic mcp --add-topic mcp-server \
  --add-topic cli --add-topic golang --add-topic ai-agents \
  --add-topic knowledge-management
```

## 3. Read back

```bash
gh api --hostname github.com --method GET repos/allank/riffle \
  --jq '{description,homepage,topics,visibility}'
```

## 4. Social preview (manual; `gh` has no upload command)

1. Open https://github.com/allank/riffle/settings
2. **General → Social preview → Edit → Upload an image**
3. Choose `docs/assets/social-preview.png` (1280 × 640 PNG, 73 KB)

Social sites cache previews; a new image can take time to appear there.
