package findachangelog

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// registryResolver serves pages by URL and redirects git from github.com/o/r to dir.
func registryResolver(dir string, pages map[string]string, requests *int) *Resolver {
	return &Resolver{
		HTTPClient: &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.URL.Host != "api.github.com" {
				*requests++
			}
			body, ok := pages[req.URL.String()]
			status := http.StatusOK
			if !ok {
				status = http.StatusNotFound
			} else if body == "" {
				status = http.StatusServiceUnavailable
			}
			return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})},
		GitCommand: func(ctx context.Context, args ...string) *exec.Cmd {
			for i, arg := range args {
				if arg == "https://github.com/o/r" {
					args[i] = dir
				}
			}
			return defaultGitCommand(ctx, args...)
		},
	}
}

func TestPackage(t *testing.T) {
	const file = "https://github.com/o/r/blob/v1.2.0/CHANGELOG.md"
	requests := 0
	r := registryResolver(newUpstream(t), map[string]string{
		"https://registry.npmjs.org/@scope%2Fpkg/1.2.0": `{"repository":{"url":"git+https://github.com/o/r.git","directory":"packages/pkg"}}`,
		"https://registry.npmjs.org/plain/1.2.0":        `{"repository":"https://github.com/o/r"}`,
		"https://registry.npmjs.org/norepo/1.2.0":       `{}`,
		"https://registry.npmjs.org/down/1.2.0":         "",
		"https://pypi.org/pypi/py/1.2.0/json": `{"info":{"home_page":null,"project_urls":{
			"Homepage":"https://py.example.com","Funding":"https://github.com/sponsors/o",
			"Source Code":"https://github.com/o/r/"}}}`,
		"https://pypi.org/pypi/tracked/1.2.0/json": `{"info":{"project_urls":{"Issue Tracker":"https://github.com/o/r/issues"}}}`,
		"https://pypi.org/pypi/funded/1.2.0/json":  `{"info":{"project_urls":{"Funding":"https://github.com/sponsors/o"}}}`,
	}, &requests)
	r.Cache = memCache{}
	for _, tc := range []struct {
		eco     Ecosystem
		name    string
		source  Source
		url     string
		wantErr bool
	}{
		{NPM, "@scope/pkg", SourceFile, file, false},
		{NPM, "plain", SourceFile, file, false},
		{NPM, "norepo", SourceFallback, "https://www.npmjs.com/package/norepo/v/1.2.0", false},
		{NPM, "missing", SourceFallback, "https://www.npmjs.com/package/missing/v/1.2.0", false},
		{NPM, "down", SourceFallback, "https://www.npmjs.com/package/down/v/1.2.0", true},
		{PyPI, "py", SourceFile, file, false},
		{PyPI, "tracked", SourceFile, file, false},
		{PyPI, "funded", SourceFallback, "https://pypi.org/project/funded/1.2.0/", false},
		{"gem", "x", "", "", true},
		{NPM, "", "", "", true},
	} {
		got, err := r.Package(t.Context(), tc.eco, tc.name, "1.1.0", "1.2.0")
		if (err != nil) != tc.wantErr || got.Source != tc.source || got.URL != tc.url {
			t.Errorf("%s %s = %+v, %v", tc.eco, tc.name, got, err)
		}
	}

	before := requests
	if got, err := r.Package(t.Context(), PyPI, "py", "1.1.0", "1.2.0"); err != nil || got.Source != SourceFile || requests != before {
		t.Fatalf("cached = %+v, %v after %d extra requests", got, err, requests-before)
	}
	got, err := r.Package(t.Context(), Go, "github.com/o/r", "v1.1.0", "v1.2.0")
	if err != nil || got.Source != SourceFile || got.URL != file {
		t.Fatalf("go = %+v, %v", got, err)
	}
	for name, lookup := range map[string]func(context.Context, string, string, string, ...LookupOption) (Result, error){
		"plain": r.NPMPackage, "py": r.PyPIPackage,
	} {
		if got, err := lookup(t.Context(), name, "1.1.0", "1.2.0"); err != nil || got.Source != SourceFile || got.URL != file {
			t.Fatalf("%s shorthand = %+v, %v", name, got, err)
		}
	}
	got, err = r.GoModule(t.Context(), "x.example/y", "v1.1.0", "v1.2.0", WithRepo("https://github.com/o/r"))
	if err != nil || got.URL != file {
		t.Fatalf("module with repo = %+v, %v", got, err)
	}
	r.disableHTTP = true
	got, err = r.Package(t.Context(), NPM, "plain", "1.1.0", "1.2.0")
	if err != nil || got.Source != SourceFallback || requests != before {
		t.Fatalf("without HTTP = %+v, %v", got, err)
	}
}

