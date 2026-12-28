package findachangelog

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestHostValidation(t *testing.T) {
	for _, hosts := range [][]Host{
		{{}},
		{{Name: "https://git.example.org"}},
		{{Name: "git.example.org/x"}},
		{{Name: "git.example.org", Forge: "svn"}},
		{{Name: "git.example.org", Token: "a\nb"}},
		{{Name: "git.example.org", Registries: []Registry{{Ecosystem: Go, Path: "/"}}}},
		{{Name: "git.example.org", Registries: []Registry{{Ecosystem: NPM, Path: "https://other.example"}}}},
		{{Name: "git.example.org", Registries: []Registry{{Ecosystem: NPM, Path: "//other.example/x"}}}},
		{{Name: "git.example.org"}, {Name: "git.example.org"}},
	} {
		var opts []Option
		for _, h := range hosts {
			opts = append(opts, WithHost(h))
		}
		if _, err := New(opts...); err == nil {
			t.Errorf("%+v accepted", hosts)
		}
	}
	if _, err := New(WithHost(Host{Name: "git.example.org:3000", Forge: ForgeGitea}), WithHost(Host{Name: "docker.io", Token: "x"})); err != nil {
		t.Error(err)
	}
}

func TestHostRepositories(t *testing.T) {
	r := &Resolver{Hosts: []Host{
		{Name: "tea.example", Forge: ForgeGitea}, {Name: "lab.example", Forge: ForgeGitLab},
		{Name: "plain.example:8443"}, {Name: "github.com", Token: "x"},
	}}
	for remote, want := range map[string]repo{
		"https://tea.example/o/r/src/branch/main": {git: "https://tea.example/o/r", web: "https://tea.example/o/r", forge: ForgeGitea},
		"https://lab.example/g/sub/r/-/tree/main": {git: "https://lab.example/g/sub/r", web: "https://lab.example/g/sub/r", forge: ForgeGitLab},
		"https://plain.example:8443/r":            {git: "https://plain.example:8443/r"},
		"https://github.com/o/r":                  {git: "https://github.com/o/r", web: "https://github.com/o/r", forge: ForgeGitHub},
	} {
		got := r.repoFromURL(remote)
		if got == nil || got.git != want.git || got.web != want.web || got.forge != want.forge {
			t.Errorf("%s = %+v; want %+v", remote, got, want)
		}
	}
	if got := r.repoFromURL("https://other.example/o/r"); got != nil {
		t.Errorf("undeclared host = %+v", got)
	}
}

func TestHostGitCredentials(t *testing.T) {
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "existing")
	r := &Resolver{Hosts: []Host{{Name: "none.example"}, {Name: "git.example", Token: "sekrit"}}}
	for args, want := range map[string]string{
		"https://git.example/o/r":      "Authorization: Basic dG9rZW46c2Vrcml0",
		"https://git.example.evil/o/r": "",
		"https://sub.git.example/o/r":  "",
		"http://git.example/o/r":       "",
		"https://git.example:8443/o/r": "",
	} {
		got, _ := r.git(t.Context(), "config", "--get-urlmatch", "http.extraHeader", args)
		if got != want {
			t.Errorf("%s = %q; want %q", args, got, want)
		}
	}
	if got, err := r.git(t.Context(), "config", "user.name"); err != nil || got != "existing" {
		t.Errorf("existing config = %q, %v", got, err)
	}
}

