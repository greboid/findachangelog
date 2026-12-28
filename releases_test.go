package findachangelog

import (
	"slices"
	"strings"
	"testing"
)

func TestReleasesBetween(t *testing.T) {
	for _, tc := range []struct {
		tags, from, to, want string
	}{
		{"v1.0.0 v1.1.0 v1.9.0 v1.10.0 v1.10.0-rc.1 v2.0.0 v2.0.1 other-1.5.0 1.5.0 v1", "v1.0.0", "v2.0.0", "v1.10.0 v1.9.0 v1.1.0"},
		{"v2.0.0-beta.1 v2.0.0-rc.1 v2.0.0-rc.2 v2.0.0-rc.10 v1.9.0 v1.9.0-rc.1", "v1.8.0", "v2.0.0-rc.10", "v2.0.0-rc.2 v2.0.0-rc.1 v2.0.0-beta.1 v1.9.0"},
		{"REL_17_1 REL_17_2 REL_17_3 REL_17_BETA1 REL9_6_1", "REL_17_1", "REL_17_3", "REL_17_2"},
		{"4.0.1-ls1 4.0.2-ls2 4.0.2-dev 4.0.3-ls3", "4.0.1-ls1", "4.0.3-ls3", "4.0.2-ls2"},
		{"@s/a@1.1.0 @s/b@1.1.0", "@s/a@1.0.0", "@s/a@1.2.0", "@s/a@1.1.0"},
		{"v1.1.0", "v2.0.0", "v1.0.0", ""},
		{"v1.1.0", "1.0.0", "v1.2.0", ""},
	} {
		var got []string
		for _, r := range releasesBetween(strings.Fields(tc.tags), tc.from, tc.to) {
			got = append(got, r.tag)
		}
		if !slices.Equal(got, strings.Fields(tc.want)) {
			t.Errorf("%s..%s = %q; want %q", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestMaxReleases(t *testing.T) {
	const web = "https://github.com/o/r"
	dir := newUpstream(t)
	git(t, dir, "tag", "v1.0.0", "v1.1.0^{}")
	r := pinnedResolver(dir, web, ForgeGitHub)
	const (
		tag  = "## v1.1.0\n\nRelease v1.1.0\n\n- first annotated note\n- second annotated note"
		file = "## v1.2.0\n\n- added feature A\n- fixed bug B"
	)
	compare := web + "/compare/v1.0.0...v1.3.0"
	for _, tc := range []struct {
		limit    int
		from, to string
		want     Result
	}{
		{0, "v1.0.0", "v1.3.0", Result{"", compare, SourceCompare}},
		{10, "v1.0.0", "v1.3.0", Result{file + "\n\n" + tag, compare, SourceFile}},
		{2, "v1.0.0", "v1.3.0", Result{file + "\n\n*Earlier releases not shown: 1.*", compare, SourceFile}},
		{10, "v1.1.0", "v1.2.0", Result{file, web + "/compare/v1.1.0...v1.2.0", SourceFile}},
		{10, "", "v1.2.0", Result{file, "https://pkg.go.dev/github.com/o/r@v1.2.0", SourceFile}},
	} {
		r.MaxReleases = tc.limit
		if got, err := r.GoModule(t.Context(), "github.com/o/r", tc.from, tc.to); err != nil || got != tc.want {
			t.Errorf("limit %d, %s..%s = %+v, %v; want %+v", tc.limit, tc.from, tc.to, got, err, tc.want)
		}
	}
	if _, err := New(WithMaxReleases(-1)); err == nil {
		t.Error("negative limit accepted")
	}
}

func TestPackageOverrides(t *testing.T) {
	const web = "https://github.com/o/r"
	dir := newUpstream(t)
	git(t, dir, "tag", "rel_1_1_0", "v1.1.0^{}")
	git(t, dir, "tag", "rel_1_2_0", "v1.2.0")
	git(t, dir, "tag", "rel_1_3_0", "v1.3.0")
	requests := 0
	r := registryResolver(dir, map[string]string{
		"https://pypi.org/pypi/linked/1.2.0/json": `{"info":{"project_urls":{"Release notes":"https://linked.example/news"}}}`,
	}, &requests)
	rewrite := WithTagRewrite(`^(\d+)\.(\d+)\.(\d+)$`, "rel_${1}_${2}_${3}")
	const entry = "## v1.2.0\n\n- added feature A\n- fixed bug B"

	want := Result{entry, web + "/compare/rel_1_1_0...rel_1_2_0", SourceFile}
	for _, eco := range []Ecosystem{"", PyPI, Go} {
		got, err := r.Package(t.Context(), eco, "x", "1.1.0", "1.2.0", WithRepo(web), rewrite)
		if err != nil || got != want || requests != 0 {
			t.Errorf("%q rewrite = %+v, %v, %d requests", eco, got, err, requests)
		}
	}
	got, err := r.Package(t.Context(), Go, "x.example/y", "v1.1.0", "v1.2.0", WithRepo(web))
	if err != nil || got.Content != entry || requests != 0 {
		t.Errorf("go repo = %+v, %v", got, err)
	}
	// Each release in a range is looked up by its own version.
	r.MaxReleases = 5
	got, err = r.Package(t.Context(), "", "", "1.1.0", "1.3.0", WithRepo(web), rewrite)
	if err != nil || got != (Result{entry, web + "/compare/rel_1_1_0...rel_1_3_0", SourceFile}) {
		t.Errorf("range = %+v, %v", got, err)
	}
	got, err = r.Package(t.Context(), PyPI, "linked", "", "1.2.0")
	if err != nil || got != (Result{"", "https://linked.example/news", SourceFallback}) {
		t.Errorf("published changelog = %+v, %v", got, err)
	}
	if got, err := r.Package(t.Context(), "", "x", "", "1.2.0"); err == nil {
		t.Errorf("no ecosystem = %+v; want an error", got)
	}
}
