// Package bm25 is a hand-written, pure-Go inverted index with BM25
// scoring — no SQLite, no FTS5 (see ADR-0001). It runs per note, not per
// chunk (see docs/riffle-architecture-v2.md's query pipeline step [1]),
// closing the gap where semantic-only recall misses exact proper nouns
// and idiosyncratic phrases.
package bm25

import (
	"encoding/binary"
	"io"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// Standard BM25 tunables (Robertson/Sparck Jones defaults).
const (
	k1 = 1.2
	b  = 0.75
)

var tokenRe = regexp.MustCompile(`[\p{L}\p{N}]+`)

// Tokenize lowercases and splits text into word/number runs. No
// stemming, no stopword removal — a deliberately small, predictable
// tokenizer rather than a general NLP pipeline.
func Tokenize(text string) []string {
	return tokenRe.FindAllString(strings.ToLower(text), -1)
}

type posting struct {
	NoteID uint32
	Freq   uint32
}

// Result is one document's BM25 score for a query.
type Result struct {
	NoteID uint32
	Score  float64
}

// Index is a term-postings inverted index with BM25 scoring.
type Index struct {
	postings   map[string][]posting
	docLength  map[uint32]uint32
	docTerms   map[uint32]map[string]uint32 // noteID -> term -> freq, for CopyDocument
	totalWords uint64
}

// New returns an empty Index.
func New() *Index {
	return &Index{
		postings:  make(map[string][]posting),
		docLength: make(map[uint32]uint32),
		docTerms:  make(map[uint32]map[string]uint32),
	}
}

// Len returns the number of indexed documents.
func (idx *Index) Len() int { return len(idx.docLength) }

// AddDocument tokenizes and indexes text under noteID. Call once per note
// at index time (or reindex time for a changed note).
func (idx *Index) AddDocument(noteID uint32, text string) {
	tokens := Tokenize(text)
	if len(tokens) == 0 {
		return
	}
	freq := make(map[string]uint32, len(tokens))
	for _, tok := range tokens {
		freq[tok]++
	}
	idx.addTerms(noteID, freq, uint32(len(tokens)))
}

// CopyDocument copies a previously indexed document's term frequencies
// from src (under oldNoteID) into idx (under newNoteID), without
// re-tokenizing. Used when carrying an unchanged note over into a
// freshly built index whose note IDs don't match the old index's.
func (idx *Index) CopyDocument(newNoteID uint32, src *Index, oldNoteID uint32) {
	freq, ok := src.docTerms[oldNoteID]
	if !ok {
		return
	}
	idx.addTerms(newNoteID, freq, src.docLength[oldNoteID])
}

func (idx *Index) addTerms(noteID uint32, freq map[string]uint32, docLen uint32) {
	for term, f := range freq {
		idx.postings[term] = append(idx.postings[term], posting{NoteID: noteID, Freq: f})
	}
	idx.docLength[noteID] = docLen
	idx.docTerms[noteID] = freq
	idx.totalWords += uint64(docLen)
}

// Search scores every document containing at least one query term and
// returns the top-k by BM25 score, descending. A query term absent from
// the corpus contributes nothing (not an error) — same behavior as an
// unmatched vector search.
func (idx *Index) Search(query string, k int) []Result {
	totalDocs := len(idx.docLength)
	if totalDocs == 0 {
		return nil
	}
	avgdl := float64(idx.totalWords) / float64(totalDocs)

	scores := make(map[uint32]float64)
	seen := make(map[string]bool)
	for _, term := range Tokenize(query) {
		if seen[term] {
			continue
		}
		seen[term] = true
		postings, ok := idx.postings[term]
		if !ok {
			continue
		}
		n := float64(len(postings))
		idf := math.Log(1 + (float64(totalDocs)-n+0.5)/(n+0.5))
		for _, p := range postings {
			dl := float64(idx.docLength[p.NoteID])
			tf := float64(p.Freq)
			denom := tf + k1*(1-b+b*dl/avgdl)
			scores[p.NoteID] += idf * (tf * (k1 + 1)) / denom
		}
	}

	results := make([]Result, 0, len(scores))
	for id, s := range scores {
		results = append(results, Result{NoteID: id, Score: s})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].NoteID < results[j].NoteID // deterministic tiebreak
	})
	if k > 0 && len(results) > k {
		results = results[:k]
	}
	return results
}

