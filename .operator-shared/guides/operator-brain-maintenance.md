# Maintaining the Operator brain

Conventions for the `.operator-shared/` brain so it stays small and findable. The brain is auto-injected at
session start, so its size is a per-session tax and its accuracy is a correctness risk.

## What the plugin injects

Only part of the brain is auto-injected, and the split is what makes compaction possible:

- `operator.md` and `catalog.md` — injected in full.
- `index/index.md` — injected in full.
- Every other `index/*.md` subindex — only its frontmatter `description`/`read_if` is injected (into the index
  listing); its body is read on demand.

So `catalog.md` and `index/index.md` are the two files whose size is paid every session, and moving detail from
`index/index.md` into a subindex is free. A sub-**catalog** is not an option: this plugin injects only the root
`catalog.md`, so the catalog must shrink in place.

## Catalog entries

The catalog is a map, not a second copy of the docs.

- **Description** — one line, present tense: *what the file is*. No changelog. Never write "Implemented on
  `<branch>` (PR #N)", review-round narratives, or commit hashes here; those belong in git, not the map. The
  budget is 200 bytes.
- **Read If** — completes the sentence "Read if ___": the tasks, code areas, and symptoms that should send an
  agent to this file. Lead with anchors that a real task would contain — package/file/type/function names,
  commands, config keys, flags, error strings — and with diagnostic phrasing ("diagnosing an empty
  `cfg.Volumes`", "notify does nothing on opencode2"). Do **not** restate the Description, and avoid the empty
  prefixes "Implementing or reviewing …" / "Reviewing or resuming …" — the field already says when to read.
  The budget is 320 bytes: keep the strongest anchors and leave the per-symbol inventory to the document.
- Keep entries to `Description` + `Read If`. Entries and their order are stable while the document set is; a reorganisation
  (merging, splitting, or regrouping docs) changes both, and the catalog is rewritten to match.
- **Spec subsystems are one entry each.** A `specs/<subsystem>/` entry names the files it holds when they fit in the
  byte budget, or summarizes the concerns when it holds many (the per-spec `read_if` lives in the file's frontmatter,
  so a reader lists the subsystem directory and scans frontmatter for the exact contract). This keeps the
  auto-injected catalog small at the cost of one extra lookup; do not expand a subsystem back into one entry per spec
  file. The Description carries no per-file gloss (the gloss belongs to the file's own frontmatter), and the Read If
  keeps the strongest anchors per concern rather than a per-file symbol dump — that dump re-expands the subsystem into
  per-file entries on the auto-injected surface.

## Plans vs specs

- A **spec** is durable truth: the contract, invariants, and non-obvious decisions that must stay true. Present
  tense, no implementation history. Specs live under a subsystem subdirectory, `specs/<subsystem>/<name>.md`, so a
  subsystem's contracts stay together.
- A **plan** is process, not durable truth. When its work lands, fold any clause the owning spec lacks into that
  spec, then **delete the plan**. Keep only plans whose work is not yet done. Git retains the history.
- A retired spike or plan keeps its **runbook** as a guide when the check it performed is repeatable; only the
  one-off results fold into the owning spec. A deleted harness must not take a still-needed procedure with it.
- Never let a spec point at a plan that will be deleted. If a spec cites a plan for detail, move the durable
  detail inline first.
- A superseded clause is **replaced**, not appended to. One source of truth per fact; private docs may reference
  shared ones, never the reverse.
- Reference code by **symbol and package name**, not `file:line`. Line numbers rot silently on every refactor;
  name the function/type/file and let the reader search. Keep a path only when the path itself is the fact.
- A shared document must resolve from the published repo alone. Never point at untracked or local-only tooling as the
  home of the detail; inline what the reference would have carried, or drop the claim. The tracked `.agents/skills/`
  runbooks are published with the repo, so they are a valid home.
- A fact fully covered by a tracked skill or a merged spec is **dropped** from the brain, not pointed at — one home per
  fact. Never retire a fact into an *untracked* skill; track it first.

## Index vs catalog

- **Index** (`index/`) maps the *codebase*: architecture, packages, files.
- **Catalog** (`catalog.md`) maps the *brain*: which spec/guide/plan to read, and when.
- Do not cross the two. The catalog never lists repo source files; the index never lists brain documents.

## Mechanical checks

`make brain-check` (`scripts/brain-check.sh`) enforces the structural rules above: a non-empty `description`/`read_if`
on every index and spec, resolving relative links, catalog coverage of spec subsystems/guides/plans and existence of
every catalogued path, no plan citation from a spec, no "Implementing…" Read If prefix, and no shared reference into
the private partition. It also resolves backticked brain paths cited in prose (`specs/…`, `../…`,
`.operator-shared/…`; plans keep link checking only), so a moved file does not leave a dangling reference. Frontmatter values follow a **single-quoted, single-line subset**: write
`description: '…'` and `read_if: '…'`, with `''` for a literal quote. An unquoted value that carries a `: ` or a
` #` is therefore rejected rather than silently cut by a YAML reader, and so are folded continuations, block
scalars, and anchors — the checker matches one line instead of approximating the YAML grammar. It also
enforces the **injected-surface budget**: `catalog.md` ≤ 22000 bytes,
`index/index.md` ≤ 3000, `operator.md` ≤ 2400, and ≤ 200 / ≤ 320 bytes for each catalog Description / Read If. A
catalog field is one line (label plus value); a value wrapped onto the next line is refused because it would go
unmeasured. A
structural check proves consistency, not accuracy, but the budget is a hard per-session cost, so it is paid on every
session and subagent and belongs in the gate. `make brain-check-test` exercises each rule against fixtures.

It runs in `make check`/`make verify` (and the fast loop selects it for a `.operator-shared/` change), so a dangling
catalog entry or an over-budget injection fails the gate. `make check-docs` runs it with `docs-linkcheck` alone — the
read-only loop for a brain- or docs-only change. The budget proves size, not content: a stale-but-consistent document
still passes, so the content rules stay a reading task.
