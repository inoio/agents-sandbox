---
description: Verification spec for #1152 - populate pi's auth.json in a real sandbox (an OAuth login and a saved API key), confirm the home read-back classifies it as the learn-mode contracts say, prove no raw value escapes, and record the observed shape.
read_if: Executing or resuming #1152; verifying a populated pi auth.json; a pi login that yields no login or a saved key left unclassified; changing pi's ReadBackPaths, LoginHosts, or the per-provider login store; adding an exposed-login-key rule for a nested provider entry.
---

# pi populated auth.json read-back (#1152)

Status: designed, not yet run.

#1077 checked the per-harness home read-back on the env-secret route, where pi's `~/.pi/agent/auth.json` stays
`{}`. A populated store - a provider login, and an API key saved by pi's own `/login` - has never been observed. This
plan is the execution spec: what to produce, what the read-back must report, what counts as a pass, and where the
result lands. The durable result belongs in
[the home read-back contract](../specs/onboarding/learn-mode/home-read-back.md), not here; delete this plan when it is
folded.

## What the read-back does today

The contract in [home read-back](../specs/onboarding/learn-mode/home-read-back.md) says pi keeps every provider's
login as a top-level entry of `auth.json`, a login names the provider of each entry whose `type` is `oauth`, only the
keys and types are read, an undecodable store is still recorded under `pi`, and an API-key-only store holds no login.

In code:

- `piProfile.ReadBackPaths` declares `.pi/agent/settings.json` (config) and `.pi/agent/auth.json` (login store).
- `loginCredentialStores` marks `.pi/agent/auth.json` as `perProviderEntries`; `logins` reads only each entry's
  top-level key and `type`, and emits a login for `type: "oauth"`.
- `IsCredentialStorePath`/`SkipsInlineCredentials` keep the store out of the managed-config write-back and the inline
  provider walk, so its values are never copied or classified as static credentials.
- `exposedKeyStores` has no pi row. That rule reads one top-level string field (`OPENAI_API_KEY`,
  `primaryApiKey`); pi's saved key is nested under its provider (pi-ai's credential shape is
  `{"type":"api_key","key":"…","env":{…}}`), so even a row would need a nested-path form.

So the open question is concrete: an OAuth entry is covered by unit tests but not by a real store; a saved API key is
covered by neither, and today the read-back reports nothing for it while the plain-text key stays on the home volume.

## What to establish

1. The exact document pi writes for a real OAuth login (top-level keys, the `type` value, the fields beside it) and
   for a saved API key.
2. That `Read(home, "pi", …)` reports one login per OAuth provider, with the right provider, no `Value`, and no
   spurious static credential.
3. What it reports for an API-key-only store, and what that means for the contract: classified static credential,
   exposed login key, or silently unclassified. The current answer is the third.
4. That no raw value reaches findings, logs, the per-slug scope, the state directory, the capture artefact, or the
   proxy log.
5. That the store needs no path outside the home volume and no exclusion beyond the existing login-store rule.

## Decisions

- **Observation and recording are the deliverable.** A code change rides along only when the observed shape needs
  wiring into an existing rule (for example, a nested-path form of `exposedKeyStores`). It does not add a
  provider-to-host table to the learned path: invariant 5 rules that out, and a saved pi key names no endpoint in
  `auth.json`, so scoping it needs a learned or declared host source. That is a separate design.
- **An API-key-only store that yields nothing is a recorded gap, not a pass.** The contract must say precisely which
  sub-case is unsupported and what stays in the home volume. Do not describe the gap as coverage.
- **Real login for OAuth, disposable key for the API-key route.** OAuth tokens are never printed; the API key is a
  sentinel or a disposable provider key, so a leak check is a literal search.
- **A real shape becomes a regression test.** The sanitized document (keys and types kept, values replaced) goes into
  the `readback` unit tests so a future pi change is caught without another VM run.
- **A full learning session is the black-box check.** Classification alone is not proof that no value escapes; the
  after-run's report, scope, and logs must be inspected too.

## Prerequisites

- A KVM host, or this dev VM with nested-virt; a docker daemon and network (pi's OAuth exchange and the image build
  need it).
- `make build` in the checkout under test.
- A scratch project outside this checkout (its own home volume, so the run cannot touch the dev home) and
  `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true`.
