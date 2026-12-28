---
description: 'Contract for the last-client detach reaper: no session-quiescence wait, the running-container warning, and the deprecated auto-stop keys.'
read_if: 'Changing `internal/sandbox/session.reapOnLastClient`, the running-container warning, or diagnosing a sandbox that idles out after the last client detaches; the removed session quiescence.'
---

# Last-client session reaper

## Coverage

- `internal/sandbox/session.reapOnLastClient`.
- The deprecated `auto-stop-on-active-sessions` and
  `auto-stop-max-session-retries` config keys.
- The idle-timeout section of `docs/sandboxes.md`.

## Contract

On the last-client detach the reaper is a no-op while another client holds a
lease (`state.CountActiveClients > 0`). Otherwise it runs the best-effort
running-container warning (`warnRunningContainers`) when a sandbox is present
and returns. The warning asks the Docker API over its Unix socket through the
guest helper (`GET /containers/json?all=false` with `--json-array-count`, 2xx
required, the helper counts the JSON array inside the VM and returns only the
count; a missing socket, failed request, malformed response, or count-unsupported
pre-helper fallback stays silent) on a 5 s `WithoutCancel` context, and never
runs the guest `docker` CLI. It never polls session status, never creates a
quiescence spinner, and holds no keepalive; the idle timeout stops the VM.

Session quiescence was removed with the `opencode` v1 profile, the only
profile that implemented `SessionStatusProvider`. `SessionStatusProvider` and
`options.ReapPolicy` no longer exist. The two config keys remain accepted and
validated as no-ops and `runoptions.Build` warns once per set key that they
have no effect and are eligible for removal in 0.10.0.
