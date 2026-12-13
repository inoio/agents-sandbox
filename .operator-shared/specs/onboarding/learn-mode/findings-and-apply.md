---
description: The learn-mode proposal and applier - the finding shape (evidence, proposed write, scope), the per-slug user scope and the project scope behind the trust gate, why the managed layer never owns the credential store, the strict agent-config transfer (its merged unit, refusals, per-slug delta, consent, and declared-path marker), how a learned static secret is attributed before it is scoped, the network diff that never widens, the interactive per-finding apply and its decline memory, non-interactive behavior, `config harden` as the config-only subset with its settled finding set C1–C7, and how the after-run is owned (the learn owner lock and the next-run offer to continue an unfinished session).
read_if: Working on the learn-mode proposal, findings, or applier - the finding shape or evidence, the per-slug user scope or the project scope and its trust gate, the credential-store copy-back rule, the agent-config transfer (unit membership, a refusal, the per-slug delta, write-back consent, or the `user-approved path` marker), static-secret attribution or the network diff, per-finding apply and decline memory, non-interactive or dry-run behavior, `config harden` or its finding set C1–C7 (the owner-scope rule, the file-mode write, the generic-scope skip, the deferred session-evidenced reduction), or which process owns the after-run (`learn-owner.lock`, `learn.OfferUnfinished`, a session left behind by a crashed launcher).
---

# Learn mode — findings and apply

The analyser emits **findings**, each carrying the evidence, the proposed write, and the scope it would write to.
One finding shape serves both a learning session and config-only analysis (`config harden`).

## The finding shape

- **Evidence is part of the finding.** A proposed `egress-allow` entry names the destination, how often it was used,
  whether it succeeded, and which channel saw it. A proposed secret names the provider and the field, never the
  value.
- **Scope** is the write's target (see [Scopes](#scopes)).
- **A finding declares whether it needs configuration or observation.** `config harden` runs the configuration
  findings; the after-run analyser runs the observation findings.

## Scopes

- **The per-slug user scope** (`~/.config/agents-sandbox/<repo-slug>/`) is the default for the learn-mode proposal,
  because it is a trusted user layer and needs no approval gate. It is keyed by the **repo slug**, so it is shared
  by every clone of the remote — the proposal must state that.
- **The project scope** is written only by `config harden`, through the project trust gate. Learn mode's proposal
  never targets it: config precedence is `generic user < per-slug user < project`, so a per-slug write is an
  ineffective no-op where the project layer owns the key, and invariant 4 forbids the proposal overriding a
  user-set project entry. When the project layer owns a proposed key, the applier reports the finding and skips
  the write.
- **A per-slug secret the project scope defines is reported, not written.** The applier refuses a per-slug secret
  addition whose env-var name the project's `env.secret.yaml` or legacy `env.secret` defines, and a managed agent
  config that references such a name, also when a user scope declares it too. The per-slug scope reaches every clone
  of the remote: a project `env.secret.yaml` entry would shadow the write here while other clones received it, and a
  legacy `env.secret` entry would lose to it, because a YAML entry beats a legacy one across scopes. The managed
  config would reach every clone while the project secret does not. Writing the learned value under another name was
  rejected (#976): it still hands the value to every clone, and a harness that reads a fixed variable would not find
  it. The refusal names the next step for the project file's format: move the secret with `config harden` (C1 moves
  `env.secret.yaml` entries only) or by hand for a legacy entry, then change the agent config in a new learning
  session. A project secret file that cannot be read refuses the write as well, and a project layer withheld because
  it awaits approval is still read, since it takes effect once approved; `config harden` sees only an approved
  layer, so the refusal then asks for the approval first. `config harden`'s findings are exempt: they
  move (C1) or narrow (C2) a secret the user already has and never add a learned one.
- **A per-slug write is YAML-only.** The applier edits a config file format-preservingly by rewriting its document
  tree, so a per-slug config in JSON, JSONC, or JSON5 is reported and skipped rather than converted to YAML.
- **A harden move writes two scopes.** A static secret wrongly committed in the project scope is removed from the
  project config and added at the per-slug user scope; the removal is harden's "reduce" contract, which the
  proposal never invokes. Both writes are trust-gated and applied together (or neither).
- **A write shadowed by a flag or environment variable is reported, not written.** A per-slug config write is also
  skipped when a CLI flag or environment variable supplies that key (`resourceproposal.ShadowSource`), since a value
  written there would not take effect; it is reported like the project-owned case.

## The credential store

