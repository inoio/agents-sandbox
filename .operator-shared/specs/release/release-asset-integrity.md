---
description: 'Contract for verifying a downloaded release asset before the self-update installs it (#338): the release publishes one `checksums.txt`, the updater verifies SHA-256 against it, every metadata failure is fail-closed, and each binary carries a Sigstore provenance attestation.'
read_if: 'Changing the self-update download/verify/replace path, the release/attest job''s asset, checksums or attestation publishing, or `internal/upgrade`''s checksum handling.'
---

# Release asset integrity

## Publishing (`.github/workflows/ci.yml`, `publish` job)

- Each release — prereleases included, so canary installs verify too — publishes one `checksums.txt`
  asset beside the binaries, in standard `sha256sum` format: one line
  `<64-hex><two spaces><asset-name>`, with the flat asset names as uploaded. The `Write checksums.txt`
  step runs before `Create GitHub Release` and covers every `agents-sandbox-<target>` artifact; the
  release step uploads `artifacts/checksums.txt` alongside `artifacts/*/agents-sandbox-*`. The
  per-target `.sha256` the `attest` job checks lives under `digest/` inside the action artifact, so it
  is neither published nor swept into `checksums.txt`.
- The same artifacts feed the Homebrew formula bump, so the published digest and the formula digest
  stay consistent.

## Verification (`internal/upgrade`)

- `installRelease` is the whole download → verify → replace path: it downloads the platform asset,
  fetches `checksums.txt` for the same release tag, compares the downloaded file's SHA-256 with the
  asset's entry, and only then calls `replaceExecutable`. The replacement is unreachable unless
  verification passes.
- Fail-closed on every metadata problem: a mismatched digest, a missing `checksums.txt` (non-200),
  and a missing or malformed entry for the asset all return an error before the rename; the temp file
  is removed and the running binary is untouched.
- `checksumForAsset` parses the `sha256sum` shape; a line that names the asset with any other shape is
  malformed. Whitespace is collapsed and the digest is validated as 64 hex characters, and a duplicate
  entry for the asset resolves to the first match.
- `assetName()` is the single source of the flat asset name, shared by the download URL and the
  checksums lookup.

## Provenance

- A dedicated `attest` job creates a Sigstore-backed provenance attestation for each
  `agents-sandbox-<target>` binary. That job runs no build code: it downloads the uploaded artifact,
  requires the recorded `.sha256` to contain exactly one well-formed entry naming that target, hashes
  the same fixed path it then attests, and compares the two. It attests with `actions/attest`
  (`subject-path`) under `contents: read`, `id-token: write`, `attestations: write`, and
  `artifact-metadata: write`, so the build and smoke-test steps never hold signing authority. A consumer can verify a
  downloaded binary with `gh attestation verify <binary> -R inoio/agents-sandbox
  --signer-workflow inoio/agents-sandbox/.github/workflows/ci.yml`, which proves the
  digest was produced by this repository's release workflow rather than merely published beside a
  matching checksum.

## Known limitation

- `checksums.txt` is fetched over the same TLS channel as the asset, so it detects a corrupted or
  swapped download and an inconsistent CDN, not an active intermediary that rewrites both. It is not
  a signature; use the provenance attestation (above) when the install path can reach GitHub's
  attestation store. Blob signing with cosign (#681) would add little while the assets are hosted only
  on GitHub Releases.
