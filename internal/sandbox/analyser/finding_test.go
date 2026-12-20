package analyser

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEvidenceHashStableAndEvidenceSensitive(t *testing.T) {
	a := Evidence{Summary: "used api.example", Destinations: []string{"api.example", "cdn.example"}, Count: 3}
	b := Evidence{Summary: "used api.example", Destinations: []string{"cdn.example", "api.example"}, Count: 3}
	if a.Hash() != b.Hash() {
		t.Fatal("list order must not change the hash")
	}
	c := a
	c.Count = 4
	if a.Hash() == c.Hash() {
		t.Fatal("a changed count must change the hash")
	}
}

func TestEvidenceHashAnyListOrderIsStable(t *testing.T) {
	a := Evidence{
		Denied:       []string{"denied.example", "blocked.example"},
		HeaderFields: []string{"Authorization", "X-Api-Key"},
		Channel:      "proxy",
	}
	b := Evidence{
		Denied:       []string{"blocked.example", "denied.example"},
		HeaderFields: []string{"X-Api-Key", "Authorization"},
		Channel:      "proxy",
	}
	if a.Hash() != b.Hash() {
		t.Fatal("order of any list field must not change the hash")
	}
	c := a
	c.HeaderFields = []string{"Authorization"}
	if a.Hash() == c.Hash() {
		t.Fatal("a changed header-field set must change the hash")
	}
	d := a
	d.Succeeded = true
	if a.Hash() == d.Hash() {
		t.Fatal("a changed outcome must change the hash")
	}
}

func TestEvidenceHashDoesNotReorderTheEvidence(t *testing.T) {
	destinations := []string{"cdn.example", "api.example"}
	e := Evidence{Destinations: destinations}
	_ = e.Hash()
	if destinations[0] != "cdn.example" {
		t.Fatalf("hash must not reorder the caller's slice, got %v", destinations)
	}
}

func TestWithEvidenceHashStampsTheFindingsEvidence(t *testing.T) {
	evidence := Evidence{Summary: "used api.example", Destinations: []string{"api.example"}}
	f := Finding{Evidence: evidence}.withEvidenceHash()
	if f.EvidenceHash != evidence.Hash() {
		t.Fatalf("withEvidenceHash must stamp the evidence digest, got %q", f.EvidenceHash)
	}
	if (Finding{Evidence: evidence}.withEvidenceHash()).EvidenceHash != f.EvidenceHash {
		t.Fatal("the same evidence must stamp the same digest")
	}
}

func TestMoveIsOneFindingTwoWrites(t *testing.T) {
	f := Finding{
		Kind: KindConfig, Evidence: Evidence{Summary: "secret in the project config"},
		Writes: []Write{
			{Scope: ScopeProject, Action: &SecretWrite{EnvVar: "OPENAI_API_KEY", Remove: true}},
			{
				Scope:  ScopePerSlugUser,
				Action: &SecretWrite{EnvVar: "OPENAI_API_KEY", Hosts: []string{"api.openai.com"}},
			},
		},
	}
	if len(f.Writes) != 2 || f.Writes[0].Scope != ScopeProject || f.Writes[1].Scope != ScopePerSlugUser {
		t.Fatalf("a move must be two scoped writes, got %+v", f.Writes)
	}
}

func TestEvidenceWithoutADigestKeepsItsHash(t *testing.T) {
	//exhaustruct:ignore // only the summary and channel matter here
	evidence := Evidence{Summary: "the session authored opencode.jsonc", Channel: EvidenceChannelReadback}

	if hash := evidence.Hash()[:8]; hash != "4078156f" {
		t.Fatalf("hash = %s, want 4078156f: an existing decline must keep matching", hash)
	}
}

// keyOf returns the launcher-config key write sets or removes, or "" for a
// write that is not a config-key write.
func keyOf(write Write) string {
	if setting := write.ConfigKey(); setting != nil {
		return setting.Key
	}
	return ""
}

// TestActionChangesMachineForEveryActionButAReference pins which actions
// change the machine: every action but a reference step does.
func TestActionChangesMachineForEveryActionButAReference(t *testing.T) {
	for name, tc := range map[string]struct {
		action         Action
		changesMachine bool
	}{
		"a reference step": {action: &Reference{EnvVar: "OPENAI_API_KEY"}, changesMachine: false},
		"a config key":     {action: &ConfigKeyWrite{Key: "network.profile"}, changesMachine: true},
		"a secret":         {action: &SecretWrite{EnvVar: "OPENAI_API_KEY"}, changesMachine: true},
		"a file mode":      {action: &FileModeWrite{Mode: 0o600}, changesMachine: true},
		"a managed config": {action: &ManagedConfigWrite{Name: "opencode.jsonc"}, changesMachine: true},
		"a home file": {
			action:         &HomeFileWrite{Target: ".codex/auth.json", Name: "codex-auth.json"},
			changesMachine: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.changesMachine, tc.action.changesMachine())
		})
	}
}

func TestWriteRendersTextOnly(t *testing.T) {
	require.True(
		t,
		Write{Action: nil}.RendersTextOnly(),
		"no action",
	) //exhaustruct:ignore // only the action is read
	require.True(
		t,
		Write{Action: &Reference{}}.RendersTextOnly(),
		"a reference step",
	) //exhaustruct:ignore // only the action is read
	require.False(
		t,
		Write{Action: &SecretWrite{}}.RendersTextOnly(),
		"a secret write",
	) //exhaustruct:ignore // only the action is read
	require.False(
		t,
		Write{Action: &ConfigKeyWrite{}}.RendersTextOnly(),
		"a config key write",
	) //exhaustruct:ignore // only the action is read
}
