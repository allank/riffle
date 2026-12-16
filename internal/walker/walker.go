package walker

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/merkle"
	"github.com/allank/riffle/internal/parser"
)

var hardExcludes = map[string]bool{
	".git": true, "node_modules": true, ".riffle": true, ".obsidian": true,
}

type Config struct {
	Root        string
	Extensions  []string
	Excludes    []string
	MaxDepth    int
	Concurrency int
	// IsUnchanged reports whether a directory's recursive content hash
	// matches what's already indexed — a true fast-skips the whole
	// subtree's notes without even reading them.
	IsUnchanged func(relPath string, merkleHash [32]byte) bool
	// IsNoteUnchanged reports whether a single note's own file hash
	// matches what's already indexed. Checked within directories that
	// aren't fast-skipped by IsUnchanged, so editing one note doesn't
	// force re-parsing every note in the same directory.
	IsNoteUnchanged func(relNotePath string, fileHash [32]byte) bool
	// OnTotalKnown is called exactly once per Walk call, synchronously,
	// with the total number of extension-matching files found by the
	// scan — 0 if the scan itself failed. It always fires before any
	// embedding dispatch begins (and before Walk can return), so a
	// caller blocking on it to learn the total can't deadlock, and
	// doesn't need a second, separate filesystem walk to get an accurate
	// progress-bar denominator (the scan already knows this count).
	OnTotalKnown func(total int)
	// OnFileStart is called, concurrently from worker goroutines, with a
	// note's relative path just before it's parsed and embedded — never
	// called for a note fast-skipped via IsNoteUnchanged, since nothing
	// is actually being encoded for those. Callers are responsible for
	// their own synchronization, the same contract IsNoteUnchanged
	// already has.
	OnFileStart func(relPath string)
	// OnChunkEmbedded is called, concurrently, once per chunk
	// successfully embedded — for callers tracking cumulative progress.
	// Same concurrency contract as OnFileStart.
	OnChunkEmbedded func()
}

// ChunkResult is one embedded chunk, ready for the caller to persist as a
// store.Chunk (offsets/heading/wordcount) plus a ChunkVector entry.
type ChunkResult struct {
	Heading   string
	StartByte int
	EndByte   int
	WordCount int
	Vector    []float32
}

// NoteResult is one indexed note (file). When Unchanged is true, every
// other field except RelPath/AbsPath/FileHash is zero — the caller is
// expected to carry over the note's existing record, chunks, and vectors
// from the previous index rather than re-deriving them.
type NoteResult struct {
	RelPath   string
	AbsPath   string
	FileHash  [32]byte
	Unchanged bool
	Title     string
	Tags      []string
	// HasFrontmatter is true if the file had a leading YAML frontmatter
	// block at all, independent of whether it had a tags field — used
	// for the no-frontmatter hygiene signal.
	HasFrontmatter bool
	// BodyText is the note's chunked body text rejoined into one string
	// (frontmatter already stripped) — indexed into the BM25 keyword
	// index. Not persisted itself; only its derived postings are.
	BodyText   string
	NoteVector []float32
	Chunks     []ChunkResult
	WikiLinks  []parser.WikiLink
}

type Walker struct {
	cfg     Config
	emb     embedder.Embedder
	visited sync.Map // key: uint64 inode → struct{}, for symlink cycle detection
}

// New creates a Walker. emb may be nil (walk only, no embedding — for tests).
func New(cfg Config, emb embedder.Embedder) *Walker {
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 1
	}
	return &Walker{cfg: cfg, emb: emb}
}

type dirInfo struct {
	relPath        string
	absPath        string
	fileHashes     [][32]byte
	fileHashByName map[string][32]byte
	subdirs        []string
	merkleHash     [32]byte
}

