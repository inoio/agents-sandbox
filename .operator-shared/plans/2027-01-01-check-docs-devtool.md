---
description: 'Design for porting ci/check-docs.sh to devtool check-docs (internal/devtool/docscheck) with Goldmark and Go AST parsing on top of PR #1751.'
read_if: 'Implementing or reviewing devtool check-docs, the docs link/style gate, or its parser-based Markdown/Go link, slug, and terminology semantics.'
---

# Port `ci/check-docs.sh` to `devtool check-docs`

Stacked on PR #1751 (`chore/port-ci-guards`). This replaces the last doc-checking shell script with a devtool
subcommand and adds a small wrapper command so `make docs-linkcheck` runs one command. The ported `check-docs`
checker and the existing `docs-examples` checker each stay callable standalone; the wrapper composes them.

## Goal

Move the documentation link, fragment, anchor, and terminology gate from `ci/check-docs.sh` into
`internal/devtool/docscheck` exposed as `devtool check-docs`, using the repository's existing Goldmark dependency
for Markdown and Go's standard parser/AST for Go sources. Delete `ci/check-docs.sh` and point the Make target and
fixture harness at the devtool command without changing the checks the gate enforces.

## Decisions

- **Commands and packages:** `devtool check-docs` in `cmd/devtool/check_docs.go` over
  `internal/devtool/docscheck`; the existing `devtool docs-examples` command over `internal/docsexamples` stays
  unchanged and standalone; a new `devtool docs-linkcheck` command in `cmd/devtool/docs_linkcheck.go` is the wrapper.
  The `check-docs` harness keeps its `test/scripts/check_docs_test.go` name and target `docs-linkcheck-test`.
- **Scope:** `devtool check-docs` replaces `ci/check-docs.sh` only. It does not call `docsexamples.Check`; the wrapper
  calls both checkers in-process (no shell-out) and keeps each one independently callable. `make docs-linkcheck` runs
  only `./scripts/devtool.sh docs-linkcheck`; `docs-linkcheck-test` still selects `CheckDocs|DocsExamples`.
- **Output contract (`check-docs`):** devtool-style streams. The prefix changes from `docs:` to `check-docs:`.
  - Clean: stdout `check-docs: all internal links are valid\n`, exit 0.
  - Violations: each violation on stderr as `check-docs: <rel>:<line>: <message>\n`; stdout
    `check-docs: N violation(s) found\n`; exit 1.
  - Internal failure (walk/read/Go parse error): stderr `check-docs: <error>\n`, no summary/success line, exit 1.
  - Usage error: stderr diagnostic plus `usage: check-docs [ROOT]`, exit 2; `-h`/`--help` prints help to stdout, exit 0.
- **Wrapper (`docs-linkcheck`):** accepts the same `[ROOT]` argument/root-selection and help/usage rules with the
  `docs-linkcheck:` prefix, then runs `check-docs` and `docs-examples` in-process in that order. Both always run,
  each writing its own existing stdout/stderr contract; the wrapper exits 0 only when both exit 0, otherwise 1
  (usage errors exit 2 before either runs). A clean wrapper run therefore prints both success lines:
  `check-docs: all internal links are valid` and `docs-examples: ok`.
- **Root selection:** explicit `ROOT` argument, else `DEVTOOL_REPO_ROOT`, else the current working directory. A
  working-directory error prints `check-docs: cannot determine working directory: <err>` and exits 2.
- **Parser-based rewrite:** use `github.com/yuin/goldmark` (already a module dependency, used by
  `internal/docsexamples`) and `go/parser` + `go/ast` + `go/token`. This intentionally re-baselines edge semantics
  compared with the bash regex/awk scanners: Markdown code blocks/code spans are skipped structurally, reference
  links are resolved by the parser, unused reference definitions are not checked, headings are slugged from parsed
  inline text, and Go doc links are extracted from real AST calls/string literals rather than raw text. All existing
  fixture cases keep their verdicts; diagnostics continue to name file, line, fragment, and target page.
