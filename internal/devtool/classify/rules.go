// Package classify classifies changed paths for the CI gate and PR review.
package classify

// The classification patterns are the single source of truth read by
// devtool ci-guards and the changelog presence rule; keep the canonical
// exempt set in sync with mutation.yml and codeql.yml.
const (
	// InertPattern matches paths that cannot affect product code.
	InertPattern = `^(docs/|\.operator-shared/|Formula/|\.github/ISSUE_TEMPLATE/|\.agents-sandbox/|\.agents/|\.idea/)|\.md$|^\.gitignore$|^opencode\.jsonc$|^\.coderabbit\.yaml$`
	// DocsPattern matches documentation paths that are inert for code but need
	// documentation checks.
	DocsPattern = `^docs/`
	// HarnessPattern matches paths that can affect a real harness start or the
	// KVM-only msb suite's wiring.
	HarnessPattern = `^(cmd/agents-sandbox/|internal/agent/|internal/runoptions/|internal/termio/|internal/configpaths/|internal/git/|internal/hostlock/|internal/sysinfo/|internal/sandbox/(analyser/|channel/|detached/|docker/|image/|learn/|learnapply/|msb/|naming/|options/|prepare/|pressure/|readback/|reprovision/|runtime/|session/|transfer/|vm/)|test/msb/|scripts/with-run-lock\.sh$|Makefile$|\.github/workflows/msb)|^go\.(mod|sum)$`
	// ImagePattern matches paths that can change the rendered runner image
	// bytes: the Dockerfile render, ImageSpec, embedded data/ and guestcmd/,
	// guest HelperPath/Event*, and WorkspaceMountPath/VMHomeDir.
	ImagePattern = `^(internal/sandbox/image/|internal/agent/|internal/sandbox/guest/|internal/sandbox/mounts/)`
)
