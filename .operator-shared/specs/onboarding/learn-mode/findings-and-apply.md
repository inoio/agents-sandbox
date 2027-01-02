---
description: 'The learn-mode proposal and applier - the finding shape (evidence, proposed write, scope), the per-slug user scope and the project scope behind the trust gate, why the managed layer never owns the credential store, the agent-config write-back and its `${ENVVAR}` (or per-harness native) placeholder convention, how a learned static secret is attributed before it is scoped, the network diff that never widens, and the interactive per-finding apply and its decline memory.'
read_if: 'Working on the learn-mode proposal, findings, or applier - the finding shape or evidence, the per-slug user scope or the project scope and its trust gate, the credential-store copy-back rule, the agent-config write-back or its placeholder convention, static-secret attribution or the network diff, per-finding apply and decline memory, or non-interactive or dry-run behavior; the config-only `config harden` analyser is [config-harden.md](config-harden.md) and after-run ownership is [after-run.md](after-run.md).'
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

With `experimental.strict-config-transfer` on, Codex, opencode2 and Claude Code use their reviewed strict write-back
policies, rather than the heuristic behavior described below. An agent without a write-back policy, and any agent with
the strict switch off, still uses that heuristic. A declaration's `placeholder:` and host/header scope are not checked
against the config's use; only the declaration's presence is verified. A static secret the read-back finds outside the
strict unit's files — such as one in opencode2's v1 `config.json`, which a `home:` mapping or a bind mount places in
the session home — is proposed as an observation finding and saveable like any other, since only a unit member's
credentials stay reserved for the write-back.

