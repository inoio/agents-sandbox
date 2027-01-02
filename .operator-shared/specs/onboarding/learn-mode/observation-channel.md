---
description: 'The learn-mode observation channel - which destinations a session attempted, used, and was denied (facts 4-6) and which credential went to which destination (fact 7); the chosen terminating proxy and T2 topology; the capture artefact and its scrubbing; CA generation and trust placement; and the creation-only network policy a learning session needs.'
read_if: 'Working on the learn-mode channel - the launcher-owned terminating proxy, destination or credential-attribution facts, the recreate a learning session needs, the capture artefact and its scrubbing, CA generation and trust placement, or the known limitations (QUIC, pinning, msb-trust); or when a learning session observed no destinations.'
---

# Learn mode — the observation channel

The launcher observes a real session through two channels. Passive read-back
([home read-back](home-read-back.md)) is always needed for the config and secret facts. A launcher-owned
terminating proxy adds the destination and the credential-attribution facts. This page is the contract for that
second channel.

## What the channel establishes

The analyser establishes seven facts about a finished session; four need a channel.

4. Which destinations the session attempted.
5. Which destinations the session used successfully.
6. Which destinations were denied.
7. **Which credential was sent to which destination**, evidenced rather than inferred from the config.

Facts 4–7 need an observation channel. Fact 7 is the reason the channel must terminate TLS: a CONNECT tunnel is
opaque, so it can say a destination was reached but not which credential the request carried. Without the channel
the analyser still establishes facts 1–3 and proposes no network or secret-substitution change.

## Chosen channel

A launcher-owned host proxy terminates TLS for the intercepted ports, plus the passive read-back that always
supplies the config and secret facts. The terminating setting is required because fact 7 needs the request and
its credential-bearing header; an opaque CONNECT tunnel gives destinations and counts but not attribution. The
proxy handles real credential values in flight, so the recorded artefact keeps header names, never values, and
the raw capture is treated as secret material.

It coexists with microsandbox's own interception, which turns on whenever a secret is configured: the runtime
terminates the guest's connection, substitutes placeholders in flight, and re-originates to our proxy, which
attributes the real credential; `#151` is needed only to turn the runtime layer off. A curated provider table
or config-only attribution cannot show which key a provider received.

## Topology

The channel can sit in one of two places:

- **T1** — the launcher intercepts the guest directly, planting its CA in the guest, so our endpoint terminates the
  guest's connection.
- **T2** — the runtime terminates the guest's connection and re-originates upstream to a host endpoint the launcher
  owns, which the runtime must trust as an upstream CA.

The settled topology is **T2**: with a configured secret and `TLS.UpstreamCACerts` trusting our proxy's CA, the runtime
intercepted the guest's connection, substituted the placeholder in flight, and re-originated to our proxy, where the
real credential was attributed exactly once (`authorization`) while the placeholder never appeared. The launcher does
not plant its CA in the guest; facts 4–7 hold under T2.

## CA generation and trust placement

The terminating proxy generates its own CA. Under the settled T2 topology the **guest never sees it**: the runtime
terminates the guest's connection and re-originates to our proxy, so **the runtime must trust our CA as an upstream
CA**. That is the SDK's `TLSConfig.UpstreamCACerts`, which takes CA bundle **file paths**, not PEM contents: the
channel writes its CA to a 0600 host file and projects that path. The launcher does not expose the field today, so the
channel adds a projection for it (`msb.NetworkSpec` → `cfg.TLS.UpstreamCACerts`), in the network fingerprint and
therefore creation-only like every other field that reaches the VM.

The T1 placement — planting our CA in the guest (joining `/.msb/tls/ca.pem`, whose path agentd exports through
`SSL_CERT_FILE`, `REQUESTS_CA_BUNDLE`, `CURL_CA_BUNDLE`, and `NODE_EXTRA_CA_CERTS`, plus the Alpine bundle append,
and `msb-trust` for Java/Chrome) — is **not** used under T2: the guest trusts the runtime's own interception CA, and
the runtime trusts ours. It remains the fallback only if a future runtime cannot re-originate to a launcher endpoint.

