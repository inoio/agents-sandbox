---
description: 'Contract for the strict seed''s offer to create the env secret a host config''s {env:NAME}, codex env_key or MCP bearer_token_env_var reference lacks: what is offered, when the value is read, and what stays refused.'
read_if: 'Changing SeedOptions.CreateSecrets/LookupEnv, transfer.MissingSecret, the secret-offer prompt, or how a refused {env:NAME}, env_key or bearer_token_env_var dependency-missing reference is satisfied.'
---

# Secret offer for undeclared references

The strict seed refuses a reference nothing declares (`dependency-missing`). For opencode2's `{env:NAME}` and codex's
`env_key` or MCP server `bearer_token_env_var` it can offer to create the declaration instead.

- **codex `env_key` and `bearer_token_env_var`.** The host is the provider's `base_url` host, or the host of an MCP
  server's fixed https `url`, and the header `authorization`, the one codex sends the key in. Only a name of upper-case
  words joined by `_` is offered: any other could be a pasted key. The managed config keeps the name, and codex reads
  the placeholder from that variable. The rules below apply to it as to `{env:NAME}`. codex's hooks are chosen before
  this offer, so a hook or script holding the host value of a referenced variable is left out whether or not the secret
  is created.

- **What is offered.** A seeded `{env:NAME}` reference (provider `apiKey`, or an MCP `Authorization`/`X-API-Key`-style
  header) that no scope declares, for an endpoint without an explicit port other than 443, yields a `transfer.MissingSecret`: the name, the host the reference's endpoint implies,
  and the headers it is limited to (the MCP header, or a [provider key's](config-transfer.md#provider-key-headers)). `${NAME}` references, write-backs, and a name two
  references scope differently are never offered, nor is a name from the system-variable list in the transfer policy (`PATH`, `HOME`, `LC_*`, `XDG_*`, `DOCKER_*`, every variable a profile or the runner image sets in the guest, and similar): the secret would replace that variable in the guest.
- **Consent and source.** Only the named variable is read from the host environment, and only when it is set to a
  valid UTF-8 value of at least eight bytes on one line, without surrounding whitespace or control, format, or line-separator characters (a shorter value is no credential and its text would collide with the config). The prompt (`SeedOptions.CreateSecrets`, interactive only) lists name, host and header,
  never a value, and defaults to yes: the user chose to import the host setup, and the secret is sent only to the named
  host. A closed input declines. Declining, or a non-interactive run, writes no secret for it: the reference stays undeclared, so the setting that holds it is left out in the import summary, and without a terminal the file is refused; instruction files are seeded as before.
- **Offered only for an importable unit.** Before the prompt the seed dry-runs the install with every later question
  answered for taking over (plugins left out): the same offers, unit walk, admission, secret creation, and install preconditions as
  the real run, writing nothing. The secret is offered only if that run installs, and only the secrets the unit still
  references after what that run leaves out. A refused `baseURL`, a value the admitted
  config still holds, a name another credential claims differently, an existing managed copy, or (in a reopened setup)
  an overlap with an existing agent config file suppresses the offer,
  so the user never consents to a secret a later refusal makes useless. The prompt lists every secret it would create,
  with host and header, and says a variable of that name exists in the VM with a placeholder value; it never truncates.
  The dry run reads the existing agent config files before the lock; the seed reads them again under it.
- **Consent before use.** Before the prompt the seed only checks that each named variable is set to a usable value, so it never asks for a secret it cannot create; the value is neither shown nor kept. It is read again for the secret only after the user accepts, under the lock.
- **With the import summary.** The secret offer runs first and counts the summary's largest choice as made: a secret only a setting refused in any case references is not offered. A setting whose secret stays undeclared is left out, and without a terminal it refuses the unit.
- **Order.** The secret offer runs before the import summary, so a file with a missing secret and an unreviewed path gets both. A reference under a path nothing authorizes is offered too, and the summary then asks about the setting.
- **Install.** The accepted secrets count as declared for the walk, so the reference authorizes against the host and
  header the dialog named. They are written with the unit's other new secrets and roll back with it. A secret no
  admitted member still references is not written. An accepted name counts as declared everywhere in the unit, so a
  reference to it for the same host on another port, which alone would refuse, is copied too.
- **Under the lock.** The variable is read again; one no longer set refuses the unit. A reference that moved to another
  host or header no longer matches the declared scope and refuses.
- **Scope of the secret.** It is stored in the per-slug `env.secret.yaml`, with the default placeholder; the managed config
  keeps `{env:NAME}`, which the harness expands in the guest to that placeholder. A name already declared (also for any host, or in the project; even with another
  host) is never offered or overwritten.
