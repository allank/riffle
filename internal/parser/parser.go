// Package parser extracts frontmatter, wikilinks, and heading/paragraph-
// bounded chunks from a Markdown note. It is pure text processing — no
// I/O — so it can be tested without a filesystem and reused identically
// at index time (chunking + embedding) and query time (re-reading a
// chunk's text from stored byte offsets).
package parser

import (
	"regexp"
	"strings"
)

const (
	minChunkWords = 50
	maxChunkWords = 400
)

// WikiLink is an extracted [[target]] reference with ±1 sentence of
// surrounding context. Not yet turned into a graph edge — that's Phase 2.
type WikiLink struct {
	Target  string
	Context string
}

// Chunk is one heading/paragraph-bounded slice of a note's body.
// StartByte/EndByte are offsets into the *original* file content passed
// to Parse (including any frontmatter block), so a caller can re-read the
// exact chunk text later from disk without storing it redundantly.
type Chunk struct {
	Heading   string
	Text      string
	StartByte int
	EndByte   int
	WordCount int
}

// Note is the parsed result of one Markdown file.
type Note struct {
	Title     string
	Tags      []string
	// HasFrontmatter is true if the file had a leading YAML frontmatter
	// block at all, independent of whether it contained a tags field —
	// used for the no-frontmatter hygiene signal.
	HasFrontmatter bool
	WikiLinks      []WikiLink
	Chunks         []Chunk
	// Summary is title + first paragraph + tag list — a short text
	// suitable for a note-level embedding (aggregation, and later the
	// seed for Phase 2's semantic k-NN graph edges).
	Summary string
}

