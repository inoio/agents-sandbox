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
[Why the install can live in your home directory](#why-the-install-can-live-in-your-home-directory)).

Choose one of the two install methods. Both live on the home volume, so both survive stopping the sandbox and
recreating it; they differ in who owns the version.

## Install in a running sandbox

This is the quickest method and keeps the install self-updating. Run the installer as your sandbox user:

```console
agents-sandbox shell --agent opencode2
curl -fsSL https://claude.ai/install.sh | bash
exit
```

Append a version to pin the first install, for example `bash -s -- 2.1.332`. The installer puts `claude` in
`~/.local/bin`, which is first on the sandbox's `PATH`, and the install stays on the home volume. It disappears only
when the home volume goes away.

Claude Code owns its version here: background updates are on, and `claude update` moves the install to the latest
release, which also fixes OpenCode's "Claude Code … is too old" error.

If you used an earlier version of this recipe's Dockerfile method, install Claude Code with the running-sandbox method
first, then remove that method's `USER`, `ARG`, `ENV`, and `RUN` lines from `.agents-sandbox/Dockerfile`, rebuild the
image, and restart the sandbox on it. Its `ENV DISABLE_AUTOUPDATER=1` applies to this install too, so background updates
stay off until the sandbox runs the rebuilt image; until then, the `/usr/local/bin/claude` copy that version baked into
the image is shadowed by `~/.local/bin`, which comes first on the managed base's `PATH`.

## Install with your project Dockerfile

Use this method to pin the version every new home volume starts with, for example so a team gets the same one. Add
the install to `.agents-sandbox/Dockerfile` in the project root. If the file already exists, add the `USER`, `ARG`,
`ENV`, and `RUN` lines to the end of its final stage. `USER root` makes the install run as root even when the existing
body ends with `USER dev`, and `HOME=/home/dev` on the `RUN` places the install in the sandbox user's home directory
inside the image. The download goes to a file first so a failed fetch fails the build instead of `bash` reading an empty
script, and the final `test -x` fails the build unless the installer put `claude` in `/home/dev/.local/bin`, which is
what reaches a new home volume.

```dockerfile
# .agents-sandbox/Dockerfile
FROM agents-sandbox/runner-base:latest

USER root
ARG CLAUDE_CODE_VERSION=2.1.332
ENV DISABLE_AUTOUPDATER=1
RUN curl -fsSL https://claude.ai/install.sh -o /tmp/claude-install.sh \
 && HOME=/home/dev bash /tmp/claude-install.sh "$CLAUDE_CODE_VERSION" \
 && test -x /home/dev/.local/bin/claude
```

Run `agents-sandbox build --agent opencode2` to build it now, or let the next run rebuild it because the Dockerfile
changed. When it creates a home volume, the launcher copies the image's home directory into it, so the install reaches a
**new** volume. An existing volume keeps its own home under the default `home-volume.on-image-change: keep`; choose
`reset` (or delete the volume) to pick up the image's install, while `migrate` keeps a copy the volume already has. See
[Changes to the image's home directory]({% link sandboxes.md %}#changes-to-the-images-home-directory).

The image owns the version here: `DISABLE_AUTOUPDATER=1` turns off background updates, and the `ARG` is what a new
volume gets. Run `claude update` to move an existing install deliberately, or bump the `ARG` and rebuild the image,
then start a new volume. The body runs for every agent image the project builds, so other agents you use in this
project also get Claude Code in their new home volumes.

## Sign in and connect

Sign in as your sandbox user so the login is stored on the home volume:

```console
agents-sandbox shell --agent opencode2
claude --version
claude auth login
exit
```

`claude --version` must report 2.1.248 or newer. The login prints a URL; agents-sandbox opens it in your host browser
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

- **Opencode Desktop:** attach to the sandbox as described in
  [Connect Opencode Desktop]({% link recipes/connect-desktop.md %}), then run `/connect` and choose **Claude Agent**.
- **In-VM TUI:** run `agents-sandbox run --agent opencode2`, then `/connect` and choose **Claude Agent**.

Run `/models` afterwards to pick a Claude model. The model list comes from Claude Code, and effort levels appear as
variants, such as `claude-agent/opus#high`.

## Why the install can live in your home directory

Your home directory is a microsandbox volume. Executing an ELF binary from that volume returned `Permission denied`
on microsandbox releases before 0.8.5, even though the file was executable: the runtime rejected the read of the
`security.capability` attribute that the kernel performs on `execve`. microsandbox 0.8.5 answers that read as absent,
which is the answer `execve` expects ([#2121](https://github.com/superradcompany/microsandbox/issues/2121), fixed by
[#2125](https://github.com/superradcompany/microsandbox/pull/2125)), so the installer and the installed `claude` run
from the volume.

A `Permission denied` running the downloaded or installed binary therefore means the sandbox is on an older runtime.
Upgrade agents-sandbox, then stop the sandbox and start it again — `agents-sandbox stop --agent opencode2`, then
`agents-sandbox run --agent opencode2` or `agents-sandbox shell --agent opencode2` as before. Until you stop it, the
launcher reuses the running VM, and that VM keeps the runtime that started it. Moving the binary out of the home
directory only works around the older runtime and gives up the home-volume install.
