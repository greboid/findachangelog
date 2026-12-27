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
	"CHANGELOG.md", "CHANGELOG", "Changelog.md",
	"CHANGES.md", "CHANGES",
	"HISTORY.md", "History.md",
	"NEWS.md", "NEWS",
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
	// Cache only content and source. The comparison and fallback depend on
	// the caller and can change between requests for the same tag.
	// A Git-only file result must not mask a higher-priority HTTP release.
	prefix := "findachangelog:v2:content:"
	if r.disableHTTP {
		prefix = "findachangelog:v2:git:"
	}
	key := prefix + name + "@" + to
	var result Result
	var err error
	if !r.cacheGet(ctx, key, &result) || result.Content == "" {
		result, err = r.fetchContent(ctx, rp, to)
		if result.Content != "" && err == nil {
			r.cachePut(ctx, key, result)
		}
	}
	if result.Content == "" {
		return link, err
	}
	if result.Source == SourceRelease {
		result.URL = rp.releasePage(to)
	} else {
		result.URL = link.URL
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
	if notesErr == nil && informative(notes, rp, tag) {
		return Result{Content: notes, Source: SourceRelease}, gitErr
	}
	if !fetched {
		return Result{}, errors.Join(gitErr, notesErr)
	}
	gitCtx, cancel := r.withTimeout(ctx)
	defer cancel()
	content, fileErr := co.changelog(gitCtx, tag, rp.dir)
	return Result{Content: content, Source: SourceFile}, errors.Join(gitErr, notesErr, fileErr)
}

func (co checkout) changelog(ctx context.Context, tag, dir string) (string, error) {
	var paths []string
	if dir = strings.Trim(dir, "/"); dir != "" {
		for _, name := range changelogFiles {
			paths = append(paths, dir+"/"+name)
		}
	}
	paths = append(paths, changelogFiles...)
	// Distinguish an absent changelog (normal) from a failed git command.
	files, err := co.git(ctx, append([]string{"ls-tree", "-z", "--name-only", tag, "--"}, paths...)...)
	if err != nil {
		return "", fmt.Errorf("list changelogs: %w", err)
	}
	available := strings.Split(files, "\x00")
	version := tag[strings.LastIndex(tag, "@")+1:]
	for _, path := range paths {
		if !slices.Contains(available, path) {
			continue
		}
		file, err := co.showFile(ctx, tag, path)
		if err != nil {
			return "", fmt.Errorf("read %s: %w", path, err)
		}
		if text := sectionFor(file, version); text != "" {
			return text, nil
		}
	}
	return "", nil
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
