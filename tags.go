package findachangelog

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"golang.org/x/mod/semver"
)

func (r *Resolver) repoFromURL(remote string) *repo {
	u, err := url.Parse(remote)
	if err != nil || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return nil
	}
	return r.classifyRepo(u.Host, strings.Trim(u.Path, "/"))
}

func normaliseRepoURL(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "git+"))
	if !strings.Contains(raw, "://") {
		if host, path, ok := strings.Cut(raw, ":"); ok && strings.Contains(path, "/") {
			raw = "https://" + strings.TrimPrefix(host, "git@") + "/" + path
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	switch u.Scheme {
	case "https", "http", "git", "ssh":
		u.Scheme, u.User = "https", nil
	default:
		return ""
	}
	u.RawQuery, u.Fragment = "", ""
	return strings.TrimSuffix(strings.TrimSuffix(u.String(), "/"), ".git")
}

func (rp *repo) tags(ver string) []string {
	if rp.candidates != nil {
		return rp.candidates(ver)
	}
	candidates := []string{"v" + ver, ver}
	if rp.pkg != "" {
		candidates = append(candidates, rp.pkg+"@"+ver)
	}
	return candidates
}

func (r *Resolver) pickTag(ctx context.Context, rp *repo, ver string) (string, error) {
	if ver == "" {
		return "", nil
	}
	candidates := rp.tags(ver)
	if len(candidates) == 0 {
		return "", nil
	}
	key := "findachangelog:v2:tag:" + rp.git + "#" + rp.pkg + "@" + ver
	var tag string
	if r.cacheGet(ctx, key, &tag) && slices.Contains(candidates, tag) {
		return tag, nil
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()
	patterns := make([]string, len(candidates))
	for i, c := range candidates {
		patterns[i] = "refs/tags/" + c
	}
	refs, err := r.lsRemote(ctx, rp.git, patterns...)
	if err != nil {
		return "", fmt.Errorf("probe tags for %s: %w", ver, err)
	}
	for _, c := range candidates {
		if refs["refs/tags/"+c] {
			r.cachePut(ctx, key, c)
			return c, nil
		}
	}
	return "", nil
}

func (rp *repo) releasePage(tag string) string {
	if rp.web == "" || tag == "" {
		return rp.web
	}
	if rp.forge == ForgeGitLab {
		return rp.web + "/-/releases/" + url.PathEscape(tag)
	}
	return rp.web + "/releases/tag/" + url.PathEscape(tag)
}

// filePage returns "" if the forge's URL scheme is unknown.
func (rp *repo) filePage(tag, file string) string {
	if rp.web == "" || file == "" {
		return ""
	}
	path := (&url.URL{Path: tag + "/" + file}).EscapedPath()
	switch rp.forge {
	case ForgeGitHub:
		return rp.web + "/blob/" + path
	case ForgeGitLab:
		return rp.web + "/-/blob/" + path
	case ForgeGitea:
		return rp.web + "/src/tag/" + path
	}
	return ""
}

func isVersionTag(tag string) bool {
	return semver.IsValid("v" + strings.TrimPrefix(tag, "v"))
}

// comparable reports whether tag may appear in a comparison link. Tags from
// candidates were found in the repository, so need not look like versions.
func (rp *repo) comparable(tag string) bool {
	return tag != "" && (rp.candidates != nil || isVersionTag(tag))
}

func compareLink(rp *repo, from, to string) string {
	if rp.web == "" || rp.forge == "" || !rp.comparable(from) || !rp.comparable(to) || from == to {
		return ""
	}
	switch rp.forge {
	case ForgeGitHub, ForgeGitea:
		return rp.web + "/compare/" + from + "..." + to
	case ForgeGitLab:
		return rp.web + "/-/compare/" + from + "..." + to
	}
	return ""
}