- An account for an OAuth provider pi supports; `anthropic` is the one already used for the login-host evidence.
- A disposable API key for a second provider; `openrouter` is the useful one because its login stores a plain key
  and does not renew.

## Procedure

### 1. Observe the OAuth store

```console
make build
mkdir -p /tmp/pi-auth-oauth && cd /tmp/pi-auth-oauth && git init
AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true /path/to/agents-sandbox run --learn --agent pi
```

In pi, run `/login anthropic` and finish the OAuth flow (on a headless VM paste the final redirect URL when pi
offers it). Confirm pi reports the provider signed in, then quit. Answer the learn exit prompt with **Not now**:
the analysis has already run, and nothing is written to a scope.

Dump the volume while the VM is stopped:

```console
/path/to/agents-sandbox volume list -q
/path/to/agents-sandbox volume inspect --format json <volume> | jq -r .path
find "<volume-path>/.pi/agent" -maxdepth 2 -type f -printf '%M %s %p\n' | sort
```

Copy `.pi/agent/auth.json` out of the volume, replace every `access`, `refresh`, and `key` value with a fixed
placeholder (same JSON shape), and keep that sanitized copy as the evidence. Record whether an `auth.json.lock` (or
any other side file) appears; pi locks the store, and the lock must hold no value.

Run pi once more (same volume) with the login still stored, so the startup path that reads the store is exercised as
well; record whether pi signs in without prompting.

### 2. Observe the API-key store

Use a fresh project or reset the volume, so an existing OAuth entry cannot mask the API-key case:

```console
mkdir -p /tmp/pi-auth-key && cd /tmp/pi-auth-key && git init
AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE=true /path/to/agents-sandbox run --learn --agent pi
```

In pi, `/login openrouter`, choose the API-key method, and paste the disposable key. Quit and answer **Not now**.
Capture the sanitized document the same way. If pi validates the key during the flow, use a real disposable key and
record only the provider, never the value.

If the mixed case is cheap, do one more fresh volume: an OAuth login for `anthropic` plus an API key for
`openrouter`, and confirm the two entries classify independently. Step 4 then needs a request on each provider's
credential (four requests across its two runs) before its leak check counts.

### 3. Classify the captured documents

Run a temporary probe (deleted before the commit) against a temp home holding the sanitized store and a minimal
`.pi/agent/settings.json`. The read-back records only the declared paths that exist, so both declared files must be
present for the `ConfigPaths` check below to mean anything:

```go
readBack, err := readback.Read(home, "pi", readback.Manifest{})
// print Kind, Source, Provider, EnvVar, and whether Value is empty - never Value itself
```

Record, per case:

| Store | Expected today | What a pass requires |
|---|---|---|
| OAuth only | `Login` has one entry per OAuth provider, `Provider` is the top-level key, `Value` empty, `Static` and `Exposed` empty | exactly that |
| API key only | `Login`, `Static`, and `Exposed` all empty | the key is identified as the unsupported sub-case; the record names it and the consequence |
| Mixed | the OAuth entry is a login; the API-key entry behaves as the API-key-only case | the OAuth classification is unaffected |
| Undecodable | one login under `pi` (already unit-tested) | no real run needed; leave the unit test as is |

Also confirm `ConfigPaths` contains both declared files and that the managed-config write-back skips
`.pi/agent/auth.json` because it is a credential store.

### 4. Prove no value escapes

Two runs per observed store are needed, because the exit prompt's answer changes what survives. The after-run writes
its capture under `~/.local/state/agents-sandbox/learn/<slug>/` before the exit prompt and deletes it once the prompt
returns, so the capture can only be inspected while the prompt is open. `config learn` replays a recorded session, and
a finished exit clears that record whatever the answer, so the replay needs a run that ends without one.

Run the pair for every store state that carries a value: the OAuth store, the API-key store, and the mixed store when
it is produced. Each run in the pair starts against that store's own volume, since a run against one store never
exercises the other's value.

In both runs, complete at least one pi request that uses the stored credential (a short turn on the provider's
model) before the exit prompt, and record that it completed before reading any leak-search result. A run that exits
at the prompt without such a request has exercised no credential handling, so a zero-match result proves nothing and
the run does not cover that store. For the mixed store, each run must carry a request on each provider's credential;
the leak check does not count until all four requests (OAuth and API key, in the Save all run and in the interrupted
run) have completed.

