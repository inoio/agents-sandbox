---
description: 'Driving a real learn session by hand — isolated HOME/XDG, the reused suite root for runtime and images, tmux prompts, shell-client traffic — to check learn-mode behaviour end to end without the journey suites.'
read_if: 'Verifying a learn-mode dialog, proposal, or egress-lock behaviour in a real VM; reproducing a learn session outside the msb journey suites; needing observed traffic from a controlled destination; cleaning up the VM, volume, and image a manual run created.'
---

# Manual learn-session verification

The journey suites (`make test-msb-journeys`) drive learn sessions through the stub provider; for a one-off check of
what a session proposes, a learn session can also be driven by hand in this dev VM (KVM, docker, warm reused root).

## Environment

Isolated home under `/tmp/opencode` — never the real user config:

```sh
BASE=/tmp/opencode/asb-verify
mkdir -p "$BASE/home/.config/agents-sandbox" "$BASE/project"
printf 'experimental:\n  learn-mode: true\n' > "$BASE/home/.config/agents-sandbox/config.yaml"
```

The project is a git repo. Give it a fake origin so the slug is predictable: the repo slug is the sanitized last
path segment of the origin URL plus `-` plus the first 14 base36 characters of the URL's SHA-256 (`internal/git`'s
`HashID`); the checkout slug hashes the resolved `.git` dir the same way. Seed a per-slug lock before the run at
`$BASE/home/.config/agents-sandbox/<repo-slug>/config.yaml` (`agents.<agent>.network`).

Run the built launcher (`make build`) under tmux with the home reset but the suite root shared:

```sh
env HOME=$BASE/home XDG_CONFIG_HOME=$BASE/home/.config \
  XDG_DATA_HOME=/opt/asb-reuse/smoke/data \
  XDG_STATE_HOME=$BASE/home/.local/state XDG_CACHE_HOME=$BASE/home/.cache \
  TMPDIR=$BASE/home/tmp DOCKER_CONFIG=$REAL_HOME/.docker \
  ./agents-sandbox run --learn --agent opencode2
```

`XDG_DATA_HOME` on the reused journey root reuses the warm msb runtime and the cached runner images; a fresh root
provisions them instead. `DOCKER_CONFIG` keeps the docker endpoint reachable with HOME reset. The opencode2 TUI comes
up without credentials. The home-volume offer and the host-copy gate appear or not depending on state — watch the
pane and answer what it asks.

## Traffic and the exit prompt

The learn observation proxy is the VM's egress path, so traffic from any process in the VM is observed. Open a
second client (`agents-sandbox shell --agent opencode2`, same env) — `cd` into the project first, or the trust gate
appears for the wrong project — and `curl http://example.com`. A `shell` client whose resolved policy differs from
the running VM asks to rebuild; keep the current VM (the default) so the run is not disconnected. Quit the agent
(Ctrl-D for opencode2) to reach the exit prompt; `r` (Review) shows each proposal's dialog.

## Cleanup

Remove only what the run created, keyed by the checkout slug:

```sh
./agents-sandbox sandbox remove --purge --yes <checkout-slug>-opencode2
./agents-sandbox volume remove <checkout-slug>-opencode2-<timestamp>
docker rmi agents-sandbox/runner-<checkout-slug>:opencode2-latest
```

A run under `--network public` with a per-agent `profile: none` lock verifies the flag replaces the lock's profile
for that run: the VM is created with the public profile (a second client reports the running policy), and the
proposal adds the session's new destinations to the lock.