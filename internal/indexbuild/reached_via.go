package indexbuild

import (
	"github.com/allank/riffle/internal/store"
)

// ReachedViaHopBound caps how far ReachedVia searches outward from a
// query result for a sufficiently-central note to report a path to —
// small and bounded so this stays a cheap per-result lookup at query
// time, not a vault-wide traversal. Mirrors Subgraph's own small default
// depth; a documented starting value, not yet empirically tuned.
const ReachedViaHopBound = 2

// ReachedViaCentralityThreshold is the minimum normalized centrality —
// the same [0,1] scale PageRankBoost normalizes into, see
// centralityLogRange/PageRankBoost — a note must clear to count as
// "sufficiently central" for ReachedVia's purposes. A documented
// starting value, not yet empirically tuned.
const ReachedViaCentralityThreshold = 0.5

// ReachedViaStep is one hop in the path connecting a query result back
// to a sufficiently-central note: the edge type used, and the note
// reached.
type ReachedViaStep struct {
	EdgeType store.EdgeType
	Path     string
}

// ReachedVia finds the nearest sufficiently-central note reachable from
// noteID within ReachedViaHopBound hops — following the same bounded,
// bidirectional BFS mechanics Subgraph uses (bfsFrom), not a second
// independent traversal implementation — and returns the edge path
// connecting noteID to it, in forward order (noteID's own first hop
// first).
//
// Returns an empty path in three intentional cases: noteID is already
// sufficiently central (nothing to reach); noteID is flagged isolated by
// Phase 1's hygiene computation (forced empty regardless of what the
// graph layer might otherwise find — e.g. a stray tag edge from a shared
// frontmatter tag, which needs no wikilink at all — so this never
// contradicts the isolated flag); or no sufficiently central note is
// reachable within the hop bound at all.
func ReachedVia(s *store.Store, noteID uint32) []ReachedViaStep {
	if !validNoteID(s, noteID) {
		return nil
	}
	if s.Nodes[noteID].Hygiene.Isolated {
		return nil
	}

	allow := map[store.EdgeType]bool{store.EdgeExplicit: true, store.EdgeSemantic: true, store.EdgeTag: true}
	steps := bfsFrom(s, noteID, ReachedViaHopBound, allow)

	// If every note in the corpus shares the same centrality (e.g. an
	// edgeless or perfectly symmetric graph), centralityLogRange's range
	// degenerates and normalizedCentrality returns 0 for everyone —
	// correctly meaning no note is "sufficiently central" here, since
	// nothing structurally stands out. This deliberately matches
	// PageRankBoost's same degenerate-range convention (0, not an
	// artificial distinction) rather than picking an arbitrary neighbor
	// just because one happens to be reachable.
	minLog, maxLog := centralityLogRange(s)

	type candidate struct {
		id         uint32
		hop        int
		centrality float64
	}
	var best *candidate
	for id, st := range steps {
		if !validNoteID(s, id) {
			continue
		}
		normalized := normalizedCentrality(s.Nodes[id].CentralityScore, minLog, maxLog)
		if normalized < ReachedViaCentralityThreshold {
			continue
		}
		betterHop := best == nil || st.hop < best.hop
		tiedHopMoreCentral := best != nil && st.hop == best.hop && normalized > best.centrality
		tiedAllPreferLowerPath := best != nil && st.hop == best.hop && normalized == best.centrality && s.Nodes[id].RelPath < s.Nodes[best.id].RelPath
		if betterHop || tiedHopMoreCentral || tiedAllPreferLowerPath {
			best = &candidate{id: id, hop: st.hop, centrality: normalized}
		}
	}
	if best == nil || best.hop == 0 {
		return nil
	}

	var reversed []ReachedViaStep
	for cur := best.id; cur != noteID; {
		st := steps[cur]
		reversed = append(reversed, ReachedViaStep{EdgeType: st.via.Type, Path: s.Nodes[cur].RelPath})
		cur = st.parent
	}
	path := make([]ReachedViaStep, len(reversed))
	for i, st := range reversed {
		path[len(reversed)-1-i] = st
	}
	return path
}
