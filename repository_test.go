package findachangelog

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const changelogFixture = `# Changelog

All notable changes are listed here.

## v1.2.0

- added feature A
- fixed bug B

## v1.1.0

- early notes

## v1.0.0

- ancient history
`

// newUpstream builds a local repository exercising every resolution outcome:
//
//   - v1.1.0: annotated tag carrying a release message
//   - v1.2.0: lightweight tag over a commit with a changelog file
//   - v1.3.0: lightweight tag, no matching entry in the changelog
//   - v1.4.0: lightweight tag, no annotation, no changelog file
//
// The returned dir doubles as the fetch URL.
func newUpstream(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "a.txt", "one\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c1")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com",
		"tag", "-a", "v1.1.0", "-m", "Release v1.1.0\n\n- first annotated note\n- second annotated note")

	writeFile(t, dir, "a.txt", "two\n")
	writeFile(t, dir, "CHANGELOG.md", changelogFixture)
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c2")
	git(t, dir, "tag", "v1.2.0")

	writeFile(t, dir, "a.txt", "three\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c3")
	git(t, dir, "tag", "v1.3.0")

	os.Remove(filepath.Join(dir, "CHANGELOG.md"))
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c4")
	git(t, dir, "tag", "v1.4.0")
	return dir
}

type notFoundTransport struct{}

func (notFoundTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
}

var notFoundClient = &http.Client{Transport: notFoundTransport{}}

func pinnedResolver(git, web string, forge Forge) *Resolver {
	return &Resolver{HTTPClient: notFoundClient, pinned: &repo{git: git, web: web, forge: forge}}
}

func TestRepoFor(t *testing.T) {
	r := &Resolver{ForgejoHost: "git.example.com", HTTPClient: notFoundClient}
	cases := []struct {
		module string
		git    string
		web    string
		forge  Forge
	}{
		{"github.com/o/r", "https://github.com/o/r", "https://github.com/o/r", "github"},
		{"github.com/o/r/sub", "https://github.com/o/r", "https://github.com/o/r", "github"},
		{"github.com/o/r/v2", "https://github.com/o/r", "https://github.com/o/r", "github"},
		{"golang.org/x/mod", "https://github.com/golang/mod", "https://github.com/golang/mod", "github"},
		{"golang.org/x/tools/gopls", "https://github.com/golang/tools", "https://github.com/golang/tools", "github"},
		{"gopkg.in/yaml.v3", "https://github.com/go-yaml/yaml", "https://github.com/go-yaml/yaml", "github"},
		{"gopkg.in/user/pkg.v2", "https://github.com/user/pkg", "https://github.com/user/pkg", "github"},
		{"gitlab.com/o/r", "https://gitlab.com/o/r", "https://gitlab.com/o/r", "gitlab"},
		{"gitlab.com/o/r/sub", "https://gitlab.com/o/r", "https://gitlab.com/o/r", "gitlab"},
		{"codeberg.org/o/r", "https://codeberg.org/o/r", "https://codeberg.org/o/r", "gitea"},
		{"git.example.com/o/r", "https://git.example.com/o/r", "https://git.example.com/o/r", "gitea"},
		{"git.sr.ht/~u/r", "https://git.sr.ht/~u/r", "", ""},
		{"bitbucket.org/o/r", "https://bitbucket.org/o/r", "", ""},
	}
	for _, c := range cases {
		got, err := r.repoFor(t.Context(), c.module)
		if err != nil || got == nil {
			t.Fatalf("%s: nil repo; want git=%s", c.module, c.git)
		}
		if got.git != c.git || got.web != c.web || got.forge != c.forge {
			t.Fatalf("%s: got %+v; want git=%s web=%s forge=%s", c.module, got, c.git, c.web, c.forge)
		}
	}
	for _, module := range []string{
		"gopkg.in/yaml", "golang.org/foo", "modernc.org/sqlite",
		"git.example.com/o", "git.example.com/o/r/x", "github.com/o",
		"weird-no-slash", "example.com", "example.com/", "git.example.com",
	} {
		if got, err := r.repoFor(t.Context(), module); err != nil || got != nil {
			t.Fatalf("%s: repo %+v; want nil", module, got)
		}
	}
}

