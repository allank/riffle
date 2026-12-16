package mcpserver

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/allank/riffle/skills"
)

var (
	toolLine = regexp.MustCompile("(?m)^- `(riffle_[a-z]+)`: ([^\\[\\n]*)")
	argName  = regexp.MustCompile("`([a-z_]+)`")
)

// The agent skill (skills/riffle/SKILL.md) must name only MCP tools that
// both transports serve, so it cannot drift from the server.
func TestSkill_NamesOnlyRealTools(t *testing.T) {
	lists := map[string]any{
		"http":  (&Server{}).handleToolsList(),
		"stdio": (&StdioServer{}).handleToolsList(),
	}
	for transport, list := range lists {
		known := map[string]map[string]any{}
		for _, tool := range list.(map[string]any)["tools"].([]any) {
			m := tool.(map[string]any)
			props := m["inputSchema"].(map[string]any)["properties"].(map[string]any)
			known[m["name"].(string)] = props
		}
		for _, name := range regexp.MustCompile(`riffle_[a-z]+`).FindAllString(string(skills.Riffle), -1) {
			assert.Contains(t, known, name, "SKILL.md names %s, which the %s server does not list", name, transport)
		}
		// Argument names on the skill's tool lines, e.g.
		// "- `riffle_query`: `q` (required), `top` ... [CLI equivalent]".
		for _, m := range toolLine.FindAllStringSubmatch(string(skills.Riffle), -1) {
			for _, a := range argName.FindAllStringSubmatch(m[2], -1) {
				assert.Contains(t, known[m[1]], a[1], "SKILL.md: %s has no argument %s on the %s server", m[1], a[1], transport)
			}
		}
	}
}
