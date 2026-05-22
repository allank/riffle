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
	"github.com/allank/riffle/internal/summary"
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
	IsUnchanged func(relPath string, merkleHash [32]byte) bool
}

type Result struct {
	RelPath    string
	AbsPath    string
	MerkleHash [32]byte
	Vector     []float32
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
	relPath    string
	absPath    string
	fileHashes [][32]byte
	subdirs    []string
	merkleHash [32]byte
}

// Walk traverses the directory tree and emits Results.
func (w *Walker) Walk(ctx context.Context) (<-chan Result, <-chan error) {
	results := make(chan Result, 64)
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

			// Handle symlinks: WalkDir uses Lstat so symlinks appear as non-dirs.
			if d.Type()&fs.ModeSymlink != 0 {
				info, statErr := os.Stat(path) // follow the symlink
				if statErr != nil {
					return nil
				}
				if !info.IsDir() {
					return nil // symlink to file, skip
				}
				// Symlink to directory: check for cycles via inode
				if st, ok := info.Sys().(*syscall.Stat_t); ok {
					if _, loaded := w.visited.LoadOrStore(st.Ino, struct{}{}); loaded {
						return filepath.SkipDir
					}
				}
			} else if !d.IsDir() {
				return nil
			}

			rel, _ := filepath.Rel(w.cfg.Root, path)
			if rel == "." {
				return nil
			}

			name := d.Name()
			if hardExcludes[name] || w.isExcluded(name) {
				return filepath.SkipDir
			}

			depth := strings.Count(rel, string(os.PathSeparator)) + 1
			if w.cfg.MaxDepth > 0 && depth > w.cfg.MaxDepth {
				return filepath.SkipDir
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
				fileHashes = append(fileHashes, merkle.FileHash(e.Name(), info.ModTime(), info.Size()))
			}

			dirs[rel] = &dirInfo{
				relPath:    rel,
				absPath:    path,
				fileHashes: fileHashes,
			}

			return nil
		})

		if err != nil {
			errs <- err
			return
		}

		// 2. Build parent-child relationships
		for rel := range dirs {
			parent := filepath.Dir(rel)
			if parent != "." && parent != "" {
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

		// 4. Concurrently generate summaries and embeddings for directories
		sem := make(chan struct{}, w.cfg.Concurrency)
		var wg sync.WaitGroup

		for _, dInfo := range dirs {
			select {
			case <-ctx.Done():
				errs <- ctx.Err()
				return
			default:
			}

			wg.Add(1)
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				wg.Done()
				errs <- ctx.Err()
				return
			}

			go func(di *dirInfo) {
				defer wg.Done()
				defer func() { <-sem }()

				// If the directory has not changed, we can completely bypass summarization and embedding!
				if w.cfg.IsUnchanged != nil && w.cfg.IsUnchanged(di.relPath, di.merkleHash) {
					select {
					case results <- Result{
						RelPath:    di.relPath,
						AbsPath:    di.absPath,
						MerkleHash: di.merkleHash,
						Vector:     nil, // Indexer will reuse existing vector
					}:
					case <-ctx.Done():
					}
					return
				}

				var vec []float32
				if w.emb != nil {
					sumText, _ := summary.Build(di.absPath, di.relPath, summary.Config{
						Extensions: w.cfg.Extensions,
						MaxTokens:  512,
					})
					vec, _ = w.emb.Embed(sumText)
				}

				select {
				case results <- Result{
					RelPath:    di.relPath,
					AbsPath:    di.absPath,
					MerkleHash: di.merkleHash,
					Vector:     vec,
				}:
				case <-ctx.Done():
				}
			}(dInfo)
		}
		wg.Wait()
	}()

	return results, errs
}

// Count returns the number of indexable directories without embedding.
// Used by the --pretty progress bar to show a completion percentage.
func (w *Walker) Count(ctx context.Context) int {
	var n int
	filepath.WalkDir(w.cfg.Root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(w.cfg.Root, path)
		if rel == "." {
			return nil
		}
		name := d.Name()
		if hardExcludes[name] || w.isExcluded(name) {
			return filepath.SkipDir
		}
		depth := strings.Count(rel, string(os.PathSeparator)) + 1
		if w.cfg.MaxDepth > 0 && depth > w.cfg.MaxDepth {
			return filepath.SkipDir
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}
		n++
		return nil
	})
	return n
}

func (w *Walker) isExcluded(name string) bool {
	for _, pat := range w.cfg.Excludes {
		if matched, _ := filepath.Match(pat, name); matched {
			return true
		}
	}
	return false
}