// Walk traverses the directory tree and emits one NoteResult per matching
// file. Directory traversal, exclusion, and depth limiting are unchanged
// from the folder-level design; what changed is the indexed unit —
// notes and their chunks, not folder summaries.
//
// One consequence of that pivot: a directory with zero matching files no
// longer produces any result at all. The v0.4 folder-level design indexed
// even empty directories as sparse, findable-by-path containers; there's
// no equivalent "directory as a node" concept left once notes are the
// unit of indexing, so that behavior isn't carried forward. A file that
// exists but is empty or unparseable is still indexed — see
// parseAndEmbed, which returns a minimal (zero-chunk) NoteResult rather
// than dropping it.
func (w *Walker) Walk(ctx context.Context) (<-chan NoteResult, <-chan error) {
	results := make(chan NoteResult, 64)
	errs := make(chan error, 1)

	go func() {
		defer close(results)
		defer close(errs)

		dirs := make(map[string]*dirInfo)

		// 1. Scan filesystem for metadata (non-recursive hashes of files)
		err := filepath.WalkDir(w.cfg.Root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}

			// skip is what to return for an entry that must not be walked.
			// For a symlink it must be nil: to WalkDir a symlink is a
			// non-directory entry, and SkipDir returned for a non-directory
			// skips every remaining entry in the parent directory.
			isSymlink := d.Type()&fs.ModeSymlink != 0
			skip := filepath.SkipDir
			if isSymlink {
				skip = nil
			}

			rel, _ := filepath.Rel(w.cfg.Root, path)
			isRoot := rel == "."

			if !isRoot {
				if !isSymlink && !d.IsDir() {
					return nil
				}
				name := d.Name()
				if hardExcludes[name] || w.isExcluded(name, rel) {
					return skip
				}
				depth := strings.Count(rel, string(os.PathSeparator)) + 1
				if w.cfg.MaxDepth > 0 && depth > w.cfg.MaxDepth {
					return skip
				}
			}

			// Handle symlinks: WalkDir uses Lstat so symlinks appear as non-dirs.
			// A symlink to a directory has only its top-level files read
			// (WalkDir does not descend into it).
			if isSymlink {
				info, statErr := os.Stat(path) // follow the symlink
				if statErr != nil || !info.IsDir() {
					return nil // broken link or symlink to a file
				}
				// Symlink to directory: check for cycles via inode
				if st, ok := info.Sys().(*syscall.Stat_t); ok {
					if _, loaded := w.visited.LoadOrStore(st.Ino, struct{}{}); loaded {
						return nil
					}
				}
			}

			select {
			case <-ctx.Done():
				return ctx.Err()
			default:
			}

			// Read immediate files and calculate their hashes
			entries, readErr := os.ReadDir(path)
			if readErr != nil {
				return nil
			}

			extSet := make(map[string]bool)
			for _, e := range w.cfg.Extensions {
				extSet[strings.ToLower(e)] = true
			}

			var fileHashes [][32]byte
			fileHashByName := make(map[string][32]byte)
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				if !extSet[strings.ToLower(filepath.Ext(e.Name()))] {
					continue
				}
				info, infoErr := e.Info()
				if infoErr != nil {
					continue
				}
				h := merkle.FileHash(e.Name(), info.ModTime(), info.Size())
				fileHashes = append(fileHashes, h)
				fileHashByName[e.Name()] = h
			}

			dirs[rel] = &dirInfo{
				relPath:        rel,
				absPath:        path,
				fileHashes:     fileHashes,
				fileHashByName: fileHashByName,
			}

			return nil
		})

		if err != nil {
			// OnTotalKnown must fire exactly once per Walk call regardless
			// of outcome — a caller blocking on it to learn the total
			// (see cmd/index.go's totalCh) would otherwise deadlock if the
			// scan phase itself fails before reaching the real count below.
			if w.cfg.OnTotalKnown != nil {
				w.cfg.OnTotalKnown(0)
			}
			errs <- err
			return
		}

		// 2. Build parent-child relationships
		for rel := range dirs {
			parent := filepath.Dir(rel)
			if parent != rel && parent != "" {
				if pInfo, ok := dirs[parent]; ok {
					pInfo.subdirs = append(pInfo.subdirs, rel)
				}
			}
		}

		// 3. Compute Merkle hashes recursively
		var computeMerkle func(string) [32]byte
		computeMerkle = func(relPath string) [32]byte {
			dInfo := dirs[relPath]
			if dInfo == nil {
				return [32]byte{}
			}
			if dInfo.merkleHash != [32]byte{} {
				return dInfo.merkleHash
			}

			var children [][32]byte
			children = append(children, dInfo.fileHashes...)
			for _, sub := range dInfo.subdirs {
				children = append(children, computeMerkle(sub))
			}
			dInfo.merkleHash = merkle.DirHash(children)
			return dInfo.merkleHash
		}

		for rel := range dirs {
			computeMerkle(rel)
		}

		if w.cfg.OnTotalKnown != nil {
			var total int
			for _, dInfo := range dirs {
				total += len(dInfo.fileHashByName)
			}
			w.cfg.OnTotalKnown(total)
		}

		// 4. Concurrently parse, chunk, and embed notes in each directory
		// whose recursive hash changed. Directories whose hash is
		// unchanged are skipped entirely — no file beneath them changed.
		sem := make(chan struct{}, w.cfg.Concurrency)
		var wg sync.WaitGroup

		for _, dInfo := range dirs {
			select {
			case <-ctx.Done():
				errs <- ctx.Err()
				return
			default:
			}

			if w.cfg.IsUnchanged != nil && w.cfg.IsUnchanged(dInfo.relPath, dInfo.merkleHash) {
				continue
			}

			for name, fileHash := range dInfo.fileHashByName {
				wg.Add(1)
				select {
				case sem <- struct{}{}:
				case <-ctx.Done():
					wg.Done()
					errs <- ctx.Err()
					return
				}

				go func(di *dirInfo, name string, fileHash [32]byte) {
					defer wg.Done()
					defer func() { <-sem }()

					relNotePath := filepath.Join(di.relPath, name)
					absNotePath := filepath.Join(di.absPath, name)

					if w.cfg.IsNoteUnchanged != nil && w.cfg.IsNoteUnchanged(relNotePath, fileHash) {
						select {
						case results <- NoteResult{RelPath: relNotePath, AbsPath: absNotePath, FileHash: fileHash, Unchanged: true}:
						case <-ctx.Done():
						}
						return
					}

					if w.cfg.OnFileStart != nil {
						w.cfg.OnFileStart(relNotePath)
					}
					result := w.parseAndEmbed(relNotePath, absNotePath, fileHash)
					select {
					case results <- result:
					case <-ctx.Done():
					}
				}(dInfo, name, fileHash)
			}
		}
		wg.Wait()
	}()

	return results, errs
}

