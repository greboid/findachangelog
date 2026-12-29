package findachangelog

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func TestTagRewrite(t *testing.T) {
	for _, tc := range []struct {
		rewrite []LookupOption
		tag     string
		want    []string
	}{
		{nil, "v1.2.3", []string{"v1.2.3", "1.2.3", "release-1.2.3"}},
		{nil, "1.2.3-rc.1-alpine3.20", []string{"v1.2.3-rc.1-alpine3.20", "1.2.3-rc.1-alpine3.20", "v1.2.3-rc.1", "1.2.3-rc.1", "release-1.2.3-rc.1"}},
		{nil, "latest", []string{"vlatest", "latest"}},
		{[]LookupOption{WithTagRewrite(`^(\d+)\.(\d+)`, "REL_${1}_${2}")}, "17.2-alpine", []string{"REL_17_2"}},
		{[]LookupOption{WithTagRewrite(`^(\d+)\.(\d+)`, "REL_${1}_${2}")}, "17-alpine", nil},
		{[]LookupOption{WithTagRewrite(`^(.+)-ls\d+$`, "v$1")}, "4.0.10.2544-ls259", []string{"v4.0.10.2544"}},
	} {
		o, err := newLookupOptions(tc.rewrite)
		if err != nil {
			t.Fatal(err)
		}
		tags := o.tags
		if tags == nil {
			tags = imageTags
		}
		if got := tags(tc.tag); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %q; want %q", tc.tag, got, tc.want)
		}
	}
}

func TestImageInvalid(t *testing.T) {
	r := &Resolver{HTTPClient: notFoundClient, GitCommand: missingGit}
	for _, tc := range []struct {
		image string
		opts  []LookupOption
		tag   string
	}{
		{"", nil, "1.0.0"},
		{"nginx:1.27", nil, "1.0.0"},
		{"nginx", nil, ""},
		{"nginx", nil, "../x"},
		{"nginx", []LookupOption{nil}, "1.0.0"},
		{"nginx", []LookupOption{WithTagRewrite("(", "")}, "1.0.0"},
		{"nginx", []LookupOption{WithTagRewrite("(", "x")}, "1.0.0"},
	} {
		if got, err := r.Image(t.Context(), tc.image, "", tc.tag, tc.opts...); err == nil {
			t.Errorf("%q %q = %+v; want an error", tc.image, tc.tag, got)
		}
	}
}

