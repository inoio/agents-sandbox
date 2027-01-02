# Non-Go tool versions

Dependabot manages exactly two ecosystems in this repo (`.github/dependabot.yml`): `gomod` and
`github-actions`. Every other pinned version is bumped by hand and can silently drift. Bump them
during [step 9](SKILL.md#9-post-release).

## Inventory

| Tool | Version | Pinned in |
|------|---------|-----------|
| Go | `1.27.5` | `.go-version` (source), `.agents-sandbox/Dockerfile` (`ARG GO_VERSION`), `.github/workflows/ci.yml` (`go-version-file: .go-version`) |
| golangci-lint | `2.16.0` | `Makefile` (`GOLANGCI_LINT_VERSION`), `.agents-sandbox/Dockerfile`, `.github/workflows/ci.yml` (`v2.16`) |
| gotestsum | `1.13.0` | `Makefile`, `.agents-sandbox/Dockerfile` |
| govulncheck | `v1.11.0` | `Makefile` (`GOVULNCHECK_VERSION`) |
| deadcode | `v0.54.0` | `Makefile` (`DEADCODE_VERSION`) |
| x/tools | `0.54.0` | `.agents-sandbox/Dockerfile` (`ARG XTOOLS_VERSION`) |
| gopls | `0.25.0` | `.agents-sandbox/Dockerfile` (`ARG GOPLS_VERSION`) |
| gomutants | `v0.7.5` | `Makefile` (`GOMUTANTS_VERSION`), `.agents-sandbox/Dockerfile` (`ARG GOMUTANTS_VERSION`) |
| actionlint | `v1.7.12` | `Makefile` (`ACTIONLINT_VERSION`) |
| zig | `0.17.1` | `Makefile` (`ZIG_VERSION`), `.agents-sandbox/Dockerfile`, `.github/workflows/ci.yml` |
| gh | `2.108.0` | `.agents-sandbox/Dockerfile` (`ARG GH_VERSION`) |
| plantuml | `1.2026.10` | `.agents-sandbox/Dockerfile`, `.github/workflows/pages.yml` |
| ast-grep-cli | `0.51.4` | `.agents-sandbox/Dockerfile` (`ARG AST_GREP_VERSION`) |
| operator-helper | `1.14.1` | `.agents-sandbox/Dockerfile` (`ARG OPERATOR_HELPER_VERSION`) |
| Node | `v24.24.0` | `internal/sandbox/image/dockerfile.go` (`nodeVersion`), `docs/runner-image.md`, `docs/recipes/opencode-plugin-dependencies.md`, `.operator-shared/specs/runner-image/image-composition.md` — see below |
| Docker Engine (in-VM) | `29.10.2` | `internal/sandbox/image/dockerfile.go` (`dockerVersion`), asserted in `internal/sandbox/image/build_test.go` and `dockerfile_test.go` |
| Docker Buildx | `v0.39.1` | `internal/sandbox/image/dockerfile.go` (`buildxVersion`), asserted in `internal/sandbox/image/dockerfile_test.go` |
| Docker Compose | `v5.8.1` | `internal/sandbox/image/dockerfile.go` (`composeVersion`), asserted in `internal/sandbox/image/dockerfile_test.go` |
| just-the-docs | `v0.10.0` | `docs/_config.yml` (`remote_theme`) |
| Ruby (docs) | `3.3` | `.github/workflows/pages.yml` (`ruby-version`) |
| Jekyll (docs) | `~> 4.3` | `docs/Gemfile` (other gems unpinned; no lockfile) |

A tool's version lives in more than one place; update every location in its row. Go is the exception: `ci.yml` reads
`.go-version` directly via setup-go's `go-version-file`, so `.go-version` is the single source there and cannot drift.
golangci-lint is pinned exactly in the `Makefile` and Dockerfile (`2.16.0`) but only to major.minor in `ci.yml` (`v2.16`) — keep them on the same minor.
Example pins in `docs/recipes/` are illustrative, not installed toolchain dependencies.

## zig pin

zig ships from `ziglang.org`, not GitHub releases — the `ziglang/zig` GitHub tags lag the version
the repo pins (the pin is `0.17.1` while the newest GitHub tag is `0.15.2`). Bump `ZIG_VERSION` from
the download index at `https://ziglang.org/download/`, not from `gh release list`.

## Node pin

Keep `nodeVersion` **below v25**. Node v25 and v26 tarballs carry a hard `DT_NEEDED` on
`libatomic.so.1`, which the managed base and most custom bases do not provide; on those bases the
npm-agent install fails and an image can be left with a `node`/`npx` that cannot start. The v24 LTS
line has no libatomic dependency on x86_64 or arm64. There is **no solution yet for custom bases**
that need node >= 25. Regression guard: `TestRenderDockerfileNpmAgentNodeRuns` (integration).
