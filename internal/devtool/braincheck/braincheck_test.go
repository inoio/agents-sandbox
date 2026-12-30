package braincheck

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func newFixtureBrain(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "brain")
	for _, directory := range []string{
		filepath.Join(root, ".operator-shared", "index"),
		filepath.Join(root, ".operator-shared", "specs", "demo"),
		filepath.Join(root, ".operator-shared", "guides"),
		filepath.Join(root, ".operator-shared", "plans"),
	} {
		if err := os.MkdirAll(directory, 0o750); err != nil {
			t.Fatalf("create %s: %v", directory, err)
		}
	}
	writeFixtureFile(t, filepath.Join(root, ".operator-shared", "operator.md"), "# Operator\n")
	writeFixtureFile(t, filepath.Join(root, ".operator-shared", "catalog.md"), fixtureCatalog())
	writeFixtureFile(
		t,
		brainPath(root, "index/index.md"),
		"---\ndescription: 'Demo index.'\nread_if: 'Navigating the demo.'\n---\n\n# Shared Project Index\n\n- `README.md` — Ditto.\n",
	)
	writeFixtureFile(
		t,
		brainPath(root, "specs/demo/contract.md"),
		"---\ndescription: 'Demo contract.'\nread_if: 'Working on the demo.'\n---\n\n# Demo\n\n- See the guide at [`../../guides/demo.md`](../../guides/demo.md).\n",
	)
	writeFixtureFile(t, brainPath(root, "guides/demo.md"), "# Demo guide\n")
	writeFixtureFile(t, brainPath(root, "plans/demo-plan.md"), "# Demo plan\n")
	writeFixtureFile(t, filepath.Join(root, "README.md"), "# Repo\n")
	return root
}

func fixtureCatalog() string {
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

func brainPath(root, relative string) string {
	return filepath.Join(root, ".operator-shared", filepath.FromSlash(relative))
}

func writeFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("create parent of %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func appendFixtureFile(t *testing.T, path, content string) {
	t.Helper()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	if _, err := file.WriteString(content); err != nil {
		file.Close()
		t.Fatalf("append %s: %v", path, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close %s: %v", path, err)
	}
}

func readFixtureFile(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(content)
}

func assertViolations(t *testing.T, root string, want []string) {
	t.Helper()
	got := Check(root)
	if !slices.Equal(got, want) {
		t.Fatalf("Check() = %#v, want %#v", got, want)
	}
}

func TestBrainCheckValidBrain(t *testing.T) {
	t.Parallel()
	assertViolations(t, newFixtureBrain(t), nil)
}

func TestBrainCheckMissingBrain(t *testing.T) {
	t.Parallel()
	root := filepath.Join(t.TempDir(), "missing")
	assertViolations(t, root, []string{filepath.Join(root, ".operator-shared") + ": no such directory"})
}

func TestBrainCheckFrontmatter(t *testing.T) {
	t.Parallel()
	t.Run("missing description and read_if in order", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "index/index.md"), "# Index without frontmatter\n")
		assertViolations(t, root, []string{
			"index/index.md: missing description",
			"index/index.md: missing read_if",
		})
	})

	t.Run("present but unquoted counts as present for rule one", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"---\ndescription: Demo.\nread_if: Working.\n---\n")
		assertViolations(t, root, []string{
			"specs/demo/contract.md: description: the value must be a single-quoted string on the key line",
			"specs/demo/contract.md: read_if: the value must be a single-quoted string on the key line",
		})
	})

	t.Run("files and keys are ordered", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "index/index.md"), "---\nread_if: 'Reading.'\n---\n")
		writeFixtureFile(t, brainPath(root, "specs/demo/alpha.md"), "# Alpha\n")
		assertViolations(t, root, []string{
			"index/index.md: missing description",
			"specs/demo/alpha.md: missing description",
			"specs/demo/alpha.md: missing read_if",
		})
	})
}

func TestBrainCheckFrontmatterYAML(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"guides/demo.md",
		"plans/demo-plan.md",
		"operator.md",
		"catalog.md",
	} {
		t.Run("checks "+path, func(t *testing.T) {
			t.Parallel()
			root := newFixtureBrain(t)
			file := brainPath(root, path)
			writeFixtureFile(t, file, "---\ndescription: unquoted\n---\n"+readFixtureFile(t, file))
			assertViolations(t, root, []string{
				path + ": description: the value must be a single-quoted string on the key line",
			})
		})
	}

	t.Run("findings are ordered by sorted file path", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/b.md"),
			"---\ndescription: unquoted\nread_if: 'Working.'\n---\n")
		writeFixtureFile(t, brainPath(root, "specs/demo/a.md"),
			"---\ndescription: 'Demo.'\nread_if: unquoted\n---\n")
		assertViolations(t, root, []string{
			"specs/demo/a.md: read_if: the value must be a single-quoted string on the key line",
			"specs/demo/b.md: description: the value must be a single-quoted string on the key line",
		})
	})

	t.Run("escaped quote passes", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"---\ndescription: 'It''s the demo.'\nread_if: 'Working.'\n---\n")
		assertViolations(t, root, nil)
	})

	t.Run("continuation after valid key fails", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"---\ndescription: 'Demo.'\n  continued\nread_if: 'Working.'\n---\n")
		assertViolations(t, root, []string{
			"specs/demo/contract.md: description: the value must be on the key line",
		})
	})

	t.Run("closing delimiter stops scanning", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"---\ndescription: 'Demo.'\nread_if: 'Working.'\n---\ndescription: unquoted\n")
		assertViolations(t, root, nil)
	})
}

