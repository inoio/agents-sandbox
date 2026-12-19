package vm

import (
	"reflect"
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

func TestBuildEnvModifyOptionsAddsChangesAndRemovesMissingKeys(t *testing.T) {
	live := map[string]string{"A": "old", "B": "gone", "IMG": "i"}
	desired := map[string]string{"A": "new", "C": "added", "IMG": "i"}

	got, changed := buildEnvModifyOptions(live, desired)

	if !changed {
		t.Fatal("changed = false, want true")
	}
	if got.Policy != msb.ModificationPolicyNoRestart {
		t.Errorf("Policy = %q, want %q", got.Policy, msb.ModificationPolicyNoRestart)
	}
	if want := map[string]string{"A": "new", "C": "added"}; !reflect.DeepEqual(got.Env, want) {
		t.Errorf("Env = %v, want %v", got.Env, want)
	}
	if want := []string{"B"}; !slices.Equal(got.EnvRemove, want) {
		t.Errorf("EnvRemove = %v, want %v", got.EnvRemove, want)
	}
}

func TestBuildEnvModifyOptionsSortsRemovedKeys(t *testing.T) {
	got, changed := buildEnvModifyOptions(
		map[string]string{"C": "keep", "Z": "gone", "A": "gone", "M": "gone"},
		map[string]string{"C": "keep"},
	)

	if !changed {
		t.Fatal("changed = false, want true")
	}
	if want := []string{"A", "M", "Z"}; !slices.Equal(got.EnvRemove, want) {
		t.Errorf("EnvRemove = %v, want sorted %v", got.EnvRemove, want)
	}
	if len(got.Env) != 0 {
		t.Errorf("Env = %v, want empty when only keys are removed", got.Env)
	}
}

func TestBuildEnvModifyOptionsNoChanges(t *testing.T) {
	live := map[string]string{"A": "1", "IMG": "i"}
	desired := map[string]string{"A": "1", "IMG": "i"}

	got, changed := buildEnvModifyOptions(live, desired)

	if changed {
		t.Fatalf("changed = true, want false; options = %+v", got)
	}
	if len(got.Env) != 0 || len(got.EnvRemove) != 0 {
		t.Errorf("options = %+v, want empty Env and EnvRemove", got)
	}
}

func TestSameVMHandleMatchesIDThenName(t *testing.T) {
	cases := []struct {
		name     string
		existing msb.SandboxHandle
		fresh    msb.SandboxHandle
		want     bool
	}{
		{
			name:     "same nonempty IDs match despite different names",
			existing: &msbtest.MockSandboxHandle{Name_: "old", ID_: "id-1"},
			fresh:    &msbtest.MockSandboxHandle{Name_: "new", ID_: "id-1"},
			want:     true,
		},
		{
			name:     "different nonempty IDs do not match despite same name",
			existing: &msbtest.MockSandboxHandle{Name_: "vm", ID_: "id-1"},
			fresh:    &msbtest.MockSandboxHandle{Name_: "vm", ID_: "id-2"},
			want:     false,
		},
		{
			name:     "missing IDs fall back to matching names",
			existing: &msbtest.MockSandboxHandle{Name_: "vm"},
			fresh:    &msbtest.MockSandboxHandle{Name_: "vm"},
			want:     true,
		},
		{
			name:     "missing IDs with different names do not match",
			existing: &msbtest.MockSandboxHandle{Name_: "vm-a"},
			fresh:    &msbtest.MockSandboxHandle{Name_: "vm-b"},
			want:     false,
		},
		{
			name:     "one missing ID falls back to names",
			existing: &msbtest.MockSandboxHandle{Name_: "vm", ID_: "id-1"},
			fresh:    &msbtest.MockSandboxHandle{Name_: "vm"},
			want:     true,
		},
		{
			name:     "nil handle does not match",
			existing: nil,
			fresh:    &msbtest.MockSandboxHandle{Name_: "vm"},
			want:     false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sameVMHandle(tc.existing, tc.fresh); got != tc.want {
				t.Errorf("sameVMHandle(%v, %v) = %v, want %v", tc.existing, tc.fresh, got, tc.want)
			}
		})
	}
}

func TestLiveModifyKindLabel(t *testing.T) {
	cases := []struct {
		kind LiveModifyKind
		want string
	}{
		{kind: LiveModifyNone, want: "none"},
		{kind: LiveModifyEnv, want: "env"},
		{kind: LiveModifyMounts, want: "mount"},
	}
	for _, tc := range cases {
		if got := tc.kind.label(); got != tc.want {
			t.Errorf("LiveModifyKind(%d).label() = %q, want %q", tc.kind, got, tc.want)
		}
	}
}
