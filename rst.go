package findachangelog

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	rstLink  = regexp.MustCompile("`([^`<]*)<(https?://[^`<>]+)>`__?")
	rstRole  = regexp.MustCompile("(?m)(^|[^\\w`:]):(?:[a-z]+:)*([a-z]+):`([^`]+)`")
	rstLabel = regexp.MustCompile(`(?m)^\.\. _[^:\n]*:[ \t]*(\n|$)`)
)

// changelogText returns a changelog file as Markdown. Files without an
// extension are treated as reStructuredText unless they have Markdown headings.
func changelogText(name, content string) string {
	switch path.Ext(name) {
	case ".rst":
		return rstToMarkdown(content)
	case "":
		for line := range strings.SplitSeq(content, "\n") {
			if _, ok := headingLevel(line); ok {
				return content
			}
		}
		return rstToMarkdown(content)
	}
	return content
}

// rstToMarkdown converts headings, external links and roles. Other markup is
// left as it is.
func rstToMarkdown(content string) string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	var out, styles []string
	for i := 0; i < len(lines); {
		title, style, size := rstHeading(lines, i)
		if size == 0 {
			out = append(out, lines[i])
			i++
			continue
		}
		// RST has no fixed heading characters: levels follow first use.
		level := slices.Index(styles, style)
		if level < 0 {
			level = len(styles)
			styles = append(styles, style)
		}
		out = append(out, strings.Repeat("#", min(level+1, 6))+" "+title)
		i += size
	}
	text := rstLabel.ReplaceAllString(strings.Join(out, "\n"), "")
	text = rstLink.ReplaceAllStringFunc(text, func(s string) string {
		m := rstLink.FindStringSubmatch(s)
		label, url := strings.Join(strings.Fields(m[1]), " "), strings.Join(strings.Fields(m[2]), "")
		if label == "" {
			return "<" + url + ">"
		}
		return "[" + label + "](" + url + ")"
	})
	return rstRole.ReplaceAllStringFunc(text, func(s string) string {
		m := rstRole.FindStringSubmatch(s)
		target := m[3]
		if label, _, ok := strings.Cut(target, " <"); ok {
			target = label
		}
		// Keep the role with a bare number ("pep 660"). Not "#1" or "@user":
		// forges would link those to the wrong repository or notify people.
		if n := strings.TrimPrefix(target, "#"); strings.Trim(n, "0123456789") == "" {
			return m[1] + m[2] + " " + n
		}
		if short, ok := strings.CutPrefix(target, "~"); ok {
			target = short[strings.LastIndex(short, ".")+1:]
		}
		return m[1] + "`" + target + "`"
	})
}

// rstHeading reports the heading starting at line i and how many lines it
// uses, or 0 if there is none.
func rstHeading(lines []string, i int) (title, style string, size int) {
	if i > 0 && strings.TrimSpace(lines[i-1]) != "" && !strings.HasPrefix(lines[i-1], "..") {
		return "", "", 0
	}
	if over := adornment(lines[i]); over != "" {
		if i+2 >= len(lines) || strings.TrimRight(lines[i], " \t") != strings.TrimRight(lines[i+2], " \t") {
			return "", "", 0
		}
		title, style, size = strings.TrimSpace(lines[i+1]), over+over, 3
	} else {
		if i+1 >= len(lines) || strings.TrimLeft(lines[i], " \t") != lines[i] {
			return "", "", 0
		}
		title, style, size = strings.TrimSpace(lines[i]), adornment(lines[i+1]), 2
	}
	// Like docutils, accept a short underline of at least four characters.
	width := len(strings.TrimRight(lines[i+size-1], " \t"))
	if title == "" || style == "" || adornment(title) != "" || width < min(4, utf8.RuneCountInString(title)) {
		return "", "", 0
	}
	return title, style, size
}

// adornment returns the character repeated along a heading line, or "".
func adornment(line string) string {
	line = strings.TrimRight(line, " \t")
	if len(line) < 2 || !strings.Contains("=-`:.'\"~^_*+#<>", line[:1]) || strings.Trim(line, line[:1]) != "" {
		return ""
	}
	return line[:1]
}
