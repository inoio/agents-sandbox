---
description: 'Contract for strict automatic agent-config transfer: whole-candidate authorization, user-authorized paths, snapshot-bound credential transformation, collision refusal, effective secret dependencies, safe diagnostics, and unchanged existing configuration on refusal.'
read_if: 'Changing SanitizeConfig, SeedFromHost, ManagedConfigFindings, credential classification/identity, generated placeholders, or their apply/provisioning dependencies; defining harness/key-path policies or the user-authorized path tier; or diagnosing a rejected import, orphan placeholder, or setting changed by secret substitution.'
---

# Automatic config transfer

## Status and scope

The contract covers the first-run host seed and the after-run managed-config write-back, including
`config learn`. Both use the same authorization and transformation boundary. A candidate is one complete
agent config file; files the harness itself merges are one transfer unit, and a refused member refuses the
unit. A provider or model one copied member declares resolves in another member's references; a provider declared
in two members refuses the unit. The seed and the write-back parse, walk, merge and refuse a unit through one implementation in
`transfer` (`WalkUnit`, `SplitRefusal`, `MergeUnit`), so they accept and refuse the same member sets: each copied member
walks with the other copied members' documents in view, and a member the policy does not copy is parsed and refuses the
unit when it holds a compared path. It may mention an entry the seed leaves out, since it is not installed. Reading the host files and rendering the
refusals stay in the callers. Rejection of a candidate does not prevent independent, valid candidates from being considered.
The transfer covers the full supported semantic configuration, with authorized credential
transformations and non-semantic comment removal. There is no silent provider-only projection.