func TestCompareLink(t *testing.T) {
	if got := compareLink(&repo{web: "https://github.com/o/r", forge: "github"}, "v1.0.0", "v1.1.0"); got != "https://github.com/o/r/compare/v1.0.0...v1.1.0" {
		t.Fatalf("github compare = %q", got)
	}
	if got := compareLink(&repo{web: "https://gitlab.com/o/r", forge: "gitlab"}, "v1.0.0", "v1.1.0"); got != "https://gitlab.com/o/r/-/compare/v1.0.0...v1.1.0" {
		t.Fatalf("gitlab compare = %q", got)
	}
	if got := compareLink(&repo{web: "https://codeberg.org/o/r", forge: "gitea"}, "v1.0.0", "v1.1.0"); got != "https://codeberg.org/o/r/compare/v1.0.0...v1.1.0" {
		t.Fatalf("gitea compare = %q", got)
	}
	if got := compareLink(&repo{web: "https://github.com/o/r", forge: "github"}, "3.5.1", "3.5.2"); got != "https://github.com/o/r/compare/3.5.1...3.5.2" {
		t.Fatalf("bare version compare = %q", got)
	}
	if got := compareLink(&repo{web: "", forge: ""}, "v1.0.0", "v1.1.0"); got != "" {
		t.Fatalf("forgeless compare = %q", got)
	}
	if got := compareLink(&repo{web: "https://github.com/o/r", forge: "github"}, "abc", "v1.1.0"); got != "" {
		t.Fatalf("non-semver compare = %q", got)
	}
	if got := compareLink(&repo{web: "https://github.com/o/r", forge: "github"}, "v1.1.0", "v1.1.0"); got != "" {
		t.Fatalf("self compare = %q", got)
	}
}

func TestFilePage(t *testing.T) {
	for _, c := range []struct {
		rp   repo
		want string
	}{
		{repo{web: "https://github.com/o/r", forge: ForgeGitHub}, "https://github.com/o/r/blob/v1.0.0/docs/a%20b.md"},
		{repo{web: "https://gitlab.com/o/r", forge: ForgeGitLab}, "https://gitlab.com/o/r/-/blob/v1.0.0/docs/a%20b.md"},
		{repo{web: "https://codeberg.org/o/r", forge: ForgeGitea}, "https://codeberg.org/o/r/src/tag/v1.0.0/docs/a%20b.md"},
		{repo{web: "https://git.example.com/o/r"}, ""},
		{repo{forge: ForgeGitHub}, ""},
	} {
		if got := c.rp.filePage("v1.0.0", "docs/a b.md"); got != c.want {
			t.Errorf("filePage(%+v) = %q; want %q", c.rp, got, c.want)
		}
	}
}

func TestNormaliseRepoURL(t *testing.T) {
	cases := map[string]string{
		"git+https://github.com/o/r.git": "https://github.com/o/r",
		"git://github.com/o/r.git":       "https://github.com/o/r",
		"ssh://git@github.com/o/r.git":   "https://github.com/o/r",
		"git@github.com:o/r":             "https://github.com/o/r",
		"https://github.com/o/r/":        "https://github.com/o/r",
		"https://gitlab.com/o/r/sub.git": "https://gitlab.com/o/r/sub",
		"https://github.com/o/r#readme":  "https://github.com/o/r",
		"svn+https://example.com/o/r":    "",
		"":                               "",
	}
	for raw, want := range cases {
		if got := normaliseRepoURL(raw); got != want {
			t.Errorf("NormaliseRepoURL(%q) = %q; want %q", raw, got, want)
		}
	}
}

