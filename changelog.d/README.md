# Changelog fragments

This directory holds one fragment file per changelog-worthy change, so parallel pull requests never
edit the same file. `CHANGELOG.md` is assembled from these at release time and is not edited by hand
between releases.

## Add a fragment

Create `changelog.d/<slug>.<type>.md`, where:

- `<slug>` is the **PR number**. It is unique across pull requests, so two PRs cannot pick the same
  filename — an issue number is shared when several PRs close the same issue. The bullet text ends
  with a `(#<number>)` reference: the PR number when no issue applies, otherwise the issue number.
  The filename alone is not the reference. If you write the fragment before the PR exists, the helper
  numbers it with the next number after the latest PR or issue — the two share one number space — and
  you rename it to the real number once the PR is open, updating the bullet's `(#<number>)` reference
  too if it used the guess. The `changelog` CI check fails a pull request whose added fragment slug is
  not its own PR number.
- `<type>` is one of `added`, `changed`, `deprecated`, `docs`, `fixed` — the section the entry
  belongs to in `CHANGELOG.md`.
- `<n>` numbers several entries of the same type from one change (`103.changed-1.md`,
  `103.changed-2.md`); a single entry omits it.

Put one bullet's text in the file, **without** the leading `- `, wrapped to 120 columns like the rest
of the changelog. A change spanning two sections uses two files.

`./scripts/devtool.sh new-changelog-fragment <type> <description> [<number>]` creates the file, appends the
`(#<number>)` reference unless the description already ends with one, and prints its path:

```sh
./scripts/devtool.sh new-changelog-fragment fixed 'The entry text.'
```

When the change closes an issue, end the description with `(#<issue>)` yourself; the helper keeps it.
For a second entry of the same type, create the numbered file by hand — the helper writes the
unnumbered `<number>.<type>.md` and refuses to overwrite it.

## Choosing the number

GitHub assigns the PR number when the pull request is created, so it is not known before the first
push. The reliable order is to add the fragment once the PR exists and pass its number:

```sh
git push -u origin my-branch
gh pr create --fill            # prints the new number, e.g. .../pull/468
./scripts/devtool.sh new-changelog-fragment added 'The entry text.' 468
git add changelog.d/468.added.md && git commit -m "docs: add changelog fragment" && git push
```

The `changelog` check just re-runs on that push. To get the fragment into the first push, omit the
number: the command uses one past the latest issue or PR, which share one number space. This is a
guess: if someone else creates a PR or issue first, yours gets a higher number — then rename the file
to the real one before merging, or it can collide with the fragment the PR that took your number adds.
If the reference used the guessed number, update it too.

Example — `changelog.d/468.changed.md`:

```
Changelog entries are added as per-PR fragments in `changelog.d/` instead of editing `CHANGELOG.md`
directly, so pull requests no longer conflict on the changelog. (#468)
```

A required `changelog` check enforces a fragment whenever a pull request changes production code (a
docs-only or test-only change needs none). The full contract is in
[`.operator-shared/specs/ci/changelog-fragments.md`](../.operator-shared/specs/ci/changelog-fragments.md).

## Held fragments

`changelog.d/held/` holds fragments for a feature that is present in the code but not shipping in the
next release, such as learn mode behind `experimental.learn-mode`. A release assembles and deletes only
the top-level fragments; `held/` is a subdirectory, so the shape check and the changelog assembly
ignore it. Restore a held fragment to `changelog.d/` in the release that ships its feature, then
assemble it normally. Do not add new fragments to `held/` in a normal pull request — hold a fragment
only when a release is being cut and the feature's changelog entry must wait.
