package findachangelog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

var (
	imageHost = regexp.MustCompile(`^[a-zA-Z0-9.-]+(:\d+)?$`)
	imagePath = regexp.MustCompile(`^[a-z0-9]+([._-]+[a-z0-9]+)*(/[a-z0-9]+([._-]+[a-z0-9]+)*)*$`)
	imageTag  = regexp.MustCompile(`^\w[\w.-]{0,127}$`)

	imageNumber  = regexp.MustCompile(`^v?(\d+(?:\.\d+)*)`)
	imageVersion = regexp.MustCompile(`^v?(\d+(?:\.\d+)+(?:-?(?:rc|alpha|beta|preview|pre)[.-]?\d*\b)?)`)
	authParam    = regexp.MustCompile(`(\w+)="([^"]*)"`)
)

// Image looks up the application release in a container image, such as "postgres"
// or "ghcr.io/immich-app/immich-server". Versions are image tags.
//
// The repository defaults to the image's org.opencontainers.image.source, which
// may name a packaging repository: use WithRepo to correct it. Without
// WithTagRewrite, Image probes for the image tag and then its version without a
// variant suffix, both with and without a v prefix, then "release-1.2.3".
//
// The registry is contacted without WithRepo, or to resolve a floating tag such as
// "17-alpine". Access is anonymous unless its host is in Resolver.Hosts.
func (r *Resolver) Image(ctx context.Context, name, from, to string, opts ...LookupOption) (Result, error) {
	o, err := newLookupOptions(opts)
	if err != nil {
		return Result{}, err
	}
	host, path, err := parseImage(name)
	if err != nil {
		return Result{}, err
	}
	if !imageTag.MatchString(to) {
		return Result{}, fmt.Errorf("findachangelog: invalid image tag %q", to)
	}
	tags := o.tags
	page := "https://" + host + "/" + path
	if host == dockerHub {
		page = "https://hub.docker.com/r/" + path
		if official, ok := strings.CutPrefix(path, "library/"); ok {
			page = "https://hub.docker.com/_/" + official
		}
	}

	source, version := o.repo, to
	exact := strings.Count(cleanVersion(to), ".") >= 2
	if tags != nil {
		exact = len(tags(to)) > 0
	} else {
		tags = imageTags
	}
	var metaErr error
	if (source == "" || !exact) && !r.disableHTTP {
		var meta imageMeta
		meta, metaErr = r.imageMetadata(ctx, host, path, to)
		if metaErr != nil {
			metaErr = fmt.Errorf("image registry: %w", metaErr)
		}
		if source == "" {
			source = meta.Source
		}
		if !exact && refines(to, meta.Version) {
			version = meta.Version
		}
	}

	remote := normaliseRepoURL(source)
	fallback := o.fallbackURL
	if fallback == "" {
		fallback = remote
	}
	if fallback == "" {
		fallback = page
	}
	rp := r.repoFromURL(remote)
	if rp != nil {
		rp.dir = o.dir
		rp.candidates, rp.version = tags, cleanVersion(version)
	}
	result, err := r.lookup(ctx, rp, remote+"#image#"+o.dir, from, version, fallback)
	return result, errors.Join(metaErr, err)
}

// cleanVersion strips a v prefix and variant suffix: "v1.2.3-alpine" → "1.2.3".
// It returns "" unless there are at least two numbers.
func cleanVersion(tag string) string {
	if m := imageVersion.FindStringSubmatch(tag); m != nil {
		return m[1]
	}
	return ""
}

// refines reports whether version could be what the floating tag refers to.
func refines(tag, version string) bool {
	m := imageNumber.FindStringSubmatch(tag)
	if version == "" || m == nil {
		return version != ""
	}
	v := imageNumber.FindStringSubmatch(version)
	return v != nil && (v[1] == m[1] || strings.HasPrefix(v[1], m[1]+"."))
}

func imageTags(tag string) []string {
	raw := strings.TrimPrefix(tag, "v")
	out := []string{"v" + raw, raw}
	if v := cleanVersion(tag); v != "" {
		if v != raw {
			out = append(out, "v"+v, v)
		}
		out = append(out, "release-"+v)
	}
	return out
}

const dockerHub = "registry-1.docker.io"

func parseImage(name string) (host, path string, err error) {
	host, path, ok := strings.Cut(name, "/")
	if !ok || !strings.ContainsAny(host, ".:") && host != "localhost" {
		host, path = "docker.io", name
	}
	if host == "docker.io" || host == "index.docker.io" {
		host = dockerHub
		if !strings.Contains(path, "/") {
			path = "library/" + path
		}
	}
	if !imageHost.MatchString(host) || !imagePath.MatchString(path) {
		return "", "", fmt.Errorf("findachangelog: invalid image name %q: expected a name without a tag or digest", name)
	}
	return host, path, nil
}

type imageMeta struct{ Source, Version string }

const (
	ociSource  = "org.opencontainers.image.source"
	ociVersion = "org.opencontainers.image.version"
)

type platformManifest struct {
	Digest      string            `json:"digest"`
	Annotations map[string]string `json:"annotations"`
	Platform    struct {
		OS           string `json:"os"`
		Architecture string `json:"architecture"`
	} `json:"platform"`
}

