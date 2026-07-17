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
	"github.com/allank/riffle/internal/config"
	"github.com/allank/riffle/internal/embedder"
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
	indexCmd.Flags().Int("concurrency", 0, "Goroutine count (0=NumCPU)")
	indexCmd.Flags().Bool("pretty", false, "Show progress")

	murlicobra.Annotate(indexCmd, murli.Metadata{
		AgentDescription: "Builds or updates the semantic directory summary index recursively. Uses bottom-up Merkle Tree propagation for incremental O(1) change detection and caching.",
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
				"changed":          "int (count of directories updated/indexed)",
				"skipped":          "int (count of unchanged cached directories skipped)",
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
	// node to be seen as dirty (see IsUnchanged below), i.e. a full
	// re-embed, without erroring or requiring the caller to pass --full.
	var existing *store.Store
	if !full {
		if idx, err := vector.New(384, 0); err == nil {
			if s, err := store.Open(indexPath, idx); err == nil && !s.ModelMismatch(embedder.ModelName) {
				existing = s
			}
		}
	}

	wCfg := walker.Config{
		Root:        root,
		Extensions:  cfg.Ext,
		MaxDepth:    cfg.Depth,
		Concurrency: cfg.Concurrency,
		IsUnchanged: func(relPath string, merkleHash [32]byte) bool {
			if existing != nil {
				if node, ok := existing.NodeByPath(relPath); ok {
					return node.MerkleHash == merkleHash
				}
			}
			return false
		},
	}
	w := walker.New(wCfg, emb)

	start := time.Now()
	results, errs := w.Walk(cmd.Context())

	newStore := store.New(root, cfg.Ext)
	newStore.SetModel(embedder.ModelName)
	idx, err := vector.New(384, 1000)
	if err != nil {
		return err
	}
	newStore.Vector = idx

	// Atomic counters so the progress ticker goroutine can read them safely.
	var changed, skipped atomic.Int64
	var nextVID uint32

	processOne := func(r walker.Result) {
		vid := nextVID
		nextVID++

		if existing != nil {
			if existNode, ok := existing.NodeByPath(r.RelPath); ok {
				if existNode.MerkleHash == r.MerkleHash {
					if existing.Vector != nil {
						if vec, ok := existing.Vector.Get(uint64(existNode.VectorID)); ok {
							_ = idx.Add(uint64(vid), vec)
						}
					}
					newStore.AddNode(store.Node{
						RelPath:    r.RelPath,
						MerkleHash: r.MerkleHash,
						VectorID:   vid,
						MTime:      existNode.MTime,
					})
					skipped.Add(1)
					return
				}
			}
		}

		if r.Vector != nil {
			_ = idx.Add(uint64(vid), r.Vector)
		}
		newStore.AddNode(store.Node{
			RelPath:    r.RelPath,
			MerkleHash: r.MerkleHash,
			VectorID:   vid,
		})
		changed.Add(1)
	}

	if pretty {
		total := w.Count(cmd.Context())
		stopProgress := output.StartProgress(os.Stderr, root, cfg.Ext, total, start,
			func() int { return int(changed.Load()) },
			func() int { return int(skipped.Load()) },
		)
		for r := range results {
			processOne(r)
		}
		var walkErr error
		for e := range errs {
			walkErr = e
		}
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
