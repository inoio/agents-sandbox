---
id: docs
name: User-facing and site docs
paths:
  - "docs/**"
  - "README.md"
---

Follow `STYLEGUIDE.md`. Pages under `docs/` link to each other with Jekyll `{% link %}` tags; root-level docs link into `docs/` with rendered HTML links (`https://inoio.github.io/agents-sandbox/<page>.html`).

An inline `<script>` in `docs/_includes/` must not begin with a `//` line comment: the Jekyll minifier emits the page on one line, so the comment swallows the rest of the script. Use `/* */`.

Keep `README.md` and `docs/` in sync with any behaviour change.
