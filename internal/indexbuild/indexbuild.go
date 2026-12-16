// Package indexbuild holds the note/chunk store-building and query logic
// shared between internal/indexer.Manager and cmd/index.go/cmd/query.go's
// independent Reindex/Query-shaped implementations. AddNote/CarryOverNote
// were extracted after both grew near-identical ~60-line vector-ID
// remapping logic for carrying unchanged notes' chunks over into a
// freshly built store. Query was designed shared from the start — its
// BM25 + chunk-HNSW + Reciprocal Rank Fusion logic is materially riskier
// to keep in sync across two copies than the simpler carry-over logic
// was.
package indexbuild

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/allank/riffle/internal/bm25"
	"github.com/allank/riffle/internal/embedder"
	"github.com/allank/riffle/internal/store"
	"github.com/allank/riffle/internal/vector"
	"github.com/allank/riffle/internal/walker"
)

// rrfK is Reciprocal Rank Fusion's rank-damping constant. 60 is the
// standard default from Cormack et al. (2009) — see
// docs/riffle-prior-art-and-positioning.md.
const rrfK = 60

// Indexes bundles the three per-store index handles that always travel
// together when building or carrying over a note. Collapsed into one
// type after AddNote/CarryOverNote's positional parameter list grew a
// third time (note vector, chunk vector, BM25) — the next new recall
// structure adds a field here instead of a fourth parameter everywhere.
type Indexes struct {
	Note  vector.Index
	Chunk vector.Index
	BM25  *bm25.Index
}

// AddNote appends a freshly parsed-and-embedded note, its chunks, and its
// wikilinks to newStore, registering each chunk's vector, the note's
// summary vector, and its body text in the corresponding idx member. The
// note's local hygiene flags (untagged, no-frontmatter, short, stub) are
// computed here since they depend only on this note's own content;
// isolated/broken-link depend on other notes too and are set later by
// ComputeCrossNoteHygiene. Returns the note's freshly assigned ID (its
// index into newStore.Nodes), so callers tracking dirty notes for graph
// construction (see BuildGraph) don't need to re-derive it from
// len(newStore.Nodes)-1 themselves.
func AddNote(newStore *store.Store, idx Indexes, r walker.NoteResult) uint32 {
	noteVID := store.NoVectorID
	if r.NoteVector != nil {
		noteVID = uint32(idx.Note.Len())
		_ = idx.Note.Add(uint64(noteVID), r.NoteVector)
	}
	// Word count for hygiene comes from BodyText, not from summing
	// r.Chunks[].WordCount — r.Chunks only contains chunks whose
	// embedding succeeded (and is empty entirely when there's no
	// embedder, e.g. some walker tests), so it silently undercounts on
	// any embedding failure. BodyText is built from every parsed chunk
	// unconditionally, so hygiene never depends on the embedder working.
	wordCount := len(strings.Fields(r.BodyText))
	newStore.AddNode(store.Node{
		RelPath:        r.RelPath,
		MerkleHash:     r.FileHash,
		VectorID:       noteVID,
		Tags:           r.Tags,
		HasFrontmatter: r.HasFrontmatter,
		Hygiene:        localHygiene(r.Tags, r.HasFrontmatter, wordCount, len(r.WikiLinks)),
	})
	noteID := uint32(len(newStore.Nodes) - 1)

	for _, c := range r.Chunks {
		vid := uint32(idx.Chunk.Len())
		_ = idx.Chunk.Add(uint64(vid), c.Vector)
		newStore.AddChunk(store.Chunk{
			NoteID:    noteID,
			Heading:   c.Heading,
			StartByte: uint32(c.StartByte),
			EndByte:   uint32(c.EndByte),
			WordCount: uint32(c.WordCount),
			VectorID:  vid,
		})
	}
	for _, l := range r.WikiLinks {
		newStore.AddWikiLink(store.WikiLink{NoteID: noteID, Target: l.Target, Context: l.Context})
	}
	if idx.BM25 != nil {
		idx.BM25.AddDocument(noteID, r.BodyText)
	}
	return noteID
}

