---
description: 'TDD implementation plan for porting ci/check-docs.sh to devtool check-docs (internal/devtool/docscheck) on top of PR #1751.'
read_if: 'Executing the check-docs devtool port: Goldmark Markdown model, link/fragment rules, terminology, Go AST links, CLI, RunDevtool harness, wiring and docs.'
---

# Port `ci/check-docs.sh` to `devtool check-docs` — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace `ci/check-docs.sh` with `internal/devtool/docscheck` + `devtool check-docs`, preserving the doc gate's link, fragment, anchor, and terminology checks through a parser-based implementation, and add a `devtool docs-linkcheck` wrapper command so `make docs-linkcheck` runs one command while both checkers stay callable standalone.

**Architecture:** `internal/devtool/docscheck` parses Markdown with Goldmark (line-preserving front-matter blanking and Jekyll-destination wrapping) and Go sources with `go/parser`/`go/ast`, validates links and fragments against a cached page model, and scans AST-visible prose for terminology. `cmd/devtool/check_docs.go` owns the standalone check-docs CLI; `devtool docs-examples` stays the standalone example checker; `cmd/devtool/docs_linkcheck.go` is a wrapper that resolves the root and runs both command runners in-process, preserving their outputs and running both even when the first fails.

**Tech Stack:** Go stdlib (`go/parser`, `go/ast`, `go/token`, `regexp`, `os`, `filepath`, `strconv`), `github.com/yuin/goldmark` v1.8.8 (existing dependency), `internal/docslink.BaseURL`, existing `test/scripts` `RunDevtool` harness.

**Spec:** `.operator-shared/plans/2027-01-01-check-docs-devtool.md`

## Global Constraints

- Commands: standalone `devtool check-docs [ROOT]` over `internal/devtool/docscheck`, unchanged standalone `devtool docs-examples [ROOT]`, and wrapper `devtool docs-linkcheck [ROOT]`. All three use root precedence explicit arg > `DEVTOOL_REPO_ROOT` > working directory.
- `-h`/`--help` anywhere prints help to stdout and exits 0; unknown flag prints `<cmd>: unknown flag: <arg>` plus `usage: <cmd> [ROOT]`, exit 2; extra positional prints `<cmd>: unexpected argument: <arg>` plus usage, exit 2; working-directory failure prints `<cmd>: cannot determine working directory: <err>`, exit 2.
- Streams (`check-docs`): violations to stderr one per line as `check-docs: <rel>:<line>: <message>`; stdout `check-docs: N violation(s) found` on violations (exit 1); clean stdout `check-docs: all internal links are valid` (exit 0); internal error stderr `check-docs: <err>` with no summary/success, exit 1.
- Wrapper (`docs-linkcheck`): resolves/validates root once with its own `docs-linkcheck:` usage errors, then runs `check-docs` and `docs-examples` in-process in that order with the resolved root, preserving each command's streams/messages; runs both even if the first fails; returns 0 only if both return 0, otherwise 1.
- `devtool check-docs` must not import `internal/docsexamples`; `devtool docs-examples` stays unchanged; neither command shells out.
- Use `docslink.BaseURL` (`https://inoio.github.io/agents-sandbox`); no duplicate base constant.
- Markdown via `goldmark.DefaultParser()`; Go via `go/parser` + `go/ast`; no shell-outs, no `os/exec`, no regex scan of raw Go source for links.
- Root Markdown: regular `*.md` files at repo root only. Docs Markdown: regular `*.md` under `docs/` excluding `docs/superpowers`, `docs/_site`, `docs/vendor`. Go: regular `*.go` under `cmd/` and `internal/`, tests included. Sorted slash paths; missing `docs`/`cmd`/`internal` trees are empty.
- Exact legacy message text is preserved (minus the old `docs: ` prefix); fragment message is `fragment '<anchor>' matches no heading in <label>`; missing Go page is `<rel>:<line>: doc link points at missing page docs/<page>.md`.
- Delete `ci/check-docs.sh`; do not add `check-docs` or `docs-linkcheck` to `cancellationAwareCommands`/`commandHonorsCancellation`; both have `cancelsChildrenOnSignal: false`.
- Do not touch historical plan documents or `.agents/skills/correctness-review/corpus.tsv`.