Once our CA is trusted upstream, the spike confirmed `curl`, `git` over HTTPS, and `npm` work through termination.

**The proxy issues its terminating certificate for the SNI name, not the CONNECT target.** The runtime opens its tunnel
to our proxy by the destination's IP (`CONNECT 160.79.104.10:443`) but verifies our certificate against the hostname it
sends as SNI (`api.anthropic.com`). A certificate for the CONNECT target fails that handshake (`tls: bad certificate`),
and every request through the channel dies before it is seen. The leaf is therefore signed per ClientHello name, with
the CONNECT target as the fallback for a client that sends no SNI. Under T2 the CONNECT target is an IP, so the
hostname of a destination is known only from the TLS handshake and the terminated request, never from the tunnel.

The trust is VM-creation state and does not survive a recreate on its own; a learning session that recreates the VM
re-establishes it with that session's fresh CA.

The proxy verifies the upstream certificate when it dials the real destination, because it forwards the real credential:
an upstream whose certificate the system roots do not contain is refused and the destination is recorded as a denial,
so a forwarded credential cannot reach an impostor. `network.observe.skip-upstream-verify` (default `false`) drops that
verification for a host whose egress is transparently intercepted with a private CA. It is launcher-side — it never
reaches the VM, the SDK spec, or the network fingerprint — so changing it does not recreate the VM.

## The capture artefact

The channel records, per observed request: the destination (`Host` and IP), the port and protocol, whether the
request succeeded or was denied, the request path, and the credential-bearing header **names**. It never records
request bodies or header **values**. A raw flow capture is scrubbed of values before it is kept. The proxy resolves a
credential header's value against the configured secrets and, when none matches, against the agent's home-key stores
whose env vars no configured secret names, read again from the home volume at that moment (a key pasted mid-session
is not known at start); either way the artefact
keeps only the env-var name the value resolved to. `IP` is empty for a
hostname target (the analyser treats it as unknown, not as a resolved address).

**Failed handshakes are reported, not treated as verified use.** The proxy records each terminating handshake failure
on the exact CONNECT entry (`Failed`) when it can identify the tunnel. A tunnel whose every terminating handshake
failed is not counted as a verified service in the after-run. It stays in the proposed egress allow set: certificate
pinning and missing session-CA trust look the same to the proxy, and a pinned client may work outside learn mode. When
the session is identifiable, the warning names the host or IP and describes possible causes, not a diagnosis; otherwise
the after-run reports an unattributed failure count.

**Handshake failures use goproxy's session number, not an IP heuristic.** goproxy reports each failed client handshake
to the proxy's `TLSHandshakeErrorHandler` with the CONNECT target and the request context; the channel never recovers
them by parsing a log line. It keys tunnels by the CONNECT's full 64-bit session number, which goproxy never reuses
within one proxy, follows the number when SNI names the tunnel, and charges the failure only when both the session and
target still match. A missing or mismatched session is left unattributed and counted in the artefact; the channel never
guesses which host behind a shared IP failed. Only the upgrade relay's warning join keeps goproxy's 16-bit warning
number, because the warning line is its only source.

**Every protocol upgrade is relayed and joined at teardown.** goproxy relays any valid `101 Switching Protocols`, not
only a WebSocket's, so the channel tracks each upgraded connection alike: Stop closes both ends and waits for its
pending relay warnings. A warning is pending only for a failure goproxy logs: that of a relay copy. On the client
connection only reads count, and only after net/http has handed it to a hijacker. net/http's own I/O, such as the
background read it aborts, and goproxy's writes outside its copies, such as the `close_notify` of a TLS half-close,
fail without a warning, and a relay would await one forever. A client's half-close is forwarded upstream, so a protocol
that answers after the client's stream ends still gets its reply; the relay then stays open until the upstream ends its
side or Stop closes it. An upgrade the channel cannot track is answered `502 Bad Gateway` instead of being relayed
untracked.