type imageManifest struct {
	Annotations map[string]string `json:"annotations"`
	Config      struct {
		Digest string `json:"digest"`
	} `json:"config"`
	Manifests []platformManifest `json:"manifests"`
}

func (r *Resolver) imageMetadata(ctx context.Context, host, path, tag string) (imageMeta, error) {
	key := "findachangelog:v2:image:" + host + "/" + path + ":" + tag
	// Other tags move between releases, so are not cached.
	cacheable := strings.Count(cleanVersion(tag), ".") >= 2
	var meta imageMeta
	if cacheable && r.cacheGet(ctx, key, &meta) {
		return meta, nil
	}
	ctx, cancel := r.withTimeout(ctx)
	defer cancel()
	reg := &imageRegistry{r: r, host: host, base: "https://" + host + "/v2/" + path, path: path}

	var man imageManifest
	if found, err := reg.get(ctx, "/manifests/"+tag, &man); err != nil || !found {
		return meta, err
	}
	annotations := []map[string]string{man.Annotations}
	if len(man.Manifests) > 0 {
		i := slices.IndexFunc(man.Manifests, func(m platformManifest) bool {
			return m.Platform.OS == "linux" && m.Platform.Architecture == "amd64"
		})
		child := man.Manifests[max(i, 0)]
		man = imageManifest{}
		if _, err := reg.get(ctx, "/manifests/"+child.Digest, &man); err != nil {
			return meta, err
		}
		annotations = append(annotations, child.Annotations, man.Annotations)
	}
	var config struct {
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"config"`
	}
	if man.Config.Digest != "" {
		if _, err := reg.get(ctx, "/blobs/"+man.Config.Digest, &config); err != nil {
			return meta, err
		}
	}
	// Labels come from the application's Dockerfile, while Docker's official
	// images are annotated with their packaging repository.
	labels := config.Config.Labels
	meta.Source = labels[ociSource]
	for _, a := range annotations {
		if meta.Source == "" {
			meta.Source = a[ociSource]
		}
		if meta.Version == "" {
			meta.Version = a[ociVersion]
		}
	}
	// A version label without a source is probably inherited from a base image.
	if meta.Version == "" && labels[ociSource] != "" {
		meta.Version = labels[ociVersion]
	}
	if cacheable {
		r.cachePut(ctx, key, meta)
	}
	return meta, nil
}

type imageRegistry struct {
	r                *Resolver
	host, base, path string
	authorization    string
}

// get decodes a registry document, authenticating if asked to. It reports false
// if the document does not exist.
func (g *imageRegistry) get(ctx context.Context, doc string, out any) (bool, error) {
	resp, err := g.do(ctx, g.base+doc, g.host, g.authorization)
	if err != nil {
		return false, err
	}
	if resp.StatusCode == http.StatusUnauthorized && g.authorization == "" {
		challenge := resp.Header.Get("WWW-Authenticate")
		resp.Body.Close()
		if err := g.authenticate(ctx, challenge); err != nil {
			return false, err
		}
		if resp, err = g.do(ctx, g.base+doc, g.host, g.authorization); err != nil {
			return false, err
		}
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return false, nil
	}
	return true, decodeRegistry(resp, out)
}

// do sends authorization only to the given host, not to redirects elsewhere.
func (g *imageRegistry) do(ctx context.Context, target, host, authorization string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	return g.r.send(req, func(req *http.Request) {
		g.r.setUserAgent(req)
		req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, "+
			"application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json")
		if authorization != "" && req.URL.Scheme == "https" && req.URL.Host == host {
			req.Header.Set("Authorization", authorization)
		}
	})
}

func (g *imageRegistry) authenticate(ctx context.Context, challenge string) error {
	var basic string
	if h, ok := g.r.host(g.host); ok && h.Token != "" {
		basic = h.basicAuth()
	}
	if scheme, _, _ := strings.Cut(challenge, " "); strings.EqualFold(scheme, "Basic") && basic != "" {
		g.authorization = basic
		return nil
	}
	params := map[string]string{}
	for _, m := range authParam.FindAllStringSubmatch(challenge, -1) {
		params[strings.ToLower(m[1])] = m[2]
	}
	realm, err := url.Parse(params["realm"])
	if err != nil || realm.Scheme != "https" || realm.Host == "" {
		return errors.New("unsupported authentication")
	}
	query := realm.Query()
	if params["service"] != "" {
		query.Set("service", params["service"])
	}
	query.Set("scope", "repository:"+g.path+":pull")
	realm.RawQuery = query.Encode()
	resp, err := g.do(ctx, realm.String(), realm.Host, basic)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var body struct {
		Token       string `json:"token"`
		AccessToken string `json:"access_token"`
	}
	if err := decodeRegistry(resp, &body); err != nil {
		return fmt.Errorf("registry token: %w", err)
	}
	token := body.Token
	if token == "" {
		token = body.AccessToken
	}
	if token == "" {
		return errors.New("registry token: empty response")
	}
	g.authorization = "Bearer " + token
	return nil
}

func decodeRegistry(resp *http.Response, out any) error {
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(out)
}
