// Package findachangelog finds the changelog for a release of a Go module,
// package, container image or git repository. It tries the annotated tag, forge
// release notes, a changelog file at the tag, then a comparison or fallback link.
//
// Lookups take the version being updated from, which can be empty, and the version
// to look up. The former is used for comparison links and Resolver.MaxReleases.
//
// Lookups return the best available Result even if an operation fails. A missing
// changelog is not an error. The git executable is needed for tags and files;
// release notes can still be fetched over HTTP when git fails.
package findachangelog

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os/exec"
	"strings"
	"time"
)

// Cache stores opaque data between calls.
type Cache interface {
	// Get reports false when key is absent or older than ttl.
	Get(ctx context.Context, key string, ttl time.Duration) ([]byte, bool, error)
	Put(ctx context.Context, key string, payload []byte) error
}

// Resolver looks up changelogs. The zero value uses git and http.DefaultClient
// without caching. A Resolver can be shared by goroutines if its fields are
// not changed during use and its cache and callbacks are safe for concurrent use.
type Resolver struct {
	// Log defaults to slog.Default().
	Log *slog.Logger
	// Cache is optional. Its failures are only logged, at debug level.
	Cache Cache
	// Timeout limits each network or git lookup stage. Zero defaults to 30s.
	// Use a context deadline to limit the entire lookup.
	Timeout time.Duration
	// MaxReleases above 1 adds the releases between the two versions, newest
	// first, up to this many in total. They are fetched in parallel, so Cache
	// and callbacks must allow concurrent use.
	MaxReleases int
	// Hosts are trusted servers. Only New validates them.
	Hosts []Host
	// ForgejoHost is an additional Forgejo or Gitea host, without a scheme.
	ForgejoHost string
	// HTTPClient defaults to http.DefaultClient. Its CheckRedirect is replaced
	// for requests that can carry credentials.
	HTTPClient *http.Client
	// AuthRequest runs for each release-notes request, including redirects.
	// It must only add credentials for trusted origins.
	AuthRequest func(*http.Request)
	// GitHubToken is only sent to the GitHub API.
	GitHubToken string
	// GitCommand builds every git invocation. The default runs git from PATH
	// without prompting and authenticates to Hosts.
	GitCommand func(ctx context.Context, args ...string) *exec.Cmd

	disableHTTP  bool
	userAgent    string
	forgejoToken string
	githubAPI    string
	pinned       *repo // local repository for tests
}

func (r *Resolver) httpClient() *http.Client {
	if r.HTTPClient != nil {
		return r.HTTPClient
	}
	return http.DefaultClient
}

func (r *Resolver) setUserAgent(req *http.Request) {
	if r.userAgent != "" {
		req.Header.Set("User-Agent", r.userAgent)
	}
}

func (r *Resolver) withTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return context.WithTimeout(ctx, timeout)
}

// GoModule is Package for the Go ecosystem.
func (r *Resolver) GoModule(ctx context.Context, module, from, to string, opts ...LookupOption) (Result, error) {
	return r.Package(ctx, Go, module, from, to, opts...)
}

// NPMPackage is Package for the NPM ecosystem.
func (r *Resolver) NPMPackage(ctx context.Context, name, from, to string, opts ...LookupOption) (Result, error) {
	return r.Package(ctx, NPM, name, from, to, opts...)
}

// PyPIPackage is Package for the PyPI ecosystem.
func (r *Resolver) PyPIPackage(ctx context.Context, name, from, to string, opts ...LookupOption) (Result, error) {
	return r.Package(ctx, PyPI, name, from, to, opts...)
}

// Crate is Package for the Cargo ecosystem, using crates.io.
func (r *Resolver) Crate(ctx context.Context, name, from, to string, opts ...LookupOption) (Result, error) {
	return r.Package(ctx, Cargo, name, from, to, opts...)
}

// Repository looks up a git tag in a repository named by host and path, such as
// "codeberg.org/forgejo/forgejo".
func (r *Resolver) Repository(ctx context.Context, name, from, to string) (Result, error) {
	fallback := "https://" + name
	rp, err := r.repoFor(ctx, name)
	if err != nil {
		return Result{Source: SourceFallback, URL: fallback}, err
	}
	return r.resolve(ctx, rp, name, from, to, fallback)
}

// Forge identifies the web and API conventions of a repository host.
type Forge string

const (
	ForgeGitHub Forge = "github"
	ForgeGitLab Forge = "gitlab"
	ForgeGitea  Forge = "gitea" // Includes Forgejo.
)

// Upstream identifies a release whose repository and tags are already known.
type Upstream struct {
	// Web is the repository's HTTPS URL, used for both git and links.
	Web   string
	Forge Forge
	// FromTag is optional.
	FromTag string
	ToTag   string
	// Notes, when non-blank, bypasses all lookups.
	Notes string
}

// Release looks up a tag in a known repository, or uses the supplied notes. The
// fallback is the release page.
func (r *Resolver) Release(ctx context.Context, up Upstream) (Result, error) {
	rp := &repo{git: up.Web, web: strings.TrimRight(up.Web, "/"), forge: up.Forge}
	if notes := strings.TrimSpace(up.Notes); notes != "" {
		return Result{Source: SourceRelease, Content: notes, URL: rp.releasePage(up.ToTag)}, ctx.Err()
	}
	if r.pinned != nil {
		rp = r.pinned
	}
	return r.resolve(ctx, rp, strings.TrimPrefix(rp.web, "https://"), up.FromTag, up.ToTag, rp.releasePage(up.ToTag))
}

// lookup finds the git tags for two versions, then resolves the changelog.
func (r *Resolver) lookup(ctx context.Context, rp *repo, name, from, to, fallback string) (Result, error) {
	link := Result{Source: SourceFallback, URL: fallback}
	if rp == nil || ctx.Err() != nil {
		return link, ctx.Err()
	}
	toTag, err := r.pickTag(ctx, rp, to)
	if err != nil {
		// Without a successful probe, only use tags confirmed by the forge.
		for _, tag := range rp.tags(to) {
			if r.disableHTTP || ctx.Err() != nil {
				break
			}
			notes, lookupErr := r.releaseNotes(ctx, rp, tag)
			if lookupErr != nil {
				return link, errors.Join(err, lookupErr)
			}
			if informative(notes, rp, tag) {
				return Result{Content: notes, Source: SourceRelease, URL: rp.releasePage(tag)}, err
			}
		}
		return link, err
	}
	if toTag == "" {
		return link, nil
	}
	var fromTag string
	var probeErr error
	if rp.web != "" && rp.comparable(toTag) || r.MaxReleases > 1 {
		fromTag, probeErr = r.pickTag(ctx, rp, from)
	}
	result, err := r.resolve(ctx, rp, name, fromTag, toTag, fallback)
	return result, errors.Join(probeErr, err)
}
