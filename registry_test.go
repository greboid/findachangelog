package findachangelog

import (
	"context"
	"io"
	"net/http"
	"os/exec"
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
	const compare = "https://github.com/o/r/compare/v1.1.0...v1.2.0"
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
		{NPM, "@scope/pkg", SourceFile, compare, false},
		{NPM, "plain", SourceFile, compare, false},
		{NPM, "norepo", SourceFallback, "https://www.npmjs.com/package/norepo/v/1.2.0", false},
		{NPM, "missing", SourceFallback, "https://www.npmjs.com/package/missing/v/1.2.0", false},
		{NPM, "down", SourceFallback, "https://www.npmjs.com/package/down/v/1.2.0", true},
		{PyPI, "py", SourceFile, compare, false},
		{PyPI, "tracked", SourceFile, compare, false},
		{PyPI, "funded", SourceFallback, "https://pypi.org/project/funded/1.2.0/", false},
		{"cargo", "x", "", "", true},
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
	if err != nil || got.Source != SourceFile || got.URL != compare {
		t.Fatalf("go = %+v, %v", got, err)
	}
	for name, lookup := range map[string]func(context.Context, string, string, string, ...LookupOption) (Result, error){
		"plain": r.NPMPackage, "py": r.PyPIPackage,
	} {
		if got, err := lookup(t.Context(), name, "1.1.0", "1.2.0"); err != nil || got.Source != SourceFile || got.URL != compare {
			t.Fatalf("%s shorthand = %+v, %v", name, got, err)
		}
	}
	got, err = r.GoModule(t.Context(), "x.example/y", "v1.1.0", "v1.2.0", WithRepo("https://github.com/o/r"))
	if err != nil || got.URL != compare {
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
