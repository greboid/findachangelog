package findachangelog

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

type repo struct {
	git   string
	web   string // empty if the forge's URL scheme is unknown
	forge Forge
	dir   string
	pkg   string

	// likelyDirs are guesses to check for a changelog after dir.
	likelyDirs []string

	// Set for images, crates and tag rewrites, whose git tags need not be semantic versions.
	candidates func(ver string) []string
	version    string // as written in the changelog
}

// Major-version suffixes and subdirectory modules collapse to the repo root;
// unknown hosts fall back to go-import metadata, else nil.
func (r *Resolver) repoFor(ctx context.Context, module string) (*repo, error) {
	if r.pinned != nil {
		return r.pinned, nil
	}
	host, path, hasPath := strings.Cut(module, "/")
	if !hasPath {
		// A bare domain, such as tailscale.com, can be a module path.
		if !strings.Contains(host, ".") || r.disableHTTP || host == r.ForgejoHost {
			return nil, nil
		}
		return r.vanityRepo(ctx, module)
	}
	if path == "" || host == "" {
		return nil, nil
	}
	if rp := r.classifyRepo(host, path); rp != nil || r.disableHTTP || host == r.ForgejoHost {
		return rp, nil
	}
	return r.vanityRepo(ctx, module)
}

var (
	metaTag  = regexp.MustCompile(`(?is)<meta\s[^>]*>`)
	metaAttr = regexp.MustCompile(`(?is)\b(name|content)\s*=\s*("[^"]*"|'[^']*')`)
)

func (r *Resolver) vanityRepo(ctx context.Context, module string) (*repo, error) {
	key := "findachangelog:v2:goimport:" + module
	var root string
	if !r.cacheGet(ctx, key, &root) {
		var err error
		root, err = r.fetchGoImport(ctx, module)
		if err != nil {
			return nil, fmt.Errorf("go-import: %w", err)
		}
		// Cache confirmed misses, never transport or server failures.
		r.cachePut(ctx, key, root)
	}
	norm := normaliseRepoURL(root)
	if norm == "" {
		return nil, nil
	}
	if rp := r.repoFromURL(norm); rp != nil {
		return rp, nil
	}
	// Unknown forge: git fetch still works, but no web link is offered.
	return &repo{git: norm}, nil
}

func (r *Resolver) fetchGoImport(ctx context.Context, module string) (string, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+module+"?go-get=1", nil)
	if err != nil {
		return "", err
	}
	r.setUserAgent(req)
	resp, err := r.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return parseGoImport(string(body), module), nil
}

// The longest matching git prefix wins, as the go command picks it.
func parseGoImport(page, module string) string {
	best, bestLen := "", -1
	for _, tag := range metaTag.FindAllString(page, -1) {
		var name, content string
		for _, m := range metaAttr.FindAllStringSubmatch(tag, -1) {
			v := m[2][1 : len(m[2])-1]
			switch strings.ToLower(m[1]) {
			case "name":
				name = v
			case "content":
				content = v
			}
		}
		if name != "go-import" {
			continue
		}
		f := strings.Fields(content)
		if len(f) != 3 || f[1] != "git" {
			continue
		}
		if (module == f[0] || strings.HasPrefix(module, f[0]+"/")) && len(f[0]) > bestLen {
			best, bestLen = f[2], len(f[0])
		}
	}
	return best
}

// cutGopkgMajor splits a gopkg.in path element's .vN major suffix
// ("yaml.v3" → "yaml").
func cutGopkgMajor(elem string) (base string, ok bool) {
	i := strings.LastIndex(elem, ".v")
	if i <= 0 || i+2 == len(elem) {
		return "", false
	}
	for _, c := range elem[i+2:] {
		if c < '0' || c > '9' {
			return "", false
		}
	}
	return elem[:i], true
}

func (r *Resolver) classifyRepo(host, path string) *repo {
	if host == r.ForgejoHost {
		if strings.Count(path, "/") != 1 {
			return nil
		}
		git := "https://" + host + "/" + path
		return &repo{git: git, web: git, forge: ForgeGitea}
	}
	h, configured := r.host(host)
	if configured && h.Forge != "" {
		return hostRepo(h, path)
	}
	switch host {
	case "gopkg.in":
		// gopkg.in/user/pkg.vN mirrors github.com/user/pkg; the userless
		// form gopkg.in/pkg.vN mirrors github.com/go-pkg/pkg.
		elems := strings.Split(path, "/")
		base, ok := cutGopkgMajor(elems[len(elems)-1])
		if !ok {
			return nil
		}
		elems[len(elems)-1] = base
		var gh string
		if len(elems) == 1 {
			gh = "github.com/go-" + base + "/" + base
		} else if len(elems) == 2 {
			gh = "github.com/" + elems[0] + "/" + base
		} else {
			return nil
		}
		return &repo{git: "https://" + gh, web: "https://" + gh, forge: ForgeGitHub}
	case "github.com", "gitlab.com", "codeberg.org", "bitbucket.org", "git.sr.ht":
		elems := strings.Split(path, "/")
		if len(elems) < 2 {
			return nil
		}
		// Subdirectory modules and /vN majors live in the first two path
		// elements; sourcehut repos carry a literal ~user element.
		git := "https://" + host + "/" + elems[0] + "/" + elems[1]
		switch host {
		case "github.com":
			return &repo{git: git, web: git, forge: ForgeGitHub}
		case "gitlab.com":
			return &repo{git: git, web: git, forge: ForgeGitLab}
		case "codeberg.org":
			return &repo{git: git, web: git, forge: ForgeGitea}
		default:
			// bitbucket.org, git.sr.ht: anonymous git fetch works, but their
			// compare-URL schemes differ, so no web link is offered.
			return &repo{git: git}
		}
	case "golang.org":
		// golang.org/x/<name>[/sub] resolves to github.com/golang/<name>.
		elems := strings.Split(path, "/")
		if elems[0] != "x" || len(elems) < 2 {
			return nil
		}
		gh := "github.com/golang/" + elems[1]
		return &repo{git: "https://" + gh, web: "https://" + gh, forge: ForgeGitHub}
	}
	if configured {
		return hostRepo(h, path)
	}
	return nil
}