- **File discovery:** root-level regular `*.md` files; regular `*.md` files under `docs/` recursively excluding the
  `superpowers`, `_site`, and `vendor` subtrees; regular `*.go` files under `cmd/` and `internal/` recursively
  (tests included). Files are processed in sorted slash-path order; missing `docs/`, `cmd/`, or `internal/` trees are
  empty, while unreadable files/directories return an error.

## Markdown model

Parse each Markdown file with `goldmark.DefaultParser()` after two line-preserving preprocessing steps:

1. **Front matter:** if line 1 matches `^---[ \t]*$`, blank lines through the next matching `---` (or EOF),
   preserving newlines and line numbers.
2. **Jekyll links:** rewrite Markdown link destinations containing `{% link <path> %}` or
   `{% link <path> %}#<anchor>` by wrapping the destination in `<...>` so Goldmark parses them as standard link
   destinations. The extraction logic sees the unwrapped `{% link ... %}` destination and applies the same Jekyll
   rules as before. Preprocessing adds no newlines, so parsed positions map directly to source lines.

AST-derived data per page:

- **Links:** `*ast.Link`, `*ast.Image`, and `*ast.AutoLink` nodes in document order, with the 1-based source line of
  the node's position and its destination/URL. Reference-style links resolve to their definitions; a definition is
  validated at each use site, not on its own line; unused definitions are not checked. Links inside fenced/indented
  code blocks and code spans are naturally absent.
- **Heading anchors:** all `*ast.Heading` nodes, using Goldmark's visible heading text (`heading.Text(source)`,
  post-inline, so backticks/emphasis/link destinations are resolved) to mirror kramdown's `raw_text`. A trailing
  declared id `{#id}` (allowing spaces/tabs before `{` and around `#`) is honoured verbatim and does not advance the
  duplicate counter. Otherwise slug = lowercase, keep only ASCII `[A-Za-z0-9_-]`, spaces/tabs to `-`; duplicate slugs
  in a page get `-1`, `-2`, …; an all-punctuation heading keeps the empty-first/id `-1`-on-duplicate behaviour.
- **Explicit HTML anchors:** from AST raw-HTML/HTML-block source only (never code blocks/spans), every tag matching
  `<[a-zA-Z][^>]*[ \t]id="([^"]+)"` contributes its non-empty id.
- **Visible prose lines:** per source line, visible text assembled from AST text/string nodes; exclude code blocks,
  code spans, raw HTML markup, and autolink URL nodes. Visible link labels are included. Terminology runs on these
  lines after scrubbing `https?://\S+`; front matter is absent because it was blanked before parsing.

## Link and fragment rules

External targets (`http://`, `https://`, `mailto:`, `tel:`, `ftp://`) are skipped except links under
`https://inoio.github.io/agents-sandbox/` (reuse `docslink.BaseURL`).

**Root-level Markdown (`root` mode):**

- `#anchor` targets are ignored (GitHub renders root-file anchors, not kramdown).
- Site links validate through the rendered-site-link handler below.
- Targets containing `{% link` report `{% link %} tags only work under docs/; use a rendered docs html link`.
- `docs`, `docs/*`, `/docs`, `/docs/*` report `docs link '<target>' must be a rendered html link (<SITE_BASE>/...)`.
- Other leading-slash targets report `internal link '<target>' must be relative (no leading slash)`.
- Otherwise the path before `#` must exist under the repository root; otherwise
  `link target '<path>' does not exist`.

**Docs Markdown (`docs` mode):**

- Site links validate through the rendered-site-link handler.
- Jekyll-style destinations (`{% link <path> %}` optionally `#<anchor>`) validate the path relative to `docs/`.
  A leading-slash path reports `{% link %} path '<path>' must be relative (no leading slash)`. A
  `diagrams/*.svg` path is checked as its `.puml` source. A non-existent path reports
  `{% link %} target '<path>' does not exist`. A `.md` target validates its fragment against that page with label
  `docs/<path>`.
