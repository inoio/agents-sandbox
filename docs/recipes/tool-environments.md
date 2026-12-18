---
title: Keep Tool Environments Out of /workspace
description: "Keep tool-generated environments such as Python virtual environments out of the shared project tree, so the host and sandbox each run tools with an environment built for their side."
layout: default
parent: Recipes
nav_order: 75
---

# Keep Tool Environments Out of /workspace

Some tools create an environment directory in your project: installed packages, an interpreter or runtime, and scripts that point at where they were created. That environment works only on the side that created it. When the sandbox creates one inside `/workspace`, your machine sees files shaped for the sandbox's operating system and paths that do not exist on your machine.

Share the source files, dependency manifests, and lockfiles between the host and the sandbox. Create the environment separately on each side, and keep the sandbox's environment under `/home/dev`, outside `/workspace`.

> **Note:** Share the recipe, not the generated environment. The host and the sandbox are different operating systems with different absolute paths.

## What to share and what to keep separate

`/workspace` is the tree both sides see. Keep source code, configuration, `pyproject.toml`, `package.json`, lockfiles, and similar inputs there.

Each side creates its own generated environment on its own storage:

- **Host:** let the tool create the environment where it normally does, such as `.venv` in the checkout. The host creates its own symlinks and writes host paths.
- **Sandbox:** point the tool at a path under `/home/dev`, which lives in the sandbox's persistent home volume. The sandbox creates its own symlinks and writes sandbox paths there.

Do not let the sandbox create the environment inside `/workspace`, and do not point the sandbox at a host-created environment in `/workspace`. Remove a generated environment that the sandbox already created in `/workspace`, then recreate it on the host.

## Python with uv

For projects using `uv`, tell the sandbox to put the project environment under its home directory instead of `.venv`. Add the setting to `.agents-sandbox/env`, or to `~/.config/agents-sandbox/env` if it should apply to every project:

```shell
# .agents-sandbox/env
UV_PROJECT_ENVIRONMENT=/home/dev/.venvs/project
```

`pyproject.toml` and `uv.lock` stay in `/workspace` and remain shared. Create the host environment on your machine, then create the sandbox environment inside the sandbox:

```console
$ uv sync --locked
$ agents-sandbox shell
$ uv sync --locked
$ exit
```

If `uv` is not installed in the sandbox image yet, add it in `.agents-sandbox/Dockerfile` as you would any other tool; see [Runner Image]({% link runner-image.md %}).

Both sides now use their own environment. Check that the interpreter prefix differs:

```console
$ uv run --locked python -c 'import sys; print(sys.prefix)'
/home/you/projects/example/.venv
```

Inside the sandbox, the same command prints `/home/dev/.venvs/project`.

## Other tools

Other tools follow the same split. Check whether the generated directory contains symlinks, absolute paths, or platform-specific binaries. If it does, share only its manifest and lockfile, and look for a setting that moves the environment or cache outside `/workspace`. When the tool has no such setting, create the environment only on the side that uses it instead of sharing it through `/workspace`.

## Why sandbox-created environments fail on the host

On a Linux host, a symlink created by the sandbox under `/workspace` is stored on the host as a regular file whose contents are the link target. Host tools cannot execute that placeholder, so a command such as `uv run` fails with `Permission denied (os error 13)` when it queries `.venv/bin/python3`.

The paths inside the environment do not match either. Scripts created in the sandbox contain `/workspace` or `/home/dev` paths and links to the sandbox's Python; those paths do not exist on the host, and a Linux sandbox environment cannot run on a macOS host. Permissions and relinking do not make one environment portable across the boundary; creating one environment per side does.
