package journeys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestWidenedBeyondAcceptsNarrowingToNone pins the terminal profile's semantics:
// the analyser narrows a broad profile to none, and that narrowing must pass
// whatever the baseline, because none is exclusive and can only shrink egress.
func TestWidenedBeyondAcceptsNarrowingToNone(t *testing.T) {
	t.Parallel()
	after := network.Policy{Profiles: []network.Profile{network.ProfilePublic}}
	if widenedBeyond(networkPosture{profiles: []network.Profile{network.ProfileNone}}, after, nil) {
		t.Error("widenedBeyond(none, public) = true, want false: narrowing to none must pass")
	}
}

// TestWidenedBeyondFlagsAProfileTheBaselineDidNotAllow pins the guard's purpose:
// a learned scope naming a profile or egress-allow host the run did not already
// have is flagged, while the baseline's own allow entries and the journey's
// allowed destinations pass.
func TestWidenedBeyondFlagsAProfileTheBaselineDidNotAllow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		learned       networkPosture
		after         network.Policy
		allowedEgress []string
		want          bool
	}{
		{
			name:    "public over a none baseline",
			learned: networkPosture{profiles: []network.Profile{network.ProfilePublic}},
			after:   network.Policy{Profiles: []network.Profile{network.ProfileNone}},
			want:    true,
		},
		{
			name:    "private over a public baseline",
			learned: networkPosture{profiles: []network.Profile{network.ProfilePrivate}},
			after:   network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
			want:    true,
		},
		{
			name:    "public over an unset baseline",
			learned: networkPosture{profiles: []network.Profile{network.ProfilePublic}},
			after:   network.Policy{},
			want:    true,
		},
		{
			name:    "a kept profile",
			learned: networkPosture{profiles: []network.Profile{network.ProfilePublic}},
			after:   network.Policy{Profiles: []network.Profile{network.ProfilePublic}},
			want:    false,
		},
		{
			name:    "a scope that wrote no profiles",
			learned: networkPosture{},
			after:   network.Policy{Profiles: []network.Profile{network.ProfileNone}},
			want:    false,
		},
		{
			name: "an egress-allow host over a none baseline",
			learned: networkPosture{
				profiles:    []network.Profile{network.ProfileNone},
				egressAllow: []string{"widened.example"},
			},
			after: network.Policy{Profiles: []network.Profile{network.ProfileNone}},
			want:  true,
		},
		{
			name: "the journey's own destination is allowed",
			learned: networkPosture{
				profiles:    []network.Profile{network.ProfileNone},
				egressAllow: []string{"stub.example"},
			},
			after:         network.Policy{Profiles: []network.Profile{network.ProfileNone}},
			allowedEgress: []string{"stub.example"},
			want:          false,
		},
		{
			name:    "a baseline allow entry is kept",
			learned: networkPosture{egressAllow: []string{"kept.example"}},
			after:   network.Policy{EgressAllow: []string{"kept.example"}},
			want:    false,
		},
		{
			name:    "an egress-allow host beyond the baseline's allow set",
			learned: networkPosture{egressAllow: []string{"kept.example", "extra.example"}},
			after:   network.Policy{EgressAllow: []string{"kept.example"}},
			want:    true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := widenedBeyond(tc.learned, tc.after, tc.allowedEgress); got != tc.want {
				t.Errorf(
					"widenedBeyond(%+v, %v, %v) = %t, want %t",
					tc.learned,
					tc.after,
					tc.allowedEgress,
					got,
					tc.want,
				)
			}
		})
	}
}

// TestRunNetworkPolicyDerivesTheRunsProfile pins the network-not-widened
// baseline: the policy is the profile the journey's spec passes to `--network`,
// so a learned scope is compared against the posture the run actually had rather
// than a literal built before the Context exists. opencode2's spec names no
// profile, so the baseline is the secure default none.
func TestRunNetworkPolicyDerivesTheRunsProfile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		spec driver.Spec
		want []network.Profile
	}{
		{name: "an unset spec defaults to none", spec: driver.Spec{}, want: []network.Profile{network.ProfileNone}},
		{
			name: "the spec's own profile wins",
			spec: driver.Spec{Network: driver.PublicNetwork},
			want: []network.Profile{network.ProfilePublic},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := runNetworkPolicy(&Context{Spec: tc.spec})
			if diff := cmp.Diff(tc.want, got.Profiles); diff != "" {
				t.Errorf("runNetworkPolicy(%+v).Profiles (-want +got):\n%s", tc.spec, diff)
			}
		})
	}
}

