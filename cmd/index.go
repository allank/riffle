package cmd

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/allank/murli"
	murlicobra "github.com/allank/murli/cobra"
	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/config"
	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/indexbuild"
	"github.com/allank/riffle/internal/output"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
)

func init() {
	rootCmd.AddCommand(indexCmd)
	indexCmd.Flags().Bool("full", false, "Force full re-index")
	indexCmd.Flags().Int("depth", 0, "Maximum directory depth (0=unlimited)")
	indexCmd.Flags().StringSlice("ext", nil, "File extensions to include")
	indexCmd.Flags().StringSlice("exclude", nil, "Directory names or relative paths to exclude from walking and indexing")
	indexCmd.Flags().Int("concurrency", 0, "Goroutine count (0=NumCPU)")
	indexCmd.Flags().Bool("pretty", false, "Show progress")

	murlicobra.Annotate(indexCmd, murli.Metadata{
		AgentDescription: "Builds or updates the semantic note/chunk index recursively. Uses bottom-up Merkle Tree propagation for incremental O(1) change detection and caching.",
		WhenToUse:        "Use when you want to create an index for a folder or refresh an existing index after directories or markdown files have changed.",
		Idempotent:       true,
		Arguments: []murli.ArgumentMetadata{
			{Name: "path", Type: "string", Required: true, Description: "Directory path to index"},
		},
		Returns: &murli.ReturnSchema{
			Type:        "json",
			Description: "Summary of indexed files and duration",
			Shape: map[string]any{
				"path":             "string (absolute path of the index root)",
				"changed":          "int (count of notes updated/indexed)",
				"skipped":          "int (count of unchanged cached notes skipped)",
				"extensions":       "[]string (file extensions processed)",
				"duration_seconds": "float (elapsed time in seconds)",
			},
		},
		Examples: []string{
			"riffle index . --pretty",
			"riffle index /path/to/vault --full",
		},
	})
}

var indexCmd = &cobra.Command{
	Use:   "index <path>",
	Short: "Build or update the semantic index",
	Args:  cobra.ExactArgs(1),
	RunE:  runIndex,
}