Learn mode is default-off: it runs through the `experimental.learn-mode` setting
(`AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`) or `run --learn` ([activation](../learn-mode.md)). Inside it, the strict boundary is **opt-in**: `experimental.strict-config-transfer`
(`AGENTS_SANDBOX_EXPERIMENTAL_STRICT_CONFIG_TRANSFER`, default off) routes an agent that has a reviewed
policy (opencode2, claude-code, codex, pi) through it; off, and for every agent without a policy, the heuristic sanitizer stays the
transfer, so the "no heuristic fallback" target holds only for an opted-in agent. The switch covers both the host
seed and the after-run write-back, `config learn` included. Codex write-back saves changed plain settings, the
reviewed security settings named in its [config contract](#codex-configtoml), and a new provider with its key and
model, leaves changed size limits and reviewed features other than `shell_tool` out, asks about a switched
`model_provider`, and keeps every other reviewed setting fixed. The heuristic retires,
and the switch is deprecated, in the release that turns the strict boundary on by default. This contract
states what must stay true of the strict boundary wherever it applies.

## Screened values

The seed copies no file unchanged (instruction files, and the scripts and `hooks.json` of imported hooks) that holds
the trimmed value of a host variable the config unit names, or of a literal credential the unit holds. The unit's files
are read at their home paths, through any link, also where the import does not see them (a linked config directory).
The host copy of a config-family file the unit no longer reads is screened beside them, for the copied instruction
files and hook scripts only (opencode2's v1 `config.json`): it never reaches the VM — provisioning and the mirror
keep it out, the import neither copies nor checks it, and the import report never names it. The screen is
built from the files as they are at each copy decision, the hooks' final check included. A file that
exists and cannot be read, or exceeds the read cap, leaves the screen incomplete: then none of those files is copied, and
the report names the config file. An absent file names nothing.

A variable is named by a `${NAME}` or `{env:NAME}` reference outside the hooks, a provider's `env` list, or codex's
`env_key`, `bearer_token_env_var`, or `env_http_headers` (`transfer.ReferencedVariables`), pi's own bare `$NAME`
interpolation in its provider and MCP files included, whether or not the unit
imports the setting; a file that does not decode names what its text references. Literal credentials are those the
home read-back finds and those the walk classifies, every setting counted as consented to
(`transfer.ClassifiedCredentials`), so a refused unit is screened too. Also screened are the values a secret-named key or
flag, or a secret shape, gives away (`transfer.NamedCredentials`), refused and unreviewed settings included, filesystem
paths excluded. A plain word under an env or header name that says nothing of a secret is not screened: a header token
the walk refuses for its endpoint (plain HTTP, this machine) under such a name passes.

Not screened: names the sandbox owns; a value under eight bytes, which is no credential and would match unrelated text;
a variable holding the absolute path of an existing directory, as a project root does. Matching is literal, so another
encoding of a value passes, as does a value only a secret declaration holds. The report names the file and the variable
(a value without one as a credential of the settings), never the value.

## Threat model per source

The two entry points read differently trusted input, so they protect different properties:

- **Host seed** reads the host setup the user selected, which can include generated or third-party content.
  The threat includes an accidental credential the classifier did not name crossing into the managed scope
  and the VM. Host provenance is no exemption from validation, and no config reference or command is
  executed on the host to decide whether the file is safe.
- **Write-back** reads files the sandboxed agent controls, possibly under prompt injection. Besides secrecy,
  the threat is *integrity and persistence*: a written-back managed snippet is provisioned into every later VM
  of the repo slug, including other clones and after a home reset. A setting the agent widened in the VM
  (permissions, MCP servers and their commands, hooks, plugins/packages, provider endpoints) must therefore
  not reach the host silently.

Treat any changed supported security-relevant group as sensitive, including removals and reordered rules,
not only apparent additions or widening. There is no general solver that proves one permission policy is
stricter than another. Compare against the merged effect the launcher provisioned, not the live agent-editable VM files;
an absent or ambiguous trusted comparison is sensitive. Use existing scope/merge order when identifying
the proposed managed effect, and write only the per-slug delta so a project- or generic-layer value is
never moved into user scope. Never remove omitted fields from that proposal merely to obtain approval.

`Save all` accepts authorized changes that need no independent consent. New providers with their endpoint, key and
model, a model moved to another provider, provider entries, keys and targets, and the reviewed MCP and plugin
additions below still ask. The remaining
compared settings stay fixed against
the launcher-provisioned effect. Uncompared rows cannot redirect data, run code, or widen access.

A loosening a session made is asked on write-back: its own line, default No, naming the effect, never answered by
`Save all`. A save is refused only for what one line cannot be judged by: programs, literal credentials, and a changed
endpoint or key of an existing provider. Telemetry switches get no exception.

Write-back uses the import's shared numbered selection for each eligible changed part of the managed config. It lists
the setting name, the escaped redacted value of the leaves the write will hold when that value and name can be shown
safely, consent details, and stored credentials; a credential's host appears only when it passes the same printable and
secret checks, and its value is never shown. A part whose complete redacted value cannot be shown safely, or whose complete name cannot be shown,
is not offered, and is named, without its value, in a warning. A recognized credential can still be selected inside a
fully displayable redacted value. A selected part that needs another part left out is left out with a note naming the
needed part, and the selection is shown again.
A value over 4096 bytes and at most 64 KiB is a large line: its line shows only the setting name and size, such as
`permissions.deny: 150 entries`, and starts under `Leave out`. Switching it on prints the whole escaped and redacted
value with each container entry on its own line, then asks a separate question, default No. `Accept` and `Save all` do not
answer it; without a terminal, at end of input, or with `--yes` the value is not saved. A large value counts towards the
selection only by its listed size, not its whole value. A value over 64 KiB is not offered; the warning names it, says
its value is too large, and tells the user to add it to the per-slug config by hand.
An unreviewed setting the session added or changed is its own line, named with its type: its escaped redacted value is shown on request with `Show values`, its line says the agent wrote it, and it starts under `Leave out` and is never selected by `Save all`. A literal credential inside it, a credential helper, or a setting whose policy effect runs a program cannot be chosen. An unreviewed setting whose name or complete redacted value cannot be shown safely is not offered and is named, without its value, in a warning. A changed unreviewed setting that saving would lose a table entry the current config holds, at any depth, is not offered either, named in the same warning. Unreviewed removals are not offered.
The list uses import's 200-line and 16 KiB bounds; a selection over either limit fails without saving. `Accept` writes only the lines under `Save`; `Change` switches their numbers, and
`Save nothing` leaves the config unchanged. Lines requiring explicit consent start under `Leave out`, including when
`Save all` opens the selection, and so do large lines and unreviewed lines. `Save all` opens it when a changed line needs consent, is large, or is unreviewed;
otherwise it accepts the eligible changes without another question. The selection is the acceptance, except that each
large line also needs its separate confirmation, and covers the per-slug effect on other clones. End of input at that
confirmation leaves the large value out; end of input at the selection, or a prompt error, writes nothing. No terminal, preview, and `--yes` write nothing. Unchanged settings do not prompt.

Confirmation occurs only after structural authorization and never overrides a refusal or a missing secret
dependency. A new arbitrary MCP command or prompt is not authorized by accepting a confirmation. Host seed
has no additional write-back-integrity confirmation beyond the first-run choice, but obeys the same
structural and secrecy checks.

## Write-back comparison

- **Baseline.** With the switch on and a reviewed write-back policy, the session records, before the agent
  attaches, the effect of the unit the launcher provisioned, once provisioning wrote all of it (a failed or
  partial provisioning, or a main config left unread, records none): its content for the managed file (the merged host
  snippets, or the host drop-in without them) and any other member it wrote (a mirror file, or a `home:` file the
  running VM holds as the host has it; a unit's `home:` file that changed on the host since the VM started, or that the host removed and provisioning did not already remove or replace in the VM, records no
  baseline, drops one a continued session retained, and asks for `agents-sandbox stop` before learning), never the agent-editable VM files, so an edit an earlier session left in the home volume is
  still compared. The sidecar also names the members the launcher provisioned, as an empty list
  when it provisioned none; a sidecar without the list records nothing. The record holds only digests (each decoded key path mapped to the unsalted SHA-256 of its
  canonical value, and the marker of a path the policy compares), never a key or a value; a guessed low-entropy
  value can still be confirmed against it, so it is owner-only (0600) like the state it sits in. It is a
  versioned sidecar beside the learn session record: a new session removes an earlier one once its own record
  replaced the earlier session's, and clearing the session removes it after the record is cleared. Both removals
  are best effort and never wait for the lock, so they never keep a session from being recorded or cleared: a
  baseline left behind still has to match the next provisioning. Every run that provisions the home (a run in either mode, a shell, a continued
  session; also one whose setup fails after provisioning) keeps it while it provisioned the whole unit with the same effect, or refused before its
  first write (the guest-path refusal: an outdated or missing guest helper, a failed path resolution, a mount conflict — the provisioning's outcome
  marks only failures of that pre-write phase, so refused runs write nothing and the home still holds what the baseline describes, while an
  interrupted or partial write retires it), so a session is never compared against provisioning it did not start from; a dropped baseline
  is reported. Provisioning runs under one per-key lock with its check, and recording and every removal hold the
  same lock, so a baseline is recorded either before a provisioning, which then judges it, or after it. Before
  it writes the home, each provisioning draws a new random per-key generation; the sidecar is bound to the
  generation of the provisioning it describes and is no baseline under any other, and a provisioning that keeps it rebinds
  it to its own: to the provisioned unit's fingerprint when the whole unit matched, and unchanged in content when the
  provisioning refused before its first write. So a provisioning interrupted before its check, or one that could not remove
  a baseline it did not confirm, leaves none to pair with the home it wrote, and since the generation is drawn,
  never counted, an unreadable one cannot recur. A provisioning that cannot record its draw removes the
  current generation and the baseline before it writes the home, so no learner holding the previous one records
  against it; a lock dir that accepts neither write nor removal is outside this guarantee, and the home is still
  provisioned, since a run must not start on an unprovisioned home. A session records its baseline only while the generation is the
  one its own provisioning drew, so a run that started provisioning the home since is never taken for its start.
  Without the lock the home is still provisioned, after a generation is drawn and the baseline dropped unlocked;
  that fallback is outside the ordering above, which holds only while every run gets the lock (recording a
  baseline needs it too, so an unusable lock dir records none). A strict analysis of an agent with a write-back policy
  reads the home back and the baseline and derives its findings under the same lock, so it never pairs a newly provisioned home with the
  baseline that provisioning is about to drop. The interactive review runs after the lock is released; an
  accepted write-back retakes the lock and is written only while the baseline is still the one it was derived
  from, holding the lock until it is written, and its destination recheck neither blocks on nor replaces a
  special file or a dangling symlink. The finding's evidence carries a digest of the full proposed content, each
  proposed secret's name, hosts, and header fields, and the canonical hashes of the values offered for unreviewed lines, never a
  raw value, so a decline holds only for the same proposal. A
  missing, malformed, other-version, or other-generation sidecar refuses
  the write-back (`baseline-missing`), reported only when the session changed a unit member; there is no
  heuristic fallback. When baseline capture refuses because two unit members set the same setting, the refusal names only
  the leading schema-known, reviewed path component, if one exists, and the member files it knows; it never prints a
  provider, server, agent, or other candidate-controlled map key or config values. For a cross-file overlap, it says the
  setting is set in more than one config file and names those files. It tells the user to keep it (under either spelling)
  in only one config file, then start a new learning session to record a baseline, so the advice does not depend on a
  launch warning having been shown. If after-run finds a changed unit member without a baseline, its separate
  baseline-missing message tells the user to resolve the cause shown in the launch or provisioning warning before
  starting another learning run. The comparison runs on every strict
  analysis, whether or not the session changed a member. A lock that cannot be taken, or a sidecar,
  generation, or per-slug managed config that exists but cannot be read (also a read that fails partway), fails
  the analysis or the save instead, so a replayed session is kept for a retry. A failed save keeps the session and its capture in the live after-run
  as in `config learn`, when a session record points to the capture, so the review can be retried. The analysis
  and the commit-time check wait for the lock only while the review's context lasts, and stop once it is
  cancelled.
- **Candidate.** The session home's unit: every file the policy lists that exists. Each copied member walks the
  strict boundary in the write-back direction; a member the policy does not copy holding a compared
  path refuses. Members must not overlap — one value set in two members, one ordered group split across them, or
  the two spellings of one pair refuse as `ambiguous-document` — because the harness's merge order across its
  files is not a reviewed fact. The merged members are the candidate effect.
- **Integrity.** The policy declares each compared path (`CompareExact`, `CompareEndpoint`, `CompareOrderedGroup`) on
  its row beside authorization, consent, and any write-back dependencies. A session change that adds, changes, removes,
  or reorders a value at such a path refuses the unit (`writeback-changed`), except for explicitly consented additions
  and unreviewed settings without a fixed comparison; so does a user-tier path whose
  value differs from the baseline, and so does removing a path a user pattern covers: the baseline records the
  digest of every node a pattern covered (`transfer.HeldPaths`), so a leaf removed below a `.**` pattern refuses
  too, without a name. `enabled_providers` and `disabled_providers` are compared like the other fixed groups:
  they decide which providers the harness may use. Every other uncompared row (display names, cost and limit
  fields, `models` entries under a baselined provider, `compaction`, `snapshot`) is a leaf the policy admits by
  type and domain and writes back unconfirmed: none of them redirects data, runs code, or widens access. A
  change that can (provider entries and keys, `model`, `small_model`, `websearch.provider`) needs the consent
  below. An addition a consent covers is admitted. A new provider is absent from both the baseline and the
  current launch config; for claude-code any of its key, auth token or base URL there makes it existing, and a
  second credential refuses. Every policy with a write-back saves a new provider with its key; a changed endpoint or key of
  an existing provider refuses. For pi the new provider's entry is a change of its own `models.json`, so the save names it
  per file beside the settings and its selector over it is the asked change; a provider entry the seed imported is one
  the baseline already holds. Choosing a subset of parts does not bypass these whole-unit refusals.
- **Unreviewed settings.** A path no row reviews and no user pattern covers does not refuse the write-back unless a fixed
  endpoint comparison covers it. It is set
  aside at its topmost path without reading what is below it, so its content is never copied unless the user chooses its line; the managed file keeps
  its own until then. A table that only held such settings goes with them. A changed or added unreviewed setting is offered as its own asked line in the save selection (above), selected whole when the user chooses it, off by default and never taken by `Save all`. Choosing its line never removes a table entry the current config holds: a change that saving would lose one, at any depth, is not offered, and a list is saved as one value, so a list the session shortened is saved shorter. A literal credential inside it, including under a nested credential-like key, cannot be chosen; a credential helper or a setting whose policy effect runs a program cannot be chosen either, and a helper under an unreviewed path is detected without being saved. An unreviewed line is offered only while the config still holds it as the baseline does and the patch would keep it: a setting changed since the baseline, an empty object over a saved non-empty one, and one the write would drop are reported and not offered. An unreviewed setting that is not offered, such as a policy-left-out row, a known program, a credential helper, codex's unreviewed `approval_policy` values other than `never`, or one whose name or complete redacted value cannot be shown safely, is named in a warning; a segment that is no plain name, reads as a secret, or holds a credential of the unit shows as `<key N>`. The rest of a compared group that holds one (`mcp`) stays fixed, and removing one there
  still refuses, since the digest baseline cannot tell it from a reviewed one. A path the policy refuses still refuses
  the unit, and so does a changed path a user pattern covers. A credential helper is never saved: the write-back leaves
  it out like an unreviewed setting, and a list holding one whole, so an unchanged one blocks no save. Under a user
  pattern it is fixed like every covered path, so a changed, added or removed one refuses. Codex profile-scoped `auth`,
  `headers_helper`, and `http_headers_helper` paths are hard refusals on write-back. An off-list word in a reviewed
  vocabulary row is unreviewed on write-back too: an uncompared scalar or object setting is offered as its own asked
  line and never taken by `Save all`. A word inside a list element cannot be set aside, so write-back holds or refuses
  that list instead of offering it: opencode2 `permissions`, `permission`, `enabled_providers`/`disabled_providers`,
  `modalities` and v1 per-resource maps are offered as one whole choice on import but refuse a session change on save.
  Codex's compared rows (`sandbox_mode`, `web_search`, `wire_api`, credential stores, `model_provider`) still decide by
  comparison and consent rather than becoming unreviewed lines. Equal bytes do not prove equal
  meaning, so a reviewed change is withheld, and named, when an unreviewed setting can change what it does:
  - it lies in a provider entry that holds an unreviewed setting, changed or not;
  - an unreviewed setting has a member named like the provider it sets or targets (opencode2's native `providers`), or a
    member the transfer never copies names that provider anywhere;
  - it targets a provider whose entry is not saved as the session left it;
  - it is a permission rule that names an MCP server that is left out.

  A change that sets or targets a provider refuses the write when the session also edited or deleted another provisioned
  member: the next start writes that member again, and the digest baseline cannot tell what it holds. A plain value that
  would replace an object of a snippet is withheld, since the object can hold unreviewed settings.
- **First snippet.** While no scope holds a snippet of the agent, the write creates the per-slug file from the
  changes, and only when that displaces nothing: the baseline records its provisioned members and none of them is
  the managed file or another copied member, and provisioning copies no host config file now
  (`reprovision.UnchangedHostConfig`), and no `home:` entry targets a copied member, whether or not its source
  exists, since it takes effect once the source appears; both asked again at the commit. Otherwise nothing is saved and the message names
  the file to create, or, for a host file `provision-host-config` copies, the import (`run --setup`) and then
  switching `provision-host-config` off.
- **Result.** Before it is offered, the patched per-slug file is merged with the other snippets as provisioning does,
  and that config, beside the unit's other files, walks the boundary again with the proposed secrets counted as declared
  (`WriteBackResult.CheckSaved`). A reference that no longer resolves, both spellings of a pair, a setting in two files,
  or a written change that depends on an unreviewed setting there, for example one added to the host config since the
  launch, refuses the write. A chosen unreviewed setting is accepted at its own path; any other setting that depends on
  it still refuses. The digests the finding carries bind the commit to that result.
- **Consent.** A provider entry the baseline lacks, a key the baseline lacks, and a `model`/`small_model`/
  `websearch.provider` changed to a provider the baseline has no entry for each need individual consent. An opencode2
  `model` or `small_model` moved to another provider than the launch config's model names needs individual consent
  even when that provider is in the baseline; its consent names both the old and the new provider and says that
  prompts and code then go to the new one. A model change within the same provider keeps the rule above. A codex
  `model_provider` switch is such a consent, too: it names the old and the new target. A model or
  small-model consent names the provider without claiming a host, since another snippet may supply its endpoint in the
  final merge. Web-search consent also omits a host, since its provider endpoint may come from another snippet.
  Provider-entry consent names the host it will use when known, including an explicit `baseURL`'s host; API-key consent
  names its known, checked host. Adding an opencode2 local MCP server command needs a consent naming the exact
  command (quoted argv, control characters escaped); a command the screen cannot show whole or the import would
  withhold as credential-like refuses the write-back instead of asking on a shortened line, and a disabled entry's
  consent says it is switched off and another config layer can switch it on. The
  finding marks each part that needs one as asked in the numbered selection, naming what it authorizes; `Save all`
  opens the selection for an asked part too, and asked parts start under `Leave out`. It also names each reviewed
  integration the write will add, as specified below.
- **Write.** Only the leaves the session added or changed in a selected part of the managed file are written, into the
  per-slug managed `opencode.jsonc`; every other setting in that file stays, re-encoded without its comments. With no
  selection, every eligible changed part is selected. An array is one leaf. A change is written only while the snippets,
  merged as provisioning merges them, still hold what the
  baseline records at its path, absence included: no plain value above it that the baseline lacks, and the same for
  the other spelling the write would remove. Otherwise it is reported by path and left out, so nothing set or removed
  since the session started is discarded. The MCP group is exempt: it is added only to an empty slot
  ([Reviewed OpenCode 2 MCP and plugin rows](#reviewed-opencode-2-mcp-and-plugin-rows)). A leaf patched in under one spelling of a pair (opencode2's
  `compaction.reserved`/`compaction.buffer`) removes the other spelling the effect no longer holds; a pair the
  patch writes neither spelling of stays as it is; the write is
  refused while another snippet still sets that spelling, judged on the other snippets merged as provisioning reads
  them. An emptied object is not patched over one the per-slug
  file holds. A change another member holds (a `home:` file, or one
  the agent wrote) is reported by file and left out: saved to the managed file it would be set in two members,
  which the next write-back refuses. The write is refused while the agent's config dirs resolve to a legacy alias
  (opencode2's `opencode/`), which a new primary per-slug file would displace, and while a per-slug snippet merges
  after the managed file and could override it. A snippet provisioning would skip as unreadable refuses the
  write, since it would be overwritten unread. A leaf the project layer sets, or sits below a non-object value it
  sets, is reported and left out, since the project merges last. After patching, the agent's snippets merge in
  provisioning order with the patched file in place, and a change whose value does not survive that merge (a later
  snippet replaces the object holding it, or sets it) is reported by path and left out. A provisioned member the
  session deleted leaves out each change at a setting the baseline holds, since the baseline does not say which
  member held it and the member's next provisioning would set it again. The
  finding carries a digest of the other snippets, and the write is refused at the commit when they no longer match
  it. A removed uncompared setting is not written back: the digest baseline cannot name it. A
  literal credential in a written leaf is replaced by its placeholder, and the same finding writes its secret,
  before the config, with the value and scope read at that setting. For an accepted unit, the observation scan leaves
  credentials in changed entries to write-back; their claims still count for conflicts. When a Codex unit refuses,
  its fixed provider leaves a literal `experimental_bearer_token` to the independent observation proposal, with the
  `env_key` hint the user needs to put in their launcher config. No changed setting written by write-back, no
  write-back secret stored. An unchanged entry (`provider.<id>`, `providers.<id>`: the first two segments of the key's
  path), and every credential without a usable baseline, remain the observation scan's.
  Under the strict switch, every learned secret of every harness passes one gate (`analyser.SecretHostGate`): each
  of its hosts is the catalogue host of its provider ID as spelled, the host of an endpoint the home holds exactly as
  the baseline does (only agents with a write-back have such a baseline), or, for opencode2, the host of a reviewed
  MCP server. A host none of these rules
  trusts is asked about in the save dialog, in both the live exit and `config learn`, once per secret, naming the
  variable and hosts quoted for the terminal and never the value, default No, after discarding type-ahead; Save all
  does not answer it. Yes stores the secret bound to that host together with the finding's config write. No, end of
  input, no terminal, or a non-interactive or preview run stores nothing: the finding, with its config write, is
  skipped without recording a decline, so a live review that accepted nothing stays open, and the warning says to declare the secret by hand in `env.secret.yaml`.
  A name whose sources (settings, `.env`, login store) disagree on value, host or header scope, or that has
  no host, refuses the write. A secret already declared is reused only if `secretbinding.Decide` finds it the same
  binding. A failed config write leaves the secret, reports its name, and a retry reuses it. A literal under an
  unchanged setting is not written to the config. Each secret a
  written reference names is required again when the finding is applied, and its binding is checked again at
  commit under the per-slug lock: the effective declaration must still cover the provider host the analysis
  checked, be scoped by named hosts rather than any host or header fields, and keep the `${NAME}` placeholder a `${NAME}`
  reference needs; otherwise the save is refused with a note (a name the same batch proposes is checked the same
  way: the dependency check admits it only when the declaration in place equals the proposal; a secret the same finding
  writes is planned with it instead). Only the consents a written change needs
  are asked for. The written file must fit the cap the next session reads. The finding carries a digest of the
  per-slug file it was derived from (or its absence), and applying refuses a file changed since; an existing
  file keeps its mode, a new one is 0644.

### Reviewed OpenCode 2 MCP and plugin rows

The OpenCode v2.2.5 [config normalizer](https://github.com/anomalyco/opencode/blob/9bbb8ce18c80f099e0e448775f59d965ead40a21/packages/core/src/config/normalize.ts)
accepts both `plugin` and `plugins` and distinguishes native `mcp.servers` from the legacy name map.

A reviewed MCP server is an entry under its fixed name with exactly the fields its row lists; any other entry under
that name is an unevaluated path the user tier decides, and a name outside the table is one too. The table of reviewed
servers is data (`reviewedServers` in `opencode2_policy.go`): one row per server, both spellings, the exact endpoints.
Sources: Context7's endpoint is the one its entry has always named; GitHub's endpoint, `/readonly` variant, and PAT
header are from the [GitHub MCP server setup page](https://docs.github.com/en/copilot/how-tos/provide-context/use-mcp-in-your-ide/set-up-the-github-mcp-server)
and [remote-server.md](https://github.com/github/github-mcp-server/blob/main/docs/remote-server.md), read 2026-12-22.

| Policy row | Host seed | Write-back |
| --- | --- | --- |
| `mcp.servers.<id>` or legacy `mcp.<id>`, any grammar-fitting name | Admits `type: "local"`, a non-empty `command` argv of plain strings, at most one turn-off boolean (`disabled`, or the legacy spelling `enabled`), an optional `cwd` kept in `/workspace` (`.` or empty defaults; a `..` segment, `~`, `$HOME`/`${HOME}`, any reference, or an absolute path outside `/workspace` refuses as `value-outside-domain` with "names a file outside the sandbox"), and an optional `environment` table of string values admitted by the env-table rule (`secretshape.IsConfigEnvEntry`): empty values, filesystem paths, and whole `{env:NAME}` values under any key, non-secret scalars under a key that names no stored secret, and values under a safe key name or non-secret-shaped suffix — including any name ending in `PATH` (so `PATH`, `LD_LIBRARY_PATH`, and `CLASSPATH`) and `_OPTIONS` (`NODE_OPTIONS`). The key-name gate applies only to plain scalars and safe-suffix values, so filesystem-path values under `LD_PRELOAD` or `npm_config_script_shell` are admitted and shown. Every other member or value refuses as before (`excluded-path` for a secret-shaped value or a secret-named key with a literal secret, `value-outside-domain` for `codemode`, `timeout`, `protocol`, unknown fields such as `pool`, and wrong types; `{file:…}`, `${NAME}`, and partial references keep their leaf `unauthorized-reference` refusal, a whole `${NAME}` explaining to write `{env:NAME}` because opencode2 sends it verbatim). A whole `{env:NAME}` value resolves from the sandbox environment and is no secret dependency. An entry without a `command` refuses. A local entry under a reviewed server's name dispatches on `type`. | An unchanged group stays fixed. Adding a local server command to an absent or empty slot needs consent naming the exact command (quoted argv, control characters escaped), its admitted `cwd`, and its admitted `environment` entries (`KEY=value`, or `KEY from {env:KEY}` for a whole `{env:KEY}` reference); a command, `cwd`, or environment detail that cannot be shown whole or that the import would withhold as credential-like refuses the save instead of asking on a shortened line, and a disabled entry's consent says it is switched off and another config layer can switch it on; a competing integration, a changed existing command, or an added, changed, or removed `cwd`/environment entry on an existing entry refuses. Write the group intact. No `learn.safe-key-patterns` entry is saved for a command. |
| `mcp.servers.context7` or legacy `mcp.context7` | Admits `type: "remote"`, the exact endpoint `https://mcp.context7.com/mcp`, and `oauth: false`, all required. The reviewed entry has no other fields. Mixed spellings of this server refuse. | An unchanged group stays fixed. The first server when `mcp` is absent or `{}` needs consent naming the exact endpoint. The native form can also extend `{"servers":{}}`. Write the group intact. |
| `mcp.servers.github` or legacy `mcp.github` | Admits `type: "remote"`, the endpoint `https://api.githubcopilot.com/mcp/` or `https://api.githubcopilot.com/mcp/readonly`, `oauth: false`, and a `headers` table holding the `Authorization` header alone, all required. The header is a credential header like any other (below): a literal is stored as `MCP_GITHUB_TOKEN`, scoped to `api.githubcopilot.com` and that header; a `Bearer {env:NAME}` reference needs the declaration or the secret offer. An entry without the header, with `oauth` absent or any other value, with another header (the `X-MCP-*` headers choose toolsets and modes and are not reviewed), another path, a data-residency `ghe.com` endpoint, or any other field is an unevaluated path. | As the Context7 row; the consent names every reviewed server's endpoint in the group. A literal token in the header is refused on write-back. |
| `plugins` or legacy `plugin` | Admits a singleton string list containing `@fro.bot/opencode-plugin@0.1.0`. This [published package](https://registry.npmjs.org/@fro.bot%2Fopencode-plugin/0.1.0) exports an OpenCode V2 plugin with session-history tools and a subagent session-reuse guard. | An unchanged list stays fixed. Adding the first entry to an absent or empty list needs consent naming the exact executable package. |

Replacement or reordering of reviewed integrations and removal of any refuse write-back; a changed unreviewed one is offered as its own asked line ([Write-back comparison](#write-back-comparison)), except an OpenCode 2 MCP server inside the whole `mcp` save group: the group is saved as one part, so such a server is left out and named in a warning instead of being offered on its own line. The first addition must also
leave intact any configuration saved since the baseline: the destination snippet and the other snippets' merged
configuration must still leave the slot empty. A plugin addition must not introduce both spellings of the list.
Only changes eligible for the snippet patch are checked for a competing integration. A change in another unit member
that the patch leaves out does not require consent or block the proposed patch because of a competing integration.
A snippet write that adds an
integration is confined to the launcher's default global config. Merge the final patch in provisioning order and
check the known sibling destinations for `home:` and eligible host sources, regardless of the run's drop-in setting.
A `home:` declaration for a sibling refuses even if its source is missing: the saved snippet can create that source.
Check host source metadata without reading contents or walking the drop-in tree. An eligible host sibling, including a
symlink whose target is missing, or a relevant lookup failure refuses the write. Launcher `env` and secret files in
the current config scopes must not supply `HOME`, `XDG_CONFIG_HOME`, `OPENCODE_CONFIG`, `OPENCODE_CONFIG_DIR`, or
`OPENCODE_CONFIG_CONTENT`. The OpenCode 2
[server's config options](https://github.com/anomalyco/opencode/blob/9bbb8ce18c80f099e0e448775f59d965ead40a21/packages/cli/src/server-process.ts)
and global path resolution consume these inputs outside the snippet merge. The same boundary is checked before
offering the write and again before committing it. The merge must keep the proposed changes with the patch in place
and still match what the user reviewed. A proposal whose integration fails these checks is offered without the
integration. A competing integration in the current config refuses the whole proposal. This checks launcher config scopes, not OpenCode's project discovery,
custom-image environment or system config, or changes made by code running in the guest.
A reviewed server's entry in any other shape is an unevaluated path; a local entry under its name dispatches
on `type` to the local row. Its environment, `identity`, any `oauth` value but `false`, and every header but the
credential headers below stay refused, as they do for any server; `oauth: false` is admitted on any server. An `identity` value
names an `identities` entry whose token the harness sends instead of the server's own OAuth, so it refuses as
a credential helper ([OpenCode 2 identities](#opencode-2-identities)). Other endpoints,
OAuth configuration, local plugin selectors, floating versions, and plugin option objects have no automatic
authorization. Existing user-tier handling of unevaluated paths is still subject to the same fixed-baseline rules;
consent cannot expand it or rescue a structurally refused unit.

**Local server commands.** opencode2's local MCP server commands go through their own question before the summary
(`SeedOptions.SelectCommands`): the runnable entries are listed with their needs (the node family among them asks
the node question), the blocked entries with their reasons, and the answer covers each whole entry. Each runnable
line also names the entry's admitted `cwd` and `environment` entries (values that look like a credential are never
printed; an unshowable detail blocks the entry), and the same detail appears on the import summary line and in the
write-back consent. Declined and blocked entries are pruned and named; an imported disabled entry keeps its
switch-off state with a warning that another config layer can switch it on. Without a terminal the question is not
asked and the unit refuses, naming the settings whose runnable commands were not consented. A saved `mcp.**` pattern
neither preselects a command nor answers the question; the reviewed row authorizes the shape, the interactive answer
is consent to run, and the write-back holds the baseline digest.

### OpenCode 2 MCP header tokens

A remote MCP server's credential header holds a credential, treated like a provider's `apiKey`. A header is a credential
when it is `Authorization` or `X-API-Key`, or `secretshape.NamesAStoredSecret` accepts its name (`PRIVATE-TOKEN`,
`X-Auth-Token`, `X-Goog-Api-Key`). `Cookie`, `Set-Cookie`, `Proxy-Authorization`, and `Host` are never copied. Any other
header is an ordinary setting: it stays an unevaluated path the user tier authorizes, and the shape rules judge its value.
The server needs `type: "remote"` and an `https` `url` without userinfo whose host is neither loopback nor the host
gateway: the secret proxy substitutes a placeholder only into HTTPS requests that leave the machine. On an explicit port
other than 443 the seed refuses a literal or an undeclared reference as `credential-endpoint-port`
(see [Credential transformation and identity](#credential-transformation-and-identity)).

| Header value | Host seed | Write-back |
| --- | --- | --- |
| A literal without whitespace, optionally behind `Bearer `, `Basic `, or `Token ` (any case, kept as written) | Stored as `MCP_<SERVER>_TOKEN` (`_API_KEY` for `X-API-Key`, else the header's upper-cased name with each non-alphanumeric character an underscore), scoped to the server's host and to that header (`header_fields`); the copy holds `${NAME}` behind the kept prefix | Refused |
| A whole `${NAME}` or `{env:NAME}` behind the same optional prefix | Admitted when the declaration covers the host, as for a provider key | Same rule |
| Anything else: other schemes, embedded references, several credentials in one value | Refused as `mcp-header-unsupported` | Same |

The host's name is ASCII letters, digits, `.`, `-`, and `:`; a wildcard, a trailing dot, a name below `.localhost`, and a
decimal or hexadecimal number that is not a dotted-quad address (`127.1`, `0x7f.1`) refuse. A secret limited to header fields
authorizes a reference only when its list names every header the value is sent in: the MCP header, a pi provider
header, claude-code's key
header, codex's `authorization`, or all of an opencode2 provider key's [authentication headers](#provider-key-headers). A
key sent in any header needs an unlimited declaration. The refusal of a provider key names the headers the declaration
must cover.

A header whose name is no HTTP token (`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`) refuses as `mcp-header-unsupported`. A refusal shows an
MCP server id that fits the server-name grammar (`^[a-z0-9][a-z0-9_-]{0,63}$`) and a header name that is a token, never a value; a
name outside its grammar, or one that reads as a reference or a secret, renders as `<key N>`. Showing a name does not name it: the
member-key checks still run on it. `mcp-header-unsupported`
names the next step: remove or correct the header and, for a credential header on an eligible server, declare the token in
`env.secret.yaml` with `host` and `header_fields` and reference it as `{env:NAME}`; a write-back says to restore the reference.

### pi provider headers

A header of a pi provider, model, or `modelOverrides` entry travels as written only when it is on the plain list
read-back uses (`readback.IsPlainPiHeaderName`), holds no `$NAME` interpolation or `!` command, and holds no value that
reads as a token (the opaque-run check a model id passes): a plain header's value copies as it stands, so a token-shaped
one never travels either. `Cookie`, `Set-Cookie`, `Proxy-Authorization`, `Host`, and a name that is no HTTP token are
never copied. Every other provider header is a credential, whatever its name says, for the provider's reviewed endpoint
host (the `baseUrl`, else the pinned built-in default), limited to that header. The header decision refuses an endpoint
that is not remote `https` itself, so no later left-out walk moves the secret to a fallback host; on a port other than
443 it refuses a literal or a reference whose declaration does not cover that header. A literal or a whole
`$NAME`/`${NAME}`, each optionally behind `Bearer `, `Basic `, or `Token `, is taken as for an
[MCP header token](#opencode-2-mcp-header-tokens), the token behind the scheme lexed as template text (pi marks a command
at the first character of a whole value only, so `Bearer !ab12` stores the token `!ab12`); the literal stores as
`<PROVIDER>_<HEADER>_<pair tag>`, the upper-case hex of the exact (provider id, header name) pair behind it. Nothing
else derives that name — another header of any provider, the provider's own `apiKey`, or a variable the sandbox and
its tools own (`NODE_OPTIONS`, `SSH_AUTH_SOCK`, ...) — so the derivation needs no collision check and stores whatever
the header holds. A reference keeps the name its declaration or offer names and claims none. A model or override
header that is not plain refuses: secrets are stored for a whole provider.

A server two unit members both give a `type` or `url` refuses the unit (`split-mcp-server`) in the seed and the write-back alike: no write-back could merge them. When the two members spell the server's key differently the unit refuses as `ambiguous-document`, the spelling split being checked first.

### pi provider entry composition

pi 1.12.0 composes a provider from its models.json entry only beside what it reads, and throws the whole provider's
composition — pi warns `models.json error` about the file — when the copy hands it an entry it composes nothing from:
the members pi composes beside are its baseUrl or apiKey as a non-empty value, its headers or authHeader as members
at all, a non-empty model-override map, and a non-empty chat models list. A copied chat model composes only beside a
positive contextWindow and maxTokens and an api with an endpoint: pi's own catalog supplies both for a built-in id,
azure's catalog models spell a baseUrl of no value and typesafe's holds no chat models (pi-ai 1.12.0
dist/providers/data/*.json), so a copied models list on those ids composes on nothing, and an id pi does not build in
resolves neither, so its models need the entry's or the provider's api beside the provider's endpoint. An entry pi
cannot load from what stays after the leave-outs is one the import leaves out whole, named by its parts with that
reason, and an entry nothing is removed from stays untouched; the copy keeps the `providers` table
pi's schema requires (schemas/models.schema.json) beside a file that holds nothing else. The composition is judged
past the members' rows, so a member's own refusal stands and the entry verdict is only told by what the copy hands
the composer.

A provider entry for a built-in id keeps pi's own endpoint: a `baseUrl` that spells pi 1.12.0's own default URL of
that id — openrouter spells `https://openrouter.ai/api/v1` (pi 1.12.0 package, its pi-ai
`openrouterProvider`'s `baseUrl`) — one trailing slash apart, moves no endpoint, so the entry imports with the
harmless effect the built-in endpoint carries and its key decides as usual; any other URL refuses the entry's
`baseUrl`, and the key beside it refuses for the moved endpoint it would travel.

### pi MCP servers

The server itself stays an unevaluated path, so the user tier has to authorize it. The import summary names the
host whose token taking a server over would store, and the seed reports every stored header token. The seed walks the unit again under its lock: a token under a
pattern accepted in this run that the dialog did not name refuses the unit. A server a saved pattern already covers,
and a reviewed server whose row admits its token header (GitHub), are not asked about again, as a provider key is moved
without a question: the seed stores the scoped token and reports it afterwards. The installed value uses `${NAME}`, the secret's placeholder, which
OpenCode 2 sends verbatim for the proxy to substitute. Two servers whose names yield one env-var name with
different values or hosts refuse.

A provider key is scoped to the host of its `baseURL`, which must be written with ASCII letters, digits, `.`, `-`, and `:`.
A pattern host (`*`, `*.com`) refuses the key as `credential-unclassified` on seed and write-back, and the read-back's
endpoint-host fallback names no host for it, so no secret scope widens from a configured URL.

### pi MCP servers

`mcp.json` is part of the pi unit and its servers walk the strict seed; raw provisioning still does not copy it, and
`mcp-auth.json` never travels, so the user signs in inside the sandbox. A plain remote server with only `url` imports.
The server name grammar is `^[A-Za-z0-9_-]+$`; the reviewed server fields are `type` (`http`, `streamable-http`, or
absent; `stdio` is fixed left out with the `runs a program` reason), `url`, `headers`, `enabled`, `exposure`,
`toolExposure`, `description`, `timeout`, and `protocol`. `url` reuses pi's endpoint rules: remote `https` without
userinfo, query, fragment, or an unreviewed path; the VM loopback and plain `http` to another host leave it out with
their notes; the explicit host gateway is accepted with its network note. A reviewed remote URL is harmless.

A server header reuses the pi header rules: a plain header on `readback.IsPlainPiHeaderName` travels as written, while
any other is a credential for the server's endpoint host, limited to that header, and refuses an endpoint that is not
remote `https` itself; on a port other than 443 it refuses a literal or an undeclared reference. `Cookie`,
`Set-Cookie`, `Proxy-Authorization`, `Host`, and a name that is no HTTP token are never copied, and unsupported value
shapes refuse. A literal or a whole `$NAME`/`${NAME}` behind the optional scheme is taken as for a
[pi provider header](#pi-provider-headers); the literal stores as `MCP_<SERVER>_<TOKEN|API_KEY|HEADER>_<pair tag>`,
with `TOKEN` for `Authorization`, `API_KEY` for `X-API-Key`, and the upper-cased header otherwise, and the pair tag the
upper-case hex of the exact (server name, header name) pair so folding server or header names keep apart. A reference
keeps the name its declaration or offer names. A server with `oauth.clientSecret`, `oauth.authServerMetadataUrl`, or
`auth.provider` is left out (the secret goes to a metadata-selected or provider-credential endpoint); stdio servers'
`command`, `args`, `cwd`, and `env` are fixed left out with the `runs a program` reason. `$schema` drops.

### pi write-back

pi is a write-back policy from #1461 whose unit is the `ConfigUnit` above and whose managed file is `settings.json`,
so the save writes reviewed `settings.json` rows alone and keeps `models.json` and `mcp.json` in
`UnitFiles`. The session's candidate walks the unit through the shared boundary; the baseline drops what pi records
about its own use (the state keys read-back shares) at both ends, so a state-only rewrite of the merged file writes
nothing. pi reads providers and MCP servers from its provider and MCP files alone, so a `providers` or `mcpServers`
table the session's `settings.json` holds that differs from the baseline's refuses the save (`writeback-changed`)
ahead of its rows: such a table walked out of the merged document would also keep the changed key and header checks
of those files' rows from deciding, and a table the baseline already holds as `settings.json`
carries it keeps its row walk.
The rows carry the save shapes above:
reviewed preferences save themselves preselected, and so do an added restriction (`images.blockImages: true`) and a
`defaultTools` change that holds the baseline's list and appends only `-` entries after it, or a fresh list that
holds only removals where the baseline records none — pi resolves a list by replacing the set it starts with with
its plain names and applying `+name` and `-name` in order, so such a list keeps what pi starts from and removes the
named tools; every other difference asks as one consent: a plain or `+name` entry the baseline's list does not
hold — it rewrites either the narrow set the import installed or widens what pi runs, in a held list or a fresh
one — a reordering the fold answers differently, `["+bash","-bash"]` re-spelled to `["-bash","+bash"]`, and
removals appended against the baseline's empty list, which pi resolves to its own empty start and which re-grounds
pi to its default (`read`, `bash`, `edit`, `write`) instead of narrowing it, so the session's `["read"]` cannot
become `["read","bash","edit","write"]` and no `+grep` enters a fresh list unasked; any change at `defaultProjectTrust` and `enableAnalytics`, a removal of a
restriction, and a changed endpoint, key or header of a provider or MCP server entry the baseline holds refuse the
unit (`writeback-changed`) unless a consent admits it, and a project-trust word nobody reviewed beside the
baseline-held value refuses too, since pi reads an unknown project-trust word as its default, ask; switching image
blocking off asks individually, beside a selector — `defaultProvider`, a `defaultModel` pair, a qualified `enabledModels`
entry, a provider-qualified `modelThinkingLevels` key, the provider entry the baseline lacks, or the credential the
baseline holds no key for — changed to a provider whose provider-file entry the baseline holds none of: the consent
names the provider without a host, because pi's endpoint comes from its provider file, and a header credential's
consent names the derived secret and its host. An uncompared list row whose
element pi matches wider than one provider (`enabledModels`) offers its whole value as one asked line; a value whose
key or value cannot be shown safely is named in the left-out warning instead. `extensions`, the settings pi fixed out
on import, and `skills` naming host paths are left out of every save as their own policy left-out, and the settings
nobody reviewed are offered as asked lines unchanged. Every other change of `models.json` and `mcp.json` — a
provider's display name, `api` or `authHeader`, a server's flag — is a change of its file, so
`withoutOtherMembers` names it per file with the *only settings in `settings.json` are saved* warning and it does not
block the reviewed settings.

### Model names and endpoint paths

- opencode2's `model` and `small_model` name a model the unit or the catalogue declares, or any model of a catalogued
  provider whose id reads as no token (`mayHoldToken`): the catalogue lags the providers. The import names a model the
  catalogue does not list, without its value where that may be a token, as a declared one may.
- A `baseURL` (`provider.<id>.options` or `providers.<id>.settings`) refused only for a path the catalogue lacks is
  left to the user tier, unless the path may carry a token. Under `provider` that is `mayHoldToken` (a known key shape,
  an opaque run, a hex or UUID segment), as it is for claude-code's key. Under `providers` only a known key shape
  refuses: such a path may hold an account id, and its URL was declarable before. Query, fragment, userinfo and the
  scheme rules still refuse.
- An endpoint path nobody reviewed (also codex's `base_url` and claude-code's `ANTHROPIC_BASE_URL`) is taken over only
  by choice ([endpoints](#endpoints-nobody-reviewed)).

### Endpoints nobody reviewed

A provider's base URL (both opencode2 spellings, claude-code's `ANTHROPIC_BASE_URL`, codex's `base_url`) is harmless
only when its host and its path are reviewed. Otherwise it has the effect `unreviewedEndpoint`: undecided with a warning
that names the host, asked at every import, never preselected by a saved pattern, and refused without a terminal.

- **Reviewed host:** the one a key of that provider id is scoped to without a base URL (`defaultHost`): the catalogue's
  API host, else the reviewed SDK default host. claude-code's provider is `anthropic`. The id is matched as spelled. A
  provider outside the catalogue, or one without a fixed host, has none, local hosts included. Ports are not compared.
- A non-empty value whose host Go cannot read is treated alike, since a JavaScript harness may still find one there.
- Write-back compares a base URL with the baseline even when its path is unreviewed. Changing or adding an endpoint for an
  existing provider refuses the whole unit. A new provider is consented with its host, skipped by default.

### OpenCode 2 native providers

`providers.<id>` follows the rules of `provider.<id>`, with `settings` in place of `options` and `package` in place of
`npm` (schema read in v2.2.5). `package` is `aisdk:` plus the npm value `npm` admits, or
`@opencode/ai/providers/openai-compatible` where that value is the OpenAI-compatible one. `settings.apiKey` is the
provider key, and each `env` name is a reference like `{env:NAME}`, offered when undeclared. `providers.<id>.identity`
refuses as a credential helper like the `identities` entries: it names an `identities` entry whose token the harness
sends as the provider's bearer token. `providers.<id>.headers`, `body`, `canonical`, `discovery` and every other
setting stay unreviewed. One provider declared twice, under both spellings or beside its successor id
(`azure-cognitive-services` for `azure`, `google-vertex-anthropic` for `google-vertex`), refuses as
`ambiguous-document`; two members doing so split it.

These rows serve the seed. The write-back leaves the whole `providers` table out and saves no native setting or consent.
Its `settings.baseURL` still has a fixed endpoint comparison: adding or changing it refuses the whole save, and removing a
provisioned native path the policy compares refuses. A model of a provider the table names is withheld.

### OpenCode 2 identities

The current v2 schema at `v2.opencode.ai/config.json` (mutable, no release id) declares `identities.<name>` as an
`oidc` or `command` identity. A `command` identity runs a program that prints a token; an `oidc` identity holds a
`client_secret`. Neither is in the v2.2.5 schema source (`packages/schema/src/config.ts` at tag v2.2.5). Both
refuse as credential helpers (`excluded-path`, with `CredentialHelper`): the seed never offers them and the write-back
never saves them, leaving a changed one out and refusing when a saved pattern covers it. A `command` identity states the
`runs a program` effect; an `oidc` identity is undecided. The v2.2.5 behavior of `identities` could not be verified
because v2.2.5 does not declare it.

v2.7.0 (source checked at tag v2.7.0) builds on this table: `providers.<id>.identity` and a remote MCP server's
`identity` name an `identities` entry whose token the harness sends as the bearer token instead of the setting's own
credential, and request headers may carry the placeholder `{identity:<id>}` for it
(`packages/core/src/identity.ts`, schema `src/config/provider.ts` and `src/mcp.ts`). Both fields and the placeholder
refuse as this section's helpers and references do: the identity settings refuse like the `identities` table wherever
they appear — the v1 `provider.<id>` table's `identity` and the native `providers.<id>.identity` alike — and
`{identity:` is a reference form no declaration covers, so a header or key value holding it refuses —
an MCP credential header behind a kept scheme prefix as `mcp-header-unsupported`, a provider key as
`unauthorized-reference` — in the seed and the write-back alike. v2.7.0 sends only the native spelling: its legacy
`provider` table migrates to `providers` field by field with no step for `identity`, the v1 provider schema does not
declare the key, and decoding ignores excess properties (`packages/core/src/v1/config/migrate.ts`,
`packages/core/src/config/normalize.ts` at tag v2.7.0), so a legacy identity is dropped without a diagnostic. The
reviewed version is v2.7.0; the 2.7.0 changes in scope are the permission action names, the `automations`
row below, and the project overlay below.

### OpenCode 2 permission actions and automations

The reviewed release is opencode2 v2.7.0 (source checked at tag v2.7.0). Its permission vocabulary in `permissions`
and the v1 `permission` map alike adds the action names `artifact_publish`, `handoff`, `generate_image` (renamed
from v2.2.5's `experimental_image_generate`), `generate_video`, `machine_forward`, `opencode_api`,
`opencode_list_mcp_events`, `opencode_session_create`, `opencode_session_interrupt`, `opencode_session_move`,
`opencode_session_prompt`, `opencode_session_rename`, and `opencode_watch_mcp_event`. The policy admits them like
the v2.2.5 actions. `provider.use`, `tool.use`, and `skill.use` are `policies` actions
(`packages/schema/src/config/policy.ts`) that no permission check asks for, so a `permissions` rule naming one does
nothing whatever the import says: the policy leaves them outside like the other
`policies`-only actions (`websearch.use`, `experimental.tool.auto`, `experimental.permission.save`,
`experimental.server.pair`).

`artifact_publish` and `handoff` are granted only by an `allow` rule naming the action
(`explicitActions` in `packages/core/src/permission/policy.ts`), so opencode2's blanket default never grants them. The
import states that instead of what opencode2 allows by default: a rule naming one of them carries a default that says
the action is granted only when an allow rule names it, a rule list naming actions of both kinds names both facts,
and a wildcard `*` rule's line states the same.

v2.7.0's top-level `automations` boolean defaults to true and runs prompts, shell commands or code
on timers or MCP events (`packages/schema/src/config.ts`, `packages/core/src/automation.ts`). The
reviewed row admits a boolean and holds it fixed on write-back: `false` restricts ("switches
automations off") and is recommended for taking over, so a host that disabled automations keeps them
off in the sandbox; `true` has the `runs a program` effect and is only imported when the user
explicitly switches it on in the import summary.

### OpenCode 2 project overlay

v2.7.0 (source checked at tag v2.7.0) reads a config layer at `~/.config/opencode/project/<project-id>/`: while the
`experimental.project_overlay` flag resolves on, its `opencode.json(c)` is loaded like a project directory that ranks
above the repo's own files (`packages/schema/src/config/flag.ts`, `packages/core/src/config/discovery.ts` and
`config.ts`). Registry flags default on only in local and dev builds and off in releases, a release build embedding the
`latest` channel (`packages/core/src/flag/resolve.ts`, `packages/cli/script/build.ts`), so the overlay is off by default
in a release; the flag is not `optInOnly`, so `OPENCODE_FLAGS=all` or `experimental.all_flags: true` still enables it
there. v2.2.5 declares no flag table and reads no overlay.

The policy has no row, so a host value of either boolean decides unreviewed: the seed refuses with `unsupported-path`
and names the path as an offered declaration, and the write-back drops a changed value. A host that named `true` and an
authorized import turn the layer on in the sandbox; a `false` that is never imported holds nothing, the flag's value
resting with the release the sandbox boots rather than with the review. The overlay's files lie under the
reviewed config dir but outside the unit, so neither the seed's review nor the write-back comparison reaches them.

### Provider key headers

A provider key is limited to one fixed list, `api-key`, `authorization`, `x-api-key`, `x-goog-api-key`
(`modelsdev.KeyHeaders`), when the catalogue lists the provider, its package is one reviewed to send its key in one of
them (`reviewedKeyPackages`, checked against opencode2's reviewed release), and every host of the secret is that
provider's own (the catalogue's API host, else the reviewed SDK default host) (`Catalogue.OwnHost`,
`ListedKeyHeadersFor`). This comparison ignores one trailing DNS dot.
This rule applies to opencode2's strict seed (`experimental.strict-config-transfer`), the
default (heuristic) copy, learn read-back, `config harden`'s inline move, and the login keys `learn` moves out of
codex's and claude-code's stores. An opencode2 provider key is limited only when it is that provider's own key: a
credential key of its entry, the `env` entry or bound `env` table variable that carries the key. Any other package, a
provider without a fixed host, an unlisted provider and a gateway under a listed id keep an unlimited secret; a
gateway may take the key in a header of its own. The import is not refused. One list, not one header per provider: a
provider's models may use different packages against one host, and opencode2 remaps some packages to clients that send
another header. A config provider id is in the catalogue only when spelled exactly; an id read from a
login store may omit `-` and `_`. An MCP header token, claude-code's key and codex's provider token are limited to the
one header each is sent in (codex: `authorization`).

Credentials that share a variable name but not a limit are written without one. Learn mode's observed headers win over
the list when every observed host received the key in the same headers; otherwise the config entry's hosts apply, with
a dotenv key's header hint or the list. A declaration already saved without a limit is reused as it is, not migrated;
`config harden` keeps a declared secret's list.

## Authorization

**Every transferred entry is authorized by an explicit contextual policy or the whole candidate is refused.**
The one exception is a path the user has authorized themselves
(see [User-authorized paths](#user-authorized-paths)); user authorization does not bypass any other rule here.
Entries include mapping keys, container structure, and empty containers, not only non-empty string leaves.
Unknown paths, unsupported value types/forms, ambiguous syntax, and unestablished policy domains refuse.
An off-list plain string in a reviewed vocabulary row is offered as an unreviewed value instead of refused;
wrong types and reference forms still refuse, as do exact-literal rows (`$schema`, npm/package names, `shell`,
model references) and credential, redirect, and helper settings.
A boolean, null, number, path, URL, short lowercase word, familiar key suffix, or reference-like prefix
does not bypass that decision.

**References are an explicit lexer, not a value shape.** The transfer recognises exactly `${…}`, `{env:…}`,
`{file:…}`, and opencode2's `{identity:<id>}` placeholder as references. A leading-`!` command reference and a
bare environment-variable identifier
(a provider's `env_key` value, kimi's `api_key_env`) are **not** references: such a value is an ordinary
string leaf, transferable only where a policy authorizes its key path. The one place a bare name is
meaningful is the harness's declared native indirection, where it is an authorized transform *output*
matched against the declaration the transfer writes — not a general exemption. The launcher-generated
placeholder (`${ENVVAR}` in managed config, microsandbox's default `$MSB_<NAME>` guest value) is a
declaration binding, never a user reference. Recognising a reference form authorizes nothing on its own:
the declaration it names must exist and be compatible. The harness's reference semantics decide what a
form reaches: opencode2 expands `{env:NAME}` but sends `${NAME}` verbatim, so a `${NAME}` reference is
authorized only when the effective declaration's placeholder is exactly `${NAME}`. No declaration covers an
identity token, so `{identity:` refuses wherever its value would be taken over, in the seed and the
write-back alike.

A permitting rule states:

- the explicit harness/schema context and structural path, including any dynamic-key restrictions;
- accepted types and value domains, with supported reference/template semantics where applicable;
- the allowed transformation, its security rationale and limitations;
- positive whole-config evidence and adversarial boundary cases.

A deciding row below an unreviewed, uncompared immediate parent needs a documented reason. The current exceptions
are the nested credential-helper refusals under codex `otel`, and claude-code `mcpServers` and marketplace keys.

A filename shared by harness versions cannot select the policy. Unsupported harnesses and schema forms
have no weaker heuristic fallback. A `$schema` supplied by the candidate is not a trusted policy selector
and causes no network fetch. Existing shape detection may add refusals, never authorize content.

**Schema-assisted policies.** A pinned schema describes validity, not credential-freedom. A six-digit PIN
fits a bounded integer, and a credential can equal an enum member. Neither a type, bounds, nor finite
cardinality alone authorizes transfer. Each eligible path needs a reviewed configuration role and value
domain, such as a particular permission-effect enum or a documented token-count limit. Credential-bearing
paths remain subject to credential transformation/refusal even if their schema uses a bounded type.

Where a reliable schema exists, reviewed path families may share schema-derived validation to avoid a
hand-written validator per field. The checked-in policy records which paths/roles it authorizes; a newly
added schema property does not become permitted automatically. Conditional schema branches, dynamic keys,
and open objects have no permissive fallback. If no suitable schema exists, use a small reviewed policy
backed by versioned documentation and fixtures rather than making schema generation a prerequisite.

Schema-authorized literals do not establish user intent: a value identical to an allowed setting literal
cannot be distinguished from a credential by intent. This is a bounded supported transfer schema, not
prevention of arbitrary covert encoding by a malicious writer. That limitation does not authorize
unrestricted identifiers, prompts, commands, permission resources, package selectors, or endpoint paths.

### Effect of a setting

Every policy row that admits a value states what the setting does for the user (`setting_effect.go`): harmless,
restricts, loosens or runs a program, each but the first with a short reason. The import summary shows them
([import review](#import-review)).

- The effect is judged against what applies in the sandbox without the setting: the harness's default, or the launcher's
  where it sets one (codex's `danger-full-access`). It can depend on another setting: codex's `never` restricts only
  beside `sandbox_mode = "read-only"`, and `web_search` depends on codex's own sandbox, without which codex turns
  `cached` into `live`.
- `recommendation` derives one advice for every policy: take over what is harmless or restricts, leave out what loosens
  or runs a program. Your own `allow` rules and `acceptEdits` loosen and are taken over. An
  [unreviewed endpoint](#endpoints-nobody-reviewed) is undecided and carries a warning.
- An off-list plain string in a reviewed vocabulary row is undecided with a warning and `askAlways`: it is asked at
  every import, never preselected by a saved pattern, and its value is withheld from the line because it may be a
  credential. Known words keep their effect. Wrong types and references refuse, and exact-literal rows stay refused.
- A path without a row, and a row nobody classified (codex's `otel`), are undecided and get no advice. A row that admits
  a value and states no effect fails a test.
- An MCP server is judged by its entry, also under a reviewed name: opencode2's reviewed entry is harmless, codex's
  reviewed remote server loosens by the user's choice and names its URL, one that names a command runs a program, and
  any other remote server is undecided. claude-code's `headersHelper` and codex's
  `headers_helper`/`http_headers_helper` yield a credential, so the server that has one is refused, as is codex's
  telemetry helper, and opencode2's `identities` entries and the `identity` settings that name one are credential
  helpers; a `command` identity runs a program.
- Plugins and hooks keep their own questions, whatever the advice for the setting is.
- Checked against codex rust-v0.180.0, opencode2 v2.7.0 (where `share` and `lsp` are read and do nothing), and
  claude-code's settings reference and SchemaStore schema (mutable, current on 2026-12-30, without a pinned
  2.1.358 schema copy).
- The opencode2 write-back leaves changed `share` and `lsp` values out and names them; opencode2 ignores them.
  A changed `automations` refuses the whole save, like the other fixed opencode2 rows.

### Parts of a config

A part is the smallest piece of a config that is valid alone. Import takes it over or leaves it out as a whole; write-back
can select it as a whole (`setting_part.go`). The rows divide a file: a table with rows below it is divided further,
anything else is one part at its reviewed path or its topmost unreviewed one. Rows state the exceptions:

- A provider's entry is one part, unreviewed options included. claude-code's API key, auth token and base URL are one
  part, since a key left without its base URL would be scoped to Anthropic's host. A new provider is one asked save
  part with the model that uses it: claude-code's key, token or base URL with `model`, and codex's
  `model_providers.<id>` entry with `model_provider` and its `model`/`review_model`. Those changed members are written
  all or none, also after every later filter, so the selection line equals what is written.
- An MCP server's entry is one import part, also where the walk refuses the whole table above it (claude-code's
  `mcpServers`). opencode2's complete `mcp` group is one save part.
- codex's `sandbox_mode`, `approval_policy` and `web_search` are one save part, since they change each other's meaning;
  import reviews them separately. Its changed members are written all or none: when any filter leaves one out, the
  others are left out too and named with it.
- opencode2's `permission` and `permissions` are one part each, because the last matching rule wins. A block inside
  `agent` belongs to the part `agent`, which is unreviewed as a whole. An off-list word in one rule leaves the choice
  to the user for the whole part: taking it takes the whole block, leaving it out drops all its rules and warns when a
  restriction is missing.

A part has the strongest effect of what it holds, in the order runs a program, undecided, loosens, restricts, harmless;
an effect with a warning comes before all of them.
So a permission block with an `allow` rule loosens and is still taken over.

Leaving a part out never refuses here; it warns when a restriction goes with it, when the part is unreviewed and may be
one, and when an opencode2 `formatter` table or plugin list switches something off that another config can switch on.
Which parts mention an MCP server, over all files of the unit, is what the omission check says about each part
(`ReferencesOmittedEntry`); a server of the same name in another file does not count. Whether what remains is valid,
such as a `model` of a provider left out, is the walk's to decide.

### Import review

`ReviewImport` (`import_review.go`) is what the import summary shows for one choice of settings to leave out. Its
consumers are the first-run seed (`seed_summary.go`) and the dialog (`cmd/agents-sandbox/import_summary.go`).

- A setting the walk refuses even with every unreviewed path authorized is refused in any case and always left out. A
  refused entry inside a part, such as a provider's `headers`, refuses the whole part. A missing secret the import can
  offer to store does not count: the setting names it instead. The summary lacks a number for both and says why: the
  refusal's meaning, the field it points at when the row's name names a setting above it, and, for the generic
  value-outside meaning, that the user changes or removes the value on the host.
- A file that does not parse, an ambiguous spelling, a setting split across files, and a refusal no part accounts for
  refuse the unit. A credential value that also stands in a setting, or a possible credential of a left-out setting or a
  checked-only file that does, is not a unit refusal: it is checked for the selection once every member passes, with a
  member still waiting for a secret checked by the import's own walk, and returned grouped by value as
  `ImportReview.PlainTextCollisions` with every occurrence (file, key path, value or member name, rendered display
  paths, source file and key path) and the settings it covers. The value is held in memory and shown in clear text only
  in the interactive question; refusals, warnings, logs and non-interactive output never carry it, and rendered paths
  hide every credential including the colliding value. A credential literal equal to its provider's name is no
  collision: its own location still becomes a secret reference or placeholder, the value stays in clear text
  everywhere else it occurs, including other settings and member names, and the review names the provider
  (`ImportReview.PlainTextProviders`) for one note when the provider is taken. It stays plain text and leaves no residue
  also when the provider setting is left out. A value that differs from its provider's name still collides.
  Values shorter than 8 characters are compared as whole scalars or member names only; longer values also match a
  substring, as before.
- `UnitWalkRequest.PlainTextApprovals` approves exact occurrences of a value (file, decoded path, member or value, and the
  colliding credential value), never a bare value alone; a value that changed is no longer approved. An approved static
  or residue occurrence is skipped; any unapproved occurrence still refuses.
- A setting that stays but refuses without the left-out ones names those it cannot stay without: each without which
  alone it refuses, since a list can need several.
- Effect, advice and warning are judged on the file without the other left-out parts. A part with a path the user has to
  authorize is not recommended for taking over; the user decides. A saved pattern that covers it makes an undecided one
  recommended, and never overrides advice to leave a part out: what it does or runs may have changed since. An
  `askAlways` setting, such as an off-list word in a reviewed vocabulary row or an unreviewed endpoint, stays undecided
  and warned even when a saved pattern covers its path.
- A mention of a left-out server is named only for settings that stay.
- The walk removes the left-out parts (`UnitWalkRequest.LeftOut`), with the tables that empties, from every file before
  any reference is resolved. A remaining setting may mention a left-out server; the dialog names both.
- A setting with a path no pattern can name is refused in any case, since no consent could authorize it.

What a line carries (`import_line.go`), for a setting that is not refused; a refused one has name and line only:

- The name, with a path segment that is no plain name as `entry N`, and the line, which TOML gives none of.
- The value on the line: a program's command with its arguments (the `command` alone where a shell reads it), a
  reviewed scalar or list, otherwise the type, which names a table's entries when they are few and plain, and the
  count alone when one entry is wider, a table holds more, or an entry name is no plain name or holds a recognised
  secret. A
  value that cannot be shown whole (over 200 runes, unprintable characters) shows as its type. A setting whose effect
  withholds its value, such as one holding an off-list word, shows no value on the line; its whole redacted value still
  appears on request.
- The whole value for showing on request, quoted so that no character goes unescaped, and replaced by a note above 4096
  bytes. Save selection's large lines keep the whole value up to 64 KiB and show it when switched on.
- The values taking it over stores as secrets, and the unreviewed paths it authorizes: never a table above the
  setting, so consent for one server does not cover another. The walk then reads that table member by member.

A value that becomes a secret, of any length, has a credential shape, or holds a possible credential of any setting of
the unit, left out or not, or of a checked-only file, is never in a name, a line or the value on request. The exception
is the provider-name note, which names the provider even though its name equals the credential. A possible credential
under a provider entry whose value equals the entry's id is the provider's own name, not one of the values the hiding
lists carry: the entry's paths, its display name value, and the selector values naming the provider (pi's
`defaultProvider` among them) show it, whether the walk keeps the literal plain text, pi's Ollama dummy on the
host-gateway route, or a left-out key the residue contract keeps plain. A literal whose value became a secret keeps
hiding it, because the stored list stays behind the exemption. A command's arguments
are quoted so that different argument lists read differently. What a setting authorizes is judged without the refused
settings, which would otherwise hide what stands beside them.

### Import summary

One summary per unit, on the strict host seed only, after the secret, hook and plugin questions
(`SeedOptions.ChooseSettings`). It is shown even when everything is recommended.

- **What it does not list.** A hook table the hook question decided (declined hooks are pruned), a plugin list the plugin
  questions cover, a plugin list the policy admits without a question, and each local MCP server entry the command
  question decided (by its exact part path; an entry the review blocks for its shape stays listed).
- **No summary.** Nothing to list, a unit whose every setting the hook or plugin questions cover, a managed copy that
  exists, or a refusal of the unit as a whole. The walk reports that refusal; a split across files is reported ahead of
  it, since an unauthorized path would hide it. A collision in a unit with no summary is not asked about and refuses as
  without a terminal.
- **Choice.** Numbers are stable. `c` switches numbers and ranges; an undecided setting switched is not asked about
  again. A setting the user has not chosen follows its recommendation when another choice changes it, and the summary
  is shown again. After `a` each undecided one is a question without a default; above five, a confirmation first offers to leave
  all out. A setting that cannot stay without a left-out one is left out with a note naming both, and the summary
  returns. A setting refused in any case or with an undeclared secret has no number.
- **Programs.** A setting that runs a program is never preselected and never part of accepting; a footer states what
  running it means. `seed_programs.go` checks each command the line shows whole and words what it misses: an absent
  program of the image, a named host file, and Node; a command that cannot be shown is named as unchecked. A shell reads
  claude-code's `statusLine`, `subagentStatusLine` and `fileSuggestion`; only the `statusLine`'s
  plain call of a script under `~/.claude/hooks/` copies that script, when the setting is taken, through the
  [hook script checks](#claude-code-settingsjson); no other command's script is copied. A script that is not copied
  leaves the setting choosable, with the reason, and says so when the command then runs a managed, project or `home:`
  file already at that path. Settings that need Node are asked about after the summary
  (`SeedOptions.ImportNodeSettings`), only where the launcher can create the project Dockerfile and the hook question
  has not asked already, whose answer then applies to them; "no" leaves them out with what cannot stay without them.
  When the current choice takes over one or more settings that run a program, the summary shows this fixed hint once:
  “Imported commands see only the sandbox's environment; variables from your host are not copied. Define the ones they
  need in the launcher's env or secret files.” It does not inspect command text for variables or claim that any are
  missing.
- **Secrets.** A setting that stores secrets names the hosts they are scoped to in its value column; when every stored
  secret of the line is limited to the same header fields, the header scope stands behind it, named the way the
  secret-offer prompt names it (`<header>` header only, or authentication headers for an opencode2 provider key). A
  secret with no header limit, and a setting whose stored secrets scope differently, show the hosts alone. The
  stored-token report after the install names the scope the same way.
- **Before writing.** Each taken setting that loosens, runs a program or is unreviewed, and each left-out one with a
  warning, is repeated in one warning line.
- **Collisions.** After the per-setting questions, the dialog asks one confirmation per colliding value, default No,
  listing every occurrence and the credential's source path and showing the value in clear text only there. Yes approves
  exactly the listed occurrences for that value; No leaves their settings out, rechecks dependants, repeats for collisions that removal
  exposes, and shows the hint naming the per-slug agent config directory and `env.secret.yaml` with a `${NAME}`
  placeholder. Without `ChooseSettings` a collision refuses with the setting and source, naming no value.
- **Limits.** Above 200 lines or 16 KiB the import is refused and names the files. A question that fails imports nothing.
- **Consent.** A taken unreviewed setting saves its exact path, with `.**` for a container, to `learn.safe-key-patterns`
  when the unit installs.
- **Files seen.** Each member is fingerprinted when the questions read it, also when no summary is shown; a changed or
  new file at the locked walk refuses the unit.
- **Without `ChooseSettings`.** The CLI's setup menu needs a terminal, so only another caller omits it. The unit
  installs only when every listed setting is recommended for taking over; otherwise the
  refusal names the others and `--setup`. A setting whose refusal is marked `NotRead` (one the harness does not read,
  a claude-code projected state-file MCP server, which only the summary's choice can take over, or codex's
  workspace-write sandbox value, which the seed refuses wherever the import can ask or not) is left out and reported
  instead of refusing the unit.
- **Dry runs.** The dry run before the secret, hook and plugin questions answers the summary with everything that can be
  taken over and approves every plain-text collision, so a setting is not dropped merely because nobody was asked.

### Not-imported list

The first-run report ends with one list (`SeedResult.NotImported`, plus the declined skills) of what of the config files
stays on the host: settings the summary left out, MCP server commands, hooks and plugins, each once, with its reason,
under the managed file it can be added to by hand (a local plugin or skill: the directory to copy it into). It is
repeated after the session, which scrolls the setup away, and is not persisted. A setting's reason is the summary's
(`SummaryAnswer.Reasons`). Hooks name no command: hooks of one event and one reason share a line, `<Event> hook: <reason>`,
and several count theirs, `<Event> hooks (2): <reason>`, with the reason agreeing ("you left it out" becomes "you left
them out"). No value is shown: a command or setting value holding a config credential is withheld, and no hook reason
repeats a command either — it is one of the reasons the hooks question states, none of which holds more than a plain
program name, a script's line, or a variable's name. Host strings are escaped, and both the lines per file and their
length are bounded.

The config's parts are listed only when the unit imported, also when nothing of it remained to install, never after
"Import nothing" or a refusal. Codex's hooks are apart from the unit: a refused install lists them too, while a case
that keeps them from being reviewed at all (a managed `hooks.json`, unreadable configs or secret files) reports only its
problem line. State the agent recorded about itself keeps its own line and is not listed.

### Removed credentials

What a left-out part or an omitted entry holds is replaced by no secret, so `UnitWalk.Residue` reports when a possible
credential of it, or of a checked-only file, stands in a copied setting; without approval it refuses the unit. It reads
the removed values by key and shape (`removed_credentials.go`), not by the policy, so a value the walk refuses or cannot
classify counts: a secret-named key, a credential shape, the argument of a secret-named flag, the value of a name/value
record whose name marks it, and any entry of an env, header or query table its rule does not clear. Text beside a
`${NAME}` or `{env:NAME}` reference may hold a secret, so such a value counts; a value that is only the reference is no
literal and does not count, so another setting may use the same reference. Values below 8 characters count too, compared
only as whole scalars or member names; the copied-file screen, which compares substrings, keeps them out, while the
summary hides them where they stand as a whole scalar or member name. The refusal names the colliding setting's file
and key path, whether the match is a value or a member name, and the credential's source file and key path, never the
value. A credential literal equal to its provider's name is no
collision and stays in clear text everywhere it occurs, also when the provider setting is left out, so it leaves no
residue and needs no refusal.

### claude-code `settings.json`

`claudeCodePolicy` (`claude_policy.go`) decides the host seed of `~/.claude/settings.json`, the unit `agent.ConfigUnit`
names for claude-code. It also implements `WriteBackPolicy` (below), so a session's changes are compared with the
baseline and carried. Its rows were checked against the claude-code 2.1.358 release and its settings reference
(`HarnessVersion`).

- **Plain settings.** `model` (a model-name token), `theme` (a lowercase name), `verbose`, `includeCoAuthoredBy`,
  `cleanupPeriodDays` (0-3650), `permissions.allow|ask|deny` (printable strings up to 200 runes) and
  `permissions.defaultMode` in `default`, `acceptEdits`, `plan`, `dontAsk`, `auto`, `bypassPermissions`, and `$schema`
  with SchemaStore's claude-code URL. `auto` and `bypassPermissions` loosen, so the summary leaves them out. The
  write-back admits the same modes, and a session's change to either is asked with its effect named, default No, never
  answered by `Save all`; an imported one does not block a later save.
- **What claude-code saves itself.** `editorMode` (`normal`, `vim`), `tui` (`default`, `fullscreen`), `effortLevel`
  (`low` to `xhigh`), `modelSettings.<model>.effortLevel` and `.autoCompactWindow` (100000 or more, or `auto`),
  `preferredNotifChannel` (`auto`, `terminal_bell`, `iterm2`, `iterm2_with_bell`, `kitty`, `ghostty`,
  `notifications_disabled`), and the switches `alwaysThinkingEnabled`, `autoCompactEnabled`, `autoScrollEnabled`,
  `awaySummaryEnabled`, `fastMode`, `idleCompaction`, `precomputeCompactionEnabled`, `prefersReducedMotion`,
  `promptSuggestionEnabled`, `respectGitignore`, `showTurnDuration`, `spinnerTipsEnabled`,
  `terminalProgressBarEnabled`. A value or type outside these is unreviewed rather than refused, so it never blocks a
  save. `fileCheckpointingEnabled` is unreviewed: a session could otherwise remove the `/rewind` safety net unasked;
  other `/config` rows whose behaviour is not a plain reviewed boolean or enum stay unreviewed. The
  `strict-claude-save` journey runs `/model` and `/effort` and saves both. The SchemaStore schema and settings
  reference are mutable and carry no release id: checked 2026-12-30, their descriptions place `processWrapper` at
  v2.1.210 and the reviewed `/config` rows in the 2.1.358 release, but no immutable 2.1.358 schema snapshot could be
  verified; the enum value sets such as `preferredNotifChannel` are pinned in the policy from that schema and
  reference.
- **Credentials.** `env.ANTHROPIC_API_KEY` and `env.ANTHROPIC_AUTH_TOKEN` are static credentials: the literal becomes a
  secret scoped to the key's endpoint host and the one header claude-code sends it in (`x-api-key`, `authorization`), and the
  file holds the `${NAME}` placeholder, the literal the secret declares and the runtime substitutes, so it matches the
  guest variable's value; the `strict-claude-seed` journey runs this seed in a real VM and checks the scope and that the VM holds only the placeholder, but not that the upstream accepts the substituted key. claude-code asks "Do you want to use this API key?" on its first start after the seed, defaulting to No. The endpoint is `api.anthropic.com` unless `env.ANTHROPIC_BASE_URL` is set; the URL is allowed
  (and the key scoped to its host) only as an `https` URL with a lowercase DNS name of at least two labels and a letter-led
  top label, no port, userinfo, query or fragment. With a path beyond `/` that holds no token, the key is scoped to the
  host; the URL itself is the user's [choice](#endpoints-nobody-reviewed), as is one on a host other than Anthropic's. Any other base URL (http, local name, address)
  refuses the key and leaves the URL to the user tier, since the runtime does not substitute a placeholder on its
  local-gateway route. A value that holds a reference refuses as unauthorized: claude-code has no reference form.
- **Refused.** The credential helpers (`apiKeyHelper`, `awsAuthRefresh`, `awsCredentialExport`, `gcpAuthRefresh`,
  `otelHeadersHelper`, `customHeadersHelper`, `proxyAuthHelper`, `mcpServers.<id>.headersHelper`, and under
  `extraKnownMarketplaces` or its alias `additionalMarketplaces` a `source.headersHelper` or a `settings` plugin
  entry's `headersHelper`), `processWrapper` (which runs a program and has the `runs a program` effect with the same
  never-offered, never-saved treatment) and
  `env.ANTHROPIC_CUSTOM_HEADERS` refuse the
  setting (`excluded-path`), whatever a consent or saved pattern says; the [import summary](#import-summary) leaves it out.
  The `mcpServers` table of settings.json refuses too (`value-outside-domain`), with the meaning
  `claude-code does not read servers from settings.json`: the import never offers that table's servers from settings.json
  and lists them as not imported, and no program check or node proposal reaches them; the state file's servers are
  imported by the [MCP server contract](#claude-code-mcp-servers) instead. The write-back still leaves a session's table to the
  user tier, so the table is not refused there for being unread; the pattern and baseline checks apply as for any unreviewed setting. `hooks`, `statusLine` and every other path, the `env` table's other entries
  included, are unreviewed: each is taken over or left out in the import summary. A permission rule that assigns a long token (`NAME=<20+ characters>`)
  and a model name that is one long hex or base64 run are refused as secrets in disguise.
- **Runnable hooks.** An interactive seed first offers the hooks that can run in the sandbox (`SeedOptions.SelectHooks`,
  `ReviewHooks`): one question naming every handler and asking for all, none (the default), or hook by hook. The
  selection is by the handler's position in the table (`Hook.Position`), so equal-looking handlers stay apart; choosing
  none of a runnable set is declining. Consent covers what was shown and selected: a handler
  may add `timeout`, `statusMessage` (a spinner label, not shown), `if`, and, on a command, `async`; the question shows
  the last two, since they change when or whether the handler can block. One with `if` on an event claude-code never
  evaluates it on is left out, since it never runs. A handler or
  matcher group with any other key or another type of those, or a text that cannot be shown whole (too long, control characters, secret or
  webhook shaped), or that the walk would refuse on its own (`importRefusal`), never runs, a reason never repeats a hidden text, and a saved `hooks` pattern is ignored by every seed. The pattern is still saved, since
  the write-back needs it to hold the imported hooks fixed. `hookcheck` is a conservative filter over the command text,
  not a proof: a short program list without interpreters and script runners, read-only `git`, no host path.
  `prompt` and `agent` handlers run.
  A plain call of a script under `~/.claude/hooks/` (`hookcheck.Script`, optionally through `sh`/`bash`/`python3`/`node`) is runnable when
  the host script resolves below that directory, is bounded UTF-8 text without secret shapes (those of the command text too;
  a secret-named shell assignment with a `$'…'` literal counts; a `+` or `:+` operand counts only when it holds a word of eight or more characters with a letter and a digit; in a `python3` or `node` script an assignment counts only with a quoted literal, alone or as the fallback of `||`, `??`, `get` or `getenv`;
  other forms, such as python's `or` and tuples, are not seen), and its managed destination path has no symlink at any
  component, including the final script file. If any component is a symlink, agents-sandbox does not copy the script
  and reports only that it did not copy it because of the symlink. With a symlink-free destination, a different file in
  the managed scope can still block the copy, and a project file or `home:` entry at the same VM path may be reported as
  the file the command runs. If executed itself,
  has a shell, `python3` or `node` shebang. A script holding a [screened value](#screened-values) or the value of a
  credential the unit's settings classified is
  refused as well, at the offer (which dry-runs the unit to learn the values) and again under the lock, where it refuses
  the unit.
  The shell screen classifies its finds (`transfer.ScriptSecretOf`). For a `${…:+…}` operand find it cuts the operand
  at the first `;`, `|` or `&`: a token-shaped word (eight or more characters with a letter and a digit) before the
  cut is certain as on main, one only after it is certain when the part after the cut assigns to a secret-named
  variable (plain, `export` or `local`), and one only after it is unsure, with nothing else deciding. Certain finds —
  a known token shape, a literal under a secret-named name, a webhook URL, a backtick or text before the `$(` in a
  fallback of a key-like variable, and a `${…:+…}` find with a token before
  the cut (`PASSWORD="${TOKEN:+on}<literal>"`, also across a backslash continuation) or one only after the cut with a
  secret-named assignment after it — keep hook and script out without a
  question, and name their line in the hooks question and left-out report when a single line holds the find, never
  the line's content, and name no line when only the whole script matches. Unsure finds — a
  token only after the cut (`echo "${TOKEN:+$TOKEN}"; sha256sum README.md`), and a command substitution `$(…)` directly
  after the `-`, `:-`, `=` or `:=` of a key-like variable, quoted or not, always asking without reading its body
  (`${API_TOKEN:-$(cat secrets-v2/token)}`) — take their line and text from the regex match offset, so a fallback split
  across lines names the line it starts on, and make the hooks question name them: "`check.sh` from line 3 may contain a
  secret. Copy it anyway?" (default no; the line is shown only on request), with the note that the value can go into
  `.agents-sandbox/env.secret.yaml` and be read as `$NAME`, the sandbox then holding a placeholder that only the allowed
  hosts' requests substitute, so a script that needs the value itself, to sign say, does not work with it. A no answer,
  or a question that fails, leaves every hook that calls the script out and names that line in the left-out report, and
  the declined script stays out for every referrer, such as a status line. The answers are recorded: the seed revalidates
  under the lock, and a script without an answer stays out. `--yes` and a run without a terminal cannot ask, and keep
  yesterday's screening whole. A status line's script and a skill's files screen without a question, and keep yesterday's
  screen there too, except that a declined script is not copied. The default image has no node, so hooks that run a script by `node` (name or
  shebang) or call a program of the node family (`node`, `nodejs`, `npm`, `npx`) are marked (`HookOffer.NeedsNode`, kept
  empty for a profile whose image installs node itself) and, after the selection, `SeedOptions.ImportNodeHooks` decides
  about the selected ones. The launcher creates the project Dockerfile (`image.NodeDockerfile`, the managed base with
  the `# agents-sandbox:node` marker) only where none exists, and asks first, naming the hooks; declining drops them and
  keeps the rest of the selection. It never edits an existing one and does not read it for node, so a Dockerfile holding
  the earlier offered RUN install keeps building and gets no second ask. There, and where it cannot create one (no
  project config at the checkout root, since one approval covers one dir, or a linked config dir), the hooks are
  imported without a question and the user is told the marker line (`image.NodeMarker`) to add to the final stage,
  before the steps that need node, or, where neither this run's
  Dockerfile nor the checkout root's exists, the whole file (`image.NodeDockerfile`). There is no build-CA variant: the
  marker copies the tool stage's node install, whose download happens before the project body, so the body downloads
  nothing for it. The file is written only after the seed admitted the hooks,
  created exclusively (and removed again if it cannot be written), so one that appeared meanwhile stays, and exactly those bytes are approved. The consent covers command and file, not content. Each script is read once, so the installed bytes
  are those of the offer. It lands in the managed scope's `hooks/` (0755), never over a different file, before the unit: if one cannot be
  written the unit is refused, and a failed install removes the scripts it created. It is not part of the write-back. Accepting prunes every handler that was not selected before the walk
  (`TransferRequest.PruneHooks` and `KeptHooks`, refused as `omitted-entry-changed` when the table changed since the
  offer or a selected handler can no longer run). Write-back and later runs read only the managed copy, so a partial selection is held like any pruned table.
  A declined selection prunes every handler; where none can run, declining imports nothing. A table of an unknown shape
  is left to the import summary. The offer is made only when the install would then succeed, by the same dry run as the
  secret offer (`dryRunInstall`, `installPreconditionsHold`). `strict-claude-seed` imports the
  runnable hooks and shows in a later session that claude-code runs them without asking: a formatter on `PostToolUse`,
  a command guard on `PreToolUse` that blocks, a context hook on `SessionStart` and `notify-send` on `Stop`. A
  `PreToolUse` hook whose program is missing (exit 127) does not block; claude-code only reports it,
  unless the hook sets `onFailure: "block"`, which the review does not admit. The journey also
  asserts the warnings on an offered hook, chooses hook by hook, and declines one, which is neither imported nor run.
  Only node is offered for the image: with `python3` it was the most used interpreter in a survey of 451 public
  `settings.json` files. Offering another program would need the check to read the image that will be built, not the
  default base.
- **Missing-needs warnings.** The hook offer names, per runnable hook, host variables and programs the sandbox will not
  have (`HookOffer.Needs`, `hookcheck.CommandNeeds`/`ScriptNeeds`). They are advisory, never exclude a hook, and carry
  names only. They prefer silence to a false alarm: programs come from a list of tools known to be absent from the
  managed base and are read from shell scripts only, and a shell script that sources a file or
  calls `eval` reports nothing. `python3` and `node` scripts are not read. The prompt never presents a hook without a warning as checked.
- **Shared with codex.** `transfer/hooks.go` holds the review and pruning for both agents; a `hookDialect`
  (`claude_hooks.go`, `codex_hooks.go`) says which handler keys, events and types the agent runs, and `hookcheck.Agent`
  its scripts directory and variables. See [codex hooks](#codex-hooks).
- **Write-back.** The unit and the managed file are `settings.json`. The rows carry the comparison:
  `permissions.allow` compares by element (`CompareElements`): the baseline records its elements' digests so an added rule
  is named, and a dropped rule only tightens; `ask` and `deny` compare by append (`CompareAppend`): an added rule is free
  and a dropped one, or a dropped list, refuses (`writeback-changed`); `env.ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and
  `ANTHROPIC_BASE_URL` compare exactly, so a redirected endpoint or a typed key never carries; `permissions.defaultMode`
  may change but not disappear (`CompareHeld`). A rule list is a flat array of strings, in the seed and the write-back
  alike. Every other reviewed setting is free. Consent is individual: each rule added to `allow` (`ConsentPermission`)
  and a `defaultMode` other than `plan` that differs from the baseline (`ConsentPermissionMode`, worded by the mode's
  effect in `claudeDefaultModeEffects`; an absent baseline mode counts as `default`); the finding names them and asks
  as a whole, defaulting to Skip. A new provider — no key, token or base URL in the baseline or current launch
  config — is asked as one part with its key, endpoint and model; a second credential refuses, and when any of the
  three already exists, changing one refuses the whole save. An `env` credential that holds the entry's own
  `${NAME}` placeholder, declared as a
  literal-placeholder secret whose scope covers the key's host and, when it is limited to header fields, the header
  claude-code sends the key in, is an authorized reference on write-back (the seed wrote it); any other reference
  refuses. `ProviderEntry` is nil. An unreviewed path, which claude-code itself may write,
  is left out and named when it changed ([Write-back comparison](#write-back-comparison)).
- `agent.ReadBackPaths` declares `.claude/settings.json` so the strict write-back sees the session change it; the
  read-back never classifies it (`readback.SkipsInlineCredentials`) and the heuristic write-back skips it.
- Under the strict seed `managedConfigPresent` ignores env-secret files for claude-code too, as for opencode2.
- The strict seed reaches `settings.json` through the unit even though the heuristic seed and the read-back withhold it
  (`readback.unclassifiedConfigFiles`); the withholding stands for every other path.

### claude-code MCP servers

The strict claude-code host seed imports the user- and local-scope MCP servers of `~/.claude.json`, the file a host
`CLAUDE_CONFIG_DIR` moves. The file is read with a plain host read that follows the path and is bounded by
`configread.MaxBytes`; a relative `CLAUDE_CONFIG_DIR` resolves against the directory agents-sandbox was launched in, as
Claude Code does. A missing file reads as nothing; an unreadable, over-bound or non-JSON file imports no server and is
reported without content. The decode is the standard library's strict JSON into the top-level `mcpServers` table and
`projects[<root>].mcpServers`, where `<root>` is the checkout bound as `/workspace`; local wins per server name. Only
those two tables leave the file: no other project's entry is read into the projection, and nothing else of the file is
copied, logged, shown or hashed. `~/.claude.json` is never a read-back or write-back path and is not a `ConfigUnit`
file; the projection is a synthetic document the policy accepts beside `settings.json` in the same strict walk and
summary.

The projection is `{"mcpServers": {...}}`, reviewed by the claude-code strict policy and installed at
`<per-slug scope>/claude/mcp.json`; provisioning merges `mcp.json` from the launcher scopes into the VM's
`~/.claude.json` user-scope servers. An existing managed `mcp.json` is never overwritten. The menu offers "Learn from my
host setup" when the only host config is a server in either scope; the source hash covers the canonical projection
only, so Claude Code's state writes to the rest of the file do not change it. No state file, or no servers, leaves the
offer silent and the report empty.

Each server is taken over or left out in the import summary, one line per server, with its scope and its command or URL.
Admitted members are `type`, `command`, `args`, `env`, `url`, `headers`; a server with any other member
(`headersHelper`, `oauth`, unknown ones) is left out and named. `type` is one of `stdio`, `http`, `streamable-http`,
`sse`, `ws`, and a server needs a `command` or a `url`. A `command` runs a program and is never preselected; the
`seed_programs.go` program and Node checks apply. A remote `url` follows the shared `remoteMCPHost` rule with codex:
`https`, a literal DNS host, no userinfo, query, fragment or dollar expansion; claude-code leaves references in it out.
A literal credential in `env`, `url` or `args` leaves the server out, with a message naming `env.secret.yaml` and
`${NAME}`: no host scopes it. Whole `${NAME}` references in `env` stay and resolve from the sandbox environment and are
no secret dependency; any `${VAR:-default}`, `{env:NAME}` or other reference in `env`, and any `${NAME}` or other
reference in `url`, `command` or `args`, leaves the server out. A header on the reviewed plain-header list
(`readback.IsPlainPiHeaderName`) travels as written and leaves the server out when its value holds a credential or
reference. Every other header holds a credential whatever its name says, and follows the [MCP header token
rules](#opencode-2-mcp-header-tokens) with `remoteMCPHost` as the host rule: a literal is stored under the same
`MCP_<SERVER>_…` name and the copy holds `${NAME}`; a whole `${NAME}` needs a declaration or the secret offer, with any
placeholder, since claude-code expands it from its environment; `{env:NAME}` and `${VAR:-default}` leave the server out.
A server left out stores no secret. Literal credentials of the projection join the [screened values](#screened-values),
also for a server left out, read from the projection only; a left-out server stays on the host and is named with its
reason.

Without a terminal (`ChooseSettings` nil) the projection's servers are left out and reported as `NotRead` while
`settings.json` still imports; no empty `mcp.json` is installed. The strict write-back reads neither `~/.claude.json`
nor `mcp.json`; the `mcpServers` table of `settings.json` stays refused as
[above](#claude-code-settingsjson). Without `strict-config-transfer`, step 1's not-imported note stays and no server is
imported.

### codex `config.toml`

`transfer/codex_policy.go` decides the host seed of `~/.codex/config.toml`; its rows were read from codex's source at
rust-v0.180.0. Profile files (`<name>.config.toml`) are not copied.

- **Codex's own config writes (source review).** The reviewed `rust-v0.180.0` source tag peels to commit
  `cc8ab2ea5654c15673ca3095fee461c88429a0c3` ([source](https://github.com/openai/codex/tree/cc8ab2ea5654c15673ca3095fee461c88429a0c3/codex-rs)). It
  writes `[projects].<path>.trust_level`, `[notice]` acknowledgements and model-migration records,
  `tui.model_availability_nux` display counts, `tui.screen_reader_detection_done`, and `[hooks.state]` trust and enablement records. Its TUI
  also persists `model` and `model_reasoning_effort` on model selection, `plan_mode_reasoning_effort`,
  `model_reasoning_summary`, and `tui.theme`, `tui.animations`, `tui.show_tooltips`, and
  `tui.vim_mode_default`. The seed drops `[projects]`, `[notice]`, `tui.model_availability_nux`,
  `tui.screen_reader_detection_done`, and the whole `[hooks]` table before its walk; write-back comparison drops the same paths from the baseline and
  candidate, while the managed file keeps its own state. The source also confirms that enabling
  `GuardianApproval` writes `approval_policy = "on-request"` and `sandbox_mode = "workspace-write"` to
  `config.toml`. Those are settings, not Codex state; the write-back offers them as the security part
  ([Write-back](#codex-configtoml)). Source review did not verify a Codex self-writer for `review_model`,
  `model_verbosity`, `hide_agent_reasoning`, `show_raw_agent_reasoning`, or `file_opener`. This review used
  source, not the built release artifact, and does not enumerate every dynamic config write; every path
  outside the explicit saved and left-out rows remains fixed.

- **Admitted.** Models and reasoning settings, sizes, display switches, `tui.theme`, the listed `features` booleans,
  `cli_auth_credentials_store` and `mcp_oauth_credentials_store` with `file` or `auto`,
  `sandbox_mode` with `read-only` and `danger-full-access`, and `approval_policy` with `on-request`. String `never` and every path without a
  row are left to the user tier. Non-string `approval_policy` values, including a `granular` table, refuse. The
  `approval_policy = "untrusted"` value refuses whatever the user tier says: codex does not
  start with it (run with codex 0.172.0, read in the source of 0.180.0). The sizes skip the key-name rule, since `tool_output_token_limit` names no credential.
  `keyring` (both stores) and `ephemeral` (the login store) are left to the user tier: the VM probably has no keyring,
  and an ephemeral login is lost. The shape rules know every value codex 0.172.0 accepts as no credential.
- **Workspace-write sandbox refused.** The seed refuses `sandbox_mode = "workspace-write"` and the summary names it
  with its reason, `codex's own sandbox is redundant: the VM is the boundary`, followed by the search consequence (it
  holds also when the host config has no `web_search` line to name it): the commands would run inside a VM that
  already is their boundary, and codex's own sandbox adds nothing on top. `NotRead()` counts the refusal among the
  ones an import may leave out without asking, so without a terminal the import leaves the value out and names it in
  the not-imported list instead of refusing the unit. The left-out mode leaves codex with the launcher's
  system-config default (`danger-full-access`), so its own sandbox stays off and, beside the refusal, the judged
  effects follow what applies there: `web_search` names `live web search` as what applies without it — codex with no
  sandbox of its own turns `cached` into `live` ([effect dependency](#effect-of-a-setting)) — and
  `approval_policy = "never"` keeps its loosening, which only a `read-only` sandbox restricts. The write-back keeps
  the value the user's choice as before. (Reported and reproduced with codex 0.180.0 in a VM, where the imported
  mode overrides the launcher default and codex warns about bubblewrap for its own sandbox; issue #1846.)
- **Features.** The seed admits only the reviewed feature names, which neither reduce an approval prompt nor load remote
  code, whichever way they are set. `shell_tool` is the only reviewed feature saved after a session; the other reviewed
  features are left out. Switches such as `write_stdin_approval`, `guardian_approval`, `hooks`, `plugins`, `apps` and
  `memories` (its consolidation agent runs without approvals), and every unlisted name remain unreviewed, so a feature
  codex adds later is never copied unasked.
- **Providers.** `model_provider` is a built-in id or one this file declares. A declared id is a plain name and no
  built-in id, which codex refuses to redefine. A `name` that selects a login of codex's own (`OpenAI`,
  `Amazon Bedrock`, `Amazon Bedrock Runtime`, `Google Cloud Vertex AI`) is unreviewed. `base_url` is `https` with a
  plain DNS name, or `http`/`https` to a loopback host or the host gateway, without userinfo, query or fragment; a path
  other than none, `/v1`, `/openai/v1` or `/api/v1` is unreviewed, since it may hold a token. `query_params` is admitted
  only when its sole parameter is `api-version` holding a calendar date, its `-preview` variant, or the word `preview`
  (Azure's import shape); a parameter under any other name, one in any other shape, a reference, an extra parameter, or
  an empty table refuses at the member that is not admitted. Header tables, `auth`, `aws`, `gateway_oauth`,
  `credential_file`, `requires_openai_auth = true`, `supports_websockets = true`, `openai_base_url`, `chatgpt_base_url`,
  also under `profiles.<name>`, refuse, as do the `headers_helper` and `http_headers_helper` of `mcp_servers.<id>` and
  `otel`, and under a profile also those and a provider's `auth`.
- **Key.** codex expands no placeholder in its config. It reads the variable `env_key` names and sends the value as a
  bearer token. A literal `experimental_bearer_token` therefore becomes a secret for the `base_url` host and the
  `authorization` header, and the member becomes `env_key` with the secret's name (`CredentialBinding.RenamedTo`). It
  refuses beside an `env_key`, without an accepted `base_url`, for a local host, for a port other than 443, when empty,
  and for a provider id whose derived name starts with a digit.
- **`env_key` and MCP `bearer_token_env_var`.** A bare variable name is a reference at these paths only
  (`ReferenceVariable`). It is kept when a user-scope secret covers the host and the `authorization` header, or limits
  no header. A secret for another host or header is `credential-conflict`; for another header the refusal names the one
  to cover. An undeclared name is `dependency-missing`; the refusal names variable, host and `env.secret.yaml` when the
  name is upper-case words joined by `_`, and only such a name gets the [secret offer](secret-offer.md). A value that is
  no variable name or looks like a key is refused unshown. codex hooks holding the trimmed host value of a variable the
  config references (`transfer.ReferencedVariables`: `env_key`, `bearer_token_env_var`, `env_http_headers` and
  `{env:NAME}`), in any spelling but a system name, are left out. For a local host every `env_key` and
  `bearer_token_env_var` refuses like a literal token, declared or not: no secret is substituted there.
- **MCP servers.** A `mcp_servers.<id>` entry with exactly a fixed `url` and a `bearer_token_env_var` is reviewed and
  shown in the summary with its `url`, recommended for taking over, since the URL path may hold a token. `url` is
  `https` with a plain DNS host named literally: no userinfo, query, fragment, reference form or `$` expansion.
  `bearer_token_env_var` names the variable codex reads and sends as `Authorization: Bearer <token>` (source read at
  rust-v0.180.0), so the copy keeps the variable name and the secret binds to the URL host and the `authorization`
  header. The URL rules apply only where a `bearer_token_env_var` is bound; every other MCP server entry, including
  one without `bearer_token_env_var` and whatever its `url`, is left to the summary. `http_headers`, `env_http_headers`
  and `env` of an MCP server refuse whether their values look like credentials or plain configuration.
- **Dropped without a question.** `[projects]`, `[notice]`, `[tui.model_availability_nux]` and
  `tui.screen_reader_detection_done` are codex's records of its
  own use (`codexState`). They are removed before the walk and reported in one line. Dropping a trust entry widens
  nothing: codex asks for a folder it does not know. `[hooks]` is removed with them and has its own import (below).
  A file with nothing left installs and refuses nothing.
- **Left to the summary.** `notify`, `plugins`, `marketplaces`, `otel` and every MCP server entry are shown, taken
  over or left out in the [import summary](#import-summary); a reviewed `url` and `bearer_token_env_var` server names
  its URL and is recommended for taking over, every other server entry is the user's choice.
- **Write-back.** The strict policy saves changed `model`, `review_model`, reasoning settings, `model_verbosity`,
  `hide_agent_reasoning`, `show_raw_agent_reasoning`, `file_opener`, the reviewed `tui.*` settings,
  `features.shell_tool`, and the reviewed security values: `sandbox_mode` with its three values,
  `approval_policy = "on-request"` or `"never"`, and `web_search` with its reviewed values. Those three settings are one save part
  and every changed value is an asked line, off by default, since they change each other's meaning; the line for
  `approval_policy = "never"` says that codex then runs commands without asking. `approval_policy = "untrusted"` and non-string `approval_policy` values, including a
  `granular` table, refuse. Removing `sandbox_mode`, `approval_policy` or `web_search` refuses the whole save. Size
  limits and other reviewed `features` are named and left out. A setting's removal is not written. Every other
  reviewed setting is fixed: a changed or added `profile`, a changed or removed `model_providers` entry, or another
  fixed row refuses the whole save, as does a changed endpoint or key of an existing provider. A `model_provider` the
  session switched to a provider the launcher config serves asks on its own
  line, off by default and never answered by `Save all`. The consent names the old and the new target: the old name
  is the launcher config's value while the baseline still records it, and an absent `model_provider` is `openai`; a
  target the launcher config no longer serves, and a target whose entry the session changed, refuse like any other
  change. A model changed in the same
  session joins the switch's part, so neither saves alone. The complete `profiles` table is an exact fixed group, so
  any session change under it refuses the whole save, and removing a `model_provider`, `profile`, a `profiles` entry,
  or the table refuses too. The `profile` selector stays fixed rather than asked: codex 0.180.0 refuses to load any
  config with a top-level `profile` (verified in `core/src/config/mod.rs`, reported in PR #1848's review), so a save
  carrying one could not start a session. A reviewed MCP
  server's `url` and `bearer_token_env_var` are fixed rows. An admitted
  `model_providers.<id>.query_params` is part of its entry's fixed group: the
  session takes it over unchanged, a member that is not `api-version` refuses the unit, and a table the session changed
  or added refuses the whole save at the entry, as any other change to an existing provider does. A new provider — its
  id absent from the baseline and the current launch config — is asked
  as one part holding its `model_providers.<id>` entry, `model_provider` and model; a literal token becomes the
  secret its `env_key` names, and the write-back carries the token's path and the renamed `env_key` path through
  patch and checks. Unreviewed settings are offered as asked lines like other harnesses; other unreviewed
  `approval_policy` values are named and left out; Codex-owned `[projects]`, `[notice]`,
  `tui.model_availability_nux`, `tui.screen_reader_detection_done`, and the whole `[hooks]` table are removed from both baseline and candidate, while the
  managed file keeps its own state. A saved model or review
  model also requires its launch-time `model_provider` and configured provider entry, if any, to remain as the baseline
  recorded them when the save is applied. A provider change in the session refuses the whole save except the switch
  the save asks about and a new provider saved with its model; a provider changed in the launcher config since the
  session leaves that model out.
  A refused literal token still names `env_key` as the manual launcher-config step. A saved model or review model
  also requires the launch-time `profile`, full `profiles` table,
  `model_provider`, and complete `model_providers` table to remain as recorded when the save is applied; any difference
  leaves that model out. The managed file is patched in the per-slug user scope, and no project or group config file is
  written.

### codex hooks

Facts about codex below were read in its source at rust-v0.180.0; the parts marked VM are asserted by `strict-codex-seed`.

- **Scope.** Under the strict switch the hooks are reviewed apart from the config (`transfer.SeparatesHooks`,
  `firstrun/codex_hooks.go`). `codexHooks` (`transfer/codex_hooks.go`) is the `hookDialect`.
- **Sources.** `~/.codex/hooks.json`, strict JSON as codex reads it, then `[hooks]` of `config.toml` without `state`,
  merged per event in codex's own order. A source of an unknown shape is reported and does not stop the other.
  `hooks.json` counts as host setup (`HostFiles`), so a host with nothing else gets the menu. A hook the host turned off
  (`enabled = false` in `state`) is offered and installed as active; the question says so.
- **Target.** One file, the per-slug `codex/hooks.json`, written after the scripts. Hooks never travel in the
  `config.toml` copy, and either import succeeds when the other refuses: a secret in a hook command does not refuse the
  config. An existing `hooks.json` in any config scope is kept and nothing is imported. The question is
  asked before the seed's lock; under it the hosts' files and scripts are read again and must match the review
  (`HookReview.Fingerprint`).
- **Differences in the review.** `prompt` and `agent` never run in codex and an unknown event is ignored, so both are left
  out. `onFailure` is admitted and shown when it blocks; codex drops such a handler with `async` or on `SessionEnd`,
  `PreModelRequest` and `PostModelRequest`, so the review does too. A timeout that is not a whole number would fail codex's
  whole file. `${NAME}` in a command is the shell's: no placeholder resolution applies to `hooks.json`. An expansion with an operand
  (`${NAME:-text}`) is left out, since it can carry a literal secret. A script named by its
  absolute host path is called from `$HOME` in the copy (`hookcheck.Agent.FromHome`), and the offer shows that form.
- **Credentials.** A handler whose command, matcher, status message, or script holds a value of `transfer.CodexCredentials` is
  left out unshown: the [screened values](#screened-values), the classified credentials of `config.toml`, and the literal values of at least eight characters that
  `secretshape.SearchedValues` finds in the rest of it (secret-named keys and lists, env and header tables, the values of
  secret-named flags and headers in argument lists, URL passwords, secret query values and the user name of a web URL without a password; a header value
  also without its scheme word). A flag's value or an assignment that is a bare upper-case word names a variable and is
  not searched. The config is read again under the lock, where every decoded string and key of the new `hooks.json` and
  the chosen scripts are judged. Matching is literal, so another encoding of a value passes. `auth.json` is not read; only
  the shape rules cover its tokens.
- **Trust.** codex runs a hook only once the user trusts its definition, and keeps that in `[hooks.state]` of the VM's
  `config.toml`, keyed by the file, event and position. The import neither copies nor writes it: codex's review is the second
  consent, given where the hook runs. It survives a restart with the home volume (VM). The hash codex trusts covers the
  definition, not a called script's content.
- **After a session.** Nothing is written back; a change of hooks or their trust alone is not reported.

## User-authorized paths

The strict boundary refuses a path no reviewed policy authorizes. That is the right default, but a user who
knows a path holds configuration should be able to authorize it themselves and take responsibility, rather
than wait for a policy revision. This is the one deliberate relaxation of pure strictness; every other rule
in this contract still applies to what it authorizes.

- **Scope.** A user authorizes a path per harness, in the generic-user and per-slug-user config scopes only.
  The project layer (`$PROJ/.agents-sandbox`) is ignored and reported as shadowed: the declaration is a
  trusted user-layer fact, never committed, and never through the project trust gate. No cross-harness
  pattern ships now; a manual cross-harness extension is a later, optional addition, and the interactive
  surface never writes one.
- **What it authorizes.** Unknown paths only. It is available for any harness, including one with no
  reviewed policies, and is orthogonal to the automatic strict transfer: it is the user's own
  authorization, not automatic support. It never overrides a path a reviewed policy marks as
  credential-bearing or excluded, and never overrides the shape rules below. User authorization decides
  whether a path may transfer, never how: the one strict decoder, duplicate/ambiguity refusal, ordering
  preservation, structural credential identity, and collision preflight all still apply to content the user
  has authorized.
- **Path form.** The user writes the exact decoded key path, dot-separated and case-sensitive, each key a
  run of letters, digits, `_` and `-`; a final `.**` also covers everything below that path. An exact
  pattern covers a scalar only, so consent given for a value never admits the list or object it becomes
  before the seed's locked re-walk; a container needs the `.**` form, which the offer proposes. There are no
  wildcards and no normalization, so a pattern never reaches a sibling it does not spell (`mcp.srv.**`
  does not reach `mcp.srv-other`), and a key no pattern can spell (one holding `.` or `/`) is reported as
  undeclarable. A pattern names at least one key, so a user cannot authorize the whole document. A tier
  key of the wrong shape (`learn` or `learn.safe-key-patterns` not a mapping, the harness entry not a list
  of strings) authorizes nothing in its scope and is reported by key, never by value; saving an accepted
  offer into such a file is refused and leaves it unchanged. A key left empty (YAML null) reads as absent.
- **Shape rules first.** A recognizable credential is refused even under a user-authorized path: a
  secret-shaped key, a credential header, URL userinfo or a query secret, `user:pass@host` without a scheme
  (the host a dotted domain with a letters-only TLD, an IPv4 address, or `localhost`, each with an optional
  port, or a single label with a port; a bare single label and an IPv6 host are not matched, so a digest or
  a package version reads as no host), a `NAME=value` env or `-e` argument, a credential flag, a literal
  `user:pass` to curl's `-u`/`--user`/`-U`/`--proxy-user` (curl named in the same command string or
  argument list: a separate `command: curl` field is not read with its `args`), a vendor-prefixed token
  (`sk-`/`sk_live_`, `ghp_`/`github_pat_`, `xox?-`, `AKIA`/`ASIA`, `glpat-`, `AIza`, `xai-`, `hf_`, `gsk_`,
  `npm_`, `pypi-`), a JWT, or a PEM private key.
  The user can therefore authorize only a value that already defeated every shape rule; the residual class
  is opaque, shape-free secrets. The curl rule reads a command as a POSIX shell reads an ordinary script
  (quotes, escapes, continuations, `$(…)` and backticks, comments, redirections, `sh -c "…"`), following commands nested
  up to four levels deep. It catches a credential written plainly, not shell written to hide one: a value
  split by a redirection, computed (`$(echo … | base64 -d)`), or nested
  deeper is out of scope, since no text rule follows every expansion. A password counts as a reference only when it is one whole expansion or placeholder with no
  literal operand (`${PASS:-s3cret}` is refused) and nothing glued to it by a quote or escape
  (`$KEY"x"`, `$KEY""x`, `$KEY\x` are refused). This mitigation bounds the regression to strictly less than the pre-#820
  behavior.
- **Structural proofs are not global.** A reference/placeholder, a filesystem path, a typed scalar, an empty
  string, a boolean, or null clears nothing on its own; a leaf is accepted only where a reviewed policy or a
  user pattern authorizes its path.
- **Paths, not values.** Authorization admits a path; a wrong type or reference form at a reviewed path refuses and is
  not declarable, nor is a container one of whose members would still refuse once the container is authorized. A
  reviewed vocabulary's off-list plain string is an unreviewed path authorized like any other, asked at every import
  (`askAlways`), withheld from the line, and never auto-taken by a saved pattern or `Save all`. The import summary runs
  on the host seed only. On the write-back the authorized path is held at its managed value, so the agent cannot use the
  tier to change what the user provisioned.
- **Provenance is marked.** An entry accepted by user authorization rather than a reviewed policy is marked
  as such in diagnostics, beside the reason for the refusal it overrides (for example "token pattern,
  user-approved"). The marker is launcher-generated, never from candidate content.
- **Residual risk.** A user may authorize a path whose value is an opaque credential; that is a deliberate,
  user-owned weakening, gated by the shape rules above and recorded as user-approved.

## One candidate snapshot and one structural interpretation

Candidate bytes are read once under the read-back cap. Classification, endpoint attribution, policy
authorization, transformation, and the final output all refer to that immutable snapshot. The baseline
manifest detects changes; it is not evidence that the later candidate has already been authorized.
Sandbox-home reads retain the containment, regular-file, non-blocking, and bounded-read requirements in
[home read-back](home-read-back.md#reading-an-agent-controlled-home).

Duplicate mapping keys are rejected before reduction to a map loses an occurrence. Escaped duplicate
spellings count as duplicates. Relevant normalization collisions are checked separately; normalization
never silently combines identities. Additional documents, trailing input, unsupported native scalars,
and parser ambiguities cannot be ignored. Nesting/node and expansion work is bounded as well as input size;
unsupported aliases, tags, or syntax are refused rather than guessed.

The transfer decoder stays within the common [config-decoding boundary](../../configuration/config-file-decoding.md).
It may require a stricter, explicit API than ordinary config loading; no independently maintained
secret-scanning grammar may override parser interpretation. Unsupported syntax or formats remain refused.
The supported syntax set is documented and tested rather than presented as all JSON5/YAML/TOML by default.

Output is serialized from the authorized structure, not copied from the original text. Non-semantic
comments are omitted. No semantic setting is dropped to make a candidate pass; the one exception is the fixed list of
[codex's own state](#codex-configtoml). Decoding the serialized
output preserves the supported structure, scalar semantics, and ordered permission rules, except at
explicitly authorized credential locations. Serialization failure refuses the candidate.
Order preservation includes object/mapping members wherever a harness uses their order, not only arrays.
A duplicate-aware decoder that then loses meaningful member order is insufficient. Preserve that order
through the transfer document and serializer, or refuse a shape whose semantics cannot be preserved.

## Credential transformation and identity

A credential is never sent to a plaintext `http://` endpoint. The exception is a loopback host or the
sandbox's host gateway, for a local model server. A literal key for an `https` endpoint on the host gateway
is not migrated: the recorded spike shows that route delivers the placeholder unsubstituted, so the key
could never authenticate there. A user-declared reference stays the user's choice.

The runtime intercepts only port 443, so it substitutes no secret for an `https` endpoint on another port. The
opencode2 and codex policies refuse a provider key, a codex provider token, `env_key` or MCP `bearer_token_env_var`,
or an MCP credential header whose endpoint names such a port as `credential-endpoint-port`: a literal is not stored, and
an undeclared reference gets no secret offer. A declared reference stays the user's choice here too, and an MCP server can still be left out
as a whole. `:443` and no port are the same endpoint. A local host is exempt, since port 443 would not help there. The
write-back refuses a new or changed literal credential on such a port as the seed does, and exempts only a credential
unchanged from the baseline, so a literal the user keeps in the managed config must not block saving an unrelated
change. The Claude Code policy is stricter: `claudeEndpointHostOf` admits no explicit port at all, `:443` included, so
`claudeCredentialDecision` refuses a key or token whose base URL names any port as `credential-unclassified` in both
seed and write-back, with no local-host or unchanged-baseline exemption.

A classified credential carries its exact source location and endpoint association in memory.
Transformation changes only authorized credential locations. Equal text in another setting is not a
reason to replace it. A native-indirection rewrite that conflicts with a sibling setting is refused.
Known raw credential values remaining anywhere in output, including keys, cause refusal rather than
document-wide replacement. If such a value also equals an unrelated required setting literal, the
write-back refuses and names the colliding setting's file and key path, whether the match is a value or
a member name, and the credential's source file and key path, never the value. The strict host seed
instead asks once per colliding value in its import summary (see Import summary) and copies only the
exact occurrences the user approved as plain text; non-interactive runs and write-back ask nothing and
refuse as before. Values shorter than 8 characters are compared whole, not as substrings. A credential
whose literal equals its provider's name is the exception: its own location is transformed as usual,
the value stays in clear text wherever else it occurs, and the seed notes the provider. The write-back
shares this collision check by construction, so it likewise accepts that literal equal to its provider's
name; every other remaining credential value refuses it as before. Renewing login stores remain excluded.

An env-var name or generated placeholder is an output binding, not a credential identity. Different
credential values cannot share that binding. Source ids collapsed by normalization cannot silently
merge values or host scopes. Equality of values alone does not grant permission to union destinations:
reuse requires explicit, independently established compatible identity and scope. Otherwise the transfer
is refused with a non-value-bearing conflict reason.
Host names in same-name credential claims compare case-insensitively; a case-only host difference is not
a conflict.

An existing declaration is reused only when its value binding, placeholder, host/header scope, effective
precedence, and harness reference semantics are compatible. A declaration that differs only in substituting into more
header fields (none means all) is reused and left as written; so is one limited to every
[provider key header](#provider-key-headers) when the proposal names none and its provider's key takes that list. A broader host scope, a different value,
an unresolved/shadowed declaration, or ambiguous duplicate names is a conflict, not permission to
overwrite, widen, or select a first/last credential. New declarations never set a dangerous-any-host flag. Host import
and learn refuse a new per-slug binding when either project `env.secret.yaml` or legacy `env.secret` declares its
name, even when a user scope declares the same name. Import checks both files on strict and heuristic paths, including
when the project layer is withheld; a project secret file that cannot be checked refuses the binding. Learn also
refuses a managed config that references a project-declared name.

Credential values stay in memory and the secret writer; they do not enter findings, logs, or persisted
dependency records. Dependency metadata identifies structural bindings, not raw values or persistent
value-derived fingerprints.

## Applying dependent writes

Authorization happens before candidate-related writes. On acceptance, required new secret declarations
are written before the managed config. A config is installed only when all references introduced by the
transfer have compatible declarations actually available, not merely proposed. Existing native references
also need an explicit context policy; recognizing reference syntax is insufficient.

Review mode preserves per-finding consent: refusing a required secret does not silently accept it through
the config. The dependent config is skipped with a safe explanation unless a compatible existing
declaration independently satisfies the dependency. Remembered declines, shadowing, and dependency
failures have the same effect. `Save all` changes prompting only and bypasses no safety condition.

Preflight checks all candidate/dependency conflicts before its first write. The availability check and
installation must not race with another cooperating transfer writing the same per-slug bindings; lock
scope follows the shared repo-slug destination, not only the checkout or agent. Locks are not held across
interactive prompts. Preflight is revalidated under the write lock; all participating automatic secret
mutation paths must honor the same coordination. Arbitrary external edits are not a transactional guarantee.
The slug lock cannot serialize a per-slug `env.secret.yaml` that is a symlink, resolving or dangling, since
another repository's may point at the same target, so strict import refuses a unit that would write secrets
through one. Heuristic import and learn's applier write through a resolving link and replace a dangling one with a regular file. Strict import also
refuses the unit while any scope's `env.secret.yaml` is invalid YAML: a session refuses to start on it, and which
declaration wins is unknown until it is fixed.

There is **no claim of crash-atomic multi-file installation**. The host seed refuses the unit when any
managed unit member already exists under the lock (it appeared while the offer was open), whether or not
the unit would write it, so it never overwrites a file it did not write nor installs beside one the
harness would merge. The accepted patterns are the install's last write, saved only for a unit with a
copy to install, so consent is recorded exactly when the copy goes ahead. If a secret, config, or pattern
write then fails, the seed removes the copies it wrote and restores the secret file to the bytes and mode it held before the seed's first write, or removes
it when there was none, so a failed seed leaves no declaration that would hide the first-run menu. It does so only while the secret
file holds what the seed last wrote and every seed write read the file as the seed had left it; otherwise the file, or its
removal, is left as it is and reported for reconciliation; a removed file is reported as removed and not restored.
A secret file the rollback leaves in place is reported with the names of the secrets the seed wrote, never their values,
since those stay declared and are bound to sessions until removed. A copy that no longer holds the bytes the seed wrote is kept and reported. A copy
the rollback cannot remove is reported for removal; a secret file it cannot restore is reported apart, to
restore or reconcile, never for removal, since it may hold the user's own declarations. Declarations the user wrote are never deleted. No config is intentionally installed after a dependency
failure. Per-file installed-but-not-durable errors retain their meaning from the
[atomic-write contract](../../state/state-model.md#installed-write-marker); do not report an already
installed file as untouched or destructively roll it back.

The primary agent directory displaces the legacy namespace of every checkout by existing. A seed that found it
absent under the lock and copied nothing into it removes it and the empty directories below it, with `rmdir` only,
so whatever another writer added keeps them. A failed install therefore copies no instructions into an absent
directory and reports how many it withheld; into an existing one it copies them as usual.

Writing the secret before the config assumes the binding is new. A previously managed config can already
carry a placeholder for the same env-var name whose secret entry is absent or was removed; adding the
secret then changes that existing placeholder's behavior even though the config write never ran. Treat that
case as a binding conflict and refuse unless the existing declaration and the new one are independently
compatible. A leftover secret after a failed config install must not silently re-activate a placeholder in
an older managed snippet.

## Refusal, existing state, and diagnostics

A validation refusal writes neither a replacement nor an empty marker for that candidate, changes no
source file, and leaves its existing managed snippet unchanged. Refusal is distinct from intentional
removal: do not feed a missing/empty replacement into reconciliation, where omitted previously owned
keys have removal semantics. A stricter implementation does not retroactively certify existing managed
configs; auditing/remediation of those is explicit and must not silently delete user settings.

Diagnostics distinguish unsupported content, identified credentials, invalid syntax, and binding
conflicts. They use stable reasons and the setting's path, not raw values or parser excerpts. A credential
collision refused without approval names both the colliding setting's file and key path, saying whether the match is a
value or a member name, and the credential's source file and key path; only the interactive question shows the value. A
key segment the policy
does not name statically is shown only when the policy shows it or it is a plain name (`transfer.PrintableName`), it
holds no run that reads as a token, and it holds no value of the unit that may be a credential, including one in a
removed or set-aside setting; any other renders as `<key N>`. Every refusal names a next step, with the agent's
user-config directory as the launcher reads it. Name the offending entry by its config-relative
path with control characters escaped; do not drop the location or dump its contents, since an unidentifiable
refusal is unusable. Report a primary refusal and a bounded list of any additional distinct refused paths.
Unsupported content is not falsely described as a confirmed credential. Non-interactive and preview
runs perform no proposal writes. Runtime expiry or a stopped VM does not require a live harness for
home read-back; missing/replaced home state retains the existing replay refusal behavior.

A refusal states its consequence and next step, per source. For the host seed: no part of the config unit was imported;
name otherwise eligible sibling files that were withheld, without claiming to understand unknown contents or that
the harness cannot have another configuration source. Show the manual-configuration path; mention an
explicit retry only once the follow-up retry surface exists.
For write-back: no new managed version is installed, and this action does not change the home file.
Do not promise that version keeps working: the next start can reapply older launcher-owned values from
an existing managed snippet. The rejected changes are not made portable or reset-recoverable; an older
managed version may still be restored or used by other clones. A refusal never recommends raw host
provisioning or manual copying as if it were a checked import. The unit refuses as a whole, so a refusal of one
member drops the same session's changes in the other members: the refusal message names those dropped changes
beside the refusing member's own refusal, and says they are not saved.

The managed config remains ordinary placeholder-bearing configuration and new secret files remain
private. Existing file-mode and scope/trust rules are not relaxed by transfer authorization.

## Support and compatibility acceptance

The strict boundary has reviewed policies for opencode2, claude-code, and codex. With
`experimental.strict-config-transfer` on, those three seed and write back through their policy; every other harness
that declares read-back or seed config paths (hermes, kimi-code, oh-my-pi, pi, among others) keeps the heuristic
transfer, which the strict boundary does not replace for them. Before the strict path replaces the heuristic for a
harness, that harness either gets policies for at least its provider entry and credential form, or its loss of
automatic transfer is an explicit, documented release decision. Once the strict path is the default, the heuristic
remains the path for no harness.

**Scope.** Policies for further harnesses are added one harness at a time. Until a harness has
policies, a user can still transfer a specific path by authorizing it themselves
(see [User-authorized paths](#user-authorized-paths)) — a user-owned escape hatch, not automatic support. The
no-weaker-fallback rule applies when the strict path becomes the default: the loss of automatic transfer
for the remaining harnesses is a breaking default-behavior change called out in the changelog and release
notes.

Support for a policy is granted by reviewed evidence, not by a version number. The repository provider journey and
both documented permission examples are inputs to the assessment, not an automatic grant for arbitrary values at
similar paths. Finite enum support does not authorize arbitrary resource patterns or dynamic keys. Endpoint-path and
identifier domains need concrete reviewed rules before they can be enabled; until then those candidates are refused.

The old accepted set is retained only where explicit policies justify it. Compatibility evidence
separates unit fixtures, documentation examples, and host-validated complete setups. Necessary refusals are documented. A meaningful supported whole config must work through seed, apply, provisioning, a provider
request, and subsequent starts; passing leaf tests alone is not feature acceptance.

## Keeping support current and retrying an import

Support ships with agents-sandbox as reviewed policy revisions, identified separately from the input-file
digest. Each revision records its harness/schema context, evidence version/source, and positive and
negative fixtures. Optional schema snapshots are pinned to immutable upstream revisions with provenance;
configuration cannot select or download another schema at run time.

On a harness/schema update, compare it with the recorded support: distinguish new fields, changed value
domains, removals, and changed semantics at existing paths. Only reviewed policy changes widen support;
merging a schema snapshot alone does not. A newer harness release does not automatically authorize new
contents, nor is the version number alone a reason to reject a config using a still-established supported
schema context. An unestablished interpretation is refused. No schema-change bot is required for the
initial fix; the release/update checklist owns this review, and automation may prepare reviewable diffs.

A rejected host import has a documented explicit retry path even when its source bytes are unchanged,
including after a policy update or after independent files/instructions created a managed layer. A prior
rejection is not successful import, and is distinct from a user decline. A new applicable policy revision
must not leave it permanently suppressed by the source hash/managed-layer predicate. Ordinary launches
must not repeatedly nag or silently retry writes; keep retry explicit and preserve unrelated decisions.
Determine the minimal existing or additional retry surface before feature enablement rather than
recommending `config learn` as a host-import command when it only replays sandbox analysis.

`run --setup` opens the [setup menu explicitly](../onboarding.md#first-run-flow). Choosing **Learn from my host
setup** checks the host files against the current policy even when a prior refusal recorded the same source hash.
The seed does not overwrite existing config, and a launcher update does not trigger a retry. The user-authorized
tier can also re-walk the same candidate at the point of refusal when the user authorizes the refused path.

## Parsers and policy maintenance

**JSON family:** `github.com/tailscale/hujson` strips comments and trailing commas (`Standardize` blank-fills them, so
offsets stay those of the input), then stdlib `encoding/json/jsontext` reads the standardized bytes as tokens, refuses
duplicate member names including escaped spellings, and yields offsets and JSON Pointers. The ordered tree is built from
those tokens, with names and strings decoded once: hujson only strips comments, so there is one interpretation of the
document. A `//` comment ending the file without a newline is a hujson error; the transfer appends a newline first.
Output is serialized from the checked tree, without comments. A hand-written comment lexer (a second grammar) and
strict JSON (it refuses every commented `opencode.jsonc`) were rejected.

**YAML:** `go.yaml.in/yaml/v4`'s `Node` API keeps order, positions, anchors, and aliases but reports no duplicate keys
and ignores a second document, so the walker refuses duplicate keys (compared on the decoded string), anchors and
aliases, tags, and any document after the first. A mapping key must be a scalar resolving to `!!str`.

**TOML:** `github.com/pelletier/go-toml/v2` decodes into a map, refusing duplicate keys in every spelling; the tree is
built from the map with members sorted by key, since TOML tables carry no order. Dates, times, `inf`, and `nan` refuse.
A node's offset is its position in the walk, not a byte offset: it keeps two refusals apart and locates nothing.

**Maintenance** for a harness version bump or a catalogue refresh (`internal/modelsdev` holds only provider ids, model
ids, families, and each provider's `api` host and `npm` value, with the fetch time and source digest; nothing fetches it
at run time):

1. Read the upstream changelog for new, changed, or removed config fields and validation.
2. Re-run the policy tests' probe cases against the new binary in a network-less container with a fresh home per case
   (`opencode debug config`, `debug agents`) and compare the grammar, per-field drop, and action-set results.
3. Update the reviewed version only after 1–2; a new field or action stays refused until a row is reviewed, and a
   schema or catalogue update alone authorizes no new path. Agents whose latest release is ahead are tracked in the
   `[Tracker] Strict transfer re-review` issue maintained by the nightly `reviewed-releases` job.
4. hujson is untagged, so `go get -u ./...` can move it to a newer pseudo-version: re-run the grammar cases before a bump.
5. A refresh that adds a provider without an API URL fails `TestEveryHostlessProviderIsClassified` until
   `internal/modelsdev/default_hosts.go` classifies it: into `sdkDefaultHosts` only after reading the default base URL
   from its SDK package (record the version), else into `providersWithoutDefaultHost`. A harness bump re-reads the
   default base URL of every `sdkDefaultHosts` provider from what the harness calls: v2.7.0 maps the `@ai-sdk/*`
   packages to its own `packages/ai` providers, and installs an unmapped one (perplexity) from npm at run time.

## Adjacent surfaces

- Explicit raw host provisioning and user-invoked file copy (`sandbox cp`, when available) are separate
  trust decisions, not sanitizer fallbacks or evidence of checked config transfer. The transfer makes no
  claim to sanitize arbitrary manual copying, mounted workspace files, or instruction/Markdown seeding.
- Host environment defaults are a separate producer. They authorize no general env-table exception;
  tests isolate them rather than read host identity or locale.
- Runtime-home resolution in real read-back tests must name the same private microsandbox home as
  volume creation. Unknown runtime observations do not prove absence of configuration or credentials.
- VM lifetime bounds and future snapshot/fork features do not change this boundary. Home persistence
  is not export or reset recovery; reusable snapshots are not automatically credential-safe baselines.
