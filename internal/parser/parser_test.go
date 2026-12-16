package parser_test

import (
	"strings"
	"testing"

	"github.com/allank/riffle/internal/parser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFrontmatterExtractedAndStripped(t *testing.T) {
	content := []byte(`---
tags: [security, oauth]
aliases: [OAuth2]
created: 2026-01-01
---

# OAuth Token Refresh

Describes the refresh token rotation pattern used in single page applications.
`)
	note := parser.Parse(content)

	assert.True(t, note.HasFrontmatter)
	assert.ElementsMatch(t, []string{"security", "oauth"}, note.Tags)

	// Frontmatter must not leak into any chunk's embeddable text.
	for _, c := range note.Chunks {
		assert.NotContains(t, c.Text, "tags:")
		assert.NotContains(t, c.Text, "created:")
	}
}

func TestWikiLinkExtractedWithSurroundingSentenceContext(t *testing.T) {
	content := []byte(`# Token Storage

Tokens must never be stored in localStorage. See [[PKCE Flow]] for the recommended pattern. It avoids exposing secrets to XSS.`)

	note := parser.Parse(content)
	require.Len(t, note.WikiLinks, 1)

	link := note.WikiLinks[0]
	assert.Equal(t, "PKCE Flow", link.Target)
	assert.Contains(t, link.Context, "PKCE Flow")
	assert.Contains(t, link.Context, "localStorage", "should include the sentence before the link")
	assert.Contains(t, link.Context, "XSS", "should include the sentence after the link")
}

func TestChunkingRespectsHeadingBoundaries(t *testing.T) {
	content := []byte(`# Section One

` + strings.Repeat("word ", 60) + `

# Section Two

` + strings.Repeat("term ", 60) + `
`)
	note := parser.Parse(content)
	require.GreaterOrEqual(t, len(note.Chunks), 2, "each heading's content should not be merged across the boundary")

	foundOne, foundTwo := false, false
	for _, c := range note.Chunks {
		if c.Heading == "Section One" {
			foundOne = true
			assert.Contains(t, c.Text, "word")
			assert.NotContains(t, c.Text, "term")
		}
		if c.Heading == "Section Two" {
			foundTwo = true
			assert.Contains(t, c.Text, "term")
			assert.NotContains(t, c.Text, "word")
		}
	}
	assert.True(t, foundOne)
	assert.True(t, foundTwo)
}

func TestChunkWordCountBounds(t *testing.T) {
	// A single paragraph well under the 50-word minimum should still
	// produce exactly one chunk (nothing left to merge with).
	content := []byte("# Short\n\nJust a few words here.")
	note := parser.Parse(content)
	require.Len(t, note.Chunks, 1)
	assert.LessOrEqual(t, note.Chunks[0].WordCount, 400)

	// A long section should be split rather than producing one giant
	// chunk once it crosses the 400-word maximum.
	var paras []string
	for range 10 {
		paras = append(paras, strings.Repeat("word ", 60))
	}
	longContent := []byte("# Long\n\n" + strings.Join(paras, "\n\n"))
	longNote := parser.Parse(longContent)
	require.Greater(t, len(longNote.Chunks), 1, "600 words across many paragraphs should split into multiple chunks")
	for _, c := range longNote.Chunks {
		assert.LessOrEqual(t, c.WordCount, 400)
	}
}

func TestChunkByteOffsetsMatchOriginalContent(t *testing.T) {
	content := []byte("# Heading\n\nSome body text that is definitely present.\n")
	note := parser.Parse(content)
	require.NotEmpty(t, note.Chunks)

	for _, c := range note.Chunks {
		require.LessOrEqual(t, c.EndByte, len(content))
		slice := string(content[c.StartByte:c.EndByte])
		assert.Contains(t, slice, strings.TrimSpace(strings.Split(c.Text, "\n")[0]))
	}
}

func TestEmptyContentProducesMinimalNote(t *testing.T) {
	note := parser.Parse([]byte(""))
	assert.Empty(t, note.Chunks)
	assert.Empty(t, note.WikiLinks)
	assert.Empty(t, note.Tags)
	assert.False(t, note.HasFrontmatter)
}

func TestNoFrontmatterBlockIsDetected(t *testing.T) {
	note := parser.Parse([]byte("# Just a heading\n\nSome body text with no frontmatter block at all."))
	assert.False(t, note.HasFrontmatter)
	assert.Empty(t, note.Tags)
}

func TestSummaryUsesTitleAndFirstParagraph(t *testing.T) {
	content := []byte(`---
tags: [strategy]
---

# ZARU Market Hypothesis

Stablecoins are becoming the dominant settlement rail in emerging markets.
`)
	note := parser.Parse(content)
	assert.Contains(t, note.Summary, "ZARU Market Hypothesis")
	assert.Contains(t, note.Summary, "Stablecoins are becoming the dominant settlement rail")
	assert.Contains(t, note.Summary, "strategy")
}

// TestWikiLinkTargetsWithSentencePunctuation guards review C6: the body
// used to be split into sentences before wikilinks were matched, so a
// target containing ".", "!" or "?" was cut in half and dropped.
func TestWikiLinkTargetsWithSentencePunctuation(t *testing.T) {
	content := []byte(`# Releases

Before shipping, read [[v1.2 notes]] carefully. Then answer [[What is X?]] and [[Wow!]] too. We met in [[St. Louis]].`)

	note := parser.Parse(content)
	var targets []string
	for _, l := range note.WikiLinks {
		targets = append(targets, l.Target)
	}
	require.Equal(t, []string{"v1.2 notes", "What is X?", "Wow!", "St. Louis"}, targets)

	// Context still spans ±1 sentence around the link, and the link's own
	// sentence is not split at the punctuation inside the target.
	assert.Contains(t, note.WikiLinks[0].Context, "Before shipping, read [[v1.2 notes]] carefully.")
	assert.Contains(t, note.WikiLinks[0].Context, "Then answer")
}

// TestWikiLinkAliasWithPunctuation covers [[target|alias]] where only the
// alias carries sentence punctuation.
func TestWikiLinkAliasWithPunctuation(t *testing.T) {
	note := parser.Parse([]byte("See [[Release Plan|the plan, v2.0!]] for details."))
	require.Len(t, note.WikiLinks, 1)
	assert.Equal(t, "Release Plan", note.WikiLinks[0].Target)
}

// TestNoteEmbedIsALinkButAttachmentEmbedIsNot: ![[Other note]]
// transcludes a note, so it is a link. ![[diagram.png]] embeds an
// attachment, which is never an indexed note; extracting it would flag
// every note with an image as having a broken link.
func TestNoteEmbedIsALinkButAttachmentEmbedIsNot(t *testing.T) {
	note := parser.Parse([]byte("Overview: ![[Design v1.0]] and ![[diagram.png]] and ![[spec.md]]."))
	var targets []string
	for _, l := range note.WikiLinks {
		targets = append(targets, l.Target)
	}
	assert.Equal(t, []string{"Design v1.0", "spec.md"}, targets)
}
