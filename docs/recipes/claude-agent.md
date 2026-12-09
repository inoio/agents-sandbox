---
title: Use Claude Agent in an OpenCode 2 Sandbox
description: "Install Claude Code into an opencode2 sandbox and sign it in, so OpenCode's Claude Agent provider can use a Claude plan."
layout: default
parent: Recipes
nav_order: 35
---
# Use Claude Agent in an OpenCode 2 Sandbox

OpenCode's Claude Agent provider does not call Anthropic directly: it runs Claude Code on the same machine as the
OpenCode server and uses that login. This recipe installs Claude Code into an `opencode2` sandbox and signs it in, so
the provider works from Opencode Desktop and from the in-VM TUI with a Claude plan.

> **Note:** Run Claude Code's installer as root, not as your sandbox user, and use the binary from `/usr/local/bin`. The
> installer's normal location in your home directory cannot execute in a sandbox on the current microsandbox runtime
> (see [Why the binary cannot live in your home directory](#why-the-binary-cannot-live-in-your-home-directory)).

## Before you start

You need a Claude plan and an `opencode2` sandbox with OpenCode 2.2.3 or newer, which is where the Claude Agent
provider was added. The launcher installs the latest OpenCode 2 by default; pin an older one with `--agent-version`
only if you know it has the provider.

Choose one of the two install methods. The project Dockerfile survives sandbox recreation; a root shell install does
not.

## Install with your project Dockerfile

Add the install to `.agents-sandbox/Dockerfile` in the project root. If the file already exists, add the `USER`, `ARG`,
`ENV`, and `RUN` lines to the end of its final stage. `USER root` makes the install run as root even when the existing
body ends with `USER dev`. The installer writes into the build user's home directory inside the image, not your sandbox
home.

```dockerfile
FROM agents-sandbox/runner-base:latest

USER root
ARG CLAUDE_CODE_VERSION=2.1.340
ENV DISABLE_AUTOUPDATER=1
RUN curl -fsSL https://claude.ai/install.sh | bash -s -- "$CLAUDE_CODE_VERSION" \
    && cp -L "$HOME/.local/bin/claude" /usr/local/bin/claude
```

Build the image, or let the next run rebuild it because the Dockerfile changed:

```console
agents-sandbox build --agent opencode2
```

The `ENV` disables Claude Code's self-updater. Without it, an update can write a new binary to a location your sandbox
user owns, such as your home directory, where it cannot run until the microsandbox fix ships. The body runs for every
agent image the project builds, so other agents you use in this project also get Claude Code on their `PATH`.

## Install in a running sandbox

Use this method for a quick test without rebuilding the image. Open a root shell in the `opencode2` sandbox, run the
installer, and copy the binary out of root's home directory:

```console
agents-sandbox shell --root --agent opencode2
```

```console
curl -fsSL https://claude.ai/install.sh | bash
cp -L "$HOME/.local/bin/claude" /usr/local/bin/claude
exit
```

Name the agent on every `shell` command. A bare `agents-sandbox shell` uses your configured default agent, so it can
open a different sandbox and home volume than the `opencode2` VM this recipe targets.

The install lives on the sandbox's root filesystem, so it disappears when the sandbox is recreated: an image or config
change, or removing the sandbox. `agents-sandbox stop --agent opencode2` keeps it. This method leaves Claude Code's
self-updater enabled; rerun the installer and copy step to change versions. Move to the Dockerfile method when you want
the install to persist.

## Sign in and connect

Sign in as your sandbox user so the login is stored on the home volume. If an earlier install attempt left a binary
in your home directory, remove it first: `~/.local/bin` comes before `/usr/local/bin` on `PATH`.

```console
agents-sandbox shell --agent opencode2
rm -f ~/.local/bin/claude
claude --version
claude auth login
exit
```

`claude --version` must report 2.1.248 or newer. The login prints a URL; agents-sandbox opens it in your host browser
and forwards the loopback callback into the sandbox. If the callback does not complete, use the paste-code prompt the
login shows.

Now connect the provider in your OpenCode client:

- **Opencode Desktop:** attach to the sandbox as described in
  [Connect Opencode Desktop]({% link recipes/connect-desktop.md %}), then run `/connect` and choose **Claude Agent**.
- **In-VM TUI:** run `agents-sandbox run --agent opencode2`, then `/connect` and choose **Claude Agent**.

Run `/models` afterwards to pick a Claude model. The model list comes from Claude Code, and effort levels appear as
variants, such as `claude-agent/opus#high`.

## Why the binary cannot live in your home directory

Claude Code's installer downloads the binary to `$HOME/.claude/downloads`, executes it, and installs the result into
`~/.local/bin`. It has no option to install somewhere else, and it refuses to run under `sudo`.

In the sandbox, your home directory is a microsandbox volume. On the microsandbox runtime agents-sandbox currently
ships, executing an ELF binary from that volume fails with `Permission denied`, even though the file is executable and
scripts on the same volume run. The runtime rejects the read of the `security.capability` attribute that the kernel
performs on `execve`. `/usr/local/bin` and the installer's home directory are on the image's root filesystem, so
binaries there run normally.

The bug is fixed upstream in microsandbox ([#2121](https://github.com/superradcompany/microsandbox/issues/2121), fixed
by [#2125](https://github.com/superradcompany/microsandbox/pull/2125)) but not yet in a stable release. Once
agents-sandbox uses a microsandbox version with the fix, the installer works as documented and this recipe only needs
the sign-in step.
