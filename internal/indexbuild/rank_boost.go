package indexbuild

import (
	"math"

	"github.com/allank/riffle/internal/store"
)

// PageRankBoostMax is the additive PageRank boost's upper bound — a
// small, bounded range so centrality can only nudge a close call, never
// overturn a real relevance gap. See ADR-0004 for why the boost is
// additive to (never multiplied against) the RRF score.
//
// The architecture doc's Open Question #4 suggested 0.1 as a starting
// example, but that's larger than RRF scores ever actually spread: with
// rrfK=60, two lists' worth of RRF mass tops out around 2/61≈0.033 (rank
// 1 in both lists) — so a 0.1 boost can swamp a real relevance gap
// rather than merely break a tie, confirmed by a real regression in
// TestManagerQueryKeywordRecallRescuesNote (a well-linked decoy note
// outranked the one note uniquely matching the query's exact keyword).
// 0.01 sits well under that ~0.033 ceiling, so it can only ever matter
// when RRF scores are already close — still a documented, named tunable
// pending real query-behavior calibration, not asserted as definitively
// correct.
const PageRankBoostMax = 0.01

// PageRankBoost returns the additive ranking boost for a note with the
// given PageRank centrality score: log(1+centrality), min-max scaled
// against the corpus-wide [minLog, maxLog] range (see
// centralityLogRange) into [0, PageRankBoostMax]. Exported so the boost
// formula itself has a focused, direct unit test independent of the
// full recall/fusion pipeline — see ADR-0004 for why this is additive.
func PageRankBoost(centrality float32, minLog, maxLog float64) float64 {
	return normalizedCentrality(centrality, minLog, maxLog) * PageRankBoostMax
}

// normalizedCentrality returns a note's PageRank centrality on a plain
// [0,1] scale — log(1+centrality), min-max scaled against [minLog,
// maxLog] (see centralityLogRange) — with no notion of "boost" attached.
// PageRankBoost multiplies this by PageRankBoostMax for query-time
// ranking; ReachedVia compares it directly against
// ReachedViaCentralityThreshold, since "sufficiently central" is a
// threshold question, not a boost-magnitude one. Shared so the two
// callers can't drift onto two different definitions of "central."
func normalizedCentrality(centrality float32, minLog, maxLog float64) float64 {
	if maxLog <= minLog {
		return 0
	}
	logC := math.Log1p(float64(centrality))
	return (logC - minLog) / (maxLog - minLog)
}

// centralityLogRange returns the min and max of log(1+centrality_score)
// across every note in s, for min-max normalizing PageRankBoost. A
// single pass over already in-memory node data, computed fresh per Query
// call — cheap, not a re-embed or re-parse.
func centralityLogRange(s *store.Store) (minLog, maxLog float64) {
	if len(s.Nodes) == 0 {
		return 0, 0
	}
	minLog = math.Log1p(float64(s.Nodes[0].CentralityScore))
	maxLog = minLog
	for _, n := range s.Nodes[1:] {
		v := math.Log1p(float64(n.CentralityScore))
		if v < minLog {
			minLog = v
		}
		if v > maxLog {
			maxLog = v
		}
	}
	return minLog, maxLog
}
