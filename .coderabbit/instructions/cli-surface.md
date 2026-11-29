---
id: cli-surface
name: CLI and config surface
paths:
  - "cmd/agents-sandbox/**/*.go"
---

Every new or changed command, flag, or config key needs coverage in `cmd/agents-sandbox/cli_*_test.go`.

A removal or rename must follow `specs/conventions/deprecation-policy.md` (a deprecation shim or a clean break with a recorded reason).

Keep `README.md` and `docs/` in sync with the change.
