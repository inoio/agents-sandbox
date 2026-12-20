---
description: 'Review of microsandbox v0.8.5 against the repo''s v0.8.4 pin - the full delta, the Go SDK surface changes, what breaks or changes for the launcher, known open issues, and the upgrade verdict.'
read_if: 'Deciding whether to bump `github.com/superradcompany/microsandbox/sdk/go` past v0.8.4; planning the 0.8.5 adapter bump and its drift-register/secret-store/test changes; or revisiting the host-DNS (#1102) and local-archive (`Not authorized`) upstream fixes.'
---

# microsandbox v0.8.5 release review

v0.8.5 is a worthy bump. It is source-compatible at the Go SDK level (one deprecation, otherwise additive), it fixes
the upstream root cause of #1102 (running sandboxes keeping stale host DNS), fixes the bind-mount `execve` regression
(#2121) that affects this repo's `/workspace` mount, and needs exactly one code change here: two entries in
`internal/sandbox/msb/translate.go`'s `ModifyOptions` drift register. The catch is a runtime behaviour change, not an
API change: literal secrets are now staged into a host secret store that defaults to the OS keyring, and a host with no
keyring fails sandbox creation. That will bite the headless `msb` journeys suite and any keyring-less Linux host unless
the upgrade also selects `MSB_SECRET_STORE=file`.

**Post-review update (2026-12-19):** the pin has moved to 0.8.7. Upstream 0.8.6/0.8.7 close the #2314, #2319, and
#2320 issues listed below (#2340, #2323, #2344), add Go-host SIGPIPE/SIGWINCH/SIGCHLD fixes, and bring dangling-only
image pruning, sandbox-wide secret passthrough, richer filesystem metadata, metrics sampling controls, and host
secret-store administration. The launcher classifies the new fields it does not model in
`internal/sandbox/msb/translate.go`; open feature follow-ups are #1253-#1257.

## What v0.8.5 is

[v0.8.5](https://github.com/superradcompany/microsandbox/releases/tag/v0.8.5) was released 2026-12-11 from commit
`051eb60`, the first 0.8.x patch since [v0.8.4](https://github.com/superradcompany/microsandbox/releases/tag/v0.8.4)
(2026-11-30). It is cut from `main` after the 0.9.0 release candidates, so it carries the 0.9.0-rc.1 feature set except
the opt-in supervisor/`linux-jail-v1` work (#2215), which remains 0.9-only. The release has **no "Breaking changes"
section**, and the [published changelog](https://github.com/superradcompany/microsandbox/blob/v0.8.5/docs/changelog/v0.8.5.mdx)
says existing local sandboxes continue to work unchanged.

Grouped contents (the release notes carry the complete entry list; these are the entries that can reach this launcher):

- **Network/runtime fixes that matter here**: host DNS resolvers refresh on configuration changes (#2316, closes #1998);
  hidden xattrs read as absent so `execve` works on bind mounts (#2125, the 0.7.16 regression #2121); exec stalls during
  continuous output (#2302); teardown races in stop/checkpoint cleanup (#2235); Nagle disabled on guest relay sockets
  (#2306); IPv6 zone preserved on host nameserver addresses (#2255); explicit IP literals allowed in plain-HTTP secret
  matching (#2261).
- **Parallel starts no longer hit 517.** #2213 (merged 2026-12-02, in this tag) takes the runtime's write lock at
  `BEGIN IMMEDIATE` instead of beginning the write transaction deferred, so `busy_timeout` covers a read-then-write
  start rather than failing it at once with `SQLITE_BUSY_SNAPSHOT` (SQLite 517, #2212); this is the fix that lets this
  repo's `msb` suites retire their 500 ms launch pacing (#979).
- **Features**: non-root guest `/dev/kvm` (#2265); live env/workdir modification (#1891); add/remove mounts on restart
  or next start (#1739); host keyring secret store plus auto-storage and migration of literal secrets (#2260, #2300,
  #2309, #2328); snapshot-restore DNS rebind control (#1951); Cloud `standard` tier renamed `performance` (#2254);
  offline Sandboxfile checks (#2224); Windows ICMP echo (#2207).
- **Performance**: inline `ReadFile`/`WriteFile` agent RPCs (#2241); trimmed boot fsyncs and sealed Linux init memfd
  (#2272); skipped launch-probe spawns (#2141); direct by-name cloud volume routes (#2279).
- **Image/cache**: legacy local-archive provenance recovery (#2201) was **reverted** in #2267, with a documented manual
  recovery path instead; unordered OCI config sets canonicalized in the cache (#2266); old disk layers cleaned up after
  growth/compaction (#2046, #2044).
- **Secrets/registry**: literal secrets auto-stored (see below); registry `auth.secret_name` files now require one
  filename component, no links, and owner-only permissions.
- The rest is docs, CI, tests, Windows/macOS-only fixes, and dependency refreshes.

## Go SDK delta (v0.8.4 → v0.8.5)

Both modules moved: `sdk/go` v0.8.5 (tag commit `7970ea4`) requires `sdk/go/core` v0.8.5
([proxy metadata](https://proxy.golang.org/github.com/superradcompany/microsandbox/sdk/go/@v/v0.8.5.info)). The
exported Go surface change is small:

| Change | Where | Compatibility |
| --- | --- | --- |
| `ComputePerformance` added; `ComputeStandard` kept but now aliases `ComputePerformance` (`"performance"`) | [`sdk/go/core/context_remote.go`](https://github.com/superradcompany/microsandbox/blob/v0.8.5/sdk/go/core/context_remote.go) | Deprecation only, except callers that relied on the old `"standard"` wire value (this repo uses neither) |
| `SecretSourceStore(reference)` added | [`sdk/go/core/options.go`](https://github.com/superradcompany/microsandbox/blob/v0.8.5/sdk/go/core/options.go) | Additive |
| `RestoreNetworkOptions` / `WithRestoreNetwork` and `RestoreConfig.DNSRebindProtection` added | [`sdk/go/core/restore.go`](https://github.com/superradcompany/microsandbox/blob/v0.8.5/sdk/go/core/restore.go) | Additive; this repo does not restore snapshots |
| `ModifyOptions.Mounts` / `ModifyOptions.MountsRemove` added, plus a native capability marker `msb_sandbox_modify_mounts_supported` | [`sdk/go/core/modify.go`](https://github.com/superradcompany/microsandbox/blob/v0.8.5/sdk/go/core/modify.go) | Additive fields, but they break this repo's reflection drift register (below) |
| `MetricsStreamHandle.Recv` documented and implemented to return `(nil, nil)` when the sandbox stops | [`sdk/go/core/sandbox.go`](https://github.com/superradcompany/microsandbox/blob/v0.8.5/sdk/go/core/sandbox.go) | Behaviour fix matching the existing launcher contract |

The embedded native library and runtime pin also changed: `setup.go`'s `sdkVersion` is `"0.8.5"`, so
`msb.PinnedRuntimeVersion()` becomes 0.8.5 and `internal/sandbox/runtime` repairs the private-home `msb`/`libkrunfw`
pair on the next run. No `go` directive or dependency change beyond the core version.

## What the launcher must change

**CI installer pin.** `.github/workflows/msb-suite.yml` verifies the release's `install.sh` against a
repository-pinned SHA-256 and installs the version named by `go.mod`. A go.mod bump must update that pin to
`9816da4b7c3d7ac04bccbeb23f12ae908621d2a4e9d15b8c6ab665b9f9f81b71` (v0.8.4's was `15ca4cdb...`), or the
`msb` job fails with a checksum mismatch before any test runs.

**One required code change.** `translate.go` classifies every field of `msbSdk.ModifyOptions` as projected or
deliberately not modelled; `TestSDKStructFieldsAreClassified` fails on any unclassified field. A scratch copy of this
repo with the module bumped fails exactly with:

```
unclassified microsandbox.ModifyOptions fields (add to projected or notModeled): [Mounts MountsRemove]
```

At the time of this review, adding both to `modifyNotModeled` (mount changes were applied by a recreate, not live)
made the package tests and `go build ./...` pass; #1311 (which supersedes #1280) now projects both and applies env
and extra-mount changes live. I verified the bump and that fix in a copy at `/tmp/asb-bump`: the `msb`, `runtime`, `doctor`,
`image`, `vm`, and `session` packages all pass, and there are no other compile breaks.

**The secret-store default is the real decision.** Since #2300, a local create with a literal `SecretEntry.Value`
stages the value into the host secret store and rewrites the config to a `msb-managed/...` reference before persisting.
The default backend is the OS keyring (`SecretStoreMode::from_env` defaults to `Keyring`; the precedence is
`managed.json` > `MSB_SECRET_STORE` > `config.json` > keyring). On Linux the `keyring` crate is built with
`linux-native-sync-persistent`, which pulls in *both* the kernel-keyutils and the D-Bus Secret Service backends, and the
default entry builder is Secret Service — so a host with no session bus fails with `DBus error` even though
`/proc/keys` exists. The Go SDK links the same `microsandbox` crate with the same `keyring` feature, so the FFI path
behaves like the CLI reproduced below, not like a keyutils-only build. If the keyring write fails, staging fails and
creation fails; there is no fallback. This launcher always passes literal values (`envsecret.BuildSecretsFromSpecs` →
`msb.Secret.Env(envVar, spec.Value, ...)`), so every secret-configured run takes that path.

I confirmed the failure with the released 0.8.5 `msb` binary on this keyring-less dev VM (no session D-Bus):

```
$ printf 'test-value' | MSB_HOME=/tmp/msbhome085 ./msb secret set probe --value-stdin
error: ... Platform secure storage failure: DBus error: ... set MSB_SECRET_STORE=file ...
$ printf 'test-value' | MSB_HOME=/tmp/msbhome085 MSB_SECRET_STORE=file ./msb secret set probe --value-stdin
  ✓ Stored secret       probe
```

That affects two things in this repo:

- `test/msb/journeys` seeds a literal secret (`secretSpikeKey` in `steps_secret.go`) and `test/msb/driver`'s
  `IsolatedEnv` deliberately strips `MSB_*` (it is not in `isolatedEnvKeep`). On a CI runner without a keyring the
  secret-spike journeys would fail at sandbox creation unless the runner sets `MSB_SECRET_STORE=file`.
- A user on a headless Linux host or inside a container/VM without a Secret Service gets a create failure with the
  upstream hint, where 0.8.4 stored the value inline in `msb.db`. Desktops with a keyring are unaffected.

The launcher's own `MSB_HOME` is private, so an owner-private file store (`MSB_SECRET_STORE=file`, files under
`$MSB_HOME/secrets`) is consistent with the rest of its state and avoids keychain prompts on macOS. Setting that
unconditionally is a security trade (keyring-at-rest vs 0600 files); setting it only for the test suite is the minimum
to keep CI green. Either needs a deliberate decision and a changelog note.

## Behaviour changes worth taking

- **#1102 is fixed upstream.** #2316 is the merged form of #2002: it re-reads `/etc/resolv.conf` on demand (throttled to
  once per 5 s) on Linux and watches macOS system configuration, so a running sandbox follows a host Wi-Fi/VPN change.
  Explicit `nameservers` stay pinned, so the launcher's existing `network.dns-servers` path is unchanged. The
  stop+run workaround in [microsandbox-dns-host-change.md](microsandbox-dns-host-change.md) becomes unnecessary once the
  VM runs the 0.8.5 runtime; an already-running VM keeps its 0.8.4 runtime until restarted. That note's "upstream status"
  section is now stale.
- **Bind-mount `execve` works again.** #2125 fixes the 0.7.16 regression where an ELF executed from a bind mount returned
  `EACCES`. This is direct value for the `/workspace` bind, and the fix covers named volumes too: verified on 0.8.5, an
  ELF on a volume mounted at `/home/dev` executes, and Claude Code's installer runs end to end there (the pre-fix 0.8.4
  runtime returns `EACCES`). Tools can therefore install into the home volume's `~/.local/bin` instead of a root-owned
  image path; the `claude-agent` recipe relies on this.
- **Metrics stream ends cleanly.** #2226 makes `Recv` return `(nil, nil)` when the observed run stops. The pressure
  watcher in `session/pressure_watch.go` already handles that signal (it closes and returns; after samples it does not
  record a `ReadErr`), so the change removes a spurious "not running; metrics are unavailable" read error at teardown.
  Its comment describing the old per-tick error is now wrong and should be updated.
- **Non-root guest KVM.** #2265 makes agentd create `/dev/kvm` as `0666` on every boot, so `vm.ensureGuestKVM`'s
  `chmod 0666` is redundant for every reachable state: an already-running VM was opened by the launcher that booted
  it, and a restart boots the new agentd. The 0.8.5 bump removes the function and its flow test.
- **Exec resilience.** #2302 fixes new execs waiting behind continuous output, which is relevant to agents that stream
  heavily.
- **No image-cache improvement.** #2267 reverted #2201, so the legacy local-archive provenance fix is not in 0.8.5. The
  known `registry error: Not authorized` path after a failed v0.7→v0.8 cache refresh is unchanged; the migration guide
  now documents reloading the archive or save/reload recovery instead.

## Known issues in/around 0.8.5

No regression has been filed specifically against 0.8.5 at review time (the release is hours old). Open issues that
predate it and are **not** fixed by the bump:

- [#2319](https://github.com/superradcompany/microsandbox/issues/2319): a Go SDK call cancelled during the catalog open
  leaves `install_exclusive` held by the live process for 30 minutes. Reproduced on 0.8.3/0.8.4 and still present on
  `main`. This is relevant because the adapter resolves a `LocalContext` per operation; a cancelled operation can wedge
  every later SDK call in that process. A long-lived launcher process would feel it; a one-shot run would fail for its
  lifetime. Not a reason to skip 0.8.5, but worth knowing.
- [#2320](https://github.com/superradcompany/microsandbox/issues/2320): a rare graceful-stop hang in `draining`.
- [#2314](https://github.com/superradcompany/microsandbox/issues/2314): TCP proxy stalls when the guest reply channel is
  full.
- [#2311](https://github.com/superradcompany/microsandbox/issues/2311): secret host eligibility expires with the DNS
  TTL, which can kill a long sandbox under `block-and-terminate`.
- [#2326](https://github.com/superradcompany/microsandbox/issues/2326) is a breaking network-config refactor targeted at
  0.9.0, not 0.8.x.

## Verdict

Upgrade. The patch line is compatible, the required adapter change is two map entries, and it retires two real defects
(stale host DNS, bind-mount `execve`) plus the metrics-stream read error. Pair the bump with:

1. `go get github.com/superradcompany/microsandbox/sdk/go@v0.8.5` and `go mod tidy` (core follows).
2. Add `Mounts`/`MountsRemove` to `modifyNotModeled` in `internal/sandbox/msb/translate.go`.
3. Decide the secret-store mode before shipping: at minimum set `MSB_SECRET_STORE=file` for the `msb` journeys child
   env, and decide whether keyring-less hosts should get a launcher-set default or a documented preflight.
4. Refresh the docs this invalidates: the DNS research note, the metrics-stream comment in `pressure_watch.go`, the
   nested-virt comment, and `guides/msb-sdk-integration.md` (SDK line, §1.4, §1.9's materialization/runtime-version
   notes).
5. Add the changelog fragment required by `CONTRIBUTING.md`.

A rerun of the #1102 scenario after upgrading should confirm the DNS fix on the new runtime; a single restart of an
existing over-0.8.4 VM is required because the running VM keeps its original runtime and guest agent.