- `#anchor` validates against the current page.
- Anything else reports `internal link '<target>' must use a Jekyll {% link %} tag`.

**Rendered site links:**

Strip `BaseURL + "/"`, split the first `#` into path and fragment. Empty path maps to `docs/index.md`; a path ending
`/` maps to `docs/<path>index.md`; otherwise strip a trailing `.html` and append `.md`. Missing source reports
`docs html link '<target-or-path>' has no source index page` for index/directory links (`<target>` for empty path,
`<path>` for directory path) or `docs html link '<mapped-path>' does not exist` for page links. Existing pages
validate the fragment.

**Fragment validation:** an empty fragment passes; a non-empty fragment must equal a heading slug or explicit HTML
anchor on the target page, else report `fragment '<anchor>' matches no heading in <label>` (label `docs/<rel>`,
e.g. `docs/index.md`, `docs/install.md`, `docs/configuration/index.md`; the current relative path for in-page
anchors).

## Go source links

Parse each `*.go` under `cmd/` and `internal/` with `go/parser.ParseFile`. A parse error aborts the check with an error
(the CLI prints it and exits 1); comments are not scanned as doc-link sources.

Extract two shapes from the AST:

1. Calls whose callee is identifier `SectionURL` or a selector with name `SectionURL`, with exactly two string-literal
   arguments (interpreted or raw, unquoted). Accept values matching `^[A-Za-z0-9/._-]+$` for page and
   `^[A-Za-z0-9._-]+$` for anchor; ignore other calls. Report at the call's line.
2. Any string literal containing a literal
   `https://inoio.github.io/agents-sandbox/<page>.html#<anchor>` match (same allowed character classes). Report at
   the match's line (literal start line plus newlines before the match inside the literal).

Each extracted `(page, anchor)` checks `docs/<page>.md`: missing page reports
`<rel>:<line>: doc link points at missing page docs/<page>.md`; otherwise validate the fragment against that page.
Go targets in one file are ordered by line, then page, then anchor.

## Terminology rules

Run over visible prose lines of the same docs Markdown files (root Markdown is not checked). Per source line, after
scrubbing `https?://\S+`, emit at most one violation per rule in this order (case-insensitive except the legacy
prefix check):

- word `harness` (ASCII word boundaries `[^A-Za-z0-9_]`): `terminology: "harness" is internal vocabulary; use "agent"`
- `OPENCODE_SANDBOX_`: `terminology: the OPENCODE_SANDBOX_ prefix was removed; use AGENTS_SANDBOX_`
- word `simply`, `easy`, or `quickly`, or substring `let's`:
  `terminology: avoid the filler words "simply", "easy", "quickly", and "let's"`
- word `above` or `below`: `terminology: do not use positional "above"/"below"; name the section`

Violations are reported as `<rel>:<line>: <message>`. Code blocks, code spans, URLs, HTML attributes/markup, and
front matter are excluded by construction.

## Standalone and wrapper commands

- `devtool check-docs [ROOT]`: runs only `docscheck.Check`; standalone callers keep its link/style exit and output.
- `devtool docs-examples [ROOT]`: unchanged; runs only `docsexamples.Check` and keeps its `docs-examples: ok` /
  `docs-examples: N violation(s)` output.
- `devtool docs-linkcheck [ROOT]`: wrapper command. It parses/validates its own arguments and root once, invokes the
  `check-docs` and `docs-examples` command runners in-process with the resolved root, prints their outputs unchanged,
  and returns non-zero if either failed (running both even when the first fails). It does not duplicate either
  checker's logic.

## Ordering

`docscheck.Check` returns violations in stable order: root Markdown link checks (sorted files), docs Markdown link
checks (sorted files, link nodes in source order), Go link checks (sorted files, targets ordered by line/page/anchor),
then terminology (sorted docs files, by line, rule order above). The wrapper runs the whole `check-docs` command
before the whole `docs-examples` command.