A learned per-slug secret addition checks project declarations with `secretbinding.ProjectDeclaration`, then uses
`secretbinding.Decide` against the user scopes (generic and per-slug), under the per-slug `learn-apply.lock` when the
finding is planned. Every existing declaration of the name, structured or legacy, must be the same binding
(`envsecret.SpecProvides`: value, placeholder, case-folded host set, header fields at least those proposed, none meaning
all, no any-host flag; a legacy line without a host still declares its name and is never compatible). A proposal naming
no header field is also served by a declaration covering every [provider key header](config-transfer.md#provider-key-headers), if its provider's key takes that list; then the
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
The heuristic write-back has no per-candidate confirmation under `Save all`; its accept-all semantics in Applying below
hold. The strict write-back uses the per-setting selection in [config transfer](config-transfer.md#write-back-comparison).

Host import refuses a project-declared name before reusing a user binding. It checks both project secret files on strict
and heuristic paths, including when the project layer is withheld, and refuses when either file cannot be checked. For an
undeclared name, project agent-config references and `home:` sources do not themselves refuse the host seed; it warns
(`secretbinding.ProjectWarning`) and names every file that mentions the name by the same whole-word rule. Workspace
files an agent reads itself (`opencode.json`, `.mcp.json`, `.claude/settings.json`, `.codex/config.toml`) are not
searched. The warning skips a project layer withheld for approval; files it does inspect are verified against the
approval, and a changed file or unreadable `home:` source is reported as a check that could not be made. Learn apply
does not warn.

The after-run copies an agent config file the session authored into the per-slug user scope's agent config
directory as a managed snippet, so the launcher owns it on the next run. Each **static secret value** in the copied
content is replaced by its **placeholder**, which is also recorded on the secret's `env.secret.yaml` entry, so the
runtime substitutes it in flight for the allowed hosts; the value never appears in the finding, the artefact, or a
log. A placeholder the write-back introduces never appears without its entry: a credential the analysis will
not propose as a secret (no host, no env-var name) leaves the whole file uncopied rather than copied with an orphan
`${ENVVAR}` or a raw sibling value.
The applier installs the managed file only while every placeholder the write-back introduced — each `${ENVVAR}`,
or a native-indirection name — is declared in a user-scope `env.secret.yaml` or legacy `env.secret`, re-read at
apply time and read as the analysis and the runtime read them (an unreadable legacy file declares nothing). A secret
finding the user declined, skipped, or that was not installed leaves the placeholder without a proposed entry, so the
write-back refuses the file unless a user-scope declaration already provides that name; it never installs the file
against the proposal alone. A file that holds a credential whose name two sources claim with a different value or
host/header scope is refused whole as well, because substituting it would scope one value to the other's hosts or
header scope.
Only a file the agent's **snippet pattern** matches is proposed — a candidate the merge never reads (a reserved
config-family name such as opencode's `config.json`, or any name outside the pattern) would be a managed write that
takes no effect. The shared predicate `agent.MergesSnippetName` carries the pattern match; the host seed applies the
same check, so it never copies a host config file the merge would not read.

**The same sanitizer replaces the credential where the document holds it.** When every credential to replace carries a
path into a JSON or YAML candidate and no native-indirection assignment key changes, it parses the candidate once,
rewrites each classified value at its decoded path, and re-serializes the checked document: object member and array
element order survive, comments and the original formatting do not. It keeps the earlier text substitution for a
dotenv, a login store, a command string, a native-indirection harness, and TOML. A credential whose value is not at
its recorded path, two conflicting records for one path, a refused document, or a failed encode refuses the candidate
rather than substituting elsewhere.

**The no-raw-sibling rule holds on both paths.** The shared sanitizer (`transfer.SanitizeConfig`) takes a
`RefuseUndeclaredSecretKeys` flag, and both the UC4 host seed and the after-run write-back
(`analyser.ManagedConfigFindings`) set it. With it, a file is refused whole when, after substitution, it still holds:

- a non-reference string under a **secret-shaped key** the credential walk did not name, directly or inside a nested
  array or object. A key is secret-shaped when a camelCase/separator-aware segment is one of `KEY`, `TOKEN`, `SECRET`,
  `PASSWORD`, `PASS`, `PASSWD`, `PWD`, `PIN`, `AUTHORIZATION`, `CREDENTIAL`, `APIKEY`, `ACCESSKEY`, `PRIVATEKEY`,
  `AUTHTOKEN`, or a plural of one; `AUTH`, `COOKIE` and `SESSION` count only for a key holding a string directly,
  since they also name tables of settings. A non-reference string or any native non-string scalar is a raw value under
  a password, PIN, or key; a number or boolean word is exempt only under a token count
  (`MAX_THINKING_TOKENS: "31999"`, `maxTokens: 4096`). A native timestamp the parser resolved from an unquoted
  spelling (YAML's `time.Time`, TOML's `toml.LocalDate` and its siblings) is never exempted, so a date-shaped password
  is refused like its quoted form;
- a **secret-shaped value** under any key, in the decoded document or anywhere in the raw text (a comment is copied
  verbatim): a credential header with a literal token (`authorization:`, `x-api-key:`, `x-auth-token:`, `Bearer …`,
  `Basic …` with a digit or padding), a URL with userinfo (also `user:pass@host` without a scheme, except
  `mailto:`-style URIs), a literal `user:pass` passed to curl's `-u`/`--user`/`-U`/`--proxy-user` (only after
  curl in the same command: docker's `-u 1000:1000` is a uid and gid), a credential in a query string or a `password=` connection
  string, a credential command-line flag (any flag whose name names a secret, also as separate list elements
  `["--access-token", "…"]` or `["--access-token", 84736251]` — a bare flag value is a literal, so a native number is
  one too, with no token-count exemption; a flag naming where a secret lives, `--token-file`/`--password-stdin`, is not
  one; the string and the list form are judged by the same flag-name predicate, so a name spelled with an underscore
  (`--api_key`) is caught in a single command string, and an assignment after `-e`/`--env` in that string is judged by
  the `NAME=value` rule), a
  `NAME=value` list entry (an env array, a docker `-e` argument) or a `{name, value}` entry the env rule does not
  clear, a JWT, a PEM private
  key, or a token with a well-known vendor prefix (`sk-`, `sk_live_`, `ghp_`, `github_pat_`, `xox?-`, `AKIA`/`ASIA`,
  `glpat-`, `AIza`, `xai-`, `hf_`, `gsk_`, `npm_`, `pypi-`);
- an entry of an **env table** (`env`, `environment`) or a **header table** (`headers`, `http_headers`), at any depth,
  that is not known to be harmless. Such tables carry credentials under names no rule can enumerate, so their entries
  are secret by default; a string entry is judged by the table's rule alone, and a nested table or list under it holds
  no configuration names, so any raw value inside counts. A string entry is cleared when its value is an explicit
  reference (`${…}`, `{env:…}`, `{file:…}` — a bare word is a literal here), empty, a multi-component filesystem path,
  a value whose only credential parts are placeholders (no digit-bearing or 16-character literal left beside them), a
  number or boolean under a key that names no stored secret (env only; a number under an unknown header can be a
  key), or its name is
  known configuration (env: `*_URL`, `*_ENDPOINT`, `*_HOST`, `*_PORT`, `*_MODEL`, `*_REGION`, `*_VERSION`,
  `*_TIMEOUT*`, `*_LEVEL`, `*_MODE`, `*_DIR`, `*PATH`, `*_OPTIONS`, `*_PROFILE`, `*_PROJECT*`, `*_NAME`, `*_PROTOCOL`,
  `*_EXPORTER`, `DISABLE_*`, `ENABLE_*`, `NO_*`, `USE_*`, `SKIP_*`, the proxy variables; headers: `Content-Type`,
  `Accept*`, `User-Agent`, `anthropic-beta`, …), and its value is not secret-shaped.

A JSON or YAML file whose transfer document is ambiguous is refused whole: a duplicate key (an escaped spelling of a
name already present counts), trailing data after the first value, a second YAML document, JSON5-only syntax, a YAML
anchor/alias/tag or a mapping key that does not resolve to `!!str`, and a document past the decoder's depth or node
bound. A single leading `---` that opens the first document, after nothing but blank lines and comments, is no second
document, and an empty YAML stream stays accepted. TOML keeps the permissive map walk until its transfer policy exists.
The rule is deliberately conservative: an unknown entry refuses the file rather than risk a missed credential, so a
refused file stays in the sandbox. A placeholder as a URL password (`postgres://app:${DB_PW}@db`) is not a credential,
so the sanitizer's own substituted output passes. It remains a heuristic, and these are not caught: an unshaped raw
value under an unmarked key outside these tables; an opaque credential under a configuration-shaped env name
(`*_URL`, `*_PROFILE`, a `DISABLE_*` switch), e.g. a webhook URL under a `*_URL` key; a value that only starts like
a reference (`"${X}raw"`, `"!raw"`) or is a bare upper-case word outside env tables. It also fails closed on some
harmless content (a prompt quoting `Authorization: Bearer YOUR_TOKEN_HERE`, `?key=value` in a link,
`{"auth":"oauth"}`). The refusal does not yet name the key (#790).

A candidate whose path matches a **declared credential-store pattern** is excluded by the pattern alone, independently
of whether that store is a login for the current agent: `readback.IsCredentialStorePath` tests the pattern
agent-independently, so opencode2 — which declares and provisions opencode's `auth.json` — refuses that path even
where its own login classification filters the store out for the agent. Only a config file the agent authored is
copied — never a login store or a credential probe's database. A candidate the read-back cannot read — over the
`readback.MaxHashedBytes` cap, unreadable, or of a known format that does not parse (so an escaped value cannot be
ruled out) — is reported, never written truncated: the write-back writes the file whole or not at all.

The write's target is `<per-slug user scope>/<agent's primary config-dir name>/<file name>` — the directory whose
snippets `reprovision` merges — written atomically with mode `0o644` (it is configuration, not a credential: the
values in it are placeholders). A project-scope managed-config write is **skipped, never written**: the applier has
no per-file project approval (only `ApproveSettingWrite`, keyed by a launcher config key), and the learn proposal
never targets that scope. An unknown agent resolves to no target directory and is likewise skipped.

The placeholder convention is `${<ENVVAR>}` **where the harness passes a config value through verbatim**: a literal
config string is not shell-expanded, so the placeholder reaches the request. A harness that does not expand `${VAR}`
in its config needs its **native env indirection** instead — kimi reads no key from the process environment and only
accepts `api_key_env = "<ENVVAR>"`, and codex reads a provider's key from the variable its `env_key` names, so the
write-back emits that form (`api_key_env`, `env_key`; `agent.EnvIndirectionDescriber`), and msb puts the placeholder
into the named env var. The first-run host seed writes the same form, so a seeded and a written-back config agree.
An assignment whose key is already the env-var name — an env-table entry such as `KIMI_API_KEY = "…"` —
keeps its key and takes `${ENVVAR}` instead: that name is what the harness reads. Which form a harness needs is a
per-harness property of the write-back, not of the finding. The placeholder is explicit (`envsecret.PlaceholderFor`)
because the runtime's default placeholder is generated and cannot be referenced from a config file, so the launcher
names one and records the same string on the secret's `env.secret.yaml` entry. Re-applying the write-back is
idempotent — identical content yields an identical file — and a decline is remembered by evidence hash like any other
finding.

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
  inherits from the shared list and other layers' agent lists (`ConfigKeyWrite.InheritedEntries`), which its own list does not carry. With no agent named the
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
- **The lock is written additively.** The allow-list write carries the hosts it adds (`ConfigKeyWrite.AddEntries`: the used
  hosts and the kept login hosts); the applier resolves the list when it plans the write, as the
  list the key holds then (config files and environment, read by a fresh resolver; for an agent's list, which adds up
  across layers, only the per-slug file's own entries, and no host the agent's sandbox already allows) ∪ those hosts;
  that resolved list replaces the analysed `ConfigKeyWrite.Value` in the prompt, and is the one written. The allow-list write runs before the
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
  against the built harness), carried on the egress-allow write (`ConfigKeyWrite.LoginHosts`), not in the evidence, so a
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
- **The review shows the entries.** The apply prompt is the lock's own dialog: it names every proposed destination
  with the request count and the channel, numbered — the used destinations first, then the login hosts kept for the
  agent, one number each — with the entries already allowed and the denied destinations listed apart and unnumbered,
  before the user accepts it. The dialog renders no write text: the statements the list replaces (when the policy
  takes effect, whom the per-slug scope reaches, the TLS-interception advice) are dropped, while a plan note (a
  not-admitted login host) still follows the list, and the title is capitalized. A standing note follows the plan
  notes: only these destinations will be reachable, several providers can be learned by using them in one learn
  session, and a learn session with `--network public` learns another provider later, the flag replacing the lock's
  profile for that run. It offers **Apply (accept all)** (the default), **Modify (accept with exceptions, by number)** and **Skip**; typed-ahead input is discarded first,
  because the default applies. Only the entries the write adds are numbered, an entry already allowed is listed as
  such. Modify reads the numbers of the hosts to
  leave out, re-reading an invalid answer (with the problem named) until a valid one or five — the carve removes them from the write's entry list, and the exclusions come off the reviewed plans under the
  held slug lock. The reviewed finding is re-planned first, and a difference from the reviewed plans refuses the finding like an Apply does, so a lock derived from a policy that changed while the dialog was
  open is skipped, not written, and the never-widens scope holds (a host the policy already allows is never removed); the final write re-plans the carved finding before its first write, so a change while
  the carve is under way refuses too. A lock with nothing the write adds offers only
  Apply and Skip; an empty answer (or non-interactive, `--yes`, Save all) applies
  the reviewed list whole as before. Only the observed lock renders this list: a secret's or a config finding's destinations (config harden's wildcard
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

### A home key learns its host

A login key whose store names no endpoint (pi's `auth.json`, see
[exposed login keys](home-read-back.md#exposed-login-keys)) has no configured secret to bound it and no config entry
to fall back to. It is the one case where attribution supplies the hosts of a secret no scope declares, under four
guards that together replace the configured-host bound:

- **Observed in this session, with the key's own value.** The proxy learns such a key lazily: when a value of a
  credential-bearing header matches no configured secret, it reads the agent's home-key stores again (bounded, inside
  the home, value in memory only, re-read only when the size or modification time of the file a store's read decodes
  changed) and resolves that value against their keys; a value a configured secret matched keeps its identity. The run keeps only a SHA-256 digest of each value the lookups returned, at most two per
  env var and for a bounded number of names, since the guest writes the stores. The after-run counts the attribution
  only when exactly one value was looked up for the env var and the read-back's key has its digest. The digests are
  never persisted, so `config learn` replays it without attribution: the finding is reported, tells the user to start
  a learning run that uses the key, and writes nothing.
- **One host and one header.** The key is proposed only when every real-value attribution of its env var names the
  same single host and the same single header. A key sent to two hosts, or in two headers, is reported as ambiguous
  and not moved: one of them may be a prompt-injected exfiltration, and the proxy cannot tell which.
- **Only a host the session reached.** The attribution is recorded only for a request the upstream answered, which
  the session's policy admitted; a denied destination never scopes a key.
- **Review only, with the host shown.** Save all does not accept the finding: it is put to the user even under Save
  all, its prompt names the learned host and header, and a non-interactive run, whose prompt is unanswered, declines
  it. The user is accepting a standing grant they have seen. The prompt carries no guest text that could forge it:
  the provider id is the guest's own member name, so only a plain identifier (`[A-Za-z0-9][A-Za-z0-9._-]*`) is
  reported, and the env var folds every other character to `_`.

A name collision fails safe: a home key whose value another identity also matches, or two providers that share a
value, leave the header unresolved; a home key whose env var a configured secret names is not looked up, and an
attribution under that name counts for the key only when the configured value is the key's; and a static credential
of the same name with other hosts makes the name ambiguous. Either way the key is reported, not scoped.

The guards keep what the bound protects against in
[why attribution does not add hosts](#why-attribution-does-not-add-hosts) visible rather than silent: the alternative,
a provider-to-host table, is curated knowledge the learned path excludes (hub invariant 5), and leaving the key in
plain text in the home volume is the weaker outcome.

## Applying

- A learning session presents its whole proposal behind one prompt: **Review and save** (the default), **Save all**,
  **Later**, or **Discard**. Review and save asks about each finding. Save all is an explicit top-level accept-all, separate from `--yes`;
  it still asks about a [home key's learned scope](#a-home-key-learns-its-host) and
  opens the [strict config selection](config-transfer.md#write-back-comparison) only when a changed line needs consent.
  Asked lines stay out unless selected. Later and Discard write
  nothing; which of them, and which reviews, keep the session is in [after-run](after-run.md#kept-sessions). End of
  input counts as Later. The prompt first drops terminal input
  typed for the agent's session and not consumed (`DiscardTypeAhead`): a surplus Ctrl-D after the one that quit
  the TUI would otherwise read as end of input, fail the after-run, and leave the session unsaved.
- Applying is interactive and per finding, and a finding's writes each name their own scope and are planned together
  before any of them runs: a refusal writes none and leaves every file untouched, while an unexpected failure during
  execution can stop after an earlier write (see below). A decline is remembered, keyed on a hash of the evidence,
  and re-armed when the evidence changes; the live after-run remembers its declines only when it accepted something,
  so a session [kept](after-run.md#kept-sessions) for `config learn` does not skip them as declined. The hash is canonical — list fields are sorted — so it is stable across runs
  for the same observation and changes with any evidence change. The record lives in the user state dir, keyed by
  repo slug, so it survives a config-dir reset and is shared by clones.
- A per-slug finding is planned once, asked about, and written under the repo slug's mutation lock
  (`state.AcquireSlugLock`, under the never-deleted state lock directory), taken before the plan and held across
  the prompt, so two cooperating launchers on different checkouts or agents of the same remote cannot interleave their
  secret and managed-config writes, and the plan the user accepts is the one written. A launcher that finds the lock held
  says it is waiting for another review and blocks until the answer; the UC4 seed takes the same lock. A rewritten secret
  resolves both the value and the `placeholder` it keeps from its source when it is planned, following the value's rule:
  a declaration at the source is authoritative, its absent placeholder included, and only a source that declares nothing
  falls through to the scopes. The binding decision uses that resolved placeholder too, so the binding judged and the
  note shown are the ones written, and a placeholder changed since the finding was derived is never written stale; one
  no declaration supplies any more leaves the env-var default. A
  source outside the per-slug scope (the project scope, another slug's file behind a link, or an agent config file
  `config harden` reads) is not held by the lock, so after the prompt, with the managed-config comparison held, and
  before the first write the finding is planned again: when that plan refuses or differs from the accepted one, the finding is skipped and nothing is written. Only
  the accepted plan is ever written; an edit outside the slug between that check and the writes is not caught. The lock
  binds only the launchers that take it (the applier and the UC4 seed): a `config set` or a hand edit of the per-slug
  config made while the prompt is open is overwritten when it leaves the plan unchanged. The
  comparison a managed-config write was derived from is held only after the prompt, since a provisioning may change it
  while the user answers. A per-slug secret takes the lock even when it turns out to reuse a declaration and writes
  nothing, since the reuse is decided under it. A finding whose writes are all project-scope or only render text
  takes no per-slug lock: the
  trust approvals gate a project write, and holding the two lock kinds in an unbounded order would risk a deadlock.
- **A saved secret warns while interception is off** for the session agent in this checkout: with `intercept-tls: off`
  the agent's next ordinary run is refused
  ([interception](../../network-and-secrets/interception-and-proxy.md#networkintercept-tls)), which the learning session
  hides because its overlay turns interception on. An apply prompt or the managed-config selection line for a secret
  carries the warning; Save all logs it once after writes it accepted without a prompt. The UC4 seed logs it after storing a secret. The applier judges the policy
  configured at that moment, so a lock accepted earlier in the review, which writes `intercept-tls: on`, silences it.
  It is a warning only: the save goes ahead, and other clones and agents are left to the refusal at launch.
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
  field to the value `printenv` reports for that env var in the next VM, keeping the store's other fields. A login key whose host is learned (pi) gets the secret, scoped to the
  learned host and header, and the one-time `/login <provider>` follow-up that points pi at the secret; nothing is
  provisioned. A login key claims its env-var name like a static credential does: when it and another key or a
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

The `learn-owner.lock` flock and the next-run offer to continue an unfinished session are in
[after-run.md](after-run.md).

## `config harden`

The session-free analyser and its settled finding set C1–C7 are in [config-harden.md](config-harden.md).