**The proxy log is a separate, bounded diagnostic file.** The proxy's warnings go to a unique
`<UserStateDir>/learn/proxy-logs/<startUnix>-<unique>.log` file (0600), opened on the first warning only, so a clean
session writes nothing and same-second sessions never share a file. The logger writes a fixed, value-free message for
known warning formats and a generic message for unknown formats; it never formats goproxy's arguments, which may carry
URLs, queries, or header values. Each line is capped at 512 bytes and each session log at 1 MiB. `ProxyWarnings` counts
all warnings even after truncation. Open, write, and close failures and truncation are reported separately. The log
never goes to the terminal, where it would interleave with the agent's TUI. It is not deleted with the session's
capture (the after-run deletes that), so the after-run can name it; `Prune` expires it after 30 days like an artefact,
whether the session finished, was cancelled, or its after-run failed. The log carries no raw request value, so it does
not weaken invariant 3.

**Stop is a completed teardown and a frozen observation.** The channel closes the listener and every accepted
connection, including hijacked CONNECT tunnels, cancels in-flight upstream requests, and waits for the connection
workers to complete before closing the diagnostic log and taking the observation snapshot. Pending genuine handshake
failures reach the snapshot; socket-close and request-cancellation errors caused by shutdown do not become proxy
warnings or policy denials. Concurrent and repeated Stop calls return the same completed observation.

A destination is identified by host, IP, port, path, and protocol, so the same host reached on two ports — two
CONNECT tunnels, say — is two entries, each with its own port and count, rather than one entry whose port is
whichever request arrived last.

A CONNECT tunnel is recorded as its own `connect` destination, accepted-successful, alongside any terminated `https`
entry for the same host. The tunnel is the floor: a client that pins certificates or speaks a non-HTTP protocol never
produces an inner request, so its destination would otherwise be invisible; the `connect` entry keeps it visible, and
its absence of attribution is what tells the analyser the request inside was never seen. A `connect` entry's `Success`
means the proxy accepted the tunnel, not that the upstream answered. A `deny` entry recorded before any request was
seen carries `Port: 0`, since no port was observed.

The recorded `Attribution` is one entry per `(host, path, credential, header name)`: the header **name**, the
configured secret's env-var name when exactly one secret matched, and whether its real value or its unsubstituted
placeholder crossed. Entries are per header so a real value seen on one header never vouches for another that carried
only the placeholder. An entry is recorded once the upstream answered, whatever the status, for the headers
actually forwarded: the proxy strips `Proxy-Authorization`. No header value crosses
the recorder or artefact API.

The transport matches by containment, since a value is embedded (`Bearer <value>`); an encoded value (HTTP Basic) and
query or body substitution are not recognised. Every configured secret takes part in the search — its placeholder is the
runtime's default `$MSB_<NAME>` when it configures none — and placeholders are removed before values are searched, so
one secret's text inside another's is not misread; an empty value or placeholder matches nothing. A value matching
several secrets names none. A match counts only in a header the secret's scope names (case-insensitively). A secret with
no scope counts in any known credential header; elsewhere its value must be at least 16 characters, so a local
provider's dummy key in `User-Agent` is not taken for a use. A header with no match is recorded by name only when it is
a known credential header or one a secret is scoped to.

The secrets reach the proxy when the run loads them, before the VM exists, so startup hooks and the agent daemon are
observed too.

The artefact stays on the host, is deleted after analysis by default, and is never uploaded. It is secret material
(invariant 3). An unreviewed artefact — a session whose owning process died — is swept at the next launcher start once
it is 30 days old. The artefact is uncapped: the recorder keeps one entry per distinct `(host, ip, port, path,
protocol)` and one attribution per distinct `(host, path, credential, header)` for the whole session, each found by a
linear scan, and `Save`/`Load` impose no size bound, so a session that generates many distinct paths or header names
can slow its own proxy, grow the launcher's memory and write a large file under the user state dir.