func TestImage(t *testing.T) {
	const web = "https://github.com/o/r"
	dir := newUpstream(t)
	for _, tag := range []string{"REL_1_1", "REL_1_2"} {
		git(t, dir, "tag", tag, "v1.2.0")
	}
	pages := map[string]string{
		// Labels name the application; annotations name the packaging.
		"https://ghcr.io/v2/o/app/manifests/1.2.0-alpine": `{"manifests":[
			{"digest":"sha256:arm","platform":{"os":"linux","architecture":"arm64"}},
			{"digest":"sha256:amd","platform":{"os":"linux","architecture":"amd64"},"annotations":{"org.opencontainers.image.source":"https://github.com/o/packaging"}}]}`,
		"https://ghcr.io/v2/o/app/manifests/sha256:amd": `{"config":{"digest":"sha256:cfg"}}`,
		"https://ghcr.io/v2/o/app/blobs/sha256:cfg":     `{"config":{"Labels":{"org.opencontainers.image.source":"https://github.com/o/r.git#abc:1"}}}`,
		// A floating tag.
		"https://registry-1.docker.io/v2/library/db/manifests/1-alpine": `{"annotations":{"org.opencontainers.image.version":"1.2.0-alpine3.25"}}`,
		// Version inherited from a base image.
		"https://registry-1.docker.io/v2/library/based/manifests/latest":  `{"config":{"digest":"sha256:base"}}`,
		"https://registry-1.docker.io/v2/library/based/blobs/sha256:base": `{"config":{"Labels":{"org.opencontainers.image.version":"1.2.0"}}}`,
	}
	registryCalls := 0
	newResolver := func() *Resolver {
		return &Resolver{
			HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				reply := func(status int, body string) (*http.Response, error) {
					return &http.Response{StatusCode: status, Header: http.Header{
						"Www-Authenticate": {`Bearer realm="https://auth.example/token",service="reg"`},
					}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
				}
				if req.URL.Host == "api.github.com" {
					return reply(http.StatusNotFound, "")
				}
				registryCalls++
				if req.URL.Host == "auth.example" {
					if !strings.HasPrefix(req.URL.Query().Get("scope"), "repository:") {
						return reply(http.StatusBadRequest, "")
					}
					return reply(http.StatusOK, `{"token":"anon"}`)
				}
				if req.Header.Get("Authorization") != "Bearer anon" {
					return reply(http.StatusUnauthorized, "")
				}
				if strings.Contains(req.URL.Path, "/broken/") {
					return reply(http.StatusServiceUnavailable, "")
				}
				if body, ok := pages[req.URL.String()]; ok {
					return reply(http.StatusOK, body)
				}
				return reply(http.StatusNotFound, "")
			})},
			GitCommand: func(ctx context.Context, args ...string) *exec.Cmd {
				for i, arg := range args {
					if arg == web {
						args[i] = dir
					}
				}
				return defaultGitCommand(ctx, args...)
			},
		}
	}
	rewrite := WithTagRewrite(`^(\d+)\.(\d+)`, "REL_${1}_${2}")
	const entry = "## v1.2.0\n\n- added feature A\n- fixed bug B"
	for _, tc := range []struct {
		name     string
		image    string
		opts     []LookupOption
		from, to string
		want     Result
		registry bool
		wantErr  bool
	}{
		{"label source", "ghcr.io/o/app", nil, "1.1.0-alpine", "1.2.0-alpine",
			Result{entry, web + "/blob/v1.2.0/CHANGELOG.md", SourceFile}, true, false},
		{"repo and full version", "o/app", []LookupOption{WithRepo(web)}, "1.1.0", "1.2.0",
			Result{entry, web + "/blob/v1.2.0/CHANGELOG.md", SourceFile}, false, false},
		{"rewrite", "db", []LookupOption{WithRepo(web), rewrite}, "1.1.0-alpine", "1.2.0-alpine",
			Result{entry, web + "/blob/REL_1_2/CHANGELOG.md", SourceFile}, false, false},
		{"floating rewrite", "db", []LookupOption{WithRepo(web), rewrite}, "", "1-alpine",
			Result{entry, web + "/blob/REL_1_2/CHANGELOG.md", SourceFile}, true, false},
		{"fallback URL", "db", []LookupOption{WithRepo(web), WithFallbackURL("https://db.example/news")}, "9.0.0", "9.1.0",
			Result{"", "https://db.example/news", SourceFallback}, false, false},
		{"unknown source", "db", nil, "", "3.0.0",
			Result{"", "https://hub.docker.com/_/db", SourceFallback}, true, false},
		{"inherited version", "based", []LookupOption{WithRepo(web)}, "", "latest",
			Result{"", web, SourceFallback}, true, false},
		{"registry failure", "o/broken", nil, "", "1.2.0",
			Result{"", "https://hub.docker.com/r/o/broken", SourceFallback}, true, true},
	} {
		registryCalls = 0
		got, err := newResolver().Image(t.Context(), tc.image, tc.from, tc.to, tc.opts...)
		if got != tc.want || (err != nil) != tc.wantErr || (registryCalls > 0) != tc.registry {
			t.Errorf("%s = %+v, %v, %d registry calls; want %+v", tc.name, got, err, registryCalls, tc.want)
		}
	}

	writeFile(t, dir, "CHANGELOG.md", "## 5.0.0\n\n- root\n")
	if err := os.MkdirAll(dir+"/server", 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "server/CHANGELOG.md", "## 5.0.0\n\n- server\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c5")
	git(t, dir, "tag", "v5.0.0")
	if got, err := newResolver().Image(t.Context(), "db", "", "5.0.0", WithRepo(web), WithDir("server")); err != nil || got.Content != "## 5.0.0\n\n- server" {
		t.Fatalf("directory = %+v, %v", got, err)
	}

	r := newResolver()
	r.disableHTTP, r.GitCommand, registryCalls = true, missingGit, 0
	got, err := r.Image(t.Context(), "db", "", "1.2.0", WithRepo(web))
	if !errors.Is(err, os.ErrNotExist) || got.URL != web || registryCalls != 0 {
		t.Fatalf("without HTTP = %+v, %v", got, err)
	}
}
