package walker_test

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/allank/riffle/internal/walker"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fixedEmbedder returns a constant vector for any input -- enough to
// exercise the real chunk-embedding path (parseAndEmbed skips embedding
// entirely when the walker has no embedder at all) without depending on
// a real model.
type fixedEmbedder struct{}

func (fixedEmbedder) Embed(string) ([]float32, error) { return []float32{1, 0, 0, 0}, nil }
func (fixedEmbedder) Close() error                    { return nil }

func makeTree(t *testing.T) string {
	root := t.TempDir()
	dirs := []string{
		"security/oauth2",
		"projects/auth",
		"projects/api",
		".git/objects",
		"node_modules/react",
	}
	for _, d := range dirs {
		require.NoError(t, os.MkdirAll(filepath.Join(root, d), 0755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "security/readme.md"), []byte("Security overview"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "security/oauth2/token.md"), []byte("OAuth 2.0"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "projects/auth/readme.md"), []byte("Auth service"), 0644))
	return root
}

func collect(t *testing.T, results <-chan walker.NoteResult, errs <-chan error) []string {
	t.Helper()
	var paths []string
	for r := range results {
		paths = append(paths, r.RelPath)
	}
	for err := range errs {
		require.NoError(t, err)
	}
	sort.Strings(paths)
	return paths
}

func TestWalkerExcludesHardCoded(t *testing.T) {
	root := makeTree(t)
	cfg := walker.Config{Root: root, Extensions: []string{".md"}, Concurrency: 1}
	w := walker.New(cfg, nil)
	results, errs := w.Walk(context.Background())
	paths := collect(t, results, errs)

	for _, p := range paths {
		assert.NotContains(t, p, ".git", ".git must be excluded")
		assert.NotContains(t, p, "node_modules", "node_modules must be excluded")
	}
}

func TestWalkerFindsAllNotes(t *testing.T) {
	root := makeTree(t)
	cfg := walker.Config{Root: root, Extensions: []string{".md"}, Concurrency: 1}
	w := walker.New(cfg, nil)
	results, errs := w.Walk(context.Background())
	paths := collect(t, results, errs)

	assert.Contains(t, paths, filepath.Join("security", "readme.md"))
	assert.Contains(t, paths, filepath.Join("security", "oauth2", "token.md"))
	assert.Contains(t, paths, filepath.Join("projects", "auth", "readme.md"))
}

func TestWalkerDepthLimit(t *testing.T) {
	root := makeTree(t)
	cfg := walker.Config{Root: root, Extensions: []string{".md"}, MaxDepth: 1, Concurrency: 1}
	w := walker.New(cfg, nil)
	results, errs := w.Walk(context.Background())
	paths := collect(t, results, errs)

	// "security" is depth 1 (walked); "security/oauth2" and
	// "projects/auth" are depth 2 (excluded), so only the note directly
	// inside a depth-1 directory should be found.
	assert.Equal(t, []string{filepath.Join("security", "readme.md")}, paths)
}

// TestWalkerOnTotalKnownReportsFileCount guards the fix for the
// dirs-vs-files unit mismatch in the --pretty progress bar: OnTotalKnown
// must report the exact number of extension-matching files found by the
// walker's own metadata scan (already complete before any embedding
// dispatch begins), not a separately-computed directory count.
func TestWalkerOnTotalKnownReportsFileCount(t *testing.T) {
	root := makeTree(t) // 3 matching .md files, per makeTree's doc
	var total int
	cfg := walker.Config{
		Root: root, Extensions: []string{".md"}, Concurrency: 1,
		OnTotalKnown: func(n int) { total = n },
	}
	w := walker.New(cfg, nil)
	results, errs := w.Walk(context.Background())
	collect(t, results, errs) // drains until Walk's goroutine fully finishes

	assert.Equal(t, 3, total)
}

