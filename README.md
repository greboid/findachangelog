# findachangelog

> [!CAUTION]
> An LLM wrote this code. I use this myself, but I can't guarantee how it will behave on your setup.

A Go library that finds the changelog for a new version of a Go module, npm or
Python package, Rust crate, container image or Git repository.

## Getting started

You need `git` installed.

```sh
go get g5d.dev/findachangelog
```

```go
var r findachangelog.Resolver

result, err := r.NPMPackage(ctx, "react", "18.2.0", "18.3.1")
if err != nil {
    slog.Warn("changelog lookup incomplete", "err", err)
}
fmt.Println(result.Markdown())
```

Give the version you're updating from, then the one you're updating to. You get
the changelog for the second. The first is used to link to a comparison, and can
be `""`.

## What you can look up

| Method | Name | Version |
|---|---|---|
| `GoModule` | `golang.org/x/mod` | `v0.44.0` |
| `NPMPackage` | `react` | `18.3.1` |
| `PyPIPackage` | `flask` | `3.0.3` |
| `Crate` | `serde` | `1.0.200` |
| `Image` | `ghcr.io/immich-app/immich-server` | `v1.120.0` |
| `Repository` | `codeberg.org/forgejo/forgejo` | `v16.0.4` (the Git tag) |

They all take the same arguments as the example above. There are two more:

- `Package` takes the ecosystem as an argument: `findachangelog.Go`, `NPM`,
  `PyPI` or `Cargo`.
- `Release` takes a repository URL and tags, or release notes you already have.

## What you get back

`result.Markdown()` returns a `## Changelog` section, or a line with a link if
there is no text. It is cut to about 2,000 bytes, with a link to the rest. Use
`result.MarkdownLimit(n)` for a different length, or `0` for everything.

To format it yourself, use `result.Content` for the text, `result.URL` for the
link and `result.Source` for where it came from. The first of these that exists
is used, except that release notes which only link to a changelog file in the
repository are replaced by that file's entry:

| `Source` | Found in |
|---|---|
| `SourceTag` | The Git tag's message |
| `SourceRelease` | Release notes on GitHub, Forgejo or Gitea |
| `SourceFile` | A changelog file in the repository (Markdown or reStructuredText) |
| `SourceCompare` | No text, only a link comparing the versions |
| `SourceFallback` | No text, only a link to the project |

A missing changelog is not an error. If something fails along the way, you get
the error **and** the best result that could still be found.

## Including every release in between

An update from 1.1 to 1.4 normally shows only the notes for 1.4. To include 1.2
and 1.3 as well, set the most releases you want to see:

```go
r, err := findachangelog.New(findachangelog.WithMaxReleases(10))
```

The newest is first. You may want a higher `MarkdownLimit` too. Both versions
need Git tags in the same style, such as `v1.1.0` and `v1.4.0`.

## When it finds the wrong thing, or nothing

The repository comes from what the package or image says about itself, which can
be missing or wrong. Docker's official images, for example, often name the
repository that builds the image instead of the application's. Some projects
also use unusual Git tags. You can correct both:

```go
result, err := r.Image(ctx, "postgres", "17.1-alpine", "17.2-alpine",
    findachangelog.WithRepo("https://github.com/postgres/postgres"),
    findachangelog.WithTagRewrite(`^(\d+)\.(\d+)`, "REL_${1}_${2}"),
)
```

- `WithRepo` sets the repository.
- `WithTagRewrite` turns a version into a Git tag using a regular expression.
  Here, `17.2-alpine` becomes `REL_17_2`. You don't need it for tags like
  `v1.2.3`, `1.2.3` or `name@1.2.3`, or for suffixes such as `-alpine`.
- `WithDir` sets the folder to check first for a changelog, for repositories with
  several packages.
- `WithFallbackURL` sets the link to use if nothing better is found.

These work with every method except `Repository` and `Release`.

## Private and self-hosted servers

Self-hosted servers must be listed before packages and images can use them. One
entry covers a server's repositories, release notes, packages and images:

```go
r, err := findachangelog.New(
    findachangelog.WithHost(findachangelog.Host{
        Name:  "git.example.org",
        Forge: findachangelog.ForgeGitea, // also for Forgejo
        Token: os.Getenv("FORGEJO_TOKEN"),
        Registries: []findachangelog.Registry{{
            Ecosystem: findachangelog.NPM,
            Path:      "/api/packages/myorg/npm",
            Prefix:    "@myorg/",
        }},
    }),
)
```

- Only `Name` is required. Leave out `Token` for public servers.
- `Forge` can also be `ForgeGitHub` or `ForgeGitLab`. Leave it out for other Git
  servers.
- `Registries` is only needed for private npm and Python packages. Names that
  start with `Prefix` are never looked up on the public registry.
- Private Rust registries are not supported, and crates are always looked up on
  crates.io. Use `WithRepo` for private crates.
- Forgejo and GitLab don't provide what is needed to look up Python packages. Use
  `WithRepo` for those.
- The token is sent only to that server, over HTTPS, and to the login service its
  image registry uses.

## Other settings

Pass any of these to `findachangelog.New`:

| Option | Use |
|---|---|
| `WithGitHubToken(token)` | Avoid GitHub's low limit for anonymous requests |
| `WithCache(cache)` | Remember results, using your own storage |
| `WithTimeout(d)` | Limit each step of a lookup (default 30 seconds) |
| `WithHTTPTimeout(d)` | Limit each HTTP request |
| `WithUserAgent(name)` | Identify your application |
| `WithProxy(url)` | Use a proxy for HTTP requests, but not Git |
| `WithTrustedCA(pem)` | Trust an extra certificate for HTTP requests, but not Git |
| `WithoutHTTP()` | Use only Git |
| `WithLogger(logger)` | Send log messages to your own `slog` logger |

To limit a whole lookup, use a context with a deadline. One resolver can be shared
between goroutines if your cache can.

The [package documentation](https://pkg.go.dev/g5d.dev/findachangelog) covers
everything else, including custom HTTP clients and Git commands.
