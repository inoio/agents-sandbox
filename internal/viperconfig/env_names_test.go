package viperconfig

import (
	"testing"

	"github.com/google/go-cmp/cmp"
)

// TestEnvVarNames pins the single canonical environment variable name a caller
// needs to check whether config key K is supplied by the environment.
func TestEnvVarNames(t *testing.T) {
	got := EnvVarNames("memory")
	want := []string{"AGENTS_SANDBOX_MEMORY"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("EnvVarNames(memory) = %v; want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestEnvVarNamesDottedKey pins that separators map to underscores.
func TestEnvVarNamesDottedKey(t *testing.T) {
	got := EnvVarNames("network.profile")
	want := []string{"AGENTS_SANDBOX_NETWORK_PROFILE"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("EnvVarNames(network.profile) = %v; want %v (-want +got):\n%s", got, want, diff)
	}
}
