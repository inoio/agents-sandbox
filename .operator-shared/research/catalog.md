---
description: 'Sub-catalog of research findings under research/, with the question each note answers.'
read_if: 'Looking for prior investigation of an external tool, service, or design question before researching it again.'
---

# Research findings

- `research/carapace-vs-cobra-completion.md`
  - Description: Carapace vs Cobra completion for #1605: capabilities, costs, integration.
  - Read If: Evaluating carapace for shell completion or #1605.
- `research/coderabbit-oss-plan-limits.md`
  - Description: What CodeRabbit publishes about OSS star thresholds and the evidence that no star-to-limit mapping exists.
  - Read If: Asking about CodeRabbit review allowance; changing CodeRabbit settings or plan assumptions.
- `research/github-merge-drivers.md`
  - Description: Verdict, with sources: GitHub ignores `.gitattributes` merge drivers server-side, so `CHANGELOG.md merge=union` does not resolve conflicts.
  - Read If: Considering `merge=union` or a custom merge driver; explaining a server-side conflict the CLI merges cleanly.
- `research/greptile-oss-program-alternatives.md`
  - Description: Greptile's OSS terms (the 300→100 credit report), alternatives, and a CodeRabbit-vs-Greptile comparison.
  - Read If: Evaluating Greptile terms or replacing a reviewer; choosing an AI reviewer; for the adopted setup read `guides/ai-code-review.md`.
- `research/learn-mode-design-review.md`
  - Description: Design review of learn mode and strict config-transfer boundary after #1173/#1174: value, size, complexity, simpler delivery.
  - Read If: Learn-mode increment or 0.9.0-beta; #1173 vs #1174; seed/readback/analyser/learn/channel/configmerge/modelsdev/keypattern/learnpatterns; why gated.
- `research/learn-paths-commonalities.md`
  - Description: Code-verified host import and learn/save boundaries, decisions, and refactor order.
  - Read If: Changing `seedRun`, `secretbinding.Decide`, `transfer.WriteBack`, `learnapply.Apply`, or save step 8.
- `research/microsandbox-dns-host-change.md`
  - Description: Root cause of #1102 (a running sandbox loses DNS after a host network change) and the 0.8.5 upstream fix.
  - Read If: Triaging #1102 or a DNS-loss report; deciding whether the launcher can fix pinning; revisiting the runtime pin.
- `research/msb-0.8.5-release-review.md`
  - Description: Review of microsandbox v0.8.5 against the v0.8.4 pin: delta, SDK changes, drift/secret-store changes, verdict.
  - Read If: Deciding whether to bump past v0.8.4; planning the 0.8.5 adapter bump; the host-DNS/local-archive fixes.
- `research/msb-base64-secret-substitution.md`
  - Description: Verified: the secret proxy substitutes a placeholder inside a Basic-auth base64 header; #999's premise is wrong, the blocker is hook ordering.
  - Read If: Whether base64/Basic placeholders substitute; docker login from a startup hook; the "base64 defeats substitution" claim.
- `research/release-binary-hardening.md`
  - Description: Sourced survey of Go release-binary hardening: trimpath/buildvcs/ldflags, why Go ignores SOURCE_DATE_EPOCH, CGO/reproducibility, the glibc floor.
  - Read If: Changing release build flags/workflow jobs; adding attestation/SBOM/signing; Zig glibc target or whether a property is achievable.
