---
title: Secrets
description: "Keep API keys and tokens on the host: agents-sandbox passes secrets as placeholders that the microsandbox proxy replaces only for allowed hosts."
layout: default
parent: Configuration
nav_order: 20
---

# Secrets

Secrets are environment variables whose real values stay on the host and are delivered through microsandbox's secret
mechanism. The VM receives a placeholder, not the real value. The network proxy replaces that placeholder only when a
request is sent to an allowed host over a TLS-terminated connection; a plain-HTTP request to an allowed host carries the
placeholder forward unsubstituted.

This is different from an ordinary entry in `env`: values from `env` are copied into the VM as normal environment
variables. Put credentials in `env.secret` or `env.secret.yaml`, never in `env`.

> **Note:** OpenCode 2 (`opencode2`) keeps its credentials in its SQLite database, not in `auth.json`; see
> [OpenCode authentication](#opencode-authentication) for registering a placeholder credential with its daemon.

## Host-side storage

The launcher owns a private microsandbox home at `~/.local/share/agents-sandbox/msb` (or
`$XDG_DATA_HOME/agents-sandbox/msb`, or the shortened `~/.asb/msb`). microsandbox stages each literal secret into a host secret store before it
writes its catalog; the launcher selects the file backend, which keeps the values as owner-only files under
`msb/secrets/managed/`. Nothing is written into the VM, and the real value still reaches only the proxy.

To use the OS keyring instead, export `MSB_SECRET_STORE=keyring` before launching. The keyring must be reachable
from that session: a D-Bus Secret Service on Linux, or an unlocked login Keychain on macOS. A headless host with
neither cannot use the keyring, so the file backend is the default.

## Format

Two file formats are supported: legacy text and structured YAML. YAML files take precedence over legacy files for
the same key.

**Legacy format** — `env.secret`

One `KEY=value@host` per line. The part after the **last** `@` is a policy tag restricting which microsandbox runtime
hosts can access the secret. Values may contain `@` — everything before the last `@` is the value. Each entry must
define a host explicitly; omitting the host part drops the secret with a warning.

```shell
# .agents-sandbox/env.secret
GITHUB_TOKEN=ghp_xxxxxxxxxxxx@github.com
ANTHROPIC_API_KEY=sk-ant-xxxxxxxxxxxx@anthropic.com
```

**YAML format** — `env.secret.yaml`

A YAML object map from env-var name to `{ value, host?, hosts?, header_fields?, allow_any_host_dangerous? }`. Values
may contain **any characters** including `@`. `host` and `hosts` are optional when `allow_any_host_dangerous` is set,
but otherwise required — entries with neither hosts nor a dangerous flag are dropped with a warning. JSON is also
accepted (YAML 1.2 is a JSON superset).

<!-- doc-example: secret -->
```yaml
# .agents-sandbox/env.secret.yaml
GITHUB_TOKEN:
  value: "ghp_xxx@corp"
  host: microsandbox
ANTHROPIC_API_KEY:
  value: sk-ant-xxxxxxxx
  hosts: [gw-a.internal, gw-b.internal]
  header_fields: [authorization, x-api-key]
# No hosts defined — this entry is dropped with a warning
DROPPED_KEY:
  value: secret-value
TRUSTED_KEY:
  value: secret-value
  allow_any_host_dangerous: true
```

An empty `value` is valid and will be passed through unchanged.

An `env.secret.yaml` that cannot be parsed stops `run`, `shell`, and their `--dry-run` previews with an error naming the
file, before a VM is created or reused. This catches, for example, a terminal escape sequence pasted into a value. The
error gives the kind of failure and, where the parser knows it, the line; never the file's content. A project secret file that is not approved is
not read, so it cannot stop a run.

> **Warning:** `allow_any_host_dangerous` still works but is deprecated and eligible for removal in 0.10.0. Declare
> `host`/`hosts` explicitly and remove the field: the warning continues for as long as the field is set, whatever hosts
> are declared. `agents-sandbox config harden` drops the field from a per-slug user secret in place and moves a secret in
> the project scope to the per-slug user scope without it, keeping a custom `placeholder` either way; a secret in the
> generic user scope (the top-level `env.secret.yaml`) and a secret that declares no hosts are reported rather than
> rewritten. Group secrets are not audited by `config harden`: inspect and edit a group's secret files by hand. Harden
> also leaves a secret with an empty `value` untouched and reports it, so remove the field from that secret by hand.

## Shared project groups

A directory strictly inside your home that contains a `.agents-sandbox/` directory is a **project group**. Projects
under that directory inherit the group's `env`, `env.secret`, and `env.secret.yaml` (and its launcher config file,
including its `home:` entries and startup hooks, and its agent config directories; see
[launcher.md]({% link configuration/launcher.md %}#shared-project-groups)):

```text
~/projects/
  group/
    .agents-sandbox/
      env.secret.yaml      # shared GITHUB_TOKEN
    project-a/             # inherits it
    project-b/             # inherits it
  othergroup/
    project-c/             # does not inherit it
```

Group rules:

- The group directory must be strictly inside your home (`$HOME` itself is not a group), must contain an existing
  `.agents-sandbox/` directory, and must be neither a git checkout or worktree root nor inside one. A symlinked
  `.agents-sandbox` must resolve inside your home and outside the project's workspace directory.
- Discovery walks the ancestors of the directory bound at `/workspace`: a checkout uses its root, a bare checkout uses
  its bare root from any worktree inside the bare checkout (so a group enclosing the bare root applies, while the bare
  root's own `.agents-sandbox` stays project config), and a worktree outside the bare checkout uses its own location.
- Nested groups apply outer to inner, with the inner group winning. Within each format tier later scopes win, so
  per-slug user and project values override group values, while a group `env.secret.yaml` entry still outranks a
  project or per-slug `env.secret` entry (see [Precedence](#precedence)).
- Group scopes are approved by content per group directory, separately from project-config approval. The first
  applying command under a group lists its shared inputs and asks you to approve them; a change to a value in an approved
  group's launcher config file, its `home:` manifest entries, a guest-writable `home:` source it copies (a source
  whose spelled path, resolved path, or any intermediate path it resolves through is inside the group directory
  (`<group>/`, including its `.agents-sandbox/` and every sibling project under it) or the workspace directory,
  including a hook script's content), its `env`
  values, or its secret names, hosts, header fields, or dangerous flag asks again, while a secret `value` change
  does not, as with project secrets (see [launcher.md]({% link configuration/launcher.md %})) — unless that secret
  file is itself copied by a group `home:` entry: such a source, or a project under the group's own secret file, is
  approved by its file digest, so changing a value
  changes the approved digest and asks again (and a non-interactive applying command then refuses). Shared group
  inputs are approved per canonical group directory; a home source that is guest-writable only through the current
  workspace directory is approved per group directory and workspace, so approving one project does not clear another
  project's approval. Edits that leave these recorded entries unchanged do not ask again, and the approved inputs
  are read only as approved. A group with no projected entries is approved
  automatically on first run, so its first run does not prompt, and removing a group's last approved entry also does
  not prompt because the empty projection is approved again. Without a terminal an applying command refuses,
  `--dry-run` reports the change and leaves the group out, and other commands warn and ignore it. An unapproved
  project config layer is left out while an approved group scope stays.
- Project groups are read for the launcher config file (including its `home:` entries and hooks), `env`,
  `env.secret`, `env.secret.yaml`, the agent config directories (`<group>/.agents-sandbox/<agent>/`), and the `home:`
  sources those entries copy from a guest-writable location, all approved per group like the launcher config. The
  launcher never writes a group config or home-source file automatically.

## Precedence

Secrets are read from generic user, project-group (outer to inner), per-slug user, and project scopes, and files are
merged from lowest to highest precedence per key. The merge is tiered by format: **all** scopes' legacy `env.secret`
entries are merged first in scope order, then **all** scopes' `env.secret.yaml` entries in scope order:

1. generic user `env.secret` (legacy `KEY=value@host`)
2. project-group `env.secret` (legacy, outer to inner)
3. per-slug user `env.secret` (legacy)
4. project `env.secret` (legacy)
5. generic user `env.secret.yaml`
6. project-group `env.secret.yaml` (outer to inner)
7. per-slug user `env.secret.yaml`
8. project `env.secret.yaml`

A YAML entry always wins over a legacy entry for the same key, even across scopes — a generic user or group
`env.secret.yaml` overrides a project `env.secret`. Within a tier, a later scope wins. The YAML entry **fully
replaces** the legacy entry's hosts — if a YAML entry omits `host`, `hosts`, and `allow_any_host_dangerous`, the
resulting entry has no hosts and is dropped with a warning.

## Supported files

- `~/.config/agents-sandbox/env.secret` — generic user-level, legacy text format
- `~/.config/agents-sandbox/env.secret.yaml` — generic user-level, structured YAML (or JSON)
- `<group>/.agents-sandbox/env.secret` — project-group level (a directory strictly inside `$HOME`), legacy text format
- `<group>/.agents-sandbox/env.secret.yaml` — project-group level, structured YAML (or JSON)
- `~/.config/agents-sandbox/<slug>/env.secret` — per-slug user-level (repo slug, shared by every clone), legacy text format
- `~/.config/agents-sandbox/<slug>/env.secret.yaml` — per-slug user-level, structured YAML (or JSON)
- `.agents-sandbox/env.secret` — project-level, legacy text format
- `.agents-sandbox/env.secret.yaml` — project-level, structured YAML (or JSON)

The same scope order applies to the `env` files (`<group>/.agents-sandbox/env`, for example).

## Placeholder values

When no custom placeholder is configured, microsandbox uses the following guest-visible value:

```text
$MSB_<SECRET_NAME>
```

For example, the guest value of `GITHUB_TOKEN` is `$MSB_GITHUB_TOKEN`.

## Placeholders in request bodies

The proxy forwards a secret's placeholder unchanged to every host the secret does not substitute for; the marker alone
never causes a refusal. A coding agent sends its whole conversation — system prompt, history, and tool output — as the
completion request body, so a placeholder quoted into the transcript (an `env` dump, for example) would otherwise make
every later completion request fail. A placeholder is a marker, not the credential. Network policy can still deny a
connection the runtime will not inspect; see
[Troubleshooting]({% link troubleshooting.md %}#the-upstream-rejects-a-secret-placeholder).

A host in the secret's `host`/`hosts` keeps substitution on a TLS-terminated connection, but only in request headers:
the launcher enables no body or query substitution, so a placeholder in the request body or the URL query is forwarded
unchanged even to that host. Outside a header the secret substitutes in, the bytes that travel are the marker, which
cannot authenticate on its own: the real value stays on the host until substitution, and only the proxy turns a
placeholder into it, for an allowed host. A host that echoes a placeholder back still hands the guest a value the proxy
will substitute if the guest sends it on in a substituted header to an allowed host, subject to `host`/`hosts` and
`header_fields`. An allowed endpoint that echoes a substituted header back returns the real value to the guest;
`header_fields` limits which headers the proxy substitutes, not whether the endpoint reflects one of them.

Substitution needs TLS. A plain-HTTP request to an allowed host carries the placeholder forward unsubstituted, so the
upstream rejects it as a bad credential instead of the launcher blocking the request; make that request use HTTPS. See
[Troubleshooting]({% link troubleshooting.md %}#the-upstream-rejects-a-secret-placeholder).

## Header substitution scope

By default microsandbox replaces a secret's placeholder in every request header it sees. That lets an untrusted
program inside the sandbox put the placeholder in a header the upstream echoes back, and read the real secret from
the response. `header_fields` restricts substitution to the header names you list:

<!-- doc-example: secret -->
```yaml
# .agents-sandbox/env.secret.yaml
GITHUB_TOKEN:
  value: ghp_xxxxxxxx
  host: github.com
  header_fields: [authorization]
```

Field names are case-insensitive, and the list is deduplicated. Omitting `header_fields`, or setting it to an empty
list, keeps the default: the placeholder is replaced in every header. Only the YAML format carries the key; the
legacy `KEY=value@host` format has no place for it.

Changing the list changes the sandbox's secret fingerprint, so the next run recreates the project VM once.

Keys that agents-sandbox saves for you are limited where the header is known:

- A provider API key is limited to `api-key`, `authorization`, `x-api-key`, and `x-goog-api-key` when the models.dev
  catalogue lists the provider, its SDK package has been reviewed, and every host of the key is the provider's own API
  host. This covers the config copy (including with `experimental.strict-config-transfer`), learn mode, and
  `config harden`. Anything else gets no limit: your own gateway, also one configured under a name such as `openai`, a
  provider without a fixed host, or `perplexity`. When checking for the provider's own host, one trailing dot is ignored.
- Learn mode takes the headers it observed instead, when every host that received the key got it in the same headers.
  When they differ, it goes by the hosts in the config file and the rule for provider keys, or by the header the name
  of a `.env` key suggests.
- The strict copy limits a token it knows the header of to that header alone: an MCP server's header token,
  claude-code's API key or token, codex's `experimental_bearer_token`, and a codex MCP server's
  `bearer_token_env_var` (`authorization`).

If a client sends a key in another header, add that header to `header_fields`. A declaration you already have is not
rewritten, so a key saved earlier without `header_fields` is still substituted in every header until you add the list.
An `{env:NAME}` provider key in opencode2 uses a declaration with `header_fields` only if the list names all four
headers, and codex's `env_key` or MCP `bearer_token_env_var` only if the list names `authorization`.
An opencode2 gateway key needs a secret without `header_fields`. If it references an existing limited secret, remove
that field from the declaration; declaring the same name again does not change its limit.

## Registry and Basic authentication

You can authenticate to a Docker registry, or any service that uses HTTP Basic authentication, with the placeholder
instead of the real credential. Basic authentication sends `user:password` base64-encoded in the `Authorization`
header. microsandbox decodes that header, replaces a placeholder inside the decoded credentials, and re-encodes it, so
`$MSB_REGISTRY_PASSWORD` is substituted even though the literal placeholder never appears on the wire.

```console
$ docker login registry.example.com -u your-user -p '$MSB_REGISTRY_PASSWORD'
```

The registry host must be in the secret's `host`/`hosts`. Many registries complete a login through a token service
whose host is named in the `WWW-Authenticate` challenge and can differ from the registry host. The same Basic credential
is sent to that token-service host, so add it to the secret's `hosts` as well, or the proxy does not substitute there
and the token request fails.

Substitution also needs a TLS-terminated connection: a plain-HTTP request to an allowed registry is not substituted, so
the placeholder is forwarded and the registry rejects it as a bad credential. The same happens on a port other than
443, the only port the launcher has the runtime intercept, unless a hostname admission under strict mode denies the
connection first. A host under `network.tls-bypass` is not intercepted at all: when a hostname allow rule admitted it
and strict mode (the default) is on, the connection is denied; with `disable-strict: true`, or admitted by a profile or
an IP or CIDR entry, it is relayed un-intercepted and the registry rejects the placeholder. Basic authentication
follows the header
substitution scope described in [Header substitution scope](#header-substitution-scope); with `header_fields` set,
include `authorization`.

> **Warning:** `docker login` writes the credentials to `~/.docker/config.json` in the sandbox home, and that file
> persists on the home volume. The value is base64-encoded, which is reversible: anything that can read the sandbox home
> can recover the password. Log in with the placeholder, and the file holds
> `base64("your-user:$MSB_REGISTRY_PASSWORD")`, which does not contain the credential because the real value never
> leaves the host — but it is still a working credential to the registry, since the proxy substitutes it on the way
> out. Running `docker login` with the real credential stores the real credential in the sandbox.

Startup hooks run before the sandbox's Docker daemon. Use a `hook: docker` entry for a hook that pulls, pushes, or
builds images; when Docker is enabled it runs after the daemon is ready. Without Docker, the launcher warns and still
runs `docker` hooks with no engine, so enable Docker before relying on a Docker-dependent hook. See
[Hooks that need Docker]({% link configuration/home-provisioning.md %}#hooks-that-need-docker).

## Trusting the CA in applications

Replacing a placeholder requires the proxy to terminate TLS towards the allowed host. The VM trusts a microsandbox CA
at `/.msb/tls/ca.pem`; microsandbox's guest init installs that CA into the system store and points the common runtimes
at it through `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, and `CURL_CA_BUNDLE`. `curl`, `git`,
Python, Go, and Node need no extra setup.

Applications that keep their **own** certificate store do not read any of that. For those the runner image installs
microsandbox's [trust helper](https://github.com/superradcompany/microsandbox/blob/v0.7.8/scripts/msb-trust/msb-trust.sh)
as `msb-trust`:

```console
msb-trust all      # every supported application whose tools are installed
msb-trust java     # the JDK's default trust store
msb-trust chrome   # the current user's Chrome/Chromium NSS store
```

The JDK's trust store is root-owned, so run `msb-trust java` from `agents-sandbox shell --root`; `chrome` writes the
current user's store and needs no elevation.

The helper imports the CA, preserves the certificates that are already there, and never installs packages. `java`
needs `keytool` on `PATH` (or `JAVA_HOME` pointing at a JDK) and `chrome` needs `certutil`
(`libnss3-tools`/`nss-tools`); a missing tool is reported instead of installed. `msb-trust <application> --help` lists
what that application needs. The helper's own messages say `sh msb-trust.sh …`, the layout upstream expects when you
save the script next to your code, so translate the name to `msb-trust` when you follow them. The
[Java recipe]({% link recipes/java-ca-trust.md %}) has the full setup and the import every VM boot needs.

Two things the helper does not cover. Containers built inside the VM have their own root store, so a `docker build` you
run that downloads over HTTPS fails certificate verification. The launcher's own runner-image build auto-trusts the
sandbox CA in its tool stages only, so the trust is not installed in the final image; a `RUN` in your project
Dockerfile's body needs the [docker CA recipe]({% link recipes/docker-ca-trust.md %}). Applications with a bundled trust
store also have to be
configured individually.

## OpenCode authentication

OpenCode 2 (`opencode2`) keeps its credentials in its SQLite database (`~/.local/share/opencode/opencode.db`), not in
`~/.local/share/opencode/auth.json`. Its launcher config dir is `~/.config/agents-sandbox/opencode2/` (see the fallback
note in [Agent configuration]({% link configuration/agent.md %})). API-key providers configured in `opencode.jsonc`
continue to work with `{env:...}` placeholders from `env.secret`; for a login-store credential such as GitHub Copilot,
register the placeholder with the daemon from a `hook: ready` hook in the GitHub Copilot section.

### GitHub Copilot with opencode2

`opencode2` keeps its credentials in its database (`~/.local/share/opencode/opencode.db`) instead of `auth.json`. It
imports `auth.json` only when it upgrades a database an earlier version created; a fresh database, which every new
sandbox home volume starts with, ignores the file. A provisioned `auth.json` therefore leaves GitHub Copilot without a
connection in every new project, while API-key providers configured in `opencode.jsonc` keep working.

Register the placeholder with the `opencode2` daemon instead, from a `hook: ready` hook. A `ready` hook runs after the
daemon is healthy, so the hook stores the value of `$GH_COPILOT_REFRESH_TOKEN` (the placeholder, not your token) as the
Copilot credential without waiting for the server to start. It exits without changes when a Copilot credential already
exists, `opencode2` is absent, or the token is unset. It does not check which agent the sandbox runs: on a custom image
that includes `opencode2` while running a daemonless agent, remove or guard the hook because it will warn when no
`opencode2` daemon answers. `opencode2` sends that token to the Copilot endpoint for your account:
`copilot-api.<domain>` on GitHub Enterprise, or `api.githubcopilot.com` on github.com.
`GH_COPILOT_REFRESH_TOKEN` must list that endpoint in its `hosts`; with a GitHub Enterprise domain, also allow that
domain in the network policy. The script is written for GitHub Enterprise (GHE.com); set `ENTERPRISE_DOMAIN` to your
domain, or leave it empty for github.com.

The hook stores the same token as the credential's `refresh` and `access`, which `opencode2` sends directly to Copilot.
`GH_COPILOT_ACCESS_TOKEN` is therefore not used.

The hook calls the daemon's credential API (`GET`/`POST /api/credential`), which `opencode2` does not document as
stable. It was tested with `opencode2` 2.2.6; a later version may change the route or the credential's fields.

```sh
#!/bin/sh
# ~/.config/agents-sandbox/opencode2-copilot-credential.sh
ENTERPRISE_DOMAIN="example.ghe.com"
SERVER="http://127.0.0.1:4096"
# The runner image bakes the daemon's password into OPENCODE_SERVER_PASSWORD.
AUTH="opencode:${OPENCODE_SERVER_PASSWORD:-opencode}"

command -v opencode2 >/dev/null 2>&1 || exit 0
[ -n "$GH_COPILOT_REFRESH_TOKEN" ] || exit 0

attempts=0
while :; do
	status=$(curl -sS -m 5 -u "$AUTH" -o /tmp/opencode2-credentials.json -w '%{http_code}' \
		"$SERVER/api/credential") || status=none
	if [ "$status" = 200 ]; then
		break
	fi
	if [ "$status" = 401 ]; then
		echo "error: the opencode2 daemon rejected the password" >&2
		exit 1
	fi
	attempts=$((attempts + 1))
	if [ "$attempts" -ge 120 ]; then
		echo "error: the opencode2 daemon did not answer at $SERVER (last status: $status)" >&2
		exit 1
	fi
	sleep 2
done
if jq -e '.data[] | select(.integrationID == "github-copilot")' /tmp/opencode2-credentials.json >/dev/null; then
	exit 0
fi
jq -n --arg domain "$ENTERPRISE_DOMAIN" '{
	integrationID: "github-copilot", label: "msb secret", activate: true,
	value: ({type: "oauth", methodID: "device",
		refresh: env.GH_COPILOT_REFRESH_TOKEN, access: env.GH_COPILOT_REFRESH_TOKEN, expires: 0}
		+ (if $domain != "" then {metadata: {enterpriseUrl: $domain}} else {} end))
}' | curl -fsS -m 30 -u "$AUTH" -H "Content-Type: application/json" \
	-X POST --data @- "$SERVER/api/credential" >/dev/null
```

<!-- doc-example: config -->
```yaml
# ~/.config/agents-sandbox/config.yaml
home:
  .local/bin/opencode2-copilot-credential.sh:
    source: opencode2-copilot-credential.sh
    hook: ready
```

For GitHub Enterprise (GHE.com), define the token with both hosts `opencode2` calls for the domain `example.ghe.com`,
and allow that domain in the network policy:

<!-- doc-example: secret -->
```yaml
# ~/.config/agents-sandbox/env.secret.yaml
GH_COPILOT_REFRESH_TOKEN:
  value: "<refresh-token>"
  hosts:
    - copilot-api.example.ghe.com
    - api.example.ghe.com
```

<!-- doc-example: config -->
```yaml
# ~/.config/agents-sandbox/config.yaml
network:
  egress-allow:
    - .example.ghe.com
```

For github.com, list `api.githubcopilot.com` in `hosts` instead and leave `ENTERPRISE_DOMAIN` empty. The default
`public` network profile allows `api.githubcopilot.com`; a `profile: none` setup needs it in `egress-allow`.

The hook needs `curl` and `jq` in the runner image. The managed base provides both; a custom base must install them. It
does not need `setsid`: as a `hook: ready` entry it runs in the foreground after the `opencode2` daemon is already
healthy, and the launcher streams its output and warns if it fails. The hook retries a non-401 credential request for a
bounded time and exits immediately if the daemon rejects the password. Hooks run when the sandbox boots (or when a
pending mount record makes a connected launch rerun boot-scoped setup), so after adding or changing the hook, stop the
sandbox with `agents-sandbox stop` and start it again unless that pending-mount retry runs it first. If Copilot still has no
connection, check the hook's warning and output in the session. The credential is kept in the home volume's database,
so a **reset** home volume gets it again from the hook on its next start.

When the hook registers the placeholder, the credential holds the placeholder like a provisioned `auth.json` does; the
real refresh token never enters the VM (see [Placeholders in request bodies](#placeholders-in-request-bodies)). The
hook leaves an existing Copilot credential unchanged, so a credential created by an earlier in-VM login can still hold
a real token in the home volume.
