# Changelog fragments

This directory holds one fragment file per changelog-worthy change, so parallel pull requests never
edit the same file. `CHANGELOG.md` is assembled from these at release time and is not edited by hand
between releases.

## Add a fragment

Create `changelog.d/<slug>.<type>.md`, where:

- `<slug>` is the **PR number**. It is unique across pull requests, so two PRs cannot pick the same
  filename — an issue number is shared when several PRs close the same issue. The bullet text ends
  with a `(#<number>)` reference: the PR number when no issue applies, otherwise the issue number.
  The filename alone is not the reference. If you write the fragment before the PR
  exists, use the next number after the highest existing PR as the slug
  (`gh pr list --state all --limit 1 --json number` names it); the `changelog` CI check fails a pull
  request whose added fragment slug is not its own PR number, so rename the fragment to the real
  number once the PR is open.
- `<type>` is one of `added`, `changed`, `deprecated`, `docs`, `fixed` — the section the entry
  belongs to in `CHANGELOG.md`.
- `<n>` numbers several entries of the same type from one change (`103.changed-1.md`,
  `103.changed-2.md`); a single entry omits it.

Put one bullet's text in the file, **without** the leading `- `, wrapped to 120 columns like the rest
of the changelog. A change spanning two sections uses two files.

## Choosing the number

GitHub assigns the PR number when the pull request is created, so it is not known before the first
push. The reliable order is to add the fragment once the PR exists:

```sh
git push -u origin my-branch
gh pr create --fill            # prints the new number, e.g. .../pull/468
printf '%s\n' 'The entry text.' > changelog.d/468.added.md
git add changelog.d/468.added.md && git commit -m "docs: add changelog fragment" && git push
```

The `changelog` check just re-runs on that push. To get the fragment into the first push, predict the
number with

```sh
gh api 'repos/{owner}/{repo}/issues?state=all&per_page=1' --jq '.[0].number + 1'
```

(issues and PRs share one counter). This is a guess: if someone else creates a PR first, yours gets a
higher number — then rename the file to the real one before merging, or it can collide with the
fragment the PR that took your number adds.

Example — `changelog.d/468.changed.md`:

```
Changelog entries are added as per-PR fragments in `changelog.d/` instead of editing `CHANGELOG.md`
directly, so pull requests no longer conflict on the changelog.
```

A required `changelog` check enforces a fragment whenever a pull request changes production code (a
docs-only or test-only change needs none). The full contract is in
[`.operator-shared/specs/ci/ci-pipeline.md`](../.operator-shared/specs/ci/ci-pipeline.md).
