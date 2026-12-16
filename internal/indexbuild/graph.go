package indexbuild

import (
	"math"
	"sort"
	"strings"

	"github.com/allank/riffle/internal/store"
)

// SemanticEdgeK is the maximum number of semantic neighbors discovered
// per dirty note via k-NN against the note-level vector index, and
// therefore a hard bound on any note's semantic out-degree — see
// ADR-0003. A documented starting value (architecture doc Open Question
// #3), not yet empirically tuned. Note this bounds out-degree only: a
// note that happens to be a popular k-NN result for many others can
// still accumulate in-degree beyond K — accepted for now, since
// ADR-0003's cost concern is the O(N²) discovery mechanism (fixed by
// this k-NN approach), not a strict cap on total exposure.
const SemanticEdgeK = 10

// SemanticSimilarityThreshold is the minimum cosine similarity for a k-NN
// neighbor to become a semantic edge — a documented starting value
// (architecture doc's graph construction step 3), not yet empirically
// tuned, same as SemanticEdgeK and PageRankDamping.
const SemanticSimilarityThreshold = 0.75

// PageRankDamping is PageRank's damping factor — a documented starting
// value (architecture doc Open Question #2), not re-litigated here.
const PageRankDamping = 0.85

const (
	pageRankMaxIterations = 50
	pageRankConvergence   = 1e-6
)

// BuildNoteKeyIndex maps each note's wikilink-resolution key (see
// noteKey) to its note ID. Shared by ComputeCrossNoteHygiene (which only
// needs resolvability) and BuildExplicitEdges (which needs the actual
// target note ID), so the two never diverge on what counts as a
// resolvable wikilink target.
func BuildNoteKeyIndex(s *store.Store) map[string]uint32 {
	idx := make(map[string]uint32, len(s.Nodes))
	for i, n := range s.Nodes {
		idx[noteKey(n.RelPath)] = uint32(i)
	}
	return idx
}

// BuildExplicitEdges derives graph edges from s.WikiLinks (already
// extracted and stored — see store.WikiLink), reusing keyIndex's
// resolution logic rather than reparsing wikilinks from scratch. A
// wikilink whose target doesn't resolve to a known note produces no
// edge, consistent with it already being flagged broken-link by
// ComputeCrossNoteHygiene (see BuildNoteKeyIndex's doc comment for why
// both consult the same map).
func BuildExplicitEdges(s *store.Store, keyIndex map[string]uint32) []store.Edge {
	edges := make([]store.Edge, 0, len(s.WikiLinks))
	for _, l := range s.WikiLinks {
		key := strings.ToLower(strings.TrimSpace(l.Target))
		targetID, ok := keyIndex[key]
		if !ok {
			continue
		}
		edges = append(edges, store.Edge{
			SourceID: l.NoteID,
			TargetID: targetID,
			Type:     store.EdgeExplicit,
			Weight:   1.0,
			Context:  l.Context,
		})
	}
	return edges
}

// TagEdgeWeight returns an IDF-style weight in [0, 1] for a tag shared by
// df of totalNotes notes. A tag must be shared by at least 2 notes to
// produce any edge at all, so df=2 is the rarest possible co-occurring
// tag — it weights at exactly 1.0. A tag shared by every note (df ==
// totalNotes) carries no discriminating signal and weights at exactly 0.
func TagEdgeWeight(df, totalNotes int) float32 {
	if totalNotes <= 1 || df < 2 {
		return 0
	}
	maxIDF := math.Log(float64(totalNotes) / 2.0)
	if maxIDF <= 0 {
		return 0
	}
	idf := math.Log(float64(totalNotes) / float64(df))
	w := idf / maxIDF
	if w > 1 {
		w = 1
	}
	if w < 0 {
		w = 0
	}
	return float32(w)
}

