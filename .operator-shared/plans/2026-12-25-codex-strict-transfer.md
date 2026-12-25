# Strict config transfer for codex (#1405), provider credential in learn mode (#873)

codex gets a seed policy for `~/.codex/config.toml`: plain settings, custom providers and their key. Everything else
is refused, left out on request, or declared by the user. It builds on the codex hook import and on #1412. Statements
about codex's behaviour come from its source at `rust-v0.180.0`; **unverified** marks what still needs a check.

## Today

codex has no transfer policy, so its config takes the heuristic path with the strict switch on or off. That copies host
paths and host commands, copies `env_key` and the other environment references without saying that the variable is
missing in the VM, refuses the whole file over `tool_output_token_limit` (the name holds "token"), and can write an
MCP server or `notify` command an agent added back into the config of every clone. `auth.json` is handled: an API-key
login becomes a secret, a ChatGPT login is never read.

## Decisions

1. **No strict write-back for codex.** With the switch on, a session's config changes are not saved; they stay in the
   project's home volume, and the review says so.
2. **codex's own state is dropped without asking**: `[projects]`, `[notice]`, `[tui.model_availability_nux]`. The
   report gets a line, and `config-transfer.md` states this exception to "no semantic setting is dropped". Dropping a
   trust entry widens nothing: codex asks for an unknown folder, and the launcher trusts only `/workspace`.
3. **The secret offer is the "value from the host environment" answer** for `env_key`
   (`specs/onboarding/learn-mode/secret-offer.md`): the host variable is read once, with consent, and stored as an msb
   secret. No new kind of secret source.
4. **`approval_policy = "never"`** transfers only if the user declares it. `sandbox_mode` is copied as today.
5. **codex first, then `pi`**; the other harnesses are recorded as unsupported.
6. **MCP servers** are only left out or declared in the first version.

## Policy

The unit is `config.toml` alone; `<name>.config.toml` profile files are not copied. Reviewed version `0.180.0`.

| Admitted path | Domain |
|---|---|
| `model`, `review_model` | Model-name token, as for claude-code |
| `model_provider` | A built-in id, or a provider this file declares and the policy admits |
| `model_reasoning_effort`, `plan_mode_reasoning_effort` | Short lowercase word |
| `model_reasoning_summary`, `model_verbosity`, `web_search`, `file_opener` | codex's enum values |
| `model_context_window`, `tool_output_token_limit`, `model_auto_compact_token_limit`, `project_doc_max_bytes` | Bounded integer; the `token` names skip the key-name shape rule |
| `hide_agent_reasoning`, `show_raw_agent_reasoning`, `tui.animations`, `tui.show_tooltips`, `tui.vim_mode_default` | Boolean |
| `tui.theme` | Lowercase name |
| `features.<name>` | Boolean, name `[a-z0-9_]+` |
| `approval_policy` | `on-request`, `untrusted`; `never` and `granular` go to the user tier |
| `sandbox_mode` | codex's three values |
| `model_providers.<id>` | `name`, `base_url`, `wire_api = "responses"`, `requires_openai_auth = false`, retry and timeout integers, `supports_websockets = false`, a key |

`base_url` is `https` with a plain DNS name, no userinfo, query or fragment, and a path from a short list (empty, `/v1`,
`/openai/v1`, `/api/v1`); another path goes to the user tier. Loopback and the host gateway are allowed without a key,
as for opencode2.

- **Always left out, with one report line:** the state of decision 2, and `[hooks]`, which has its own import. This is
  a fixed list removed before the walk.
- **Offered to be left out, else declared, else refused:** `notify`, each `mcp_servers.<id>`, `plugins`,
  `marketplaces`, `otel`. All but the servers are table names nothing refers to, so they need the exemption `formatter`
  has in `ReferencesOmittedEntry`.
- **Refused:** provider `http_headers`, `env_http_headers`, `query_params`, `auth`, `aws`, `gateway_oauth`,
  `credential_file`; `openai_base_url` and `chatgpt_base_url`, which redirect the login token; a token together with
  `env_key`; a key without `base_url`.
