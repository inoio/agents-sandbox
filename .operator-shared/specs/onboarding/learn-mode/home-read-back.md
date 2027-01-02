---
description: 'The learn-mode passive read-back - the facts the analyser reads from a sandbox home with no channel (which agent config files changed and which entries are credentials, which static secrets exist - a dotenv key, an inline provider key, or a declared config''s top-level env-table key - and which login credentials exist, recorded but never copied); the per-harness layout truth (some credentials are inline in an agent database or config file, some login stores are directories); the env-var name that scopes a static secret; and the baseline manifest that makes change detection possible.'
read_if: 'Working on the learn-mode passive read-back or the after-run analyser''s fact source - reading a home volume, an agent''s config or credential layout (including a SQLite credential row, an inline config key, or a top-level env table and its envKey binding), a glob-declared directory login store, the baseline manifest and its hashing, classifying a credential as static or login, or the env-var name a static secret is scoped by.'
---

# Learn mode — home read-back

Passive read-back is the channel that is always needed: after a session, the launcher reads the sandbox home and
derives the config and secret facts. It needs nothing new — the home volume is host-readable by path — and it is the
only channel that works when the launcher-owned proxy
([the observation channel](observation-channel.md)) is unavailable.

## What read-back establishes

1. Which agent config files the session created or changed, and which of their entries are credentials. The
   [agent-config write-back](findings-and-apply.md#the-agent-config-write-back) is this fact's consumer: it copies a
   **changed** config file — only a changed one — into the per-slug user scope, and excludes the credential-store
   sources from the copy.
2. Which **static** secrets exist in the sandbox home, from any of three shapes:
   - A **dotenv** key names a secret when one of its `_`/`-`-separated segments is `KEY`, `TOKEN`, `SECRET`, or
     `PASSWORD`; the markers are matched as whole singular segments (`MAX_TOKENS` is configuration, not a secret,
     because `TOKENS` is a distinct segment from `TOKEN`).
   - An **inline** credential key (`api_key`/`apiKey`/`key`/`token`, and codex's `experimental_bearer_token`) inside
     a provider entry of a declared config file is a static secret too. A provider entry sits under a container keyed
     by provider id: `provider.<id>`, `providers.<id>`, codex's `model_providers.<id>`, or `models.providers.<id>`.
     Its provider and host come from that same entry (the endpoint walk below); the
     entry the walk reads includes its nested `options` object, where opencode keeps a provider's `apiKey` beside its
     `baseURL`. A value
     that is a reference rather than a literal — a `${…}` placeholder, a leading-`!` command reference, or a bare
     environment-variable identifier — is not a secret, and a provider that names its key indirectly
     (`api_key_env`) is not reported as one.
     A `models` map is a **model catalog**, not provider-keyed entries — opencode's
     `provider.<id>.models.<model>` — so a credential at that depth is not classified even when the entry carries
     an explicit `provider` field; only the documented `models.providers.<id>` wrapper is a provider container.
   - A **top-level `env` table** of a declared config file holds a static secret under each entry whose key carries a
     dotenv marker. Qwen Code's `/auth` saves a provider key this way (`env.DASHSCOPE_API_KEY` in
     `~/.qwen/settings.json`); the table key is its own env-var name, so no derivation applies. A provider entry that
     names the key through its explicit `envKey` field and declares an endpoint binds the credential to that provider
     and host (Qwen's `modelProviders.<type>[i]`), so it is proposed as a secret; a key no entry binds, or one two
     entries bind to different endpoint sets, stays unbound (no provider, no hosts) and is not proposed from its own
     entry, though attribution can still supply the hosts it received. A non-marker
     entry (`OPENAI_BASE_URL`, `OPENAI_MODEL`) stays configuration, and a reference value is not a secret.
   Every static credential is scoped by an **env-var name**. Where the entry declares the name, it wins (kimi's
   `[providers.<id>.env]` table key, e.g. `KIMI_API_KEY`); otherwise the read-back derives `<PROVIDER>_API_KEY` from
   the entry's provider id — `moonshot` → `MOONSHOT_API_KEY`, `kimi` → `KIMI_API_KEY`, uppercased with
   non-alphanumerics folded to `_`. The derivation comes from the session's own entry, not a provider table
   (invariant 5). A credential the read-back cannot name is not scoped and is not proposed.
3. Which **login** credentials exist in the sandbox home (recorded, never copied). A login store is declared by an
   exact path or by a glob, so a store that is a **directory of files** — kimi's `~/.kimi-code/credentials/*.json` —
   is recorded as one login per matched file rather than missed. Claude Code's logins are `~/.claude/.credentials.json`,
   where its subscription `/login` keeps its OAuth tokens (`claudeAiOauth`), and its profile store's token files
   `~/.config/anthropic/credentials/*.json`, one per profile, where its Console `/login` keeps them (both verified with
   real logins on 2.1.334); the store's `configs/` and `active_config` hold no secret. A Console login leaves
   `.credentials.json` as `{}`, which is still recorded as a login. The store moves with
   `ANTHROPIC_CONFIG_DIR` or `XDG_CONFIG_HOME`, which the runner image does not set. A login names its **provider**,
   which keys the agent's declared login hosts (`agent.LoginHostsDescriber`): a store's own provider, an opencode2
   credential row's integration id, or, for pi's `auth.json`, which keeps every provider's login as a top-level entry,
   each entry whose `type` is `oauth` under its key; only the keys and types are read. A pi store that does not decode
   is still recorded under `pi`; one holding API keys only holds no login. qwen's stores name distinct providers because they renew at
   distinct hosts: `qwen-code` (`oauth_creds.json`), `qwen-code-mcp` (MCP servers' tokens), and
   `qwen-code-subscription` (`subscription_credentials.json`, the subscription login 0.29.5 added).

A profile declares a config file as a read-back path only when the reader classifies every credential shape that file
can hold. An inline key the walk does not recognise would otherwise reach the managed-config write-back verbatim
(its content is sanitized only against the *classified* static set), so an as-yet-unclassified file is withheld until
its shape is covered: `grok-build` declares `~/.grok/auth.json` only, withholding `~/.grok/config.toml` because its
`[model.<id>] api_key` is not classified yet. `codex` declares its `config.toml`: its provider entries'
`experimental_bearer_token` is classified, and a value in its `http_headers` or `query_params` tables is secret unless
the name is known configuration (`api-version`), so the host seed and the write-back (`RefuseUndeclaredSecretKeys`)
refuse such a file rather than copy it. The strict [codex policy](config-transfer.md#codex-configtoml), on top of that
classification, admits `query_params` when `api-version` is its sole parameter with a version-shaped value, so the
version parameter travels while every other member keeps the file refused. The guard also refuses two harmless codex keys whose names carry a secret
marker (`env_key_instructions`, `credential_file`): a refusal, never a leak. Its `auth.json` stays a login store; only an
API-key login's plain-text key in it is moved out (see [exposed login keys](#exposed-login-keys)); #873 tracks
`env_key` references. `qwen-code` declares `~/.qwen/settings.json`: its top-level `env` table is classified, while a
credential in an MCP or hook entry's own `env` table is not, so the guard judges those entries by shape and refuses a
file holding a credential-shaped value or an unknown name rather than copy it (the env-table rule is a heuristic; see
[the no-raw-sibling rule](findings-and-apply.md#the-no-raw-sibling-rule-holds-on-both-paths)). `claude-code`
declares `~/.claude/settings.json` only so the strict write-back sees it change; the heuristic seed and write-back
withhold it for the same reason, and more strictly: it is also excluded from the inline walk
and the first-run host seed (`readback.SkipsInlineCredentials`), because it carries credentials in values whose key
names no secret (custom auth headers, a proxy URL with userinfo, hook commands, `apiKeyHelper`).

`pi` declares `models.json` and `mcp.json`, and `oh-my-pi` its `models.yml`. Their headers carry a token under any
name, so these files have their own walk in place of the provider walk above:

- In a models file, `apiKey` and every `headers` table below a provider (models and override maps included) are
  classified, scoped to the nearest `baseUrl` above them. In `mcp.json`, a server's `headers` and `env` are scoped to
  its `url` host; a stdio server has none. `oauth.clientSecret` goes to a token endpoint that only fetched metadata
  names, so it is never proposed and only refuses copies. A credential header's derived name carries the pair tag of
  its exact (provider or server, header) pair (`DerivedPiHeaderEnvVarName`, `DerivedPiMCPHeaderEnvVarName`) so folding
  names keep apart.
- oh-my-pi's `models.yml` also gets every provider-walk credential at a path its own walk did not classify (a short
  `apiKey`, an entry's `env` table).
- A literal header value is a credential unless the header is on a short plain list; an `env` entry follows the
  env-table rule. A value under eight characters, or one naming its own provider, is a setting or dummy key unless its
  name or shape marks a secret. A literal spelling the env-var name it would be proposed under is no secret. A leading byte order mark is ignored, as both harnesses ignore it.
- References follow the harness. pi reads `$NAME` and `${NAME}` as references, a bare `NAME` as a literal, and a
  leading `!` as a command. oh-my-pi expands nothing inside a value; a whole `!command`, `${...}` or bare upper-case
  `NAME` is a reference. A pi literal mixed with references or escapes has no env-var name, so nothing is proposed for
  it.
- A copy holding a literal is refused, and so is one holding a part that may be the secret alone: what stands beside an
  interpolation, the unescaped value, the value of a `name=value` pair, or the token after an unknown scheme. A
  fragment of an `env` value follows the env-table rule by itself, whatever the whole value reads as. The second of
  two words is a token under a name that marks a credential (`Authorization`, a key or token name), and elsewhere only
  with a digit or an inner capital.

A server's `url` (userinfo, query), `command` and `args`, and pi's `samplingParams*` are not classified. Neither
harness merges these files, so the write-back never copies them; their classified values only feed secret proposals
and keep them out of the settings copy.

An agent whose profile declares no read-back — unknown, or a harness whose layout is not yet verified — yields an empty
manifest and an empty read-back, never an error and never a false "no credentials" result.

Facts 1–3 come from reading the home volume. It also gives configured providers, login presence, and
harness-specific host and error mentions where the harness happens to record them (usually failure paths, and never
as reliable attribution). It does not give the destinations actually used, or which credential went where; alone it cannot propose a network
change (its attribution fallback can still scope a static secret to the endpoint the entry's own config names — see
[findings and apply](findings-and-apply.md)).

Reading a credential is not always reading a dotenv file. A harness may keep its API key inline in its own database
(opencode2) or inline in a provider entry of its config file (kimi's `api_key`, hermes' `model.api_key`); the reader
must therefore parse the agent's database and walk its config files, not only its `.env`. The spike verified the
database shape for opencode2 alone: `~/.config/opencode/` is empty, and the API key sits inline in
`~/.local/share/opencode/opencode.db` (SQLite), table `credential` (`integration_id`, `label`, `active`), column
`value` = JSON `{"type":"key","key":"…"}` — a static key, not a login. The row's `value.type` discriminates them:
`key` is a static credential whose `key` field is read; any other type (`oauth`) is a login whose value is not read
out. Its sessions and transcripts are in the same
DB, with prompt history and small state files under `~/.local/state/opencode/` and its log under
`~/.local/share/opencode/log/`.

Read-back was checked against a real session for seven harnesses (opencode2 on 2026-11-15, the other six on
2026-12-09): `opencode2` keeps session state in a SQLite database; `codex`, `claude-code`, `pi`,
`hermes`, and `oh-my-pi` keep it in their own config dir. None keeps its config or credential facts outside the home
volume. Their credential and destination shapes differ:

- **codex** writes `~/.codex/auth.json` (the inline key `codex login --with-api-key` stores), `config.toml`,
  `history.jsonl`, and six SQLite stores (`state_*`, `logs_*`, `thread_history_*`, `memories_*`, `goals_*`,
  `queue_*`). Its rollout JSONL under `~/.codex/sessions/` names the destination host and the API error.
- **claude-code** writes `~/.claude.json` (onboarding, trust, `customApiKeyResponses`), `settings.json`, per-project
  JSONL transcripts under `~/.claude/projects/`, `history.jsonl`, and session key files under `~/.claude/sessions/`.
  Accepting its env-key prompt writes a fingerprint of the key into `customApiKeyResponses.approved`, not the key.
- **pi** writes `settings.json`, `models-store.json`, an `auth.json` that stays `{}` on the env-secret route, and
  session JSONL under `~/.pi/agent/sessions/`; neither the session nor any log names a host. A `/login` fills
  `auth.json` with one top-level entry per provider and no side file (pi 1.10.0, observed 2026-12-12): an OAuth login
  as `{"anthropic":{"type":"oauth","refresh":…,"access":…,"expires":…}}`, read as one login named after the provider,
  and a pasted API key as `{"openrouter":{"type":"api_key","key":…}}`, read as an exposed login key whose host is
  learned (see [exposed login keys](#exposed-login-keys)).
- **hermes** writes `config.yaml`, an `auth.json` credential pool (`secret_fingerprint`, `base_url`, no raw key on
  the env-secret route), `kanban.db`, `cron/`, and `logs/` whose `agent.log`/`errors.log` name the destination and
  the failure.
- **oh-my-pi** writes `config.yml`, empty `auth_credentials`/`user_secrets` tables in `agent.db` on the env-secret
  route, session JSONL with no host, and logs that name `api.anthropic.com/v1/messages` with the HTTP status.
Login credentials found here are recorded (presence, source, provider) but **never copied out of the sandbox**
(invariant 2).

Reading the database is not literally read-only: even an SQLite connection opened `mode=ro` may create an
`opencode.db-shm` shared-memory file beside `opencode.db`, so the volume directory must stay host-writable for the
read-back.

The read is bounded because the sandboxed agent controls the database. A credential row's value is materialized
only through a length-capped SQL projection, and a store whose rows exceed the probe's bound is recorded unreadable
rather than loaded into host memory; the probe still contributes exactly one manifest entry, carrying the unreadable
sentinel digest.

## Exposed login keys

A harness's own API-key login can store the key in plain text in the home volume, where it bypasses the secret
mechanism. codex's `codex login --with-api-key` writes `OPENAI_API_KEY` into `~/.codex/auth.json` (its ChatGPT login
leaves that field null). claude-code uses a key in `primaryApiKey` of `~/.claude.json`, its global config, as its
"/login managed key", and `/logout` clears it (read from the binary). Its Console `/login` writes that field only when
the granted OAuth scopes lack `user:inference`: it then mints an API key and saves it there (on Linux; a Mac build uses
the Keychain). A grant with `user:inference` stores the tokens instead, and a real Console login on 2.1.334 got one, so
the minted key is a server-decided fallback.
A claude-code user moved to the env secret must accept claude-code's one-time prompt to use `ANTHROPIC_API_KEY`,
which preselects No.

The read-back reports such a store as **exposed**: the store, the env secret that replaces the key, that secret's API
hosts, the key itself (in memory only, for the secret write), and how the store is provisioned in its place (codex's
API-key `auth.json` with the placeholder; nothing for claude-code, which reads the key from its environment). The key
is not a static credential of the store, so the store stays a login store for every other purpose. A key that is a
secret's guest value (microsandbox's default `$MSB_<NAME>`, or an explicit `${…}` reference) is not exposed, which is
what the documented route and the provisioned store leave; a custom `placeholder:` is not recognised and reads as a
plain-text key.

A store that also holds a renewing login (a non-empty refresh token at any depth, the rule
`reprovision.HoldsRenewingLogin` applies for keep-login) reports the key with a follow-up alongside the provisioned store:
keep-login keeps the whole existing file at startup, so the placeholder is never written and the key stays in the
sandbox. The follow-up names the store and the env var: after accepting the secret, start again once no other client is
attached, so the next VM applies it, then, in that VM, set the field to the output of `printenv <ENVVAR>`, keeping the
other fields, and start again. The current VM may predate the secret, so reading the variable there can yield nothing;
the store has to reach the secret's guest value by hand, since a removed field would leave nothing for the substitution
to replace. The store write stays for
when the store is later absent or replaced; only a harness that provisions a store (codex) gets this follow-up, and
claude-code's `/logout` one stays as it is.

pi's `/login` stores a pasted API key per provider in `~/.pi/agent/auth.json` as `{"<provider>":{"type":"api_key",
"key":…}}`, beside any OAuth entries, and a stored key takes precedence over the provider's environment variable (read
from the pi 1.10.0 bundle). Each such entry with a literal key is exposed under the env var
`<PROVIDER>_API_KEY` (the provider id uppercased, non-alphanumerics folded to `_`); a `!command` key, a `${…}`
reference, or a placeholder is not a literal key, and an entry whose provider id is not a plain identifier is not
reported. The store names no endpoint and the learned path keeps no
provider table (hub invariant 5), so a pi key carries **no hosts**: its scope is learned from the session that used
it (see [findings and apply](findings-and-apply.md#a-home-key-learns-its-host)). Nothing is provisioned in its place:
pi's keep-login document can hold an OAuth login keep-login does not recognise (`refresh`, not `refresh_token`), so
rewriting the store could sign it out. The follow-up is the one-time step pi documents for a key from a command: run
`/login <provider>` in the next VM, choose the API-key method, and enter `!printenv <ENVVAR>`. pi then reads the
secret's guest value, which the runtime substitutes for the learned host, and the store no longer holds a literal key.

The store is read directly, not through the manifest, so declaring an exposed-key store adds nothing to the config
write-back (`~/.claude.json` also holds onboarding and per-project state that must never be copied). The sandboxed
agent controls the home, so the read stays inside it (`os.Root`: a symlinked file or parent leading out is refused),
opens non-blocking (a FIFO cannot hang the after-run), takes only a regular file as checked on the opened file, and is
bounded. An exposed key yields a finding that moves it out (see [findings and apply](findings-and-apply.md#applying));
learn mode never writes the home volume itself: a write there would not survive a home-volume reset, so the store is
provisioned from the host instead.

## Reading an agent-controlled home

The sandboxed agent controls the home volume, so every read-back read of it — the manifest, a dotenv, the inline
walk, the endpoint hosts, exposed login keys, and the write-back's candidate file (`ReadHomeFile`) — stays inside the home (`os.Root`: a
symlinked file or parent leading out of it is refused; one that stays inside is followed), opens non-blocking (a FIFO
cannot hang the after-run), takes only a regular file as checked on the opened file, and is bounded. Directory
enumeration also opens non-blocking and checks the opened descriptor through `ReadDir`, so a FIFO replacing a
declared directory cannot hang the scan. Only a glob declared path lists its directory, and at most 256 directory entries (files it
does not match and subdirectories count too); an overfull one is recorded as one manifest entry keyed by the glob with
the unreadable digest and named in `ReadBack.Unreadable`, never read as a partial list. An overfull config directory
(opencode2's) offers no write-back and an unreadable probe no credential; the after-run names both, and a glob that was
overfull at the baseline too (see
[findings and apply](findings-and-apply.md#applying)). A file under a glob that is overfull in either the baseline or the current manifest is not reported
changed — its earlier or later state was never listed, so it is no evidence of a session change — while the glob
entry's own appearance or disappearance is. An exact declared path is read directly. Otherwise a
planted symlink would pull a host file into the read-back, and from there into a proposed secret or a managed config
the next run provisions back into the VM. The home is not project config, so the project trust gate does not apply.
SQLite opens opencode2's database by path, so the probe requires a regular file inside the home first and records
anything else unreadable; a swap between that check and the open remains possible. Host-side reads (the first-run
seed) follow symlinks, as a user's dotfiles legitimately may be.

## Baseline manifest

Change detection rests on a manifest of the agent config dirs and the known credential paths — **path, size, mtime,
and content hash** for files under a small size cap — taken when the learning session starts. Hashed files compare by
content digest, so a size or mtime change alone is not a change; files over the cap are opaque and compare by size and
mtime. The manifest is recorded with the session (paths and a digest, never a value), so `config learn` compares the
same baseline the session began with. It is not a scan of the home volume.

UC2's file-attributed detection will need a baseline from an ordinary run too, refreshed at the end of every run once
that detection lands. A manifest must expect large, frequently-changing files inside a config
dir — opencode2's `opencode.db` is ~13 MB, almost all of it a churny model catalog — so a whole-file hash changes
often and only a changed entry is evidence, not every refreshed line. A credential-probe entry carries neither size
nor mtime and is compared on its row digest alone; that digest covers only the rows the probe selected, never the
store file, so a catalog change does not fire it. The same rule covers a session's large non-config trees: exclude
codex's `~/.codex/.tmp/` (a cloned plugin marketplace, ~62 MB), claude-code's `~/.claude/plugins/`, opencode2's
`node_modules` and `.npm` cache, and oh-my-pi's `~/.omp/natives/` (~155 MB).
pi's settings entry is compared on its state-free digest alone (`readback.piStateFreeHash`, #1799): the digest is
taken over the settings at both points, session start and after-run, without the keys pi writes about its own use
(`readback.PiSettingsStateKeys`, which the pi walk's `DropState` shares, plus the `$schema` link pi rewrites), and a
size or mtime difference alone is no change. The file pi starts with is merged from the generic, per-slug, project,
and sibling snippets, so only its own before-and-after state judges a session.

## Open validation

Repeat an observation with [learn-mode verification](../../../guides/learn-mode-verification.md): it covers producing
a home volume, the dump, the classification probe, and the leak check.

- **Per-harness read-back** — checked against a real session for the seven harnesses above (opencode2 on
  2026-11-15; the other six on 2026-12-09, on the env-secret route); none of the seven keeps config outside the home
  volume. A populated pi `auth.json` was checked on 2026-12-12: an OAuth entry reads as a login with its provider and
  no value, no token or key reached the findings, report, per-slug scope, state directory, capture, or replay output,
  and the store needs no path outside the home volume and no exclusion beyond the login-store rule. An API key pi
  saves through `/login` reads as an exposed key whose host the session learns (#1164). A harness outside that set is still unverified: if one keeps its config outside the home volume (a
  socket, a keychain, a read-only image path), the copy-back source for it becomes the observation channel or a
  startup-hook export. The inline-key and glob-login-store classification is harness-agnostic; the kimi profile
  declares `.kimi-code/config.toml` and `.kimi-code/credentials/*.json`, so its shapes are exercised against the real
  profile.
- **Database WAL** — a stopped VM does not imply a checkpointed store. With the VM stopped, codex's stores were
  4 KB main files beside 200 KB–1.2 MB `-wal` files, and hermes and oh-my-pi keep their stores the same way. Read
  every store through SQLite with its WAL present; hashing or copying only the main file can lose the newest rows.
