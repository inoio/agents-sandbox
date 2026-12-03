---
description: Verification against the microsandbox runtime source, model types, SDK, changelog and docs of whether the secret-substitution proxy can substitute a placeholder that appears base64-encoded in an Authorization Basic header. Verdict is yes, since the v0.4.4-v0.4.6 release window; issue #999's base64 premise is incorrect.
read_if: Answering whether base64/Basic-auth placeholders substitute, working issue #999 (docker login / registry auth from a startup hook), reviewing the "base64 wrapping defeats substitution" claim, or considering a substitution-aware Basic-auth path.
---

# Base64-encoded secret placeholder substitution in microsandbox

Research note, compiled 3 Dec 2026. Investigated against the microsandbox runtime source that ships
with the SDK the launcher pins (`github.com/superradcompany/microsandbox@v0.8.3`, fetched as a Go
module dependency), the Go SDK (`.../sdk/go{,/core}@v0.8.3`), the shared model crate, the upstream
changelog, and the upstream CLI/API docs. No secondary write-ups were used for the verdict.

## Verdict

**Yes.** The runtime decodes an `Authorization: Basic <base64>` header, substitutes the placeholder
inside the decoded `user:password`, and re-encodes it. This has shipped since the week of 15 May 2026
(v0.4.4–v0.4.6) and is present unchanged in v0.7.15/0.7.16 and every v0.8.x. It is **not**
version-dependent for any runtime agents-sandbox can pin. The base64 half of issue #999's premise —
"the literal `$MSB_<NAME>` never reaches the proxy, so it is never substituted" — is **incorrect**:
the proxy base64-decodes the Basic credentials *before* matching the placeholder.

The request-header substitution path in the pinned runtime is explicit:

```rust
// crates/network/lib/engine/secrets/handler.rs:416-421
if is_authorization_header(line)
    && let Some(replaced) = self.substitute_basic_auth_header(line)
{
    return Some(replaced);
}
Some(line.replace(&self.placeholder, &self.value))
```

```rust
// crates/network/lib/engine/secrets/handler.rs:424-440
fn substitute_basic_auth_header(&self, line: &str) -> Option<String> {
    let decoded = decode_basic_credentials(line)?;
    if !decoded.contains(&self.placeholder) {
        return None;
    }
    let (name, _) = line.split_once(':')?;
    let replaced = decoded.replace(&self.placeholder, &self.value);
    Some(format!(
        "{name}: Basic {}",
        BASE64.encode(replaced.as_bytes())
    ))
}
```

`decode_basic_credentials` splits the scheme, accepts `Basic` case-insensitively, decodes with
standard RFC 4648 base64 (`general_purpose::STANDARD`), and requires valid UTF-8
(`handler.rs:2739-2750`). The same decode-and-match also runs on the *blocking* path, so sending a
base64-wrapped placeholder to a host the secret is neither `allow`ed nor passed through to is
detected and blocked (`handler.rs:374-380`, `2838-2853`; test `basic_auth_encoded_placeholder_is_blocked_for_wrong_host`, `handler.rs:5443-5456`). HTTP/2 intercepted requests substitute it too
(test `tls_intercepted_http2_substitutes_query_and_basic_auth`, `handler.rs:6401-6440`).

## Mechanism and where it lives

The pipeline is: Go SDK value type → FFI JSON → runtime `SecretBuilder` → per-request header handler.

1. **Go SDK surface** — `core@v0.8.3/options.go:1543-1553` defines `SecretSubstitution{Headers *bool;
   HeaderFields []string; Query bool; Body bool}`; there is no separate `basic_auth` field, because
   Basic-auth substitution is folded into `Headers`. `SecretEnvOptions` and `SecretEntry` carry it
   (`options.go:1509-1567`). The FFI JSON shape is `internal/ffi/ffi.go:2386-2405`
   (`SecretSubstitutionOptions{headers, header_fields, query, body}`), and the native adapter maps it
   in `sdk/go@v0.8.3/native/src/lib.rs:1981-2035`: it calls `substitute_in_header_fields(...)` when
   `header_fields` is non-empty, then `substitute_in_headers(headers)` only when `headers` is `Some`.
