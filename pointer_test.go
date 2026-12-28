package findachangelog

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestChangelogPointers(t *testing.T) {
	const web = "https://github.com/o/r"
	for _, tc := range []struct {
		name, content string
		want          []string
	}{
		{"CHANGELOG.rst", "Hosted `here <https://o.example/changelog.html>`__.\n\nSource: https://github.com/O/r/blob/main/doc/en/changelog.rst.\n", []string{"doc/en/changelog.rst"}},
		{"pkg/CHANGELOG.md", "See [the log](../docs/history.md#top).", []string{"docs/history.md"}},
		{"CHANGES.rst", ".. include:: docs/changes.rst\n", []string{"docs/changes.rst"}},
		{"CHANGES.rst", "See `docs <docs/news.rst>`_.", []string{"docs/news.rst"}},
		{"CHANGELOG.md", "[a](../../changelog.md) [b](README.md) [c](CHANGELOG.md) [d](changelog.html) " +
			"https://github.com/o/other/blob/main/changelog.md https://github.com/o/r2/blob/main/changelog.md", nil},
	} {
		if got := changelogPointers(web, tc.name, tc.content); !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q; want %q", tc.content, got, tc.want)
		}
	}
}

func TestChangelogFollowsPointer(t *testing.T) {
	dir := newUpstream(t)
	if err := os.MkdirAll(filepath.Join(dir, "doc"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "CHANGELOG.rst", "Changelog\n=========\n\nSee https://github.com/o/r/blob/main/doc/gone-changelog.rst\nand https://github.com/o/r/blob/main/doc/changelog.rst\n")
	writeFile(t, dir, "doc/changelog.rst", "Changelog\n=========\n\npkg 2.0.0\n---------\n\n- pointed entry\n\npkg 1.9.0\n---------\n\n- old\n")
	git(t, dir, "add", "-A")
	git(t, dir, "-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "-q", "-m", "c5")
	git(t, dir, "tag", "v2.0.0")
	git(t, dir, "tag", "v2.1.0")

	r := pinnedResolver(dir, "https://github.com/o/r", ForgeGitHub)
	got, err := r.GoModule(t.Context(), "github.com/o/r", "", "v2.0.0")
	if err != nil || got.Source != SourceFile || got.Content != "## pkg 2.0.0\n\n- pointed entry" {
		t.Fatalf("pointer = %+v, %v", got, err)
	}
	got, err = r.GoModule(t.Context(), "github.com/o/r", "", "v2.1.0")
	if err != nil || got.Source != SourceFallback {
		t.Fatalf("missing entry = %+v, %v", got, err)
	}
}
