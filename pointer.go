package findachangelog

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	pointerLink = regexp.MustCompile("(https?://[^\\s<>()\\[\\]\"'`]+)|\\]\\(([^)\\s]+)[^)]*\\)|<([^<>\\s]+)>`_|(?m:^\\.\\. include::[ \\t]*(\\S+))")
	// blobPath matches the part of a file URL after the repository.
	blobPath      = regexp.MustCompile(`^/(?:-/)?(?:blob|raw|src/branch|src/tag|raw/branch|raw/tag)/[^/]+/(.+)$`)
	changelogName = regexp.MustCompile(`(?i)(change|history|news|release)[^/]*$`)
)

// changelogPointers returns the paths of changelogs in the same repository
// that the file at name links to or includes. Links name a branch, but the
// path is read at the requested tag.
func changelogPointers(web, name, content string) []string {
	var out []string
	for _, m := range pointerLink.FindAllStringSubmatch(content, -1) {
		target := m[1] + m[2] + m[3] + m[4]
		target, _, _ = strings.Cut(target, "#")
		target, _, _ = strings.Cut(target, "?")
		if strings.Contains(target, "://") {
			if web == "" || len(target) <= len(web) || !strings.EqualFold(target[:len(web)], web) {
				continue
			}
			blob := blobPath.FindStringSubmatch(target[len(web):])
			if blob == nil {
				continue
			}
			target = path.Clean(strings.TrimRight(blob[1], ".,;:"))
		} else {
			target = path.Join(path.Dir(name), target)
		}
		ext := path.Ext(target)
		if target == name || target == ".." || strings.HasPrefix(target, "../") || strings.HasPrefix(target, "/") ||
			!slices.Contains([]string{"", ".md", ".rst"}, ext) || !changelogName.MatchString(target) || slices.Contains(out, target) {
			continue
		}
		out = append(out, target)
	}
	return out
}