func runIndex(cmd *cobra.Command, args []string) error {
	root, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	cfg, err := config.Load(config.DefaultPath())
	if err != nil {
		return err
	}
	if ext, _ := cmd.Flags().GetStringSlice("ext"); len(ext) > 0 {
		cfg.Ext = ext
	}
	if d, _ := cmd.Flags().GetInt("depth"); d > 0 {
		cfg.Depth = d
	}
	if ex, _ := cmd.Flags().GetStringSlice("exclude"); len(ex) > 0 {
		cfg.Exclude = append(cfg.Exclude, ex...)
	}
	if c, _ := cmd.Flags().GetInt("concurrency"); c > 0 {
		cfg.Concurrency = c
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = runtime.NumCPU()
	}
	pretty, _ := cmd.Flags().GetBool("pretty")
	full, _ := cmd.Flags().GetBool("full")

	indexDir := filepath.Join(root, ".riffle")
	if err := os.MkdirAll(indexDir, 0755); err != nil {
		return err
	}
	indexPath := filepath.Join(indexDir, "index.bin")

	emb, err := loadEmbedder()
	if err != nil {
		return fmt.Errorf("embedder: %w", err)
	}
	defer emb.Close()

	// Load existing store for incremental hashing. An index built with a
	// different embedding model (or an unsupported format version) has
	// vectors that aren't comparable to what the current model would
	// produce — treat it the same as no existing index, forcing every
	// note to be seen as dirty (see IsNoteUnchanged below), i.e. a full
	// re-embed, without erroring or requiring the caller to pass --full.
	var existing *store.Store
	if !full {
		if noteIdx, err := vector.New(384, 0); err == nil {
			if chunkIdx, err := vector.New(384, 0); err == nil {
				if s, err := store.Open(indexPath, noteIdx, chunkIdx); err == nil && !s.ModelMismatch(embedder.ModelName) {
					existing = s
				}
			}
		}
	}

	// totalCh receives exactly one value: the total file count, sent by
	// the walker once its metadata scan completes and before any
	// embedding dispatch begins (see walker.Config.OnTotalKnown) — a
	// buffered channel so the send never blocks even when --pretty isn't
	// passed and nothing ever reads it.
	totalCh := make(chan int, 1)
	var chunksProcessed atomic.Int64
	var currentFile atomic.Pointer[string]
	emptyFile := ""
	currentFile.Store(&emptyFile)

	wCfg := walker.Config{
		Root:        root,
		Extensions:  cfg.Ext,
		Excludes:    cfg.Exclude,
		MaxDepth:    cfg.Depth,
		Concurrency: cfg.Concurrency,
		IsNoteUnchanged: func(relNotePath string, fileHash [32]byte) bool {
			if existing == nil {
				return false
			}
			node, ok := existing.NodeByPath(relNotePath)
			return ok && node.MerkleHash == fileHash
		},
		OnTotalKnown: func(total int) { totalCh <- total },
		OnFileStart: func(relPath string) {
			p := relPath
			currentFile.Store(&p)
		},
		OnChunkEmbedded: func() { chunksProcessed.Add(1) },
	}
	w := walker.New(wCfg, emb)

	start := time.Now()
	results, errs := w.Walk(cmd.Context())

	newStore := store.New(root, cfg.Ext)
	newStore.SetModel(embedder.ModelName)
	noteIdx, err := vector.New(384, 1000)
	if err != nil {
		return err
	}
	chunkIdx, err := vector.New(384, 1000)
	if err != nil {
		return err
	}
	newStore.Vector = noteIdx
	newStore.ChunkVector = chunkIdx
	bm25Idx := bm25.New()
	newStore.BM25 = bm25Idx
	idx := indexbuild.Indexes{Note: noteIdx, Chunk: chunkIdx, BM25: bm25Idx}

	// Atomic counters so the progress ticker goroutine can read them safely.
	var changed, skipped atomic.Int64
	// processOne is only ever invoked from the single results-channel
	// consumer loop below (the walker's own goroutines only write to that
	// channel), so appending to newStore/idx/dirtyNoteIDs here needs no
	// additional synchronization.
	var dirtyNoteIDs []uint32

	processOne := func(r walker.NoteResult) {
		if r.Unchanged {
			if existing != nil {
				indexbuild.CarryOverNote(existing, r.RelPath, newStore, idx)
			}
			skipped.Add(1)
			return
		}
		dirtyNoteIDs = append(dirtyNoteIDs, indexbuild.AddNote(newStore, idx, r))
		changed.Add(1)
	}

	if pretty {
		total := <-totalCh
		stopProgress := output.StartProgress(os.Stderr, root, cfg.Ext, total, start, output.ProgressGetters{
			Changed:         func() int { return int(changed.Load()) },
			Skipped:         func() int { return int(skipped.Load()) },
			ChunksProcessed: func() int { return int(chunksProcessed.Load()) },
			Current:         func() string { return *currentFile.Load() },
		})
		for r := range results {
			processOne(r)
		}
		var walkErr error
		for e := range errs {
			walkErr = e
		}
		// Clear the "currently encoding" line before the final render —
		// every file has been processed by this point, so the last
		// worker's path lingering on-screen would misleadingly read as
		// still in progress.
		currentFile.Store(&emptyFile)
		stopProgress()
		if walkErr != nil {
			return walkErr
		}
	} else {
		for r := range results {
			processOne(r)
		}
		for err := range errs {
			return err
		}
	}

	writer := murlicobra.NewWriter(cmd)

	indexbuild.ComputeCrossNoteHygiene(newStore)
	if err := indexbuild.BuildGraph(newStore, existing, dirtyNoteIDs); err != nil {
		return fmt.Errorf("build graph: %w", err)
	}
	indexbuild.ComputePageRank(newStore)

	if err := newStore.Save(indexPath); err != nil {
		return fmt.Errorf("save index: %w", err)
	}

	dur := time.Since(start).Seconds()

	payload := map[string]any{
		"path":             root,
		"changed":          int(changed.Load()),
		"skipped":          int(skipped.Load()),
		"extensions":       cfg.Ext,
		"duration_seconds": dur,
	}

	humanText := fmt.Sprintf("indexed path=%s changed=%d skipped=%d ext=%s duration=%.1fs",
		root, int(changed.Load()), int(skipped.Load()), strings.Join(cfg.Ext, ","), dur)

	writer.WriteSuccess(humanText, payload)
	return nil
}
