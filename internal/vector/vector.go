package vector

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"math/rand"
	"sort"
)

const hnswThreshold = 2000

// Index is the interface for vector similarity search.
type Index interface {
	Add(id uint64, vector []float32) error
	Get(id uint64) ([]float32, bool)
	Search(vector []float32, k int) ([]Result, error)
	Len() int
	Save(w io.Writer) error
	Load(r io.Reader) error
	Type() string
}

type Result struct {
	ID    uint64
	Score float32
}

// flatIndex is a brute-force cosine search used for small indexes (<2000 dirs).
type flatIndex struct {
	dims    int
	ids     []uint64
	vectors [][]float32
}

func NewFlat(dims int) Index {
	return &autoIndex{
		dims:  dims,
		inner: &flatIndex{dims: dims},
	}
}

func (f *flatIndex) Type() string { return "flat" }
func (f *flatIndex) Len() int     { return len(f.ids) }

func (f *flatIndex) Get(id uint64) ([]float32, bool) {
	for i, fid := range f.ids {
		if fid == id {
			return f.vectors[i], true
		}
	}
	return nil, false
}

func (f *flatIndex) Add(id uint64, vec []float32) error {
	if len(vec) != f.dims {
		return fmt.Errorf("vector length %d != dims %d", len(vec), f.dims)
	}
	f.ids = append(f.ids, id)
	cp := make([]float32, len(vec))
	copy(cp, vec)
	f.vectors = append(f.vectors, cp)
	return nil
}

func (f *flatIndex) Search(query []float32, k int) ([]Result, error) {
	results := make([]Result, 0, len(f.ids))
	for i, vec := range f.vectors {
		results = append(results, Result{ID: f.ids[i], Score: cosine(query, vec)})
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Score > results[j].Score })
	if k > len(results) {
		k = len(results)
	}
	return results[:k], nil
}

func (f *flatIndex) Save(w io.Writer) error {
	if err := binary.Write(w, binary.LittleEndian, int32(f.dims)); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, int32(len(f.ids))); err != nil {
		return err
	}
	for i, id := range f.ids {
		if err := binary.Write(w, binary.LittleEndian, id); err != nil {
			return err
		}
		for _, v := range f.vectors[i] {
			if err := binary.Write(w, binary.LittleEndian, v); err != nil {
				return err
			}
		}
	}
	return nil
}

func (f *flatIndex) Load(r io.Reader) error {
	var dims, n int32
	if err := binary.Read(r, binary.LittleEndian, &dims); err != nil {
		return err
	}
	if err := binary.Read(r, binary.LittleEndian, &n); err != nil {
		return err
	}
	f.dims = int(dims)
	f.ids = make([]uint64, n)
	f.vectors = make([][]float32, n)
	for i := int32(0); i < n; i++ {
		if err := binary.Read(r, binary.LittleEndian, &f.ids[i]); err != nil {
			return err
		}
		vec := make([]float32, dims)
		if err := binary.Read(r, binary.LittleEndian, vec); err != nil {
			return err
		}
		f.vectors[i] = vec
	}
	return nil
}

type hnswNode struct {
	ID     uint64
	Vector []float32
	Links  [][]uint64 // layer -> list of neighbor IDs
}

// hnswIndex implements Hierarchical Navigable Small World graph indexing in Go.
type hnswIndex struct {
	dims            int
	M               int
	M0              int
	efConstruction  int
	efSearch        int
	mL              float64
	nodes           map[uint64]*hnswNode
	enterNodeID     uint64
	enterNodeExists bool
	maxLevel        int
	rng             *rand.Rand
}

func newHNSW(dims int) (Index, error) {
	return &hnswIndex{
		dims:           dims,
		M:              16,
		M0:             32,
		efConstruction: 64,
		efSearch:       32,
		mL:             1.0 / math.Log(16.0),
		nodes:          make(map[uint64]*hnswNode),
		maxLevel:       -1,
		rng:            rand.New(rand.NewSource(42)), // deterministic seed
	}, nil
}

func (h *hnswIndex) Type() string { return "hnsw" }
func (h *hnswIndex) Len() int     { return len(h.nodes) }

func (h *hnswIndex) Get(id uint64) ([]float32, bool) {
	node, ok := h.nodes[id]
	if !ok {
		return nil, false
	}
	return node.Vector, true
}

