---
title: Networking
description: "Control the sandbox VM's network egress and TLS interception with composable network profiles, per-host rules, an outbound proxy, and learn-mode observation."
layout: default
parent: Configuration
nav_order: 30
---

# Networking

The `network:` block controls the VM's network policy. It is baked in at VM creation, so changing it recreates the VM
(see [Resource Config Application]({% link configuration/launcher.md %}#resource-config-application)). When the whole `network:` block is absent,
the VM uses the `public` profile: outbound internet is allowed so the agent can reach its APIs and package registries,
while private networks, the host, the guest's own loopback, link-local addresses, and cloud metadata endpoints stay
blocked. That default is deliberately the narrowest profile an agent usually needs; the `private` and `host` profiles are
opt-in because they reach beyond the public internet — your local network, and the machine running agents-sandbox,
respectively. The `public`, `private`, and `host` profiles compose into one policy; use `profile: none` for a
deny-by-default, allowlist-only policy.

| Field               | Type     | Description                                                                                                          |
|---------------------|----------|----------------------------------------------------------------------------------------------------------------------|
| `profile`           | string or []string | One or more of `public`, `private`, and `host`, or the terminal `none`. Defaults to `public` when unset. Accepts a scalar, a comma-separated string, or a list. |
| `egress-allow`      | []string | Egress destinations to allow: `host`, a CIDR (e.g. `123.123.0.0/16`), or a `.suffix` (e.g. `.internal`).              |
| `egress-deny`       | []string | Egress carve-outs, same destination forms as `egress-allow`. Emitted **before** the profile rules and the explicit allow rules, so a carve-out wins over a profile's broad allow. |
| `dns-servers`       | []string | DNS upstream resolvers: a bare IP (auto-appends `:53`) or `host:port`. Overrides microsandbox's default resolver.     |
| `intercept-tls`     | string   | `auto`, `on`, or `off`. Defaults to `auto`: interception follows the secret configuration, or a configured `tls-bypass`. `off` with a secret configured is rejected. |
| `tls-bypass`        | []string | Hosts microsandbox must not intercept: an exact host, or a `*.suffix` covering its subdomains. |
| `disable-strict`    | bool     | Drops microsandbox's strict-hostname enforcement. Defaults to `false`.                                                |
| `proxy`             | map      | Outbound proxy for the VM's egress (see [Outbound proxy](#outbound-proxy)).                                           |
| `observe`           | map      | Launcher-side settings for the learn-mode observation channel (see [Observation channel](#observation-channel)).       |

- `public` (the default) allows egress to the public internet only; `private` allows the private/LAN ranges (RFC 1918,
  ULA, CGN) — your whole local network, including other machines, not just the host, and any private resources you reach
  through a VPN routed on your machine; `host` allows the host machine's gateway addresses
  (`host.microsandbox.internal`). These are disjoint destination groups, so `public` does **not** already include
  `private` or `host`, and enabling `public` never reaches your LAN, VPN, or host.
- Profiles compose: set any combination of `public`, `private`, and `host` as a list, e.g. `profile: [public, host]`. The
  VM then gets the union of their rules. Duplicate profiles are ignored.
- `profile: none` is a **terminal, allowlist-only** policy: egress is deny-by-default, ingress is allowed, and only
  your explicit `egress-allow`/`egress-deny` lists apply. DNS follows the same allow list: the VM resolves only names
  that an `egress-allow` entry matches (see [DNS under `none`](#dns-under-none)). This is how you restrict the VM to a
  specific set of hosts. `none` cannot be combined with another profile.
- **`host` opens every host port to the VM.** The group allows the whole host gateway, not a single service, so a VM
  that reaches a host MCP bridge can also reach anything else listening on the host. Combine it with `public` only when
  the VM must call a host service.
- Rule order in the generated firewall: gateway DNS (omitted under `none`), then `egress-deny`, then the profile allow
  rules, then `egress-allow`.
  microsandbox matches the first rule that applies, so a deny entry takes precedence over the profile's broad allow. With
  `profile: public` and `egress-deny: [123.123.123.0/24]`, `123.123.123.5` is blocked even though the public profile would
  otherwise allow it. Likewise `egress-allow: [123.123.0.0/16]` with `egress-deny: [123.123.123.0/24]` denies
  `123.123.123.5` while allowing `123.123.200.5` (a carve-out).

For example, to allow only a single API host:

<!-- doc-example: config -->
```yaml
network:
  profile: none
  egress-allow:
    - api.example.com
  intercept-tls: on
```

Under `none`, a hostname entry admits a TLS connection only when it is intercepted (see
[TLS interception and the strict-hostname mode](#tls-interception-and-the-strict-hostname-mode)). With a configured
secret, interception is already on; without one, set `intercept-tls: on`, or every connection to the allowed host fails
during the TLS handshake.

Profile and lists can be combined, e.g. a `private` profile with an `egress-allow: [.internal]` exception.

To reach a service on the host — for example a stdio MCP bridge the host exposes at
`http://host.microsandbox.internal:<port>/mcp` — combine `host` with `public`:

<!-- doc-example: config -->
```yaml
network:
  profile: [public, host]
```

Because `host` allows the whole host gateway, the bridge is reachable but so is every other port listening on the host.

The profile is also configurable via the `AGENTS_SANDBOX_NETWORK_PROFILE` environment variable and the `--network`
flag on `run`/`shell`. Both accept a comma-separated list or a repeated flag, e.g.
`agents-sandbox run --network public,host` or `--network public --network host`. Precedence:
**flag > env > config > default**. The `egress-allow`/`egress-deny` lists are config-file-only and have no env var or
flag.

`dns-servers` sets custom DNS upstreams for the VM's in-VM resolver. Bare IPs (IPv4 or IPv6) get `:53` appended; a
`host:port` / `ip:port` form is used as-is. An empty entry, a host without a port, a non-numeric or out-of-range port,
or garbage is rejected at config-load time. It is also configurable via the `AGENTS_SANDBOX_NETWORK_DNS_SERVERS`
environment variable (comma-separated, e.g. `1.1.1.1,8.8.8.8`) and the `--dns` flag on `run`/`shell` (comma-separated
or repeated). Precedence: **flag > env > config**. A policy that sets only `dns-servers` (no `profile`) still gets the
default `public` profile.

Leaving `dns-servers` empty lets the runtime follow the host's resolvers: since microsandbox 0.8.5 a running VM
re-reads them when the host's network or VPN changes. A configured list is pinned for the VM's lifetime and does not
follow the host; to follow the host, remove the override (or update the effective list) and restart the VM.

<!-- doc-example: config -->
```yaml
network:
  profile: none
  egress-allow: []          # host, CIDR, or .suffix
  egress-deny: []           # deny entries; emitted before profile and allow rules
  dns-servers:              # custom upstream resolvers (default: microsandbox's)
    - 1.1.1.1
    - 8.8.8.8:5353
```

The VM's resolver is a microsandbox DNS proxy on the gateway, and the proxy queries the upstream from the host. A custom
resolver's IP therefore does not need an `egress-allow` entry. Under `profile: none`, `dns-servers` only affects the
names the allow list lets the VM resolve.

### Per-agent network settings

Each agent of a repository runs in its own sandbox, and an `agents.<agent>.network` section in a config file sets the
network policy of that agent's sandbox only. It takes `profile`, `egress-allow`, and `intercept-tls`, with the same
values as the shared `network` keys. The agent's `profile` and `intercept-tls` replace the shared ones, and its
`egress-allow` entries are added to the shared list:

<!-- doc-example: config -->
```yaml
network:
  egress-allow: [github.com]       # every agent
agents:
  codex:
    network:
      profile: none                # codex only: github.com and chatgpt.com
      egress-allow: [chatgpt.com]
      intercept-tls: on
```

A section for an agent this version does not know, and a setting other than these three, are ignored; a malformed
value of one of the three is a config error, as it is for the shared key. A shared `network` key in a
higher-precedence file, and an environment variable that sets one, still win over an agent's setting: a project config
that sets `network.profile` or `network.egress-allow` applies to every agent, and a user config cannot add to a
project's allow list through an agent section. Within one file, the agent's setting wins. Learn mode writes the egress
lock it proposes to the session agent's section, and `config harden` reports an agent section that sets a profile
other than `none` or a wildcard allow entry (see
[What it proposes]({% link learn-your-setup.md %}#what-it-proposes)).

## DNS under `none`

Under the `public`, `private`, and `host` profiles, the VM resolves any name. Under `none`, the DNS proxy answers only
names that an `egress-allow` entry matches and returns `NXDOMAIN` for every other name, without forwarding it
upstream:

| `egress-allow` entry | Resolves                                                  |
|----------------------|-----------------------------------------------------------|
| `api.example.com`    | `api.example.com` only                                    |
| `.example.com`       | `example.com` and every name under it                     |
| an IP or CIDR        | no names                                                  |
| `host`               | every name (the gateway DNS proxy is on the host gateway) |

This closes DNS as an exfiltration channel: with an empty or IP-only allow list, the VM cannot send data out by
encoding it in a query name such as `<encoded-secret>.attacker.example`. Directly queried resolvers (e.g.
`nslookup example.com 1.1.1.1`) are intercepted by the same proxy.

`profile: none` is still not an air gap. Every allowed destination is a channel the agent can send data through,
including over DNS-over-HTTPS when an allowed host serves it, and through any name under an allowed `.suffix` whose
domain someone else controls. Allow-list only hosts you trust with the data in the VM.

## TLS interception and the strict-hostname mode

Once you configure a [secret]({% link configuration/secrets.md %}), microsandbox terminates TLS towards that secret's
allowed hosts so it can replace the placeholder. The launcher exposes that behaviour as three creation-only keys.

| Key | Values | Default | Effect |
|-----|--------|---------|--------|
| `intercept-tls` | `auto`, `on`, `off` | `auto` | Whether microsandbox intercepts TLS. |
| `tls-bypass` | list of `host` or `*.suffix` | empty | Hosts that are **not** intercepted. |
| `disable-strict` | `true`, `false` | `false` | Drops the runtime's strict-hostname check. |

`intercept-tls` controls interception:

- `auto` (the default, and the empty value): interception follows the secret configuration — on when a secret is
  configured, off otherwise — and a configured `tls-bypass` turns it on as well, so `auto` with a bypass intercepts
  every host except the bypass.
- `on`: interception is requested regardless of secrets.
- `off`: interception is requested off. Setting `off` while any secret is configured is **rejected** with an error naming
  the limitation: the runtime re-enables its own interception to substitute secret placeholders, so interception cannot
  actually be turned off. Use `auto`, or remove the secret; the error names the setting and the secret files (see
  [Troubleshooting]({% link troubleshooting.md %}#intercept-tls-off-cannot-be-combined-with-secrets)).

`tls-bypass` lists hosts whose traffic is not intercepted: an exact host such as `registry.example.com`, or a
`*.suffix` covering its subdomains. The usual reason is a client that does not trust the interception CA, such as an
intercepted HTTPS download inside a build container. The launcher's own runner-image build trusts the interception CA
automatically in its tool stages, so it needs no bypass. A `RUN` in your project Dockerfile's body does not inherit that
trust, so a download it makes over intercepted HTTPS needs the [docker CA
recipe]({% link recipes/docker-ca-trust.md %}).

`disable-strict` turns off the runtime's strict-hostname mode, which is on by default. Under strict mode a plain egress
allow rule authorizes only an **intercepted** connection, so a host that is both `tls-bypass`ed and allowlisted is
**denied** (`TLS bypass denied by strict hostname policy`): a bypass entry skips interception, it does not make the host
reachable on its own. Set `disable-strict: true` to let a bypassed-and-allowlisted host through. Turning it off lets an
allowlisted host be reached without the runtime's interception and identity verification, so set it only for hosts you
already intend to allow.

Under strict mode, a hostname entry admits only HTTP: intercepted HTTPS, or plain TCP that carries HTTP. Microsandbox
also denies UDP (including QUIC and HTTP/3) to a destination that only a hostname rule allows, and rejects non-HTTP
payloads on intercepted TLS or plain TCP connections admitted by such a rule; WebSocket frames pass after the server
confirms the upgrade. To reach a non-HTTP service, allow it with an IP or CIDR entry instead of a hostname, or set
`disable-strict: true`.

<!-- doc-example: config -->
```yaml
network:
  egress-allow:
    - registry.example.com
  tls-bypass:
    - registry.example.com
  disable-strict: true
```

For a `docker build` you run in the VM, see [Trust the CA in Docker]({% link recipes/docker-ca-trust.md %}); the
launcher's own runner-image build trusts the interception CA automatically.

All three keys are creation-only: they are part of the network fingerprint, so a change that changes the emitted policy
recreates the VM on the next run (see
[Resource Config Application]({% link configuration/launcher.md %}#resource-config-application)). An emission-equivalent
flip does not: `auto` and `off` without a bypass both emit no interception, and `auto` and `on` with the same bypass
emit the same one. None of the three has a CLI flag; `tls-bypass` is config-file-only, while `intercept-tls` and
`disable-strict` also accept the `AGENTS_SANDBOX_NETWORK_INTERCEPT_TLS` and `AGENTS_SANDBOX_NETWORK_DISABLE_STRICT`
environment variables.

## Outbound proxy

Use an outbound proxy when the VM must reach the internet through a corporate egress proxy instead of dialing
destinations directly. The runtime dials the proxy on the host and relays the VM's egress through it, so the proxy
makes the outbound connection.

Configure the proxy with a `proxy:` block under `network:`:

<!-- doc-example: config -->
```yaml
network:
  proxy:
    protocol: socks5
    address: proxy.example.com:1080
    username: egress              # optional; SOCKS5 and HTTP CONNECT only
    password-env: PROXY_PASSWORD  # optional; the host env var holding the password
```

| Key | Values | Effect |
|-----|--------|--------|
| `protocol` | `http-connect`, `socks5`, `socks4` | The proxy protocol. Required. |
| `address` | `host:port` | The proxy's address. Required. |
| `username` | string | The proxy username, for `http-connect` and `socks5`. |
| `password-env` | name of a host environment variable | The env var whose value is the proxy password, for `http-connect` and `socks5`. |

Credentials are carried for `http-connect` and `socks5` only. SOCKS4 has no credential support in the runtime, so a
`socks4` proxy that sets `username` or `password-env` is rejected at config-load time with an error naming the
protocol. Set `username` and `password-env` together: a value for one without the other is also rejected.

Override the block for one run with `--proxy protocol://host:port` on `run`/`shell`. The address carries no
credentials — the flag replaces the whole block, so `--proxy` cannot supply a username or password. Use the config
keys when the proxy needs credentials.

The proxy address needs **no** `egress-allow` entry. The runtime dials the proxy on the host, outside the VM's egress
policy, so the destination's allow rules govern what the VM may reach and the proxy address does not. This matters
most under the `none` profile, where egress is allowlist-only and every other destination needs an explicit rule: the
proxy address still needs none. The launcher adds nothing to `egress-allow` for the proxy and does not reject a policy
that omits it, and the VM never sees the proxy address as a destination.

> **Note:** Under the runtime's strict-hostname mode, the destination's own egress can still be denied before the
> proxy is consulted. See [TLS interception and the strict-hostname mode](#tls-interception-and-the-strict-hostname-mode).

Like the rest of the `network:` block, the proxy is part of the network fingerprint and is creation-only: changing any
`proxy` value recreates the VM on the next run (see
[Resource Config Application]({% link configuration/launcher.md %}#resource-config-application)).

## Observation channel

A learning session ([`--learn`]({% link commands.md %})) runs a launcher-owned terminating proxy as the VM's egress: the
runtime re-originates the guest's requests to it, and it records which destinations the session reached and which
credential-bearing header names they carried. If `network.proxy` is configured, the observation proxy uses
`http.Transport.Proxy` for its upstream connections, including the configured credentials; otherwise it dials HTTP(S)
upstream directly. The configured proxy credential stays on the host and is not included in the VM overlay. The
observation proxy verifies the upstream's TLS certificate against the system roots by default — a forwarded credential
must not reach an impostor. It supports `http-connect` and `socks5`; learning refuses to start with `socks4`. Plain
`http://` requests go to an `http-connect` proxy in absolute form, so a CONNECT-only proxy refuses them; they are never
dialled directly. Raw non-HTTP CONNECT tunnels are refused rather than dialled directly.

The `observe:` block tunes that proxy:

<!-- doc-example: config -->
```yaml
network:
  observe:
    skip-upstream-verify: false  # default; set true only for a privately-intercepted host
```

| Key                     | Type | Effect                                                                                                              |
|-------------------------|------|--------------------------------------------------------------------------------------------------------------------|
| `skip-upstream-verify`  | bool | Skip TLS certificate verification when the observation proxy dials the upstream. Defaults to `false`.               |

Set `skip-upstream-verify: true` only when the host's egress is transparently intercepted with a private CA that the
proxy's roots do not include; it removes the check that stops a forwarded credential reaching an impostor. Prefer adding
that CA to the launcher's trust store instead — the Go TLS client honours `SSL_CERT_FILE` and `SSL_CERT_DIR`, which
keeps verification on. The key has no CLI flag; the `AGENTS_SANDBOX_NETWORK_OBSERVE_SKIP_UPSTREAM_VERIFY` environment
variable sets it too.

Unlike the rest of the `network:` block, `observe` is launcher-side: it never reaches the VM, the SDK spec, or the
network fingerprint, so changing it does not recreate the VM.

The VM a learning session is prepared against carries the observation proxy and trusts the session's CA upstream; the
proxy address shown in [Resource Config Application]({% link configuration/launcher.md %}#resource-config-application)
is the launcher's own recording, not a setting you configured. The launcher marks a VM created with that overlay in
the stored VM state, and a later run without the session rebuilds the VM with one line naming the recording end
instead of listing the recording proxy; a proxy you set under `network.proxy` is listed as always.

## Published ports

The `ports:` list publishes VM ports on the host so a service inside the sandbox (a dev server, a database) is
reachable from the host machine. It is opt-in: nothing is published unless you configure it.

| Entry            | Meaning                                                       |
|------------------|---------------------------------------------------------------|
| `3000`           | Publish guest port 3000 as host port 3000                     |
| `8080:3000`      | Publish guest port 3000 as host port 8080                      |

<!-- doc-example: config -->
```yaml
ports:
  - "3000"        # guest 3000 -> host 3000
  - 8080:3000     # guest 3000 -> host 8080
```

- TCP only; every entry binds to the host loopback (`127.0.0.1`), never the LAN.
- Host ports must be unique — duplicates are rejected with an error, as are invalid specs (ports must be 1–65535).
- Like the `network:` block, ports are baked in at VM creation: microsandbox cannot add published ports to a running
  VM, so changing `ports:` recreates the VM on the next run (see
  [Resource Config Application]({% link configuration/launcher.md %}#resource-config-application)). A run *without*
  `ports:` against a VM that has them is such a change: the recreate drops the published ports.
- When other clients are attached to the VM you can defer the recreate (keep the current VM); the change then applies
  on the next run that recreates, and the launcher warns about the deferral instead of printing connection details
  for ports the running VM does not carry.
- The service inside the VM must listen on all interfaces (e.g. `--host 0.0.0.0` for common dev servers), not only the
  guest loopback, for the published port to reach it.
- `--serve-only` publishing is independent of this list: the agent server's dynamically allocated port is probed
  around your configured host ports. When a keep defers a changed serve binding, the launcher still prints the
  connection URL for the port the running VM actually serves on. It states the agent server is unreachable and
  withholds the URL only when the running VM has no reachable serve binding — it publishes none, or its bindings could
  not be read.

For concrete walkthroughs — a dev server with hot reload, or a database inspected from the host — see
[Expose a dev server]({% link recipes/expose-a-dev-server.md %}).

It is also configurable via the `AGENTS_SANDBOX_PORTS` environment variable (comma-separated, e.g. `3000,8080:3000`)
and the `--port`/`-p` flag on `run`/`shell` (comma-separated or repeated; matching msb's own `--port`). Precedence:
**flag > env > config**.