func TestParsePyPIPrefersSource(t *testing.T) {
	src, err := parsePyPI([]byte(`{"info":{"home_page":"https://github.com/o/home","project_urls":{
		"Bug Tracker":"https://github.com/o/r/issues","Source":"https://github.com/o/r"}}}`))
	want := "https://github.com/o/r https://github.com/o/home https://github.com/o/r/issues"
	if got := strings.Join(src.URLs, " "); err != nil || got != want {
		t.Fatalf("urls = %q, %v; want %q", got, err, want)
	}
}

func TestCrate(t *testing.T) {
	const web = "https://github.com/o/r"
	dir := newUpstream(t)
	for _, sub := range []string{"mac", "crates/util", "odd/place"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, dir, sub+"/CHANGELOG.md", "## 1.3.0+lib-4\n\n- bundled lib\n\n## 1.2.0\n\n- "+sub+" entry\n")
	}
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "crates")
	// v1.2.0 belongs to another crate.
	for _, tag := range []string{"mac-1.1.0", "mac-1.2.0", "mac-v1.3.0+lib-4", "util-v1.2.0", "placed-v1.2.0", "v5.0.0"} {
		git(t, dir, "tag", tag)
	}
	const api = "https://crates.io/api/v1/crates/"
	page := func(repo string) string { return `{"version":{"homepage":null,"repository":"` + repo + `"}}` }
	requests := 0
	r := registryResolver(dir, map[string]string{
		api + "mac/1.2.0":        page(web),
		api + "mac/1.2.0+spec-9": page(web),
		api + "mac/1.3.0+lib-4":  page(web),
		api + "mac/5.0.0":        page(web),
		api + "util/1.2.0":       page(web + ".git"),
		api + "placed/1.2.0":     page(web + "/tree/main/odd/place"),
		api + "home/1.2.0":       `{"version":{"homepage":"` + web + `","repository":null}}`,
		api + "norepo/1.2.0":     `{"version":{"homepage":null,"repository":null}}`,
		api + "down/1.2.0":       "",
	}, &requests)
	r.Cache = memCache{}
	next := r.HTTPClient.Transport
	r.HTTPClient.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "crates.io" && req.Header.Get("User-Agent") != "findachangelog" {
			t.Errorf("user agent = %q", req.Header.Get("User-Agent"))
		}
		return next.RoundTrip(req)
	})
	for _, tc := range []struct {
		name, to string
		want     Result
		wantErr  bool
	}{
		{"mac", "1.2.0", Result{"## 1.2.0\n\n- mac entry", web + "/blob/mac-1.2.0/mac/CHANGELOG.md", SourceFile}, false},
		{"mac", "1.2.0+spec-9", Result{"## 1.2.0\n\n- mac entry", web + "/blob/mac-1.2.0/mac/CHANGELOG.md", SourceFile}, false},
		{"mac", "1.3.0+lib-4", Result{"## 1.3.0+lib-4\n\n- bundled lib", web + "/blob/mac-v1.3.0+lib-4/mac/CHANGELOG.md", SourceFile}, false},
		{"mac", "5.0.0", Result{"", web + "/compare/mac-1.1.0...v5.0.0", SourceCompare}, false},
		{"util", "1.2.0", Result{"## 1.2.0\n\n- crates/util entry", web + "/blob/util-v1.2.0/crates/util/CHANGELOG.md", SourceFile}, false},
		{"placed", "1.2.0", Result{"## 1.2.0\n\n- odd/place entry", web + "/blob/placed-v1.2.0/odd/place/CHANGELOG.md", SourceFile}, false},
		{"home", "1.2.0", Result{"## v1.2.0\n\n- added feature A\n- fixed bug B", web + "/blob/v1.2.0/CHANGELOG.md", SourceFile}, false},
		{"norepo", "1.2.0", Result{"", "https://crates.io/crates/norepo/1.2.0", SourceFallback}, false},
		{"missing", "1.2.0", Result{"", "https://crates.io/crates/missing/1.2.0", SourceFallback}, false},
		{"down", "1.2.0", Result{"", "https://crates.io/crates/down/1.2.0", SourceFallback}, true},
	} {
		got, err := r.Crate(t.Context(), tc.name, "1.1.0", tc.to)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("%s %s = %+v, %v; want %+v", tc.name, tc.to, got, err, tc.want)
		}
	}
	// A rewrite sees the whole version.
	got, err := r.Crate(t.Context(), "mac", "", "1.2.0+spec-9", WithTagRewrite(`^(.+)\+spec-9$`, "mac-$1"))
	if err != nil || got.Content != "## 1.2.0\n\n- mac entry" {
		t.Errorf("rewrite = %+v, %v", got, err)
	}
}