// Save persists the postings and doc lengths. Term/doc order is sorted
// for deterministic output.
func (idx *Index) Save(w io.Writer) error {
	ids := make([]uint32, 0, len(idx.docLength))
	for id := range idx.docLength {
		ids = append(ids, id)
	}
	slices.Sort(ids)

	if err := binary.Write(w, binary.LittleEndian, uint32(len(ids))); err != nil {
		return err
	}
	for _, id := range ids {
		if err := binary.Write(w, binary.LittleEndian, id); err != nil {
			return err
		}
		if err := binary.Write(w, binary.LittleEndian, idx.docLength[id]); err != nil {
			return err
		}
	}

	terms := make([]string, 0, len(idx.postings))
	for t := range idx.postings {
		terms = append(terms, t)
	}
	sort.Strings(terms)

	if err := binary.Write(w, binary.LittleEndian, uint32(len(terms))); err != nil {
		return err
	}
	for _, term := range terms {
		tb := []byte(term)
		if err := binary.Write(w, binary.LittleEndian, uint16(len(tb))); err != nil {
			return err
		}
		if _, err := w.Write(tb); err != nil {
			return err
		}
		plist := idx.postings[term]
		if err := binary.Write(w, binary.LittleEndian, uint32(len(plist))); err != nil {
			return err
		}
		for _, p := range plist {
			if err := binary.Write(w, binary.LittleEndian, p.NoteID); err != nil {
				return err
			}
			if err := binary.Write(w, binary.LittleEndian, p.Freq); err != nil {
				return err
			}
		}
	}
	return nil
}

// Load reads an Index written by Save, replacing idx's contents.
// docTerms (needed by CopyDocument) is reconstructed from the loaded
// postings rather than persisted redundantly.
func (idx *Index) Load(r io.Reader) error {
	var docCount uint32
	if err := binary.Read(r, binary.LittleEndian, &docCount); err != nil {
		return err
	}
	docLength := make(map[uint32]uint32, docCount)
	var totalWords uint64
	for range docCount {
		var id, length uint32
		if err := binary.Read(r, binary.LittleEndian, &id); err != nil {
			return err
		}
		if err := binary.Read(r, binary.LittleEndian, &length); err != nil {
			return err
		}
		docLength[id] = length
		totalWords += uint64(length)
	}

	var termCount uint32
	if err := binary.Read(r, binary.LittleEndian, &termCount); err != nil {
		return err
	}
	postings := make(map[string][]posting, termCount)
	docTerms := make(map[uint32]map[string]uint32, docCount)
	for range termCount {
		var tlen uint16
		if err := binary.Read(r, binary.LittleEndian, &tlen); err != nil {
			return err
		}
		tb := make([]byte, tlen)
		if _, err := io.ReadFull(r, tb); err != nil {
			return err
		}
		term := string(tb)

		var plen uint32
		if err := binary.Read(r, binary.LittleEndian, &plen); err != nil {
			return err
		}
		plist := make([]posting, plen)
		for i := range plist {
			if err := binary.Read(r, binary.LittleEndian, &plist[i].NoteID); err != nil {
				return err
			}
			if err := binary.Read(r, binary.LittleEndian, &plist[i].Freq); err != nil {
				return err
			}
			if docTerms[plist[i].NoteID] == nil {
				docTerms[plist[i].NoteID] = make(map[string]uint32)
			}
			docTerms[plist[i].NoteID][term] = plist[i].Freq
		}
		postings[term] = plist
	}

	idx.docLength = docLength
	idx.postings = postings
	idx.docTerms = docTerms
	idx.totalWords = totalWords
	return nil
}
