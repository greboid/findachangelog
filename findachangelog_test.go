package findachangelog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func missingGit(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "./missing-git", args...)
}

func TestGoModule(t *testing.T) {
	const name = "github.com/o/r"
	r := pinnedResolver(newUpstream(t), "https://"+name, ForgeGitHub)
	for _, tc := range []struct {
		tag     string
		source  Source
		content string
	}{
		{"v1.1.0", SourceTag, "Release v1.1.0\n\n- first annotated note\n- second annotated note"},
		{"v1.2.0", SourceFile, "## v1.2.0\n\n- added feature A\n- fixed bug B"},
		{"v1.3.0", SourceCompare, ""}, // no matching entry
		{"v1.4.0", SourceCompare, ""}, // no file
	} {
		got, err := r.GoModule(t.Context(), name, "v1.0.0", tc.tag)
		want := Result{Source: tc.source, Content: tc.content, URL: "https://" + name + "/compare/v1.0.0..." + tc.tag}
		if tc.source == SourceFile {
			want.URL = "https://" + name + "/blob/" + tc.tag + "/CHANGELOG.md"
		}
		if err != nil || got != want {
			t.Errorf("%s: got %+v, %v; want %+v", tc.tag, got, err, want)
		}
	}
}

func TestRepositoryCachesContent(t *testing.T) {
	const name = "codeberg.org/forgejo/forgejo"
	r := pinnedResolver(newUpstream(t), "https://"+name, ForgeGitea)
	r.Cache = memCache{}
	first, err := r.Repository(t.Context(), name, "v1.0.0", "v1.1.0")
	if err != nil || first.Source != SourceTag || !strings.Contains(first.Content, "- first annotated note") {
		t.Fatalf("tag = %+v, %v", first, err)
	}
	r.GitCommand = missingGit
	second, err := r.Repository(t.Context(), name, "v1.0.0", "v1.1.0")
	if err != nil || second != first {
		t.Fatalf("cached result = %+v, %v; want %+v", second, err, first)
	}
	got, err := r.Repository(t.Context(), name, "v1.3.0", "v1.4.0")
	if !errors.Is(err, os.ErrNotExist) || got.Source != SourceCompare || got.Markdown() != "Changelog: https://"+name+"/compare/v1.3.0...v1.4.0" {
		t.Fatalf("git failure = %+v, %v", got, err)
	}
}

func TestFallbacks(t *testing.T) {
	r := &Resolver{ForgejoHost: "git.example.com", HTTPClient: notFoundClient, GitCommand: missingGit}
	ctx := t.Context()
	got, err := r.GoModule(ctx, "modernc.org/sqlite", "v1.57.0", "v1.58.0")
	if err != nil || got.Source != SourceFallback || got.URL != "https://pkg.go.dev/modernc.org/sqlite@v1.58.0" {
		t.Fatalf("module fallback = %+v, %v", got, err)
	}
	got, err = r.Repository(ctx, "git.example.net/o/r", "16.0.3", "16.0.4")
	if err != nil || got.Source != SourceFallback || got.URL != "https://git.example.net/o/r" {
		t.Fatalf("repository fallback = %+v, %v", got, err)
	}
	fallback := WithFallbackURL("https://fallback.example")
	want := Result{Source: SourceFallback, URL: "https://fallback.example"}
	if got, err := r.Package(ctx, "", "pkg", "1.0.0", "1.1.0", WithRepo("git+https://source.example.net/o/r.git"), fallback); err != nil || got != want {
		t.Fatalf("unmapped = %+v, %v", got, err)
	}
	if got, err := r.Package(ctx, "", "pkg", "1.0.0", "1.1.0", WithRepo("git+https://git.example.com/o/r.git"), fallback); !errors.Is(err, os.ErrNotExist) || got != want {
		t.Fatalf("unreachable = %+v, %v", got, err)
	}
}

func TestRelease(t *testing.T) {
	ctx := t.Context()
	r := pinnedResolver(newUpstream(t), "https://github.com/o/r", ForgeGitHub)
	up := Upstream{Web: "https://github.com/o/r", Forge: ForgeGitHub, FromTag: "v1.1.0", ToTag: "v1.2.0"}
	if got, err := r.Release(ctx, up); err != nil || !strings.Contains(got.Content, "added feature A") {
		t.Fatalf("changelog file: %+v, %v", got, err)
	}
	up.FromTag, up.ToTag = "v1.3.0", "v1.4.0"
	if got, err := r.Release(ctx, up); err != nil || got.URL != up.Web+"/compare/v1.3.0...v1.4.0" {
		t.Fatalf("compare: %+v, %v", got, err)
	}
	up.FromTag = ""
	if got, err := r.Release(ctx, up); err != nil || got.URL != up.Web+"/releases/tag/v1.4.0" {
		t.Fatalf("release page: %+v, %v", got, err)
	}
	up = Upstream{Web: "https://gitlab.com/o/r", Forge: ForgeGitLab, Notes: " release body \n", ToTag: "v1.2.0"}
	got, err := r.Release(ctx, up)
	if err != nil || got.Source != SourceRelease || got.Markdown() != "## Changelog\n\nrelease body" || got.URL != up.Web+"/-/releases/v1.2.0" {
		t.Fatalf("supplied notes: %+v, %v", got, err)
	}
}

func TestHTTPAfterGitFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/repos/o/r/releases/tags/v1.1.0" {
			http.NotFound(w, req)
			return
		}
		fmt.Fprint(w, `{"body":"Fixed a bug"}`)
	}))
	defer srv.Close()
	r := &Resolver{githubAPI: srv.URL, GitCommand: missingGit, Cache: memCache{}}
	want := Result{Source: SourceRelease, Content: "Fixed a bug", URL: "https://github.com/o/r/releases/tag/v1.1.0"}
	got, err := r.GoModule(t.Context(), "github.com/o/r", "v1.0.0", "v1.1.0")
	if !errors.Is(err, os.ErrNotExist) || got != want {
		t.Fatalf("failed fetch = %+v, %v", got, err)
	}
	got, err = r.Package(t.Context(), "", "", "1.0.0", "1.1.0", WithRepo("https://github.com/o/r"))
	if !errors.Is(err, os.ErrNotExist) || got != want {
		t.Fatalf("failed probe = %+v, %v", got, err)
	}
	r.pinned = &repo{git: newUpstream(t), web: "https://github.com/o/r", forge: ForgeGitHub}
	r.GitCommand = nil
	got, err = r.GoModule(t.Context(), "github.com/o/r", "v1.0.0", "v1.1.0")
	if err != nil || got.Source != SourceTag {
		t.Fatalf("recovered git must take precedence over HTTP: %+v, %v", got, err)
	}
}

func TestVanityRetriesAfterServerError(t *testing.T) {
	calls := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintf(w, `<meta name="go-import" content="%s/m git https://github.com/o/m">`, req.Host)
	}))
	defer srv.Close()
	r := &Resolver{HTTPClient: srv.Client(), Cache: memCache{}}
	module := strings.TrimPrefix(srv.URL, "https://") + "/m"
	got, err := r.GoModule(t.Context(), module, "", "v1.0.0")
	if err == nil || !strings.Contains(err.Error(), "503") || got.Source != SourceFallback {
		t.Fatalf("first lookup = %+v, %v", got, err)
	}
	rp, err := r.repoFor(t.Context(), module)
	if err != nil || rp == nil || rp.web != "https://github.com/o/m" || calls != 2 {
		t.Fatalf("retry = %+v, %v, %d requests", rp, err, calls)
	}
}

func TestLookupContext(t *testing.T) {
	r := &Resolver{Timeout: time.Nanosecond, GitCommand: missingGit}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := r.GoModule(ctx, "github.com/o/r", "v1.0.0", "v1.1.0")
	if !errors.Is(err, context.Canceled) || got.Source != SourceCompare {
		t.Fatalf("cancelled = %+v, %v", got, err)
	}
	got, err = r.GoModule(t.Context(), "github.com/o/r", "v1.0.0", "v1.1.0")
	if !errors.Is(err, context.DeadlineExceeded) || got.Source != SourceCompare {
		t.Fatalf("timeout = %+v, %v", got, err)
	}
}

func TestSectionForExactVersion(t *testing.T) {
	if got := sectionFor(changelogFixture, "v9.9.9"); got != "" {
		t.Fatalf("unexpected fallback section = %q", got)
	}
	content := `## v1.2.30
newer
## [1.2.4](https://example.com/compare/v1.2.3...v1.2.4)
next version
## [1.2.4](https://example.com/releases?previous=v1.2.3)
other link
## 1.2.3-rc.1
preview
## [1.2.3]
requested`
	if got := sectionFor(content, "v1.2.3"); got != "## [1.2.3]\nrequested" {
		t.Fatalf("wrong section = %q", got)
	}
	if got := sectionFor("just some text\nmore text\n", "v1.0.0"); got != "just some text\nmore text" {
		t.Fatalf("headingless = %q", got)
	}
}

func TestMarkdownLimit(t *testing.T) {
	r := Result{Content: strings.Repeat("x", 1999) + "日"}
	got := r.Markdown()
	if !utf8.ValidString(got) || !strings.HasSuffix(got, "*…truncated.*") {
		t.Fatalf("invalid truncation: %q", got)
	}
	if r.MarkdownLimit(0) != "## Changelog\n\n"+r.Content || r.MarkdownLimit(3) != "## Changelog\n\nxxx\n\n*…truncated.*" {
		t.Fatal("custom limit not respected")
	}
}