2. **Default is on.** A nil Go `Headers` is omitted from the JSON, so the runtime's
   `SecretSubstitution` deserializer applies `#[serde(default = "default_true")]`
   (`packages/microsandbox-types/rust/lib/domain.rs:2585-2588`), and the builder starts from
   `SecretSubstitution::default()` with `headers: true`
   (`crates/network/lib/model/config/builder.rs:759-772`; defaulted at `domain.rs:2835-2844`).
   `substitute_in_header_fields` also sets `headers = true` (`builder.rs:888-895`).
3. **Header-field scope still applies.** `substitute_in_header_line` first checks
   `header_field_allowed(...)` (`handler.rs:412-414`). With the default empty `header_fields`, every
   header qualifies. With a non-empty list, `authorization` must be listed or the base64 path does not
   run and the unchanged placeholder is forwarded (tests
   `header_field_allowlist_scopes_basic_auth`, `handler.rs:4236-4253`, and
   `header_field_allowlist_forwards_basic_auth_when_authorization_excluded`, `handler.rs:4256-4268`).
4. **Changelog / docs.** `docs/changelog/2026-05-15.mdx:72`: "Placeholders inside
   `Authorization: Basic <base64>` headers are now decoded, substituted, and re-encoded." The CLI docs
   state the gating rule: "Basic authentication follows the header setting"
   (`docs/cli/configuration.mdx:338`). The cloud API schema still exposes a distinct `basic_auth`
   field defaulting true (`docs/api-reference/openapi.json:8603-8624`); the local model folded it into
   `headers` (the v0.5.0 compat layer maps legacy `basic_auth` into `headers`:
   `packages/microsandbox-types/rust/lib/compat/v0_5_0/local/secrets.rs:172`).

## Version dependence

- The base64 Basic-auth path exists in every runtime present in the module cache and referenced by the
  repo: v0.7.16, v0.8.1, v0.8.3, v0.8.4 (the function block is byte-identical across v0.7.16–v0.8.3;
  v0.8.4 shifts by five lines). So the repo's referenced runtime `0.7.15`/`0.7.16` behaviour already
  includes it.
- The feature was announced the week of 15 May 2026, against releases v0.4.4/v0.4.5/v0.4.6
  (`docs/changelog/2026-05-15.mdx`), so it predates the entire 0.7.x line.
- agents-sandbox does not choose an independent runtime: `runtime.PinnedRuntimeVersion()` returns the
  linked SDK's `SDKVersion()` (`internal/sandbox/msb/msb.go:49-51`), the module pins
  `.../sdk/go v0.8.3` (`go.mod`), and that SDK both embeds the 0.8.3 FFI library and downloads the
  0.8.3 runtime (`sdk/go@v0.8.3/setup.go:15-17`). The verdict holds for the launcher as configured.

## What is *not* supported

The support is narrow and deliberate. None of the following contradicts the verdict but bounds it:

- **Only the `Authorization` header, `Basic` scheme.** The decode path is gated on
  `is_authorization_header` (`handler.rs:2143-2149`) and an `eq_ignore_ascii_case("basic")` scheme
  check (`handler.rs:2742-2750`). A base64 blob in any other header, or a `Bearer <base64>` token, is
  not decoded; a base64 payload in a request body is not decoded either (body substitution is a
  literal-match mode). So "arbitrary base64-transformed placeholders" are not supported — only Basic
  auth.
- **Standard base64, UTF-8, whole header.** `general_purpose::STANDARD` (padded, not URL-safe) and
  `String::from_utf8` (`handler.rs:2748-2749`). Docker Basic auth uses standard base64, so this is
  compatible.
- **Header substitution must be enabled.** `headers: false` disables it
  (test `basic_auth_encoded_placeholder_is_not_replaced_when_scope_disabled`, `handler.rs:5459-5476`);
  a non-empty `header_fields` that omits `authorization` also disables it for that header.
- **TLS identity / plain-HTTP rules are unchanged.** Substitution still requires the allowed-host /
  TLS-identity conditions; the base64 decode is orthogonal to them. A plain-HTTP request to an allowed
  host is still blocked.

## What the SDK surface would look like if it needed exposing