func TestMonorepoPackage(t *testing.T) {
	dir := t.TempDir()
	git(t, dir, "init", "-q", "-b", "main")
	writeFile(t, dir, "CHANGELOG.md", "# root\n\n## 9.0.0\n\n- root entry\n")
	if err := os.MkdirAll(filepath.Join(dir, "packages", "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "packages/pkg/CHANGELOG.md", "# @scope/pkg\n\n## 2.1.0\n\n- new thing\n\n## 2.0.0\n\n- old thing\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c1")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com",
		"tag", "-a", "@scope/pkg@2.1.0", "-m", "@scope/pkg@2.1.0")

	const remote = "https://git.example.com/o/r"
	r := &Resolver{ForgejoHost: "git.example.com", HTTPClient: notFoundClient, Cache: memCache{}, GitCommand: func(ctx context.Context, args ...string) *exec.Cmd {
		for i, arg := range args {
			if arg == remote {
				args[i] = dir
			}
		}
		return defaultGitCommand(ctx, args...)
	}}
	opts := []LookupOption{WithRepo("git+" + remote + ".git"), WithDir("packages/pkg")}
	got, err := r.Package(t.Context(), "", "@scope/pkg", "2.0.0", "2.1.0", opts...)
	if err != nil || got.Source != SourceFile || got.URL != remote+"/src/tag/@scope/pkg@2.1.0/packages/pkg/CHANGELOG.md" || got.Content != "## 2.1.0\n\n- new thing" {
		t.Fatalf("package = %+v, %v", got, err)
	}
	r.GitCommand = missingGit
	cached, err := r.Package(t.Context(), "", "@scope/pkg", "2.0.0", "2.1.0", opts...)
	if err != nil || cached != got {
		t.Fatalf("cached package = %+v, %v; want %+v", cached, err, got)
	}
}

func TestTagMessageStripsSignature(t *testing.T) {
	dir := newUpstream(t)
	writeFile(t, dir, "sig.txt", "signed release\n\n-----BEGIN PGP SIGNATURE-----\nnoise\n-----END PGP SIGNATURE-----\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c9")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "tag", "-a", "v9.9.9", "-F", "sig.txt")

	co, err := (&Resolver{}).fetchTag(context.Background(), dir, t.TempDir(), "v9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	msg, err := co.tagMessage(context.Background(), "v9.9.9")
	if err != nil {
		t.Fatal(err)
	}
	if msg != "signed release" {
		t.Fatalf("msg = %q", msg)
	}
}

func TestParseGoImport(t *testing.T) {
	page := `<html><head>
<meta name="go-import" content="example.com/a hg https://hg.example.com/a">
<meta content='example.com/a git https://gitlab.com/o/a' name='go-import'>
<meta name="go-import" content="example.com/a/b git https://gitlab.com/o/b">
<meta name="go-source" content="example.com/a _ https://x">
</head></html>`
	cases := map[string]string{
		"example.com/a":     "https://gitlab.com/o/a",
		"example.com/a/sub": "https://gitlab.com/o/a",
		"example.com/a/b/c": "https://gitlab.com/o/b",
		"example.com/ab":    "",
	}
	for module, want := range cases {
		if got := parseGoImport(page, module); got != want {
			t.Fatalf("%s: got %q; want %q", module, got, want)
		}
	}
}

func TestRepoForVanity(t *testing.T) {
	hits := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		hits++
		if req.URL.Query().Get("go-get") != "1" {
			http.NotFound(w, req)
			return
		}
		host := req.Host
		if req.URL.Path == "/" {
			fmt.Fprintf(w, `<meta name="go-import" content="%s git https://github.com/tailscale/tailscale">`, host)
		}
		if req.URL.Path == "/sqlite" {
			fmt.Fprintf(w, `<meta name="go-import" content="%s/sqlite git https://gitlab.com/cznic/sqlite">`, host)
		}
	}))
	defer srv.Close()
	cache := memCache{}
	host := strings.TrimPrefix(srv.URL, "https://")
	previous := http.DefaultClient
	http.DefaultClient = srv.Client()
	t.Cleanup(func() { http.DefaultClient = previous })
	r := &Resolver{Cache: cache}

	got, err := r.repoFor(t.Context(), host+"/sqlite")
	if err != nil || got == nil || got.git != "https://gitlab.com/cznic/sqlite" || got.web != got.git || got.forge != "gitlab" {
		t.Fatalf("repo = %+v", got)
	}
	if got, err := r.repoFor(t.Context(), host); err != nil || got == nil || got.git != "https://github.com/tailscale/tailscale" || got.forge != "github" {
		t.Fatalf("bare domain: repo = %+v, %v", got, err)
	}
	if got, err := r.repoFor(t.Context(), host+"/missing"); err != nil || got != nil {
		t.Fatalf("missing: repo = %+v, %v; want nil", got, err)
	}
	srv.Close()
	if got, err := r.repoFor(t.Context(), host+"/sqlite"); err != nil || got == nil {
		t.Fatal("cached lookup returned nil")
	}
	if got, err := r.repoFor(t.Context(), host+"/missing"); err != nil || got != nil {
		t.Fatalf("cached miss: repo = %+v, %v", got, err)
	}
	if hits != 3 {
		t.Fatalf("hits = %d; want 3", hits)
	}
}

func TestSectionForListEntries(t *testing.T) {
	content := `# Changelog

Preamble paragraph.

 - 2026-11-22 v1.63.0:
     - first change
     - second change

 - 2026-10-01 v1.62.0:
     - older change
 - 2026-09-01 v1.6.0:
     - ancient change
`
	got := sectionFor(content, "v1.63.0")
	want := " - 2026-11-22 v1.63.0:\n     - first change\n     - second change"
	if got != strings.TrimSpace(want) {
		t.Fatalf("section = %q", got)
	}
	if got := sectionFor(content, "v1.6.0"); got != "- 2026-09-01 v1.6.0:\n     - ancient change" {
		t.Fatalf("v1.6.0 section = %q", got)
	}
}
