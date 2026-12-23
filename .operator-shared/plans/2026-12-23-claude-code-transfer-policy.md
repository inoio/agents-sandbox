---
description: 'Proposal for the second reviewed strict-transfer policy (claude-code settings.json, #821): what the existing policy seam already carries, what is opencode2-specific, the work that should precede it (#1294, #1302), the claude-code rows, and open decisions.'
read_if: 'Planning or reviewing a strict-transfer policy for a harness other than opencode2, claude-code settings.json seed or write-back (#821), or the shared-unit refactors #1294 and #1302.'
---

# A second reviewed transfer policy: claude-code `settings.json`

Date: 2026-12-23. Status: proposal, nothing implemented. Evidence is the code on `main` at this date; claims marked
*unverified* were not checked against claude-code itself.

## What exists

`transfer.TransferPolicy` is already harness-neutral: `FileSupported`, `UnitMember`, `SpellingPairs`, `Decides`,
`DecidesContainer`, `Compare`, plus the optional `WriteBackPolicy` (consent, unit files, managed file, provider
entries). Dispositions include `StaticCredential` (a literal replaced by a scoped secret) and `AuthorizedReference`.
`PolicyFor` registers only `opencode2`. The seed (`internal/firstrun/seed_transfer.go`) and the write-back
(`transfer/writeback.go`) both consume the interface.

## What is opencode2-shaped

- The `{env:NAME}` reference form, its secret offer (#1343), and the reference scanner in `secretbinding`: opencode's
  syntax. claude-code's `settings.json` holds literal values in a top-level `env` table and has no reference form
  (*unverified*), so the offer does not apply and the literal-credential path carries the work.
- Unit rules live twice: the seed hand-rolls walking, spelling and provider checks (`holdsFixedGroup`) while the
  write-back uses `mergeUnit`, which also refuses overlapping values and split ordered groups (#1294).
- File sets, unit members, the managed file, provider layouts and credential stores are spread over `agent`,
  `transfer` and `readback` (#1302).

## Order

1. **#1294**: one unit implementation for seed and write-back. A second policy would otherwise inherit two
   diverging rule sets.
2. **#1302**, scoped to what a second harness needs: one descriptor per harness for file names, unit members,
   managed file and credential stores, so profile, policy and read-back cannot disagree. The full opencode2
   consolidation is not a prerequisite.
3. **The claude-code policy**, seed first, write-back after.

## claude-code rows (seed)

Reviewed exact paths only, everything else refused or left to the user tier as for opencode2:

- Allow plain settings that carry no credential or command (for example `model`, `theme`, `permissions` lists).
- `env.ANTHROPIC_API_KEY` and `env.ANTHROPIC_AUTH_TOKEN` as static credentials. The table names no endpoint, so the
  host comes from a sibling `env.ANTHROPIC_BASE_URL` in the same file; without one the key is refused (#821's open
  host-attribution question). Whether to drop the key from the copied file and rely on the guest variable the secret
  mechanism sets, or to write the placeholder into the table, is open and needs a check against claude-code.
- Refuse `apiKeyHelper`, `hooks`, `statusLine` commands, `awsAuthRefresh`-style commands, `headers`-like custom auth
  values, `mcpServers` with commands, and any URL with userinfo.

The write-back follows the seed's exact-path set with `CompareExact` on everything the agent may not change.

## Decisions for the user

- Land #1294 and the scoped #1302 first, or accept a first claude-code policy that duplicates unit logic?
- Env-table key: remove from the file, or placeholder in the file (needs a real-run check)?
- Journey: a claude-code strict-seed journey (as `strict-config-seed` for opencode2) belongs to the same PR; it needs
  claude-code `Learn` facts, which today exempt the harness (`learnBlockers`).