// CarryOverNote copies an unchanged note's record, chunks, wikilinks,
// BM25 postings, and local hygiene flags from existing into newStore,
// remapping vector/note IDs into the freshly built idx (a full reindex
// still swaps in fresh instances, so old IDs aren't valid in the new
// ones). Local hygiene flags are copied rather than recomputed — an
// unchanged note's own content hasn't changed — but Isolated/BrokenLink
// still get overwritten for every note (changed or not) by
// ComputeCrossNoteHygiene, since those depend on other notes too.
func CarryOverNote(existing *store.Store, relPath string, newStore *store.Store, idx Indexes) {
	oldNode, ok := existing.NodeByPath(relPath)
	if !ok {
		return
	}
	oldNodeIdx, _ := existing.NodeIndexByPath(relPath)

	noteVID := store.NoVectorID
	if existing.Vector != nil && oldNode.VectorID != store.NoVectorID {
		if vec, ok := existing.Vector.Get(uint64(oldNode.VectorID)); ok {
			noteVID = uint32(idx.Note.Len())
			_ = idx.Note.Add(uint64(noteVID), vec)
		}
	}
	newStore.AddNode(store.Node{
		RelPath:        oldNode.RelPath,
		MerkleHash:     oldNode.MerkleHash,
		VectorID:       noteVID,
		MTime:          oldNode.MTime,
		Tags:           oldNode.Tags,
		HasFrontmatter: oldNode.HasFrontmatter,
		Hygiene:        oldNode.Hygiene,
	})
	noteID := uint32(len(newStore.Nodes) - 1)

	for _, c := range existing.ChunksForNote(uint32(oldNodeIdx)) {
		vid := store.NoVectorID
		if existing.ChunkVector != nil && c.VectorID != store.NoVectorID {
			if vec, ok := existing.ChunkVector.Get(uint64(c.VectorID)); ok {
				vid = uint32(idx.Chunk.Len())
				_ = idx.Chunk.Add(uint64(vid), vec)
			}
		}
		newStore.AddChunk(store.Chunk{
			NoteID:    noteID,
			Heading:   c.Heading,
			StartByte: c.StartByte,
			EndByte:   c.EndByte,
			WordCount: c.WordCount,
			VectorID:  vid,
		})
	}
	for _, l := range existing.WikiLinks {
		if l.NoteID == uint32(oldNodeIdx) {
			newStore.AddWikiLink(store.WikiLink{NoteID: noteID, Target: l.Target, Context: l.Context})
		}
	}
	if idx.BM25 != nil && existing.BM25 != nil {
		idx.BM25.CopyDocument(noteID, existing.BM25, uint32(oldNodeIdx))
	}
}

// localHygiene computes the hygiene flags derivable from a single note's
// own content, without reference to any other note. Isolated and
// BrokenLink aren't set here — see ComputeCrossNoteHygiene.
func localHygiene(tags []string, hasFrontmatter bool, wordCount, outboundLinks int) store.HygieneFlags {
	return store.HygieneFlags{
		Untagged:      len(tags) == 0,
		NoFrontmatter: !hasFrontmatter,
		Short:         wordCount < 100,
		Stub:          outboundLinks == 0 && wordCount < 200,
	}
}

