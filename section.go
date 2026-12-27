package findachangelog

import (
	"regexp"
	"strings"
)

var (
	versionNumber = regexp.MustCompile(`\bv?\d+\.\d+\.\d+\b`)
	linkTarget    = regexp.MustCompile(`\]\([^)]*\)`)
)

func sectionFor(content, version string) string {
	lines := strings.Split(content, "\n")
	plain := strings.TrimPrefix(version, "v")
	if plain == "" {
		return ""
	}
	// Match whole versions, including prerelease and build suffixes.
	re := regexp.MustCompile(`(^|[^a-zA-Z0-9.])v?` + regexp.QuoteMeta(plain) + `($|[^a-zA-Z0-9.+-]|\.($|\s))`)
	type heading struct{ line, level int }
	var heads []heading
	for i, line := range lines {
		if l, ok := headingLevel(line); ok {
			heads = append(heads, heading{i, l})
		}
	}
	section := func(si int) string {
		end := len(lines)
		for j := si + 1; j < len(heads); j++ {
			if heads[j].level <= heads[si].level {
				end = heads[j].line
				break
			}
		}
		return strings.Join(lines[heads[si].line:end], "\n")
	}
	versioned := false
	for si, h := range heads {
		// A comparison URL often names the previous release as well.
		label := linkTarget.ReplaceAllString(lines[h.line], "]")
		if re.MatchString(label) {
			return strings.TrimSpace(section(si))
		}
		versioned = versioned || versionNumber.MatchString(label)
	}
	if versioned {
		return ""
	}
	if entry := listEntryFor(lines, re); entry != "" {
		return strings.TrimSpace(entry)
	}
	if len(heads) == 0 && !versionNumber.MatchString(content) {
		return strings.TrimSpace(content)
	}
	return ""
}

// listEntryFor handles changelogs that list releases as bullets
// ("- 2026-11-22 v1.63.0:") rather than headings. The entry runs until the next
// line indented no deeper than its bullet.
func listEntryFor(lines []string, re *regexp.Regexp) string {
	for i, line := range lines {
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		rest := line[indent:]
		if !strings.HasPrefix(rest, "- ") && !strings.HasPrefix(rest, "* ") || !re.MatchString(linkTarget.ReplaceAllString(rest, "]")) {
			continue
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			l := lines[j]
			if strings.TrimSpace(l) == "" {
				continue
			}
			if len(l)-len(strings.TrimLeft(l, " \t")) <= indent {
				end = j
				break
			}
		}
		return strings.Join(lines[i:end], "\n")
	}
	return ""
}

func headingLevel(line string) (int, bool) {
	n := 0
	for n < len(line) && line[n] == '#' {
		n++
	}
	if n == 0 || n > 6 || n >= len(line) || line[n] != ' ' {
		return 0, false
	}
	return n, true
}
