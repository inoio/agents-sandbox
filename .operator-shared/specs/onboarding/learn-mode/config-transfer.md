---
description: "Target contract for strict automatic agent-config transfer: whole-candidate authorization, user-authorized paths, snapshot-bound credential transformation, collision refusal, effective secret dependencies, safe diagnostics, and unchanged existing configuration on refusal."
read_if: Changing SanitizeConfig, SeedFromHost, ManagedConfigFindings, credential classification/identity, generated placeholders, or their apply/provisioning dependencies; defining harness/key-path policies or the user-authorized path tier; or diagnosing a rejected import, orphan placeholder, or setting changed by secret substitution.
---

# Automatic config transfer

## Status and scope

This is the **target contract for #849**; Slice C is being implemented and the boundary is not complete.
The current heuristic sanitizer, text substitution, and independently applied findings do not satisfy it.
The [decision](https://github.com/inoio/agents-sandbox/issues/849#issuecomment-7224012185) selects the original
structural proposal A; the [adversarial review](https://github.com/inoio/agents-sandbox/issues/849#issuecomment-7230222580)
adds transfer-wide identity and dependency requirements.

The contract covers the first-run host seed and the after-run managed-config write-back, including
`config learn`. Both use the same authorization and transformation boundary. A candidate is one complete
agent config file; files the harness itself merges are one transfer unit, and a refused member refuses the
unit. Three sets bound the seed: the **probe set** is the harness merger's `ConfigFileNames()` (six names); the
**unit** is the intersection with the files the harness merges (`config.json`, `opencode.json`,
`opencode.jsonc`); the **seed set** is the unit minus `config.json`. Probe-set names outside the unit
(`opencode.json5`, `opencode.yaml`, `opencode.yml`) each get a per-file `unsupported-file` report without
refusing the unit. A merged member the launcher cannot install (opencode2's `config.json`) is parsed and
inspected, never seeded; the user tier and the declare offer do not apply to it, and it produces no installed
content. A member holding a fixed-group path (one the write-back comparison holds) refuses the whole unit
(`unit-member-fixed`, not `unsupported-file`); a benign member with no such content is reported as not seeded
while the seedable members install. That is an explicit exception to unit completeness, not a claim of it.
Rejection of a candidate does not prevent independent, valid candidates from being considered.
The target remains full transfer of supported semantic configuration (subject to the inspect-only member
exception above), with authorized credential transformations and non-semantic comment removal. There is no
silent provider-only projection.

Learn mode is default-off (`experimental.learn-mode` / `AGENTS_SANDBOX_EXPERIMENTAL_LEARN_MODE`, the #947
gate), and this boundary gates the 0.9.0-beta.1, not the gated 0.8.0 release. Nothing here is user-reachable
until the gate is flipped. Release sequencing and implementation order live with the #849 work; this
contract states what must stay true of the boundary.

The remaining Slice A safety tests — the deny-literal case, the #897 spelling port, the credential-identity
family, the cooperating-writer concurrency case, `atomicwrite.ErrInstalled`, and the enum-looking `apiKey` G2
fixture — land with this work (the plan's new Task 0); the numeric `apiKey` G2 fixture already exists. The
dependent-write and credential claims below are backed by these tests.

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

**Live now.** Two write-back duties apply in #849, independent of the deferred confirmation below. A new
provider entry, a new `apiKey`, or a new model target (a literal or a reference, keyed or keyless) needs the
individual D8 consent in the opencode2 policy, because a provider or model change can redirect data to a
provider the user never configured. The policy's write-back integrity group (G4) stays fixed against the
launcher-provisioned merged effect, keyed and keyless alike; a changed, added, removed, or reordered held
group refuses. `Save all` grants neither.

**Deferred to a follow-up issue (not part of #849's closure).** The one per-candidate confirmation is the
agreed target, tracked separately, and carries no diagnostic, changelog, or release-note obligation now.
Once it lands, `Save all` will stop keeping accept-all semantics for changes inside the authorized policy. A
write-back confirmation will summarize the candidate's changes using fixed paths, policy-authorized
non-secret literals, and indexed/redacted dynamic segments, and cover the per-slug effect on other clones; an
existing per-finding review will satisfy it. Under `Save all`, a sensitive candidate will still ask once, with
skip as the default, and unchanged ordinary settings will not cause per-leaf prompts. If a safe comparison
cannot be shown, the confirmation will say so rather than render raw contents.

The integrity/persistence threat of an agent-widened setting inside the authorized policy remains a **known
residual**, not something #849 claims to close. #849's core still applies: structural authorization refuses
unsupported content (an arbitrary new MCP command or prompt is refused, not confirmed), and no credential
crosses.

A confirmation, when it lands, occurs only after structural authorization and never overrides a refusal or
a missing secret dependency. A new arbitrary MCP command or prompt is not authorized by accepting a
confirmation. Host seed has no additional write-back-integrity confirmation beyond the first-run choice, but
obeys the same structural and secrecy checks.

## Authorization

**Every transferred entry is authorized by an explicit contextual policy or the whole candidate is refused.**
The one exception is a path the user has authorized themselves
(see [User-authorized paths](#user-authorized-paths)); user authorization does not bypass any other rule here.
Entries include mapping keys, container structure, and empty containers, not only non-empty string leaves.
Unknown paths, unsupported value types/forms, ambiguous syntax, and unestablished policy domains refuse.
A boolean, null, number, path, URL, short lowercase word, familiar key suffix, or reference-like prefix
does not bypass that decision.

**References are an explicit lexer, not a value shape.** The transfer scans every decoded string value and
every member name for an occurrence of `${…}`, `{env:…}`, or `{file:…}`, and for an unterminated opener of
any of them — not only a value that is wholly a reference. Any such occurrence refuses
(`unauthorized-reference`) unless the reviewed row for that path and form authorizes it, because the harness
can expand a reference inside an ordinary string. A leading-`!` command reference and a bare
environment-variable identifier (a provider's `env_key` value, kimi's `api_key_env`) are **not** references:
such a value is an ordinary string leaf, transferable only where a policy authorizes its key path. The one
place a bare name could be meaningful is a harness whose reviewed policy declares a native indirection,
where it would be an authorized transform *output* matched against the declaration the transfer writes — not
a general exemption; no #849 harness declares one, so that clause is a contract for a future policy, not a
capability of this boundary. The launcher-generated placeholder (`${ENVVAR}` in managed config,
microsandbox's default `$MSB_<NAME>` guest value) is a declaration binding, never a user reference.
Recognising a reference form authorizes nothing on its own:
the declaration it names must exist and be compatible. The user-authorized tier never admits a reference: a
pattern authorizes a path, not a reference form.

A permitting rule states:

- the explicit harness/schema context and structural path, including any dynamic-key restrictions;
- accepted types and value domains, with supported reference/template semantics where applicable;
- the allowed transformation, its security rationale and limitations;
- positive whole-config evidence and adversarial boundary cases.

A filename shared by harness versions cannot select the policy. Unsupported harnesses and schema forms
have no weaker heuristic fallback. A `$schema` supplied by the candidate is not a trusted policy selector
and causes no network fetch. Existing shape detection may add refusals, never authorize content.
`unsupported-format` stops a candidate before the walk. `harness-unsupported` does not: it is a per-run
report that automatic transfer is unavailable, and the tier-only walk still runs so a user-authorized path
can transfer.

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
  reviewed policies, and is orthogonal to the automatic opencode2-only transfer: it is the user's own
  authorization, not automatic support. It never overrides a path a reviewed policy marks as
  credential-bearing or excluded, and never overrides the shape rules. User authorization decides
  whether a path may transfer, never how: the one strict decoder, duplicate/ambiguity refusal, ordering
  preservation, structural credential identity, and collision preflight all still apply to content the user
  has authorized.
- **Path form.** The user writes a structural path pattern over the normalized key path (segments split on
  separators and camelCase): a literal segment, `*` (one segment), or `**` (any depth). A pattern with no
  literal segment (`**`, `*`, `**.*`) is rejected, so a user cannot authorize the whole document.
- **Shape rules first.** A recognizable credential is refused even under a user-authorized path: a
  secret-shaped key, a credential header, URL userinfo or a query secret, a `NAME=value` env or `-e`
  argument, a credential flag, a vendor-prefixed token (`sk-`/`sk_live_`, `ghp_`/`github_pat_`, `xox?-`,
  `AKIA`/`ASIA`, `glpat-`, `AIza`, `xai-`, `hf_`, `gsk_`, `npm_`, `pypi-`), a JWT, or a PEM private key.
  The user can therefore authorize only a value that already defeated every shape rule; the residual class
  is opaque, shape-free secrets. This mitigation bounds the regression to strictly less than the pre-#820
  behavior.
- **Structural proofs are not global.** A reference/placeholder, a filesystem path, a typed scalar, an empty
  string, a boolean, or null clears nothing on its own; a leaf is accepted only where a reviewed policy or a
  user pattern authorizes its path.
- **Paths, not values.** Authorization admits a path; it never admits an off-list value at a reviewed path,
  and a value-outside-domain refusal is not declarable. The interactive declare offer runs on the host seed
  only, and never on an inspect-only unit member. On the write-back the authorized path is held at its managed
  value, so the agent cannot use the tier to change what the user provisioned.
- **Provenance is marked.** An entry accepted by user authorization rather than a reviewed policy is marked
  by a successful-transfer diagnostic line, `user-approved path <location>`, one per admitted location. Only
  an overridden `unsupported-path` refusal can be admitted that way; the marker never accompanies
  `excluded-path` or any `credential-*` reason, because no user pattern overrides those. The marker appears in
  both seed and write-back diagnostics, is launcher-generated, and never comes from candidate content.
- **Residual risk.** A user may authorize a path whose value is an opaque credential; that is a deliberate,
  user-owned weakening, gated by the shape rules above and recorded as user-approved.

## One candidate snapshot and one structural interpretation

Candidate bytes are read once under the read-back cap and then subjected to exactly two bounded
normalizations — one leading UTF-8 BOM is stripped and one trailing newline is appended — with offsets
adjusted back to the original bytes. Classification, endpoint attribution, policy authorization,
transformation, and the final output all refer to that immutable snapshot. The baseline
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
comments are omitted. No semantic setting is dropped to make a candidate pass. Decoding the serialized
output preserves the supported structure, scalar semantics, and ordered permission rules, except at
explicitly authorized credential locations. Serialization failure refuses the candidate.
Order preservation includes object/mapping members wherever a harness uses their order, not only arrays.
A duplicate-aware decoder that then loses meaningful member order is insufficient. Preserve that order
through the transfer document and serializer, or refuse a shape whose semantics cannot be preserved.

## Credential transformation and identity

A credential is never sent to a plaintext `http://` endpoint. The exception is a loopback host or the
sandbox's host gateway, for a local model server.

A classified credential carries its exact source location and endpoint association in memory.
Transformation changes only authorized credential locations. Equal text in another setting is not a
reason to replace it. A native-indirection rewrite that conflicts with a sibling setting is refused.
Every emitted member key is compared with every classified credential value available to the caller — the
candidate's own and the read-back's static set across files — so a credential classified from another source
file also refuses as a key; a match refuses value-free (`credential-unclassified`) rather than replacing
anything. The transfer request carries that all-credentials set for the comparison. Known raw credential
values remaining anywhere else in output cause refusal rather than document-wide replacement. If such a value
also equals an unrelated required setting literal, refusal is preferable to changing that setting. Renewing
login stores remain excluded.

An env-var name or generated placeholder is an output binding, not a credential identity. Different
credential values cannot share that binding. Source ids collapsed by normalization cannot silently
merge values or host scopes. Equality of values alone does not grant permission to union destinations:
reuse requires explicit, independently established compatible identity and scope. Otherwise the transfer
is refused with a non-value-bearing conflict reason.

An existing declaration is reused only when its value binding, placeholder, host/header scope, effective
precedence, and harness reference semantics are compatible. A broader existing scope, a different value,
an unresolved/shadowed declaration, or ambiguous duplicate names is a conflict, not permission to
overwrite, widen, or select a first/last credential. New declarations never set a dangerous-any-host flag.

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

There is **no claim of crash-atomic multi-file installation**. If a new secret write succeeds and config
installation fails, the new secret may remain and the failure is reported; existing user declarations
are never automatically rolled back or deleted. No config is intentionally installed after a dependency
failure. Per-file installed-but-not-durable errors retain their meaning from the
[atomic-write contract](../../state/state-model.md#installed-write-marker); do not report an already
installed file as untouched or destructively roll it back.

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
conflicts. They use stable reasons and fixed policy paths, not raw values, untrusted key/file segments, or
parser excerpts. A location renders as the file, the static policy prefix, then `<key N>` for every segment
no policy names statically, numbered per document in document order; control characters never reach the
output. The interactive declare offer carries the decoded path and is how the user identifies a dynamic
entry. Rendering every unnamed segment as `<key N>` is a known limitation: with two sibling entries the user
must infer which one to fix, and the refusal text's manual-configuration next step is the remedy.
Unsupported content is not falsely described as a confirmed credential. Non-interactive and preview
runs perform no proposal writes. Runtime expiry or a stopped VM does not require a live harness for
home read-back; missing/replaced home state retains the existing replay refusal behavior.

Reason precedence is fixed, and an offer to authorize a path appears only when every refusal is
`unsupported-path`. Syntax, limit, and ambiguity reasons outrank credential and dependency reasons, which
outrank `writeback-changed` and the two baseline conditions, then `value-outside-domain`, `unsupported-path`,
`unit-member-fixed`, and `unsupported-file`. `unsupported-format` stops a candidate before the walk;
`harness-unsupported` is a per-run report, so the tier-only walk still runs.

The write-back adds two session-level reasons. `baseline-missing` means the run-start managed config was
not recorded; `baseline-unrecordable` means it held a credential that could not be replaced by a secret
placeholder. Both are write-back-only, sit in the same precedence tier as `writeback-changed`, carry no
location or byte offset, and are rendered once per agent rather than per config file. `baseline-missing`
says the launch baseline was not recorded, no new managed version is installed, and the agent must be
started again with learn mode to record one. `baseline-unrecordable` says the launch content held a
credential that could not be replaced by a secret placeholder, no new managed version is installed, and the
value must move into `env.secret.yaml` before a re-run can record a baseline.

A refusal states its consequence and next step, per source. For the host seed: the file was not imported;
report which reviewed portions were withheld, without claiming to understand unknown contents or that
the harness cannot have another configuration source. Show the manual-configuration path; mention an
explicit retry only once the follow-up retry surface exists.
For write-back: no new managed version is installed, and this action does not change the home file.
Do not promise that version keeps working: the next start can reapply older launcher-owned values from
an existing managed snippet. The rejected changes are not made portable or reset-recoverable; an older
managed version may still be restored or used by other clones. A refusal never recommends raw host
provisioning or manual copying as if it were a checked import.

The managed config remains ordinary placeholder-bearing configuration and new secret files remain
private. Existing file-mode and scope/trust rules are not relaxed by transfer authorization.

## Support and compatibility acceptance

Today the heuristic transfer serves every harness that declares read-back or seed config paths (opencode,
opencode2, codex, hermes, kimi-code, oh-my-pi, pi, among others). The strict boundary refuses a harness
without policies, so enabling it without coverage silently ends automatic transfer for those harnesses.
Each harness whose config the heuristic transfers today either gets policies for at least its provider
entry and credential form before the strict path replaces the heuristic, or its loss of automatic transfer
is an explicit, documented release decision reported per run ("automatic config transfer is not available
for <harness>"). Once the strict path ships, the heuristic remains the path for no harness.

**Scope split.** #849 ships the strict boundary with policies for the initial evidence harness, the
no-weaker-fallback rule, and the per-run report for every other harness. That loss of automatic transfer
for the remaining harnesses is a breaking default-behavior change called out in the changelog and release
notes. Adding policies for further harnesses is follow-up work, one harness at a time. Until a harness has
policies, a user can still transfer a specific path by authorizing it themselves
(see [User-authorized paths](#user-authorized-paths)) — a user-owned escape hatch, not automatic support.

The initial evidence harness is `opencode2`, with v1-compatible and native-v2 forms assessed separately.
The repository provider journey and both documented permission examples are inputs to the assessment,
not an automatic grant for arbitrary values at similar paths. Finite enum support does not authorize
arbitrary resource patterns or dynamic keys. Endpoint-path and identifier domains need concrete reviewed
rules before they can be enabled; until then those candidates are refused.

The old accepted set is retained only where explicit policies justify it, and the compatibility
measurement states the retained and lost set per harness, not only the journey and real-config cases.
Compatibility evidence separates unit fixtures, documentation examples, and host-validated complete
setups. The private 40/3 measurements from #897 are not reproducible from the published summary alone.
Necessary refusals are documented. A meaningful supported whole config must work through seed, apply,
provisioning, a provider request, and subsequent starts; passing leaf tests alone is not feature acceptance.
That end-to-end acceptance is owned by Slice C Task 10: a journey covering seed, apply, the provider
request, and a subsequent start, or an explicit host-only gap where the VM cannot run it.

## Keeping support current and retrying an import

Support ships with agents-sandbox as reviewed policy revisions, identified separately from the input-file
digest. A revision id is a stable `harness/date` identifier — `opencode2/2026-12-03` is the initial one — so a
policy change is a new revision even when the harness version is unchanged. Each policy records the reviewed
harness version and evidence date behind that id; they are not used as an acceptance check. Each revision
records its harness/schema context, evidence version/source, and positive and negative fixtures. Optional
schema snapshots are pinned to immutable upstream revisions with provenance; configuration cannot select or
download another schema at run time.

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

**Deferred to a follow-up issue, with an ordering constraint.** Today a first-run choice records the
decision even when the seed refuses a file, so an unchanged host config stays suppressed. The full retry
path is follow-up work, but it **must land before or with the first follow-up that adds support for another
harness or widens a policy**: otherwise users refused under #849 can never reach the import that a later
release would accept. Until then, #849's refusal message must not imply that a later update will import
the file automatically. The user-authorized tier's interactive surface (see
[User-authorized paths](#user-authorized-paths)) ships with #849 and offers the retry at the point of
refusal, when the user authorizes the refused path and the file is re-walked; re-offering an already
recorded refusal later remains follow-up.

## Relationship to #849's acceptance criteria

#849 states five acceptance criteria. This target meets or amends them as follows, so closure is auditable
rather than asserted:

- **AC1 (table-driven matrix test in `internal/sandbox/readback`).** The test generates its cell set from the
  five dimensions rather than hand-enumerating cells: value classes (native number, timestamp, boolean, null,
  list, map, reference, filesystem path, vendor-prefixed token, bare upper-case) × line breaks (LF, CR, CRLF,
  NEL, LS, PS) × format × context × key class. It asserts the fail-closed outcome per generated cell and marks
  unsupported cells explicitly. No dimension is excluded. Where the strict walker replaces the old deciders,
  the matrix targets the new boundary rather than the removed heuristics.
- **AC2 (no unprovable string leaf in output).** Met as a bounded supported-schema claim, not proof about
  arbitrary strings; the honest limitation for a literal that equals an allowed value is stated above.
- **AC3 (the listed bypass spellings red before, green after).** The implementation plan adds the missing
  #897 spellings (`accesstoken`, `clientsecret`, `secretkey`, `access_token=`, quoted `-e` assignments, and
  `{name,value}` case variants) in its new Task 0, alongside the remaining Slice A safety tests, so every
  listed spelling has a red-before/green-after regression.
- **AC4 (keep the whole previously accepted set green).** **Amended.** The decision supersedes it: the old
  accepted set is retained only where explicit policies justify it, and necessary refusals are documented.
  This criterion is not silently dropped; the compatibility assessment records the per-harness retained and
  lost set.
- **AC5 (over-refusals fixed or removed; spec and changelog describe the code).** The 0.8.0 release already
  moved `832.fixed.md` into `changelog.d/held/`, so it is historical and this PR does not edit it. Met in
  Task 10 by reconciling `findings-and-apply.md` and this spec with the implemented behavior, alongside this
  PR's top-level `changelog.d/1151.changed.md` fragment.

The write-back integrity confirmation, the rejected-import retry, and policies for harnesses beyond the
initial evidence harness are **deferred to linked follow-up issues by decision**; #849 closes on its core
(AC1–AC3, amended AC4, AC5, both entry points, refusal preserving existing state). The per-run report for
unsupported harnesses and the no-weaker-fallback rule stay in #849, since without them the strict switch
would silently drop transfer.

## Adjacent surfaces

- Explicit raw host provisioning and user-invoked file copy (`sandbox cp`, when available) are separate
  trust decisions, not sanitizer fallbacks or evidence of checked config transfer. This issue makes no
  claim to sanitize arbitrary manual copying, mounted workspace files, or instruction/Markdown seeding.
- Host environment defaults are a separate producer. They authorize no general env-table exception;
  tests isolate them rather than read host identity or locale.
- Runtime-home resolution in real read-back tests must name the same private microsandbox home as
  volume creation. Unknown runtime observations do not prove absence of configuration or credentials.
- VM lifetime bounds and future snapshot/fork features do not change this boundary. Home persistence
  is not export or reset recovery; reusable snapshots are not automatically credential-safe baselines.
