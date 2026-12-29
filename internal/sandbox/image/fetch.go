package image

import (
	"context"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// AgentVersionResolver returns the agent release to bake, returning requested
// when non-empty and otherwise looking up the latest release.
type AgentVersionResolver func(ctx context.Context, a agent.Agent, requested string) (string, error)

// LatestReleaseLookup returns an agent's newest release.
type LatestReleaseLookup func(ctx context.Context, a agent.Agent) (string, error)

// DefaultLatestReleaseLookup is the production lookup (agent.LatestVersion).
// NewAgentVersionResolver captures the lookup it is given, so reassigning this
// var affects only resolvers built afterwards.
var DefaultLatestReleaseLookup LatestReleaseLookup = agent.LatestVersion

// NewAgentVersionResolver builds the one resolver from a latest-release lookup.
func NewAgentVersionResolver(latest LatestReleaseLookup) AgentVersionResolver {
	return func(ctx context.Context, a agent.Agent, requested string) (string, error) {
		if requested != "" {
			return requested, nil
		}
		return latest(ctx, a)
	}
}

// defaultAgentVersionResolver is the fallback used when a caller injects no
// resolver. Production always injects one at the boundary (cmd, prepare); this
// default exists so a direct caller of the image package still resolves, and it
// is what image's own tests override.
var defaultAgentVersionResolver AgentVersionResolver = NewAgentVersionResolver(DefaultLatestReleaseLookup)

// resolveAgentVersion resolves the version through the injected resolver,
// falling back to the package default when none is set.
func (o BuildOptions) resolveAgentVersion(ctx context.Context, a agent.Agent, requested string) (string, error) {
	resolve := o.ResolveVersion
	if resolve == nil {
		resolve = defaultAgentVersionResolver
	}
	return resolve(ctx, a, requested)
}
