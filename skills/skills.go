// Package skills embeds the agent skills that ship inside the riffle
// binary, so an installed skill always matches the installed version
// (ADR-0006).
package skills

import _ "embed"

// Riffle is the content of skills/riffle/SKILL.md.
//
//go:embed riffle/SKILL.md
var Riffle []byte