- **Unreviewed** (refused, the user may declare it): everything else, including `profiles`, `permissions`,
  `shell_environment_policy`, `instructions`, `*_file` paths and the other `tui` settings.

## Credentials

The VM's environment holds a placeholder, codex reads it through `env_key` and sends it as `Authorization: Bearer`,
and the proxy substitutes it at the scoped host. That the request arrives upstream with the real key after an import is
**unverified**; the journey must show it or say that it does not.

| Host config | Result |
|---|---|
| `experimental_bearer_token` literal | Secret `<ID>_API_KEY` for the `base_url` host and the `authorization` header; the member becomes `env_key` |
| `env_key` declared for the host, headers unrestricted or including `authorization` | Kept |
| `env_key` declared for the host but other headers only | Refused, `credential-conflict` (to be covered by a seed test) |
| `env_key` declared for another host | Refused, `credential-conflict` |
| `env_key` not declared | Refused, `dependency-missing`, naming variable, host and `env.secret.yaml`; with the offer, created from the host variable |
| `env_key` that is no env-var name | Refused; it may be a pasted key |
| Literal token for plain `http` or host-gateway `https` | Refused, as for opencode2 |

`env_key` is a bare name, which is a reference at exactly this path. `ReferenceForm` and `missingSecret` need that
form, `TransferResult.Dependencies` must include accepted references (else an offered secret is never written),
`replaceStaticCredentials` must be able to rename the member, and texts that spell `{env:NAME}` need the other form.

## Without write-back

With the switch on, a changed `config.toml` yields one line: which file changed, that it was not saved, that it stays
in this project's home volume, and where a setting for every project goes
(`$XDG_CONFIG_HOME/agents-sandbox/codex/config.toml`, `~/.config` when unset). A per-project `<slug>/codex/config.toml` merges later, so a setting it already holds must be changed there. The line appears only if something besides hooks and dropped
state changed (generalise `transfer.WithHooksOf`). The proposal to store a token typed inside the VM stays, and says
that the managed file needs `env_key = "<NAME>"`.

## Steps

