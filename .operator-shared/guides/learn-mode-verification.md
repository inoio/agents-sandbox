---
description: 'The durable procedure for verifying the learn-mode home read-back against a real microsandbox home - produce a learning session, dump and sanitize the home volume, probe readback.Read for the expected config, static, login, and exposed-key facts, leak-check the values, and record the result in the owning spec.'
read_if: 'Repeating an S1-style per-harness read-back check; verifying a populated credential store (pi''s auth.json, a login-store glob, an inline key); a harness''s layout truth is unverified or suspected stale; or recovering the home-volume dump procedure the retired learn-mode spike carried.'
---

# Learn-mode verification

This is the repeatable procedure behind the per-harness home read-back checks, including the S1 run #1076/#1077
performed. It used to live in the throwaway `spike/learn-mode/` runbook; the harness was retired, the procedure was
not. The expected shapes and the durable results live in
[home read-back](../specs/onboarding/learn-mode/home-read-back.md); this guide covers how to observe them again.

## What it establishes

- Which files a learning session wrote into the sandbox home, and which of them hold credentials.
- That `readback.Read` classifies each shape the way the contract says: a static credential with its env-var name,
  a login with its provider, an exposed key, or nothing.
- That no raw value reaches the findings, the report, the per-slug scope, the state directory, the capture artefact,
  or the proxy log.
- Whether the store needs a path outside the home volume or an exclusion the contract does not already declare.

## Prerequisites

- A KVM host, or the dev VM with nested-virt; a Docker daemon and network for the runner-image build.
- The launcher built from the checkout under test (`make build`), and `jq` for `volume inspect --format json`.
- A scratch project outside the checkout under test, so the run gets its own home volume and cannot touch the dev
  home. One scratch project per store state, or reset the volume between them.
- The learn gate on: `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true`.
- The credentials the case needs. Use a disposable key or a sentinel where the shape is what matters, and a real
  login where the provider exchange is what matters.

In the dev VM, the launcher's private runtime home is `~/.local/share/agents-sandbox/msb`, and microsandbox refuses a
storage root with a group-writable ancestor. If the run fails with `catalog ancestor ... permits path substitution`,
`chmod g-w ~/.local/share` first.

## Procedure

### 1. Produce a home volume

From the scratch project:

```console
AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true /path/to/agents-sandbox run --learn --agent <agent>
```

Configure the harness inside the VM exactly as a user would (its own `/login`, a saved key, an endpoint), use it for
one short turn if the case needs a request, then quit. Answer the learn exit prompt with **Not now** when only the
classification is under test: the after-run has already analysed the session, and nothing is written to a scope. Use
**Save all** for the leak check, so the write-back path runs too.

For a store the harness writes only on a real login, complete that login; on a headless VM use the harness's
paste-the-redirect-URL or authorization-code path. Record the agent version the image baked (`<agent> --version` in
the VM); the build resolves it unless `--agent-version` pinned it.

### 2. Dump and sanitize the volume

Stop the VM, then find and inspect the home volume:

```console
/path/to/agents-sandbox volume list -q
/path/to/agents-sandbox volume inspect --format json <volume> | jq -r .path
find "<volume-path>/<agent-config-dir>" -maxdepth 3 -type f -printf '%M %s %p\n' | sort
```

Copy the candidate config and credential files out. Replace every secret value (`key`, `token`, `access`, `refresh`,
passwords) with a fixed placeholder of the same JSON/YAML shape, and keep only the sanitized copy as evidence. Record
side files (a lock file, a `-wal` beside a database) and whether they hold anything; a stopped VM does not imply a
checkpointed SQLite store.

### 3. Classify with a probe

Run `readback.Read(home, "<agent>", readback.Manifest{})` against a temporary home holding the sanitized files, plus a
minimal file for every other declared config path the case did not produce (`ConfigPaths` lists only declared paths
that exist). Print `Kind`, `Source`, `Provider`, `EnvVar`, and whether `Value` is empty - never `Value` itself. Check
the result against the per-harness contract, including:

- `ConfigPaths` for the changed config files, and that a declared credential store is skipped by the managed-config
  write-back.
- one login per declared OAuth entry, or one store-level login when the store is a login but its entries cannot be
  named.
- static credentials for dotenv entries, inline provider keys, and a declared config's top-level env table.
- exposed keys for a login store that kept a plain-text API key.

A temporary test file inside `internal/sandbox/readback` is the cheapest probe; delete it before committing, and keep
the observed shape as a sanitized regression test beside the existing harness test.

### 4. Leak-check

Run this pair once per store state that carries a value: each store on its own volume. A run against one store never
exercises another's value, so one run's zero-match search would leave a route untested.

The pair is needed because the exit prompt's answer changes what survives. The after-run writes its capture under
`~/.local/state/agents-sandbox/learn/<slug>/` before the exit prompt and deletes it once the prompt returns, so the
capture can only be inspected while the prompt is open. A finished exit also clears the session record whatever the
answer, so `config learn` needs a run that ends without one.

In both runs, complete at least one harness request that uses the stored credential before the exit prompt, and
record that it completed before reading any search result. A run that exits at the prompt without such a request has
exercised no credential handling, so a zero-match result proves nothing and the run does not cover that store. A
store holding several providers' credentials needs a request on each provider's credential in each run; its leak
check does not count until every one of those requests has completed.

**Save all run.** Start a learning session, complete the request, and at the exit prompt, before answering, search
the per-slug scope (`~/.config/agents-sandbox/<slug>/`), the user state directory
(`~/.local/state/agents-sandbox/`, including `learn/` and `learn/proxy-logs/`), the capture artefact, and the report
for the sentinel and for any real token. Read token values for that run directly from the home volume into a shell
variable; never write a raw copy and never echo them. Do not search the sanitized evidence copy: its values are
placeholders. Expect zero matches outside the home volume, and no copy of a credential store in the scope. Answer
**Save all**, then repeat the literal value search over the per-slug scope and the user state directory, since the
findings were written after the first search, and inspect the on-screen report: it must contain no values. Do not
require it to name a provider or a store; classification is the step 3 probe's job, and a store with no credential
entry, or a session with no observed destination, may produce no finding for it.

**Interrupted run (`config learn`).** Against the same store, start another learning session, complete its
credential request, then let it reach the exit prompt and end the launcher without answering (close its terminal or
kill its process) so the after-run never clears the record; the capture and the session record then survive.

- Before the replay, search this run's saved capture (under `~/.local/state/agents-sandbox/learn/<slug>/`), the learn
  proxy log, the user state directory, and the per-slug scope for its credential values, reading them from the home
  volume as in the Save all run. A match is a failure.
- `config learn` resolves the checkout from the current directory and spans no other checkout, so `cd` back into the
  scratch project first, in whatever terminal was opened after the launcher's closed. Run
  `config learn --agent <agent>` there and confirm it replayed the session rather than reporting that there is none to
  review; only then repeat the literal search over the per-slug scope and the user state directory, since the replay
  may write findings, and confirm the report and the replay's own output contain none of the values. It need not name
  the store.

A Save all run does not cover this: its finished exit clears the record.

### 5. Record

Replace the matching clause in [home read-back](../specs/onboarding/learn-mode/home-read-back.md) (its per-harness
layout truth and `Open validation`), and update
[learn mode](../specs/onboarding/learn-mode.md) only if the coverage claim changes. Add the sanitized fixture test.
If a sub-case stays unsupported, state it precisely under `Open validation` with its consequence and open a follow-up
naming what is missing; do not describe the gap as coverage.
