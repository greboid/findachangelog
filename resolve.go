package findachangelog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"
)

var changelogFiles = []string{
	"CHANGELOG.md", "CHANGELOG.rst", "CHANGELOG", "Changelog.md", "Changelog.rst",
	"CHANGES.md", "CHANGES.rst", "CHANGES",
	"HISTORY.md", "HISTORY.rst", "History.md", "History.rst",
	"NEWS.md", "NEWS.rst", "NEWS",
}

func (r *Resolver) resolve(ctx context.Context, rp *repo, name, from, to, fallback string) (Result, error) {
	link := Result{URL: fallback, Source: SourceFallback}
	if rp == nil {
		return link, ctx.Err()
	}
	if url := compareLink(rp, from, to); url != "" {
		link = Result{URL: url, Source: SourceCompare}
	}
	if err := ctx.Err(); err != nil {
		return link, err
	}
	result, err := r.content(ctx, rp, name, to)
	if result.Content == "" {
		result = link
	} else if result.Source == SourceRelease {
		result.URL = rp.releasePage(to)
	} else if result.URL == "" {
		result.URL = link.URL
	}
	if r.MaxReleases > 1 && from != "" && ctx.Err() == nil {
		var rangeErr error
		result, rangeErr = r.withEarlier(ctx, rp, name, from, to, result, link)
		err = errors.Join(err, rangeErr)
	}
	return result, err
}

// content returns the cached or fetched changelog for one tag. Only
// changelog files have a URL.
func (r *Resolver) content(ctx context.Context, rp *repo, name, tag string) (Result, error) {
	// Do not cache the comparison and fallback links. They depend on
	// the caller and can change between requests for the same tag.
	// A Git-only file result must not mask a higher-priority HTTP release.
	prefix := "findachangelog:v3:content:"
	if r.disableHTTP {
		prefix = "findachangelog:v3:git:"
	}
	key := prefix + name + "@" + tag
	var result Result
	if r.cacheGet(ctx, key, &result) && result.Content != "" {
		return result, nil
	}
	result, err := r.fetchContent(ctx, rp, tag)
	if result.Content != "" && err == nil {
		r.cachePut(ctx, key, result)
	}
	return result, err
}

func (r *Resolver) fetchContent(ctx context.Context, rp *repo, tag string) (Result, error) {
	dir, gitErr := os.MkdirTemp("", "findachangelog-")
	var co checkout
	if gitErr == nil {
		defer os.RemoveAll(dir)
		gitCtx, cancel := r.withTimeout(ctx)
		co, gitErr = r.fetchTag(gitCtx, rp.git, dir, tag)
		cancel()
	}
	fetched := gitErr == nil
	if fetched {
		gitCtx, cancel := r.withTimeout(ctx)
		msg, err := co.tagMessage(gitCtx, tag)
		cancel()
		if err == nil && informative(msg, rp, tag) {
			return Result{Content: msg, Source: SourceTag}, nil
		}
		gitErr = err
	}
	if gitErr != nil {
		gitErr = fmt.Errorf("read tag %s: %w", tag, gitErr)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	// Release notes do not require a checkout. Give HTTP its own timeout
	// even when the git fetch used its entire allowance.
	notes, notesErr := r.releaseNotes(ctx, rp, tag)
	pointers := notesPointers(notes, rp, tag)
	var release Result
	if notesErr == nil && informative(notes, rp, tag) {
		release = Result{Content: notes, Source: SourceRelease}
		if !fetched || len(pointers) == 0 {
			return release, gitErr
		}
	}
	if !fetched {
		return Result{}, errors.Join(gitErr, notesErr)
	}
	gitCtx, cancel := r.withTimeout(ctx)
	defer cancel()
	content, file, fileErr := co.changelog(gitCtx, tag, rp, pointers)
	err := errors.Join(gitErr, notesErr, fileErr)
	if content == "" && release.Content != "" {
		return release, err
	}
	return Result{Content: content, Source: SourceFile, URL: rp.filePage(tag, file)}, err
}

// changelog returns the entry for tag and the file it is in. It searches the
// preferred paths before the usual ones.
func (co checkout) changelog(ctx context.Context, tag string, rp *repo, preferred []string) (text, file string, err error) {
	paths := slices.Clone(preferred)
	for _, dir := range append([]string{rp.dir}, rp.likelyDirs...) {
		if dir = strings.Trim(dir, "/"); dir == "" {
			continue
		}
		for _, name := range changelogFiles {
			paths = append(paths, dir+"/"+name)
		}
	}
	paths = append(paths, changelogFiles...)
	paths, err = co.existing(ctx, tag, paths)
	if err != nil {
		return "", "", err
	}
	version := rp.version
	if version == "" {
		version = tag[strings.LastIndex(tag, "@")+1:]
	}
	for _, path := range paths {
		file, err := co.changelogFile(ctx, tag, path)
		if err != nil {
			return "", "", err
		}
		// A file that names no versions may only point to the real changelog.
		// Pointers are followed once, so they cannot loop.
		if !versionNumber.MatchString(file.text) {
			targets, err := co.existing(ctx, tag, changelogPointers(rp.web, path, file.raw))
			if err != nil {
				return "", "", err
			}
			for _, target := range targets {
				pointed, err := co.changelogFile(ctx, tag, target)
				if err != nil {
					return "", "", err
				}
				if !versionNumber.MatchString(pointed.text) {
					continue
				}
				if text := entryFor(pointed.text, version); text != "" {
					return text, target, nil
				}
			}
		}
		if text := entryFor(file.text, version); text != "" {
			return text, path, nil
		}
	}
	return "", "", nil
}

// entryFor also accepts entries that omit the version's build metadata.
func entryFor(text, version string) string {
	entry := sectionFor(text, version)
	if bare, _, ok := strings.Cut(version, "+"); ok && entry == "" {
		entry = sectionFor(text, bare)
	}
	return entry
}

// existing returns the paths present at tag, in the order given. It
// distinguishes an absent changelog (normal) from a failed git command.
func (co checkout) existing(ctx context.Context, tag string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	files, err := co.git(ctx, append([]string{"ls-tree", "-z", "--name-only", tag, "--"}, paths...)...)
	if err != nil {
		return nil, fmt.Errorf("list changelogs: %w", err)
	}
	available := strings.Split(files, "\x00")
	return slices.DeleteFunc(paths, func(path string) bool { return !slices.Contains(available, path) }), nil
}

type changelogFile struct {
	raw  string
	text string // Markdown
}

func (co checkout) changelogFile(ctx context.Context, tag, path string) (changelogFile, error) {
	raw, err := co.showFile(ctx, tag, path)
	if err != nil {
		return changelogFile{}, fmt.Errorf("read %s: %w", path, err)
	}
	return changelogFile{raw: raw, text: changelogText(path, raw)}, nil
}

const cacheTTL = 30 * 24 * time.Hour

func (r *Resolver) cacheGet(ctx context.Context, key string, out any) bool {
	if r.Cache == nil {
		return false
	}
	payload, ok, err := r.Cache.Get(ctx, key, cacheTTL)
	if err != nil {
		r.logger().Debug("cache read failed", "err", err)
		return false
	}
	return ok && json.Unmarshal(payload, out) == nil
}

func (r *Resolver) cachePut(ctx context.Context, key string, value any) {
	if r.Cache == nil {
		return
	}
	payload, err := json.Marshal(value)
	if err == nil {
		err = r.Cache.Put(ctx, key, payload)
	}
	if err != nil {
		r.logger().Debug("cache write failed", "err", err)
	}
}

func (r *Resolver) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}