// TestWalkerOnTotalKnownFiresEvenWhenScanFails guards a real deadlock
// risk: a caller (see cmd/index.go) blocks on receiving from OnTotalKnown
// to learn the total before starting its progress bar. If the scan phase
// itself errors (e.g. context cancellation) before the normal total
// computation is reached, OnTotalKnown must still fire -- otherwise that
// caller would block forever, since the error is only visible on a
// separate channel it doesn't check until after unblocking.
func TestWalkerOnTotalKnownFiresEvenWhenScanFails(t *testing.T) {
	root := makeTree(t)
	var totalCalled bool
	var total int
	cfg := walker.Config{
		Root: root, Extensions: []string{".md"}, Concurrency: 1,
		OnTotalKnown: func(n int) { totalCalled = true; total = n },
	}
	w := walker.New(cfg, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled: the scan aborts on its first real directory
	results, errs := w.Walk(ctx)

	for range results {
	}
	var gotErr error
	for e := range errs {
		gotErr = e
	}

	require.Error(t, gotErr)
	assert.True(t, totalCalled, "OnTotalKnown must fire even when the scan phase fails")
	assert.Equal(t, 0, total)
}

// TestWalkerOnFileStartCalledForDirtyNotesOnly guards against the
// progress display showing "encoding: X" for a note that was actually
// just fast-skipped via IsNoteUnchanged (near-instantaneous, nothing is
// really being encoded).
func TestWalkerOnFileStartCalledForDirtyNotesOnly(t *testing.T) {
	root := makeTree(t)
	unchangedPath := filepath.Join("security", "readme.md")

	var mu sync.Mutex
	var started []string
	cfg := walker.Config{
		Root: root, Extensions: []string{".md"}, Concurrency: 2,
		IsNoteUnchanged: func(relNotePath string, _ [32]byte) bool {
			return relNotePath == unchangedPath
		},
		OnFileStart: func(relPath string) {
			mu.Lock()
			started = append(started, relPath)
			mu.Unlock()
		},
	}
	w := walker.New(cfg, nil)
	results, errs := w.Walk(context.Background())
	collect(t, results, errs)

	assert.NotContains(t, started, unchangedPath, "a fast-skipped (unchanged) note must not fire OnFileStart")
	assert.Contains(t, started, filepath.Join("security", "oauth2", "token.md"))
	assert.Contains(t, started, filepath.Join("projects", "auth", "readme.md"))
}

// TestWalkerOnChunkEmbeddedCountsChunks guards the cumulative
// chunks-processed counter the progress display reports.
func TestWalkerOnChunkEmbeddedCountsChunks(t *testing.T) {
	root := t.TempDir()
	// Two headings, each padded well past minChunkWords (50) so the
	// parser splits them into two distinct chunks rather than merging.
	content := "# Section One\n\n" + strings.Repeat("alpha ", 60) +
		"\n\n# Section Two\n\n" + strings.Repeat("beta ", 60)
	dir := filepath.Join(root, "topics")
	require.NoError(t, os.MkdirAll(dir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.md"), []byte(content), 0644))

	var chunksEmbedded atomic.Int64
	cfg := walker.Config{
		Root: root, Extensions: []string{".md"}, Concurrency: 1,
		OnChunkEmbedded: func() { chunksEmbedded.Add(1) },
	}
	w := walker.New(cfg, fixedEmbedder{})
	results, errs := w.Walk(context.Background())
	collect(t, results, errs)

	assert.EqualValues(t, 2, chunksEmbedded.Load())
}

// TestWalkerIndexesRootLevelNotes guards review C1: notes sitting directly
// in the vault root (home pages, MOCs, inbox notes) must be indexed, not
// only notes inside subdirectories.
func TestWalkerIndexesRootLevelNotes(t *testing.T) {
	root := makeTree(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "home.md"), []byte("Home"), 0644))
	cfg := walker.Config{Root: root, Extensions: []string{".md"}, Concurrency: 1}
	paths := walkAll(t, cfg)

	assert.Contains(t, paths, "home.md")
	assert.Contains(t, paths, filepath.Join("security", "readme.md"))
}

// TestWalkerRootNotesRespectDepthLimit checks the root directory counts as
// depth 0, so its notes are found even with the tightest depth limit.
func TestWalkerRootNotesRespectDepthLimit(t *testing.T) {
	root := makeTree(t)
	require.NoError(t, os.WriteFile(filepath.Join(root, "home.md"), []byte("Home"), 0644))
	cfg := walker.Config{Root: root, Extensions: []string{".md"}, MaxDepth: 1, Concurrency: 1}
	paths := walkAll(t, cfg)

	assert.Equal(t, []string{"home.md", filepath.Join("security", "readme.md")}, paths)
}

// TestWalkerRepeatedSymlinkDoesNotStopWalk guards review C2: returning
// filepath.SkipDir for a symlink (a non-directory entry to WalkDir) skips
// every remaining sibling in the parent directory. Two symlinks to the
// same directory used to stop the walk of everything sorted after them.
func TestWalkerRepeatedSymlinkDoesNotStopWalk(t *testing.T) {
	root := makeTree(t)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "zzz"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "zzz", "last.md"), []byte("Last"), 0644))
	require.NoError(t, os.Symlink(filepath.Join(root, "security"), filepath.Join(root, "link1")))
	require.NoError(t, os.Symlink(filepath.Join(root, "security"), filepath.Join(root, "link2")))

	cfg := walker.Config{Root: root, Extensions: []string{".md"}, Concurrency: 1}
	paths := walkAll(t, cfg)

	assert.Contains(t, paths, filepath.Join("projects", "auth", "readme.md"))
	assert.Contains(t, paths, filepath.Join("security", "readme.md"))
	assert.Contains(t, paths, filepath.Join("zzz", "last.md"))
}

