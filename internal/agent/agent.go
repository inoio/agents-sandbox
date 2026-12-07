// Package agent provides built-in coding-agent profiles. The active agent is
// selected by name; optional capabilities are discovered by type assertion, so
// agents without a capability simply lack it and degrade gracefully. Resolve
// materializes a selected profile's capabilities once at a run boundary.
package agent

import "sort"

// DefaultAgentName is the registry name of the agent a bare `agents-sandbox`
// runs: the profile an empty --agent and an unset agent config resolve to.
const DefaultAgentName = opencode2Name

// Agent is a built-in coding agent profile. It carries the stable identity and
// the structured bits needed to bake the agent into the runner image.
type Agent interface {
	// Name is the canonical id, e.g. "opencode", "pi".
	Name() string
	// ConfigDirName is the subdirectory under the tool's config dir holding
	// this agent's snippet files, e.g. "opencode".
	ConfigDirName() string
	// ImageSpec returns the bits used to bake the agent into the runner image.
	ImageSpec() ImageSpec
	// Experimental reports whether this profile is experimental: not well
	// tested with agents-sandbox. The launcher prints a notice when an
	// experimental agent is selected. The interface requires every profile to
	// answer it, so the compiler forces a value; a profile that embeds another
	// inherits its answer rather than stating one.
	Experimental() bool
}

// Deprecation describes a profile's retirement: the profile that replaces it
// and the release it becomes eligible for removal in.
type Deprecation struct {
	Replacement string
	Removal     string
}

// Deprecated is implemented by a profile that is being retired. The profile
// keeps working with a warning until its removal release.
type Deprecated interface {
	Deprecation() Deprecation
}

// VersionAcceptor is implemented by a profile that only accepts releases from
// part of the version space. A latest version the profile rejects — cached or
// freshly fetched — is re-resolved or deferred instead of being offered as an
// upgrade.
type VersionAcceptor interface {
	AcceptsVersion(version string) bool
}

// WorktreeSpec describes a git worktree to create in the VM. It is a minimal,
// local type so the agent package does not depend on internal/sandbox/options.
//
//exhaustruct:ignore
type WorktreeSpec struct {
	Name string
	Base string
}

// builtinRegistry returns the built-in agent profiles keyed by canonical name.
func builtinRegistry() map[string]Agent {
	profiles := []Agent{
		opencodeProfile{opencodeConfig: opencodeConfig{}},
		opencode2Profile{opencodeConfig: opencodeConfig{}},
		claudeCodeProfile{},
		codexProfile{},
		piProfile{},
		hermesProfile{},
		ohMyPiProfile{},
		kimiCodeProfile{},
		qwenCodeProfile{},
		gooseProfile{},
		grokBuildProfile{},
		mistralVibeProfile{},
	}
	registry := make(map[string]Agent, len(profiles))
	for _, a := range profiles {
		registry[a.Name()] = a
	}
	return registry
}

// registry holds the built-in agent profiles, plus any added via Register.
var registry = builtinRegistry()

// Register adds an agent profile to the registry, overriding a built-in of the
// same name.
//
//deadcode:ignore reason="internal registry extension point; only registry tests register stubs"
func Register(a Agent) {
	registry[a.Name()] = a
}

// Lookup returns the agent profile for name. An empty name resolves to
// DefaultAgentName, preserving zero-config behavior.
func Lookup(name string) (Agent, bool) {
	if name == "" {
		name = DefaultAgentName
	}
	a, ok := registry[name]
	return a, ok
}

// Names returns the canonical names of all registered agents, sorted. It
// includes deprecated profiles so they stay selectable.
func Names() []string {
	names := make([]string, 0, len(registry))
	for n := range registry {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// AdvertisedNames returns the canonical names of the agents a user is offered,
// sorted. It omits a deprecated profile, which stays selectable through Lookup
// and Names until its removal release.
func AdvertisedNames() []string {
	names := make([]string, 0, len(registry))
	for name, profile := range registry {
		if _, deprecated := profile.(Deprecated); deprecated {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
