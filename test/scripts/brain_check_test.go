package scripts

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestBrainCheck asserts the exit codes and output substrings the checker
// reports for each structural rule. The harness never runs git: it builds
// Operator brain fixtures in a temp dir and drives devtool brain-check against
// them.
func TestBrainCheck(t *testing.T) {
	t.Parallel()
	t.Run("valid brain exits 0", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "good")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("missing read_if fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "no-frontmatter")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"), `---
description: 'Demo contract.'
---

# Demo
`)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "specs/demo/contract.md: missing read_if")
	})

	t.Run("index without frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "no-index-frontmatter")
		writeDoc(t, filepath.Join(root, ".operator-shared", "index", "index.md"), "# Index\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "index/index.md: missing description")
	})

	t.Run("multiline description is rejected", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-wrapped")
		writeDoc(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: 'Demo contract that wraps'\n  onto a second line.\nread_if: 'Working on the demo.'\n---\n\n# Demo\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be on the key line")
	})

	t.Run("unquoted colon in frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-colon")
		writeDoc(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: Contract for a private home: no user-facing cli.\nread_if: 'Working on the demo.'\n---\n\n# Demo\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(
			t,
			"output",
			brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line",
		)
	})

	t.Run("unquoted hash in frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-hash")
		writeDoc(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: Splitting project identity (issue #144).\nread_if: 'Working on the demo.'\n---\n\n# Demo\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(
			t,
			"output",
			brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line",
		)
	})

	t.Run("block scalar frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-block-scalar")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: >\n  Demo: contract #144.\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line")
	})

	t.Run("comment-only description fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-comment-only")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: # TODO\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line")
	})

	t.Run("frontmatter quoted after extra separator whitespace passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-two-space-quoted")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription:  'Demo: text #144'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("frontmatter value starting on the next line fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-value-next-line")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription:\n  'Demo guide.'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must follow the key on the same line")
	})

	t.Run("tab before a hash in frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-tab-hash")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: Demo\t#144.\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"description: the value must be a single-quoted string on the key line")
	})

	t.Run("colon then tab in frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-colon-tab")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: Demo:\tcontract.\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"description: the value must be a single-quoted string on the key line")
	})

	t.Run("quoted hash-only frontmatter passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-quoted-hash")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: '# TODO'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("quoted frontmatter with colon and hash passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-quoted")
		writeDoc(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: 'Contract for a private home: splitting identity (issue #144).'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("double-quoted frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-double-quoted")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: \"Demo contract.\"\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line")
	})

	t.Run("anchored frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-anchor")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: &desc 'Demo contract.'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line")
	})

	t.Run("escaped quote in frontmatter passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-escaped-quote")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: 'It''s the demo.'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("empty quoted frontmatter fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "frontmatter-empty")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: ''\nread_if: 'Working on the demo.'\n---\n\n# Demo\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/demo/contract.md: description: the value is empty")
	})

	t.Run("broken link fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "broken-link")
		writeDoc(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"---\ndescription: Demo contract.\nread_if: Working on the demo.\n---\n\n# Demo\n\n- See [`../../guides/gone.md`](../../guides/gone.md).\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "broken link")
	})

	t.Run("broken backticked reference fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "broken-reference")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"\n- See `../guides/gone.md` for the detail.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "missing reference ../guides/gone.md")
	})

	t.Run("backticked brain references pass", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "valid-reference")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"\n- See `../../guides/demo.md`, `specs/demo/contract.md#demo`, "+
				"and `.operator-shared/guides/demo.md`.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("missing repository-root brain reference fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "broken-repository-reference")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"\n- See `.operator-shared/specs/demo/gone.md`.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"missing reference .operator-shared/specs/demo/gone.md")
	})

	t.Run("fragment reference is checked without its fragment", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "broken-fragment-reference")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"\n- See `specs/demo/gone.md#section`.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "missing reference specs/demo/gone.md")
	})

	t.Run("external and fragment links pass", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "external-link")
		writeDoc(t, filepath.Join(root, ".operator-shared", "guides", "demo.md"), `# Demo guide

- [docs](https://example.com/x)
- [section](#demo)
`)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("uncatalogued guide fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "uncatalogued")
		writeDoc(t, filepath.Join(root, ".operator-shared", "guides", "orphan.md"), "# Orphan\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "guides/orphan.md")
	})

	t.Run("catalog of a missing path fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "catalog-missing")
		writeDoc(t, filepath.Join(root, ".operator-shared", "catalog.md"), "# Stale\n")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/removed.md`\n  - Description: Removed guide.\n  - Read If: Nothing.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "guides/removed.md: no such file")
	})

	t.Run("spec citing a plan fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cites-plan")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
			"\n- See `.operator-shared/plans/demo-plan.md` for the detail.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "specs/demo/contract.md")
	})

	t.Run("Read If prefix fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "read-if-prefix")
		writeDoc(t, filepath.Join(root, ".operator-shared", "catalog.md"), "# Stale\n")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Implementing or reviewing the demo contract.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Implementing")
	})

	t.Run("private partition reference fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "private-ref")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "guides", "demo.md"),
			"\nSee also `.operator/notes.md`.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "private partition")
	})

	t.Run("illustrative catalog path passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "illustrative-path")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"\nEach `specs/<subsystem>/` has one entry.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("operator.md private reference passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "operator-private")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "operator.md"),
			"\n- **Private** (`.operator/`, local only).\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("catalog size is reported without failing", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "catalog-size")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			strings.Repeat("padding beyond the old ceiling\n", 800),
		)
		size := len(brainCheckDoc(t, root, "catalog.md"))

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "catalog.md is "+itoa(size)+" bytes")
		assertContains(t, "output", brainCheckOutput(result), "reported, not gated")
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("linked subcatalog entries satisfy coverage", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "subcatalog")
		writeDoc(t, filepath.Join(root, ".operator-shared", "catalog.md"), `# Catalog

- `+"`operator.md`"+`
  - Description: Instructions.
  - Read If: Auto-injected.
- `+"`guides/demo.md`"+`
  - Description: Demo guide.
  - Read If: Following the demo.
- `+"`specs/catalog.md`"+`
  - Description: Spec catalog.
  - Read If: Locating a demo contract.
- `+"`plans/catalog.md`"+`
  - Description: Plan catalog.
  - Read If: Finding an active demo plan.
`)
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "catalog.md"), `---
description: 'Demo specs.'
read_if: 'Working on the demo.'
---

# Spec catalog

- `+"`specs/demo/`"+`
  - Description: Demo contracts.
  - Read If: Working on the demo.
`)
		writeDoc(t, filepath.Join(root, ".operator-shared", "plans", "catalog.md"), `---
description: 'Demo plans.'
read_if: 'Working on the demo plan.'
---

# Plan catalog

- `+"`plans/demo-plan.md`"+`
  - Description: Demo plan.
  - Read If: Executing the demo plan.
`)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("missing path in a linked subcatalog fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "subcatalog-missing")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "catalog.md"), `---
description: 'Demo specs.'
read_if: 'Working on the demo.'
---

# Spec catalog

- `+"`specs/demo/`"+`
  - Description: Demo contracts.
  - Read If: Working on the demo.
- `+"`specs/gone/`"+`
  - Description: Removed contracts.
  - Read If: Nothing.
`)
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating a spec.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "specs/catalog.md: specs/gone/: no such directory")
	})

	t.Run("unlinked subcatalog fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "subcatalog-unlinked")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "catalog.md"), `---
description: 'Demo specs.'
read_if: 'Working on the demo.'
---

# Spec catalog

- `+"`specs/demo/`"+`
  - Description: Demo contracts.
  - Read If: Working on the demo.
`)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "specs/catalog.md: not linked from catalog.md")
	})

	t.Run("subcatalog entry limits apply", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "subcatalog-entry-budget")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "catalog.md"), `---
description: 'Demo specs.'
read_if: 'Working on the demo.'
---

# Spec catalog

- `+"`specs/demo/`"+`
  - Description: `+strings.Repeat("x", 201)+`
  - Read If: Working on the demo.
`)
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating a spec.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "specs/catalog.md: Description is 201 bytes")
	})

	t.Run("research file without a catalog entry fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "research-uncatalogued")
		if err := os.MkdirAll(filepath.Join(root, ".operator-shared", "research"), 0o750); err != nil {
			t.Fatal(err)
		}
		writeDoc(t, filepath.Join(root, ".operator-shared", "research", "notes.md"), "# Notes\n")

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"catalog.md: research/notes.md: no catalog entry")
	})

	t.Run("subcatalog read if style reports the subcatalog path", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "subcatalog-read-if-style")
		writeDoc(t, filepath.Join(root, ".operator-shared", "specs", "catalog.md"), `---
description: 'Demo specs.'
read_if: 'Working on the demo.'
---

# Spec catalog

- `+"`specs/demo/`"+`
  - Description: Demo contracts.
  - Read If: Implementing the demo contract.
`)
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating a spec.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result),
			"specs/catalog.md: Read If restates the description (10:   - Read If: Implementing the demo contract.)")
	})

	t.Run("adr entries are checked with the subcatalog path", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "subcatalog-adr-entry")
		if err := os.MkdirAll(filepath.Join(root, ".operator-shared", "adr"), 0o750); err != nil {
			t.Fatal(err)
		}
		writeDoc(t, filepath.Join(root, ".operator-shared", "adr", "catalog.md"), `# ADR catalog

- `+"`adr/gone`"+`
  - Description: Missing decision.
  - Read If: Nothing.
`)
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `adr/catalog.md`\n  - Description: ADR catalog.\n  - Read If: Finding decisions.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "adr/catalog.md: adr/gone: no such file")
	})

	t.Run("missing root catalog does not panic", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "missing-root-catalog")
		if err := os.Remove(filepath.Join(root, ".operator-shared", "catalog.md")); err != nil {
			t.Fatal(err)
		}

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		output := brainCheckOutput(result)
		assertContains(t, "output", output, "catalog.md: missing root catalog")
		assertContains(t, "output", output, "catalog.md: guides/demo.md: no catalog entry")
		if strings.Contains(output, "missing injected file") {
			t.Errorf("output = %q, must not treat the root catalog as an injected file", output)
		}
		if strings.Contains(output, "catalog.md is ") {
			t.Errorf("output = %q, must not report a missing catalog's size", output)
		}
	})

	for _, injected := range []struct {
		name  string
		path  string
		limit int
	}{
		{name: "index", path: filepath.Join("index", "index.md"), limit: 3000},
		{name: "operator", path: "operator.md", limit: 2400},
	} {
		t.Run(injected.name+" at its injected-surface budget passes", func(t *testing.T) {
			t.Parallel()
			root := newBrainCheckBrain(t, injected.name+"-budget-at-limit")
			writeDoc(t, filepath.Join(root, ".operator-shared", injected.path),
				brainCheckPaddedDoc(t, brainCheckDoc(t, root, injected.path), injected.limit))

			result := runBrainCheck(t, root)

			assertStatus(t, result, 0)
			assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
		})

		t.Run(injected.name+" over its injected-surface budget fails", func(t *testing.T) {
			t.Parallel()
			root := newBrainCheckBrain(t, injected.name+"-budget-over")
			writeDoc(t, filepath.Join(root, ".operator-shared", injected.path),
				brainCheckPaddedDoc(t, brainCheckDoc(t, root, injected.path), injected.limit+1))

			result := runBrainCheck(t, root)

			assertStatus(t, result, 1)
			assertContains(t, "output", brainCheckOutput(result), injected.path+": "+itoa(injected.limit+1)+" bytes")
			assertContains(t, "output", brainCheckOutput(result), "injected-surface budget")
		})
	}

	t.Run("catalog description over the per-entry limit fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-budget")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: "+strings.Repeat("x", 201)+"\n  - Read If: Following the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description is 201 bytes")
	})

	t.Run("catalog Read If over the per-entry limit fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "read-if-budget")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: Demo guide.\n  - Read If: "+strings.Repeat("y", 321)+"\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Read If is 321 bytes")
	})

	t.Run("catalog field with a tab after the label is measured like a space", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-tab")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description:\t"+strings.Repeat("x", 201)+"\n  - Read If:\tFollowing the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description is 201 bytes")
	})

	t.Run("catalog field with a tab under the limit passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-tab-short")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description:\t"+strings.Repeat("x", 200)+"\n  - Read If:\tFollowing the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("embedded catalog label is measured once in full", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-embedded-label")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: "+brainCheckDescriptionEmbeddingReadIf(205)+
				"\n  - Read If: Following the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description is 205 bytes")
	})

	t.Run("embedded catalog label under the limit passes", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-embedded-label-short")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: "+brainCheckDescriptionEmbeddingReadIf(100)+
				"\n  - Read If: Following the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 0)
		assertContains(t, "output", brainCheckOutput(result), "brain-check: ok")
	})

	t.Run("wrapped catalog Read If is refused", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "read-if-wrapped")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: Demo guide.\n  - Read If: "+strings.Repeat("y", 156)+
				"\n    "+strings.Repeat("y", 164)+"\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Read If continues on a following line")
	})

	t.Run("unterminated final catalog field is measured", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "read-if-unterminated")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: Demo guide.\n  - Read If: "+strings.Repeat("y", 321),
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Read If is 321 bytes")
	})

	t.Run("unterminated wrapped catalog field is refused", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-unterminated")
		// The file ends inside the continuation line, with no trailing newline.
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: "+strings.Repeat("x", 10)+"\n    "+strings.Repeat("x", 190),
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description continues on a following line")
	})

	t.Run("four-space catalog field is measured under its own limit", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-deep-indent")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description: Demo guide.\n  - Read If: Following the demo.\n"+
				"    - Description: "+strings.Repeat("x", 201)+"\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description is 201 bytes")
	})

	t.Run("catalog field whose value starts on the next line is refused", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-value-next-line")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description:\n    "+strings.Repeat(
				"x",
				201,
			)+"\n  - Read If: Following the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description continues on a following line")
	})

	for _, blank := range []struct {
		name string
		line string
	}{
		{name: "empty", line: ""},
		{name: "space-only", line: "  "},
		{name: "tab-only", line: "\t"},
	} {
		t.Run("catalog field continued after a "+blank.name+" line is refused", func(t *testing.T) {
			t.Parallel()
			root := newBrainCheckBrain(t, "read-if-blank-continuation-"+blank.name)
			brainCheckAppendFile(
				t,
				filepath.Join(root, ".operator-shared", "catalog.md"),
				"- `guides/demo.md`\n  - Description: Demo guide.\n  - Read If: short\n"+blank.line+"\n    "+
					strings.Repeat("y", 321)+"\n  - Read If: Following the demo.\n",
			)

			result := runBrainCheck(t, root)

			assertStatus(t, result, 1)
			assertContains(t, "output", brainCheckOutput(result), "Read If continues on a following line")
		})
	}

	t.Run("empty catalog field fails", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "description-empty")
		brainCheckAppendFile(
			t,
			filepath.Join(root, ".operator-shared", "catalog.md"),
			"- `guides/demo.md`\n  - Description:\n  - Read If: Following the demo.\n",
		)

		result := runBrainCheck(t, root)

		assertStatus(t, result, 1)
		assertContains(t, "output", brainCheckOutput(result), "Description has no value on its label line")
	})
}

// brainCheckDescriptionEmbeddingReadIf is a catalog Description value of
// length bytes whose text itself carries a `- Read If: ` label: short enough
// to pass when the checker measures only the text after that label, long enough
// to fail when it measures the value from the field's own leading label.
func brainCheckDescriptionEmbeddingReadIf(length int) string {
	prefix := "Demo guide - Read If: "
	return prefix + strings.Repeat("x", length-len(prefix))
}

// brainCheckOutput merges the command's streams, matching the bash harness's
// `2>&1` capture.
func brainCheckOutput(result ScriptResult) string {
	return result.Stdout + result.Stderr
}

// runBrainCheck runs devtool brain-check against a fixture root.
func runBrainCheck(t *testing.T, root string) ScriptResult {
	t.Helper()
	return RunDevtool(t, root, nil, "brain-check", root)
}

func TestBrainCheckCLI(t *testing.T) {
	t.Parallel()
	t.Run("help exits zero", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cli-help")
		for _, flag := range []string{"-h", "--help"} {
			result := RunDevtool(t, root, nil, "brain-check", flag)
			assertStatus(t, result, 0)
			if !strings.Contains(result.Stdout, "devtool brain-check") ||
				!strings.Contains(result.Stdout, "Usage:") {
				t.Errorf("%s stdout = %q", flag, result.Stdout)
			}
			if result.Stderr != "" {
				t.Errorf("%s stderr = %q, want empty", flag, result.Stderr)
			}
		}
	})

	t.Run("root help names brain-check", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cli-root-help")
		result := RunDevtool(t, root, nil, "--help")
		assertStatus(t, result, 0)
		if !strings.Contains(result.Stdout, "brain-check") {
			t.Fatalf("stdout = %q, want brain-check", result.Stdout)
		}
	})

	t.Run("usage errors exit two", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cli-usage")
		for _, args := range [][]string{
			{"brain-check", root, root},
			{"brain-check", "-x"},
			{"brain-check", "--unknown"},
		} {
			result := RunDevtool(t, root, nil, args...)
			assertStatus(t, result, 2)
			if result.Stdout != "" {
				t.Errorf("%v stdout = %q, want empty", args, result.Stdout)
			}
			if !strings.Contains(result.Stderr, "usage:") {
				t.Errorf("%v stderr = %q, want usage:", args, result.Stderr)
			}
		}
	})

	t.Run("missing brain reports one violation", func(t *testing.T) {
		t.Parallel()
		root := filepath.Join(t.TempDir(), "missing")
		result := RunDevtool(t, t.TempDir(), nil, "brain-check", root)
		assertStatus(t, result, 1)
		wantStdout := "brain-check: " + filepath.Join(root, ".operator-shared") + ": no such directory\n"
		if result.Stdout != wantStdout {
			t.Fatalf("stdout = %q, want %q", result.Stdout, wantStdout)
		}
		if result.Stderr != "brain-check: 1 violation(s)\n" {
			t.Fatalf("stderr = %q, want one violation summary", result.Stderr)
		}
	})

	t.Run("environment root is used without a positional", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cli-env-root")
		otherDirectory := t.TempDir()
		result := RunDevtool(t, otherDirectory, map[string]string{"DEVTOOL_REPO_ROOT": root}, "brain-check")
		assertStatus(t, result, 0)
		if !strings.Contains(brainCheckOutput(result), "brain-check: ok") {
			t.Fatalf("output = %q, want ok", brainCheckOutput(result))
		}
	})

	t.Run("positional root overrides the environment", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cli-positional-root")
		result := RunDevtool(
			t,
			t.TempDir(),
			map[string]string{"DEVTOOL_REPO_ROOT": filepath.Join(t.TempDir(), "missing")},
			"brain-check",
			root,
		)
		assertStatus(t, result, 0)
		if !strings.Contains(brainCheckOutput(result), "brain-check: ok") {
			t.Fatalf("output = %q, want ok", brainCheckOutput(result))
		}
	})

	t.Run("working directory is the fallback root", func(t *testing.T) {
		t.Parallel()
		root := newBrainCheckBrain(t, "cli-cwd-root")
		result := RunDevtool(t, root, map[string]string{"DEVTOOL_REPO_ROOT": ""}, "brain-check")
		assertStatus(t, result, 0)
		if !strings.Contains(brainCheckOutput(result), "brain-check: ok") {
			t.Fatalf("output = %q, want ok", brainCheckOutput(result))
		}
	})
}

// newBrainCheckBrain writes the well-formed Operator brain the bash harness's
// new_brain builds under <name>/.operator-shared, and returns the fixture root.
func newBrainCheckBrain(tb testing.TB, name string) string {
	root := filepath.Join(tb.TempDir(), name)
	for _, dir := range []string{
		filepath.Join(root, ".operator-shared", "index"),
		filepath.Join(root, ".operator-shared", "specs", "demo"),
		filepath.Join(root, ".operator-shared", "guides"),
		filepath.Join(root, ".operator-shared", "plans"),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			tb.Fatalf("create %s: %v", dir, err)
		}
	}
	writeDoc(tb, filepath.Join(root, ".operator-shared", "operator.md"), "# Operator\n")
	writeDoc(tb, filepath.Join(root, ".operator-shared", "catalog.md"), brainCheckCatalog())
	writeDoc(
		tb,
		filepath.Join(root, ".operator-shared", "index", "index.md"),
		"---\ndescription: 'Demo index.'\nread_if: 'Navigating the demo.'\n---\n\n# Shared Project Index\n\n- `README.md` — Ditto.\n",
	)
	writeDoc(
		tb,
		filepath.Join(root, ".operator-shared", "specs", "demo", "contract.md"),
		"---\ndescription: 'Demo contract.'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n\n- See the guide at [`../../guides/demo.md`](../../guides/demo.md).\n",
	)
	writeDoc(tb, filepath.Join(root, ".operator-shared", "guides", "demo.md"), "# Demo guide\n")
	writeDoc(tb, filepath.Join(root, ".operator-shared", "plans", "demo-plan.md"), "# Demo plan\n")
	writeDoc(tb, filepath.Join(root, "README.md"), "# Repo\n")
	return root
}

// brainCheckCatalog is the valid catalog the bash harness's new_brain writes: it
// names the spec subsystem, the guide, and the plan, with the two auto-injected
// entries the checker expects.
func brainCheckCatalog() string {
	return "# Catalog\n" +
		"\n" +
		"## Tree\n" +
		"\n" +
		"- `operator.md`\n" +
		"  - Description: Instructions.\n" +
		"  - Read If: Auto-injected.\n" +
		"- `catalog.md`\n" +
		"  - Description: This catalog.\n" +
		"  - Read If: Auto-injected.\n" +
		"\n" +
		"### `specs/` - Contracts\n" +
		"\n" +
		"- `specs/demo/`\n" +
		"  - Description: Demo contracts.\n" +
		"  - Read If: Working on the demo.\n" +
		"- `guides/demo.md`\n" +
		"  - Description: Demo guide.\n" +
		"  - Read If: Following the demo.\n" +
		"- `plans/demo-plan.md`\n" +
		"  - Description: Demo plan.\n" +
		"  - Read If: Executing the demo plan.\n"
}

// brainCheckDoc reads one file of a brain fixture.
func brainCheckDoc(tb testing.TB, root, name string) string {
	tb.Helper()
	data, err := os.ReadFile(filepath.Join(root, ".operator-shared", name))
	if err != nil {
		tb.Fatalf("read %s: %v", name, err)
	}
	return string(data)
}

// brainCheckPaddedDoc grows doc to exactly size bytes by appending a padding
// line to its body, so its frontmatter stays the fixture's valid one.
func brainCheckPaddedDoc(tb testing.TB, doc string, size int) string {
	tb.Helper()
	padding := size - len(doc)
	if padding < 0 {
		tb.Fatalf("fixture is %d bytes, already over the %d-byte target", len(doc), size)
	}
	return doc + strings.Repeat("x", padding)
}

// itoa formats a byte count the way the checker reports it.
func itoa(n int) string {
	return strconv.Itoa(n)
}

// brainCheckAppendFile appends content to path, creating it when needed.
func brainCheckAppendFile(tb testing.TB, path, content string) {
	tb.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		tb.Fatalf("open %s: %v", path, err)
	}
	_, writeErr := file.WriteString(content)
	closeErr := file.Close()
	if writeErr != nil {
		tb.Fatalf("append %s: %v", path, writeErr)
	}
	if closeErr != nil {
		tb.Fatalf("close %s: %v", path, closeErr)
	}
}