func (h *hnswIndex) randomLevel() int {
	r := h.rng.Float64()
	if r == 0 {
		r = 0.0000001
	}
	return int(-math.Log(r) * h.mL)
}

func (h *hnswIndex) Add(id uint64, vec []float32) error {
	if len(vec) != h.dims {
		return fmt.Errorf("vector length %d != dims %d", len(vec), h.dims)
	}

	if _, exists := h.nodes[id]; exists {
		return nil // Already added
	}

	level := h.randomLevel()
	newNode := &hnswNode{
		ID:     id,
		Vector: vec,
		Links:  make([][]uint64, level+1),
	}
	h.nodes[id] = newNode

	if !h.enterNodeExists {
		h.enterNodeID = id
		h.enterNodeExists = true
		h.maxLevel = level
		return nil
	}

	currObj := h.enterNodeID
	currDist := cosine(vec, h.nodes[currObj].Vector)

	// 1. Search top layers greedily down to the node's layer
	for l := h.maxLevel; l > level; l-- {
		changed := true
		for changed {
			changed = false
			for _, neighborID := range h.nodes[currObj].Links[l] {
				d := cosine(vec, h.nodes[neighborID].Vector)
				if d > currDist {
					currDist = d
					currObj = neighborID
					changed = true
				}
			}
		}
	}

	// 2. Insert into layers from min(level, maxLevel) down to 0
	startLevel := level
	if h.maxLevel < level {
		startLevel = h.maxLevel
	}

	candidates := []uint64{currObj}
	for l := startLevel; l >= 0; l-- {
		// Find closest neighbors at layer l
		neighbors := h.searchLayer(vec, candidates, h.efConstruction, l)
		
		// Link up
		h.linkNodes(newNode, neighbors, l)
		
		// Set candidates for next layer
		candidates = make([]uint64, len(neighbors))
		for idx, n := range neighbors {
			candidates[idx] = n.ID
		}
	}

	// 3. Update entry point if this node's level is higher than current max
	if level > h.maxLevel {
		h.maxLevel = level
		h.enterNodeID = id
	}

	return nil
}

type nodeDist struct {
	ID   uint64
	Dist float32
}

func (h *hnswIndex) searchLayer(q []float32, enterPoints []uint64, ef int, l int) []nodeDist {
	visited := make(map[uint64]bool)
	for _, ep := range enterPoints {
		visited[ep] = true
	}

	// Min-heap/sorted slice for candidates (closest first)
	candidates := make([]nodeDist, 0, len(enterPoints))
	for _, ep := range enterPoints {
		d := cosine(q, h.nodes[ep].Vector)
		candidates = append(candidates, nodeDist{ID: ep, Dist: d})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].Dist > candidates[j].Dist })

	// Max-heap/sorted slice for results (closest first, but we will prune from the far end)
	results := make([]nodeDist, len(candidates))
	copy(results, candidates)

	for len(candidates) > 0 {
		// Pop closest candidate
		curr := candidates[0]
		candidates = candidates[1:]

		// Get furthest result
		furthestResultDist := results[len(results)-1].Dist

		if curr.Dist < furthestResultDist {
			break
		}

		currNode := h.nodes[curr.ID]
		// Safe check for links
		if l >= len(currNode.Links) {
			continue
		}

		for _, neighborID := range currNode.Links[l] {
			if visited[neighborID] {
				continue
			}
			visited[neighborID] = true

			d := cosine(q, h.nodes[neighborID].Vector)
			furthestResultDist = results[len(results)-1].Dist

			if d > furthestResultDist || len(results) < ef {
				candidates = append(candidates, nodeDist{ID: neighborID, Dist: d})
				// Re-sort candidates (descending distance/similarity)
				sort.Slice(candidates, func(i, j int) bool { return candidates[i].Dist > candidates[j].Dist })

				results = append(results, nodeDist{ID: neighborID, Dist: d})
				sort.Slice(results, func(i, j int) bool { return results[i].Dist > results[j].Dist })

				if len(results) > ef {
					results = results[:ef]
				}
			}
		}
	}
	return results
}

