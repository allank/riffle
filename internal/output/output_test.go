package output_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/allank/riffle/internal/output"
	"github.com/stretchr/testify/assert"
)

func TestPlainQuery(t *testing.T) {
	results := []output.QueryResult{
		{Path: "security/oauth2", Score: 0.91},
		{Path: "projects/auth", Score: 0.87},
	}
	var buf bytes.Buffer
	output.WritePlainQuery(&buf, results)
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	assert.Equal(t, "security/oauth2", lines[0])
	assert.Equal(t, "projects/auth", lines[1])
}

func TestJSONQuery(t *testing.T) {
	results := []output.QueryResult{
		{
			Path:          "security/oauth2/notes.md",
			Score:         0.91,
			RelevantChunk: "Token Rotation",
			ChunkText:     "Every refresh issues a new access token.",
			TokenEstimate: 12,
		},
	}
	var buf bytes.Buffer
	output.WriteJSONQuery(&buf, "OAuth", "/vault", true, results)
	out := buf.String()
	assert.Contains(t, out, `"query"`)
	assert.Contains(t, out, `"security/oauth2/notes.md"`)
	assert.Contains(t, out, `0.91`)
	assert.Contains(t, out, `"relevant_chunk": "Token Rotation"`)
	assert.Contains(t, out, `"chunk_text": "Every refresh issues a new access token."`)
	assert.Contains(t, out, `"token_estimate": 12`)
}

func TestPrettyQueryShowsChunkSnippet(t *testing.T) {
	results := []output.QueryResult{
		{
			Path:          "security/oauth2/notes.md",
			Score:         0.91,
			RelevantChunk: "Token Rotation",
			ChunkText:     "Every refresh issues a new access token.",
			TokenEstimate: 12,
		},
	}
	var buf bytes.Buffer
	output.WritePrettyQuery(&buf, "OAuth", "/vault", results)
	out := buf.String()
	assert.Contains(t, out, "security/oauth2/notes.md")
	assert.Contains(t, out, "Token Rotation")
	assert.Contains(t, out, "Every refresh issues a new access token.")
}

func TestPrettyStatusShowsNotesAndChunks(t *testing.T) {
	var buf bytes.Buffer
	output.WritePrettyStatus(&buf, "/vault/.riffle/index.bin", 42, 130, 1.2, 0, []string{".md"}, true, "bge-small-en-v1.5", "2026-05-02T10:00:00Z")
	out := buf.String()
	assert.Contains(t, out, "Notes indexed")
	assert.Contains(t, out, "42")
	assert.Contains(t, out, "Chunks indexed")
	assert.Contains(t, out, "130")
}

func TestStatusLLM(t *testing.T) {
	var buf bytes.Buffer
	output.WriteStatusLLM(&buf, "/vault/.riffle/index.bin", 42, 130, 1.2, 0, []string{".md"}, true, "bge-small-en-v1.5", "2026-05-02T10:00:00Z")
	out := buf.String()
	assert.Contains(t, out, "notes=42")
	assert.Contains(t, out, "chunks=130")
}

func TestIndexLLM(t *testing.T) {
	var buf bytes.Buffer
	output.WriteIndexLLM(&buf, "/vault", 14, 312, []string{".md"}, 2.1)
	out := buf.String()
	assert.Contains(t, out, "path=/vault")
	assert.Contains(t, out, "changed=14")
	assert.Contains(t, out, "skipped=312")
	assert.Contains(t, out, "ext=.md")
}