func TestBrainCheckLinks(t *testing.T) {
	t.Parallel()
	t.Run("broken relative link with fragment", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"\n- [gone](../../guides/gone.md#part)\n")
		assertViolations(t, root, []string{
			"specs/demo/contract.md: broken link ../../guides/gone.md",
		})
	})

	t.Run("angle brackets fragments and external links pass", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "guides/demo.md"),
			"\n- [guide](<demo.md>)\n"+
				"- [self](#demo)\n"+
				"- [http](http://example.com)\n"+
				"- [https](https://example.com/x)\n"+
				"- [mail](mailto:someone@example.com)\n"+
				"- [empty]()\n")
		assertViolations(t, root, nil)
	})

	t.Run("files and occurrences are ordered", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"\n- [one](../missing-one.md) and [two](../missing-two.md)\n")
		appendFixtureFile(t, brainPath(root, "guides/demo.md"), "\n- [gone](missing.md)\n")
		assertViolations(t, root, []string{
			"guides/demo.md: broken link missing.md",
			"specs/demo/contract.md: broken link ../missing-one.md",
			"specs/demo/contract.md: broken link ../missing-two.md",
		})
	})

	t.Run("external link before broken link does not stop checking", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "guides/demo.md"),
			"\n- [http](https://example.com)\n- [gone](missing.md)\n")
		assertViolations(t, root, []string{
			"guides/demo.md: broken link missing.md",
		})
	})
}

func TestBrainCheckBrainReferences(t *testing.T) {
	t.Parallel()
	t.Run("valid references resolve against file dir brain and root", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"\n- `../../guides/demo.md`, `specs/demo/contract.md#demo`, "+
				"and `.operator-shared/guides/demo.md`.\n")
		assertViolations(t, root, nil)
	})

	t.Run("missing references are deduplicated and sorted per file", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"\n- `../guides/z.md` `../guides/a.md#part` `../guides/z.md` `./other.md`\n")
		assertViolations(t, root, []string{
			"specs/demo/contract.md: missing reference ../guides/a.md",
			"specs/demo/contract.md: missing reference ../guides/z.md",
			"specs/demo/contract.md: missing reference ./other.md",
		})
	})

	t.Run("missing root reference", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"\n- See `.operator-shared/specs/demo/gone.md`.\n")
		assertViolations(t, root, []string{
			"specs/demo/contract.md: missing reference .operator-shared/specs/demo/gone.md",
		})
	})

	t.Run("skips placeholders spaces plans and non-markdown tokens", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"\n- `specs/<subsystem>/x.md` `specs/*/x.md` `../guides/gone file.md` "+
				"`../guides/demo.txt` `README.md` `../guides/demo`\n")
		appendFixtureFile(t, brainPath(root, "plans/demo-plan.md"), "\n- `../guides/gone.md`\n")
		assertViolations(t, root, nil)
	})

	t.Run("files are ordered", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"), "\n- `../guides/gone-spec.md`\n")
		appendFixtureFile(t, brainPath(root, "guides/demo.md"), "\n- `../guides/gone-guide.md`\n")
		assertViolations(t, root, []string{
			"guides/demo.md: missing reference ../guides/gone-guide.md",
			"specs/demo/contract.md: missing reference ../guides/gone-spec.md",
		})
	})
}

