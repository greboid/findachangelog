package findachangelog

import (
	"strings"
	"unicode/utf8"
)

// Source identifies the content or, when there is no content, the kind of link.
type Source string

const (
	SourceTag      Source = "tag"      // Annotated git tag.
	SourceRelease  Source = "release"  // Supplied or fetched release notes.
	SourceFile     Source = "file"     // Changelog at the requested tag.
	SourceCompare  Source = "compare"  // Comparison between the two tags.
	SourceFallback Source = "fallback" // Any other link.
)

// Result is the best available changelog, even when a lookup reports an error.
type Result struct {
	// Content is the selected text without a generated heading or rendering limit.
	// It is empty for link-only results.
	Content string
	// URL is the release page, changelog file, comparison or fallback link.
	URL string
	// Source describes the newest release with content if there are several.
	Source Source
}

// Markdown renders a Changelog section with a 2000-byte content limit, or a
// single link if no content was found.
func (r Result) Markdown() string {
	return r.MarkdownLimit(2000)
}

// MarkdownLimit is like Markdown with a custom content limit in bytes.
// A non-positive limit renders the full content. The heading, any closing
// code fence and the truncation notice do not count towards the limit.
func (r Result) MarkdownLimit(limit int) string {
	if r.Content == "" {
		if r.URL == "" {
			return ""
		}
		return "Changelog: " + r.URL
	}
	const heading = "## Changelog\n\n"
	if limit <= 0 || len(r.Content) <= limit {
		return heading + r.Content
	}
	for limit > 0 && !utf8.RuneStart(r.Content[limit]) {
		limit--
	}
	cut := r.Content[:limit]
	if i := strings.LastIndexByte(cut, '\n'); i > limit/2 {
		cut = cut[:i]
	}
	// An open code fence would swallow the notice and everything after it.
	if strings.Count("\n"+cut, "\n```")%2 == 1 {
		cut += "\n```"
	}
	if r.URL == "" {
		return heading + cut + "\n\n*…truncated.*"
	}
	return heading + cut + "\n\n*…truncated — [see the rest](" + r.URL + ").*"
}
