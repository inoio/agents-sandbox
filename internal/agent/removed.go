package agent

import (
	"fmt"
	"strings"
)

// RemovedProfile describes a retired agent profile: the profile that replaces
// it and the release it was removed in.
type RemovedProfile struct {
	Replacement string
	Removed     string
}

var removedProfiles = map[string]RemovedProfile{
	"opencode": {Replacement: opencode2Name, Removed: "0.9.0"},
}

// RemovedProfileFor reports whether name is a removed profile and, if so,
// returns its replacement and removal release.
func RemovedProfileFor(name string) (RemovedProfile, bool) {
	r, ok := removedProfiles[name]
	return r, ok
}

// SelectionError reports why name cannot select a profile: either it was
// removed (naming the replacement) or it is unknown (listing the advertised
// profiles).
func SelectionError(name string) error {
	if r, ok := RemovedProfileFor(name); ok {
		return fmt.Errorf("agent %q was removed in %s; use %q instead", name, r.Removed, r.Replacement)
	}
	return fmt.Errorf("unknown agent %q: must be one of %s", name, strings.Join(AdvertisedNames(), ", "))
}

// ResolveLifecycleName resolves an agent name for lifecycle commands (stop and
// kill). Live profiles and removed profiles are both accepted as name-only
// targets, because an existing VM may still be keyed by a removed profile.
func ResolveLifecycleName(name string) (string, error) {
	if name == "" {
		return DefaultAgentName, nil
	}
	if _, ok := registry[name]; ok {
		return name, nil
	}
	if _, ok := RemovedProfileFor(name); ok {
		return name, nil
	}
	return "", SelectionError(name)
}