// TestStepAssertNetworkNotWidened pins the changed step's context-derived
// baseline: it reads the scope's launcher config and compares the network
// posture it names — the profiles and the egress-allow list — against the
// builder's policy plus the stub's host, so a scope that kept
// or narrowed the posture passes, one that wrote nothing passes, and one that
// widened fails. An egress-allow entry the journey did not drive (or the
// baseline did not already allow) is a widening, because under none the allow
// list is the egress.
func TestStepAssertNetworkNotWidened(t *testing.T) {
	t.Parallel()
	const agentName = "opencode2"
	newContext := func(t *testing.T) *Context {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
			t.Fatalf("create project dir: %v", err)
		}
		return &Context{TB: t, Root: root, Agent: agentName, Spec: driver.Spec{}, Home: t.TempDir()}
	}
	writeScope := func(t *testing.T, c *Context, body string) {
		t.Helper()
		dir, err := journeyScopeDir(c)
		if err != nil {
			t.Fatalf("journeyScopeDir: %v", err)
		}
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatalf("create scope dir: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o600); err != nil {
			t.Fatalf("write scope config: %v", err)
		}
	}

	t.Run("a kept posture passes", func(t *testing.T) {
		t.Parallel()
		c := newContext(t)
		writeScope(t, c, "network:\n  profile: none\n")
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(c); err != nil {
			t.Errorf("a scope keeping none: %v", err)
		}
	})

	t.Run("a scope with no network block passes", func(t *testing.T) {
		t.Parallel()
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(newContext(t)); err != nil {
			t.Errorf("a scope with no network block: %v", err)
		}
	})

	t.Run("a widened posture fails", func(t *testing.T) {
		t.Parallel()
		c := newContext(t)
		writeScope(t, c, "network:\n  profile: public\n")
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(c); err == nil {
			t.Error("a scope naming public over a none baseline: got nil error, want failure")
		}
	})

	t.Run("the journey's egress-allow destination passes", func(t *testing.T) {
		t.Parallel()
		c := newContext(t)
		c.Stub = fakeStubProvider{}
		writeScope(t, c, "network:\n  profile: none\n  egress-allow:\n    - stub.invalid\n")
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(c); err != nil {
			t.Errorf("a scope allowing the journey's destination: %v", err)
		}
	})

	t.Run("an egress-allow host beyond the allowed set fails", func(t *testing.T) {
		t.Parallel()
		c := newContext(t)
		c.Stub = fakeStubProvider{}
		writeScope(t, c, "network:\n  profile: none\n  egress-allow:\n    - widened.example\n")
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(c); err == nil {
			t.Error("a scope allowing an undeclared host: got nil error, want failure")
		}
	})

	t.Run("a stub without a host fails", func(t *testing.T) {
		t.Parallel()
		c := newContext(t)
		c.Stub = hostlessStub{}
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(c); err == nil {
			t.Error("a stub that advertises no host: got nil error, want failure")
		}
	})

	t.Run("an egress-allow host with no allowed set fails", func(t *testing.T) {
		t.Parallel()
		c := newContext(t)
		writeScope(t, c, "network:\n  profile: none\n  egress-allow:\n    - widened.example\n")
		if err := StepAssertNetworkNotWidened(runNetworkPolicy).Run(c); err == nil {
			t.Error("a scope allowing a host no journey drove: got nil error, want failure")
		}
	})
}