func TestBrainCheckCatalog(t *testing.T) {
	t.Parallel()
	t.Run("missing file and directory entries", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/removed.md`\n"+
				"- `specs/removed/`\n"+
				"- `guides/demo.md/`\n")
		assertViolations(t, root, []string{
			"catalog.md: missing reference guides/removed.md",
			"catalog.md: guides/removed.md: no such file",
			"catalog.md: specs/removed/: no such directory",
			"catalog.md: guides/demo.md/: no such directory",
		})
	})

	t.Run("placeholder entries are ignored", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"\nEach `specs/<subsystem>/` and `guides/*/x.md` and `foo/missing.md` has an entry.\n")
		assertViolations(t, root, nil)
	})

	t.Run("uncatalogued guides plans and subsystems are ordered", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "guides/orphan.md"), "# Orphan\n")
		writeFixtureFile(t, brainPath(root, "plans/orphan-plan.md"), "# Orphan plan\n")
		writeFixtureFile(t, brainPath(root, "specs/zeta/contract.md"),
			"---\ndescription: 'Zeta.'\nread_if: 'Working.'\n---\n")
		writeFixtureFile(t, brainPath(root, "specs/alpha/contract.md"),
			"---\ndescription: 'Alpha.'\nread_if: 'Working.'\n---\n")
		assertViolations(t, root, []string{
			"catalog.md: guides/orphan.md: no catalog entry",
			"catalog.md: plans/orphan-plan.md: no catalog entry",
			"catalog.md: specs/alpha/: no catalog entry",
			"catalog.md: specs/zeta/: no catalog entry",
		})
	})

	t.Run("linked subcatalogs satisfy coverage across guides plans research and specs", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n"+
				"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Working on the demo.\n")
		writeFixtureFile(t, brainPath(root, "plans/catalog.md"),
			"# Plans\n\n- `plans/demo-plan.md`\n  - Description: Demo plan.\n  - Read If: Executing.\n")
		writeFixtureFile(t, brainPath(root, "research/note.md"), "# Note\n")
		writeFixtureFile(t, brainPath(root, "research/catalog.md"),
			"# Research\n\n- `research/note.md`\n  - Description: Note.\n  - Read If: Reading.\n")
		writeFixtureFile(t, brainPath(root, "adr/decision.md"), "# Decision\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n"+
				"- `plans/catalog.md`\n  - Description: Plan catalog.\n  - Read If: Locating plans.\n"+
				"- `research/catalog.md`\n  - Description: Research catalog.\n  - Read If: Locating research.\n"+
				"- `adr/decision.md`\n  - Description: Decision.\n  - Read If: Reading the decision.\n")
		assertViolations(t, root, nil)
	})

	t.Run("missing path in a subcatalog reports the subcatalog path", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n"+
				"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Working.\n"+
				"- `specs/gone/`\n  - Description: Gone.\n  - Read If: Nothing.\n"+
				"- `index/gone.txt`\n  - Description: Gone file.\n  - Read If: Nothing.\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n")
		assertViolations(t, root, []string{
			"specs/catalog.md: specs/gone/: no such directory",
			"specs/catalog.md: index/gone.txt: no such file",
		})
	})

	t.Run("unlinked subcatalog reports its path", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n"+
				"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Working.\n")
		assertViolations(t, root, []string{
			"specs/catalog.md: not linked from catalog.md",
		})
	})

	t.Run("subcatalog linked only from another subcatalog is unlinked", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n"+
				"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Working.\n"+
				"- `specs/nested/`\n  - Description: Nested contracts.\n  - Read If: Working.\n"+
				"- `specs/nested/catalog.md`\n  - Description: Nested.\n  - Read If: Working.\n")
		writeFixtureFile(t, brainPath(root, "specs/nested/catalog.md"),
			"---\ndescription: 'Nested specs.'\nread_if: 'Working.'\n---\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n")
		assertViolations(t, root, []string{
			"specs/nested/catalog.md: not linked from catalog.md",
		})
	})

	t.Run("research and adr entries are checked with placeholders ignored", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "research/note.md"), "# Note\n")
		writeFixtureFile(t, brainPath(root, "adr/decision.md"), "# Decision\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `research/note.md`\n  - Description: Note.\n  - Read If: Reading.\n"+
				"- `adr/decision.md`\n  - Description: Decision.\n  - Read If: Reading.\n"+
				"- `adr/missing`\n  - Description: Missing.\n  - Read If: Nothing.\n"+
				"- `research/<topic>/`\n  - Description: Placeholder.\n  - Read If: Nothing.\n"+
				"- `adr/*/x.md`\n  - Description: Placeholder.\n  - Read If: Nothing.\n")
		assertViolations(t, root, []string{
			"catalog.md: adr/missing: no such file",
		})
	})

	t.Run("missing root catalog is reported even when subdirs are empty", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		for _, relative := range []string{
			"catalog.md",
			"specs/demo/contract.md",
			"guides/demo.md",
			"plans/demo-plan.md",
		} {
			if err := os.Remove(brainPath(root, relative)); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Remove(brainPath(root, "specs/demo")); err != nil {
			t.Fatal(err)
		}
		assertViolations(t, root, []string{"catalog.md: missing root catalog"})
	})
}

func TestBrainCheckPlanCitations(t *testing.T) {
	t.Parallel()
	t.Run("reports line number and text", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
			"---\ndescription: 'Demo contract.'\nread_if: 'Working.'\n---\n\n# Demo\n\nSee plans/demo-plan.md.\n")
		assertViolations(t, root, []string{
			"specs/demo/contract.md: cites a plan (8:See plans/demo-plan.md.)",
		})
	})

	t.Run("scans all spec files in sorted order with final unterminated line", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/demo/notes.txt"), "plans/one.md\n")
		writeFixtureFile(t, brainPath(root, "specs/demo/alpha.md"),
			"---\ndescription: 'Alpha.'\nread_if: 'Working.'\n---\nplans/two.md")
		assertViolations(t, root, []string{
			"specs/demo/alpha.md: cites a plan (5:plans/two.md)",
			"specs/demo/notes.txt: cites a plan (1:plans/one.md)",
		})
	})
}

func TestBrainCheckReadIfStyle(t *testing.T) {
	t.Parallel()
	t.Run("reports matching lines with line number and text", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		catalog := brainPath(root, "catalog.md")
		before := readFixtureFile(t, catalog)
		firstLine := strings.Count(before, "\n") + 1
		lines := []string{
			"  - Read If: Implementing or reviewing the demo.",
			"\t- Read If: Reviewing the demo.",
			"  - Read If: Resuming the demo.",
		}
		appendFixtureFile(t, catalog, strings.Join(lines, "\n")+"\n")
		assertViolations(t, root, []string{
			"catalog.md: Read If restates the description (" + strconv.Itoa(firstLine) + ": " + lines[0] + ")",
			"catalog.md: Read If restates the description (" + strconv.Itoa(firstLine+1) + ": " + lines[1] + ")",
			"catalog.md: Read If restates the description (" + strconv.Itoa(firstLine+2) + ": " + lines[2] + ")",
		})
	})

	t.Run("only the start of the value is checked", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"  - Read If: Working on Implementing.\n"+
				"  - Read If: implementing the demo.\n"+
				"- Note: implementing\n")
		assertViolations(t, root, nil)
	})

	t.Run("subcatalogs report their own path", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n# Spec catalog\n\n"+
				"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Implementing the demo.\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n")
		assertViolations(t, root, []string{
			"specs/catalog.md: Read If restates the description (10:   - Read If: Implementing the demo.)",
		})
	})
}

func TestBrainCheckPartitionIsolation(t *testing.T) {
	t.Parallel()
	t.Run("reports private references in sorted files", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		guide := brainPath(root, "guides/demo.md")
		before := readFixtureFile(t, guide)
		line := strings.Count(before, "\n") + 1
		appendFixtureFile(t, guide, "\nSee `.operator/notes.md`.\n")
		appendFixtureFile(t, brainPath(root, "specs/demo/contract.md"), "\n- `.operator/other.md`\n")
		assertViolations(t, root, []string{
			"guides/demo.md: private partition reference (" + strconv.Itoa(line+1) + ":See `.operator/notes.md`.)",
			"specs/demo/contract.md: private partition reference (10:- `.operator/other.md`)",
		})
	})

	t.Run("operator.md basename is excluded", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "operator.md"), "\n- `.operator/`\n")
		writeFixtureFile(t, brainPath(root, "specs/demo/operator.md"),
			"---\ndescription: 'Operator.'\nread_if: 'Reading.'\n---\n\n`.operator/`\n")
		assertViolations(t, root, nil)
	})
}

func TestBrainCheckInjectedBudget(t *testing.T) {
	t.Parallel()
	injected := []struct {
		rel  string
		size int
	}{
		{"index/index.md", 3000},
		{"operator.md", 2400},
	}
	for _, entry := range injected {
		t.Run(entry.rel+" exact ceiling passes", func(t *testing.T) {
			t.Parallel()
			root := newFixtureBrain(t)
			file := brainPath(root, entry.rel)
			writeFixtureFile(t, file, padToSize(t, readFixtureFile(t, file), entry.size))
			assertViolations(t, root, nil)
		})
		t.Run(entry.rel+" one byte over fails", func(t *testing.T) {
			t.Parallel()
			root := newFixtureBrain(t)
			file := brainPath(root, entry.rel)
			writeFixtureFile(t, file, padToSize(t, readFixtureFile(t, file), entry.size+1))
			assertViolations(t, root, []string{
				entry.rel + ": " + strconv.Itoa(entry.size+1) + " bytes exceeds the " +
					strconv.Itoa(entry.size) + "-byte injected-surface budget",
			})
		})
	}

	t.Run("root catalog over the old ceiling passes", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		file := brainPath(root, "catalog.md")
		writeFixtureFile(t, file, padToSize(t, readFixtureFile(t, file), 22001))
		assertViolations(t, root, nil)
		size, ok := CatalogSize(root)
		if !ok || size != 22001 {
			t.Fatalf("CatalogSize() = (%d, %v), want (22001, true)", size, ok)
		}
	})

	t.Run("catalog size absent when root catalog or brain is missing", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		if err := os.Remove(brainPath(root, "catalog.md")); err != nil {
			t.Fatal(err)
		}
		if size, ok := CatalogSize(root); ok || size != 0 {
			t.Fatalf("CatalogSize() = (%d, %v), want (0, false)", size, ok)
		}
		missingRoot := filepath.Join(t.TempDir(), "absent")
		if size, ok := CatalogSize(missingRoot); ok || size != 0 {
			t.Fatalf("CatalogSize(absent) = (%d, %v), want (0, false)", size, ok)
		}
	})

	t.Run("missing index and operator files are reported", func(t *testing.T) {
		t.Parallel()
		for _, rel := range []string{"index/index.md", "operator.md"} {
			root := newFixtureBrain(t)
			if err := os.Remove(brainPath(root, rel)); err != nil {
				t.Fatal(err)
			}
			assertViolations(t, root, []string{rel + ": missing injected file"})
		}
	})

	t.Run("both missing injected files are reported in order", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		for _, rel := range []string{"index/index.md", "operator.md"} {
			if err := os.Remove(brainPath(root, rel)); err != nil {
				t.Fatal(err)
			}
		}
		got := checkInjectedBudget(filepath.Join(root, ".operator-shared"))
		want := []string{
			"index/index.md: missing injected file",
			"operator.md: missing injected file",
		}
		if !slices.Equal(got, want) {
			t.Fatalf("checkInjectedBudget() = %#v, want %#v", got, want)
		}
	})

	t.Run("missing root catalog is not an injected-budget violation", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		if err := os.Remove(brainPath(root, "catalog.md")); err != nil {
			t.Fatal(err)
		}
		assertViolations(t, root, []string{
			"catalog.md: missing root catalog",
			"catalog.md: guides/demo.md: no catalog entry",
			"catalog.md: plans/demo-plan.md: no catalog entry",
			"catalog.md: specs/demo/: no catalog entry",
		})
	})
}

func padToSize(t *testing.T, doc string, size int) string {
	t.Helper()
	padding := size - len(doc)
	if padding < 0 {
		t.Fatalf("fixture is %d bytes, already over the %d-byte target", len(doc), size)
	}
	return doc + strings.Repeat("x", padding)
}

func TestBrainCheckCatalogEntryBudget(t *testing.T) {
	t.Parallel()
	t.Run("description boundary", func(t *testing.T) {
		t.Parallel()
		for _, testCase := range []struct {
			size    int
			violate bool
		}{{maxDescriptionBytes, false}, {maxDescriptionBytes + 1, true}} {
			root := newFixtureBrain(t)
			appendFixtureFile(t, brainPath(root, "catalog.md"),
				"- `guides/demo.md`\n  - Description: "+strings.Repeat("x", testCase.size)+
					"\n  - Read If: Following.\n")
			var want []string
			if testCase.violate {
				want = []string{"catalog.md: Description is 201 bytes, over the 200-byte limit (" +
					strings.Repeat("x", 48) + "…)"}
			}
			assertViolations(t, root, want)
		}
	})

	t.Run("read if boundary", func(t *testing.T) {
		t.Parallel()
		for _, testCase := range []struct {
			size    int
			violate bool
		}{{maxReadIfBytes, false}, {maxReadIfBytes + 1, true}} {
			root := newFixtureBrain(t)
			appendFixtureFile(t, brainPath(root, "catalog.md"),
				"- `guides/demo.md`\n  - Description: Demo.\n  - Read If: "+
					strings.Repeat("y", testCase.size)+"\n")
			var want []string
			if testCase.violate {
				want = []string{"catalog.md: Read If is 321 bytes, over the 320-byte limit (" +
					strings.Repeat("y", 48) + "…)"}
			}
			assertViolations(t, root, want)
		}
	})

	t.Run("truncation counts runes", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		value := strings.Repeat("é", 101)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n  - Description: "+value+"\n  - Read If: Following.\n")
		assertViolations(t, root, []string{
			"catalog.md: Description is 202 bytes, over the 200-byte limit (" +
				strings.Repeat("é", 48) + "…)",
		})
	})

	t.Run("embedded label is measured from its own field", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		embedded := "Demo guide - Read If: " + strings.Repeat("x", 205-len("Demo guide - Read If: "))
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n  - Description: "+embedded+"\n  - Read If: Following.\n")
		assertViolations(t, root, []string{
			"catalog.md: Description is 205 bytes, over the 200-byte limit (" +
				embedded[:48] + "…)",
		})
	})

	t.Run("tab after label is measured", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n  - Description:\t"+strings.Repeat("z", 201)+
				"\n  - Read If: Following.\n")
		assertViolations(t, root, []string{
			"catalog.md: Description is 201 bytes, over the 200-byte limit (" +
				strings.Repeat("z", 48) + "…)",
		})
	})

	t.Run("deep indentation is measured", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n    - Description: "+strings.Repeat("z", 201)+"\n")
		assertViolations(t, root, []string{
			"catalog.md: Description is 201 bytes, over the 200-byte limit (" +
				strings.Repeat("z", 48) + "…)",
		})
	})

	t.Run("continuation after blank lines", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"empty", "space-only", "tab-only"} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				blank := map[string]string{"empty": "", "space-only": "  ", "tab-only": "\t"}[name]
				root := newFixtureBrain(t)
				appendFixtureFile(t, brainPath(root, "catalog.md"),
					"- `guides/demo.md`\n  - Description: Demo.\n  - Read If: short\n"+blank+
						"\n    continued\n  - Read If: Following.\n")
				assertViolations(t, root, []string{
					"catalog.md: Read If continues on a following line",
				})
			})
		}
	})

	t.Run("same indent does not continue", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n  - Description: Demo.\n  - Read If: short\n  plain paragraph\n")
		assertViolations(t, root, nil)
	})

	t.Run("empty value and continuation ordering", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n"+
				"  - Description:\n  - Read If: Following.\n"+
				"  - Description:\n    wrapped value\n"+
				"  - Description: \n")
		assertViolations(t, root, []string{
			"catalog.md: Description has no value on its label line",
			"catalog.md: Description continues on a following line",
			"catalog.md: Description has no value on its label line",
		})
	})

	t.Run("unterminated final line is measured", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n  - Description: Demo.\n  - Read If: "+strings.Repeat("y", 321))
		assertViolations(t, root, []string{
			"catalog.md: Read If is 321 bytes, over the 320-byte limit (" +
				strings.Repeat("y", 48) + "…)",
		})
	})

	t.Run("unterminated wrapped final line is refused", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `guides/demo.md`\n  - Description: short\n    "+strings.Repeat("x", 190))
		assertViolations(t, root, []string{
			"catalog.md: Description continues on a following line",
		})
	})
	t.Run("subcatalog budgets report the subcatalog path", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n# Spec catalog\n\n"+
				"- `specs/demo/`\n  - Description: "+strings.Repeat("x", 201)+
				"\n  - Read If: "+strings.Repeat("y", 321)+"\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n")
		assertViolations(t, root, []string{
			"specs/catalog.md: Description is 201 bytes, over the 200-byte limit (" +
				strings.Repeat("x", 48) + "…)",
			"specs/catalog.md: Read If is 321 bytes, over the 320-byte limit (" +
				strings.Repeat("y", 48) + "…)",
		})
	})

	t.Run("subcatalog continuation and empty value report rel", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n# Spec catalog\n\n"+
				"- `specs/demo/`\n  - Description: Demo contracts.\n  - Read If: Working.\n"+
				"  - Description:\n    wrapped value\n  - Read If:\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n")
		assertViolations(t, root, []string{
			"specs/catalog.md: Description continues on a following line",
			"specs/catalog.md: Read If has no value on its label line",
		})
	})

	t.Run("budgets apply across catalogs in sorted order", func(t *testing.T) {
		t.Parallel()
		root := newFixtureBrain(t)
		writeFixtureFile(t, brainPath(root, "adr/catalog.md"),
			"# ADR catalog\n\n  - Description: "+strings.Repeat("a", 201)+"\n")
		writeFixtureFile(t, brainPath(root, "specs/catalog.md"),
			"---\ndescription: 'Demo specs.'\nread_if: 'Working.'\n---\n\n# Spec catalog\n\n"+
				"- `specs/demo/`\n  - Description: "+strings.Repeat("s", 201)+
				"\n  - Read If: Working.\n")
		appendFixtureFile(t, brainPath(root, "catalog.md"),
			"- `adr/catalog.md`\n  - Description: ADR catalog.\n  - Read If: Locating ADRs.\n"+
				"- `specs/catalog.md`\n  - Description: Spec catalog.\n  - Read If: Locating specs.\n")
		assertViolations(t, root, []string{
			"adr/catalog.md: Description is 201 bytes, over the 200-byte limit (" +
				strings.Repeat("a", 48) + "…)",
			"specs/catalog.md: Description is 201 bytes, over the 200-byte limit (" +
				strings.Repeat("s", 48) + "…)",
		})
	})
}

func TestBrainCheckDiagnosticOrder(t *testing.T) {
	t.Parallel()
	root := newFixtureBrain(t)
	writeFixtureFile(t, brainPath(root, "index/index.md"), "# Index\n")
	writeFixtureFile(t, brainPath(root, "specs/demo/contract.md"),
		"---\ndescription: unquoted\nread_if: 'Working.'\n---\n\n"+
			"- [gone](../../guides/gone.md)\n"+
			"- See `../guides/gone-ref.md` and `.operator/notes.md`.\n"+
			"- cites plans/demo-plan.md\n")
	writeFixtureFile(t, brainPath(root, "guides/orphan.md"), "# Orphan\n")
	appendFixtureFile(t, brainPath(root, "catalog.md"),
		"- `guides/removed.md`\n  - Read If: Implementing the demo.\n"+
			"  - Description: "+strings.Repeat("x", 201)+"\n")
	assertViolations(t, root, []string{
		"index/index.md: missing description",
		"index/index.md: missing read_if",
		"specs/demo/contract.md: description: the value must be a single-quoted string on the key line",
		"specs/demo/contract.md: broken link ../../guides/gone.md",
		"catalog.md: missing reference guides/removed.md",
		"specs/demo/contract.md: missing reference ../guides/gone-ref.md",
		"catalog.md: guides/removed.md: no such file",
		"catalog.md: guides/orphan.md: no catalog entry",
		"specs/demo/contract.md: cites a plan (8:- cites plans/demo-plan.md)",
		"catalog.md: Read If restates the description (24:   - Read If: Implementing the demo.)",
		"specs/demo/contract.md: private partition reference (7:- See `../guides/gone-ref.md` and `.operator/notes.md`.)",
		"catalog.md: Description is 201 bytes, over the 200-byte limit (" +
			strings.Repeat("x", 48) + "…)",
	})
}

func TestBrainReferenceTargets(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name:    "duplicate at index one is removed",
			content: "`specs/a.md` `specs/a.md`",
			want:    []string{"specs/a.md"},
		},
		{
			name:    "leading fragment strips to empty",
			content: "`#part.md`",
			want:    []string{""},
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()
			if got := brainReferenceTargets(testCase.content); !slices.Equal(got, testCase.want) {
				t.Fatalf("brainReferenceTargets() = %#v, want %#v", got, testCase.want)
			}
		})
	}
}

