package output

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// ProgressCounts bundles one render's worth of indexing progress state —
// extracted once the growing positional parameter list (total, changed,
// skipped, chunksProcessed, current) matched the same "too many related
// params" shape StatusInfo was already extracted to solve. Total/Changed/
// Skipped are all file counts (not a directory-count denominator against
// a note-count numerator, the historical bug this fixed) — see
// internal/walker.Config.OnTotalKnown.
type ProgressCounts struct {
	Total           int
	Changed         int
	Skipped         int
	ChunksProcessed int
	// Current is the path of the note most recently picked up for
	// embedding — empty renders no "Encoding:" line at all.
	Current string
}

// RenderProgress returns the progress string: a 3-line summary (indexing
// header, file-count bar, changed/skipped/chunks/elapsed), plus a 4th
// "Encoding: <path>" line when counts.Current is non-empty. The
// percentage is clamped to 100 defensively, independent of whether every
// caller always supplies consistent units.
func RenderProgress(root string, exts []string, counts ProgressCounts, elapsed float64) string {
	done := counts.Changed + counts.Skipped
	extStr := strings.Join(exts, ",")

	var sb strings.Builder
	if counts.Total > 0 {
		pct := min(done*100/counts.Total, 100)
		bar := progressBar(pct, 24)
		fmt.Fprintf(&sb, " Indexing %s  [ext: %s]\n %s  %3d%%  %d / %d files\n Changed: %d   Skipped: %d   Chunks: %d   Elapsed: %.1fs",
			root, extStr, bar, pct, done, counts.Total, counts.Changed, counts.Skipped, counts.ChunksProcessed, elapsed)
	} else {
		fmt.Fprintf(&sb, " Indexing %s  [ext: %s]\n %d files processed\n Changed: %d   Skipped: %d   Chunks: %d   Elapsed: %.1fs",
			root, extStr, done, counts.Changed, counts.Skipped, counts.ChunksProcessed, elapsed)
	}
	if counts.Current != "" {
		fmt.Fprintf(&sb, "\n Encoding: %s", counts.Current)
	}
	return sb.String()
}

// ProgressGetters bundles the functions StartProgress polls on each tick
// to read live indexing state from concurrent goroutines.
type ProgressGetters struct {
	Changed         func() int
	Skipped         func() int
	ChunksProcessed func() int
	Current         func() string
}

// StartProgress starts a ticker that overwrites the progress display on w
// every 250ms, polling getters on each tick to read the current state.
// Returns a stop function; call it when indexing is done to render the
// final state.
func StartProgress(w io.Writer, root string, exts []string, total int, start time.Time, getters ProgressGetters) func() {
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	var mu sync.Mutex
	linesWritten := 0

	render := func() {
		text := RenderProgress(root, exts, ProgressCounts{
			Total:           total,
			Changed:         getters.Changed(),
			Skipped:         getters.Skipped(),
			ChunksProcessed: getters.ChunksProcessed(),
			Current:         getters.Current(),
		}, time.Since(start).Seconds())
		if linesWritten > 0 {
			// cursor up N rows, carriage-return to col 0, erase to end of screen
			fmt.Fprintf(w, "\033[%dA\r\033[J", linesWritten)
		}
		fmt.Fprint(w, text)
		linesWritten = strings.Count(text, "\n")
	}

	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				mu.Lock()
				render()
				mu.Unlock()
			case <-stopCh:
				return
			}
		}
	}()

	return func() {
		close(stopCh)
		<-doneCh
		mu.Lock()
		render() // final render with actual end-state counts
		fmt.Fprintln(w)
		mu.Unlock()
	}
}

func progressBar(pct, width int) string {
	filled := pct * width / 100
	var sb strings.Builder
	for i := 0; i < width; i++ {
		if i < filled {
			sb.WriteRune('█')
		} else {
			sb.WriteRune('░')
		}
	}
	return sb.String()
}
