package findachangelog

import "testing"

func TestRSTSections(t *testing.T) {
	const content = "=========\nChangelog\n=========\n\n" +
		"Table::\n\n  1.2.0\n  =====\n\n" +
		".. _v1-2-0:\n\n" +
		"Version 1.2.0\n-------------\n\n" +
		"Changes\n^^^^^^^\n\n" +
		"- Fixed ``x`` in :meth:`~pkg.Client.get`, by :user:`someone`. :issue:`12`, :pr:`#13`, :pep:`660`\n" +
		"- See `the\n  docs <https://example.com/a>`_ and :ref:`this <target>`.\n\n" +
		"----\n\nAfter a transition.\n\n" +
		".. _v1-1-0:\n\n" +
		"Version 1.1.0\n-------------\n\n- old\n"
	const want = "## Version 1.2.0\n\n### Changes\n\n" +
		"- Fixed ``x`` in `get`, by `someone`. issue 12, pr 13, pep 660\n" +
		"- See [the docs](https://example.com/a) and `this`.\n\n" +
		"----\n\nAfter a transition."
	for _, name := range []string{"CHANGES.rst", "docs/CHANGES"} {
		if got := sectionFor(changelogText(name, content), "1.2.0"); got != want {
			t.Errorf("%s: got %q\nwant %q", name, got, want)
		}
	}
	if got := sectionFor(changelogText("CHANGES.rst", content), "1.3.0"); got != "" {
		t.Errorf("missing version = %q", got)
	}
}

func TestChangelogTextKeepsMarkdown(t *testing.T) {
	const md = "# Changelog\n\n## 1.0.0\n\nTitle\n-----\n\n:issue:`1`\n"
	for _, name := range []string{"CHANGELOG.md", "CHANGELOG"} {
		if got := changelogText(name, md); got != md {
			t.Errorf("%s changed: %q", name, got)
		}
	}
}