func TestIsExternalLink(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"", "http://example.com", "https://example.com", "mailto:x@example.com"} {
		if !isExternalLink(target) {
			t.Errorf("isExternalLink(%q) = false, want true", target)
		}
	}
	for _, target := range []string{"guide.md", "#fragment"} {
		if isExternalLink(target) {
			t.Errorf("isExternalLink(%q) = true, want false", target)
		}
	}
}

func TestCatalogEntries(t *testing.T) {
	t.Parallel()
	got := catalogEntries("`specs/<system>/` and `guides/gone.md` and `plans/one.md`\n")
	want := []string{"guides/gone.md", "plans/one.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("catalogEntries() = %#v, want %#v", got, want)
	}
}

func TestCatalogSubsystemsReadDirectoryErrorDiscardsPartialEntries(t *testing.T) {
	root := newFixtureBrain(t)
	brain := filepath.Join(root, ".operator-shared")
	entries, err := os.ReadDir(filepath.Join(brain, "specs"))
	if err != nil {
		t.Fatalf("read fixture specs: %v", err)
	}
	previous := readDirectory
	t.Cleanup(func() { readDirectory = previous })
	readDirectory = func(string) ([]os.DirEntry, error) {
		return entries, errors.New("boom")
	}
	if got := catalogSubsystems(brain); got != nil {
		t.Fatalf("catalogSubsystems() = %#v, want nil on error", got)
	}
}

