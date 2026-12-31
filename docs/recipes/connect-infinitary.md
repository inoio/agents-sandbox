---
title: Connect Infinitary Desktop
description: "Run the Infinitary first mate and crew in an agents-sandbox VM, and connect Infinitary Desktop over host loopback."
layout: default
parent: Recipes
nav_order: 22
---

# Connect Infinitary Desktop

Run [Infinitary](https://getinfinitary.com/)'s first mate and crew inside an agents-sandbox sandbox, and control them from Infinitary Desktop on the host. You start Infinitary in a shell and connect the desktop app over a port published on the host's loopback address.

> **Note:** The first mate and its crew share one sandbox. Keep the shell open while you use Infinitary. The desktop app can lose its connection when the shell ends.

## Before you start

Install agents-sandbox and [Infinitary Desktop](https://getinfinitary.com/downloads/) on your host, and use a Claude plan that includes Claude Code. The desktop app runs on the host. The sandbox runs Linux on both Linux and Apple silicon macOS hosts, so the Dockerfile selects a Linux package for the guest architecture. Start in a disposable Git checkout so you can test writes safely.

The recipe was tested end to end on Linux x86-64 with [Infinitary 0.8.20](https://github.com/infinitary-labs/infinitary-apps/releases/tag/v0.8.20) and Claude Code 2.1.357. The Dockerfile also selects the Linux arm64 package for Apple silicon; the full desktop workflow has not been tested on macOS. The example pins both versions for reproducibility. For a newer Infinitary release, use the same release on the desktop and in the sandbox, and update the release version and the package checksums together. You can also update the version passed to the Claude Code installer.

## Configure the checkout

Create `.agents-sandbox/config.yaml` in the checkout:

<!-- doc-example: config -->
```yaml
agent: opencode2
cpus: 2
memory: 8G
disk-size: 12G
network:
  profile: public
ports:
  - "47625:47623"
```

`agent` selects the agents-sandbox runner image. The recipe uses `shell` to start that sandbox without launching OpenCode. The `public` profile lets Infinitary and Claude Code reach their internet services while keeping guest access to the host and private networks blocked. The separate `ports` setting lets the desktop app reach the guest: `47625` is the port on the host's loopback address, and `47623` is the port Infinitary listens on inside the sandbox. If `47625` is busy, change the host port here and in [Connect Infinitary Desktop](#connect-infinitary-desktop). See [Networking]({% link configuration/networking.md %}#published-ports) for how port changes affect an existing sandbox.

Create `.agents-sandbox/Dockerfile` beside the config. The Dockerfile adds Infinitary and Claude Code to the runner image. Infinitary runs Claude Code in the sandbox, so the desktop app on the host does not supply the CLI or its login.

```dockerfile
FROM agents-sandbox/runner-base:latest

USER root
ARG INFINITARY_VERSION=0.8.20
RUN set -eu; \
    architecture=$(dpkg --print-architecture); \
    case "$architecture" in \
      amd64) checksum=ca9dc8ad38f073d9e6761552d33df257059d4f7d7d416668706766113b1009fe ;; \
      arm64) checksum=0d22eedcfcc4da1bdac5116b35cb6da45eed7055a855f2db36cbe76031d81ece ;; \
      *) echo "Unsupported Infinitary package architecture: $architecture" >&2; exit 1 ;; \
    esac; \
    release_url="https://github.com/infinitary-labs/infinitary-apps/releases/download/v${INFINITARY_VERSION}"; \
    curl -fsSL --retry 2 -o /tmp/infinitary.deb \
      "$release_url/infinitary-${INFINITARY_VERSION}-linux-${architecture}.deb"; \
    printf '%s  %s\n' "$checksum" /tmp/infinitary.deb | sha256sum -c; \
    apt-get update; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends /tmp/infinitary.deb; \
    rm /tmp/infinitary.deb; \
    apt-get clean

USER dev
ENV DISABLE_AUTOUPDATER=1
RUN curl -fsSL https://claude.ai/install.sh -o /tmp/claude-install.sh \
 && bash /tmp/claude-install.sh 2.1.357 \
 && test -x /home/dev/.local/bin/claude
```

## Start the sandbox

From the checkout on the host, start the sandbox. Review and approve both project files when prompted:

```console
agents-sandbox shell
```

In the sandbox shell, start Infinitary and leave it running:

```console
infinitary --version
claude --version
INFINITARY_TELEMETRY=off infinitary run
```

Wait for `Infinitary is running here with no window, started by a command.`

## Connect Infinitary Desktop

Open a second terminal on the host and run `agents-sandbox shell` again from the same checkout. Both shells read the same config and attach to the same sandbox. In the second shell, make a one-use link addressed to the port on the host:

```sh
infinitary link --json | python3 -c '
import json, sys
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

answer = json.load(sys.stdin)
link = urlsplit(answer["link"])
query = dict(parse_qsl(link.query))
query["at"] = "127.0.0.1:47625"
query.pop("also", None)
print(urlunsplit(link._replace(query=urlencode(query))))
'
```

Infinitary generates the link inside the sandbox, so its original address describes the guest. The command replaces that address with the host address the desktop app can reach and keeps the pairing identity and one-use code. Treat the link as private and use it within ten minutes. If it expires, run the command again.

In Infinitary Desktop, open **Settings → Devices → Add another first mate → Paste its link**. On a fresh install, choose **One already running → Paste its link** on the welcome screen instead. Paste the link, then confirm **Control it from here**. In the new first mate's **Settings → Intelligence**, connect Claude. Complete the login in the browser and in Infinitary; the login belongs to the Infinitary instance in the sandbox.

## Verify the checkout

In Infinitary, open **Settings → Projects → Add project → Folder on …** and enter `/workspace`, the sandbox path to your checkout. Leave **Runs on** set to **This computer**, which means the computer where this first mate runs: the sandbox.

Select the project and ask the crew to write `ran-in-infinitary-recipe` to `/workspace/recipe-proof.txt` without a trailing newline. Ask it to report `hostname` and `pwd`, and to leave the file untracked. The absolute path tests the shared checkout directly. On the host, run:

```console
cat recipe-proof.txt; printf '\n'
git status --short -- recipe-proof.txt
```

You should see the requested content and `?? recipe-proof.txt`. The report should show the sandbox hostname. `/workspace` is a read-write mount, so a write there reaches the host checkout immediately. If a task instead writes in an Infinitary worktree under `/home/dev`, its changes stay in that worktree; check the reported path before looking for them in the host checkout.

To end the session, press `Ctrl-C` in the shell running Infinitary, then exit both sandbox shells. This setup starts Infinitary manually each time; it does not install a boot service.