// ComputeCrossNoteHygiene sets Isolated and BrokenLink on every note in
// s — the two hygiene signals that depend on other notes, so they can't
// be computed per-note at AddNote/CarryOverNote time. Called once, after
// every note in a Reindex pass has been added or carried over, right
// before Save — cheap (one pass over already-in-memory Nodes/WikiLinks,
// no re-parsing or re-embedding), so it doesn't threaten the incremental
// cost guarantee that governs the expensive part of reindexing.
//
// Wikilink targets are resolved via BuildNoteKeyIndex (filename, per
// Obsidian's convention: a bare [[Note Title]] matches a note whose
// filename, without extension, is "Note Title") — the same resolution
// BuildExplicitEdges uses for graph construction, so the two signals
// can't silently diverge on what counts as resolvable. Deliberately
// approximate for Phase 1: a link with a `#heading` anchor or a
// display-path prefix that doesn't exactly match a filename will be
// flagged broken even if a human reader would resolve it correctly. A
// second approximation from the same root cause: two notes sharing a
// filename in different directories (e.g. projects/readme.md and
// docs/readme.md) resolve to the same key, so a link to one can't be
// distinguished from a link to the other — inbound counts and broken-
// link detection both collapse across the collision, and BuildNoteKeyIndex
// resolves the collision to whichever note it saw last. Hygiene is
// informational, not authoritative, so both trade-offs are accepted
// rather than building real link resolution here.
func ComputeCrossNoteHygiene(s *store.Store) {
	resolvable := BuildNoteKeyIndex(s)

	inboundCount := make(map[string]int)
	outboundByNote := make(map[uint32]int, len(s.Nodes))
	brokenByNote := make(map[uint32]bool)
	for _, l := range s.WikiLinks {
		outboundByNote[l.NoteID]++
		key := strings.ToLower(strings.TrimSpace(l.Target))
		if _, ok := resolvable[key]; ok {
			inboundCount[key]++
		} else {
			brokenByNote[l.NoteID] = true
		}
	}

	for i := range s.Nodes {
		noteID := uint32(i)
		key := noteKey(s.Nodes[i].RelPath)
		s.Nodes[i].Hygiene.Isolated = outboundByNote[noteID] == 0 && inboundCount[key] == 0
		s.Nodes[i].Hygiene.BrokenLink = brokenByNote[noteID]
	}
}

// noteKey is a note's wikilink-resolution key: its filename, without
// extension, lowercased.
func noteKey(relPath string) string {
	base := filepath.Base(relPath)
	return strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
}

// HygieneCounts is a vault-level count of notes carrying each hygiene
// flag — the basis for riffle status's hygiene summary.
type HygieneCounts struct {
	TotalNotes    int
	Isolated      int
	Untagged      int
	NoFrontmatter int
	Short         int
	BrokenLink    int
	Stub          int
}

// Percentage returns what fraction of notes carry a given count, as a
// 0-100 float — 0 if there are no notes at all, rather than NaN.
func (h HygieneCounts) Percentage(count int) float64 {
	if h.TotalNotes == 0 {
		return 0
	}
	return float64(count) / float64(h.TotalNotes) * 100
}

// ToMap renders the counts (with each flag's percentage of total notes)
// as a JSON-friendly map — shared by every hygiene-reporting surface
// (riffle status's plain-mode payload, and both MCP status tools) so the
// field-name mapping and count/percentage pairing are written once.
func (h HygieneCounts) ToMap() map[string]any {
	flag := func(count int) map[string]any {
		return map[string]any{"count": count, "percentage": h.Percentage(count)}
	}
	return map[string]any{
		"total_notes":    h.TotalNotes,
		"isolated":       flag(h.Isolated),
		"untagged":       flag(h.Untagged),
		"no_frontmatter": flag(h.NoFrontmatter),
		"short":          flag(h.Short),
		"broken_link":    flag(h.BrokenLink),
		"stub":           flag(h.Stub),
	}
}

// SummarizeHygiene aggregates per-note hygiene flags into vault-level
// counts. Shared between indexer.Manager.Status and cmd/status.go so the
// two independent Status-shaped implementations (see AddNote/
// CarryOverNote's doc comments for why they're independent) don't
// duplicate this the way earlier tickets' build logic did before being
// extracted here.
func SummarizeHygiene(s *store.Store) HygieneCounts {
	c := HygieneCounts{TotalNotes: len(s.Nodes)}
	for _, n := range s.Nodes {
		if n.Hygiene.Isolated {
			c.Isolated++
		}
		if n.Hygiene.Untagged {
			c.Untagged++
		}
		if n.Hygiene.NoFrontmatter {
			c.NoFrontmatter++
		}
		if n.Hygiene.Short {
			c.Short++
		}
		if n.Hygiene.BrokenLink {
			c.BrokenLink++
		}
		if n.Hygiene.Stub {
			c.Stub++
		}
	}
	return c
}

// ReadChunkText re-reads a chunk's text from its source note file using
// the stored byte offsets — chunk text itself isn't persisted in the
// index, to keep the format lean.
func ReadChunkText(absNotePath string, c store.Chunk) string {
	content, err := os.ReadFile(absNotePath)
	if err != nil || int(c.EndByte) > len(content) || c.StartByte > c.EndByte {
		return ""
	}
	return string(content[c.StartByte:c.EndByte])
}

