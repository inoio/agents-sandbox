---
description: 'Root cause of #1102 (a running sandbox loses DNS when the host changes network) in the microsandbox runtime, the upstream release that fixes it (0.8.5, PR #2316), and why the launcher cannot fix it itself.'
read_if: 'Triaging #1102 or another "sandbox loses DNS after a network/VPN change" report; deciding whether a launcher change can fix host-DNS pinning; or revisiting the runtime pin after an upstream microsandbox release.'
---

# Running sandboxes kept the host DNS servers sampled at start (fixed in 0.8.5)

Investigating #1102 (reported on agents-sandbox 0.7.4, macOS): after switching Wi-Fi or bringing up a VPN, the
sandbox can no longer resolve; the host resolves fine. Reproduced on SDK/runtime 0.8.4. Fixed upstream in
microsandbox 0.8.5.

## Root cause is in the microsandbox runtime, not the launcher

With no `network.dns-servers`, `translate.networkConfig` leaves `NetworkConfig.DNS` nil
(`internal/sandbox/msb/translate.go`), so microsandbox discovers the host's resolvers itself. In
`crates/network/lib/engine/dns/forwarder.rs` (`DnsForwarder::build`) that discovery ran once, when the sandbox's
network engine started: `read_host_dns_servers()` on macOS reads `State:/Network/Global/DNS` from SCDynamicStore
(falling back to `/etc/resolv.conf`), on Linux `/etc/resolv.conf`. The resulting upstreams were kept for the
sandbox's lifetime; nothing re-read them. The guest's `/etc/resolv.conf` points at the gateway and stays correct —
the stale hop is the host-side forwarder. `stop` + start re-runs `build` and fixes it.

The launcher's `--dns`/`network.dns-servers` cannot help: it sets explicit `nameservers`, which is still the static
snapshot and the path that does *not* re-read.

## Upstream fix (0.8.5)

- Issue: superradcompany/microsandbox#1998 "Running sandboxes lose DNS after the Mac changes network, until they're
  restarted" — closed by the fix.
- `fix(network): refresh host dns on configuration changes` (superradcompany/microsandbox#2316, merged 2026-12-10,
  released in 0.8.5) supersedes the unmerged #2002. It moves host-discovered upstreams into
  `ConfiguredResolver::Host` (macOS `HostDnsWatch` over SCDynamicStore, with a 30 s `/etc/resolv.conf` recheck) and
  `ConfiguredResolver::LinuxHost` (Linux re-reads `/etc/resolv.conf` on demand, throttled to once per 5 s, reloading
  only on file change; a transport failure forces an earlier check and one retry). Explicit `nameservers` stay in
  `Direct` and remain pinned; Windows keeps its native DNS client.
- 0.8.4 and earlier have no refresh logic. A sandbox that was already running keeps the old forwarder until it
  restarts; only a new start adopts the refresh.

## What the launcher can do

Nothing that fixes it in place: only the runtime's forwarder can follow the host, and the network policy is a
creation-time input. The fix is the SDK/runtime bump to 0.8.5+. Until a user is on it, the `stop` + `run` round-trip
is the workaround; a session's state lives in the home volume, so the agent session survives it.