func (h *hnswIndex) linkNodes(newNode *hnswNode, neighbors []nodeDist, l int) {
	maxM := h.M
	if l == 0 {
		maxM = h.M0
	}

	for _, nb := range neighbors {
		neighborNode := h.nodes[nb.ID]
		
		// Bidirectional link
		newNode.Links[l] = append(newNode.Links[l], nb.ID)
		neighborNode.Links[l] = append(neighborNode.Links[l], newNode.ID)

		// Shrink neighbor links if they exceed maxM
		if len(neighborNode.Links[l]) > maxM {
			h.shrinkLinks(neighborNode, l, maxM)
		}
	}

	if len(newNode.Links[l]) > maxM {
		h.shrinkLinks(newNode, l, maxM)
	}
}

func (h *hnswIndex) shrinkLinks(node *hnswNode, l int, maxM int) {
	dists := make([]nodeDist, len(node.Links[l]))
	for idx, neighborID := range node.Links[l] {
		d := cosine(node.Vector, h.nodes[neighborID].Vector)
		dists[idx] = nodeDist{ID: neighborID, Dist: d}
	}
	sort.Slice(dists, func(i, j int) bool { return dists[i].Dist > dists[j].Dist })

	keep := dists
	if len(dists) > maxM {
		keep = dists[:maxM]
	}

	node.Links[l] = make([]uint64, len(keep))
	for idx, ep := range keep {
		node.Links[l][idx] = ep.ID
	}
}

func (h *hnswIndex) Search(query []float32, k int) ([]Result, error) {
	if !h.enterNodeExists {
		return nil, nil
	}

	currObj := h.enterNodeID
	currDist := cosine(query, h.nodes[currObj].Vector)

	// 1. Search down to layer 0 greedily
	for l := h.maxLevel; l > 0; l-- {
		changed := true
		for changed {
			changed = false
			for _, neighborID := range h.nodes[currObj].Links[l] {
				d := cosine(query, h.nodes[neighborID].Vector)
				if d > currDist {
					currDist = d
					currObj = neighborID
					changed = true
				}
			}
		}
	}

	// 2. Search layer 0 with efSearch
	neighbors := h.searchLayer(query, []uint64{currObj}, h.efSearch, 0)
	
	if k > len(neighbors) {
		k = len(neighbors)
	}

	results := make([]Result, k)
	for i := 0; i < k; i++ {
		results[i] = Result{ID: neighbors[i].ID, Score: neighbors[i].Dist}
	}
	return results, nil
}

