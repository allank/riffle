package indexbuild

import (
	"fmt"
	"sort"

	"github.com/allank/riffle/internal/store"
)

// SubgraphNode is one note reachable from a Subgraph's seed, annotated
// with the hop distance at which it was first reached (0 for the seed
// itself).
type SubgraphNode struct {
	Path string
	Hop  int
}

// SubgraphEdge is one graph edge included in a Subgraph traversal,
// annotated with its type and weight so a caller can judge how strong or
// incidental a connection is (see docs/riffle-architecture-v2.md's graph
// construction step).
type SubgraphEdge struct {
	Source  string
	Target  string
	Type    store.EdgeType
	Weight  float32
	Context string
}

// SubgraphResult is the seed note plus its neighbors out to some depth,
// filtered to a set of edge types. Named to avoid colliding with the
// Subgraph function itself.
type SubgraphResult struct {
	Seed  string
	Nodes []SubgraphNode
	Edges []SubgraphEdge
}

// Subgraph returns the note at seedPath plus its neighbors out to depth
// hops, following graph edges in either direction — an inbound edge
// ("what else references this note?") counts as a connection just as
// much as an outbound one, matching how a vault owner actually explores
// link structure (mirrors Obsidian's own local graph view). edgeTypes
// filters which edge types are followed and reported ("explicit",
// "semantic", "tag", case-insensitive); nil or empty means every type.
//
// The result is an induced subgraph, not just a BFS spanning tree: every
// edge (of an allowed type) between two notes that both end up within
// depth hops of the seed is included, even a "lateral" edge between two
// notes discovered via different paths — not only the edges actually
// used to discover them. This is what makes the result a genuine
// subgraph rather than an arbitrary traversal-order artifact.
//
// Shared by the `riffle graph` CLI command and the riffle_graph MCP tool
// (a later ticket) — no independent traversal logic in either, following
// the pattern already established for indexbuild.Query in Phase 1.
func Subgraph(s *store.Store, seedPath string, depth int, edgeTypes []string) (SubgraphResult, error) {
	seedID, ok := s.NodeIndexByPath(seedPath)
	if !ok {
		return SubgraphResult{}, fmt.Errorf("note not found: %s", seedPath)
	}
	seedNoteID := uint32(seedID)

	allow, err := edgeTypeAllowSet(edgeTypes)
	if err != nil {
		return SubgraphResult{}, err
	}

	steps := bfsFrom(s, seedNoteID, depth, allow)

	nodes := make([]SubgraphNode, 0, len(steps))
	for id, st := range steps {
		if !validNoteID(s, id) {
			continue
		}
		nodes = append(nodes, SubgraphNode{Path: s.Nodes[id].RelPath, Hop: st.hop})
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Hop != nodes[j].Hop {
			return nodes[i].Hop < nodes[j].Hop
		}
		return nodes[i].Path < nodes[j].Path
	})

	var edges []SubgraphEdge
	for _, e := range s.Edges {
		if !allow[e.Type] {
			continue
		}
		_, srcIn := steps[e.SourceID]
		_, dstIn := steps[e.TargetID]
		if !srcIn || !dstIn {
			continue
		}
		if !validNoteID(s, e.SourceID) || !validNoteID(s, e.TargetID) {
			continue
		}
		edges = append(edges, SubgraphEdge{
			Source:  s.Nodes[e.SourceID].RelPath,
			Target:  s.Nodes[e.TargetID].RelPath,
			Type:    e.Type,
			Weight:  e.Weight,
			Context: e.Context,
		})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].Source != edges[j].Source {
			return edges[i].Source < edges[j].Source
		}
		if edges[i].Target != edges[j].Target {
			return edges[i].Target < edges[j].Target
		}
		return edges[i].Type < edges[j].Type
	})

	return SubgraphResult{Seed: s.Nodes[seedNoteID].RelPath, Nodes: nodes, Edges: edges}, nil
}

// bfsStep records how one note was first reached during a bounded BFS
// from a seed: its hop distance, the edge used to reach it, and the
// note it was reached from. via/parent are zero-valued for the seed
// itself, which path-reconstructing callers (see ReachedVia) never walk
// past.
type bfsStep struct {
	hop    int
	via    store.Edge
	parent uint32
}

// bfsFrom performs a hop-bounded BFS from seedID over s.Edges filtered
// to allow, traversing each edge in both directions — an inbound edge
// counts as a connection to explore, not just outbound (see Subgraph's
// doc comment). Shared by Subgraph (induced-subgraph node/edge
// discovery) and ReachedVia (path reconstruction via the parent
// pointers this also records) so the traversal mechanics are written
// once, per ticket #10's "no independent traversal implementation"
// requirement.
func bfsFrom(s *store.Store, seedID uint32, depth int, allow map[store.EdgeType]bool) map[uint32]bfsStep {
	type neighborEdge struct {
		other uint32
		edge  store.Edge
	}
	neighbors := make(map[uint32][]neighborEdge, len(s.Nodes))
	for _, e := range s.Edges {
		if !allow[e.Type] {
			continue
		}
		neighbors[e.SourceID] = append(neighbors[e.SourceID], neighborEdge{e.TargetID, e})
		neighbors[e.TargetID] = append(neighbors[e.TargetID], neighborEdge{e.SourceID, e})
	}

	steps := map[uint32]bfsStep{seedID: {hop: 0}}
	frontier := []uint32{seedID}
	for hop := 1; hop <= depth && len(frontier) > 0; hop++ {
		var next []uint32
		for _, id := range frontier {
			for _, ne := range neighbors[id] {
				if _, seen := steps[ne.other]; seen {
					continue
				}
				steps[ne.other] = bfsStep{hop: hop, via: ne.edge, parent: id}
				next = append(next, ne.other)
			}
		}
		frontier = next
	}
	return steps
}

// validNoteID reports whether id is a valid index into s.Nodes — a
// stored edge can reference a note ID that no longer exists (e.g. a
// carried-over semantic edge whose target was deleted since the last
// index), so every lookup by ID guards against it the same way.
func validNoteID(s *store.Store, id uint32) bool {
	return int(id) < len(s.Nodes)
}

// edgeTypeAllowSet parses edgeTypes into an allow-set keyed by
// store.EdgeType. An empty or nil edgeTypes allows every type; an
// unrecognized value is a hard error rather than a silent no-op, so a
// typo in --edge-types fails loudly instead of quietly returning an
// empty graph.
func edgeTypeAllowSet(edgeTypes []string) (map[store.EdgeType]bool, error) {
	if len(edgeTypes) == 0 {
		return map[store.EdgeType]bool{
			store.EdgeExplicit: true,
			store.EdgeSemantic: true,
			store.EdgeTag:      true,
		}, nil
	}
	allow := make(map[store.EdgeType]bool, len(edgeTypes))
	for _, raw := range edgeTypes {
		t, ok := store.ParseEdgeType(raw)
		if !ok {
			return nil, fmt.Errorf("unknown edge type %q (want explicit, semantic, or tag)", raw)
		}
		allow[t] = true
	}
	return allow, nil
}
