package findachangelog

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
)

const maxParallelReleases = 4

var (
	releaseNumber = regexp.MustCompile(`\d+(?:[._]\d+)+`)
	numberParts   = regexp.MustCompile(`\d+|\D+`)
	digits        = regexp.MustCompile(`\d+`)
)

// releaseTag is a git tag split around its version: "REL_17_2" has the prefix
// "REL_" and numbers 17 and 2. The suffix is a prerelease or build, if any.
type releaseTag struct {
	tag, prefix, suffix string
	numbers             []string
}

func parseReleaseTag(tag string) (releaseTag, bool) {
	loc := releaseNumber.FindStringIndex(tag)
	if loc == nil {
		return releaseTag{}, false
	}
	numbers := digits.FindAllString(tag[loc[0]:loc[1]], -1)
	return releaseTag{tag: tag, prefix: tag[:loc[0]], suffix: tag[loc[1]:], numbers: numbers}, true
}

func (t releaseTag) version() string {
	return strings.Join(t.numbers, ".") + t.suffix
}

func compareNumbers(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
}

func (t releaseTag) compareNumbers(o releaseTag) int {
	for i := range max(len(t.numbers), len(o.numbers)) {
		var a, b string
		if i < len(t.numbers) {
			a = t.numbers[i]
		}
		if i < len(o.numbers) {
			b = o.numbers[i]
		}
		if c := compareNumbers(a, b); c != 0 {
			return c
		}
	}
	return 0
}

func (t releaseTag) compare(o releaseTag) int {
	if c := t.compareNumbers(o); c != 0 || t.suffix == o.suffix {
		return c
	}
	// A release follows its prereleases.
	if t.suffix == "" {
		return 1
	}
	if o.suffix == "" {
		return -1
	}
	a, b := numberParts.FindAllString(t.suffix, -1), numberParts.FindAllString(o.suffix, -1)
	return slices.CompareFunc(a, b, func(x, y string) int {
		if digits.MatchString(x) && digits.MatchString(y) {
			return compareNumbers(x, y)
		}
		return cmp.Compare(x, y)
	})
}

// releasesBetween returns the releases after from and before to, newest first.
// Prereleases are only included if to is one and no full release followed them.
func releasesBetween(tags []string, from, to string) []releaseTag {
	first, ok := parseReleaseTag(from)
	last, ok2 := parseReleaseTag(to)
	if !ok || !ok2 || first.prefix != last.prefix {
		return nil
	}
	var all []releaseTag
	full := map[string]bool{}
	for _, tag := range tags {
		if t, ok := parseReleaseTag(tag); ok && t.prefix == last.prefix {
			all = append(all, t)
			if t.suffix == "" {
				full[t.version()] = true
			}
		}
	}
	kind := digits.ReplaceAllString(last.suffix, "")
	out := slices.DeleteFunc(all, func(t releaseTag) bool {
		if t.compare(first) <= 0 || t.compare(last) >= 0 {
			return true
		}
		if t.suffix == "" {
			return false
		}
		return last.suffix == "" || full[strings.Join(t.numbers, ".")] ||
			t.compareNumbers(last) != 0 && digits.ReplaceAllString(t.suffix, "") != kind
	})
	slices.SortFunc(out, func(a, b releaseTag) int { return b.compare(a) })
	return out
}

// withEarlier combines latest with the changelogs of the releases before it. It
// returns latest unchanged if there are none.
func (r *Resolver) withEarlier(ctx context.Context, rp *repo, name, from, to string, latest, link Result) (Result, error) {
	listCtx, cancel := r.withTimeout(ctx)
	refs, err := r.lsRemote(listCtx, rp.git, "refs/tags/*")
	cancel()
	if err != nil {
		return latest, fmt.Errorf("list releases: %w", err)
	}
	var tags []string
	for ref := range refs {
		if tag := strings.TrimPrefix(ref, "refs/tags/"); !strings.HasSuffix(tag, "^{}") {
			tags = append(tags, tag)
		}
	}
	earlier := releasesBetween(tags, from, to)
	omitted := max(0, len(earlier)-(r.MaxReleases-1))
	earlier = earlier[:len(earlier)-omitted]
	if len(earlier) == 0 {
		return latest, nil
	}

	results := make([]Result, len(earlier))
	errs := make([]error, len(earlier))
	limit := make(chan struct{}, maxParallelReleases)
	var wg sync.WaitGroup
	for i, t := range earlier {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			if errs[i] = ctx.Err(); errs[i] != nil {
				return
			}
			at := *rp
			if at.version != "" {
				at.version = t.version()
			}
			results[i], errs[i] = r.content(ctx, &at, name, t.tag)
		})
	}
	wg.Wait()

	var parts []string
	combined := Result{Source: latest.Source, URL: link.URL}
	// A changelog file normally includes the earlier releases too.
	if link.Source != SourceCompare || latest.Content != "" && latest.Source == SourceFile {
		combined.URL = latest.URL
	}
	if latest.Content != "" {
		parts = append(parts, titled(latest.Content, to))
	}
	for i, res := range results {
		if res.Content == "" {
			continue
		}
		if len(parts) == 0 {
			combined.Source = res.Source
			if res.Source == SourceFile && res.URL != "" {
				combined.URL = res.URL
			}
		}
		parts = append(parts, titled(res.Content, earlier[i].tag))
	}
	err = errors.Join(errs...)
	if len(parts) == 0 || len(parts) == 1 && latest.Content != "" && omitted == 0 {
		return latest, err
	}
	if omitted > 0 {
		parts = append(parts, fmt.Sprintf("*Earlier releases not shown: %d.*", omitted))
	}
	combined.Content = strings.Join(parts, "\n\n")
	return combined, err
}

// titled adds a heading naming the release unless the text starts with one.
func titled(content, tag string) string {
	first, _, _ := strings.Cut(content, "\n")
	if _, ok := headingLevel(first); ok {
		if t, ok := parseReleaseTag(tag); ok && strings.Contains(first, strings.Join(t.numbers, ".")) {
			return content
		}
	}
	return "## " + tag + "\n\n" + content
}
