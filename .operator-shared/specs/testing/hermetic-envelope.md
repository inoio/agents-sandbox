---
description: 'Contract for the hermetic test envelope — `make test-scrubbed`/`test-hermetic`, the scrubbed module copy, the loopback-only network namespace, and the uid-0 strict tier.'
read_if: 'Running or changing the hermetic envelope (`make test-scrubbed`/`test-hermetic`, `scripts/hermetic-envelope.sh`); a failure only the scrubbed or uid-0 run sees; the `hermetic` CI job''s preconditions; or a permission-denial fixture that `chmod`s and skips under root.'
---

# Hermetic envelope

This contract owns the envelope's two scrubbed make targets, their required cadence, and the uid-0 strict tier.

`scripts/hermetic-envelope.sh` runs the default suite decoupled from the execution environment, as two make targets:
`make test-scrubbed` (a module copy outside any git checkout, run under `env -i` with an explicit variable allowlist
and a pre-warmed module cache, with `-count=1` so Go's test cache is not consulted) and `make test-hermetic` (adds a
loopback-only network namespace via `--netns`, isolating name resolution and sockets). The suite must stay green under
both.

The cadence is a required PR check and the release gate: the `hermetic` CI job runs `make test-hermetic`, it is in the
`protect main` ruleset, and on a release tag `release.needs` names it, so a red envelope refuses to publish. The
measured runtime is about three minutes. The envelope becomes the default `make test` only once it stops being the local
loop's bottleneck (see `guides/test-and-check-performance.md`); until then the strict run stays the PR and release gate. The hosted runner restricts unprivileged user namespaces
(`kernel.apparmor_restrict_unprivileged_userns`), so the job lifts the restriction and warms the module cache before the
offline, namespaced run (`specs/ci/ci-pipeline.md`).

A passing envelope run prints only the wrapped command's output; a failing wrapped command gets one
stderr line naming the command, source, `netns`/`sentinel` tier, and (with `--keep`) the work dir, then
the command's exit status.

The `--netns` tier runs as uid 0 (`unshare --net --map-root-user`), so a test must not depend on the effective uid: a
permission-denial fixture induces the read/write failure through a package seam, never `chmod`. The fixtures the tier
surfaced now do this and it is green; the other permission-denial fixtures still `chmod` and skip under root
(`requireNonRoot` or an `os.Geteuid() == 0` guard), so the strict tier does not exercise their error branches.

