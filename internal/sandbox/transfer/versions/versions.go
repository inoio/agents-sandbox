// Package versions is the single source of the agent release each strict
// transfer policy was reviewed against. The transfer policies read their
// HarnessVersion from it, and the `devtool reviewed-releases` report resolves
// the latest releases against it, so neither keeps a second copy.
package versions

// Reviewed maps each harness with a strict transfer policy to the release its
// policy rows were reviewed against.
var Reviewed = map[string]string{
	"opencode2":   "v2.2.5",
	"claude-code": "2.1.358",
	"codex":       "0.180.0",
	"pi":          "1.12.0",
}
