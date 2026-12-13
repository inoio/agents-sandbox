---
description: 'Primary-source survey of pre-release hardening for a Go CLI shipping CGO/zig-cross-compiled linux/amd64, linux/arm64, and darwin/arm64 binaries via GitHub Releases and a sha256-pinned Homebrew formula. Covers each relevant `go build` flag, reproducibility (build id, SOURCE_DATE_EPOCH, cgo), SBOM/provenance/signing/govulncheck, Actions hardening, and the glibc-vs-musl constraint the embedded microsandbox FFI imposes.'
read_if: 'Reviewing or changing the release build flags, checksums/Homebrew/attestation/SBOM steps, reproducible-build claims, CGO/glibc/musl compatibility, or the warranty that a published agents-sandbox binary can be rebuilt or verified.'
---

# Release binary hardening for `agents-sandbox`

Compiled 9 Dec 2026 against Go 1.27.4 (the repo's toolchain), the Go toolchain source and docs,
the SLSA v1.0 spec, GitHub Actions docs, and the upstream tooling READMEs. Claims that could not
be tied to a primary source are called out in [Unverified or judgement-only](#unverified-or-judgement-only).

The repo already does more than the average Go CLI: `-trimpath`, `-buildvcs=false`,
`-ldflags "-s -w"`, a `checksums.txt`, sha256-pinned Homebrew URLs, `govulncheck`, `-race`,
deadcode analysis, and CodeQL. This change pins every third-party and GitHub-owned action to a
commit SHA, adds
provenance attestation, the `go mod verify`/drift check, the Zig glibc pin, Linux external-linker
stripping, and `persist-credentials: false`. Remaining open items: an SBOM, a binary-mode
`govulncheck`, signed tags, and a reproducibility claim that CGO makes conditional.

## What the Go flags actually do

Primary reference for all of these is `go help build` ([pkg.go.dev/cmd/go](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)),
plus `go help buildmode`, `go tool link`, and the release notes linked per flag.

### `-trimpath`

Removes absolute filesystem paths from the executable; recorded filenames become
`module@version/...` or the plain import path. Added in Go 1.13 explicitly "to improve build
reproducibility" ([Go 1.13 release notes](https://go.dev/doc/go1.13#go-command), [flag text](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)).

- **Relevance:** required for reproducible output and prevents leaking the builder's home
  directory into stack traces and build info. Also improves local build-cache reuse across
  worktrees.
- **Side effect worth knowing:** with `-trimpath` set, the go command deliberately stops recording
  `CGO_CFLAGS`/`CGO_LDFLAGS` in build info, because those can contain system paths
  (`go/src/cmd/go/internal/load/pkg.go`, quoted below). So `-trimpath` also removes the Zig
  `-isystem <ZIG_ROOT>/...` paths from the binary's metadata.
- **Cost:** none at runtime. **Status here:** already used for release builds.
- **Common practice:** yes, near-universal for released Go binaries.

### `-buildvcs`

`auto` (default) stamps VCS revision, commit time, and a dirty flag when the package, module, and
working directory are all in the same repo; `false` omits it; `true` errors when it cannot be
included ([Go 1.18 release notes](https://go.dev/doc/go1.18#go-command), [flag text](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)).

- **Relevance:** `auto` makes output depend on checkout state and adds `vcs.revision`,
  `vcs.time`, `vcs.modified` to build info. Go 1.24+ also appends `+dirty` to the module version
  when the tree is dirty ([go.dev/ref/mod](https://go.dev/ref/mod#versions)). Building from a
  tarball with no `.git` can also fail under `true`.
- **Tradeoff:** `-buildvcs=false` removes an independently useful commit identity from the binary,
  so inject the version via `-ldflags -X` (this repo does) and keep the commit identity in the
  release metadata/attestation instead.
- **Status here:** already `-buildvcs=false`. **Common practice:** common for release builds;
  dev builds often leave it `auto`.

### `-ldflags "-s -w"`

`go tool link` defines `-s` as "disable symbol table" and `-w` as "disable DWARF generation"
([cmd/link](https://pkg.go.dev/cmd/link)).

- **Relevance:** materially smaller binaries (commonly 20–30% for Go CLIs). No runtime cost.
  Panic traces still symbolicate from the pclntab; debuggers and DWARF-based profilers lose
  detail.
- **Side effect:** it does **not** remove Go build info. `go version -m` still reads module and
  build settings from a `-s -w` binary (verified below).
- **Status here:** already used. **Common practice:** yes for release, no for dev.

### `-buildmode`

`exe` is the default; `pie` produces a position-independent executable; the cgo/plugin/shared
modes are for libraries ([go help buildmode](https://pkg.go.dev/cmd/go#hdr-Build_modes)).

- **Relevance:** `pie` enables ASLR on Linux and is what hardened distros build. It slightly
  changes linking (more relocations) and is not the Go default on Linux.
- **Cost:** small size/startup cost; with `CGO_ENABLED=1` it uses external linking. **Common
  practice:** optional; most GitHub-released Go CLIs ship the default non-PIE `exe`. Not worth
  changing unless you have a distro-packaging requirement.

### `-gcflags` / `-asmflags`

Passed to `go tool compile` / `go tool asm` for the packages named on the command line; prefix the
value with `all=` (e.g. `-gcflags=all=-N`) to apply it to every package, dependencies included
([flag text](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)).

- **Relevance:** none of the usual release values are safe wins. `-N -l` disables optimization
  (debug only). `-B` disables bounds checking and is an unsafe performance hack. `-d=checkptr`
  is a debugging aid.
- **Verdict:** leave at defaults for release. **Common practice:** not used in release builds.

### `-tags`

Adds build tags for the build ([flag text](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)).

- **Relevance here:** the release build must **not** set `microsandbox_ffi_path` — that tag swaps
  the SDK's `//go:embed`ed FFI library for reading `$MICROSANDBOX_FFI_PATH` at runtime and would
  ship a binary that cannot find its FFI library.
- **`netgo` / `osusergo`:** see [CGO, resolvers, and libc](#cgo-resolvers-and-libc). They are not
  free wins for a host-side CLI.

### Build info and `go version -m` (`-buildinfo` control)

Go 1.18 embeds module versions, VCS info, and build settings (build/tool tags, compiler,
`CGO_ENABLED`, and cgo env vars when not trimmed), readable via `go version -m`,
`debug/buildinfo`, or `runtime/debug.ReadBuildInfo` ([Go 1.18 release notes](https://go.dev/doc/go1.18#go-command), [debug/buildinfo](https://pkg.go.dev/debug/buildinfo)).

There is **no `-buildinfo` flag** on `go build` or `go tool link`. The linker exposes `-buildid`
("record id as Go toolchain build id") and `-B` (ELF `NT_GNU_BUILD_ID` / Mach-O UUID); neither
controls module metadata ([cmd/link](https://pkg.go.dev/cmd/link)). `-ldflags=-buildid=` blanks
the Go build ID only. The toolchain documents no supported switch to omit build info; keep it —
it is what makes `govulncheck -mode binary` and `cyclonedx-gomod bin` possible.

### Reproducibility: `SOURCE_DATE_EPOCH`, build id, cgo

**Is the Go build ID a reproducibility problem? No, not by itself.** The build ID is a
content-derived hash of the build action and inputs; with the same source, flags, and toolchain it
is stable across directories. Verified on Go 1.27.4 with a trivial module: two builds from
different directories produced identical sha256 with `-trimpath -buildvcs=false` *without*
`-buildid=`, and again with it. `-buildid=` is belt-and-braces, not a requirement, and it discards
a useful binary↔build correlation id.

**Does Go consume `SOURCE_DATE_EPOCH`? No.** `grep -r SOURCE_DATE_EPOCH $GOROOT/src/cmd` returns
nothing on Go 1.27.4, and `go help environment` does not list it. Go binaries embed no build
timestamp; with `-buildvcs=false` they embed no commit time either. `SOURCE_DATE_EPOCH` matters
for the *archives* you attach (tar/zip mtimes), not for the ELF/Mach-O
([reproducible-builds.org](https://reproducible-builds.org/docs/source-date-epoch/)).

**CGO is the real caveat.** The go command's own comment is explicit:

> only include CGO flags if -trimpath is not set. (If -trimpath is set, it is possible that these
> flags include system paths.) If cgo is involved, reproducibility is already pretty well ruined
> anyway, given that we aren't stamping header or library versions.
> — [`go/src/cmd/go/internal/load/pkg.go`](https://cs.opensource.google/go/go/+/refs/tags/go1.27.4:src/cmd/go/internal/load/pkg.go), see also [go.dev/issue/52372](https://go.dev/issue/52372)

This repo's release build is `CGO_ENABLED=1`, so bit-identical rebuilds are only defensible when
the *whole* toolchain image is pinned: same Go, same Zig version, same Zig libc headers, same
`-target`. Even then, the external linker and the C library's own build can introduce differences.
Treat "rebuild and compare" as a same-image guarantee, not an any-machine guarantee.

## CGO, resolvers, and libc

`CGO_ENABLED=1` is not optional here: the microsandbox SDK's `core/internal/ffi` package has cgo
files, and `go list -deps` shows `runtime/cgo`, `net`, and `os/user` take their cgo variants.
Static linking and `CGO_ENABLED=0` therefore are not available without an SDK change.

**`-tags netgo`** makes package `net` prefer the pure-Go resolver ("reads system files directly
and sends DNS packets directly to servers") and excludes its cgo files
([`net/conf.go`](https://cs.opensource.google/go/go/+/refs/tags/go1.27.4:src/net/conf.go)). **`-tags osusergo`**
makes `os/user` use the pure-Go lookup instead of `getpwnam`
([`os/user` build tags](https://cs.opensource.google/go/go/+/refs/tags/go1.27.4:src/os/user)).

Both trade host-integration for self-containment. With cgo enabled, the default resolver can honor
NSS (`systemd-resolved`, mDNS `.local`, LDAP, corporate DNS) and `os/user` honors NSS identity.
For a CLI that runs **on the host**, not in the VM, forcing `netgo`/`osusergo` risks breaking
exactly those host setups. **Verdict: do not set them for the release build.** They matter only
if you need a fully static binary, which the SDK's cgo FFI rules out.

**glibc vs musl.** The release targets are `*-linux-gnu`, so Zig links against glibc. ELF symbol
versioning makes the runtime requirement the highest version among the symbols the binary actually
imports, not the version it was linked against: a binary linked against 2.28 headers still runs on an
older host as long as none of its imported symbols needs more than that host provides. Targeting a
newer libc usually raises the floor to that version, because the linker binds the newest default
version of a multiply-versioned symbol it is offered. Zig lets you
set the link-time floor with a target suffix such as `x86_64-linux-gnu.2.28`
([Zig targets](https://ziglang.org/documentation/master/#Targets)), and can target musl for a static
libc.

The binding constraint, though, is the embedded FFI shared object, not the Go binary. Inspecting
the SDK's bundled library:

```
libmicrosandbox_go_ffi-linux-amd64.so: ELF 64-bit LSB shared object, dynamically linked
NEEDED: libdl.so.2 libgcc_s.so.1 librt.so.1 libpthread.so.0 libm.so.6 libc.so.6 ld-linux-x86-64.so.2
GLIBC_2.28 (highest symbol version; arm64 the same)
```

So the shipped product needs a glibc host of at least 2.28 regardless of how the launcher is
linked, and a musl-static release is impossible until the SDK ships a musl build of that `.so`.
Pin the Zig glibc target to **2.28** (or whatever the SDK's next FFI raises it to) so the launcher
cannot acquire symbol versions above the library's floor.

## Supply-chain actions, with verdicts

Each item: what it does, relevance, cost, common practice.

### SBOM generation

`cyclonedx-gomod` emits CycloneDX from Go modules; `bin` derives it from a built binary's embedded
build info, `app`/`mod` from the module graph with build constraints
([README](https://github.com/CycloneDX/cyclonedx-gomod)). `syft` scans images/filesystems/archives
and emits CycloneDX/SPDX, and pairs with Grype ([README](https://github.com/anchore/syft)).
`go version -m` is not an SBOM: it is a module inventory with no package URLs, licenses, or
hashes.

- **Relevance:** consumer inventory and vulnerability triage; increasingly requested by downstream
  packagers. **Cost:** one step, seconds. **Common practice:** rising but not universal.
- **Caveat:** a Go-module SBOM will list the Go modules but not the Rust crates compiled into the
  bundled FFI `.so`. `syft` on the binary may or may not recover them. State the gap rather than
  implying full coverage.
- **Verdict:** add a per-target `cyclonedx-gomod bin` SBOM (or `syft <binary>`), attach it to the
  release, and optionally attest it (`actions/attest` with `sbom-path`).

### Build provenance / attestation

SLSA v1.0 Build L2 means signed provenance generated by a hosted build platform; L3 adds a
hardened platform ([SLSA levels](https://slsa.dev/spec/v1.0/levels)). GitHub's artifact
attestations are exactly L2 by default, using Sigstore and the workflow OIDC identity
([GitHub docs](https://docs.github.com/en/actions/concepts/security/artifact-attestations)).
`actions/attest-build-provenance` is now a wrapper over `actions/attest`
([README](https://github.com/actions/attest-build-provenance)). **`slsa-github-generator` is
archived**, and its README points at GitHub artifact attestations instead
([archived repo](https://github.com/slsa-framework/slsa-github-generator)).

- **What it gives you:** `gh attestation verify <binary> -R inoio/agents-sandbox
  --signer-workflow inoio/agents-sandbox/.github/workflows/ci.yml` proves the binary's digest was
  produced by that workflow in this repo. The `--signer-workflow` constraint matters: `-R` alone
  accepts an attestation from any workflow in the repository. This is the single highest-value
  addition: it binds the artifact you already checksum to the build that made it.
- **Cost:** one step plus permissions in a dedicated signer job:
  `permissions: { contents: read, id-token: write, attestations: write, artifact-metadata: write }`,
  then `uses: actions/attest@v4` with `subject-path` (or `subject-checksums: artifacts/checksums.txt`,
  which attests the entries, not the manifest file).
  Note `artifact-metadata: write` is the current documented permission set for `actions/attest`
  ([README](https://github.com/actions/attest)).
- **Caveat:** keep the signer out of the build job so the build and smoke-test steps never hold
  signing authority. That removes the direct minting path, but the signer still attests whatever
  self-consistent binary+digest pair the build job uploaded: the digest check guards artifact
  transfer, not a compromised build. The promise is therefore "this workflow built and validated
  this digest", not "every step that touched it was trustworthy". Have the signer download the
  artifact, check it against the digest recorded during validation, and attest that file (or pass
  `subject-digest`). Verifying is the point; link the `gh attestation verify` command from the
  install docs.
- **Verdict:** do it. Low effort, high value, now standard for public OSS releases.

### Cosign / Sigstore blob signing

Cosign signs blobs and OCI images, keyless via Fulcio + Rekor by default
([README](https://github.com/sigstore/cosign), [docs](https://docs.sigstore.dev/cosign/signing/overview/)).
`cosign sign-blob` produces a detached bundle verifiable against a workflow identity.

- **Relevance:** overlaps heavily with GitHub attestations for GitHub-hosted release assets. It
  adds value if you publish to an OCI registry, want a signature store independent of GitHub, or
  need non-GitHub verification. **Cost:** medium (extra tool, bundle assets, consumer education).
- **Verdict:** skip for now; the attestation covers the same threat with less machinery. Revisit
  if release assets move to an OCI registry.

### Reproducible-build verification

Rebuild the tag in a pinned container and compare bytes/digests. Go supplies the flags
(`-trimpath`, `-buildvcs=false`), and `-buildid=` if you want it; CGO limits the claim (above).

- **Relevance:** lets a third party confirm the binary matches source. **Cost:** medium — a
  reproducible container, pinned Zig/Go, and a comparison job. **Common practice:** rare for Go
  CLIs of this size.
- **Verdict:** worth doing *if* you pin and publish the build image; otherwise publish the exact
  toolchain versions and call reproducibility "same-environment" in the docs. Do not claim
  bit-for-bit reproducibility you cannot demonstrate.

### Dependency and vulnerability scanning at release time

`govulncheck` reports only vulnerabilities reachable from the analyzed build; it uses source
analysis or a binary's symbol table and exits non-zero on findings
([docs](https://pkg.go.dev/golang.org/x/vuln/cmd/govulncheck), [Go vuln](https://go.dev/security/vuln)).
The repo already runs it in CI (`make vulncheck`, `GOVULNCHECK_VERSION`).

- **Relevance:** catches stdlib and dependency CVEs at the commit, not at some later scan.
  **Cost:** already paid. **Common practice:** yes for security-conscious Go projects.
- **Verdict:** keep; additionally run `govulncheck -mode binary` on each release artifact before
  publishing. A `-s -w` binary retains the symbol/pclntab data the binary mode reads, but this
  specific combination is not spelled out in the docs (see flags).

### `go mod verify` / `GOFLAGS=-mod=readonly`

`go mod verify` checks that each module in the module cache still matches the hash recorded
there when it was downloaded; it is a cache-integrity check, not a re-comparison with `go.sum`
([module reference](https://go.dev/ref/mod#go-mod-verify)). The `go.sum` comparison and the
checksum-database authentication happen during download, not during verify. Since Go 1.16,
`-mod=readonly` is the default when no vendor directory is present
([flag text](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)), so builds already
refuse to silently rewrite `go.mod`/`go.sum`. Note that `go mod download` itself may fill a missing
`go.sum` entry, so a release that promises unchanged metadata must diff `go.mod`/`go.sum` after the
download and fail on drift.

- **Relevance:** proves the cached dependency content was not modified after download. **Cost:** seconds.
  **Common practice:** common as a CI step; `-mod=readonly` is usually implicit.
- **Verdict:** run `go mod download && go mod verify`, set `GOFLAGS=-mod=readonly` on the build, and
  diff the module files afterwards (cheap, auditable).

### Checksums and Homebrew pinning

Already done: `checksums.txt` with `sha256sum` format, and the formula's per-URL `sha256`
(`.github/workflows/ci.yml`, `Formula/agents-sandbox.rb`). This is the right baseline.

- **Gap:** `checksums.txt` is itself unsigned. Today a consumer must trust the same GitHub release
  for both the artifact and its digest. Attesting each binary with `subject-path` removes that
  circularity for the binary; `subject-checksums: checksums.txt` attests the *entries*, not the
  manifest file, so a consumer who only runs `sha256sum -c` still trusts an unsigned manifest.
  Signing the file with cosign is the alternative.
- **Verdict:** keep; attest each binary (the `attest` job does), and if manifest-only verification is
  offered, attest `checksums.txt` itself with `subject-path` too.

### GitHub Actions hardening

GitHub's secure-use reference recommends least-privilege `GITHUB_TOKEN` permissions, pinning
third-party actions to a full-length commit SHA (or using the newer workflow dependency
lockfiles, which it calls the strongest option), and auditing action source
([secure use](https://docs.github.com/en/actions/reference/security/secure-use)).

- **Pin by SHA:** done here — every third-party and GitHub-owned action reference is pinned to a
  commit SHA; local `./.github/workflows/…` reusables stay same-ref by design. The first-party
  actions are lower risk, but the guidance is uniform. **Cost:** low. **Common practice:**
  increasingly the norm; Dependabot maintains the pins.
- **Least privilege:** the `publish` job has `contents: write` + `pull-requests: write` because it
  creates the release and opens the formula-bump PR, plus `actions: write` to dispatch the docs
  deploy. That is justified. The `attest` job keeps
  `contents: read` and adds `id-token: write`, `attestations: write`, and `artifact-metadata: write`;
  the `release` job inherits only the workflow default.
- **`persist-credentials: false`:** checkout persists the token in local git config by default so
  later `git` commands are authenticated ([checkout README](https://github.com/actions/checkout#usage)).
  It is set on every `ci.yml` job except `publish` (which pushes the formula branch), so a
  compromised build step cannot push. **Cost:** trivial.
- **Verdict:** done in this branch; keep `publish`'s permissions narrow and the pins maintained.

### `git archive` and tag signing

`git tag -s` creates a signed tag (`-u` selects the key) ([git-tag](https://git-scm.com/docs/git-tag));
GitHub shows a Verified badge for signed tags when the key is registered
([GitHub docs](https://docs.github.com/en/authentication/managing-commit-signature-verification/signing-tags)).
`git archive` produces a tarball/zip from a tree ([git-archive](https://git-scm.com/docs/git-archive)).

- **Relevance:** a signed tag binds the release name to a commit; a signed/attested source archive
  gives consumers a stable source digest. GitHub's auto-generated "Source code" archives are
  generated on demand and are not a documented reproducible artifact — hence attach your own
  `git archive` output if you want one to pin. (This last point is widely relied on but not
  stated in a single GitHub doc; see flags.)
- **Cost:** low. **Common practice:** signed tags are common in security-sensitive projects;
  attached source tarballs are less common.
- **Verdict:** sign release tags; attach a `git archive` tarball only if you also attest it.

### Race detector and static analysis gates

`-race` is supported on the target platforms and instruments memory access
([flag text](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies)); race binaries are
for CI, never for release. The repo already runs `make test-race`, `golangci-lint`, `deadcode`,
and CodeQL.

- **Verdict:** keep as-is. Nothing to add at release time beyond ensuring the gates are required
  checks.

### Binary size and performance flags

- `-s -w` is the size win already in use.
- PGO (`-pgo=auto` or a committed `default.pgo`) can improve CPU a few percent; it is a build
  input that must be reproducible like any other ([go help build](https://pkg.go.dev/cmd/go#hdr-Compile_packages_and_dependencies), [PGO docs](https://go.dev/doc/pgo)).
- `-buildmode=pie` is a hardening option, not a size/performance one.
- **Verdict:** no change unless you have measurements; avoid `-gcflags=-B`.

## Verdict: ranked by value / effort

| Rank | Action | Value | Effort | Status | Notes |
| --- | --- | --- | --- | --- | --- |
| 1 | Add `actions/attest@v4` provenance in a dedicated `attest` job, one `subject-path` per binary | High | Low | done | SLSA Build L2; `gh attestation verify` becomes meaningful; `publish` creates `checksums.txt` later, so attest binaries rather than it |
| 2 | Generate per-target SBOMs (`cyclonedx-gomod bin`) and attach/attest | Medium–high | Low | open | State the Rust-FFI coverage gap |
| 3 | `persist-credentials: false` on build/test jobs; finish SHA-pinning actions | Medium | Low | done | Pure hygiene |
| 4 | `go mod verify`, explicit `-mod=readonly`, and a `go.mod`/`go.sum` drift check | Medium | Low | done | Auditable dependency integrity |
| 5 | Sign release tags (`git tag -s`) | Medium | Low | open | Verified badge on GitHub; needs a signing key outside the sandbox |
| 6 | Pin Zig glibc target to the FFI's floor (2.28) and verify `objdump -T` | Medium | Low | done | Prevents raising the host requirement by accident |
| 7 | Same-image reproducible-build check (pinned container, compare digests) | High assurance | Medium | open | CGO makes cross-machine claims unsafe |
| 8 | `govulncheck -mode binary` on each artifact | Medium | Low | open | Supplements the existing source scan |
| 9 | PIE build / PGO | Low–medium | Low–medium | declined | Only with a requirement or measurement |
| 10 | Cosign blob signing | Low (redundant here) | Medium | declined | Revisit if assets move to OCI |

## This repo's current state (for the diff)

Already in place: `-trimpath`, `-buildvcs=false`, `-s -w`, `-X main.version`, per-target
`checksums.txt`, Homebrew `sha256` pins, source `govulncheck` in CI, `-race`, deadcode, and CodeQL.
The release job now runs `go mod download && go mod verify`, sets `GOFLAGS=-mod=readonly` on the
build step, diffs `go.mod`/`go.sum` after the download, attests each binary in a separate `attest`
job that verifies the recorded digest and runs no build code, pins the Zig glibc
target, and disables persisted checkout credentials; every third-party and GitHub-owned action is
SHA-pinned. Still
open relative to the table: SBOMs, binary-mode `govulncheck`, signed tags, and any reproducible-build
verification. `publish` creates the release from downloaded artifacts, so attestation lives in the
`attest` job, not `publish`.

Two measured properties of this repo's actual binaries (Go 1.27.4, Zig 0.17.1):

- The launcher's own dynamic symbol requirement tops out at `GLIBC_2.3.2`; the glibc 2.28 floor comes
  entirely from the embedded FFI `.so`. Pinning the Zig target to `.2.28` keeps the launcher from
  drifting above the library, not the other way round.
- On Linux, `-s -w` alone did **not** strip the zig-linked ELF: the Go linker's `-s` covered only its
  own output while zig's external linker kept `.symtab` and `.debug_*` (a gcc-linked cgo build with
  the same flags is stripped). Adding `-extldflags=-s` to the Linux `build-release` line strips it,
  taking the amd64 artifact from 87.7 MB to 83.0 MB. The darwin build already receives `-Wl,-S -Wl,-x`
  from the Go linker, and ld64 keeps the dynamic symbol table it needs, so only the Linux line carries
  the extra flag.

## Unverified or judgement-only

- **GitHub auto-generated source archives are not documented as reproducible.** I could not find a
  primary GitHub statement guaranteeing stable bytes for the on-demand source tarball/zip; the
  safe claim is "do not pin them, attach your own `git archive` if you need a source digest."
- **`govulncheck -mode binary` on a `-s -w` binary.** The docs say binary mode uses "symbol
  information", and Go's pclntab survives `-s`; I did not find a doc that explicitly covers the
  `-s` (ELF symtab stripped) case. Verify with one release artifact rather than assuming.
- **Zig's default glibc version for `-target <arch>-linux-gnu`.** The mechanism (target suffix
  selects the libc version) is documented; the current default is not stated on the page I read.
  Check the built binary's `objdump -T | grep GLIBC_` before trusting it.
- **"Common practice" ratings** are judgement calls from the ecosystem, not sourced facts.
- **Cosign necessity.** Whether attestations alone suffice depends on your consumers; for
  GitHub-only distribution they do.
