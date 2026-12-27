// Package findachangelog finds the changelog for a release of a Go module,
// package or git repository. It tries the annotated tag, forge release notes,
// a changelog file at the tag, then a comparison or fallback link.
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

// Cache stores opaque changelog and go-import data between calls.
type Cache interface {
	// Get reports false when key is absent or older than ttl.
	Get(ctx context.Context, key string, ttl time.Duration) ([]byte, bool, error)
	Put(ctx context.Context, key string, payload []byte) error
}

// Resolver looks up changelogs. The zero value uses git and http.DefaultClient
// without caching. A Resolver can be shared by goroutines if its fields are
// not changed during use and its cache and callbacks are safe for concurrent use.
type Resolver struct {
	// Log defaults to slog.Default(). Cache failures are logged at debug level.
	Log *slog.Logger
	// Cache is optional. Cache failures do not prevent a lookup.
	Cache Cache
	// Timeout limits each network or git lookup stage. Zero defaults to 30s.
	// Use a context deadline to limit the entire lookup.
	Timeout time.Duration
	// ForgejoHost is an additional Forgejo or Gitea host, without a scheme.
	ForgejoHost string
	// HTTPClient makes go-import and release-notes requests. Nil uses http.DefaultClient.
	// Its CheckRedirect is replaced for release notes to protect credentials.
	HTTPClient *http.Client
	// AuthRequest runs for each release-notes request, including redirects.
	// It must only add credentials for trusted origins.
	AuthRequest func(*http.Request)
	// GitHubToken is only sent to the GitHub API host.
	GitHubToken string
	// GitCommand builds git invocations, for example to supply credentials.
	// The default runs git from PATH with terminal prompts disabled.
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

// GoModule looks up the release at the raw git tag to (such as "v1.2.3").
// The optional from tag is used only for comparison links, not a release range.
// The fallback is the module version's pkg.go.dev page.
func (r *Resolver) GoModule(ctx context.Context, module, from, to string) (Result, error) {
	return r.byName(ctx, module, from, to, "https://pkg.go.dev/"+module+"@"+to)
}

// Repository looks up the tag to in a repository named by host and path
// ("codeberg.org/forgejo/forgejo"). The optional from tag is for comparison
// links only. The repository URL is the fallback.
func (r *Resolver) Repository(ctx context.Context, name, from, to string) (Result, error) {
	return r.byName(ctx, name, from, to, "https://"+name)
}

func (r *Resolver) byName(ctx context.Context, name, from, to, fallback string) (Result, error) {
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
	// FromTag is optional and used only for comparison links.
	FromTag string
	ToTag   string
	// Notes, when non-blank, bypasses all lookups.
	Notes string
}

// Release uses supplied notes or looks up the upstream tag. It falls back to
// a comparison link or, if unavailable, the release page.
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

// RepoRef locates a package's source repository.
type RepoRef struct {
	// URL is the git remote, for example "git+https://github.com/facebook/react.git".
	URL string
	// Dir is the optional package subdirectory, searched before the root.
	Dir string
	// Name enables probing for monorepo tags such as "@scope/pkg@1.2.3".
	Name string
	// FallbackURL defaults to the normalized repository URL.
	FallbackURL string
}

// Package looks up a bare version ("1.2.3"), as used by npm. It probes for
// v-prefixed, bare and package-specific tags, in that order. The optional
// from version is used only to construct a comparison link.
func (r *Resolver) Package(ctx context.Context, ref RepoRef, from, to string) (Result, error) {
	remote := normaliseRepoURL(ref.URL)
	fallback := ref.FallbackURL
	if fallback == "" {
		fallback = remote
	}
	link := Result{Source: SourceFallback, URL: fallback}
	rp := r.repoFromURL(remote)
	if rp == nil || ctx.Err() != nil {
		return link, ctx.Err()
	}
	rp.dir, rp.pkg = ref.Dir, ref.Name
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
	if rp.web != "" && isVersionTag(toTag) {
		fromTag, probeErr = r.pickTag(ctx, rp, from)
	}
	result, err := r.resolve(ctx, rp, remote+"#"+ref.Dir, fromTag, toTag, fallback)
	return result, errors.Join(probeErr, err)
}