## Implementation shape

- `internal/devtool/docscheck/docscheck.go`: `Violation` (`Path`, `Line`, `Message`, `String() string`), `Check(root
  string) ([]Violation, error)`, file discovery, checker state, link/Jekyll/rendered-site/fragment validation. It
  does not import `internal/docsexamples`.
- `internal/devtool/docscheck/markdown.go`: front-matter blanking, Jekyll destination rewriting, Goldmark parse,
  link/heading/anchor/visible-text extraction and slug generation.
- `internal/devtool/docscheck/terminology.go`: terminology scanning over visible lines.
- `internal/devtool/docscheck/golinks.go`: Go AST extraction and target validation.
- `internal/devtool/docscheck/main_test.go`: fail-fast mocks `TestMain`.
- `cmd/devtool/check_docs.go`: help, argument parsing, root selection, writers, exit codes; `checkDocs` seam over
  `docscheck.Check`.
- `cmd/devtool/docs_linkcheck.go`: wrapper command help/argument parsing/root resolution and in-process composition of
  the checker command runners; `cmd/devtool/docs_examples.go` stays unchanged.
- Unit tests are split by unit (`docscheck_test.go`, `markdown_test.go`, `terminology_test.go`, `golinks_test.go`);
  CLI tests in `cmd/devtool/check_docs_test.go` and `cmd/devtool/docs_linkcheck_test.go`; fixture parity in
  `test/scripts/check_docs_test.go` through `RunDevtool` (including the wrapper).

## Wiring and docs

- Delete `ci/check-docs.sh`.
- `Makefile`: `docs-linkcheck` runs only `./scripts/devtool.sh docs-linkcheck`;
  `docs-linkcheck-test` still runs `CheckDocs|DocsExamples`, and both underlying commands stay registered for direct
  use.
- `internal/devtool/changed/changed.go`: remove the `ci/check-docs.sh` exact entry; map
  `internal/devtool/docscheck/*` to `docs-linkcheck` and `docs-linkcheck-test` (the generic Go targets still apply).
  `cmd/devtool/check_docs.go`/test and `cmd/devtool/docs_linkcheck.go`/test get `docs-linkcheck-test` from the
  generic `cmd/devtool/*.go` case and `docs-linkcheck` from the `cmd/*.go` rule. Update
  `internal/devtool/changed/changed_test.go` and `test/scripts/changed_targets_test.go`.
- Update active docs: `AGENTS.md`, `.operator-shared/specs/ci/quality-gates.md`,
  `.operator-shared/specs/testing/shell-script-harnesses.md`, `.operator-shared/index/cmd.md`,
  `.operator-shared/index/tooling.md`, `.operator-shared/specs/onboarding/onboarding.md`, and the `check-docs.sh`
  analogy in `.operator-shared/specs/release/darwin-cross-compile.md` (switch to `ci/check-changelog.sh` or the new
  Go checker). Leave historical plans and the mined `.agents/skills/correctness-review/corpus.tsv` untouched.
- Add `changelog.d/<PR>.changed.md` when the implementation PR is opened.

## Non-goals

- Merging the two checkers' logic or removing either standalone command; the wrapper only composes them.
- Rendered-HTML link validation (still needs Ruby/Jekyll), non-ASCII heading slugs, or validating root-file same-page
  anchors on GitHub's slugger.
- Porting `ci/event-base.sh` or the remaining shell gates.
- Preserving bash scanner quirks (duplicate reports for reference definitions, checking links inside code fences,
  scanning Go comments).

## Acceptance

- `go test ./internal/devtool/docscheck ./cmd/devtool -run 'CheckDocs|Markdown|Terminology|GoLinks|TestRunRootHelp|TestRegistry'`
- `make docs-linkcheck`, `make docs-linkcheck-test`, `make brain-check`; `devtool check-docs` and
  `devtool docs-examples` still work standalone.
- `make check` on the final head; `git ls-files ci/check-docs.sh` empty.
