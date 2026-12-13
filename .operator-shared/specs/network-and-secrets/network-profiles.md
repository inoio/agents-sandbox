---
description: 'Contract for the launcher''s composable network profiles: public/private/host compose into one microsandbox policy, none is terminal and allowlist-only, the config/env/flag surfaces accept a scalar, comma string, or list, the guest address pool avoids the host''s own interface addresses, and the fingerprint keeps one profile= line per profile so single-profile digests (and existing VMs) do not change.'
read_if: 'Changing network.Policy, profile parsing or validation (ParseProfile, ParseProfiles, viperconfig profileEntries/normalizeNetworkProfile/stringToSliceDecodeHook), the network.profile / --network / AGENTS_SANDBOX_NETWORK_PROFILE surface, the guest address pools (guestPoolsForHost), or network fingerprinting and its VM-reconfiguration trigger; or diagnosing a guest that cannot reach a host interface address and is refused locally.'
---

# Network profiles

The `network:` policy is built from composable profiles. `Policy` lives in `internal/sandbox/network`; the config surface
is wired in `internal/viperconfig`.

## public, private, host compose

`public`, `private`, and `host` are disjoint destination groups and compose into one policy: `Policy.Config()` passes
every selected profile to `msbSdk.NetworkPolicy.FromProfilesChecked`, which unions their allow rules, deduplicates them,
emits them in canonical `public` → `private` → `host` order, and adds one narrow gateway-DNS rule. `public` is the
complement of the other groups, so it does **not** include `private` or `host` — that is why reaching a host service
means combining `[public, host]` rather than relying on `public`.

## none is terminal

`none` is launcher-only: it contributes no SDK profile rule, yielding deny-by-default egress with ingress allowed and
**no** gateway-DNS rule — `Policy.allowsGatewayDNS()` returns false for `none`, so `Policy.Config()` emits no gateway-DNS
rule (#233) and microsandbox's DNS proxy resolves only names an `egress-allow` rule matches. It is an allowlist-only
policy, not an airgap, and it is terminal — `none` combined with any other profile is a validation error
(`checkProfileCombination`), mirroring microsandbox's own treatment of `none`/`all` as whole-policy values. An unset or
empty profile list defaults to `public` (`Policy.Effective`).

## One key, three shapes

`network.profile` accepts a scalar, a comma-separated string, or a YAML list. `--network` is a `StringSlice` flag
(comma-separated or repeated) and `AGENTS_SANDBOX_NETWORK_PROFILE` takes a comma-separated string. viperconfig's
`stringToSliceDecodeHook` — not mapstructure's `StringToSliceHookFunc`, which fires only for `[]string` — normalizes the
scalar string forms into `[]network.Profile`. Whitespace around a profile name is insignificant in every shape, and
repeated names collapse instead of erroring (`network.ParseProfiles` trims and dedupes). `profileEntries` plus
`network.ParseProfiles` validate the raw config value before decode, and `normalizeNetworkProfile` stores the parsed list
back on the viper key so decode cannot disagree with validation. Precedence is unchanged: flag > env > config > default.
`--network` overrides only the profile list, so the config-file-only `egress-allow`/`egress-deny`/`tls-bypass` lists
survive it rather than being cleared.

`egress-allow`, `egress-deny`, and `tls-bypass` are config-file-only: their `network.Policy` fields carry `env:"-"`, which keeps
viperconfig's derived env-key list from binding `AGENTS_SANDBOX_NETWORK_EGRESS_ALLOW`/`_DENY`/`_TLS_BYPASS` (see
[config-key registry](../configuration/config-keys.md)).

## Per-agent settings

