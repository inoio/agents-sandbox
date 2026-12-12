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

## Before you start

You need a Claude plan and an `opencode2` sandbox with OpenCode 2.2.3 or newer, which is where the Claude Agent
provider was added. The launcher installs the latest OpenCode 2 by default; pin an older one with `--agent-version`
only if you know it has the provider.

You also need an agents-sandbox release that pins microsandbox 0.8.5 or newer. Older runtimes refuse to execute a
binary from the home volume with `Permission denied` (see
[this fixed microsandbox issue](https://github.com/superradcompany/microsandbox/issues/2121)).

## Installation

Choose one of the two install methods. Both end up on the home volume, so the install survives stopping the sandbox
and recreating it; they differ in who owns the version.

### Install with your project Dockerfile

Use this method to persist the installation across home volume resets. Add the install to the end of the final stage
in `.agents-sandbox/Dockerfile`; `USER dev` installs it into the sandbox user's home directory inside the image:

```dockerfile
# .agents-sandbox/Dockerfile
FROM agents-sandbox/runner-base:latest

USER dev
ARG CLAUDE_CODE_VERSION=2.1.332
ENV DISABLE_AUTOUPDATER=1
RUN curl -fsSL https://claude.ai/install.sh -o /tmp/claude-install.sh \
 && bash /tmp/claude-install.sh "$CLAUDE_CODE_VERSION" \
 && test -x /home/dev/.local/bin/claude
```

The `ARG` and `ENV` lines are optional: drop the `ARG` line and the `$CLAUDE_CODE_VERSION` argument to install the
latest release, and drop `DISABLE_AUTOUPDATER` to let Claude Code update itself in the sandbox.

If a sandbox already exists, stop it, then build the image and migrate its home volume:

```console
agents-sandbox stop --agent opencode2
agents-sandbox build --agent opencode2
agents-sandbox volume migrate --agent opencode2
```

`volume migrate` creates a new volume from the image and copies your current home on top. The next run recreates the
sandbox on it, and `--rm` removes the old volume after a successful copy. A file the volume already has wins over the
image's copy, so this adds an install the volume lacks without replacing one it has. See
[Changes to the image's home directory]({% link sandboxes.md %}#changes-to-the-images-home-directory).

### Install in a running sandbox

This method keeps the install self-updating, but you repeat it on each volume reset or removal.

> **Note:** Switching from the Dockerfile method? Remove its `USER`, `ARG`, `ENV`, and `RUN` lines from
> `.agents-sandbox/Dockerfile` and run `agents-sandbox build --agent opencode2` first. The image's
> `ENV DISABLE_AUTOUPDATER=1` keeps background updates off until you do.

Stop the sandbox first: a VM started before an agents-sandbox upgrade keeps the runtime it started with.

```console
agents-sandbox stop --agent opencode2
agents-sandbox shell --agent opencode2
curl -fsSL https://claude.ai/install.sh | bash
exit
```

Append a version to pin the first install, for example `bash -s -- 2.1.332`. The installer puts `claude` in
`~/.local/bin`, which is first on the sandbox's `PATH`, and the install stays on the home volume.

Claude Code owns its version here: background updates are on unless the image still sets `DISABLE_AUTOUPDATER=1`,
and `claude update` moves the install to the latest release, which also fixes OpenCode's "Claude Code … is too old"
error.

## Sign in and connect

Sign in as your sandbox user so the login is stored on the home volume:

```console
agents-sandbox shell --agent opencode2
claude auth login
exit
```

The login prints a URL; agents-sandbox opens it in your host browser
and passes the browser's return to the callback inside the sandbox
(see [Opening links]({% link configuration/opening-links.md %}#logging-in-to-an-agent)). That hand-over runs only while
`open-links` is on. If you turned it off with `--open-links=false`, leave the shell and start a new
`agents-sandbox shell --agent opencode2` without the flag before signing in again; if a config file or
`AGENTS_SANDBOX_OPEN_LINKS` turns it off, undo that first. Either way the hand-over starts with the new shell. If the
login's port is already in use on your computer, agents-sandbox refuses to open the sign-in link because it cannot
listen on that port. Rerun `claude auth login` to make the login pick another port, or open the manual sign-in URL it
prints yourself and paste the code that page shows into the login's `Paste code here` prompt; a code from the localhost
callback page is rejected.

Now connect the provider in your OpenCode client:

- **In-VM TUI:** run `agents-sandbox run --agent opencode2`, then `/connect` and choose **Claude Agent**.
- **Opencode Desktop:** attach to the sandbox as described in
  [Connect Opencode Desktop]({% link recipes/connect-desktop.md %}), then run `/connect` and choose **Claude Agent**.

Run `/models` afterwards to pick a Claude model. The model list comes from Claude Code, and effort levels appear as
variants, such as `claude-agent/opus#high`.