func TestWalkRegularFilesSortsAcrossRoots(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	first := filepath.Join(root, "a")
	second := filepath.Join(root, "b")
	writeFixtureFile(t, filepath.Join(second, "file.txt"), "second\n")
	writeFixtureFile(t, filepath.Join(first, "file.txt"), "first\n")
	got := walkRegularFiles([]string{second, first}, func(string) bool { return true })
	want := []string{filepath.Join(first, "file.txt"), filepath.Join(second, "file.txt")}
	if !slices.Equal(got, want) {
		t.Fatalf("walkRegularFiles() = %#v, want %#v", got, want)
	}
}

func TestMarkdownFilesSkipsNonRegularEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFixtureFile(t, filepath.Join(root, "real.md"), "# Real\n")
	if err := os.Mkdir(filepath.Join(root, "directory.md"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real.md"), filepath.Join(root, "link.md")); err != nil {
		t.Fatal(err)
	}
	got := markdownFiles(root)
	want := []string{filepath.Join(root, "real.md")}
	if !slices.Equal(got, want) {
		t.Fatalf("markdownFiles() = %#v, want %#v", got, want)
	}
}

func TestWalkRegularFilesContinuesPastWalkError(t *testing.T) {
	previous := walkDirectory
	t.Cleanup(func() { walkDirectory = previous })
	sentinel := errors.New("walk failed")
	var callbackErr error
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		callbackErr = fn(filepath.Join(root, "missing.md"), nil, sentinel)
		return callbackErr
	}
	if got := walkRegularFiles([]string{"/any"}, func(string) bool { return true }); got != nil {
		t.Fatalf("walkRegularFiles() = %#v, want nil on walk error", got)
	}
	if callbackErr != nil {
		t.Fatalf("callback error = %v, want nil so the walk continues", callbackErr)
	}
}

