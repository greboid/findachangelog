package findachangelog

import (
	"errors"
	"fmt"
	"regexp"
)

// LookupOption overrides part of a Package or Image lookup.
type LookupOption func(*lookupOptions) error

type lookupOptions struct {
	repo, dir, fallbackURL string
	tags                   func(string) []string // nil without a rewrite
}

func newLookupOptions(opts []LookupOption) (lookupOptions, error) {
	var o lookupOptions
	for _, opt := range opts {
		if opt == nil {
			return o, errors.New("findachangelog: nil lookup option")
		}
		if err := opt(&o); err != nil {
			return o, fmt.Errorf("findachangelog: %w", err)
		}
	}
	return o, nil
}

// WithRepo sets the source repository URL instead of using registry metadata.
// An empty URL has no effect.
func WithRepo(url string) LookupOption {
	return func(o *lookupOptions) error { o.repo = url; return nil }
}

// WithDir sets the directory in the repository whose changelog is preferred to
// one in the root.
func WithDir(dir string) LookupOption {
	return func(o *lookupOptions) error { o.dir = dir; return nil }
}

// WithFallbackURL sets the link to return when nothing better is found. The
// default is the changelog link published on PyPI or the registry page for
// packages, and the repository or registry page for images.
func WithFallbackURL(url string) LookupOption {
	return func(o *lookupOptions) error { o.fallbackURL = url; return nil }
}

// WithTagRewrite converts versions to git tags that do not resemble them. The
// pattern is a regular expression. The replacement is the whole git tag, with $1
// or ${1} for submatches. For example, `^(\d+)\.(\d+)` and "REL_${1}_${2}" turn
// "17.2-alpine" into "REL_17_2".
func WithTagRewrite(pattern, replacement string) LookupOption {
	return func(o *lookupOptions) error {
		if pattern == "" || replacement == "" {
			return errors.New("tag rewrite needs a pattern and a replacement")
		}
		re, err := regexp.Compile(pattern)
		if err != nil {
			return fmt.Errorf("tag rewrite: %w", err)
		}
		o.tags = func(tag string) []string {
			m := re.FindStringSubmatchIndex(tag)
			if m == nil {
				return nil
			}
			return []string{string(re.ExpandString(nil, replacement, tag, m))}
		}
		return nil
	}
}
