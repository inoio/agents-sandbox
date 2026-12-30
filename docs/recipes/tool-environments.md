---
title: Keep Tool Environments Out of /workspace
description: "Why symlinks created inside the sandbox stay file-backed on the host, how that breaks a sandbox-created Python venv, and how to give the host and sandbox separate environments."
layout: default
parent: Recipes
nav_order: 75
---

# Keep Tool Environments Out of /workspace

The sandbox shares your project with your machine through `/workspace`. A tool that builds an environment out of symlinks, such as a Python virtual environment, cannot safely put that environment there for the host to use. This recipe explains why, shows the failure it causes, and sets up a separate environment on each side with `uv` as the example.

## Why sandbox symlinks stay file-backed

On a Linux host, `/workspace` is mounted with strict metadata virtualization. A symlink created inside the sandbox is not a real host symlink. It is stored as a regular file whose contents are the link target, while the symlink mode lives in a sandbox xattr.

The runtime does this on purpose. A real host symlink created by the sandbox could point anywhere on your machine, such as a credential file or a host binary. Any host tool that follows it would read or execute what the sandbox chose. Storing the entry as a regular file keeps the host from following it: host tools only see the target path as text. Relaxing the mount policy to create real symlinks would weaken that boundary and identity virtualization for symlinks, which is why the launcher keeps it strict.

Even a real symlink would not make a shared environment portable. A virtual environment points at the interpreter that created it and its scripts record the absolute path where it was built (`/workspace/...` or `/home/dev/...`). Those paths do not exist on the host, and a Linux environment cannot run on a macOS host.

## The failure this avoids

A Python tool running in the sandbox creates `.venv` inside `/workspace`. Its interpreter aliases (`.venv/bin/python`, `python3`, and `python3.X`) are symlinks created in the sandbox. On a Linux host they appear as small regular files containing the target path, not as executable programs:

```console
$ uv run --locked kafka-test-data --help
error: Failed to query Python interpreter at `/home/you/project/.venv/bin/python3`
  Caused by: Permission denied (os error 13)
$ ls -la .venv/bin/python3
-rw------- 1 you you 10 Dec 18 09:20 .venv/bin/python3
$ readlink .venv/bin/python3
readlink: .venv/bin/python3: Invalid argument
$ cat .venv/bin/python3
python
```

Making the file executable does not help: it contains the target path, not a program. On a macOS host the symlink is real, but it points at a sandbox-only path, so host tools see a broken link instead.

The same boundary applies to any tool-generated environment under `/workspace` that relies on symlinks or absolute paths. Package-manager binary links and scripts that embed the build path hit it too.

## Fix: keep one environment per side

Share the project files that describe dependencies, and let each side create its own environment on storage it owns:

- **Host:** let the tool create the environment where it normally does, such as `.venv` in the checkout. The host writes its own symlinks and host paths.
- **Sandbox:** point the tool at a path under `/home/dev`, outside `/workspace`. The sandbox home directory is stored in the sandbox's persistent home volume, where its symlinks and paths work normally.

If the sandbox already created an environment in `/workspace`, remove it and recreate it on the host with the host tool.

### Example: Python with uv

Tell `uv` in the sandbox to use a project environment under `/home/dev`. Add this line to `.agents-sandbox/env`, or to `~/.config/agents-sandbox/env` if it should apply to every project:

```shell
# .agents-sandbox/env
UV_PROJECT_ENVIRONMENT=/home/dev/.venvs/project
```

Approve the changed project config when agents-sandbox prompts. `pyproject.toml` and `uv.lock` stay in `/workspace` and are shared by both sides.

Create the host environment on your machine, then create the sandbox environment inside the sandbox:

```console
$ uv sync --locked
$ agents-sandbox shell
$ uv sync --locked
$ exit
```

If `uv` is not installed in the sandbox image yet, add it in `.agents-sandbox/Dockerfile` as you would any other tool; see [Runner Image]({% link runner-image.md %}).

Both sides now use their own environment. Check that each resolves its own interpreter prefix:

```console
$ uv run --locked python -c 'import sys; print(sys.prefix)'
/home/you/projects/example/.venv
```

Inside the sandbox, the same command prints `/home/dev/.venvs/project`.

## Other tools

Other tools follow the same split. Check whether the generated directory contains symlinks, absolute paths, or platform-specific binaries. If it does, share only its manifest and lockfile, and look for a setting that moves the environment or cache outside `/workspace`. When the tool has no such setting, create the environment only on the side that uses it instead of sharing it through `/workspace`.
