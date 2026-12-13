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
request is sent to an allowed host over a TLS-terminated connection; a plain-HTTP request to an allowed host is blocked
rather than substituted.

This is different from an ordinary entry in `env`: values from `env` are copied into the VM as normal environment
variables. Put credentials in `env.secret` or `env.secret.yaml`, never in `env`.

> **Note:** If you use OpenCode's `/connect` command, see [OpenCode authentication](#opencode-authentication). That is the
> recommended workflow for credentials, which opencode stores in `auth.json`; it uses a literal microsandbox placeholder
> and an explicit `home:` mapping. The `provision-host-config: false` setting shown there belongs in the top-level
> launcher configuration in `~/.config/agents-sandbox/config.yaml`, and is the default.

## Host-side storage

The launcher owns a private microsandbox home at `~/.local/share/agents-sandbox/msb` (or
`$XDG_DATA_HOME/agents-sandbox/msb`). microsandbox stages each literal secret into a host secret store before it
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
> generic user scope (the top-level `env.secret.yaml`), and a secret that declares no hosts, are reported rather than
> rewritten. Harden also leaves a secret with an empty `value` untouched and reports it, so remove the field from that
> secret by hand.

## Precedence

Secrets are read from three scopes — generic user, per-slug user, and project — and files are merged from lowest to
highest precedence per key. The merge is tiered by format: **all** scopes' legacy `env.secret` entries are merged first
in scope order, then **all** scopes' `env.secret.yaml` entries in scope order:

1. generic user `env.secret` (legacy `KEY=value@host`)
2. per-slug user `env.secret` (legacy)
3. project `env.secret` (legacy)
4. generic user `env.secret.yaml`
5. per-slug user `env.secret.yaml`
6. project `env.secret.yaml`

A YAML entry always wins over a legacy entry for the same key, even across scopes — a generic user
`env.secret.yaml` overrides a project `env.secret`. Within a tier, a later scope wins. The YAML entry **fully
replaces** the legacy entry's hosts — if a YAML entry omits `host`, `hosts`, and `allow_any_host_dangerous`, the
resulting entry has no hosts and is dropped with a warning.

## Supported files

- `~/.config/agents-sandbox/env.secret` — generic user-level, legacy text format
- `~/.config/agents-sandbox/env.secret.yaml` — generic user-level, structured YAML (or JSON)
- `~/.config/agents-sandbox/<slug>/env.secret` — per-slug user-level (repo slug, shared by every clone), legacy text format
- `~/.config/agents-sandbox/<slug>/env.secret.yaml` — per-slug user-level, structured YAML (or JSON)
- `.agents-sandbox/env.secret` — project-level, legacy text format
- `.agents-sandbox/env.secret.yaml` — project-level, structured YAML (or JSON)

## Placeholder values

When no custom placeholder is configured, microsandbox uses the following guest-visible value:

```text
$MSB_<SECRET_NAME>
```

For example, the guest value of `GITHUB_TOKEN` is `$MSB_GITHUB_TOKEN`.

## Automatic transfer and placeholders

