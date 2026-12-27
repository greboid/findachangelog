# findachangelog

> [!CAUTION]
> An LLM wrote this code. I use this myself, but I can't guarantee how it will behave on your setup.

Find the changelog for one release of a Go module, Git repository or package
such as an npm dependency. Use the full text or render it as Markdown.

```sh
go get g5d.dev/findachangelog
```

```go
var r findachangelog.Resolver

result, err := r.GoModule(ctx, "golang.org/x/mod", "v0.43.0", "v0.44.0")
if err != nil {
    slog.Warn("changelog lookup incomplete", "err", err)
}
fmt.Println(result.Markdown())
```

## Choosing a lookup

All four methods return `(findachangelog.Result, error)`. `to` selects a single
release. `from` is optional (pass `""`) and is used only for comparison links,
not to collect all releases in a range.

- `GoModule` takes a module path and raw Git tags, as above.
- `Repository` takes a host and repository path, not a clone URL.
- `Package` takes a Git remote and bare versions. It probes for `v1.2.3`,
  `1.2.3`, then `name@1.2.3`. `Dir` is searched before the repository root.
- `Release` takes a known repository URL, forge and tags. If you already have
  the release notes, set `Notes` to bypass Git and HTTP entirely.

```go
result, err := r.Repository(ctx, "codeberg.org/forgejo/forgejo", "v16.0.3", "v16.0.4")

result, err = r.Package(ctx, findachangelog.RepoRef{
    URL:         "git+https://github.com/facebook/react.git",
    Dir:         "packages/react",
    Name:        "react",
    FallbackURL: "https://www.npmjs.com/package/react/v/18.3.1",
}, "18.2.0", "18.3.1")

result, err = r.Release(ctx, findachangelog.Upstream{
    Web:     "https://github.com/golang/mod",
    Forge:   findachangelog.ForgeGitHub,
    FromTag: "v0.43.0",
    ToTag:   "v0.44.0",
})
```

## Results and errors

`result.Content` is the selected text without an added heading or display
limit. `result.URL` is the release, comparison or fallback link. `result.Source`
identifies what was found, in priority order:

1. `SourceTag`: an annotated tag message that says more than the release name.
2. `SourceRelease`: release notes from GitHub, Forgejo or Gitea.
3. `SourceFile`: the matching changelog entry at the tag.
4. `SourceCompare`: a link comparing the two tags.
5. `SourceFallback`: a module, repository, release or caller-provided link.

The last two have empty `Content`. Missing notes aren't an error. If a Git or
HTTP operation fails, the resolver tries the remaining sources and returns
**both** the best result and the error. For example, a failed Git fetch can
still yield `SourceRelease` over HTTP. Use `errors.Is` to check for context
cancellation or deadline expiry.

`result.Markdown()` adds a `## Changelog` heading and limits content to 2,000
bytes, with a link when truncated. Link-only results render as `Changelog: <url>`.
Use `result.MarkdownLimit(n)` for a different byte limit or `MarkdownLimit(0)`
for the full text.

## Configuration

The zero-value `Resolver` uses the `git` executable and `http.DefaultClient`.
Use `New` to customise it with functional options, or set the public fields
directly. `New` returns an error for invalid configuration.

```go
r, err := findachangelog.New(
    findachangelog.WithUserAgent("mybot/1.0"),
    findachangelog.WithGitHubToken(os.Getenv("GITHUB_TOKEN")),
    findachangelog.WithForgejo("git.example.org", os.Getenv("FORGEJO_TOKEN")),
    findachangelog.WithHTTPTimeout(10*time.Second),
    findachangelog.WithTimeout(45*time.Second),
)
if err != nil {
    return err
}
```

`WithTimeout` limits each lookup stage (default 30 seconds). `WithHTTPTimeout`
limits each HTTP request including redirects and reading the response. The
shorter limit wins. Use a context deadline to bound the whole operation.

### HTTP and credentials

- `WithForgejo(host, token)` recognises a Forgejo or Gitea host. Supply a host
  without a scheme, optionally with a port. Use `""` for anonymous access.
  Tokens are sent only to that exact host over HTTPS. `WithGitHubToken` targets
  the GitHub API. Both apply to release requests, not `go-import` metadata.
- `WithAuthRequest` allows custom release authentication. The callback runs on
  redirects too, so check the scheme and host before adding credentials.
- `WithProxy("http://proxy.example.org:8080")` and `WithTrustedCA(caPEM)`
  configure a proxy and add trusted certificates from PEM bytes. Existing
  trusted roots are retained. `WithTrustedCA` can be repeated.
- `WithHTTPClient(client)` supplies a custom client. Options apply regardless
  of order without changing the original client. Proxy and CA options require
  a standard `*http.Transport` or a nil transport.
- `WithoutHTTP()` skips release APIs and `go-import` discovery. Git may still
  use the network. HTTP settings do not affect Git; use `WithGitCommand` to
  customise Git invocations or supply Git credentials.

### Caching and concurrency

`WithCache` accepts a `Cache` implementing `Get` and `Put`. Cache failures are
logged at debug level rather than returned. `WithLogger` sets the `slog` logger.
A configured resolver can be shared across goroutines if its fields remain
unchanged and its cache and callbacks are safe for concurrent use.