## Prerequisites and constraints

The pinned SDK (v0.7.16) exposes the outbound proxy (SOCKS4/5, HTTP CONNECT) and TLS interception, and its
`TLSConfig` carries the upstream-CA list T2 needs. The launcher config surfaces are in place:

- `#149` (landed) — the first-class outbound proxy surface; the channel points the sandbox at its proxy through it.
- `#151` (landed) — explicit interception control. Needed only to turn the runtime's own interception off; with it
  left on, the two layers chain and attribution still holds.
- The projection of our CA into the runtime's upstream-CA list (`TLSConfig.UpstreamCACerts`) is landed with the
  channel. See [CA generation and trust placement](#ca-generation-and-trust-placement).
- superradcompany/microsandbox#2080 — asks the runtime to log successful substitutions with destination and header
  field. If it lands, the channel work shrinks and the T1/T2 question is moot.

**Observation requires the policy at creation.** A learning session needs the launcher's proxy in the sandbox's
network config, which is creation-only. On an existing project VM the session therefore recreates it through the
normal reconfiguration path and its guards — the per-project creation lock, and the same keep/quit/restart prompt
when other clients are attached — with the prompt naming the temporary observation settings. The user's config is
never written for the overlay. If the observation channel cannot start for another reason, the run continues as a
passive read-back session, which establishes facts 1–3 and proposes no network change. It can still propose a static
secret whose endpoint the entry's own config names (the config-entry fallback in [findings and apply](findings-and-apply.md)),
since that needs no attribution. The launcher persists the overlay's fingerprint as the running VM's network state —
marked (`learn_recording`) and describing the user policy underneath it, so the recording proxy is never listed — so
the first ordinary run after a learning session sees the overlay gone and recreates the VM through the same path,
announced as the recording end
([reconfiguration decision](../../vm/reconfig-decision.md#learn-mode-recording-end-1836)).

The overlay replaces the VM's configured `network.proxy` with the local observation proxy. For either configured
protocol, it uses `http.Transport.Proxy`; the standard library handles CONNECT and cancellation. Transport errors are
replaced with a fixed guest-facing message. Only a 407 response for plain HTTP forwarded through a configured
`http-connect` proxy is replaced with a fixed body and no response headers, and recorded as a denial rather than
successful target use. A 407 returned by an HTTPS origin after CONNECT passes through unchanged, whether the configured
egress proxy is `http-connect` or `socks5`. Raw non-HTTP CONNECT tunnels are refused rather than dialled directly.
Plain `http://` requests go to an `http-connect` proxy in absolute form, so a CONNECT-only proxy refuses them; they are
never dialled directly. Without a configured proxy, the observation proxy dials HTTP(S) requests directly. It ignores
ambient proxy environment variables. Learn mode refuses to start with `socks4`. Proxy credentials stay on the host and
are not included in the VM overlay. Errors returned after `StartObservation` reads a configured proxy password use
fixed, credential-free messages because the run logs them when falling back to passive read-back.

## Known limitations

- **Policy-denied destinations are invisible under T2:** the runtime enforces the guest's egress before the
  proxy is consulted, so a destination the sandbox policy denies never reaches the proxy and is not recorded
  as a `deny`; a recorded `deny` is the proxy's own dial failure. The proxy's own dial originates host-side and
  bypasses the sandbox egress policy — a temporary widening.
- **QUIC/HTTP3 bypass:** only TCP consumers are covered, so the learned destination set is authoritative for
  TCP, not exhaustive; blocking QUIC and an explicit intercepted-port list are out of scope.
- **Certificate pinning:** the fallback to config-derived attribution is used with a warning, unverified.
- **`msb-trust java` / `chrome`:** the base image has neither, so those trust imports are unverified.
