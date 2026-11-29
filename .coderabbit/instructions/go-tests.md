---
id: go-tests
name: Go tests and production code
paths:
  - "**/*.go"
---

Test placement follows `AGENTS.md`: `foo.go` -> `foo_test.go`; a test that drives a flow across several units through the package's exported entry point -> `<flow>_flow_test.go`; real-dependency tests keep the `integration` build tag.

Flag a behaviour change with no test, a test that reads real host state or fails under `-count>1`, and production code reachable only from tests (it needs `//deadcode:ignore reason="..."`).

Formatting is `golangci-lint fmt` (gofumpt, gci, golines), never `gofmt`.