func TestStepAssertNetworkLockedToStub(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		config string
		fail   string
	}{
		"locked to the stub": {"network:\n  profile: none\n  egress-allow: [other.example, stub.invalid]\n", ""},
		"nothing learned":    {"{}\n", "want none with stub.invalid"},
		"a broad profile":    {"network:\n  profile: host\n  egress-allow: [stub.invalid]\n", "want none with stub.invalid"},
		"the stub left out":  {"network:\n  profile: none\n  egress-allow: [other.example]\n", "want none with stub.invalid"},
		"a malformed config": {"network: [\n", "parse "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if err := os.MkdirAll(driver.ProjectDir(root, opencode2AgentName), 0o750); err != nil {
				t.Fatal(err)
			}
			c := &Context{TB: t, Root: root, Agent: opencode2AgentName, Home: t.TempDir(), Stub: fakeStubProvider{}}
			dir, err := journeyScopeDir(c)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(dir, 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(tc.config), 0o600); err != nil {
				t.Fatal(err)
			}
			err = StepAssertNetworkLockedToStub().Run(c)
			if tc.fail == "" && err != nil {
				t.Errorf("err = %v, want none", err)
			}
			if tc.fail != "" && (err == nil || !strings.Contains(err.Error(), tc.fail)) {
				t.Errorf("err = %v, want it to say %q", err, tc.fail)
			}
		})
	}

	c := &Context{TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Home: t.TempDir()}
	if err := StepAssertNetworkLockedToStub().Run(c); err == nil || !strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("no stub: err = %v", err)
	}
	c.Stub = fakeStubProvider{}
	_, want := journeyScopeDir(c)
	if err := StepAssertNetworkLockedToStub().Run(c); want == nil || err == nil || err.Error() != want.Error() {
		t.Errorf("no project: err = %v, want %v", err, want)
	}
}

// TestStringsFromSetting pins the config-list decoder used for
// network.egress-allow: the accepted shapes decode, a blank scalar is empty, and
// a non-string list entry — or an unexpected type — is rejected rather than
// silently dropped or coerced.
func TestStringsFromSetting(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		in      any
		want    []string
		wantErr bool
	}{
		{name: "nil", in: nil, want: nil},
		{name: "a scalar", in: "a.example", want: []string{"a.example"}},
		{name: "a blank scalar", in: "   ", want: nil},
		{name: "a string slice", in: []string{"a.example", "b.example"}, want: []string{"a.example", "b.example"}},
		{name: "an any slice", in: []any{"a.example", "b.example"}, want: []string{"a.example", "b.example"}},
		{name: "a non-string entry", in: []any{"a.example", 5}, wantErr: true},
		{name: "an unexpected type", in: 5, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := stringsFromSetting(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("stringsFromSetting(%v) = %v, want an error", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("stringsFromSetting(%v): %v", tc.in, err)
			}
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("stringsFromSetting(%v) (-want +got):\n%s", tc.in, diff)
			}
		})
	}
}

// TestScopeNetworkPostureReadsTheAgentsOwnSection: learn mode writes its lock
// to the session agent's own section, so the posture is that section over the
// shared block, and another agent's section does not count.
func TestScopeNetworkPostureReadsTheAgentsOwnSection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	content := "network:\n  profile: public\n  egress-allow: [shared.example]\n" +
		"agents:\n  opencode2:\n    network:\n      profile: none\n      egress-allow: [stub.example]\n" +
		"  codex:\n    network:\n      egress-allow: [codex.example]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	posture, err := scopeNetworkPosture(dir, "opencode2")
	if err != nil {
		t.Fatal(err)
	}

	if cmp.Diff([]network.Profile{network.ProfileNone}, posture.profiles) != "" ||
		cmp.Diff([]string{"shared.example", "stub.example"}, posture.egressAllow) != "" {
		t.Errorf("posture = %+v, want none with shared.example and stub.example", posture)
	}
}

// TestScopeNetworkBlocksKeepsTheSharedBlockApart: the not-widened check judges
// each block on its own, so a wider shared block stays visible under an
// agent's none.
func TestScopeNetworkBlocksKeepsTheSharedBlockApart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	content := "network:\n  profile: public\n" +
		"agents:\n  opencode2:\n    network:\n      profile: none\n      egress-allow: [stub.example]\n"
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	shared, own, err := scopeNetworkBlocks(dir, "opencode2")
	if err != nil {
		t.Fatal(err)
	}

	baseline := network.Policy{Profiles: []network.Profile{network.ProfilePrivate}}
	if !widenedBeyond(shared, baseline, nil) {
		t.Errorf("shared block %+v under baseline private: want it flagged as widened", shared)
	}
	if widenedBeyond(own, baseline, []string{"stub.example"}) {
		t.Errorf("agent section %+v: want none with the stub accepted", own)
	}
}
