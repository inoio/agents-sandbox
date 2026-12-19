# Secret placeholders, the network proxy, and the model transport

How a guest-visible microsandbox placeholder travels, why the launcher forwards it instead of letting the engine
block it, and when the real value is still substituted.

## The contract

A microsandbox secret's real value never enters the guest. The guest sees a placeholder — `$MSB_<ENV_VAR>` by
default, or `SecretEnvOptions.Placeholder` when set. The network proxy classifies each destination host per secret
(`SecretEnvOptions`):

- `Allow` — the proxy substitutes the real value and forwards the request, but only on a TLS-terminated connection to
  that host, on the intercepted port, and only in request headers: the launcher enables no body or query substitution.
- everywhere else — the proxy forwards the unchanged placeholder. No host list narrows this: `BuildSecretsFromSpecs`
  gives every entry `AllowPlaceholderFor: ["*"]`. Network policy can still deny the connection before the proxy sees
  it, which is the strict-hostname case in "The remaining failure".

`Allow` wins over passthrough. The handler marks a secret eligible on a host it allows before it reaches the
passthrough check, so a host that is both allowed and intercepted still receives the value.

## Why passthrough everywhere

The agent's LLM transport POSTs the whole conversation — system prompt, history, tool output, replayable reasoning — as
the request body to the model server, so a placeholder anywhere in that context reaches a host outside the secret's
`Allow` on every turn. microsandbox's runtime default for that case is `block-and-log`; the request never reaches the
model, history is append-only, and the session cannot continue. The placeholder appears easily: the launcher
provisions it into the guest environment, so a bare `env` puts it in tool output.

Blocking has no confidentiality value: the marker is already in the guest environment, and only the proxy can turn it
into the value, for an allowed host. The launcher therefore opts out of the engine's block for every secret
(microsandbox#2014, microsandbox#2218). It does so through the per-secret `AllowPlaceholderFor` `*` wildcard; since
microsandbox 0.8.6 the Go SDK also exposes sandbox-wide `WithSecretDefaults`/`WithAllowSecretPlaceholdersFor`, but the
launcher does not use it yet (follow-up #1253).

A forwarded placeholder is not a credential, but it is not inert either: a host that echoes it back hands the guest a
value the proxy will still substitute if the guest sends it on to an allowed host, subject to `Allow` and
`header_fields`.

## The remaining failure

Because the placeholder is forwarded, a request the proxy does not substitute carries the marker and fails: at the
upstream, typically with `401`/`403`, or sooner at the connection when strict-hostname mode denies a hostname-admitted
connection the runtime cannot inspect — a `tls-bypass`ed one, or one on a port the runtime does not intercept. Such a
connection is relayed un-intercepted when strict mode is off, or when a profile or an IP or CIDR entry admitted it, so
its request reaches the upstream with the marker and fails there. Substitution is off in six configuration cases, each
with its own fix:

- the host is not in the secret's `Allow` — add it;
- the connection is not TLS, because the request is plain HTTP — use HTTPS;
- the connection is TLS on a port other than 443, the only port the launcher has the runtime intercept. A hostname
  admission under strict mode denies the connection; otherwise it is relayed and carries the placeholder. Move the
  service to 443, or accept that the connection is not substituted;
- the host is in `network.tls-bypass`, which skips interception even for a host `Allow` lists — remove the matching
  `tls-bypass` rule;
- the credential sits in a header the secret's `header_fields` does not list, so that header is forwarded even on an
  allowed host — add the header to `header_fields`, rather than dropping the key, which substitutes in every header and
  reopens reflection of any header. `header_fields` narrows substitution to the headers you list, though an allowed
  endpoint that echoes a listed header still returns the real value to the guest;
- the credential does not travel in an HTTP request header. A request body, a URL query, or an upgraded WebSocket's
  frames reach an allowed host unchanged, unless a hostname admission under strict mode denies the connection; a
  non-HTTP protocol is never substituted either. For an HTTP client, move the credential into a header.

One case sits outside that switch. A named allow pattern matches only through a verified identity: the SNI must be the
name, and — outside a CONNECT tunnel — the guest's DNS binding for it must be live. An application that connects to an
allowed host by IP, or reuses a cached answer past the binding's lifetime, is not substituted even though a profile
admits it. Fix the resolution rather than the secret: let the application resolve the name through the sandbox's
resolver instead of pinning an address. `docs/troubleshooting.md`'s "Intermittent denials for an allowed host"
documents the cached-answer shape.

The bypass rule and its interaction with interception are in
`specs/network-and-secrets/interception-and-proxy.md#strict-hostname-mode`; the user-facing switch table is
`docs/configuration/networking.md`, "TLS interception and the strict-hostname mode". `docs/troubleshooting.md`
("The upstream rejects a secret placeholder") walks the same cases from the user's side.

The launcher surfaces no sandbox logs, and the old `runtime.log` violation line no longer appears for
launcher-created secrets, since none of them is eligible for blocking. The resource-limit detector does tail that
system log through `Sandbox.Logs` with `LogSourceSystem`, but it reports a limit proposal, not the log.

## The retired key

`secrets.common.allow-placeholder-for` (`viperconfig.SecretCommon.AllowPlaceholderFor`) used to fan a host list into
each secret's passthrough, minus each secret's allowed hosts. With blanket passthrough it is a no-op: it still resolves
(config-file only, `env:"-"`, no flag) and warns once per run, and it is registered for removal in 0.10.0
(`specs/conventions/deprecation-policy.md`, `docs/deprecations.md`). `runoptions.Build` still copies it to
`options.RunOptions.AllowPlaceholderFor` only to drive that warning.