func (h *hnswIndex) Save(w io.Writer) error {
	// Write metadata
	if err := binary.Write(w, binary.LittleEndian, int32(h.dims)); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, int32(len(h.nodes))); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, h.enterNodeID); err != nil {
		return err
	}
	
	var enterExistsByte uint8
	if h.enterNodeExists {
		enterExistsByte = 1
	}
	if err := binary.Write(w, binary.LittleEndian, enterExistsByte); err != nil {
		return err
	}
	if err := binary.Write(w, binary.LittleEndian, int32(h.maxLevel)); err != nil {
		return err
	}

	// Sort nodes by ID for deterministic serialization
	nodeIDs := make([]uint64, 0, len(h.nodes))
	for id := range h.nodes {
		nodeIDs = append(nodeIDs, id)
	}
	sort.Slice(nodeIDs, func(i, j int) bool { return nodeIDs[i] < nodeIDs[j] })

	// Write node contents
	for _, id := range nodeIDs {
		n := h.nodes[id]
		if err := binary.Write(w, binary.LittleEndian, n.ID); err != nil {
			return err
		}
		for _, val := range n.Vector {
			if err := binary.Write(w, binary.LittleEndian, val); err != nil {
				return err
			}
		}
		
		// Links serialization: number of levels
		levels := int32(len(n.Links))
		if err := binary.Write(w, binary.LittleEndian, levels); err != nil {
			return err
		}
		
		// For each level, write the links
		for l := 0; l < int(levels); l++ {
			numLinks := int32(len(n.Links[l]))
			if err := binary.Write(w, binary.LittleEndian, numLinks); err != nil {
				return err
			}
			for _, neighborID := range n.Links[l] {
				if err := binary.Write(w, binary.LittleEndian, neighborID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (h *hnswIndex) Load(r io.Reader) error {
	var dims, nodeCount int32
	if err := binary.Read(r, binary.LittleEndian, &dims); err != nil {
		return err
	}
	if err := binary.Read(r, binary.LittleEndian, &nodeCount); err != nil {
		return err
	}
	if err := binary.Read(r, binary.LittleEndian, &h.enterNodeID); err != nil {
		return err
	}
	
	var enterExistsByte uint8
	if err := binary.Read(r, binary.LittleEndian, &enterExistsByte); err != nil {
		return err
	}
	h.enterNodeExists = enterExistsByte == 1
	
	var maxLevel int32
	if err := binary.Read(r, binary.LittleEndian, &maxLevel); err != nil {
		return err
	}
	h.maxLevel = int(maxLevel)
	h.dims = int(dims)
	h.nodes = make(map[uint64]*hnswNode, nodeCount)

	for i := int32(0); i < nodeCount; i++ {
		var id uint64
		if err := binary.Read(r, binary.LittleEndian, &id); err != nil {
			return err
		}
		
		vectorVal := make([]float32, h.dims)
		if err := binary.Read(r, binary.LittleEndian, vectorVal); err != nil {
			return err
		}
		
		var levels int32
		if err := binary.Read(r, binary.LittleEndian, &levels); err != nil {
			return err
		}
		
		links := make([][]uint64, levels)
		for l := 0; l < int(levels); l++ {
			var numLinks int32
			if err := binary.Read(r, binary.LittleEndian, &numLinks); err != nil {
				return err
			}
			links[l] = make([]uint64, numLinks)
			for idx := int32(0); idx < numLinks; idx++ {
				if err := binary.Read(r, binary.LittleEndian, &links[l][idx]); err != nil {
					return err
				}
			}
		}

		h.nodes[id] = &hnswNode{
			ID:     id,
			Vector: vectorVal,
			Links:  links,
		}
	}
	return nil
}

// New returns a flat index for <2000 expected entries, HNSW wrapper for >=2000.
func New(dims int, expectedSize int) (Index, error) {
	var inner Index
	var err error
	if expectedSize >= hnswThreshold {
		inner, err = newHNSW(dims)
		if err != nil {
			return nil, err
		}
	} else {
		inner = &flatIndex{dims: dims}
	}
	return &autoIndex{dims: dims, inner: inner}, nil
}

type autoIndex struct {
	dims  int
	inner Index
}

func (a *autoIndex) Type() string {
	return a.inner.Type()
}

func (a *autoIndex) Len() int {
	return a.inner.Len()
}

func (a *autoIndex) Get(id uint64) ([]float32, bool) {
	return a.inner.Get(id)
}

func (a *autoIndex) Add(id uint64, vec []float32) error {
	return a.inner.Add(id, vec)
}

func (a *autoIndex) Search(query []float32, k int) ([]Result, error) {
	return a.inner.Search(query, k)
}

func (a *autoIndex) Save(w io.Writer) error {
	var typeID int32
	if a.inner.Type() == "flat" {
		typeID = 1
	} else if a.inner.Type() == "hnsw" {
		typeID = 2
	} else {
		return fmt.Errorf("unknown inner index type: %s", a.inner.Type())
	}
	if err := binary.Write(w, binary.LittleEndian, typeID); err != nil {
		return err
	}
	return a.inner.Save(w)
}

func (a *autoIndex) Load(r io.Reader) error {
	var typeID int32
	if err := binary.Read(r, binary.LittleEndian, &typeID); err != nil {
		return err
	}
	if typeID == 1 {
		a.inner = &flatIndex{dims: a.dims}
	} else if typeID == 2 {
		idx, err := newHNSW(a.dims)
		if err != nil {
			return err
		}
		a.inner = idx
	} else {
		return fmt.Errorf("unknown index type ID: %d", typeID)
	}
	return a.inner.Load(r)
}

// Cosine returns the cosine similarity between two vectors of equal
// length. Exported for callers that need a one-off similarity score
// outside a full Index (e.g. resolving a chunk score for a note that
// only matched via keyword recall, not vector recall).
func Cosine(a, b []float32) float32 { return cosine(a, b) }

func cosine(a, b []float32) float32 {
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return float32(dot / (math.Sqrt(na) * math.Sqrt(nb)))
}