// BuildTagEdges derives IDF-weighted tag edges from s.Nodes[].Tags
// (already extracted and stored). Two notes sharing more than one tag
// get a single edge per direction, weighted by their rarest (highest-
// weight) shared tag rather than one edge per shared tag.
func BuildTagEdges(s *store.Store) []store.Edge {
	notesByTag := make(map[string][]uint32)
	for i, n := range s.Nodes {
		for _, tag := range n.Tags {
			key := strings.ToLower(tag)
			notesByTag[key] = append(notesByTag[key], uint32(i))
		}
	}
	totalNotes := len(s.Nodes)

	type pairKey struct{ source, target uint32 }
	type best struct {
		weight float32
		tag    string
	}
	bestByPair := make(map[pairKey]best)

	for tag, notes := range notesByTag {
		if len(notes) < 2 {
			continue
		}
		w := TagEdgeWeight(len(notes), totalNotes)
		if w <= 0 {
			continue
		}
		for i := range notes {
			for j := range notes {
				if i == j {
					continue
				}
				pk := pairKey{notes[i], notes[j]}
				if cur, ok := bestByPair[pk]; !ok || w > cur.weight {
					bestByPair[pk] = best{weight: w, tag: tag}
				}
			}
		}
	}

	edges := make([]store.Edge, 0, len(bestByPair))
	for pk, b := range bestByPair {
		edges = append(edges, store.Edge{
			SourceID: pk.source,
			TargetID: pk.target,
			Type:     store.EdgeTag,
			Weight:   b.weight,
			Context:  b.tag,
		})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].SourceID != edges[j].SourceID {
			return edges[i].SourceID < edges[j].SourceID
		}
		return edges[i].TargetID < edges[j].TargetID
	})
	return edges
}

// BuildSemanticEdgesForDirty discovers semantic edges for each note in
// dirtyNoteIDs via a k-NN query against s.Vector (the note-level vector
// index, already built for every note — dirty and carried-over alike),
// rather than corpus-wide pairwise comparison — see ADR-0003. Scoping
// discovery to dirtyNoteIDs (not every note in s) keeps the k-NN query
// count bounded by what actually changed this Reindex; an unchanged
// note's semantic edges are carried over from the previous index instead
// (see CarryOverSemanticEdges).
func BuildSemanticEdgesForDirty(s *store.Store, dirtyNoteIDs []uint32) ([]store.Edge, error) {
	if s.Vector == nil {
		return nil, nil
	}
	vidToNote := make(map[uint32]uint32, len(s.Nodes))
	for i, n := range s.Nodes {
		if n.VectorID != store.NoVectorID {
			vidToNote[n.VectorID] = uint32(i)
		}
	}

	var edges []store.Edge
	for _, noteID := range dirtyNoteIDs {
		if int(noteID) >= len(s.Nodes) {
			continue
		}
		vid := s.Nodes[noteID].VectorID
		if vid == store.NoVectorID {
			continue
		}
		vec, ok := s.Vector.Get(uint64(vid))
		if !ok {
			continue
		}
		// SemanticEdgeK+1: the note itself is always its own nearest
		// neighbor and is filtered out below, so the raw candidate pool
		// needs one extra slot to still yield up to SemanticEdgeK real
		// neighbors.
		results, err := s.Vector.Search(vec, SemanticEdgeK+1)
		if err != nil {
			return nil, err
		}
		count := 0
		for _, r := range results {
			if count >= SemanticEdgeK {
				break
			}
			targetID, ok := vidToNote[uint32(r.ID)]
			if !ok || targetID == noteID {
				continue
			}
			if r.Score < SemanticSimilarityThreshold {
				continue
			}
			edges = append(edges, store.Edge{
				SourceID: noteID,
				TargetID: targetID,
				Type:     store.EdgeSemantic,
				Weight:   r.Score,
			})
			count++
		}
	}
	return edges, nil
}