**Save all run (capture, then scope).** Start a learning run (a second run is fine), complete the request, and, at
the exit prompt and before answering, search from another terminal:

- The per-slug scope (`~/.config/agents-sandbox/<slug>/`), the user state directory
  (`~/.local/state/agents-sandbox/`, whose `learn/proxy-logs/` holds the proxy log), the capture artefact under
  `~/.local/state/agents-sandbox/learn/<slug>/`, and the learn proxy log. Expect zero matches for this store's values
  (the API-key sentinel, or the OAuth token strings) outside the home volume.
- For the OAuth values, read them for this run directly from the volume's `.pi/agent/auth.json` into a shell variable
  (for example with `jq -r` on the volume path) without writing a raw copy, and search for those values without
  echoing them. Do not search the sanitized evidence copy from step 1: its values are placeholders, so a match proves
  nothing and a miss proves nothing about the real token.
- Answer **Save all**, then repeat the literal value search over the per-slug scope and the user state directory:
  the findings were written after the search above, so only this repeat covers them. Then inspect the on-screen
  report; it must contain neither value. Do not require it to name a provider or the store: classification is proven
  by the step 3 probe, an API-key-only store has no credential entry to name, and a session with no observed
  destination produces no network finding, so a report that never mentions `openrouter` or `auth.json` is expected.
- Confirm no copy of `auth.json` (sanitized or otherwise) appeared in the per-slug scope, and that a saved key is
  either moved to the secret store (if a rule is added) or stays only in the volume (the recorded gap).
- Confirm the store path is inside the home volume and no socket, keychain, or read-only image path is involved, and
  that no extra exclusion is needed beyond the existing login-store declaration.

**Interrupted run (`config learn`).** Against the same store, start another learning run, complete its credential
request, then let it reach the exit prompt and end the launcher without answering (close its terminal or kill its
process) so the after-run never clears the record; the saved capture and the session record then survive.

- Before the replay, search this run's saved capture, the learn proxy log, the user state directory, and the per-slug
  scope for its credential values, reading them from the volume as in the Save all run. A match is a failure.
- `config learn` resolves the checkout from the current directory and spans no other checkout, so `cd` back into the
  run's scratch project first, in whatever terminal was opened after the launcher's closed. Run
  `config learn --agent pi` there and confirm it replayed this session rather than reporting that there is none to
  review; only then repeat the literal search over the per-slug scope and the user state directory, since the replay
  may write findings, and confirm the report and the replay's own output contain neither value. It need not name the
  store.

The Save all run above does not cover this: its finished exit clears the session record.

### 5. Record the result

- Replace the "populated pi `auth.json` was never observed" clause in
  [home read-back](../specs/onboarding/learn-mode/home-read-back.md) with the verified shape: the document's top-level
  keys and `type` values, which case was observed, and the exact API-key sub-case if it stays unsupported.
- Update the pi bullet in the per-harness layout truth and the login-store paragraph together if the observed shape
  contradicts either.
- Update the S1 sentence in [learn mode](../specs/onboarding/learn-mode.md) only if the coverage claim changes.
- Add a sanitized fixture test in `internal/sandbox/readback/read_test.go` next to
  `TestReadClassifiesPILoginInAuthJSON`, covering the observed document (both `oauth` and `api_key` entries when
  present).
- If the API-key sub-case is unsupported, state it under `Open validation` with its consequence and open a follow-up
  issue naming the missing host source; do not claim it as covered.
- Add a `changelog.d/` fragment only if code or user-visible behaviour changed.
- Comment the matrix and outcome on #1152.

## Pass/fail

Pass when every row of the matrix is either observed as expected or recorded as a precise, unsupported sub-case, the
regression fixture pins the observed shape, and the leak search is clean. Fail if the store cannot be produced, if the
reader misnames a provider, reads a value it should not, or if any value reaches the report, scope, state, capture, or
log.

## Out of scope

- A provider-to-host table, or any other fix that would put curated knowledge in the learned path.
- Providers configured through `models.json`; that file stays withheld until its inline keys and headers are
  classified.
- Automating the login in the journeys suite. The manual run plus the sanitized fixture is the bar; the login
  journey already proves the sandbox-side callback for pi.