| # | Content | Needs |
|---|---|---|
| A | Learn journeys on codex (#873), switch off: `Learn` facts, lift the `learnBlockers["codex"]` exemptions; the placeholder assertion accepts the `env_key` form | nothing |
| 1 | TOML transfer document: parse, encode, limits | done |
| 2 | Call the hook import from `SeedFromHost` for both seed paths; `installCodexHooks` runs only in `seedHeuristic` | hook import |
| 3 | Seed policy, state removal, `ConfigUnit`, docs, spec, journey; a config left empty installs and refuses nothing | 1, 2 |
| 4 | Secret offer for `env_key` | 3 |
| 5 | No write-back with the switch on, with the line above | 3; same release |
| 6 | Record the other harnesses' answer | decision 5 |

If step 3 exceeds about 500 lines of non-test diff, the literal-token rewrite moves to step 4 and the token refuses
until then.

## Refactoring

The structure carries a third policy, so no new layer or interface is needed. Nothing here starts before #1412 and the
codex hook import (#1404) have merged, because the two conflict in the seed and transfer files. Sizes and findings come
from reading those branches; nothing was built.

| # | Change | When |
|---|---|---|
| 1 | One `declaredReference` decision for the ladder `apiKeyDecision` and `mcpHeaderDecision` share (declared, literal placeholder, host covered); put the reference form on `CredentialBinding`, because a bare `NAME` lexes as `ReferenceDollar` | step 3, first commit |
| 2 | Delete the dying codex paths: `seedRun.withoutHooks`, `errOnlyHooks`, the `rest` result of `SplitCodexConfig`; later `withManagedHooks` and the merging half of `WithHooksOf`. Step 5 branches on "policy without write-back", not on the name codex | steps 3 and 5 |
| 3 | `ReferencesOmittedEntry`: a top-level setting needs no exemption list, only the same key in another member refers to it. Changes claude-code too, so it needs a test, a changelog line and `entry-omission.md`; else a constant of five names | step 3, own commit |
| 4 | Move the shared helpers out of `opencode2_policy.go` into `transfer_credentials.go` and a `decisions.go`; delete `lookupChildValue`, a copy of `lookupChild` | before step 2, moves only |
| 5 | Split `seed_transfer.go` into hooks, secrets, omission and install files | before step 2, moves only |
| 6 | Drop the `opencode2Policy` receiver from `rowDecision`/`rowConsent` and embed `rowTable` in the policies; the first item to drop if time is short | before step 3 |
| 7 | Move the import dialog from `commands_cli.go` to `import_prompts.go` | before step 2, moves only |

Items 4, 5 and 7 are one moves-only PR; if only one preparation happens, take 4 and 5.

**Do not build:** a harness descriptor or hook-importer interface; a per-harness text table; generic rows
(`rowTable[P]`); one base-URL validator (share the host predicates, not the rule); smaller `TransferPolicy` roles; TOML
in the write-back code; one pipeline for the heuristic and strict seed; codex hooks on the TOML transfer document (the
hooks should import even when the strict parser refuses the config).

**Inside step 3:**

- **Trap:** `[hooks]` must be removed before the walk returns `Original`. `offerMemberHooks` calls claude-code's
  `ReviewHooks` for every policy and would review codex's table by claude-code's rules; a `SeparatesHooks` guard there
  is worth its line.
- State removal can reuse `omitEntries` with an empty fingerprint, but must not add to `walk.omitted`, or the reference
  check trips over "projects" or "hooks".
- `Dependencies` is `ReferenceNames` plus the names of accepted references.
- Step 2 calls the hook install once in `SeedFromHost`, after `seedStrict`, whose cleanup removes an empty agent
  directory.

**Gap to close when #1404 is rebased onto #1374 (#1412):** the codex hook import must compare hook scripts against the
credentials of `config.toml`. #1412 refuses a hook script that holds a credential the config import classified, but
`chooseCodexHooks` runs before any codex config is read, so a token from `config.toml` inside a codex hook script passes
unless its shape gives it away.

## Tests

- Policy table: one positive and one negative case per row. Whole configs: minimal, custom provider, a realistic one
  with `[projects]`, `notify`, two MCP servers and hooks. A token pasted into `name`, `env_key`, a provider id, a
  feature name and a `base_url` path.
- Seed flow: hooks and config each succeed when the other refuses; a config empty after state removal; rollback removes
  the secret; the switch off changes nothing.
- Offer: variable unset, declined, declared for another host, declared in the project, two providers with one name.
- After a run: changed hook trust gives no line, a changed model gives one, no finding writes `config.toml`.
- Journey: extend `strict-codex-seed` with `[projects]`, an MCP server to leave out and an `env_key` with its host
  variable; assert the scope, the placeholder in the VM and a reply.

## Left out

Strict write-back and TOML in the write-back code; MCP servers as reviewed rows, `bearer_token_env_var`,
`env_http_headers` and header literals (a user pattern on an MCP server admits the variable's name, not its secret, so
the docs say the secret is declared by hand); profile files, Bedrock and GCP providers, command-backed auth; rewriting
host paths; rows generated from codex's schema; host `auth.json`. `provision-host-config: true` copies the raw file past
this policy and needs its own fix (#1423) before #1227.

## Other harnesses

`pi` is next, in its own issue (`settings.json` holds no provider key; `models.json` stays with #1356). `opencode` (v1)
shares its file with opencode2, but that policy was reviewed for v2 only. `hermes` and `oh-my-pi` wait until someone
asks. The seed copies no main config for `kimi-code`, `qwen-code`, `goose`, `grok-build` and `mistral-vibe`. The
strict default (#1227) flips after codex and pi; unsupported harnesses then lose the automatic copy, as a documented
release decision with a per-run message.

## Risks

- One unreviewed setting holds back the whole file. Before step 3, collect key names (no values) from real configs.
- The profile installs the latest codex while the policy is reviewed for `0.180.0`: new fields refuse, changed
  meanings go unnoticed until the bump checklist runs.
- With the switch on, configs with an undeclared `env_key` or an MCP server are copied today and refuse or ask after
  step 3. The changelog says so.
- A header-scoped secret with codex, also over WebSocket, is **unverified**, hence `supports_websockets = false`.
- Whether codex's `workspace-write` sandbox works in the VM is **unverified**.
