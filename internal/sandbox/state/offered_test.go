package state

import (
	"bytes"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
)

func TestRemoveOfferedVersionPreservesOtherFields(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "proj", Agent: "opencode2"}
	seed := HomeState{
		HomeVolume:      "vol",
		ImageDigest:     "sha256:abc",
		AgentVersion:    "1.2.3",
		AgentSource:     AgentSourceTool,
		DockerSource:    AgentSourceTool,
		OfferedVersions: []string{"1.0.0", "2.0.0", "3.0.0"},
		EnvState:        FingerprintState{Hash: "env", Entries: FingerprintLines{"A=1"}},
		SecretState:     FingerprintState{Hash: "secret", Entries: FingerprintLines{"TOKEN"}},
		NetworkState:    FingerprintState{Hash: "net", Entries: FingerprintLines{"private"}},
		MountState:      FingerprintState{Hash: "mount", Entries: FingerprintLines{"/src"}},
		LoginShell:      &LoginShellState{ImageDigest: "sha256:abc", Shell: "/bin/zsh"},
	}
	if err := writeState(k, seed); err != nil {
		t.Fatalf("writeState: %v", err)
	}

	if err := RemoveOfferedVersion(k, "2.0.0"); err != nil {
		t.Fatalf("RemoveOfferedVersion: %v", err)
	}

	got, err := ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seed
	want.OfferedVersions = []string{"1.0.0", "3.0.0"}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("state after removal:\n got %+v\nwant %+v", *got, want)
	}

	beforeNoop, err := os.ReadFile(stateFile(k))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if err := RemoveOfferedVersion(k, "9.9.9"); err != nil {
		t.Fatalf("RemoveOfferedVersion(missing version): %v", err)
	}
	afterNoop, err := os.ReadFile(stateFile(k))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(beforeNoop, afterNoop) {
		t.Errorf("removing a missing version rewrote state:\n got %q\nwant %q", afterNoop, beforeNoop)
	}
}

func TestRemoveOfferedVersionMissingStateIsNoop(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := Key{Slug: "missing", Agent: "opencode2"}

	if err := RemoveOfferedVersion(k, "2.0.0"); err != nil {
		t.Fatalf("RemoveOfferedVersion: %v", err)
	}
	if _, err := ReadState(k); !errors.Is(err, ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
}