func TestCheckTreeReadErrorsReportsAndContinues(t *testing.T) {
	previous := walkDirectory
	t.Cleanup(func() { walkDirectory = previous })
	sentinel := errors.New("walk failed")
	var walked []string
	walkDirectory = func(root string, fn fs.WalkDirFunc) error {
		if err := fn(filepath.Join(root, "guides", "locked"), nil, sentinel); err != nil {
			return err
		}
		walked = append(walked, "sibling")
		return fn(filepath.Join(root, "guides", "sibling.md"), nil, nil)
	}
	got := checkTreeReadErrors("/brain")
	want := []string{"guides/locked: walk failed"}
	if !slices.Equal(got, want) {
		t.Fatalf("checkTreeReadErrors() = %#v, want %#v", got, want)
	}
	if !slices.Equal(walked, []string{"sibling"}) {
		t.Fatalf("visited = %#v, want sibling visited after the error", walked)
	}
}

func TestBrainCheckReportsUnreadableDirectoryAndSiblingViolation(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root, cannot make a directory unreadable")
	}
	root := newFixtureBrain(t)
	locked := brainPath(root, "guides/locked")
	if err := os.Mkdir(locked, 0o750); err != nil {
		t.Fatalf("create locked directory: %v", err)
	}
	writeFixtureFile(t, brainPath(root, "guides/unlisted.md"), "# Unlisted guide\n")
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatalf("make directory unreadable: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o750) })
	violations := Check(root)
	if len(violations) != 2 {
		t.Fatalf("Check() = %#v, want unreadable directory and sibling violation", violations)
	}
	if !strings.HasPrefix(violations[0], "guides/locked: ") {
		t.Fatalf("first violation = %q, want unreadable guides/locked", violations[0])
	}
	wantSibling := "catalog.md: guides/unlisted.md: no catalog entry"
	if violations[1] != wantSibling {
		t.Fatalf("second violation = %q, want %q", violations[1], wantSibling)
	}
}

