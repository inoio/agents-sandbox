---
description: 'Contract for `config harden`, the session-free analyser and applier over the effective configuration - its settled finding set C1–C7, the owner-scope write rule, the file-mode write, the generic-scope skip, the activation guard, and the deferred session-evidenced network reduction.'
read_if: 'Working on `config harden`, its finding set C1–C7 (a project-scope static secret move, an over-broad secret scope, an over-broad egress profile, a wildcard egress entry, an `env.secret.yaml` file mode, host-config provisioning, an inline managed-agent-config secret with its report-only cases), the key-owner write rule (`viperconfig.LayerSettingOwner`), the generic-scope C5 skip, or the activation guard for a custom secret placeholder; or wondering why harden does not derive an allow set from session evidence.'
---

# `config harden`

Harden is the analyser with no session: the same findings engine, the same applier, the config-only subset of
findings, and it is the home of "reduce egress later". It is re-runnable and audits the effective configuration —
the `viperconfig.Config`, the ordered scopes, and each scope's `env.secret.yaml`. It runs the findings that need
configuration; the after-run analyser runs the observation findings. It is the only writer of the
project scope, and the only home of a removal: moving a static secret committed there to the per-slug user secret is
a harden finding (a project removal plus a per-slug addition). Removing a secret from a file does not remove it from
git history — harden says so and points at rotating the credential.

**The finding set (settled).** Each finding is one of:

- **C1 — a static secret in the project scope.** One finding per committed key, with two writes: a project-scope
  removal and a per-slug addition carrying the same hosts, header fields, and `placeholder`. A project secret is moved
  whole; it is never also narrowed in place, which would let the narrowing rewrite re-create the entry the move removed.
  A recorded decline at one scope does not evaluate the other, so a declined move leaves its entry in place and a later
  inline copy of it is refused against that entry.
- **C2 — an over-broad secret scope.** A secret with `allow_any_host_dangerous` and at least one host is rewritten in
  place without the flag. The applier's secret writer always writes `AllowAnyHostDangerous: false`, so the rewrite is
  the drop. C2 fires in the per-slug user scope, outside the project scope where C1 moves the secret whole. Two cases
  are reported, not written: a dangerous secret with **no** host has nothing to narrow to, and a dangerous secret in
  the **generic** user scope has no in-place target — its only write target is the per-slug scope, and moving a
  lower-precedence value up could overwrite the per-slug entry the user set for that repo.
- **C3 — an over-broad egress profile.** A policy that is not the terminal `none` profile is narrowed to `none`,
  keeping the current allow list. An **empty** allow list is reported, not written: narrowing to `none` with nothing
  to keep would deny all egress. An empty *entry* is not a reachable host — the network spec drops it (`network`'s
  `dedupe`) — so a list whose only entries are empty is reported like an empty one. An allow list whose only entries are
  wildcards C4 would drop is reported too, for the same reason. A default `public` (or empty-allow) config therefore
  fires C3 as a report, so `config harden` is never silent on a default config.
- **C4 — a wildcard egress entry.** An `egress-allow` entry `*`, `0.0.0.0/0`, or `::/0` is dropped, keeping the
  remaining entries. A list whose every entry is a wildcard (or empty) has nothing to keep, so C4 reports it rather than
  dropping the last entry. C3 and C4 therefore never combine to leave `none` with an empty allow list, which would deny
  all egress.
- **An agent section is reported, not narrowed.** C3 and C4 write the shared keys, which do not reach an
  `agents.<agent>.network` section, so a section that sets a profile other than `none` or a wildcard allow entry of its
  own is a report-only finding. It is judged on the section's own values, not against the shared policy, since that is
  the policy C3 and C4 may be narrowing in the same run.
- **C5 — a secret file mode.** Each scope's `env.secret.yaml` whose mode is not `0600` is tightened by a file-mode
  write; a scope with no secret file yields no finding, and one is never created to chmod it.
- **C6 — host-config provisioning on.** `provision-host-config: true` is turned off, its text pointing at
  `run --learn` to derive a managed config first (see [onboarding](../onboarding.md) §`config harden`).
