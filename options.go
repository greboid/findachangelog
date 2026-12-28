package findachangelog

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// Option configures a Resolver created by New.
type Option func(*options)

type options struct {
	*Resolver
	httpTimeout *time.Duration
	proxy       string
	trustedCAs  [][]byte
}

// New builds a resolver. With no options it is equivalent to &Resolver{}.
// HTTP settings apply to the selected client regardless of option order.
func New(opts ...Option) (*Resolver, error) {
	o := options{Resolver: &Resolver{}}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("findachangelog: nil option")
		}
		opt(&o)
	}
	if o.Timeout < 0 || (o.httpTimeout != nil && *o.httpTimeout < 0) {
		return nil, errors.New("findachangelog: timeout must not be negative")
	}
	if o.MaxReleases < 0 {
		return nil, errors.New("findachangelog: maximum releases must not be negative")
	}
	if o.ForgejoHost != "" || o.forgejoToken != "" {
		u, err := url.Parse("https://" + o.ForgejoHost)
		if err != nil || u.Hostname() == "" || u.Host != o.ForgejoHost {
			return nil, errors.New("findachangelog: expected a Forgejo host without scheme or path")
		}
	}
	seen := map[string]bool{}
	for _, h := range o.Hosts {
		if err := h.validate(); err != nil {
			return nil, fmt.Errorf("findachangelog: %w", err)
		}
		if seen[h.Name] {
			return nil, fmt.Errorf("findachangelog: host %s is configured twice", h.Name)
		}
		seen[h.Name] = true
	}
	if strings.ContainsAny(o.userAgent, "\r\n") {
		return nil, errors.New("findachangelog: invalid user agent")
	}
	if err := o.configureHTTP(); err != nil {
		return nil, fmt.Errorf("findachangelog: %w", err)
	}
	return o.Resolver, nil
}

// WithGitHubToken authenticates release lookups on the GitHub API.
func WithGitHubToken(token string) Option {
	return func(o *options) { o.GitHubToken = token }
}

// WithHost adds a trusted server. This option can be repeated.
func WithHost(host Host) Option {
	return func(o *options) { o.Hosts = append(o.Hosts, host) }
}

// WithForgejo recognises a Forgejo or Gitea host, optionally including a port.
// The optional token is only used for release notes; WithHost covers the rest.
func WithForgejo(host, token string) Option {
	return func(o *options) { o.ForgejoHost, o.forgejoToken = host, token }
}

// WithAuthRequest sets the release-request hook. It runs before built-in
// credentials are applied and must check the request origin on every call.
func WithAuthRequest(auth func(*http.Request)) Option {
	return func(o *options) { o.AuthRequest = auth }
}

// WithUserAgent sets the User-Agent for release, registry and go-import requests.
func WithUserAgent(agent string) Option {
	return func(o *options) { o.userAgent = agent }
}

// WithHTTPTimeout sets the client timeout for each HTTP request, including
// redirects and reading the response. Zero leaves only the context deadline.
func WithHTTPTimeout(timeout time.Duration) Option {
	return func(o *options) { o.httpTimeout = &timeout }
}

// WithoutHTTP skips release APIs, registries and go-import discovery. Git may
// still use the network. Lookups that rely on a registry then need WithRepo.
func WithoutHTTP() Option {
	return func(o *options) { o.disableHTTP = true }
}

// WithHTTPClient replaces http.DefaultClient. New does not modify the client.
func WithHTTPClient(client *http.Client) Option {
	return func(o *options) { o.HTTPClient = client }
}

// WithProxy sets an HTTP, HTTPS, SOCKS5 or SOCKS5H proxy URL for HTTP lookups.
// An empty string keeps the client's proxy settings.
func WithProxy(proxyURL string) Option {
	return func(o *options) { o.proxy = proxyURL }
}

// WithTrustedCA adds PEM-encoded certificates to the HTTP client's trusted
// roots (the system roots by default). This option can be repeated.
func WithTrustedCA(pem []byte) Option {
	return func(o *options) { o.trustedCAs = append(o.trustedCAs, pem) }
}

// WithTimeout limits each lookup stage, including Git. Zero uses 30 seconds.
func WithTimeout(timeout time.Duration) Option {
	return func(o *options) { o.Timeout = timeout }
}

// WithMaxReleases sets Resolver.MaxReleases.
func WithMaxReleases(n int) Option {
	return func(o *options) { o.MaxReleases = n }
}

// WithCache stores successful lookups in cache.
func WithCache(cache Cache) Option {
	return func(o *options) { o.Cache = cache }
}

// WithLogger replaces slog.Default.
func WithLogger(log *slog.Logger) Option {
	return func(o *options) { o.Log = log }
}

// WithGitCommand replaces the command builder for all Git operations.
func WithGitCommand(command func(context.Context, ...string) *exec.Cmd) Option {
	return func(o *options) { o.GitCommand = command }
}

func (o *options) configureHTTP() error {
	if o.httpTimeout == nil && o.proxy == "" && len(o.trustedCAs) == 0 {
		return nil
	}
	client := *o.httpClient()
	o.HTTPClient = &client
	if o.httpTimeout != nil {
		client.Timeout = *o.httpTimeout
	}
	if o.proxy == "" && len(o.trustedCAs) == 0 {
		return nil
	}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	transport, ok := base.(*http.Transport)
	if !ok || transport == nil {
		return errors.New("proxy and trusted CA options require an *http.Transport")
	}
	tr := transport.Clone()
	client.Transport = tr
	if o.proxy != "" {
		u, err := url.Parse(o.proxy)
		if err != nil || u.Hostname() == "" {
			return errors.New("invalid proxy URL")
		}
		switch u.Scheme {
		case "http", "https", "socks5", "socks5h":
			tr.Proxy = http.ProxyURL(u)
		default:
			return errors.New("unsupported proxy scheme")
		}
	}
	if len(o.trustedCAs) == 0 {
		return nil
	}
	if tr.TLSClientConfig == nil {
		tr.TLSClientConfig = &tls.Config{}
	}
	// Transport.Clone copies the TLS config but shares its root pool.
	roots := tr.TLSClientConfig.RootCAs
	if roots != nil {
		roots = roots.Clone()
	} else {
		var err error
		roots, err = x509.SystemCertPool()
		if err != nil {
			return fmt.Errorf("load system roots: %w", err)
		}
	}
	for _, pem := range o.trustedCAs {
		if !roots.AppendCertsFromPEM(pem) {
			return errors.New("trusted CA contains no PEM certificates")
		}
	}
	tr.TLSClientConfig.RootCAs = roots
	return nil
}