var (
	headingRe  = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*$`)
	wikilinkRe = regexp.MustCompile(`\[\[([^\]|]+)(?:\|[^\]]+)?\]\]`)
	sentenceRe = regexp.MustCompile(`[^.!?\n]+([.!?]+\s*|\n|$)`)
)

// Parse extracts frontmatter, wikilinks, and chunks from raw Markdown
// file content. A note with no extractable content (empty file, or
// frontmatter only) returns a Note with no chunks — callers still index
// it as a minimal record keyed on path/filename alone.
func Parse(content []byte) Note {
	body, bodyOffset, tags, hasFrontmatter := stripFrontmatter(content)

	title, chunks := extractChunks(body, bodyOffset)
	links := extractWikiLinks(body)

	note := Note{
		Title:          title,
		Tags:           tags,
		HasFrontmatter: hasFrontmatter,
		WikiLinks:      links,
		Chunks:         chunks,
	}
	note.Summary = buildSummary(note)
	return note
}

// stripFrontmatter removes a leading YAML frontmatter block (delimited by
// `---` lines) and extracts its tags. Returns the remaining body, the
// byte offset at which the body begins within the original content (so
// chunk offsets stay valid against the original file), any tags found,
// and whether a frontmatter block was present at all.
func stripFrontmatter(content []byte) (body []byte, bodyOffset int, tags []string, hasFrontmatter bool) {
	text := string(content)
	if !strings.HasPrefix(text, "---\n") && !strings.HasPrefix(text, "---\r\n") {
		return content, 0, nil, false
	}

	rest := text[4:]
	closeIdx := strings.Index(rest, "\n---")
	if closeIdx == -1 {
		return content, 0, nil, false
	}
	frontmatter := rest[:closeIdx]

	// Find the end of the closing "---" line.
	afterClose := rest[closeIdx+1:] // starts at "---..."
	lineEnd := strings.IndexByte(afterClose, '\n')
	var bodyStart int
	if lineEnd == -1 {
		bodyStart = len(text) // closing "---" was the last line
	} else {
		bodyStart = len(text) - len(afterClose) + lineEnd + 1
	}

	tags = extractListField(frontmatter, "tags")
	return []byte(text[bodyStart:]), bodyStart, tags, true
}

// extractListField finds `key: [a, b]` or a YAML `key:\n  - a\n  - b`
// block within a frontmatter body and returns its values. This is a
// deliberately small, line-based reader — not a general YAML parser —
// sufficient for extracting tags/aliases without a new dependency.
func extractListField(frontmatter, key string) []string {
	lines := strings.Split(frontmatter, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		prefix := key + ":"
		if !strings.HasPrefix(trimmed, prefix) {
			continue
		}
		rest := strings.TrimSpace(trimmed[len(prefix):])
		if inner, ok := strings.CutPrefix(rest, "["); ok {
			inner = strings.TrimSuffix(inner, "]")
			return splitAndClean(inner, ",")
		}
		if rest != "" {
			// Scalar value, e.g. `tags: security`.
			return []string{cleanValue(rest)}
		}
		// YAML list style: subsequent `- item` lines.
		var values []string
		for j := i + 1; j < len(lines); j++ {
			item := strings.TrimSpace(lines[j])
			if !strings.HasPrefix(item, "- ") {
				break
			}
			values = append(values, cleanValue(strings.TrimPrefix(item, "- ")))
		}
		return values
	}
	return nil
}

func splitAndClean(s, sep string) []string {
	var out []string
	for part := range strings.SplitSeq(s, sep) {
		v := cleanValue(part)
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func cleanValue(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	return s
}

// extractChunks splits body into heading/paragraph-bounded chunks. It
// returns the first heading seen as the note's title.
func extractChunks(body []byte, bodyOffset int) (title string, chunks []Chunk) {
	type paragraph struct {
		heading             string
		text                string
		startByte, endByte  int
	}

	var paragraphs []paragraph
	currentHeading := ""

	var buf strings.Builder
	bufStart := -1
	lineStart := 0

	flush := func(lineEndOffset int) {
		text := strings.TrimSpace(buf.String())
		if text != "" && bufStart >= 0 {
			paragraphs = append(paragraphs, paragraph{
				heading:   currentHeading,
				text:      text,
				startByte: bufStart,
				endByte:   lineEndOffset,
			})
		}
		buf.Reset()
		bufStart = -1
	}

	offset := 0
	for raw := range strings.SplitAfterSeq(string(body), "\n") {
		lineStart = offset
		offset += len(raw)
		line := strings.TrimRight(raw, "\n\r")
		trimmed := strings.TrimSpace(line)

		if m := headingRe.FindStringSubmatch(trimmed); m != nil {
			flush(lineStart)
			currentHeading = m[2]
			if title == "" {
				title = currentHeading
			}
			continue
		}
		if trimmed == "" {
			flush(lineStart)
			continue
		}
		if bufStart == -1 {
			bufStart = lineStart
		}
		buf.WriteString(line)
		buf.WriteString("\n")
	}
	flush(len(body))

	// Greedily merge same-heading paragraphs into chunks bounded by
	// [minChunkWords, maxChunkWords]; a heading change always closes the
	// current chunk, even if it's under the minimum (there's nothing
	// left under that heading to merge with).
	newChunk := func(p paragraph, wc int) *Chunk {
		return &Chunk{
			Heading:   p.heading,
			Text:      p.text,
			StartByte: bodyOffset + p.startByte,
			EndByte:   bodyOffset + p.endByte,
			WordCount: wc,
		}
	}

	var cur *Chunk
	closeCur := func() {
		if cur != nil {
			chunks = append(chunks, *cur)
			cur = nil
		}
	}
	for _, p := range paragraphs {
		wc := len(strings.Fields(p.text))
		switch {
		case cur == nil:
			cur = newChunk(p, wc)
		case p.heading != cur.Heading:
			// A heading change always closes the current chunk, even if
			// it's under minChunkWords — there's nothing left under that
			// heading to merge with.
			closeCur()
			cur = newChunk(p, wc)
		case cur.WordCount >= minChunkWords && cur.WordCount+wc > maxChunkWords:
			closeCur()
			cur = newChunk(p, wc)
		default:
			cur.Text = cur.Text + "\n\n" + p.text
			cur.EndByte = bodyOffset + p.endByte
			cur.WordCount += wc
		}
	}
	closeCur()

	return title, chunks
}

// extractWikiLinks finds [[target]] references and attaches ±1 sentence
// of surrounding context.
func extractWikiLinks(body []byte) []WikiLink {
	sentences := splitSentences(string(body))

	var links []WikiLink
	for i, s := range sentences {
		matches := wikilinkRe.FindAllStringSubmatch(s, -1)
		if matches == nil {
			continue
		}
		lo, hi := i-1, i+1
		if lo < 0 {
			lo = 0
		}
		if hi >= len(sentences) {
			hi = len(sentences) - 1
		}
		context := strings.TrimSpace(strings.Join(sentences[lo:hi+1], " "))
		for _, m := range matches {
			links = append(links, WikiLink{
				Target:  strings.TrimSpace(m[1]),
				Context: context,
			})
		}
	}
	return links
}

func splitSentences(text string) []string {
	matches := sentenceRe.FindAllString(text, -1)
	var sentences []string
	for _, m := range matches {
		s := strings.TrimSpace(m)
		if s != "" {
			sentences = append(sentences, s)
		}
	}
	return sentences
}

func buildSummary(note Note) string {
	var parts []string
	if note.Title != "" {
		parts = append(parts, note.Title)
	}
	if len(note.Chunks) > 0 {
		parts = append(parts, note.Chunks[0].Text)
	}
	if len(note.Tags) > 0 {
		parts = append(parts, strings.Join(note.Tags, " "))
	}
	return strings.Join(parts, "\n")
}