// EstimateTokens is a coarse heuristic (not a real tokenizer call) so
// callers can make their own budget decisions — see docs/riffle-architecture-v2.md.
func EstimateTokens(text string) int {
	return len(text) / 4
}

// Hit is one query result — the specific chunk that matched, not just
// its parent note's path.
type Hit struct {
	NoteID        uint32
	Path          string
	Score         float32
	RelevantChunk string
	ChunkText     string
	TokenEstimate int
	// CentralityScore is the note's stored PageRank centrality (see
	// store.Node.CentralityScore) — reported alongside Score for
	// visibility into why a result ranked where it did, even though it
	// already influenced that rank via fuseRRF's additive boost (see
	// ADR-0004).
	CentralityScore float32
	// ReachedVia is the edge path connecting this result to the nearest
	// sufficiently-central note within ReachedViaHopBound hops (see
	// ReachedVia) — empty if the note is already central, isolated, or
	// has no such note reachable within the bound.
	ReachedVia []ReachedViaStep
}

// chunkRecallHit is one note's best-scoring chunk from HNSW recall, plus
// the rank that scoring earned it (for RRF) — the score is the real HNSW
// search score, carried through rather than recomputed later.
type chunkRecallHit struct {
	chunk store.Chunk
	score float32
	rank  int
}

// Query embeds queryText, runs BM25 keyword recall and chunk-level HNSW
// semantic recall, fuses both ranked note lists via Reciprocal Rank
// Fusion, and resolves each fused note's most relevant chunk — reusing
// the chunk that won HNSW recall where available, or (for a note that
// only matched via BM25 keyword recall) comparing the query vector
// directly against that note's own chunk vectors, so a keyword-only hit
// still returns real chunk content rather than an empty relevant_chunk.
func Query(s *store.Store, root string, emb embedder.Embedder, queryText string, top int, threshold float64) ([]Hit, error) {
	if s.ChunkVector == nil {
		return nil, fmt.Errorf("index has no chunk vector data")
	}
	vec, err := emb.Embed(queryText)
	if err != nil {
		return nil, err
	}

	candidateK := max(top*4, 20)

	chunkRecall, err := recallByChunk(s, vec, candidateK)
	if err != nil {
		return nil, err
	}
	bm25Rank := recallByBM25(s, queryText, candidateK)

	fused := fuseRRF(s, chunkRecall, bm25Rank)
	return resolveHits(s, root, vec, fused, chunkRecall, top, threshold), nil
}

// recallByChunk searches the chunk-level HNSW index and max-pools hits up
// to their parent note, keeping each note's single winning chunk, that
// chunk's real HNSW score, and the note's rank in the chunk-recall list.
func recallByChunk(s *store.Store, queryVec []float32, candidateK int) (map[uint32]chunkRecallHit, error) {
	hits, err := s.ChunkVector.Search(queryVec, candidateK)
	if err != nil {
		return nil, err
	}
	chunkByVID := make(map[uint32]store.Chunk, len(s.Chunks))
	for _, c := range s.Chunks {
		chunkByVID[c.VectorID] = c
	}
	recall := make(map[uint32]chunkRecallHit)
	for _, h := range hits {
		chunk, ok := chunkByVID[uint32(h.ID)]
		if !ok || int(chunk.NoteID) >= len(s.Nodes) {
			continue
		}
		if _, seen := recall[chunk.NoteID]; !seen {
			recall[chunk.NoteID] = chunkRecallHit{chunk: chunk, score: h.Score, rank: len(recall) + 1}
		}
	}
	return recall, nil
}

// recallByBM25 returns each matching note's rank in BM25 keyword-search
// order (1-based), or nil if the store has no BM25 index.
func recallByBM25(s *store.Store, queryText string, candidateK int) map[uint32]int {
	if s.BM25 == nil {
		return nil
	}
	rank := make(map[uint32]int)
	for i, r := range s.BM25.Search(queryText, candidateK) {
		rank[r.NoteID] = i + 1
	}
	return rank
}