func (w *Walker) parseAndEmbed(relPath, absPath string, fileHash [32]byte) NoteResult {
	result := NoteResult{RelPath: relPath, AbsPath: absPath, FileHash: fileHash}

	content, err := os.ReadFile(absPath)
	if err != nil {
		return result // treat as an empty/unreadable note — still indexed as a minimal record
	}

	note := parser.Parse(content)
	result.Title = note.Title
	result.Tags = note.Tags
	result.HasFrontmatter = note.HasFrontmatter
	result.WikiLinks = note.WikiLinks

	chunkTexts := make([]string, len(note.Chunks))
	for i, c := range note.Chunks {
		chunkTexts[i] = c.Text
	}
	result.BodyText = strings.Join(chunkTexts, "\n\n")

	if w.emb == nil {
		return result
	}

	if note.Summary != "" {
		if vec, err := w.emb.Embed(note.Summary); err == nil {
			result.NoteVector = vec
		}
	}

	for _, c := range note.Chunks {
		vec, err := w.emb.Embed(c.Text)
		if err != nil {
			continue
		}
		result.Chunks = append(result.Chunks, ChunkResult{
			Heading:   c.Heading,
			StartByte: c.StartByte,
			EndByte:   c.EndByte,
			WordCount: c.WordCount,
			Vector:    vec,
		})
		if w.cfg.OnChunkEmbedded != nil {
			w.cfg.OnChunkEmbedded()
		}
	}
	return result
}

// isExcluded reports whether a directory should be skipped. Patterns use
// filepath.Match glob syntax and match either the basename ("vendor",
// "*.gen") or the path relative to the vault root ("work/monorepo",
// "work/*/vendor"). This mirrors internal/watcher's isExcluded, so
// `riffle index` and `riffle watch` honour --exclude the same way.
func (w *Walker) isExcluded(name, rel string) bool {
	for _, pat := range w.cfg.Excludes {
		if matched, _ := filepath.Match(pat, name); matched {
			return true
		}
		cleanPat := filepath.Clean(pat)
		if rel == cleanPat || strings.HasPrefix(rel, cleanPat+string(os.PathSeparator)) {
			return true
		}
		if matched, _ := filepath.Match(cleanPat, rel); matched {
			return true
		}
	}
	return false
}