The first-run host seed and the learn-mode write-back import an agent config as placeholders: each classified
credential becomes a `${<ENVVAR>}` reference in the copied file, and its value is declared in `env.secret.yaml` at the
same time. Only `opencode2` transfers automatically today; another agent reports that automatic config transfer is
unavailable, though a path you declare still transfers. A credential-bearing path (MCP `headers`, `oauth`, an
environment table) is never imported, and no declaration admits it; a value that looks like a credential under an
ordinary path refuses the file. The copy is re-serialized without comments. See
[Automatic config transfer]({% link configuration/agent.md %}#automatic-config-transfer) for the supported paths and
the intentional refusals.

## Placeholders in request bodies

The proxy blocks a placeholder that reaches a host the secret neither allows nor passes through. That is fatal when
the placeholder travels in a request the agent does not control. A coding agent sends its whole conversation as the
completion request body, so once a placeholder enters the transcript — a tool that prints the environment, for
example — every later completion request is blocked and the session cannot continue.

Substitution only happens on a TLS-terminated connection: the proxy rewrites a placeholder on an HTTPS request to a
host in the secret's `host`/`hosts`, and blocks the same request over plain HTTP (`Request blocked by secret policy.`)
even though the host is allowed.

`secrets.common.allow-placeholder-for` lists the hosts that may receive **any** secret's placeholder unchanged. Set it
to the agent's model endpoint:

```yaml
# ~/.config/agents-sandbox/config.yaml
secrets:
  common:
    allow-placeholder-for:
      - model.example.com
```

The key is config-file-only: it has no environment variable and no CLI flag, so trusting a host with placeholders is
a deliberate edit. A forwarded placeholder does not contain the credential — the real value stays on the host, and the
proxy rewrites a placeholder to the real value only for a host in the secret's `host`/`hosts`. It is still a
capability, though: an allowed host that echoes the placeholder back hands the guest a value the proxy will substitute
if the guest later sends it on to that host.

A host cannot be both substituted for and placeholder-passthrough. Two rules keep the lists disjoint:

- A host a secret already lists in `host`/`hosts` keeps substitution and is dropped from that secret's passthrough
  hosts. The credential that authenticates to the model host is unaffected.
- A secret with `allow_any_host_dangerous: true` and no explicit `host` or `hosts` substitutes for every host, so it
  gets no placeholder-passthrough hosts.

Changing this key changes the VM's secret fingerprint, so the next run recreates the project VM once.

## Header substitution scope

By default microsandbox replaces a secret's placeholder in every request header it sees. That lets an untrusted
program inside the sandbox put the placeholder in a header the upstream echoes back, and read the real secret from
the response. `header_fields` restricts substitution to the header names you list:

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
is sent to that token-service host, so add it to the secret's `hosts` as well, or the token request is blocked.

The request must also be TLS-terminated, like any other substitution: a plain-HTTP registry is blocked, and so is a
host under `network.tls-bypass` while strict mode is on. Basic authentication follows the header substitution scope
described in [Header substitution scope](#header-substitution-scope); with `header_fields` set, include `authorization`.

> **Warning:** `docker login` writes the credentials to `~/.docker/config.json` in the sandbox home, and that file
> persists on the home volume. The value is base64-encoded, which is reversible: anything that can read the sandbox home
> can recover the password. Log in with the placeholder, and the file holds
> `base64("your-user:$MSB_REGISTRY_PASSWORD")`, which does not contain the credential because the real value never
> leaves the host — but it is still a working credential to the registry, since the proxy substitutes it on the way
> out. Running `docker login` with the real credential stores the real credential in the sandbox.

Startup hooks run before the sandbox's Docker daemon, so a hook that pulls, pushes, or builds images must wait for the
daemon; see [Services start after the hooks]({% link configuration/home-provisioning.md %}#services-start-after-the-hooks).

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

OpenCode stores credentials created by `/connect` in:

```text
~/.local/share/opencode/auth.json
```

That is different from the agents-sandbox input directory:

```text
~/.config/agents-sandbox/opencode/
```

(`opencode2` uses `~/.config/agents-sandbox/opencode2/` instead; see the fallback note in
[Agent configuration]({% link configuration/agent.md %}).) An `auth.json` placed in the latter directory is mirrored to
`/home/dev/.config/opencode/auth.json`; it is not automatically OpenCode's credential store. To use secret placeholders in OpenCode's credential store, provision the
placeholder file explicitly with the launcher's `home:` key.

For example, for GitHub Copilot:

```yaml
# ~/.config/agents-sandbox/config.yaml
provision-host-config: false
home:
  # The source is relative to ~/.config/agents-sandbox/config.yaml.
  .local/share/opencode/auth.json: opencode/auth.json
```

```json
// ~/.config/agents-sandbox/opencode/auth.json
{
  "github-copilot": {
    "type": "oauth",
    "access": "$MSB_GH_COPILOT_ACCESS_TOKEN",
    "refresh": "$MSB_GH_COPILOT_REFRESH_TOKEN",
    "expires": 0
  }
}
```

```yaml
# ~/.config/agents-sandbox/env.secret.yaml
GH_COPILOT_ACCESS_TOKEN:
  value: "<access-token>"
  hosts:
    - api.githubcopilot.com
GH_COPILOT_REFRESH_TOKEN:
  value: "<refresh-token>"
  hosts:
    - api.githubcopilot.com
```

The network policy is separate from the secret allowlist. The VM must be allowed to reach the same endpoint, for example:

```yaml
# ~/.config/agents-sandbox/config.yaml
network:
  egress-allow:
    - api.githubcopilot.com
```

### GitHub Copilot on GitHub Enterprise (GHE.com)

With a GitHub Enterprise account, OpenCode stores the enterprise domain as `enterpriseUrl` in `auth.json` and sends the
tokens to that domain's Copilot endpoints instead of `api.githubcopilot.com`. Allow the secrets for those hosts, and
allow the domain in the network policy. For example, for the enterprise domain `example.ghe.com`:

```json
// ~/.config/agents-sandbox/opencode/auth.json
{
  "github-copilot": {
    "type": "oauth",
    "access": "$MSB_GH_COPILOT_ACCESS_TOKEN",
    "refresh": "$MSB_GH_COPILOT_REFRESH_TOKEN",
    "expires": 0,
    "enterpriseUrl": "example.ghe.com"
  }
}
```

```yaml
# ~/.config/agents-sandbox/env.secret.yaml
GH_COPILOT_ACCESS_TOKEN:
  value: "<access-token>"
  hosts:
    - copilot-api.example.ghe.com
    - api.example.ghe.com
GH_COPILOT_REFRESH_TOKEN:
  value: "<refresh-token>"
  hosts:
    - copilot-api.example.ghe.com
    - api.example.ghe.com
```

```yaml
# ~/.config/agents-sandbox/config.yaml
network:
  egress-allow:
    - .example.ghe.com
```

If a secret's hosts do not match the endpoint OpenCode calls, or OpenCode calls an allowed host over plain HTTP, the
request fails with `Forbidden: Request blocked by secret policy.` The proxy refuses to forward a placeholder to a host
the secret is not allowed for, and it substitutes a placeholder only on a TLS-terminated connection, so a plain-HTTP
request to an allowed host is blocked too. For the first cause, add the host from the failing request to the secret's
`hosts`; for the second, make the request use HTTPS.

Use `agents-sandbox config home` to verify the `home:` mapping. `agents-sandbox config agent` shows the agent mirror and
drop-in candidates, but does not show `home:` mappings or files already present in the persistent home volume.

> **Note:** After running `/connect` with opencode _inside_ the agents-sandbox, you can use `!` to switch to shell mode and then run
> ```console
> cat ~/.local/share/opencode/auth.json
> ```
> to see the credentials stored in the sandbox (to store them outside in `env.secret.yaml`).

### GitHub Copilot with opencode2

`opencode2` keeps its credentials in its database (`~/.local/share/opencode/opencode.db`) instead of `auth.json`. It
imports `auth.json` only when it upgrades a database an earlier version created; a fresh database, which every new
sandbox home volume starts with, ignores the file. A provisioned `auth.json` therefore leaves GitHub Copilot without a
connection in every new project, while API-key providers configured in `opencode.jsonc` keep working.

Register the placeholder with the `opencode2` daemon instead, from a startup hook. Once the daemon is up, the hook stores
the value of `$GH_COPILOT_REFRESH_TOKEN` (the placeholder, not your token) as the Copilot credential. It does nothing
when a Copilot credential already exists or the sandbox runs another agent. `opencode2` sends that token to
`copilot-api.<domain>`, which `GH_COPILOT_REFRESH_TOKEN` must list in its `hosts`, as in
[GitHub Copilot on GitHub Enterprise (GHE.com)](#github-copilot-on-github-enterprise-ghecom). The script is written for
GitHub Enterprise (GHE.com); set `ENTERPRISE_DOMAIN` to your domain.

The hook stores the same token as the credential's `refresh` and `access`, as `opencode2`'s own Copilot login does:
`opencode2` sends the GitHub OAuth token (the one `opencode` keeps in `refresh`) directly to Copilot, and no longer
exchanges it for the short-lived token `opencode` keeps in `access`. `GH_COPILOT_ACCESS_TOKEN` is therefore not used.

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

register() {
	attempts=0
	until status=$(curl -sS -m 5 -u "$AUTH" -o /tmp/opencode2-credentials.json -w '%{http_code}' \
		"$SERVER/api/credential") && [ "$status" = 200 ]; do
		if [ "$status" = 401 ]; then
			echo "error: the opencode2 daemon rejected the password" >&2
			return 1
		fi
		attempts=$((attempts + 1))
		if [ "$attempts" -ge 120 ]; then
			echo "error: the opencode2 daemon did not answer at $SERVER (last status: ${status:-none})" >&2
			return 1
		fi
		sleep 2
	done
	if jq -e '.data[] | select(.integrationID == "github-copilot")' /tmp/opencode2-credentials.json >/dev/null; then
		return 0
	fi
	jq -n --arg domain "$ENTERPRISE_DOMAIN" '{
		integrationID: "github-copilot", label: "msb secret", activate: true,
		value: {type: "oauth", methodID: "device",
			refresh: env.GH_COPILOT_REFRESH_TOKEN, access: env.GH_COPILOT_REFRESH_TOKEN, expires: 0,
			metadata: {enterpriseUrl: $domain}}
	}' | curl -fsS -m 30 -u "$AUTH" -H "Content-Type: application/json" \
		-X POST --data @- "$SERVER/api/credential" >/dev/null
}

if [ "$1" = "--foreground" ]; then
	register
	exit $?
fi
# The daemon starts after the hooks, so wait for it in a new session. Don't
# add `setsid -w`: it waits for the detached copy to exit, and that copy waits
# for the daemon this hook's return starts.
setsid -f "$0" --foreground </dev/null >/tmp/opencode2-copilot-credential.log 2>&1
```

```yaml
# ~/.config/agents-sandbox/config.yaml
home:
  .local/bin/opencode2-copilot-credential.sh:
    source: opencode2-copilot-credential.sh
    hook: startup
```

The hook needs `curl`, `jq`, and `setsid` in the runner image. The managed base provides all three; a custom base must
install them (`setsid` is part of util-linux). Startup hooks run only when the sandbox boots, so after adding the hook,
stop the sandbox with `agents-sandbox stop` and start it again. If Copilot still has no connection, the hook's output
is in `/tmp/opencode2-copilot-credential.log` inside the sandbox. The credential is kept in the home volume's database,
so a **reset** home volume gets it again from the hook on its next start.

The credential holds the placeholder like a provisioned `auth.json` does, and the same caution applies: if the agent
reads it into a conversation, the placeholder is in the transcript (see
[Placeholders in request bodies](#placeholders-in-request-bodies)).