// fuseRRF combines the chunk-recall and BM25-recall rankings into one
// note ranking via Reciprocal Rank Fusion, then applies each note's
// additive PageRank boost (log(1+centrality_score), min-max scaled into
// [0, PageRankBoostMax] — see ADR-0004 and PageRankBoost) before sorting,
// so a well-linked note can nudge ahead on a close call without ever
// overturning a genuine RRF gap. Returns note IDs sorted by boosted score
// descending (ties broken by note ID for determinism).
func fuseRRF(s *store.Store, chunkRecall map[uint32]chunkRecallHit, bm25Rank map[uint32]int) []uint32 {
	fused := make(map[uint32]float64, len(chunkRecall)+len(bm25Rank))
	for noteID, hit := range chunkRecall {
		fused[noteID] += 1.0 / float64(rrfK+hit.rank)
	}
	for noteID, rank := range bm25Rank {
		fused[noteID] += 1.0 / float64(rrfK+rank)
	}

	minLog, maxLog := centralityLogRange(s)
	boosted := make(map[uint32]float64, len(fused))
	for noteID, score := range fused {
		var centrality float32
		if int(noteID) < len(s.Nodes) {
			centrality = s.Nodes[noteID].CentralityScore
		}
		boosted[noteID] = score + PageRankBoost(centrality, minLog, maxLog)
	}

	noteIDs := make([]uint32, 0, len(boosted))
	for id := range boosted {
		noteIDs = append(noteIDs, id)
	}
	sort.Slice(noteIDs, func(i, j int) bool {
		si, sj := boosted[noteIDs[i]], boosted[noteIDs[j]]
		if si != sj {
			return si > sj
		}
		return noteIDs[i] < noteIDs[j]
	})
	return noteIDs
}

// resolveHits turns a fused note ranking into displayable Hits, resolving
// each note's relevant chunk and applying the similarity threshold —
// but only to notes that actually went through chunk/vector recall.
// threshold's contract is "minimum semantic similarity"; a note that
// only matched via BM25 keyword recall has no semantic-recall score to
// hold to that bar in the first place; a low cosine score between its
// resolved chunk and the query is expected (an exact keyword match like
// a proprietary codename can be semantically distant), and thresholding
// it away would defeat the entire point of the BM25 rescue.
func resolveHits(s *store.Store, root string, queryVec []float32, fusedNoteIDs []uint32, chunkRecall map[uint32]chunkRecallHit, top int, threshold float64) []Hit {
	var hits []Hit
	for _, noteID := range fusedNoteIDs {
		if len(hits) >= top {
			break
		}
		if int(noteID) >= len(s.Nodes) {
			continue
		}

		var chunk store.Chunk
		var score float32
		if rh, ok := chunkRecall[noteID]; ok {
			chunk, score = rh.chunk, rh.score
			if float64(score) < threshold {
				continue
			}
		} else {
			var ok bool
			chunk, score, ok = bestChunkInNote(s, queryVec, noteID)
			if !ok {
				continue
			}
			// No threshold check here — see doc comment above.
		}

		note := s.Nodes[noteID]
		text := ReadChunkText(filepath.Join(root, note.RelPath), chunk)
		hits = append(hits, Hit{
			NoteID:          noteID,
			Path:            note.RelPath,
			Score:           score,
			RelevantChunk:   chunk.Heading,
			ChunkText:       text,
			TokenEstimate:   EstimateTokens(text),
			CentralityScore: note.CentralityScore,
			ReachedVia:      ReachedVia(s, noteID),
		})
	}
	return hits
}

// bestChunkInNote compares queryVec directly against one note's own
// (typically few) chunk vectors — used only for a note that matched via
// BM25 but never appeared in chunk-recall's candidate set, so it still
// gets a real chunk resolved rather than an empty relevant_chunk. Scoped
// to one note's chunks, not a corpus-wide re-search.
func bestChunkInNote(s *store.Store, queryVec []float32, noteID uint32) (store.Chunk, float32, bool) {
	var best store.Chunk
	var bestScore float32
	found := false
	for _, c := range s.ChunksForNote(noteID) {
		cv, ok := s.ChunkVector.Get(uint64(c.VectorID))
		if !ok {
			continue
		}
		score := vector.Cosine(queryVec, cv)
		if !found || score > bestScore {
			best, bestScore, found = c, score, true
		}
	}
	return best, bestScore, found
}