It needs no new surface: the capability is reachable today through the existing
`SecretSubstitution.Headers` (default true) and `HeaderFields`. The launcher's builder leaves
`Substitution.Headers` nil and only sets `HeaderFields` from configured `header_fields`
(`internal/sandbox/envsecret/secrets.go:65-76`), so a secret with no `header_fields` — the launcher
default — substitutes base64 Basic auth without any change. A secret scoped to
`header_fields: [authorization]` also works. The capability is structurally available because Basic
auth is modelled as a header-scheme-aware sub-case of header substitution, not as a separate
transport mode that the SDK would have to opt into.

## Implications for agents-sandbox / issue #999

- **The base64 claim in #999 is wrong.** A guest that runs `docker login -u user -p '$MSB_PASSWORD'`
  against a registry will have `~/.docker/config.json` store `base64("user:$MSB_PASSWORD")`, and the
  daemon sends `Authorization: Basic <that>`; the proxy decodes it, finds the placeholder, and
  substitutes the real password, provided the destination host is in the secret's allowlist and the
  request is TLS-terminated. The issue should be corrected rather than treated as a hard
  mechanism limitation.
- **The ordering blocker in #999 remains real and independent.** Hooks run before
  `startDockerdIfPresent` (`internal/sandbox/vm/setup_sandbox.go:315-327`), and hooks do not run on the
  daemon-restart path, so a hook cannot reach the daemon regardless of substitution.
- **Remaining registry-auth caveats to check before declaring #999 solved.** Distribution's Bearer
  token flow sends the `Basic` credential to the `realm` (token-service) host, which can differ from
  the registry host; that realm must appear in the secret's `hosts`/`allow`. A plain-HTTP registry or
  a `tls-bypass`ed host is blocked under strict mode (`specs/network-and-secrets/interception-and-proxy.md`).
  These are allowlist/TLS facts, not base64.
- **Host-side registry auth is a different path and unchanged.** The launcher resolves image-build
  credentials from the host Docker CLI config and sends them base64url-encoded JSON in
  `X-Registry-Auth`/`X-Registry-Config` (`internal/sandbox/docker/registryauth.go:28-72`); that is the
  builder talking to a registry, not the VM guest, and does not involve the secret proxy.

## Primary sources

- Go SDK public types: `$GOMODCACHE/github.com/superradcompany/microsandbox/sdk/go/core@v0.8.3/options.go:1509-1567`.
- SDK→FFI JSON: `.../sdk/go/core@v0.8.3/internal/ffi/ffi.go:2386-2405`.
- Native FFI adapter: `.../sdk/go@v0.8.3/native/src/lib.rs:1981-2035`.
- Runtime header handler: `.../microsandbox@v0.8.3/crates/network/lib/engine/secrets/handler.rs`
  (substitution `401-440`, decode `2739-2750`, blocking matchers `2838-2853`, allowlist tests
  `4236-4268`, substitution/block/disable tests `5419-5476`, HTTP/2 test `6401-6440`).
- Shared model: `.../microsandbox@v0.8.3/packages/microsandbox-types/rust/lib/domain.rs:2585-2624`,
  `2835-2844`; legacy mapping
  `.../packages/microsandbox-types/rust/lib/compat/v0_5_0/local/secrets.rs:172`.
- Runtime builder defaults: `.../microsandbox@v0.8.3/crates/network/lib/model/config/builder.rs:759-772`,
  `871-895`.
- Upstream changelog: `.../microsandbox@v0.8.3/docs/changelog/2026-05-15.mdx:72`.
- Upstream docs: `.../microsandbox@v0.8.3/docs/cli/configuration.mdx:338`;
  `.../docs/api-reference/openapi.json:8603-8624`.
- Repo: `internal/sandbox/envsecret/secrets.go:65-76`, `internal/sandbox/msb/msb.go:49-51`,
  `internal/sandbox/docker/registryauth.go:28-72`,
  `.operator-shared/specs/network-and-secrets/secret-header-scoping.md`,
  `docs/configuration/secrets.md`.

## Unverified / limits of this note

- The precise patch release in the v0.4.4–v0.4.6 window that first carried Basic-auth substitution is
  not pinned here; the changelog attributes it to that week. It is present by v0.5.0 (compat layer).
- No runtime was executed (the dev VM has no working KVM), so the verdict rests on the shipped source
  and tests, not a live substitution. The tests above are upstream-authored and exercise the exact
  handler code the launcher config reaches.
- Whether a specific Docker registry's token-realm host is covered by a given secret's allowlist is a
  per-project configuration question, not answered here.