// TestWalkerExcludedSymlinkDoesNotStopWalk covers the other SkipDir path
// for symlinks: a symlink whose name matches an exclude pattern.
func TestWalkerExcludedSymlinkDoesNotStopWalk(t *testing.T) {
	root := makeTree(t)
	require.NoError(t, os.Symlink(filepath.Join(root, "security"), filepath.Join(root, "alink")))

	cfg := walker.Config{Root: root, Extensions: []string{".md"}, Excludes: []string{"alink"}, Concurrency: 1}
	paths := walkAll(t, cfg)

	assert.Contains(t, paths, filepath.Join("projects", "auth", "readme.md"))
	assert.Contains(t, paths, filepath.Join("security", "readme.md"))
	for _, p := range paths {
		assert.False(t, strings.HasPrefix(p, "alink"), "excluded symlink must not be indexed: %s", p)
	}
}

// TestWalkerExcludesRelativePaths guards review C5: --exclude documents
// "directory names or relative paths", and the watcher honours relative
// paths, so the walker must too.
func TestWalkerExcludesRelativePaths(t *testing.T) {
	root := makeTree(t)
	cfg := walker.Config{
		Root: root, Extensions: []string{".md"}, Concurrency: 1,
		Excludes: []string{filepath.Join("projects", "auth")},
	}
	paths := walkAll(t, cfg)

	assert.NotContains(t, paths, filepath.Join("projects", "auth", "readme.md"))
	assert.Contains(t, paths, filepath.Join("security", "readme.md"))
}

// TestWalkerExcludesRelativePathGlobs checks glob patterns over relative
// paths ("security/*") are honoured, matching the watcher.
func TestWalkerExcludesRelativePathGlobs(t *testing.T) {
	root := makeTree(t)
	cfg := walker.Config{
		Root: root, Extensions: []string{".md"}, Concurrency: 1,
		Excludes: []string{filepath.Join("security", "*")},
	}
	paths := walkAll(t, cfg)

	assert.Contains(t, paths, filepath.Join("security", "readme.md"))
	assert.NotContains(t, paths, filepath.Join("security", "oauth2", "token.md"))
}

func walkAll(t *testing.T, cfg walker.Config) []string {
	t.Helper()
	results, errs := walker.New(cfg, nil).Walk(context.Background())
	return collect(t, results, errs)
}
