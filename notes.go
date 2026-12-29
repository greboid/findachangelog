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
	linkRE        = regexp.MustCompile(`\[[^\]]*\]\([^)]*\)|https?://\S+`)
	fullDiffRE    = regexp.MustCompile(`(?im)^\W*full changelog\W*https?://\S+\s*$`)
	// cargo-release's default message can name another crate in the repository.
	cargoReleaseRE = regexp.MustCompile(`(?im)^\s*chore: release (?:package )?\S+ version \S+\s*$`)
)

var fillerWords = []string{
	"a", "bump", "changelog", "chore", "new", "of", "release", "released", "releases",
	"releasing", "tag", "tagged", "tagging", "the", "to", "v", "version",
}

// pointerWords are used in sentences such as "See the changelog for details".
var pointerWords = []string{
	"all", "and", "are", "at", "available", "be", "can", "changes", "check", "complete",
	"detailed", "details", "for", "found", "full", "here", "in", "is", "list", "md",
	"more", "notes", "our", "please", "read", "refer", "rst", "see", "this", "view",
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
// anything beyond the package, repository and version names, filler words,
// GitHub's generated diff link and cargo-release's default message.
func informative(text string, rp *repo, tag string) bool {
	text = htmlCommentRE.ReplaceAllString(text, "")
	text = fullDiffRE.ReplaceAllString(text, "")
	text = cargoReleaseRE.ReplaceAllString(text, "")
	known := slices.Concat(fillerWords, words(tag), words(rp.pkg), words(rp.dir))
	if u, err := url.Parse(rp.git); err == nil {
		known = append(known, words(u.Path)...)
	}
	return slices.ContainsFunc(words(text), func(w string) bool {
		return !slices.Contains(known, w)
	})
}

// notesPointers returns the changelogs in the repository that notes link to, if
// notes contain nothing besides headings and links.
func notesPointers(notes string, rp *repo, tag string) []string {
	var rest []string
	for line := range strings.Lines(htmlCommentRE.ReplaceAllString(notes, "")) {
		if _, ok := headingLevel(line); !ok {
			rest = append(rest, linkRE.ReplaceAllString(line, ""))
		}
	}
	text := strings.Join(slices.DeleteFunc(words(strings.Join(rest, "")), func(w string) bool {
		return slices.Contains(pointerWords, w)
	}), " ")
	if informative(text, rp, tag) {
		return nil
	}
	return changelogPointers(rp.web, "", notes)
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
