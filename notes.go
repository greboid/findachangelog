package findachangelog

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

const defaultGitHubAPI = "https://api.github.com"

var (
	wordRE        = regexp.MustCompile(`[\pL\pN]+`)
	vNumberRE     = regexp.MustCompile(`^v\d`)
	htmlCommentRE = regexp.MustCompile(`(?s)<!--.*?-->`)
	fullDiffRE    = regexp.MustCompile(`(?im)^\W*full changelog\W*https?://\S+\s*$`)
)

var fillerWords = []string{
	"a", "bump", "changelog", "new", "of", "release", "released", "releases",
	"releasing", "tag", "tagged", "tagging", "the", "to", "v", "version",
}

func words(s string) []string {
	out := wordRE.FindAllString(strings.ToLower(s), -1)
	for i, w := range out {
		if vNumberRE.MatchString(w) {
			out[i] = w[1:]
		}
	}
	return out
}

// informative reports whether text says more than which release it belongs to:
// anything beyond the package, repository and version names, filler words and
// GitHub's generated diff link.
func informative(text string, rp *repo, tag string) bool {
	text = htmlCommentRE.ReplaceAllString(text, "")
	text = fullDiffRE.ReplaceAllString(text, "")
	known := slices.Concat(fillerWords, words(tag), words(rp.pkg), words(rp.dir))
	if u, err := url.Parse(rp.git); err == nil {
		known = append(known, words(u.Path)...)
	}
	return slices.ContainsFunc(words(text), func(w string) bool {
		return !slices.Contains(known, w)
	})
}

// releaseNotes returns "" without an error when the forge has no release for
// the tag or no releases API is known.
func (r *Resolver) releaseNotes(ctx context.Context, rp *repo, tag string) (string, error) {
	if r.disableHTTP || rp.web == "" {
		return "", nil
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()
	u, err := url.Parse(rp.web)
	if err != nil {
		return "", err
	}
	path := "/repos/" + strings.Trim(u.EscapedPath(), "/") + "/releases/tags/" + url.PathEscape(tag)
	var api string
	switch rp.forge {
	case ForgeGitHub:
		api = r.githubBase() + path
		if u.Host != "github.com" {
			api = u.Scheme + "://" + u.Host + "/api/v3" + path // GitHub Enterprise
		}
	case ForgeGitea:
		api = u.Scheme + "://" + u.Host + "/api/v1" + path
	default:
		return "", nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api, nil)
	if err != nil {
		return "", err
	}
	resp, err := r.send(req, r.authorise)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("release lookup: HTTP status %d", resp.StatusCode)
	}
	var rel struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&rel); err != nil {
		return "", err
	}
	return strings.TrimSpace(strings.ReplaceAll(rel.Body, "\r\n", "\n")), nil
}

func (r *Resolver) githubBase() string {
	if r.githubAPI != "" {
		return strings.TrimRight(r.githubAPI, "/")
	}
	return defaultGitHubAPI
}

func (r *Resolver) authorise(req *http.Request) {
	r.setUserAgent(req)
	if r.AuthRequest != nil {
		r.AuthRequest(req)
	}
	if r.forgejoToken != "" && req.URL.Scheme == "https" && req.URL.Host == r.ForgejoHost {
		req.Header.Set("Authorization", "token "+r.forgejoToken)
	}
	if h, ok := r.credentials(req); ok {
		req.Header.Set("Authorization", "Bearer "+h.Token)
	}
	if r.GitHubToken == "" {
		return
	}
	if base, err := url.Parse(r.githubBase()); err == nil && req.URL.Host == base.Host && req.URL.Scheme == base.Scheme {
		req.Header.Set("Authorization", "Bearer "+r.GitHubToken)
	}
}
