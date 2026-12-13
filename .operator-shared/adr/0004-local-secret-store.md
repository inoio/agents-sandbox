---
description: 'Decision record: the launcher defaults the microsandbox host secret store to the owner-private file backend instead of the OS keyring, so literal secrets work on headless hosts and in CI; keyring-when-available is a follow-up.'
read_if: 'Changing the host secret store backend, `runtime.ApplyHome`, the private runtime home''s `secrets/` tree, or the `MSB_SECRET_STORE` surface; diagnosing a sandbox create that fails with a D-Bus or Keychain error after the 0.8.5 upgrade.'
---

# Persist local literal secrets in the private file store

Date: 2026-12-11. Follow-up keyring support: #1108.

Status: Accepted.

## Context

microsandbox 0.8.5 stages every literal secret into a host secret store before it writes `msb.db`. The resolved
source is `SecretSource::Store` pointing at `msb-managed/<catalog>/<owner>/<entry>`, not a plaintext column. The
backend defaults to the OS keyring: on Linux the `keyring` crate's default builder is Secret Service over D-Bus, and
on macOS it is the login Keychain. There is no fallback; a failed store write fails sandbox creation.

The launcher passes its configured secrets as literal values (`envsecret.BuildSecretsFromSpecs` →
`msb.Secret.Env`), so every secret-configured run takes that path. Its normal habitats include headless Linux
hosts, containers, and CI, where no session bus exists and the keyring write fails. Before 0.8.5 the same values
were stored in plaintext in `msb.db` under the launcher's private runtime home, so the keyring default would raise
the at-rest bar on a desktop while making the tool unusable on a server.

## Options

1. **Keep the OS-keyring default** — best at-rest protection on a desktop, but headless users must discover
   `MSB_SECRET_STORE=file` before any secret-configured run works.
2. **Default to the file store** — works on every host, keeps values owner-only under the private home, and
   preserves the previous trust boundary; weaker than a keyring on a desktop.
3. **Probe and fall back** — prefer the keyring where it works, fall back to files where it does not; the Go SDK
   exposes no availability probe, so this needs platform detection or a failed-write retry and silently changes
   storage strength per host.

## Decision

Option 2. `runtime.ApplyHome` sets `MSB_SECRET_STORE=file` when the variable is unset, alongside `MSB_HOME`; an
explicit `MSB_SECRET_STORE` (for example `keyring`) wins, so a desktop user can opt in. The file backend stores the
managed entries under `$XDG_DATA_HOME/agents-sandbox/msb/secrets/managed/` with owner-only permissions, inside the
private home the launcher already owns.

Option 3 is the intended end state but needs a real availability signal and an explicit, logged fallback; it is
tracked in #1108 rather than guessed at in this change.

## Consequences

- Secret-configured sandbox creation works identically on desktops, headless hosts, containers, and CI.
- A user who wants OS-managed credentials exports `MSB_SECRET_STORE=keyring`; the launcher never overrides an explicit
  choice. A `secrets.store` value in `config.json` cannot override the launcher's environment default, so it is not a
  supported opt-in here.
- Any process that calls the SDK without `runtime.ApplyHome` (the `msb`-tagged tests that name `MSB_HOME` directly)
  must set the backend itself when it creates a secret-configured sandbox.
- Existing catalogs written by 0.8.4 keep their inline plaintext values and stay readable. The first secret write
  under 0.8.5 creates `kind: "store"` references that SDK/CLI 0.6.4–0.8.4 refuse to reopen, so a downgrade past
  0.8.5 is one-way for those rows. `msb secret migrate` is the CLI path to convert legacy rows.
