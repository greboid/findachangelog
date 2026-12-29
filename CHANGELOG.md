# Changelog

## v0.0.5 - 2026-12-29

### Added

- `Crate` looks up Rust crates on crates.io. `Package` accepts the new `Cargo`
  ecosystem.

### Fixed

- The default tag message from `cargo-release` is no longer used as a changelog.

## v0.0.4 - 2026-12-29

### Fixed

- Release notes that only link to a changelog file in the repository, such as
  Trivy's, now give that file's entry for the version.
- Results from a changelog file now link to that file instead of a comparison.

## v0.0.3 - 2026-12-28

### Fixed

- Go modules whose path is a bare domain, such as `tailscale.com`, now resolve to
  their repository.

## v0.0.2 - 2026-12-28

### Breaking

- `Package` now takes an ecosystem and a package name instead of a `RepoRef`, and
  finds the repository from the registry.
- `RepoRef` is removed. Use the `WithRepo`, `WithDir` and `WithFallbackURL` lookup
  options instead.

### Added

- `NPMPackage` and `PyPIPackage` look up packages by their registry name.
- `Image` looks up the application release in a container image.
- `WithTagRewrite` converts versions to Git tags that do not resemble them.
- `GoModule` accepts lookup options.
- `WithMaxReleases` includes the releases between the two versions.
- `WithHost` configures trusted servers, with credentials for Git, release notes,
  packages and images, and optional private npm and Python registries.
- Release notes from private forges configured with `WithHost`.
- reStructuredText changelog files.
- Changelog files that only point to another file in the repository are followed.

## v0.0.1 - 2026-12-27

Initial release.

- Look up changelogs with `GoModule`, `Package`, `Repository` and `Release`.
- Uses the annotated Git tag, release notes from GitHub, Forgejo or Gitea, or a
  changelog file, and otherwise returns a comparison or fallback link.
- Render results as Markdown with a configurable length limit.
- Options for caching, timeouts, credentials, proxies, certificates and custom
  HTTP clients or Git commands.
