package findachangelog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Ecosystem identifies a package registry.
type Ecosystem string

const (
	Go    Ecosystem = "go"
	NPM   Ecosystem = "npm"
	PyPI  Ecosystem = "pypi"
	Cargo Ecosystem = "cargo"
)

// Package looks up a package by its registry name, such as "react". Versions are
// bare for NPM, PyPI and Cargo ("1.2.3") and raw git tags for Go ("v1.2.3").
//
// For NPM and PyPI without WithTagRewrite, it probes for v-prefixed, bare and
// package-specific tags such as "@scope/pkg@1.2.3", in that order. For Cargo, tags
// naming the crate, such as "pkg-v1.2.3", come first because crates often share a
// repository. The ecosystem and name can be empty if WithRepo is given.
func (r *Resolver) Package(ctx context.Context, eco Ecosystem, name, from, to string, opts ...LookupOption) (Result, error) {
	o, err := newLookupOptions(opts)
	if err != nil {
		return Result{}, err
	}
	switch eco {
	case Go, NPM, PyPI, Cargo:
	case "":
		if o.repo == "" {
			return Result{}, errors.New("findachangelog: package needs an ecosystem or a repository")
		}
	default:
		return Result{}, fmt.Errorf("findachangelog: unsupported ecosystem %q", eco)
	}
	if to == "" || name == "" && o.repo == "" {
		return Result{}, errors.New("findachangelog: package name and version are required")
	}

	remote, dir := normaliseRepoURL(o.repo), o.dir
	var changelog string
	if o.repo == "" && eco != Go && !r.disableHTTP {
		src, err := r.registrySource(ctx, eco, name, to)
		if err != nil {
			return Result{Source: SourceFallback, URL: cmp.Or(o.fallbackURL, r.packagePage(eco, name, to))},
				fmt.Errorf("%s registry: %w", eco, err)
		}
		dir = cmp.Or(dir, src.Dir)
		changelog = src.Changelog
		for _, raw := range src.URLs {
			if rp := r.repoFromURL(normaliseRepoURL(raw)); rp != nil {
				remote = rp.git
				break
			}
		}
	}
	fallback := cmp.Or(o.fallbackURL, changelog, r.packagePage(eco, name, to), remote)

	rp := r.repoFromURL(remote)
	if eco == Go {
		if o.repo == "" {
			if rp, err = r.repoFor(ctx, name); err != nil {
				return Result{Source: SourceFallback, URL: fallback}, err
			}
		}
		if o.tags == nil {
			if rp != nil && dir != "" {
				at := *rp
				at.dir = dir
				rp = &at
			}
			return r.resolve(ctx, rp, name+"#"+remote+"#"+dir, from, to, fallback)
		}
	}
	key := remote + "#" + dir
	if rp != nil {
		at := *rp
		rp = &at
		rp.dir, rp.pkg = dir, name
		if eco == Cargo {
			rp.version = to
			if name != "" {
				rp.candidates = func(ver string) []string { return crateTags(name, ver) }
				if dir == "" {
					rp.likelyDirs = []string{name, "crates/" + name}
					// Crates in one repository can share a tag.
					key += "#crate:" + name
				}
			}
		}
		if o.tags != nil {
			rp.candidates, rp.version = o.tags, to
		}
	}
	return r.lookup(ctx, rp, key, from, to, fallback)
}

func crateTags(name, ver string) []string {
	vers := []string{ver}
	// Tags often omit the build metadata.
	if bare, _, ok := strings.Cut(ver, "+"); ok {
		vers = append(vers, bare)
	}
	var tags []string
	for _, prefix := range []string{name + "-v", name + "-", name + "@", name + "/v", name + "/", "v", ""} {
		for _, v := range vers {
			tags = append(tags, prefix+v)
		}
	}
	return tags
}

// packagePage returns the public registry page, or "" if there is none.
func (r *Resolver) packagePage(eco Ecosystem, name, version string) string {
	if name == "" {
		return ""
	}
	if _, private := r.packageRegistry(eco, name); private {
		return ""
	}
	switch eco {
	case Go:
		return "https://pkg.go.dev/" + name + "@" + version
	case NPM:
		return "https://www.npmjs.com/package/" + name + "/v/" + url.PathEscape(version)
	case PyPI:
		return "https://pypi.org/project/" + url.PathEscape(name) + "/" + url.PathEscape(version) + "/"
	case Cargo:
		return "https://crates.io/crates/" + url.PathEscape(name) + "/" + url.PathEscape(version)
	}
	return ""
}

// registrySource holds candidate repository URLs, most reliable first.
type registrySource struct {
	URLs      []string
	Dir       string
	Changelog string // a page for people, not parsed
}

