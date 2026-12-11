package agent_test

import (
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
)

func TestLookupDefaultIsOpenCode2(t *testing.T) {
	a, ok := agent.Lookup("")
	if !ok {
		t.Fatal("Lookup(\"\") returned not-ok")
	}
	if a.Name() != agent.DefaultAgentName {
		t.Errorf("Lookup(\"\") name = %q, want %q", a.Name(), agent.DefaultAgentName)
	}
}

func TestLookupOpencodeExplicit(t *testing.T) {
	if _, ok := agent.Lookup("opencode"); !ok {
		t.Error("Lookup(\"opencode\") = not-ok")
	}
}

func TestLookupUnknown(t *testing.T) {
	if _, ok := agent.Lookup("bogus"); ok {
		t.Error("Lookup(\"bogus\") = ok, want not-ok")
	}
}

func TestNamesIncludesOpencode(t *testing.T) {
	names := agent.Names()
	found := false
	for _, n := range names {
		if n == "opencode" {
			found = true
		}
	}
	if !found {
		t.Errorf("Names() = %v, want to include opencode", names)
	}
}

// TestAdvertisedNamesHideDeprecatedProfiles pins the deprecation policy's
// "hidden from the advertised lists" clause: a retired profile stays selectable
// but is absent from the names a user is offered.
func TestAdvertisedNamesHideDeprecatedProfiles(t *testing.T) {
	advertised := agent.AdvertisedNames()
	if slices.Contains(advertised, "opencode") {
		t.Errorf("AdvertisedNames() = %v, want the deprecated opencode profile hidden", advertised)
	}
	if !slices.Contains(advertised, agent.DefaultAgentName) {
		t.Errorf("AdvertisedNames() = %v, want the default %q", advertised, agent.DefaultAgentName)
	}
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		_, deprecated := a.(agent.Deprecated)
		if got, want := slices.Contains(advertised, name), !deprecated; got != want {
			t.Errorf("AdvertisedNames() contains %q = %v, want %v", name, got, want)
		}
	}
}

func TestOpencodeConfigDirName(t *testing.T) {
	a, _ := agent.Lookup("opencode")
	if a.ConfigDirName() != "opencode" {
		t.Errorf("ConfigDirName = %q, want opencode", a.ConfigDirName())
	}
}

func TestImageSpecDerivationHelpers(t *testing.T) {
	a, _ := agent.Lookup("opencode")
	spec := a.ImageSpec()
	if spec.VersionArg != "OPENCODE_VERSION" {
		t.Errorf("VersionArg = %q, want derived OPENCODE_VERSION", spec.VersionArg)
	}
	if _, ok := spec.AgentEnv["OPENCODE_DISABLE_AUTOUPDATE"]; !ok {
		t.Errorf("AgentEnv = %v, want OPENCODE_DISABLE_AUTOUPDATE key", spec.AgentEnv)
	}
}

func TestOpencodeImplementsDaemon(t *testing.T) {
	a, _ := agent.Lookup("opencode")
	if _, ok := agent.AsDaemonProvider(a); !ok {
		t.Error("opencode should implement DaemonProvider")
	}
}

// TestExperimentalAgentSet pins the tested agents: only opencode, opencode2,
// pi, claude-code and codex are stable, and every other registered profile,
// including one added later, is experimental.
func TestExperimentalAgentSet(t *testing.T) {
	stable := map[string]bool{
		"opencode": true, "opencode2": true, "pi": true, "claude-code": true, "codex": true,
	}
	for name := range stable {
		if _, ok := agent.Lookup(name); !ok {
			t.Errorf("stable agent %q is not registered", name)
		}
	}
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		if got, want := a.Experimental(), !stable[name]; got != want {
			t.Errorf("agent %q Experimental() = %v, want %v", name, got, want)
		}
	}
}

func TestOpencodeImageSpec(t *testing.T) {
	a, _ := agent.Lookup("opencode")
	spec := a.ImageSpec()
	if spec.VersionArg != "OPENCODE_VERSION" {
		t.Errorf("VersionArg = %q, want OPENCODE_VERSION", spec.VersionArg)
	}
	if _, ok := spec.AgentEnv["OPENCODE_DISABLE_AUTOUPDATE"]; !ok {
		t.Errorf("AgentEnv = %v, want OPENCODE_DISABLE_AUTOUPDATE key", spec.AgentEnv)
	}
	if spec.InstallCommand == "" {
		t.Error("InstallCommand must not be empty")
	}
}

// TestOnlyOpencode1IsDeprecated pins the deprecation register's agent-profile
// entry: opencode (v1) is retired in favour of the default, opencode2, while
// every other profile stays selectable without a deprecation warning.
func TestOnlyOpencode1IsDeprecated(t *testing.T) {
	for _, name := range agent.Names() {
		a, _ := agent.Lookup(name)
		deprecated, ok := a.(agent.Deprecated)
		if name != "opencode" {
			if ok {
				t.Errorf("agent %q is deprecated, want only opencode", name)
			}
			continue
		}
		if !ok {
			t.Fatal("opencode does not implement agent.Deprecated")
		}
		if got, want := deprecated.Deprecation(), (agent.Deprecation{Replacement: "opencode2", Removal: "0.9.0"}); got != want {
			t.Errorf("opencode deprecation = %+v, want %+v", got, want)
		}
	}
}

// TestOpencodeV1AcceptsOnlyStable1xReleases pins the version constraint the
// upgrade check applies to a cached release from the shared repository.
func TestOpencodeV1AcceptsOnlyStable1xReleases(t *testing.T) {
	a, _ := agent.Lookup("opencode")
	acceptor, ok := a.(agent.VersionAcceptor)
	if !ok {
		t.Fatal("opencode does not implement agent.VersionAcceptor")
	}
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{version: "1.19.6", want: true},
		{version: "v1.19.6", want: true},
		{version: "2.4.4", want: false},
		{version: "1.20.0-beta.1", want: false},
		{version: "v1.not-semver", want: false},
		{version: "", want: false},
	} {
		if got := acceptor.AcceptsVersion(tc.version); got != tc.want {
			t.Errorf("AcceptsVersion(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}