A repository's agents run in separate sandboxes (one VM per slug and agent), so the config-file-only
`agents.<agent>.network` section sets `profile`, `egress-allow`, and `intercept-tls` for one agent's sandbox
(`viperconfig.Config.NetworkFor`, called by `runoptions.resolveNetwork` with the run's agent). The section is resolved
per config layer, not by viper's merge, because the override must respect precedence. Each layer is normalised through
its own viper first, so a dotted key (`network.profile: none` at the top level) counts like a nested one:

- The agent's `profile` and `intercept-tls` replace the shared ones, but a **higher** layer that sets the shared key
  clears a lower layer's agent value, so a project `network.profile` still applies to every agent; in the same layer the
  agent's value wins. An environment variable for the shared key beats every agent value, as it beats every file.
- The agent's `egress-allow` entries from every layer are **added** to the shared list, and a higher layer that sets
  the shared `egress-allow` clears them as it replaces a lower shared list, so a user layer cannot widen a project's
  allow list through an agent section.
- A malformed value of a supported setting is a config-load error. A section for an agent this build does not know,
  and any other setting under it, are ignored: learn writes the section, so a section from a newer build, or for a
  profile a later release removes, must not stop every command for the repository.

`config harden`'s C3/C4 read and write the shared policy only; an agent section that sets a profile other than `none` or
a wildcard allow entry of its own is reported, never written.

## Validation runs before any VM work

`Policy.Validate()` is the well-formedness entry point the flag path and the VM path run: `resolveNetwork` calls it on
the resolved policy after the `--network`/`--dns` flags are applied (those flags are not bound into viper, so they
reach runoptions unvalidated), and `vm.EnsureProjectVM` validates once more before it touches the VM, so a recreate
with an unapplicable policy destroys nothing: a `--dns` typo never costs the running sandbox. The env/config
`network.profile` and `network.dns-servers` values are validated in viperconfig at config-load instead —
`normalizeNetworkProfile` runs `network.ParseProfiles` and `validateNetworkDNSServers` runs `network.NormalizeDNSServers`,
the same normalizers `Validate()` goes through — so an invalid env/config value is rejected before options resolution.
`NormalizeDNSServers` rejects a non-numeric or out-of-range port as well as an empty entry, a host without a port, and
garbage.

## Rule order: deny carve-outs beat profile allows

microsandbox evaluates `NetworkConfig.Rules` first-match-wins in list order. `Policy.Config()` therefore emits the rules
as: gateway DNS, then the user's `egress-deny` entries, then the profile allow rules, then the user's `egress-allow`
entries. The deny entries sit ahead of the profile allows so a carve-out actually fires under `public`/`private`/`host`
(and the unset default), instead of being shadowed by the profile's broad allow (#231). Deny still precedes the explicit
allow. Under `none` neither a gateway-DNS nor a profile rule is emitted, so `Policy.Config()` emits the user's
`egress-deny` entries then the `egress-allow` entries.

An existing VM holds the pre-#231 order until it is recreated, and network rules are applied only at VM creation. A
policy that composes a profile and has at least one `egress-deny` entry therefore contributes an extra
`rule-order=deny-before-profile` line to `Fingerprint()`, so its hash diverges from the pre-fix value persisted in
`network_state.hash`, `NetworkChanged` fires, and the VM is recreated once to bake in the corrected order. A `none`
policy likewise contributes a `gateway-dns=omitted` line (#233), so a VM created with the old gateway-DNS rule is
recreated once without it; each marker reaches state after its recreate, so it fires only once. Policies whose emitted
rules are identical before and after — no deny entries alongside a composed profile, and no `none` profile — get no
marker and keep their historical fingerprint, so they are not recreated.

## Guest addressing stays off the host's own addresses

microsandbox derives each sandbox's guest address from `NetworkConfig.IPv4Pool`/`IPv6Pool` and the sandbox slot; its
defaults are `172.16.0.0/12` and `fd42:6d73:62::/48`. If the host itself holds the derived address, the guest takes the
host's address for its own: a connection from the guest to a host service on that address is delivered locally, is
refused, and never reaches the runtime's outbound path — so neither TLS interception nor a configured proxy sees it.
A nested agents-sandbox run hits this systematically, because the outer sandbox's guest address is derived from the same
default pool and the first inner sandbox lands on it.

`guestPoolsForHost` (`internal/sandbox/msb/guest_pools.go`) therefore enumerates the host's interface addresses and
passes the first candidate pool per family that holds none of them. The runtime's default is the first candidate, so a
host with no collision keeps microsandbox's addresses and nothing changes; a family whose candidates all collide keeps
the default anyway. A host that cannot enumerate its interfaces also keeps the defaults: a possible collision is a worse
route, not a reason to refuse every sandbox.

The comparison sees addresses the host *holds*, not destinations it can *reach*. A private or VPN route into the chosen
candidate block can therefore hold a service whose address coincides with the one the runtime derives for a guest; the
guest treats that address as its own and the dial never takes the outbound path. This is rarer than the nested-host case
above (the derived address must land exactly on the service, not merely in the same block) and the selection cannot see
it: enumerating a host's routes is not portable, and the pool is a creation-time runtime input with no launcher override.
An affected deployment avoids it by keeping the service's address out of the block the launcher chose — the chosen pool is
the first candidate in preference order that holds no host address, so renumbering or moving the routed destination is
the available remedy.

The pool is a creation-time runtime input, not a policy field, so it is not part of `Policy.Fingerprint()`: an existing
VM keeps the pool it was created with, and a host whose interfaces change does not prompt a recreate.

## Fingerprint stability (do not drift)

`Policy.Fingerprint()` emits one sorted, deduplicated `profile=<name>` line per profile. A single-profile policy without
deny entries therefore hashes exactly as it did before profiles became composable, so upgrading does not change a
project's persisted `network_state.hash` and does not spuriously recreate its VM. Changing this format is a migration, not
a refactor; the `rule-order` and `gateway-dns=omitted` markers above are the deliberate exceptions, each scoped to the
policies whose emitted rules changed. `state.BuildNetworkState` records the profile names for display only; they are never
compared for change detection.
