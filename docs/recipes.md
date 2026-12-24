---
title: Recipes
description: "Hands-on, self-contained how-tos for common agents-sandbox workflows, from isolated worktree sessions to connecting a desktop client."
layout: default
nav_order: 30
has_children: true
has_toc: false
---
# Recipes

Hands-on how-tos for common workflows with agents-sandbox. Each recipe is
self-contained, so you can jump straight to the one you need.

- [Worktree Sessions]({% link branch-sessions.md %})
- [Connect Opencode Desktop]({% link recipes/connect-desktop.md %})
- [Connect Infinitary Desktop]({% link recipes/connect-infinitary.md %})
- [Expose a Dev Server]({% link recipes/expose-a-dev-server.md %})
- [Bare Checkout with Worktrees Inside]({% link recipes/bare-worktrees.md %})
- [Trust the Sandbox CA in Java]({% link recipes/java-ca-trust.md %})
- [Install Opencode Plugin Dependencies]({% link recipes/opencode-plugin-dependencies.md %})
- [Connect OpenChamber]({% link recipes/openchamber.md %})
- [Access Git Servers Without an SSH Key]({% link recipes/git-access.md %})
- [Reach Package Registries]({% link recipes/package-registries.md %})
- [Reuse Host Package Caches]({% link recipes/host-package-caches.md %})
- [Keep Tool Environments Out of /workspace]({% link recipes/tool-environments.md %})

## Request a recipe

If a setup you need is missing, ask for it. Open an issue at
[github.com/inoio/agents-sandbox/issues](https://github.com/inoio/agents-sandbox/issues) with what you are trying to
reach, what you have configured, and where the build or tool fails. A recipe for a common setup is also a welcome pull
request; keep it self-contained, verify it in a sandbox, and follow the [documentation styleguide](https://github.com/inoio/agents-sandbox/blob/main/STYLEGUIDE.md).

## Agent context (AGENTS.md)

An `AGENTS.md` in the working directory can orient the agent on being in a sandbox VM, available tooling etc. Here is a minimal, self-explanatory example you can copy and adapt:

```markdown
## Environment

You are running inside a sandbox VM, not on the host. Filesystem layout:

- `/workspace` bind mount of the host CWD, mounted rw.
- `~/.local/share/opencode/worktree/` git worktrees of `/workspace`, created by the agent's daemon

## Toolchain

Common CLI tools are preinstalled: git, curl, jq, yq, python3 etc. Node and npm are not; the pi agent's image adds them
under /opt/agents-sandbox/bin. Don't install additional tools yourself without permission.

No SSH keys in the VM. Git remotes use HTTPS with a configured token.
```

When you launch from inside a git worktree or a repository subdirectory, `/workspace` is bound to the enclosing
checkout root rather than your current directory.