func (r *Resolver) registrySource(ctx context.Context, eco Ecosystem, name, version string) (registrySource, error) {
	base, private := r.packageRegistry(eco, name)
	key := "findachangelog:v2:registry:" + string(eco) + ":" + base + ":" + name + "@" + version
	var src registrySource
	if r.cacheGet(ctx, key, &src) {
		return src, nil
	}
	var api string
	parse := parseNPM
	switch {
	case eco == PyPI:
		api = cmp.Or(base, "https://pypi.org/pypi") + "/" + url.PathEscape(name) + "/" + url.PathEscape(version) + "/json"
		parse = parsePyPI
	case eco == Cargo:
		api = "https://crates.io/api/v1/crates/" + url.PathEscape(name) + "/" + url.PathEscape(version)
		parse = parseCrate
	case private:
		// Not every npm server can return a single version.
		api = base + "/" + url.PathEscape(name)
		parse = func(body []byte) (registrySource, error) { return parsePackument(body, version) }
	default:
		api = "https://registry.npmjs.org/" + url.PathEscape(name) + "/" + url.PathEscape(version)
	}
	body, err := r.fetchRegistry(ctx, eco, api)
	// A 404 is not cached: the version may have only just been published.
	if err != nil || body == nil {
		return src, err
	}
	src, err = parse(body)
	if err == nil {
		r.cachePut(ctx, key, src)
	}
	return src, err
}

// fetchRegistry returns nil without an error when the package is not found.
func (r *Resolver) fetchRegistry(ctx context.Context, eco Ecosystem, api string) ([]byte, error) {
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api, nil)
	if err != nil {
		return nil, err
	}
	resp, err := r.send(req, func(req *http.Request) {
		if eco == Cargo {
			// crates.io rejects Go's default user agent.
			req.Header.Set("User-Agent", "findachangelog")
		}
		r.setUserAgent(req)
		h, ok := r.credentials(req)
		if ok && eco == NPM {
			req.Header.Set("Authorization", "Bearer "+h.Token)
		} else if ok {
			req.Header.Set("Authorization", h.basicAuth())
		}
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 32<<20))
}

// parsePackument reads one version from the document for a whole package.
func parsePackument(body []byte, version string) (registrySource, error) {
	var doc struct {
		Versions map[string]json.RawMessage `json:"versions"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return registrySource{}, err
	}
	if v := doc.Versions[version]; v != nil {
		if src, err := parseNPM(v); err != nil || src.URLs[0] != "" {
			return src, err
		}
	}
	return parseNPM(body)
}

func parseNPM(body []byte) (registrySource, error) {
	var doc struct {
		Repository json.RawMessage `json:"repository"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return registrySource{}, err
	}
	// The repository is either an object or a plain URL; ignore anything else.
	var obj struct {
		URL       string `json:"url"`
		Directory string `json:"directory"`
	}
	if json.Unmarshal(doc.Repository, &obj) != nil {
		obj.Directory = ""
		_ = json.Unmarshal(doc.Repository, &obj.URL)
	}
	return registrySource{URLs: []string{obj.URL}, Dir: obj.Directory}, nil
}

// treeDir matches the directory in a link to part of a repository.
var treeDir = regexp.MustCompile(`^/[^/]+/.+?/(?:tree|src/branch)/[^/]+/(.+?)/?$`)

func parseCrate(body []byte) (registrySource, error) {
	var doc struct {
		Version struct {
			Repository string `json:"repository"`
			Homepage   string `json:"homepage"`
		} `json:"version"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return registrySource{}, err
	}
	src := registrySource{URLs: []string{doc.Version.Repository, doc.Version.Homepage}}
	if u, err := url.Parse(doc.Version.Repository); err == nil {
		if m := treeDir.FindStringSubmatch(u.Path); m != nil {
			src.Dir = m[1]
		}
	}
	return src, nil
}

// Labels are free text. These normally refer to the project's own repository;
// others, such as "Funding", may link elsewhere.
var pypiLabels = []string{
	"source", "repository", "sourcecode", "github", "code", "homepage",
	"changelog", "changes", "releasenotes", "issues", "issuetracker", "bugtracker", "tracker", "bugs",
}

var pypiChangelogLabels = []string{"changelog", "changes", "releasenotes", "whatsnew", "history", "news"}

func parsePyPI(body []byte) (registrySource, error) {
	var doc struct {
		Info struct {
			HomePage    string            `json:"home_page"`
			ProjectURLs map[string]string `json:"project_urls"`
		} `json:"info"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return registrySource{}, err
	}
	urls := map[string]string{"homepage": doc.Info.HomePage}
	for _, label := range slices.Sorted(maps.Keys(doc.Info.ProjectURLs)) {
		urls[strings.Join(wordRE.FindAllString(strings.ToLower(label), -1), "")] = doc.Info.ProjectURLs[label]
	}
	var src registrySource
	for _, label := range pypiLabels {
		if u := urls[label]; u != "" {
			src.URLs = append(src.URLs, u)
		}
	}
	for _, label := range pypiChangelogLabels {
		if u, err := url.Parse(urls[label]); err == nil && u.Host != "" && (u.Scheme == "https" || u.Scheme == "http") {
			src.Changelog = u.String()
			break
		}
	}
	return src, nil
}
