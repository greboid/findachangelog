package findachangelog

import (
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// Host is a trusted server for git repositories, packages or container images.
// Its token is only sent to that exact host, over HTTPS, and to the token
// service its image registry names.
type Host struct {
	// Name is the host without a scheme, optionally with a port.
	Name string
	// Forge enables release notes and web links. If empty, only git is used,
	// unless the host is a well-known one.
	Forge Forge
	// Username is only needed if the server checks it along with the token.
	Username string
	// Token authenticates git, release, package and image requests.
	Token string
	// Registries are the host's package registries. Images need no entry.
	Registries []Registry
}

// Registry is a package registry that replaces the public one.
type Registry struct {
	// Ecosystem is NPM or PyPI.
	Ecosystem Ecosystem
	// Path is the registry's path on the host, such as
	// "/api/packages/myorg/npm". A PyPI registry must provide the JSON API at
	// "<Path>/<name>/<version>/json".
	Path string
	// Prefix limits the registry to matching package names, such as "@myorg/".
	// The longest match is used. If empty, it serves the whole ecosystem.
	Prefix string
}

func (h Host) validate() error {
	u, err := url.Parse("https://" + h.Name)
	if err != nil || u.Hostname() == "" || u.Host != h.Name {
		return errors.New("expected a host without scheme or path")
	}
	switch h.Forge {
	case "", ForgeGitHub, ForgeGitLab, ForgeGitea:
	default:
		return fmt.Errorf("host %s: unknown forge %q", h.Name, h.Forge)
	}
	if strings.ContainsAny(h.Username+h.Token, "\r\n") || strings.Contains(h.Username, ":") {
		return fmt.Errorf("host %s: invalid credentials", h.Name)
	}
	for _, reg := range h.Registries {
		if reg.Ecosystem != NPM && reg.Ecosystem != PyPI {
			return fmt.Errorf("host %s: unsupported registry ecosystem %q", h.Name, reg.Ecosystem)
		}
		if u, err := url.Parse(reg.Path); err != nil || u.Host != "" || u.RawQuery != "" || u.Fragment != "" || reg.Path != "" && reg.Path[0] != '/' {
			return fmt.Errorf("host %s: invalid registry path", h.Name)
		}
	}
	return nil
}

func (h Host) basicAuth() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(cmp.Or(h.Username, "token")+":"+h.Token))
}

func (r *Resolver) host(name string) (Host, bool) {
	for _, h := range r.Hosts {
		if h.Name == name || name == dockerHub && (h.Name == "docker.io" || h.Name == "index.docker.io") {
			return h, true
		}
	}
	return Host{}, false
}

// credentials returns the host to authenticate req to, if any.
func (r *Resolver) credentials(req *http.Request) (Host, bool) {
	h, ok := r.host(req.URL.Host)
	return h, ok && h.Token != "" && req.URL.Scheme == "https"
}

// send applies prepare to req and to each redirect.
func (r *Resolver) send(req *http.Request, prepare func(*http.Request)) (*http.Response, error) {
	prepare(req)
	client := *r.httpClient()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		// net/http forwards credentials to subdomains and across schemes.
		req.Header = make(http.Header)
		prepare(req)
		return nil
	}
	return client.Do(req)
}

var majorSuffix = regexp.MustCompile(`/v\d+$`)

func hostRepo(h Host, path string) *repo {
	switch h.Forge {
	case ForgeGitHub, ForgeGitea:
		elems := strings.Split(path, "/")
		if len(elems) < 2 {
			return nil
		}
		path = elems[0] + "/" + elems[1]
	default:
		// GitLab groups nest, so the whole path is the repository.
		path, _, _ = strings.Cut(path, "/-/")
		path = majorSuffix.ReplaceAllString(path, "")
	}
	rp := &repo{git: "https://" + h.Name + "/" + strings.TrimSuffix(path, ".git"), forge: h.Forge}
	if h.Forge != "" {
		rp.web = rp.git
	}
	return rp
}

// authenticateGit passes host tokens in the environment because arguments are
// visible to other users.
func (r *Resolver) authenticateGit(cmd *exec.Cmd) {
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	first := n
	for _, h := range r.Hosts {
		if h.Token == "" {
			continue
		}
		cmd.Env = append(cmd.Env,
			fmt.Sprintf("GIT_CONFIG_KEY_%d=http.https://%s/.extraHeader", n, h.Name),
			fmt.Sprintf("GIT_CONFIG_VALUE_%d=Authorization: %s", n, h.basicAuth()))
		n++
	}
	if n > first {
		cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n))
	}
}

func (r *Resolver) packageRegistry(eco Ecosystem, name string) (base string, ok bool) {
	longest := -1
	for _, h := range r.Hosts {
		for _, reg := range h.Registries {
			if reg.Ecosystem == eco && strings.HasPrefix(name, reg.Prefix) && len(reg.Prefix) > longest {
				longest = len(reg.Prefix)
				base = "https://" + h.Name + strings.TrimRight(reg.Path, "/")
			}
		}
	}
	return base, longest >= 0
}