- **C7 — a static secret inline in a managed agent config.** A credential-bearing key inside a provider entry is
  moved to `env.secret.yaml`, using the read-back classification ([home
  read-back](home-read-back.md) fact 2): the provider, hosts, and env-var name come from the entry that holds the key,
  never a guessed host. The value is read in memory only to re-write it. The move target is the per-slug user scope, so
  the proposed declaration carries the env-var default placeholder, `${ENVVAR}`: a move is proposed only when no
  per-slug or project entry declares the name, so there is no token in place to keep (a generic-scope declaration's
  token is likewise never borrowed, since the per-slug write would not substitute it). The move is **reported, not
  written**, when a declaration in place would shadow it:
  - the **per-slug** `env.secret.yaml` (or legacy `env.secret`) already declares the env var: the write would
    replace the value and host scope the user set there (the same reason C2 reports a generic-scope dangerous
    secret, whose only write target is likewise the per-slug scope);
  - the **project** `env.secret.yaml` or legacy `env.secret` declares it; the finding names the project file and
    says the key stays in the config in plain text. A project YAML entry wins the loaded merge for this checkout,
    and a legacy entry is silenced by a per-slug YAML entry in every clone of the remote — either way one
    declaration shadows the other, so the inline copy never borrows a project entry's token (C1's move carries that
    entry's whole binding and decides it alone). A name counts as declared whatever key reaches the session's
    YAML decode: the top-level read expands merge keys (`<<`, through aliases, lists of mappings, and a merge
    source's own merge key), so a file whose declaration exists only behind a merge key is read the same way the
    loaded merge reads it. A file the decode refuses — a merge value of the wrong kind, a key defined twice — is
    read as one that cannot be checked;
  - a **project secret file exists but cannot be checked** (non-regular, unreadable, unparseable, refused by the
    project guard); the finding names the file from the error and proposes nothing until it is readable, because such
    a file may declare the name — the audit fails closed through `secretbinding.ProjectDeclaration`, the same
    declaration check the applier uses, so an unchecked file blocks every inline move, not only a name the sibling
    spelling leaves undeclared. The check reads the project layer whether the trust gate has it in effect or withheld
    it, the way the applier's project-name check re-reads a withheld layer at plan time, so a dry run previews the
    reported state a real run refuses instead of a move it would skip;
  - the **source config is shared**: the user-wide (generic) agent config today, and a group's once group scopes
    reach the harden chain (#1555) — the finding judges the scope kind, so the flip picks it up already hardened. A
    per-repository secret plus a reference in the shared config leaves other repositories without the key, so the
    report sends the user to move it by hand into that scope's own `env.secret.yaml`, which every project loads.
    The shared-config reason holds even when the per-slug scope declares the name, displacing that report.
  - the **per-slug config is reached through a symlink**: the file, a directory between the scope dir and the file,
    or the scope dir itself, whatever the target is. The secret is reported, never moved, and sent to a hand move
    because the linked file may belong to another scope; a duplicate shared-walk report is fine. A hard link keeps
    its path and moves, as does a regular file under a symlinked parent (e.g. `$HOME`): the check compares the
    resolved file path with the resolved parent of the scope dir joined with its base and the relative path.

**A write targets the key's owner.** A launcher-config key is written at the project scope when the project layer
owns it — `viperconfig.LayerSettingOwner` names the highest-precedence file layer that sets a key — and at the
per-slug user scope otherwise. A narrowing written at the per-slug scope where the project owns the key would be
shadowed, so the owner rule is what makes the change take effect. A project-scope write goes through the trust gate
and is reported, never forced when refused.

**C7's reference write is declarative for now.** C7 emits the secret write (the move to `env.secret.yaml`) plus a
text-only write naming the reference the config should keep: `${ENVVAR}`, the placeholder the fresh declaration is
written with, since the finding is harness-agnostic and the declarative write edits no config. The step prints also
when the move is a zero-plan reuse: the matching declaration needs no write, but the inline literal stays until the
user replaces it by hand. The step is a `Reference` action carrying its env var, so the applier renders it for the binding it
actually resolves at plan time rather than the scan's guess: the binding decision and the note of a zero-plan reuse
re-read the declaration's placeholder, so a token edited between the scan and the apply is the one the user is told to
keep. Choosing the reference form — including a harness's native `api_key_env = "<ENVVAR>"` where it does not expand
`${VAR}` (kimi) — is a property of the write-back, not the finding. The actual agent-config edit lands with the S10
managed-config write-back; the finding shape is shared, but the edit and the native form are S10's.

**The applier refuses a C7 move the project defines or a linked config.** C7's inline move reaches the applier's
learned-binding decision, so the learned paths' project-name admission covers it: a project entry read at plan time —
the recomputed plan after the prompt included — refuses the move whole, and a project secret file the applier cannot
check does too, naming the file and the way out. The same recomputed plan refuses a move whose source config is
reached through a symlink, leaving it for a hand move. Together with the scan report this is the guarantee that a
secret the project defines is moved only by C1, which removes the project entry in the same acceptance.

**Every per-slug secret write passes the activation guard.** A write that declares a custom `placeholder` — C2's
in-place narrowing — is refused whole when an agent config reaching the VM (every scope's agent config dirs,
Markdown skipped, regular files only) already references that token or its `${ENVVAR}` macro, because the shared
per-slug scope would substitute the secret for that reference. The binding check exempts a name a user scope already
declares, so it does not cover this; the guard runs on each resolved per-slug write instead, before anything is
written, and names the referencing file and the way out. Two writes introduce no token and are exempt: one whose
placeholder is the env-var default (C7's move among them, whose declaration is fresh), and a project move's addition,
whose finding removes the same env var from the project scope — in this checkout a reference to the entry's token
already substitutes the same value on the same hosts, and resolves against the per-slug copy afterwards. Other clones
of the remote share the per-slug scope, so a reference there starts receiving the secret, on its declared hosts only.

**The generic user scope is not a file-mode target (R8).** C5 skips `ScopeGenericUser`: the applier's file-mode target
is only the per-slug user or project scope, and a file mode cannot be shadowed, so a generic-scope finding would
tighten the wrong file or be skipped forever. This is a deliberate narrowing of C5's "each scope".

**The session-evidenced network reduction is deferred.** Harden's network findings are structural only (a broad
profile, a wildcard entry) — no provider table, no session evidence. Offering to reduce egress to the hosts a session
actually used needs the S7 artefact store and lands later; until then harden never derives an allow set from
observation.