func TestBrainCheckReportsUnreadableRegularFile(t *testing.T) {
	root := newFixtureBrain(t)
	unreadable := brainPath(root, "specs/demo/contract.md")
	previous := readFile
	t.Cleanup(func() { readFile = previous })
	readFile = func(path string) (string, error) {
		if path == unreadable {
			return "", errors.New("permission denied")
		}
		return previous(path)
	}
	assertViolations(t, root, []string{"specs/demo/contract.md: permission denied"})

	writeFixtureFile(t, brainPath(root, "guides/unlisted.md"), "# Unlisted guide\n")
	assertViolations(t, root, []string{
		"specs/demo/contract.md: permission denied",
		"catalog.md: guides/unlisted.md: no catalog entry",
	})
}

func TestReadFileError(t *testing.T) {
	t.Parallel()
	content, err := readFile(filepath.Join(t.TempDir(), "missing.md"))
	if content != "" || err == nil {
		t.Fatalf("readFile(missing) = (%q, %v), want (\"\", error)", content, err)
	}
}

func TestCheckersSkipUnreadableFiles(t *testing.T) {
	root := newFixtureBrain(t)
	brain := filepath.Join(root, ".operator-shared")
	tests := []struct {
		name    string
		content string
		run     func() []string
	}{
		{
			name:    "frontmatter",
			content: "",
			run:     func() []string { return checkFrontmatter(brain) },
		},
		{
			name:    "frontmatter yaml",
			content: "---\ndescription: unquoted\n---\n",
			run:     func() []string { return checkFrontmatterYAML(brain) },
		},
		{
			name:    "links",
			content: "[gone](missing.md)\n",
			run:     func() []string { return checkLinks(brain) },
		},
		{
			name:    "brain references",
			content: "`../guides/missing.md`\n",
			run:     func() []string { return checkBrainReferences(root, brain) },
		},
		{
			name:    "plan citations",
			content: "plans/one.md\n",
			run:     func() []string { return checkPlanCitations(brain) },
		},
		{
			name:    "read if style",
			content: "  - Read If: Implementing the demo.\n",
			run:     func() []string { return checkReadIfStyle(brain) },
		},
		{
			name:    "partition isolation",
			content: "`.operator/notes.md`\n",
			run:     func() []string { return checkPartitionIsolation(brain) },
		},
		{
			name:    "catalog entry budget",
			content: "- Description: " + strings.Repeat("x", 201) + "\n",
			run:     func() []string { return checkCatalogEntryBudget(brain) },
		},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			previous := readFile
			t.Cleanup(func() { readFile = previous })
			readFile = func(string) (string, error) { return testCase.content, errors.New("unreadable") }
			if got := testCase.run(); len(got) != 0 {
				t.Fatalf("%s = %#v, want no violations for unreadable files", testCase.name, got)
			}
		})
	}
}