**The managed layer never owns a renewing credential store.** `reprovision.Provision` writes merged and mirror files
unconditionally on every start, so a managed file that carries a login entry the agent refreshed in the sandbox
would destroy it. The copy-back therefore never targets a file the agent refreshes, and never adds a `home:` or
provision rule for a store holding a renewing login. The one exception is a **static** store that held a plain-text
API key (see [exposed login keys](home-read-back.md#exposed-login-keys)): the proposal provisions it from the
per-slug scope with the secret's placeholder through a `keep-login` `home:` entry, which skips the target while it
holds a renewing login (a refresh token), so a login the user later makes in the VM is not overwritten. The
provisioned store survives a home-volume reset, which a write into the home volume would not. Static secrets go to `env.secret.yaml` and appear as placeholders in the
managed agent config; login entries stay only in the persistent sandbox home. The secret writer never persists a spec
with an empty value or with neither hosts nor an explicit dangerous flag — `BuildSecretsFromSpecs` would drop it — so
a finding that cannot produce a provisionable spec writes nothing.

## The agent-config write-back

Automatic config transfer is the strict boundary in [automatic config transfer](config-transfer.md). One walker in the
read-back authorizes, transforms, and (for the write-back) compares one candidate at a time; the first-run host seed
and the after-run call that same walker. Only `opencode2` has a reviewed policy (`opencode2/2026-12-03`). Every other
harness runs tier-only: the run reports once that automatic config transfer is not available for it, and only a path
the user declared transfers. The earlier heuristic sanitizer is deleted; there is no weaker fallback.

### The transfer unit

opencode2 reads `config.json`, `opencode.json`, and `opencode.jsonc` under `.config/opencode/`, so those three files are
one transfer unit. `config.json` is parsed and inspected but never copied: a fixed-group path in it (a permission
rule, a code selector, an endpoint) refuses the whole unit as `unit-member-fixed`, so a copied `opencode.jsonc` cannot
silently drop a deny rule held by its sibling. A benign `config.json` is reported as inspected but not seeded, and the
seedable members still install. On the host seed, a probe-set file outside the unit (`opencode.json5`, `opencode.yaml`,
`opencode.yml`) is reported `unsupported-file` per file and does not refuse the unit. The write-back walks only the
unit, so it silently drops a changed sibling outside it instead of reporting one. Anything else in the directory is
not a config file opencode2 reads and is not transferred.

### What transfers, and what is refused

The reviewed [policy rows](config-transfer.md#policy-rows) authorize every path, value domain, dynamic-key grammar,
and reference form. A path no row names is `unsupported-path` unless a declared pattern admits it. A credential-bearing
path (`apiKey`, MCP `headers`, `oauth`, `environment`, a secret-shaped member) is `excluded-path`, which no pattern can
admit. A value outside a row's domain refuses, as does a reference form the row does not authorize. Ambiguous syntax
refuses before the walk: a duplicate key (an escaped spelling of a present name counts), both spellings of a v1/v2 pair
(`permission`/`permissions`, `plugin`/`plugins`, `snapshot`/`snapshots`, `compaction.reserved`/`compaction.buffer`),
trailing data, a second YAML document, JSON5-only syntax, a YAML anchor/alias/tag or a mapping key that does not
resolve to `!!str`, and a document past the size, depth, or node bound. TOML has no transfer policy and refuses
`unsupported-format`.

A refusal writes nothing for that candidate and leaves an existing managed snippet unchanged. It is not an intentional
removal, so it never reaches reconciliation, where omitted formerly owned keys would be deleted. A refused host seed
installs no member of its unit. The diagnostic is value-free: the file, the static policy prefix, `<key N>` for each
segment no policy names, the reason's next step, and the policy revision. A v1/v2 spelling pair — in one document or
split across the unit — refuses as `ambiguous-document` with no location, because the refusal names neither key.

### Credential replacement and dependent writes

A classified credential is replaced at its decoded path by its placeholder, `${<ENVVAR>}` in the managed config, and
its value goes to a host-scoped `env.secret.yaml` declaration that is written before the config. The file is installed
only when every reference the transfer introduced resolves to a declaration that is actually available at apply time,
not merely proposed. A declined, skipped, or failed secret leaves its dependent config uninstalled; `Save all`
bypasses no safety condition, and a remembered decline has the same effect as a fresh one. A credential the transfer
cannot turn into a host-scoped reference (no endpoint host, no derivable env-var name) refuses the candidate rather
than leaving an orphan placeholder, and a name two sources claim with a different value or scope is refused whole as a
conflict. Dependencies are those the accepted content needs, so a pruned or skipped config installs no secret.

### Comments, re-serialization, and order

Output is serialized from the authorized document, never copied from the original text. Non-semantic comments and the
original formatting are dropped; object member order and array order survive, including a multi-member v1 `permission`
object, whose order is semantic under last-match-wins. A document the decoder cannot reproduce faithfully is refused
rather than reordered.

### The write-back compares and writes the per-slug delta

The after-run compares a candidate's merged effect against the config the launcher provisioned at run start (the
recorded baseline), prunes it to the paths the candidate's own layer owns, and writes only that per-slug delta. A key
the project or generic-user layer sets is omitted from the write, never moved into user scope past the project trust
gate. A candidate whose every change is already set by a higher layer writes nothing and says so.

The write-back holds the security-relevant groups fixed (the ordered permission rules, `plugins`, `shell`, `share`,
`default_agent`, `formatter`, `lsp`, every `mcp.*` entry, `provider.<id>.npm`, `provider.<id>.options.baseURL`, and the
`apiKey` reference) and the user-authorized paths at their managed value; an addition, change, removal, or reordering
refuses as `writeback-changed`. A new provider entry, a new `apiKey`, or a model or websearch target outside the
baseline needs individual consent, which `Save all` does not grant; on a first write-back against a verified empty
baseline that consent is the path, not a refusal. A missing (`baseline-missing`) or unrecordable
(`baseline-unrecordable`) baseline refuses the whole write-back for that agent: no new managed version installs.

An entry the user authorized rather than the policy is reported by one successful-transfer line per location,
`<file>: user-approved path <location>`. It never accompanies a refusal and never marks an excluded or credential
path.

### The host seed and the declare offer

The seed walks the same unit and refuses it as a whole, with one exception in its favour: when every refusal is
`unsupported-path`, the interactive first run shows the refused paths, in their value-free rendering, and offers to
authorize them. An accepted entry becomes a `learn.safe-key-patterns` entry in the user scope and the file is
re-walked; the offer is not made non-interactively, on an inspect-only member, or for a value-outside-domain refusal.
A shape-rule or credential refusal is never offered. The seed never copies a credential store and never writes the
project scope.

### Native indirection is a future policy

A harness whose config needs its own env indirection rather than `${VAR}` (kimi's `api_key_env`, codex's `env_key`)
would need a policy row that declares the form and the transform that writes it. No reviewed policy declares one, so
those harnesses have no automatic transfer; their env-secret route stays manual (`docs/configuration/agent.md`), and
a bare variable name in a candidate is an ordinary string leaf, not a reference, until such a row exists.

### Credential stores and the read cap

A candidate whose path matches a declared credential-store pattern is excluded by the pattern alone, whether or not it
is the current agent's login: only a config file the agent authored is transferred, never a login store or a
credential probe's database. A candidate the read-back cannot read — over the `readback.MaxHashedBytes` cap or
unreadable — is skipped with a warning, never written truncated: the write-back installs a file whole or not at all.

A learned per-slug secret addition is decided against the user scopes (generic and per-slug) by
`secretbinding.Decide`, shared with the UC4 seed and run under the per-slug `learn-apply.lock`, again when the
plan is rebuilt under that lock. Every existing declaration of the name, structured or legacy, must be the same binding
(`envsecret.SpecsCompatible`: value, placeholder, case-folded host and header-field sets, no any-host flag; a legacy
line without a host still declares its name and is never compatible); then the
write is dropped and the declaration reused. Any other declaration refuses the secret, never overwriting, widening,
or narrowing it. A name no user scope declares is refused while a file reaching the VM from a user scope already
references it — any agent's config dir, read through symlinks as the merge and the mirror read it, or the source of any
`home:` entry the scope provisions, searched only where provisioning copies it (a readable regular file, whatever its
size). A file the transfer is about to replace counts too: if its replacement fails, its older content stays. A moved
home target is the exception: the store an exposed login key is moved out of holds the key under the name as its own
field, not as a reference to the binding, so its source is searched only for substitution forms (`$NAME`, `${NAME…}`,
`{env:NAME}`). A moved target is its exact manifest spelling: a differently spelled entry for the same VM path stays a
separate entry that provisioning may install, so it is not moved and its source keeps the whole-word rule. So a new
secret is written only where nothing references its name yet, and a secret a failed later write leaves behind activates
nothing; it is not rolled back. A retry after the secret write but before its home mapping finishes the mapping: a
declaration that already matches is reused, and the moved target then narrows that finding's scan.
A reference is the name as a whole word, which covers `$NAME`, `${NAME…}`, `{env:NAME}`, and a bare or
quoted name a harness reads a variable's name from; an unrelated mention over-refuses, and Markdown is prose and not
read. Unreadable state refuses. The lock is taken whenever the finding writes a per-slug secret, also when
the pre-prompt plan reused it. Only a `config harden` move out of the project scope (C1) or an in-place narrowing (C2) is exempt; its
inline-config move (C7) adds a binding and is decided like a learned one, except that the project removal of the same
run exempts it: the entry it copies is removed by that acceptance, so the C1 move is where the binding is decided.
A follow-up (not this boundary) adds one confirmation for a changed security-relevant write-back candidate under
`Save all`; the current accept-all semantics in Applying below remain in force until that lands.

## Attribution and the network diff

- **A learned static secret is attributed before it is scoped, and a secret that cannot be attributed is not
  proposed at all.** Its host and header sets come from where the session was observed sending the real value (channel
  attribution matched to the env-var name and marked `SawReal`); an unsubstituted placeholder authorizes nothing. The
  proxy matches the *configured* value while the write takes the *read-back's*, so attribution counts only when every
  static read-back source of the name holds the value the session ran with, and only for hosts the configured secret
  allows ([why](#why-attribution-does-not-add-hosts)). Those values are never persisted, so `config learn`
  does not use credential attribution. One write carries one host list and one header list, so hosts that received the
  value in different headers are not combined. Whenever attribution does not apply, the write falls back to the endpoint
  and header hint of the same config entry (the read-back `Credential.Hosts`). It is proposed once per env-var name, and
  only when every source that names it agrees on the value and the host/header scope: a name two sources claim with a
  different value or scope is **ambiguous**, reported and never migrated — never unioned, and never resolved to the
  first or last source. When no source yields a host the secret is not migrated either — no finding is emitted, and the
  proposal asks nothing at apply time. A static credential with no configured env-var name cannot be scoped and is
  likewise not proposed. A learned value never produces `allow_any_host_dangerous`.
- **The lock is the session agent's own.** Its writes go to `agents.<agent>.network.{profile,egress-allow,intercept-tls}`
  in the per-slug scope (see `specs/network-and-secrets/network-profiles.md`, "Per-agent settings"), so a lock learned
  from one agent never blocks the hosts another agent of the repository needs (#1135); the analysed `Current` and the
  `config learn` replay use that agent's policy. A per-slug agent write is refused as shadowed when the project config
  or the environment sets the shared key that clears it (`shadowingKeys`): `profile`/`intercept-tls` beside the
  agent key itself, and for `egress-allow` only the shared list, since agent lists add up across layers. The project
  check reads the project file on its own, normalised as the resolution reads each layer, not viper's merge, where a
  lower layer's literal dotted key could shadow the project's nested one. The prompt also names the entries the agent
  inherits from the shared list and other layers' agent lists (`Write.InheritedEntries`), which its own list does not carry. With no agent named the
  lock falls back to the shared keys. The finding's summary names the agent, so its evidence hash, and with it a decline, is per agent.
- **Network changes are proposed as a diff**: profile `none` plus the egress-allow set to the
  current allow set **∪** the observed destinations. A successful response is used; an accepted CONNECT tunnel is
  retained as a conservative candidate, even when every terminating handshake failed. Pinning and missing session-CA
  trust look the same to the proxy, so a failed tunnel may still work outside learn mode. The after-run does not count
  an all-failed tunnel as verified service use, but the egress proposal keeps it. The diff never adds an unobserved
  destination other than a login host (below), removes a current allow entry, or adds a denied destination. Denied destinations are reported separately
  and never auto-allowed. The diff's *current* allow set is the user's policy **before** the
  channel overlay is applied: the overlay injects the observation proxy's address and its upstream CA only so the
  session can be observed, so neither is ever fed back as a proposed egress entry nor written to the user's config.
- **The lock is written additively.** The allow-list write carries the hosts it adds (`Write.AddEntries`: the used
  hosts and the kept login hosts); the applier resolves the list when it plans the write, as the
  list the key holds then (config files and environment, read by a fresh resolver; for an agent's list, which adds up
  across layers, only the per-slug file's own entries, and no host the agent's sandbox already allows) ∪ those hosts;
  that resolved list replaces the analysed `ConfigValue` in the prompt, and the plan rebuilt under the slug lock after
  acceptance is the one written. The allow-list write runs before the
  profile write, so a lock that fails between them leaves a wider list under the old profile and a retry still admits
  the login hosts. A proposal applied after another checkout saved a policy for the same agent
  (the session ran for hours, or `config learn` replays it later) therefore keeps that policy's entries and never
  re-adds one only the analysed policy had. A login host is re-checked against the policy read then by the same rule
  as at analysis, against the policy the agent's sandbox runs under, and left out when that policy does not admit it,
  named in the prompt (which renders the resolved list) and in the result's note that learn prints; a used host is
  added, since the user accepts it by name. A policy that cannot be read refuses the write. The profile and
  interception writes are idempotent sets: a lock applied over a policy another session unlocked locks it again,
  which the accepted finding states.
- **Entries are hostnames where the channel saw one.** The channel names each tunnel by its TLS SNI (the runtime
  opens tunnels by IP); a request from a client that sends no SNI to an IP literal is still proposed under that IP. A tunnel
  still recorded under an IP is not use: the requests inside any tunnel are recorded on their own entries, so an
  address-only tunnel is an abandoned attempt (happy eyeballs, a pre-warmed connection) or non-HTTP traffic the channel
  cannot attribute to a host. It never becomes an allow entry (an address would also break when it rotates), and the
  after-run's "services reached" leaves it out too. A session with no used destination proposes no lock: it would lock
  egress to the current allow set alone.
- **The lock carries interception.** Under the runtime's strict-hostname mode a hostname allow rule admits only an
  intercepted connection, and `intercept-tls: auto` is off without a secret, so a `none` lock with hostname entries and
  no interception would block every destination it allows. The finding therefore also writes `network.intercept-tls: on`
  unless the current policy already has it on or sets `disable-strict`; with a secret configured, `auto` already
  intercepts and the write only makes that explicit (one VM recreate). A policy already narrowed to the used set with
  interception on stays silent; one without interception gets an interception-only finding, because the learning
  session's overlay forced interception on and hid that the policy blocks its own hosts outside learn mode. That
  finding's evidence carries no per-session count, so a decline (a user whose secret already intercepts) sticks. A used host that `tls-bypass` covers stays denied under the strict mode, so the write names those hosts instead
  of promising they work; the lock never proposes `disable-strict`.
- **The lock keeps the agent's login hosts.** A session that did not renew its login never reaches the token host,
  so a lock of the observed hosts alone would lock the agent out at its next renewal. For each login the read-back
  found, the lock adds the hosts the agent's profile declares for that login's provider (`LoginHosts`, verified
  against the built harness), carried on the egress-allow write (`Write.LoginHosts`), not in the evidence, so a
  decline's hash is unchanged. It still never widens: a login host is added only when the current policy admits it
  (no `egress-deny` entry covers it and the session did not see it denied, since the runtime applies deny rules
  first; and an allow entry covers it, in the egress lists' `.suffix` syntax, or the `public` profile is selected).
  Otherwise a report-only login notice names it, a finding of its own beside any lock or interception finding, so a
  reviewed or saved-all session reports it, also when no lock is proposed (a session whose every request was denied).
  A host an `egress-deny` entry covers is named with the advice to narrow that entry, since allowing it would change
  nothing. An allowed host `tls-bypass` covers is named as kept denied by the strict-hostname mode, without advice,
  only where interception is on or proposed and the policy lists its hosts (`auto` with a bypass entry intercepts; `off`
  ignores the bypass), since the right remedy depends on the interception setting; a lock keeps such a host like any
  other, and its write text names it. Beside a proposed change the notice also names each login whose provider the profile does not declare; it
  does not repeat that on every run once the lock is in place, because nothing can be done about it there;
  provider names come from the sandbox home, so one that is not a plain identifier is shown quoted and escaped. A
  provider declared with no hosts (a long-lived token, renewal at the model API) adds nothing. Only the learning
  agent's logins count: another agent of the checkout (#1135)
  still finds the lock without its hosts.
- **The review shows the entries.** The apply prompt lists every proposed destination with the request count and the
  channel, the entries already allowed that the write keeps, and the denied destinations apart, before the user accepts
  the lock, with the login hosts marked as kept for the agent's login. Only the observed lock renders this list: a secret's or a config finding's destinations (config harden's wildcard
  drop) are not observed egress.
- The applied network policy is creation-only, so it takes effect at the next VM creation through the existing
  recreate path; the proposal states that.

### Why attribution does not add hosts

Plan `2026-11-29-learn-attribution-credential-identity.md` let every observed host supersede the config entry's. The
bound to the configured secret's hosts is deliberate, not an implementation limit:

- **The observation is not evidence of intent there.** The runtime substitutes a placeholder only for an allowed host.
  A real value seen at any other host was sent by the guest from its plain-text copy, and the proxy cannot tell the
  agent's provider call from a prompt-injected one.
- **Accepting it makes a one-off leak a standing grant.** The write replaces the per-slug entry, for every clone and
  across home resets. The runtime would then substitute the secret for that host in every later VM, also after the
  home's copy is gone and the key is rotated in that entry. `Save all` accepts it without showing the host.
- **It would break invariant 4**, and the two sibling rules: the network diff adds only hosts the session's policy
  already admitted, and `config harden` C7 does not overwrite a host scope the user set in the per-slug file.

The cost is that a host the agent legitimately reached with a plain-text key outside the secret's hosts is not learned
by attribution; the user adds it to the secret.

The config-entry fallback has no such bound, and the guest can write that entry too. An edited endpoint cannot move a
secret a user scope already declares: a different host set is a binding conflict (see The agent-config write-back), so
the finding is refused. It still scopes a secret no user scope declares yet to the endpoint the entry names.

## Applying

- A learning session presents its whole proposal behind one prompt: **Review and save**, **Save all**, or **Not now**.
  Review and save drives the per-finding prompt below; Save all applies every finding without asking (an explicit
  top-level accept-all, never `--yes`); Not now writes nothing and records nothing. The prompt first drops terminal input
  typed for the agent's session and not consumed (`DiscardTypeAhead`): a surplus Ctrl-D after the one that quit
  the TUI would otherwise read as end of input, fail the after-run, and leave the session unsaved.
- Applying is interactive and per finding, and a finding's writes each name their own scope and are planned together
  before any of them runs: a refusal writes none and leaves every file untouched, while an unexpected failure during
  execution can stop after an earlier write (see below). A decline is remembered, keyed on a hash of the evidence,
  and re-armed when the evidence changes. The hash is canonical — list fields are sorted — so it is stable across runs
  for the same observation and changes with any evidence change. The record lives in the user state dir, keyed by
  repo slug, so it survives a config-dir reset and is shared by clones.
- A per-slug finding's writes are planned and written under the repo slug's mutation lock
  (`state.AcquireSlugLock`, under the never-deleted state lock directory), taken after the prompt, so two cooperating
  launchers on different checkouts or agents of the same remote cannot interleave their secret and managed-config
  writes. The plan is rebuilt under the lock, so the declarations and target state it read while the prompt was open
  are the ones it writes against. A rewritten secret re-resolves both the value and the `placeholder` it keeps from its
  source then, following the value's rule: a declaration at the source is authoritative, its absent placeholder included,
  and only a source that declares nothing falls through to the scopes. The binding decision uses that resolved
  placeholder too, so the binding judged and the note shown are the ones that would be written, and a placeholder changed
  while the prompt was open is never written stale. A project-scope write takes no per-slug lock: the trust approvals
  gate it, and holding the two lock kinds in an unbounded order would risk a deadlock.
- A **report-only** finding (a write that carries only text) makes no machine change: the applier asks nothing and
  records no decline, and every caller that applies findings (the after-run summary and the `config learn` replay)
  prints its evidence and guidance as a warning.
- A read-back source the session could not determine (`ReadBack.Unreadable`: an unreadable credential probe, or a
  glob directory over the listing bound at the end of the session or at its baseline) is named by its home path in
  one warning by both callers that analyse a session, saying what the session changed there may be missed (a glob
  overfull only at the baseline still yields its current credentials, but no config change). The session is finished all
  the same — the record cleared and the capture deleted: an unreadable store usually stays unreadable, a baseline
  that was overfull can never be completed, and the next `run --learn` takes a fresh baseline anyway.
- An **exposed login key** is applied as one finding: the key becomes an env secret in the per-slug scope (its
  value read from the store, in memory only) and, for a harness that reads it from its store (codex), the store is
  provisioned with the secret's `${ENVVAR}` placeholder. Both writes are planned together, so a refusal writes neither,
  since a placeholder without its secret breaks the harness. A harness that reads the key from its environment
  (claude-code) gets the secret and a one-time follow-up (`/logout`) for the key its existing home volume still
  holds. A store that also holds a renewing login keeps its key past the next start, because keep-login preserves the
  whole file: the same finding then adds a one-time follow-up naming the store and the env var, to set the store's
  field to the value `printenv` reports for that env var in the next VM, keeping the store's other fields. A login key claims its env-var name like a static credential does: when it and another key or a
  static credential name the same env var with a different value or host set, the name is ambiguous and refused
  (header hints are compared only between static credentials, since a login key has none).
- Before any write of an exposed-key finding, the applier validates the proposed `home:` document edit and refuses
  an existing mapping to the same target in the per-slug or project scope (including an equivalent relative spelling).
  Literal guest-path segments match case-sensitively. It also refuses when another entry of those two scopes resolves
  (`homeconfig.ResolveManifestSource`) to the file the write would create (`<scope>/home/<name>`) — by path or by file
  identity (`os.SameFile`, which covers a hard link), a source not there yet by the path its symlinks resolve to, so a
  dangling link aimed at the file is caught before the write creates it: replacing that source would change what the
  other target provisions, which may stay after the finding's own mapping is dropped. The refusal
  names the mapping and asks the user to remove it or point it elsewhere. A file no entry resolves to, such as one left
  behind by a dropped mapping, is the finding's to replace. A refusal happens before any write and leaves the secret
  and provisioned source untouched. An unexpected filesystem failure during execution is reported as a failure after
  whatever earlier writes ran: it can leave the secret written without its home mapping (the secret is written first),
  which the section above covers — the retry completes the mapping and reuses the declaration that already matches —
  and nothing is rolled back.
- `keep-login` has the same semantics for VM provisioning and `config provision --target`: a JSON store with a
  non-empty refresh token is preserved. An absent, unreadable, or unrecognised store is provisioned from the source.
- A non-interactive run writes no proposal and prints one line naming the command that produces it. `--learn` is
  refused together with `--serve-only` at option resolution (a learning session attaches a TUI). A `--dry-run` returns
  before the channel starts, and a `--dry-run-vm` prepares but skips the VM, so neither writes a session record or runs
  the after-run.

## After-run ownership

The **invocation that started the learning session owns the after-run**: `run --learn` performs it at teardown, in
that process, with that terminal. It is not hooked to VM detach, the reaper, or the idle timeout, because a VM is
one-per-checkout with several attachable clients and the last-detach path runs with an often-cancelled context.

**Ownership is a flock, not the record.** `CaptureBaseline` takes `learn-owner.lock` in the key's lock dir (under the
never-deleted `locks/` tree, so removing the key's state cannot unlink a held lock) before it records the session, and
holds it until the run closes, after the after-run. The kernel drops it however the launcher ends, so a record beside a
free lock is proof its owner is gone. Every actor on the record holds the lock while it acts on it: after selecting an agent,
`config learn` claims it before reading the record for review and holds it for the whole review; the start-of-run question reads the session
under it but asks without it, and its discard re-claims it and discards only the session it inspected. A learning run
waits briefly for the lock, so a brief holder does not refuse it, and is otherwise refused the session
(`ErrSessionOwned`): it takes no baseline, reviews nothing at its after-run, and neither records over nor clears the
owner's record. A run whose baseline failed for another reason gives the lock up at once and also leaves the record
alone, so an unfinished session it meant to continue stays reviewable. A run reports a continuation when its baseline
takes the session over, not at the question, since another launcher may consume the session in between; a replaced
session's saved capture is deleted only once the new record no longer names it. `config learn` reports a session
whose owner still runs instead of consuming it.

If the owning process is gone (killed harness, closed terminal), the session record stays in state and
`config learn` performs the same analysis later. A recorded session whose home volume has since been recreated is
reported and discarded, not analysed.

**An unfinished session is offered at the next run.** A launcher that ended before its after-run lost the network
observation (it lives only in that process) unless the run was cancelled cleanly, while the baseline in the record still
covers the agent's home. Before the next full `run` of the same checkout and agent (learn mode enabled, not a preview or
serve-only run), the launcher asks whether to continue learning (default), not now, or discard it; without a terminal it
prints the two pick-up commands instead (`agents-sandbox --agent <agent> --learn`, and
`agents-sandbox config learn --agent <agent>`). Continuing turns the run into a learning run
that keeps the session's start and baseline, so its after-run covers the home changes of both runs; an explicit
`--learn` continues without asking. Only a session whose observation was lost is continued: one saved for review is left
to `config learn`, and a learning run whose baseline replaces it warns then, under the owner lock, so a session another
launcher saved after the question is covered too. Everything is per `(checkout, agent)`: a session learned with one
agent is never offered to another, whose home and baseline differ. The offer looks under the checkout slug only: whether a
legacy slug's state is the checkout's to adopt is decided in prepare, so a pre-migration session is offered on the run
after its adoption.
`config learn` on a session whose observation was never saved, or whose capture has since been swept, says so and names
the `--learn` run that learns the network again; the review then covers the home only.
This is not a configurable dialog under `dialog-answers.md`: it appears only after a launcher ended mid-session, and
"discard" ends it.

If the run context is cancelled after the baseline is recorded, an active channel is stopped and its final observation
and proxy-log reference are persisted for `config learn`, without opening the interactive after-run prompt.

From the end of the attach until the exit prompt, when the capture is saved, a learning session holds back one Ctrl-C: a surplus press meant
for the harness would otherwise end the launcher and lose the capture. It prints a notice, cuts the reaper's wait for
active sessions short, and the exit prompt follows. The next Ctrl-C ends the launcher, so a stuck teardown stays
abortable, and a Ctrl-C while a launcher prompt waits (a raise offer, the exit prompt) keeps its default meaning.
SIGTERM is not held back.

The record lives in the per-`(checkout, agent)` home state, holding the session's start time, the home volume it was
taken against, the capture's path, and the baseline manifest — paths and a digest, never a value (invariant 3). The
capture path identifies one session even when multiple sessions start in the same Unix second. The after-run is owned by
the process that started the session, so it runs before the record is cleared and the capture deleted.
`config learn --agent` selects that agent's record for the current checkout. Without the flag, discovery counts every
agent with a recorded session and replays the sole one, or requires an explicit choice if several agents have one; the
configured agent is the fallback only when no session is pending, so a sole pending session for another agent is
reviewed without `--agent`. The review then claims the owner lock and reports a session whose owner still runs instead
of consuming it. A finding whose write failed is not consumed: the record and its capture stay so the review can be
retried, and a retry reanalyses the session — it may prompt again, be declined, or fail again, and the earlier partial
writes are not rolled back. A review on a non-interactive terminal analyses nothing: a session whose home volume was
recreated is still reported and discarded, and a still-reviewable session is kept with its capture, the command naming
the `config learn --agent` command that replays it interactively.

## `config harden`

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
  an inline credential whose env var the per-slug `env.secret.yaml` already declares is reported without reference
  guidance, not moved: the write would replace the value and host scope the user set there (the same reason C2 reports a
  generic-scope dangerous secret, whose only target is likewise the per-slug scope). A scope secret file the parser
  cannot read supplies no placeholder and never aborts the audit. The proposed declaration keeps the placeholder the
  first existing declaration of the env var carries — per-slug before project, the project entry counting because C1
  moves it in the same run — and defaults to `${ENVVAR}` when that declaration carries none or none exists. A
  generic-scope declaration's token is never borrowed: the write declares the per-slug entry, which would not substitute
  it. A project entry moved by C1 therefore stays compatible with the inline copy, and the guidance names the
  placeholder that is actually written.

**A write targets the key's owner.** A launcher-config key is written at the project scope when the project layer
owns it — `viperconfig.LayerSettingOwner` names the highest-precedence file layer that sets a key — and at the
per-slug user scope otherwise. A narrowing written at the per-slug scope where the project owns the key would be
shadowed, so the owner rule is what makes the change take effect. A project-scope write goes through the trust gate
and is reported, never forced when refused.

**C7's reference write is declarative for now.** C7 emits the secret write (the move to `env.secret.yaml`) plus a
text-only write naming the reference the config should keep: the placeholder the binding is confirmed or written with
(the existing declaration's custom one, else `${<ENVVAR>}`), since the finding is harness-agnostic and the declarative
write edits no config. The step prints also when the move is a zero-plan reuse: the matching declaration needs no write,
but the inline literal stays until the user replaces it by hand. The step carries its env var (`Write.Reference`), so the applier renders it for the binding it
actually resolves at plan time rather than the scan's guess: the binding decision and the note of a zero-plan reuse
re-read the declaration's placeholder, so a token edited between the scan and the apply is the one the user is told to
keep. Choosing the reference form — including a harness's native `api_key_env = "<ENVVAR>"` where it does not expand
`${VAR}` (kimi) — is a property of a reviewed transfer policy, not the finding. The strict transfer owns the actual
agent-config edit and writes `${ENVVAR}` only; a harness that needs a native form has no automatic transfer until its
policy declares one (see [the agent-config write-back](#the-agent-config-write-back)).

**Every per-slug secret write passes the activation guard.** A write that declares a custom `placeholder` — a project
move, an in-place narrowing, or an inline credential borrowing an existing declaration's token — is refused whole when an
agent config reaching the VM (every scope's agent config dirs, Markdown skipped, regular files only) already references
that token or its `${ENVVAR}` macro, because the shared per-slug scope would substitute the secret for that reference.
The binding check exempts a name a user scope already declares, so it does not cover this; the guard runs on each
resolved per-slug write instead, before anything is written, and names the referencing file and the way out. Two writes
introduce no token and are exempt: one whose placeholder is the env-var default, and one whose finding removes the
project entry the run relinquishes — references it finds belong to the declaration that acceptance deletes.

**The generic user scope is not a file-mode target (R8).** C5 skips `ScopeGenericUser`: the applier's file-mode target
is only the per-slug user or project scope, and a file mode cannot be shadowed, so a generic-scope finding would
tighten the wrong file or be skipped forever. This is a deliberate narrowing of C5's "each scope".

**The session-evidenced network reduction is deferred.** Harden's network findings are structural only (a broad
profile, a wildcard entry) — no provider table, no session evidence. Offering to reduce egress to the hosts a session
actually used needs the S7 artefact store and lands later; until then harden never derives an allow set from
observation.