## Review Focus

- Jekyll link preprocessing must not change line numbers or parse non-destination text; a link to `{% link p.md %}#a`, images, and leading-slash Jekyll paths resolve correctly.
- Goldmark AST handling: links inside code blocks/code spans are ignored; reference definitions validate at use sites only; declared heading ids skip duplicate counting; raw-HTML anchors ignore fenced code; front matter `#` lines are not headings.
- Stream/exit contract: violations stderr only, summary stdout only, clean success stdout, parse/walk/read errors exit 1 without a success line, usage errors exit 2.
- Wrapper behavior: `docs-linkcheck` runs both checks even when check-docs fails; check-docs and docs-examples remain independently callable with their existing output contracts; wrapper usage errors exit 2 without running either; wrapper exits 1 when either fails.
- Go AST extraction: unqualified and package-qualified `SectionURL` calls work across lines and multiple per line; `mySectionURL` and commented calls/URLs are ignored; raw-string literal URLs report the right line; parse errors abort with the parser error.
- Terminology is evaluated per source line over visible AST text only: code spans/blocks, URLs, HTML markup, and front matter excluded; link labels and emphasis-split words included; at most one diagnostic per rule per line.

---

### Task 1: Markdown page parser

**Files:**
- Create: `internal/devtool/docscheck/markdown.go`
- Create: `internal/devtool/docscheck/markdown_test.go`
- Create: `internal/devtool/docscheck/main_test.go`

**Interfaces:**
- Consumes: `github.com/yuin/goldmark`, `github.com/yuin/goldmark/ast`, `github.com/yuin/goldmark/text`.
- Produces:
  - `type markdownLink struct { Line int; Target string }`
  - `type lineText struct { Line int; Text string }`
  - `type parsedMarkdown struct { Links []markdownLink; Anchors map[string]struct{}; VisibleLines []lineText }`
  - `func parseMarkdown(content string) parsedMarkdown`

- [ ] **Step 1: Write failing parser tests**

In `markdown_test.go`, add table/subtests:

- `TestParseMarkdownLinks`: ordinary inline links to `url`, images with alt text, a link with a `"title"`, angle/titled destination, balanced-paren destination `foo(1).md`, Jekyll destination `{% link install.md %}` and `{% link install.md %}#install` (destination unwrapped, line preserved), used full/shortcut reference links resolve to destination, unused reference definition is not a link, links inside fenced code, indented code, and inline code are absent. Assert 1-based line numbers for one link per line, multiple links on one line, and a link broken across lines.
- `TestParseMarkdownHeadingsAndAnchors`: slug cases for plain, backticked (`## \`agents-sandbox doctor\` fails` → `agents-sandbox-doctor-fails`), emphasis (`## **Bold** x` → `bold-x`), reference link label (`## [Foo][dest] bar` → `foo-bar`), duplicates (`foo`, `foo-1`, `foo-2`), declared id (`## Foo {#bar}` yields `bar` only and does not consume `foo` uniqueness), dash/digit/underscore headings, six-hash heading recognized and seven-hash ignored, front-matter `#` line ignored, explicit `<a id="docker-not-running"></a>` anchor collected, raw HTML anchor inside a fence ignored.
- `TestParseMarkdownVisibleLines`: prose text lines returned with source line numbers; code spans, fenced/indented/tilde fences, nested longer fences, raw HTML markup/attributes, autolink URL text, and front matter excluded; link labels and emphasis text included; text split across inline nodes on the same line merged.
- `main_test.go`: `TestMain` calling `mocks.InitFailFastMocks(m)` (same as other `internal/devtool` packages).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/docscheck -run 'TestParseMarkdown' -v`
Expected: FAIL because the package and functions do not exist.

- [ ] **Step 3: Implement `parseMarkdown`**

In `markdown.go`: blank YAML front matter lines (first line matching `^---[ \t]*$` through next match or EOF) while retaining `\n`; rewrite Jekyll destinations via regex `\]\(\s*(\{% link [^}]*\}[^)\s]*)\s*\)` by wrapping the captured destination in angle brackets; parse with `goldmark.DefaultParser().Parse(text.NewReader(source))`; compute line starts from the transformed source; walk AST:

- `*ast.Link`, `*ast.Image`: append `{Line: lineOf(node.Pos()), Target: string(Destination)}`.
- `*ast.AutoLink`: append `{Line: lineOf(node.Pos()), Target: string(node.URL(source))}`.
- `*ast.Heading`: derive visible text with `heading.Text(source)`; detect trailing declared id `\{[ \t]*#([^}]*)\}[ \t]*$` (verbatim, no duplicate counter); otherwise slug by lowercasing, keeping ASCII `[A-Za-z0-9_-]` plus space/tab, mapping space/tab to `-`, and applying `-1`, `-2`, … on duplicates via `map[string]int`; add non-empty anchor to `Anchors` (keep `-1` duplicate behaviour for empty slug).
- Raw HTML (`*ast.RawHTML` segments and `*ast.HTMLBlock` lines): apply `<[a-zA-Z][^>]*[ \t]id="([^"]+)"` and add non-empty ids.
- `*ast.Text` / `*ast.String`: append segment text to per-line visible text using the node's source offset; return AST walk `ast.WalkSkipChildren` for `*ast.CodeSpan`, `*ast.FencedCodeBlock`, `*ast.CodeBlock`, `*ast.RawHTML`, `*ast.HTMLBlock`, and `*ast.AutoLink`.

Sort `Links` by source walk order (document order), `VisibleLines` by line with only non-empty lines.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/docscheck -run 'TestParseMarkdown' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/docscheck
git commit -m "add docscheck markdown parser"
```

---

### Task 2: Link, fragment, and site-link validation

**Files:**
- Create: `internal/devtool/docscheck/docscheck.go`
- Create: `internal/devtool/docscheck/docscheck_test.go`

**Interfaces:**
- Consumes: `parseMarkdown`, `markdownLink`, `parsedMarkdown`.
- Produces:
  - `type Violation struct { Path string; Line int; Message string }`
  - `func (v Violation) String() string` returning `<Path>:<Line>: <Message>` (or `<Path>: <Message>` is not used; all violations have line)
  - `func Check(root string) ([]Violation, error)`
  - unexported checker/cache helpers for file discovery, page anchors, rendered site links, Jekyll links, and fragment validation.

- [ ] **Step 1: Write failing package tests**

Create a fixture builder in `docscheck_test.go` matching the harness fixture: root `README.md`, `CONTRIBUTING.md`, `docs/introduction.md`, `docs/install.md`, `docs/configuration/index.md`, `docs/configuration/launcher.md`, `docs/diagrams/arch.puml`, `docs/troubleshooting.md`. Cover via `Check(root)`:

- valid fixture returns no violations, nil error;
- root docs markdown link and leading-slash docs link report `must be a rendered html link`; root broken HTML page link reports `does not exist`; broken directory link reports `no source index page`; root title/reference links; root broken relative link; root leading-slash non-docs link; root same-file `#anchor` ignored; external links ignored; ignored `docs/_site`, `docs/vendor`, `docs/superpowers` trees;
- docs plain relative link reports `must use a Jekyll {% link %} tag`; broken and leading-slash Jekyll links; diagram `.svg` maps to `.puml`; diagram `#fragment` ignored;
- rendered site link resolves/doesn't resolve page and fragment, including `#anchor` media/base cases; Jekyll cross-page fragment resolves/fails; docs in-page `#anchor` resolves/fails;
- site links in docs and root validate sources `docs/index.md`, `docs/<dir>/index.md`, `docs/<page>.md`; missing pages report exact messages;
- file ordering and violation order are deterministic; missing `docs/` tree is not an error; root read error returns an error.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/docscheck -run 'TestCheck' -v`
Expected: FAIL because `Check` and `Violation` do not exist.

- [ ] **Step 3: Implement discovery and Markdown checks**

In `docscheck.go`: discover root Markdown (regular `*.md` directly under root), docs Markdown (walk `docs/`, skip ignored directory names, regular `*.md`, sort slash paths), and a `checker` with `root`, `docsDir`, `pages map[string]parsedMarkdown` cache (`func (c *checker) page(rel string) (parsedMarkdown, error)` reading and parsing a cache-relative docs path). For each root file parse and validate links in `root` mode; for each docs file parse and validate in `docs` mode. Reuse `docslink.BaseURL`.

Implement `emitLink` equivalent (skip `http://`, `https://`, `mailto:`, `tel:`, `ftp://` except `BaseURL+"/"`), exact root/docs case order, rendered-site-link mapping and messages, Jekyll path/fragment extraction (`{% link <path> %}` plus optional `#<fragment>`, single trailing space before `%}` stripped like the old script), `.svg` → `.puml`, `os.Stat` existence checks, and fragment lookup against `page.Anchors` with label construction. In this task `Check` returns root/docs link violations only; Go and terminology passes arrive in Tasks 3–4.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/docscheck -run 'TestCheck' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/docscheck/docscheck.go internal/devtool/docscheck/docscheck_test.go
git commit -m "add docscheck markdown link validation"
```

---

### Task 3: Terminology check

**Files:**
- Create: `internal/devtool/docscheck/terminology.go`
- Create: `internal/devtool/docscheck/terminology_test.go`
- Modify: `internal/devtool/docscheck/docscheck.go`

**Interfaces:**
- Consumes: `parsedMarkdown.VisibleLines`, `lineText`, `Violation`.
- Produces: `func checkTerminology(rel string, lines []lineText) []Violation` (unexported; report messages as specified).

- [ ] **Step 1: Write failing terminology tests**

In `terminology_test.go` cover unit cases over `visibleLines` and end-to-end via `Check`:

- `harness` in prose flags with exact message; `harness` inside inline code, fenced code (including nested four-backtick and blockquoted fences), URL, and HTML attribute is ignored; `OPENCODE_SANDBOX_` flags outside code, including in `docs/deprecations.md` and `docs/install/upgrading.md`; filler words `simply`, `easy`, `quickly`, and `Let's begin.` flag; `above`/`below` flag; words inside code spans and URLs pass; one message per rule per line (e.g. `harness simply above` produces three lines? one each rule); line numbers match source; front matter ignored; root `README.md` not terminology-checked.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/docscheck -run 'Terminology' -v`
Expected: FAIL because `checkTerminology` is missing and `Check` does not call it.

- [ ] **Step 3: Implement terminology pass**

In `terminology.go` compile the four regexes and scrub `https?://\S+` from each visible line; emit violations in rule order with `rel`, line, and exact message strings. Call it from `Check` over docs Markdown files after link checks, preserving sorted file order.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/docscheck -run 'Terminology|TestCheck' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/docscheck
git commit -m "add docscheck terminology checks"
```

---

### Task 4: Go doc-link AST extraction

**Files:**
- Create: `internal/devtool/docscheck/golinks.go`
- Create: `internal/devtool/docscheck/golinks_test.go`
- Modify: `internal/devtool/docscheck/docscheck.go`

**Interfaces:**
- Consumes: `go/parser`, `go/ast`, `go/token`, `strconv`, `Violation`, checker page cache.
- Produces:
  - `type goDocTarget struct { Line int; Page, Anchor string }`
  - `func parseGoDocTargets(rel, content string) ([]goDocTarget, error)`
  - `Check` discovers `*.go` under `cmd/` and `internal/`, parses targets, validates pages/fragments, and returns a parse error unchanged.

- [ ] **Step 1: Write failing Go-link tests**

In `golinks_test.go` cover:

- qualified and unqualified `SectionURL("page", "anchor")`; `mySectionURL` ignored; calls across lines and two on one line report the correct lines; extra/concatenated/identifier arguments ignored; raw/interpreted string literal values accepted; commented `SectionURL(...)` and commented literal URL ignored;
- literal `https://inoio.github.io/agents-sandbox/troubleshooting.html#docker-not-running` inside interpreted and raw strings, multiple URLs on one line, multiline raw string line offset;
- valid/missing page and dead fragment diagnostics through `Check`; Go parse error returns non-nil error from `Check`; ordering by line/page/anchor.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./internal/devtool/docscheck -run 'Go|SectionURL' -v`
Expected: FAIL because Go extraction and discovery are absent.

- [ ] **Step 3: Implement Go AST extraction and integrate**

In `golinks.go`: parse with `parser.ParseFile(token.NewFileSet(), rel, content, 0)`; on error return the parser error. Walk AST for `*ast.CallExpr` (`Fun` is `*ast.Ident` or `*ast.SelectorExpr` whose name is `SectionURL`; exactly two `*ast.BasicLit` `token.STRING` args; `strconv.Unquote`; require the page/anchor allowed regexes) and `*ast.BasicLit` `token.STRING` values matching the literal site URL regex. Compute call/literal lines through `fset.Position(...).Line` (plus newlines before the match in the unquoted literal for literal URLs); sort targets by line then page then anchor. Convince `Check` to discover Go files in sorted order, read them, call `parseGoDocTargets`, and validate each target against `docs/<page>.md` (existing regular file check; missing page message; else fragment check label `docs/<page>.md`). Return parse/read errors from `Check`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./internal/devtool/docscheck -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/devtool/docscheck
git commit -m "add docscheck Go link extraction"
```

---

### Task 5: `devtool check-docs` CLI and registration

**Files:**
- Create: `cmd/devtool/check_docs.go`
- Create: `cmd/devtool/check_docs_test.go`
- Modify: `cmd/devtool/main.go`
- Modify: `cmd/devtool/registry.go`
- Modify: `cmd/devtool/main_test.go`
- Modify: `cmd/devtool/registry_test.go`

**Interfaces:**
- Consumes: `docscheck.Check`, `docscheck.Violation`.
- Produces:
  - `const checkDocsHelp string`
  - `func writeCheckDocsUsage(stderr io.Writer)`
  - `func runCheckDocs(args []string, stdout, stderr io.Writer, getenv func(string) string, getwd func() (string, error)) int`
  - `var checkDocs = docscheck.Check` in `main.go`
  - registry entry `check-docs` with help line aligned in the root help output and `cancellationAware: false`, `cancelsChildrenOnSignal: false`.

- [ ] **Step 1: Write failing CLI tests**

In `cmd/devtool/check_docs_test.go` follow `ci_guards_test.go` patterns and `envMap`/`envValues` helpers:

- help for `-h`, `--help`, and `somepath --help` exits 0 stdout contains `devtool check-docs`/`Usage:`, stderr empty, working directory not resolved;
- unknown flag and second positional produce exact stderr `check-docs: unknown flag: ...`/`check-docs: unexpected argument: ...` plus `usage: check-docs [ROOT]`, exit 2, stdout empty;
- root precedence explicit > `DEVTOOL_REPO_ROOT` > working directory via stubbed `checkDocs`, and working-directory error exact stderr exit 2;
- clean result prints `check-docs: all internal links are valid\n` stdout, stderr empty, exit 0;
- violations print each `check-docs: <violation>\n` to stderr, `check-docs: 2 violation(s) found\n` to stdout, exit 1;
- `checkDocs` error prints `check-docs: <error>\n` to stderr only, exit 1.

Update `main_test.go` root help/missing-subcommand/help lists and cancellation lists for `check-docs`, and `registry_test.go` `TestRootHelpPreservesText` expected help block.

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'CheckDocs|RootHelp|Registry|CommandHonorsCancellation' -v`
Expected: FAIL because the command is unregistered.

- [ ] **Step 3: Implement command and register**

Implement help text, argument/root parsing, exact diagnostics, stream split, and exit codes. Add the seam in `main.go`, registry entry near `docs-examples`/`ci-guards`, and import `internal/devtool/docscheck` (not `internal/docsexamples`). Ensure root help order and alignment match `registry_test.go`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./cmd/devtool -run 'CheckDocs|RootHelp|Registry|CommandHonorsCancellation' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/check_docs.go cmd/devtool/check_docs_test.go cmd/devtool/main.go cmd/devtool/main_test.go cmd/devtool/registry.go cmd/devtool/registry_test.go
git commit -m "add devtool check-docs command"
```

---

### Task 6: `devtool docs-linkcheck` wrapper command

**Files:**
- Create: `cmd/devtool/docs_linkcheck.go`
- Create: `cmd/devtool/docs_linkcheck_test.go`
- Modify: `cmd/devtool/registry.go`
- Modify: `cmd/devtool/main_test.go`
- Modify: `cmd/devtool/registry_test.go`

**Interfaces:**
- Consumes: `runCheckDocs`, `runDocsExamples`.
- Produces:
  - `const docsLinkcheckHelp string`
  - `func writeDocsLinkcheckUsage(stderr io.Writer)`
  - `func runDocsLinkcheck(args []string, stdout, stderr io.Writer, getenv func(string) string, getwd func() (string, error)) int`
  - registry entry `docs-linkcheck` with `cancellationAware: false`, `cancelsChildrenOnSignal: false`.

- [ ] **Step 1: Write failing wrapper tests**

In `cmd/devtool/docs_linkcheck_test.go`:

- help/unknown flag/extra positional/working-directory failure follow the `check-docs` exact message and `usage: docs-linkcheck [ROOT]` contract, exit 0/2, and never call `checkDocs` on usage/help errors;
- root precedence explicit > `DEVTOOL_REPO_ROOT` > working directory: use a temp root that is a valid docs tree and stub `checkDocs` to capture the root, then call `runDocsLinkcheck` and assert both checks ran at that root;
- clean root: stdout contains both `check-docs: all internal links are valid\n` and `docs-examples: ok\n`, stderr empty, exit 0;
- check-docs fails and examples pass: check-docs diagnostics/summary preserved, `docs-examples: ok` still printed, exit 1 (proves both run);
- check-docs passes and examples fail: `check-docs: all internal links are valid` plus the `docs-examples` violation output, exit 1;
- both fail: both outputs appear, exit 1;
- wrapper does not call either command's argument parser when it has a usage error; underlying commands remain independently runnable (`devtool check-docs` and `devtool docs-examples` tests stay unchanged).

Update `main_test.go` root help/missing-subcommand/help lists and cancellation lists for `docs-linkcheck`, and `registry_test.go` expected help block (keep registry ordering consistent with `main_test.go`).

- [ ] **Step 2: Run tests to verify they fail**

Run: `go test ./cmd/devtool -run 'DocsLinkcheck|RootHelp|Registry|CommandHonorsCancellation' -v`
Expected: FAIL because `docs-linkcheck` is not registered.

- [ ] **Step 3: Implement wrapper and register**

In `docs_linkcheck.go`, implement help/usage/root selection with `docs-linkcheck:` diagnostics; on a valid root call `runCheckDocs([]string{root}, stdout, stderr, getenv, getwd)` and then `runDocsExamples([]string{root}, stdout, stderr, getenv)`, storing both statuses; return 1 if either is non-zero else 0. Do not skip the second call when the first fails. Register `docs-linkcheck` in the registry near `check-docs`/`docs-examples`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./cmd/devtool -run 'DocsLinkcheck|CheckDocs|DocsExamples|RootHelp|Registry|CommandHonorsCancellation' -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add cmd/devtool/docs_linkcheck.go cmd/devtool/docs_linkcheck_test.go cmd/devtool/registry.go cmd/devtool/main_test.go cmd/devtool/registry_test.go
git commit -m "add devtool docs-linkcheck wrapper command"
```

---

### Task 7: Convert the fixture harness to `RunDevtool`

**Files:**
- Modify: `test/scripts/check_docs_test.go`

**Interfaces:**
- Consumes: `RunDevtool`, existing fixture helpers, new `devtool check-docs` and `devtool docs-linkcheck`.
- Produces: `runCheckDocs` invoking `RunDevtool(t, root, nil, "check-docs", root)`, all existing `checkDocsCases` retained, parser-specific cases, and wrapper tests.

- [ ] **Step 1: Convert run helper and comments**

Change `runCheckDocs` to use `RunDevtool`, update the file/type comments from `ci/check-docs.sh` to `devtool check-docs`, and keep `checkDocsOutput` combining stdout/stderr for existing substring assertions. Add a stream-contract test asserting clean stdout (`check-docs: all internal links are valid\n`)/empty stderr and a violation's prefix/summary split. Leave `checkDocsCases` clean expectations at `all internal links are valid`.

- [ ] **Step 2: Run existing cases before removing the script**

Run: `go test ./test/scripts -run TestCheckDocs -count=1`
Expected: existing cases PASS through the new command (any mismatch is a contract bug in the Go checker; fix before proceeding).

- [ ] **Step 3: Add parser-specific and wrapper fixture cases**

Add cases pinning the re-baselined semantics: Markdown link inside fenced/inline code ignored; unused reference definition ignored; used reference link validated at its use line; heading with inline emphasis/link slug resolves from visible text; Go commented `SectionURL`/literal URL ignored; Go raw-string literal URL dead fragment flagged; malformed Go fixture exits 1 with `cannot parse`/parser diagnostic; root and docs Jekyll link preprocessing remains line-correct. Add `TestCheckDocsWrapper` (name contains `CheckDocs` so `docs-linkcheck-test` selects it) driving `RunDevtool(..., "docs-linkcheck", root)`: clean root prints both success lines and exits 0; a broken link fails check-docs while examples still prints `docs-examples: ok` and exits 1; an invalid YAML example fails with both check-docs success and the examples diagnostic and exits 1; both failures expose both outputs and exit 1. Leave `test/scripts/docs_examples_test.go` unchanged for the standalone command.

- [ ] **Step 4: Run tests to verify they pass**

Run: `go test ./test/scripts -run 'TestCheckDocs|TestDocsExamples' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add test/scripts/check_docs_test.go
git commit -m "run check-docs fixture harness through devtool"
```

---

### Task 8: Delete script, wire Makefile/targets, update docs and changelog

**Files:**
- Delete: `ci/check-docs.sh`
- Modify: `Makefile`
- Modify: `internal/devtool/changed/changed.go`
- Modify: `internal/devtool/changed/changed_test.go`
- Modify: `test/scripts/changed_targets_test.go`
- Modify: `AGENTS.md`
- Modify: `.operator-shared/specs/ci/quality-gates.md`
- Modify: `.operator-shared/specs/testing/shell-script-harnesses.md`
- Modify: `.operator-shared/index/cmd.md`
- Modify: `.operator-shared/index/tooling.md`
- Modify: `.operator-shared/specs/onboarding/onboarding.md`
- Modify: `.operator-shared/specs/release/darwin-cross-compile.md`
- Modify: `.operator-shared/plans/catalog.md` (remove plan/spec entries when finalizing, or keep during implementation)
- Create: `changelog.d/<PR>.changed.md`

**Interfaces:**
- Consumes: green package/CLI/wrapper/harness from Tasks 1–7.
- Produces: no tracked `ci/check-docs.sh`; Makefile and target map point at the single wrapper command `devtool docs-linkcheck`; active docs describe the Go checker and wrapper.

- [ ] **Step 1: Delete the script and update Makefile**

Delete `ci/check-docs.sh`. Change `docs-linkcheck` to:

```makefile
docs-linkcheck:
	./scripts/devtool.sh docs-linkcheck
```

Keep `docs-linkcheck-test` running `CheckDocs|DocsExamples` (both standalone commands remain), and update comments naming the shell script or listing two commands.

- [ ] **Step 2: Update target mapping and tests**

In `changed.go` remove exact `"ci/check-docs.sh"` entry; add case before the generic devtool case:

```go
case shellMatch("internal/devtool/docscheck/*", path):
	add(docsLinkcheck, docsLinkcheckTest)
	return true
```

Leave `cmd/devtool/check_docs.go`/`_test.go` and `cmd/devtool/docs_linkcheck.go`/`_test.go` to the generic `cmd/devtool/*.go` + `cmd/*.go` rules (they already select `docs-linkcheck` and `docs-linkcheck-test`). In `changed_test.go` remove the `ci/check-docs.sh` `TestAddNamedTargets` expectation and add `internal/devtool/docscheck/check.go` true. In `test/scripts/changed_targets_test.go` replace the `ci/check-docs.sh` local case with package/command/test cases expecting `compile-changed`, `docs-linkcheck`, `docs-linkcheck-test`, `lint-changed`, `test-changed`, `validate-fmt` (include `cmd/devtool/docs_linkcheck.go`).

- [ ] **Step 3: Update active documentation**

- `AGENTS.md`: `make check` runs the documentation gate through `devtool docs-linkcheck` (standalone `devtool check-docs` / `devtool docs-examples`) and its `test/scripts/check_docs_test.go` harness.
- `.operator-shared/specs/ci/quality-gates.md`: replace `ci/check-docs.sh` with `devtool check-docs`/`internal/devtool/docscheck`; document the `devtool docs-linkcheck` wrapper composing `check-docs` and `docs-examples`, and update the Documentation link integrity section (parser-based Markdown/Go model, Goldmark heading text slug mirror, skipped code/frontmatter/reference-definition behavior, exact rules/streams, `test/scripts/check_docs_test.go` parity plus package tests); update the dead-code/actionlint analogy references to `ci/check-changelog.sh` or the new checker.
- `.operator-shared/specs/testing/shell-script-harnesses.md`: move `check-docs` from the `RunScript` list to the `RunDevtool` list, change "twenty-one through `RunDevtool`" to "twenty-two", remove `ci/check-docs.sh` from the "stays bash" sentence, and list `internal/devtool/docscheck` behind `devtool check-docs` (mention the `docs-linkcheck` wrapper).
- `.operator-shared/index/cmd.md` and `.operator-shared/index/tooling.md`: add `check-docs` and `docs-linkcheck` to subcommand lists, add `docscheck/` owning the doc link/style checker and `docs_linkcheck.go` as the wrapper, note `docs-examples` stays standalone, remove `check-docs.sh` from the lingering shell-gates list.
- `.operator-shared/specs/onboarding/onboarding.md`: point the gate at `devtool check-docs`/`devtool docs-linkcheck`.
- `.operator-shared/specs/release/darwin-cross-compile.md`: update the `check-docs.sh` precedent analogy to `ci/check-changelog.sh` (or the Go checker).
- Remove this plan/spec pair from `.operator-shared/plans/catalog.md` and fold durable clauses into `quality-gates.md` when finalizing; add `changelog.d/<PR>.changed.md` with the PR number.

- [ ] **Step 4: Run final acceptance**

Run:
```bash
go test ./internal/devtool/docscheck ./cmd/devtool ./test/scripts -run 'CheckDocs|DocsLinkcheck|Markdown|Terminology|GoLinks|TestRunRootHelp|TestRegistry|TestChangedTargets|TestAddNamedTargets|TestDocsExamples' -count=1
make docs-linkcheck
make docs-linkcheck-test
make brain-check
make check
git ls-files ci/check-docs.sh
```
Expected: all tests and targets PASS; `make docs-linkcheck` invokes one `docs-linkcheck` command that prints both standalone success lines; `devtool check-docs` and `devtool docs-examples` still pass standalone; the final `git ls-files` prints nothing.

- [ ] **Step 5: Commit**

```bash
git add -A
git commit -m "port check-docs to devtool and remove shell script"
```
