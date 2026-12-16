# The agent skill is embedded in the binary

**Status:** accepted (2026-12-16)

Agents need a short, procedural guide to Riffle: when to use it, how to read each field, and what not to do (run `riffle clean`, bind `watch` to a non-loopback address). The guide is only useful if it matches the binary the agent is calling. The output contract and the MCP field names changed in ADR-0005, and a guide copied once from the repository or a website would now be wrong without anyone noticing.

We ship the guide as `skills/riffle/SKILL.md`, embed it in the binary with `go:embed` (package `skills`), and expose it through one command:

- `riffle skill` prints it. It follows ADR-0005 like every other command: the raw Markdown on a terminal or with `--format plain`, the murli envelope `{name, version, content}` otherwise.
- `riffle skill --install <dir>` writes `<dir>/riffle/SKILL.md` and reports `{path, action}`, where `action` is `created`, `replaced` or `unchanged`. If a different file is already there it refuses (exit 1, error `file_exists`) unless `--force` is given, so a hand-edited skill is never overwritten silently. Installing the same content again succeeds as `unchanged`.

## Why

- **Version match by construction.** The skill is compiled into the binary it describes, so upgrading Riffle and re-running `riffle skill --install` is the whole update. There is no second artefact to publish or keep in step.
- **One source file.** `skills/riffle/SKILL.md` is both the embedded copy and the file a reader browses on GitHub. A test fails if the embedded bytes differ from the file.
- **Drift is caught by tests, not review.** A test fails if the skill names a `--flag` no command has, and another fails if it names an MCP tool, or a tool argument, that either transport does not serve.
- **No host-specific install logic.** Agent hosts keep skills in different places. `--install` takes the skills directory and writes the conventional `<name>/SKILL.md` layout inside it, rather than guessing a host's path.

## Consequences

- Changing the skill means rebuilding the binary. The skill's content is reviewed like code.
- `riffle skill > SKILL.md` from a script writes the JSON envelope, because stdout is not a terminal. Use `--format plain` or `--install`. The README says so.
- The skill must be revised whenever a command, flag, field or MCP tool changes, and when a "known gap" it lists is fixed. The tests catch removed names, not changed meanings.
