# Versioning

Josjis uses [Semantic Versioning](https://semver.org): `MAJOR.MINOR.PATCH`. The version lives in one file, [`internal/version/VERSION`](../internal/version/VERSION), and every version has an entry in [`CHANGELOG.md`](../CHANGELOG.md). A test fails if the two disagree.

## Which number changes

Before 1.0 (`0.y.z`) the API and data layout may still change, so:

| Change | Bump | Example |
|---|---|---|
| New feature, new screen, new endpoint, new action | MINOR | `0.2.0` → `0.3.0` |
| Anything that breaks existing use: an API, a CLI flag, a config or data format, a database migration that cannot be undone | MINOR (and say so in the changelog) | `0.3.0` → `0.4.0` |
| Bug fix, security fix, performance or internal change with the same behaviour | PATCH | `0.3.0` → `0.3.1` |

From `1.0.0` on:

| Change | Bump |
|---|---|
| Breaking change to the API, CLI, configuration or data format | MAJOR |
| New backward-compatible feature | MINOR |
| Backward-compatible fix | PATCH |

`1.0.0` is the first release that has been security reviewed and tested on real servers, with a stable API.

Changes that do not touch the program (documentation, CI, repository files) do not change the version.

## Releasing

1. Move the changelog entry to the release date and make sure `VERSION` matches it.
2. Tag the commit `v` plus the version, for example `v0.3.0`, and push the tag.
3. The release workflow refuses to publish if the tag and `VERSION` differ, then builds the binaries, checksums and provenance.
