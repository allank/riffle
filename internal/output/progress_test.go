package output_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/allank/riffle/internal/output"
	"github.com/stretchr/testify/assert"
)

// TestRenderProgressUsesFileUnitsNotDirs guards the historical bug that
// prompted this rework: total/done were a directory count vs. a note
// count respectively, so the percentage could exceed 100% on a vault
// with more notes per directory than directories overall. Both must now
// be the same unit (files).
func TestRenderProgressUsesFileUnitsNotDirs(t *testing.T) {
	text := output.RenderProgress("/vault", []string{".md"}, output.ProgressCounts{
		Total: 394, Changed: 14, Skipped: 312,
	}, 2.1)
	assert.Contains(t, text, "326 / 394 files")
	assert.NotContains(t, text, "dirs")
}

// TestRenderProgressClampsPercentageAtHundred guards the actual reported
// bug (dirs-vs-files unit mismatch produced 118%) as a defensive
// backstop at the rendering layer itself: even if a caller ever passes
// inconsistent units again, the displayed percentage must never exceed
// 100 -- reproducing the exact historical inputs (149 done against a
// stale 126 total).
func TestRenderProgressClampsPercentageAtHundred(t *testing.T) {
	text := output.RenderProgress("/vault", []string{".md"}, output.ProgressCounts{
		Total: 126, Changed: 149,
	}, 265.0)
	assert.Contains(t, text, "100%")
	assert.NotContains(t, text, "118%")
}

func TestRenderProgressShowsChunksProcessed(t *testing.T) {
	text := output.RenderProgress("/vault", []string{".md"}, output.ProgressCounts{
		Total: 10, Changed: 5, ChunksProcessed: 42,
	}, 1.0)
	assert.Contains(t, text, "Chunks: 42")
}

func TestRenderProgressShowsCurrentFileWhenSet(t *testing.T) {
	text := output.RenderProgress("/vault", []string{".md"}, output.ProgressCounts{
		Total: 10, Changed: 5, ChunksProcessed: 42, Current: "notes/hub.md",
	}, 1.0)
	assert.Contains(t, text, "notes/hub.md")
}

func TestRenderProgressOmitsEncodingLineWhenCurrentEmpty(t *testing.T) {
	text := output.RenderProgress("/vault", []string{".md"}, output.ProgressCounts{
		Total: 10, Changed: 5, ChunksProcessed: 42,
	}, 1.0)
	assert.NotContains(t, text, "Encoding")
}

func TestStartProgressReportsChunksAndCurrentFile(t *testing.T) {
	var buf bytes.Buffer
	stop := output.StartProgress(&buf, "/vault", []string{".md"}, 10, time.Now(), output.ProgressGetters{
		Changed:         func() int { return 3 },
		Skipped:         func() int { return 1 },
		ChunksProcessed: func() int { return 7 },
		Current:         func() string { return "notes/current.md" },
	})
	stop()

	out := buf.String()
	assert.Contains(t, out, "Chunks: 7")
	assert.Contains(t, out, "notes/current.md")
}