// CarryOverSemanticEdges copies previously discovered semantic edges for
// an unchanged note from existing into newStore's note-ID space, so an
// incremental Reindex doesn't force a fresh k-NN query for every note in
// the vault — only for genuinely dirty ones (see BuildSemanticEdgesForDirty).
// A target whose note no longer exists in newStore (deleted since the
// last index) is silently dropped.
func CarryOverSemanticEdges(existing *store.Store, newStore *store.Store, relPath string, newNoteID uint32) []store.Edge {
	oldNoteID, ok := existing.NodeIndexByPath(relPath)
	if !ok {
		return nil
	}
	var edges []store.Edge
	for _, e := range existing.Edges {
		if e.Type != store.EdgeSemantic || e.SourceID != uint32(oldNoteID) {
			continue
		}
		if int(e.TargetID) >= len(existing.Nodes) {
			continue
		}
		targetPath := existing.Nodes[e.TargetID].RelPath
		newTargetID, ok := newStore.NodeIndexByPath(targetPath)
		if !ok {
			continue
		}
		edges = append(edges, store.Edge{
			SourceID: newNoteID,
			TargetID: uint32(newTargetID),
			Type:     store.EdgeSemantic,
			Weight:   e.Weight,
		})
	}
	return edges
}

// BuildGraph populates newStore.Edges with explicit, tag, and semantic
// edges. Explicit and tag edges are cheap to recompute in full from
// already in-memory WikiLinks/Tags every Reindex — the same pattern
// ComputeCrossNoteHygiene already uses. Semantic edges are the one type
// bounded to dirtyNoteIDs (freshly discovered via k-NN) plus carried-over
// edges for every other note, from existing (nil on a full/first build,
// in which case every note is implicitly "dirty" via dirtyNoteIDs and
// there is nothing to carry over).
func BuildGraph(newStore *store.Store, existing *store.Store, dirtyNoteIDs []uint32) error {
	keyIndex := BuildNoteKeyIndex(newStore)
	var edges []store.Edge
	edges = append(edges, BuildExplicitEdges(newStore, keyIndex)...)
	edges = append(edges, BuildTagEdges(newStore)...)

	semanticEdges, err := BuildSemanticEdgesForDirty(newStore, dirtyNoteIDs)
	if err != nil {
		return err
	}
	edges = append(edges, semanticEdges...)

	if existing != nil {
		dirty := make(map[uint32]bool, len(dirtyNoteIDs))
		for _, id := range dirtyNoteIDs {
			dirty[id] = true
		}
		for i, n := range newStore.Nodes {
			noteID := uint32(i)
			if dirty[noteID] {
				continue
			}
			edges = append(edges, CarryOverSemanticEdges(existing, newStore, n.RelPath, noteID)...)
		}
	}

	newStore.Edges = edges
	return nil
}

// ComputePageRank computes weighted PageRank centrality over s's full
// graph edge adjacency (directed, weighted by Edge.Weight) and stores the
// result as CentralityScore on each node — computed once per Reindex, not
// incrementally. Dangling nodes (no outbound edges) redistribute their
// rank mass uniformly across the graph, standard PageRank practice for
// avoiding rank leakage.
func ComputePageRank(s *store.Store) {
	n := len(s.Nodes)
	if n == 0 {
		return
	}

	outWeight := make([]float64, n)
	type inEdge struct {
		src    uint32
		weight float64
	}
	incoming := make([][]inEdge, n)
	for _, e := range s.Edges {
		if int(e.SourceID) >= n || int(e.TargetID) >= n {
			continue
		}
		outWeight[e.SourceID] += float64(e.Weight)
		incoming[e.TargetID] = append(incoming[e.TargetID], inEdge{e.SourceID, float64(e.Weight)})
	}

	rank := make([]float64, n)
	for i := range rank {
		rank[i] = 1.0 / float64(n)
	}

	for range pageRankMaxIterations {
		var dangling float64
		for i := range n {
			if outWeight[i] == 0 {
				dangling += rank[i]
			}
		}
		base := (1-PageRankDamping)/float64(n) + PageRankDamping*dangling/float64(n)

		next := make([]float64, n)
		for i := range next {
			next[i] = base
		}
		for target := range n {
			for _, in := range incoming[target] {
				next[target] += PageRankDamping * rank[in.src] * (in.weight / outWeight[in.src])
			}
		}

		var delta float64
		for i := range rank {
			delta += math.Abs(next[i] - rank[i])
		}
		rank = next
		if delta < pageRankConvergence {
			break
		}
	}

	for i := range s.Nodes {
		s.Nodes[i].CentralityScore = float32(rank[i])
	}
}