func TestHostRequests(t *testing.T) {
	var seen []string
	reply := func(req *http.Request, status int, body string, header http.Header) *http.Response {
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: req}
	}
	const basic = "Basic Ym90OnNla3JpdA=="
	r, err := New(WithHost(Host{
		Name: "git.example", Forge: ForgeGitea, Username: "bot", Token: "sekrit",
		Registries: []Registry{
			{Ecosystem: NPM, Path: "/npm/", Prefix: "@org/"},
			{Ecosystem: PyPI, Path: "/pypi"},
		},
	}), WithGitCommand(missingGit), WithHTTPClient(&http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		seen = append(seen, req.URL.String()+" "+req.Header.Get("Authorization"))
		switch req.URL.String() {
		case "https://git.example/npm/@org%2Fpkg":
			return reply(req, 200, `{"versions":{"1.0.0":{"repository":{"url":"https://git.example/o/old"}},"1.2.0":{"repository":{"url":"https://git.example/o/r"}}}}`, nil), nil
		case "https://git.example/npm/@org%2Fmoved":
			return reply(req, 302, "", http.Header{"Location": {"https://cdn.git.example/moved"}}), nil
		case "https://git.example/pypi/py/1.2.0/json":
			return reply(req, 200, `{"info":{"project_urls":{"Source":"https://git.example/o/r"}}}`, nil), nil
		case "https://git.example/api/v1/repos/o/r/releases/tags/v1.2.0":
			return reply(req, 200, `{"body":"Fixed a bug"}`, nil), nil
		case "https://git.example/v2/o/app/manifests/1.2.0":
			if req.Header.Get("Authorization") != "Bearer pull" {
				return reply(req, 401, "", http.Header{"Www-Authenticate": {`Bearer realm="https://auth.example/token",service="reg"`}}), nil
			}
			return reply(req, 200, `{"annotations":{"org.opencontainers.image.source":"https://git.example/o/r"}}`, nil), nil
		case "https://auth.example/token?scope=repository%3Ao%2Fapp%3Apull&service=reg":
			return reply(req, 200, `{"token":"pull"}`, nil), nil
		}
		return reply(req, 404, "", nil), nil
	})}))
	if err != nil {
		t.Fatal(err)
	}
	const notes = "https://git.example/api/v1/repos/o/r/releases/tags/v1.2.0 Bearer sekrit"
	for _, tc := range []struct {
		name   string
		lookup func() (Result, error)
		want   []string
		found  bool
	}{
		{"npm", func() (Result, error) {
			return r.Package(t.Context(), NPM, "@org/pkg", "", "1.2.0")
		}, []string{"https://git.example/npm/@org%2Fpkg Bearer sekrit", notes}, true},
		{"pypi", func() (Result, error) {
			return r.Package(t.Context(), PyPI, "py", "", "1.2.0")
		}, []string{"https://git.example/pypi/py/1.2.0/json " + basic, notes}, true},
		{"image", func() (Result, error) {
			return r.Image(t.Context(), "git.example/o/app", "", "1.2.0")
		}, []string{
			"https://git.example/v2/o/app/manifests/1.2.0 ",
			"https://auth.example/token?scope=repository%3Ao%2Fapp%3Apull&service=reg " + basic,
			"https://git.example/v2/o/app/manifests/1.2.0 Bearer pull", notes,
		}, true},
		// A missing private package must not be looked up publicly.
		{"private miss", func() (Result, error) {
			return r.Package(t.Context(), NPM, "@org/gone", "", "1.2.0")
		}, []string{"https://git.example/npm/@org%2Fgone Bearer sekrit"}, false},
		{"redirect", func() (Result, error) {
			return r.Package(t.Context(), NPM, "@org/moved", "", "1.2.0")
		}, []string{"https://git.example/npm/@org%2Fmoved Bearer sekrit", "https://cdn.git.example/moved "}, false},
		{"public", func() (Result, error) {
			return r.Package(t.Context(), NPM, "react", "", "1.2.0")
		}, []string{"https://registry.npmjs.org/react/1.2.0 "}, false},
	} {
		seen = nil
		got, _ := tc.lookup()
		if !slices.Equal(seen, tc.want) || (got.Content == "Fixed a bug") != tc.found {
			t.Errorf("%s = %+v\nrequests %q\nwant     %q", tc.name, got, seen, tc.want)
		}
	}
}

func TestGitHubEnterpriseAPI(t *testing.T) {
	var seen string
	r := &Resolver{GitHubToken: "public", Hosts: []Host{{Name: "ghe.example", Forge: ForgeGitHub, Token: "private"}},
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			seen = req.URL.String() + " " + req.Header.Get("Authorization")
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
		})}}
	_, err := r.releaseNotes(t.Context(), r.repoFromURL("https://ghe.example/o/r"), "v1.0.0")
	if want := "https://ghe.example/api/v3/repos/o/r/releases/tags/v1.0.0 Bearer private"; err != nil || seen != want {
		t.Fatalf("request = %q, %v; want %q", seen, err, want)
	}
}
