package image

import (
	"context"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

// TestNewAgentVersionResolverWithoutUpgradeCheckerKeepsTheRequestedVersion
// pins that an agent with no UpgradeChecker resolves to exactly what was
// requested, including nothing.
func TestNewAgentVersionResolverWithoutUpgradeCheckerKeepsTheRequestedVersion(t *testing.T) {
	resolver := NewAgentVersionResolver(DefaultLatestReleaseLookup)
	for _, requested := range []string{"", "1.2.3"} {
		got, err := resolver(context.Background(), plainAgent{}, requested)
		if err != nil {
			t.Fatalf("resolver(%q): %v", requested, err)
		}
		if got != requested {
			t.Errorf("resolver(%q) = %q, want the requested version", requested, got)
		}
	}
}

// The agent's own UpgradeChecker must drive the resolved version, not opencode's.
func TestNewAgentVersionResolverUsesTheAgentsOwnChecker(t *testing.T) {
	resolver := NewAgentVersionResolver(DefaultLatestReleaseLookup)
	got, err := resolver(context.Background(), fakeUpgradeAgent{latest: "7.7.7"}, "")
	if err != nil {
		t.Fatalf("resolveAgentVersion error: %v", err)
	}
	if got != "7.7.7" {
		t.Errorf("resolveAgentVersion = %q, want the fake agent's latest 7.7.7", got)
	}
}

func TestNewAgentVersionResolverShortCircuitsRequestedVersion(t *testing.T) {
	lookupCalls := 0
	resolver := NewAgentVersionResolver(func(context.Context, agent.Agent) (string, error) {
		lookupCalls++
		return "latest", nil
	})

	got, err := resolver(context.Background(), plainAgent{}, "1.2.3")
	if err != nil {
		t.Fatalf("resolver(requested=1.2.3): %v", err)
	}
	if got != "1.2.3" {
		t.Errorf("resolver(requested=1.2.3) = %q, want the requested 1.2.3", got)
	}
	if lookupCalls != 0 {
		t.Errorf("lookup calls = %d, want 0 when a requested version is set", lookupCalls)
	}

	got, err = resolver(context.Background(), plainAgent{}, "")
	if err != nil {
		t.Fatalf("resolver(requested=\"\"): %v", err)
	}
	if got != "latest" {
		t.Errorf("resolver(requested=\"\") = %q, want the sentinel lookup's latest", got)
	}
	if lookupCalls != 1 {
		t.Errorf("lookup calls = %d, want 1 when no version is requested", lookupCalls)
	}
}

func TestResolveAgentVersionUsesTheDefaultResolver(t *testing.T) {
	withMockAgentVersion(t, "9.9.9")
	got, err := BuildOptions{}.resolveAgentVersion(context.Background(), plainAgent{}, "")
	if err != nil {
		t.Fatalf("resolveAgentVersion error: %v", err)
	}
	if got != "9.9.9" {
		t.Errorf("resolveAgentVersion = %q, want 9.9.9", got)
	}
}

// plainAgent is an Agent that implements no optional capabilities, so
// resolveAgentVersion takes the fallback branch.
type plainAgent struct{}

func (plainAgent) Name() string { return "plain" }

func (plainAgent) Experimental() bool { return false }

func (plainAgent) ConfigDirName() string { return "plain" }

func (plainAgent) ImageSpec() agent.ImageSpec {
	return agent.ImageSpec{InstallCommand: "true"}
}

// fakeUpgradeAgent implements Agent + UpgradeChecker with a controllable latest.
type fakeUpgradeAgent struct{ latest string }

func (fakeUpgradeAgent) Name() string { return "fake-upgrade" }

func (fakeUpgradeAgent) Experimental() bool { return false }

func (fakeUpgradeAgent) ConfigDirName() string { return "fake-upgrade" }

func (fakeUpgradeAgent) ImageSpec() agent.ImageSpec {
	return agent.ImageSpec{InstallCommand: "true"}
}

func (f fakeUpgradeAgent) LatestVersion(_ context.Context) (string, error) { return f.latest, nil }

func (fakeUpgradeAgent) NewerThan(_, _ string) (bool, error) { return false, nil }
