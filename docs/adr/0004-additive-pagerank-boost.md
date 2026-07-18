# PageRank boost is additive (normalized), not multiplicative

**Status:** accepted

The v2 architecture draft describes the PageRank centrality boost as a tie-breaker ("rank higher when retrieval score is otherwise equal") but specifies the mechanism as multiplying the RRF score by `centrality_score`. These don't match: RRF scores are bounded and tightly clustered by construction (near `1/k`), while PageRank centrality follows the graph's degree distribution and can span orders of magnitude around a few hub notes (MOCs, index pages). Multiplying an unbounded score against a bounded one doesn't break ties — it rescales every result proportionally to centrality, letting well-linked hubs dominate rankings even against genuinely more relevant leaf notes.

We're normalizing centrality into a small bounded range (`log(1 + pagerank)`, min-max scaled) and adding it to the RRF score rather than multiplying, so it nudges close calls without being able to overturn a real relevance gap.

## Consequences

- Query relevance is protected from hub-note dominance; centrality only matters when RRF scores are already close.
- The normalization range is a tunable that needs calibrating against real query behavior once built — not a fixed constant assumed correct on paper. The `[0, 0.1]` example floated above turned out to be miscalibrated: with `rrfK=60`, two lists' worth of RRF mass tops out around `2/61≈0.033`, so a `0.1` boost isn't a tie-breaker at all — it's large enough to swamp genuine relevance gaps, confirmed by a real regression in a BM25-rescue test (a well-linked note outranked the one note uniquely matching the query's exact keyword). Implemented instead at `0.01` (`internal/indexbuild.PageRankBoostMax`), comfortably under that ~0.033 ceiling — still a starting value, not a settled one.
