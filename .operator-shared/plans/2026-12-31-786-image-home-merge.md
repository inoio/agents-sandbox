---
description: 'Design for merging an image change''s /home/dev files into the home volume per file on the keep path (#786): manifest, three-way rule, throwaway-VM merge.'
read_if: 'Working on #786; a project Dockerfile writing under /home/dev; home-volume `keep` losing image home files; home manifest label or HomeState manifest.'
---

# Per-file merge of the image's home changes into the home volume

## Decision

- The home volume's `keep` path merges the image's `/home/dev` changes into the volume per file, silently.
  `migrate` and `reset` are unchanged; `reset` stays an explicit command.
- The merge runs in one throwaway VM. Rejected: the boot-time merge (makes the image home visible outside
  `/home/dev`, changes the boot path, needs partial-merge retry state) and the keep-silently fallback (never
  delivers new image files). The throwaway VM costs only on a real home change and reuses the existing prefill and
  copy machinery.
- No new config key and no prompt anywhere on the merge path.

## Manifest

At image build time the runner image records a manifest of `/home/dev` in a versioned image label, readable from
image inspect without a VM. The manifest is the set of entries under `/home/dev`: path, type (regular file,
directory, symlink), mode, and content digest; regular files also carry size and mtime for stat-first hashing.
Symlink targets and directory structure are part of the entry; a path's type change compares as a content change.
The encoding is compact and canonical (stable order, no timestamps beyond file mtime); its exact format is the
builder's call.

`state.HomeState` records the manifest of the image the volume was last synced with.

## Fast path (hard requirement)

Before any volume access or VM creation, compare the image's manifest label with the recorded state manifest. Equal
manifests — every agent upgrade or any change outside `/home/dev` — do nothing beyond today's state write: no walk,
no hash, no output. A state without a manifest is not equal; it takes the first-run rule below.

## Merge on `keep`

The merge applies whichever way `keep` was chosen: the default, configured `keep`, the `ask` answer `keep`, and the
non-interactive fallback under `ask`. Base is the recorded manifest, ours is the volume, theirs is the new image
manifest. Per path:

| Case | Action |
|---|---|
| New in image, absent in volume | Copy in |
| In base, absent in volume, unchanged in image (user deleted it) | Leave deleted |
| Changed in image, volume equals base | Update to image's entry |
| In base, removed from image, volume equals base | Remove from volume |
| Changed in both (including a type conflict) | Keep the user's entry; print one info line naming the path |
| In base, absent in volume, changed or removed in image | User's deletion wins; leave absent |
| User-created or user-changed, image does not touch | Leave untouched |

Equality against base is by digest; read the volume entry's content only where stat (mode, size, mtime) differs
from base, then hash to decide. Directories are created as needed for copied entries and removed only when the
merge itself emptied them from the base; a non-empty directory is never removed.

The merge runs in one throwaway VM against the existing volume. Do not record the new manifest until the merge has
succeeded; on failure the volume and recorded manifest stay as before and the next run retries. After success, write
the new manifest with the new image digest. The project VM is still recreated on the new image as today;
`--dry-run-vm` records nothing and starts no merge VM.

## Pre-manifest state

A state written before this change has no manifest. The first run treats every image file as new or conflicting:
copy entries absent from the volume, keep entries that exist (count them, do not print each), print at most one
summary line, and record the new manifest after success. Never error on the missing manifest.

## Acceptance

- A project Dockerfile change that adds a file under `/home/dev` puts it into the existing volume on a `keep` run,
  without a prompt.
- A file changed in both image and volume keeps the user's version and is named in one info line.
- A file the user deleted stays deleted when the image leaves it untouched.
- An agent upgrade with an equal manifest prints nothing about the home.
- A pre-manifest state syncs without error and prints at most one summary line.
- Equal manifests cost no VM, no volume access, and no home walk.
- Docs (`docs/sandboxes.md` home-volume section and `docs/configuration/launcher.md` key table) describe the merge
  rule and replace the current "reset or transfer by hand" limitation.

## Out of scope

- Making `reset` an automatic action.
- Changing `home-volume.on-image-change` or its dialog (#845, #846 landed).
- Merging on `migrate` or `reset`.
