package vm

import (
	"reflect"
	"slices"
	"testing"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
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

func TestBuildMountModifyOptionsAddsReplacesRemoves(t *testing.T) {
	live := map[string]msb.MountConfig{
		"/home/dev":  msb.Mount.Named("home", msb.MountOptions{}),
		"/workspace": msb.Mount.Bind("/repo", msb.MountOptions{}),
		"/tmp":       msb.Mount.Tmpfs(msb.TmpfsOptions{}),
		"/a":         msb.Mount.Bind("/old", msb.MountOptions{}),
		"/b":         msb.Mount.Bind("/gone", msb.MountOptions{Readonly: true}),
	}
	desired := mounts.Mounts{
		"/a": {Source: "/new", Readonly: true},
		"/d": {Source: "/added"},
	}

	got, changed, err := buildMountModifyOptions(live, desired)
	if err != nil {
		t.Fatalf("buildMountModifyOptions() error = %v", err)
	}
	if !changed {
		t.Fatal("changed = false, want true")
	}
	if got.Policy != msb.ModificationPolicyRestart {
		t.Errorf("Policy = %q, want %q", got.Policy, msb.ModificationPolicyRestart)
	}
	wantMounts := map[string]msb.MountConfig{
		"/a": msb.Mount.Bind("/new", msb.MountOptions{Readonly: true}),
		"/d": msb.Mount.Bind("/added", msb.MountOptions{}),
	}
	if !reflect.DeepEqual(got.Mounts, wantMounts) {
		t.Errorf("Mounts = %+v, want %+v", got.Mounts, wantMounts)
	}
	if want := []string{"/b"}; !slices.Equal(got.MountsRemove, want) {
		t.Errorf("MountsRemove = %v, want %v", got.MountsRemove, want)
	}
	for _, managed := range []string{"/home/dev", "/workspace", "/tmp"} {
		if _, ok := got.Mounts[managed]; ok {
			t.Errorf("Mounts contains managed target %q", managed)
		}
		if slices.Contains(got.MountsRemove, managed) {
			t.Errorf("MountsRemove contains managed target %q", managed)
		}
	}
}

func TestBuildMountModifyOptionsSortsRemovedTargets(t *testing.T) {
	live := map[string]msb.MountConfig{
		"/z": msb.Mount.Bind("/z", msb.MountOptions{}),
		"/a": msb.Mount.Bind("/a", msb.MountOptions{}),
		"/m": msb.Mount.Bind("/m", msb.MountOptions{}),
	}

	got, changed, err := buildMountModifyOptions(live, mounts.Mounts{})
	if err != nil {
		t.Fatalf("buildMountModifyOptions() error = %v", err)
	}
	if !changed {
		t.Fatal("changed = false, want true")
	}
	if want := []string{"/a", "/m", "/z"}; !slices.Equal(got.MountsRemove, want) {
		t.Errorf("MountsRemove = %v, want sorted %v", got.MountsRemove, want)
	}
	if len(got.Mounts) != 0 {
		t.Errorf("Mounts = %+v, want empty when only targets are removed", got.Mounts)
	}
}

func TestBuildMountModifyOptionsReplacesChangedBindFlags(t *testing.T) {
	live := map[string]msb.MountConfig{
		"/same": msb.Mount.Bind("/host", msb.MountOptions{Readonly: true, Noexec: true}),
	}
	desired := mounts.Mounts{"/same": {Source: "/host"}}

	got, changed, err := buildMountModifyOptions(live, desired)
	if err != nil {
		t.Fatalf("buildMountModifyOptions() error = %v", err)
	}
	if !changed {
		t.Fatal("changed = false, want true for differing bind flags")
	}
	want := msb.Mount.Bind("/host", msb.MountOptions{})
	if gotMount, ok := got.Mounts["/same"]; !ok || !reflect.DeepEqual(gotMount, want) {
		t.Errorf("Mounts[/same] = %+v (present=%v), want %+v", gotMount, ok, want)
	}
}

func TestBuildMountModifyOptionsRejectsNonBindExtra(t *testing.T) {
	live := map[string]msb.MountConfig{
		"/home/dev": msb.Mount.Named("home", msb.MountOptions{}),
		"/data":     msb.Mount.Named("volume", msb.MountOptions{}),
	}

	_, changed, err := buildMountModifyOptions(live, mounts.Mounts{"/x": {Source: "/host/x"}})

	if err == nil {
		t.Fatal("buildMountModifyOptions() error = nil, want non-bind extra mount rejected")
	}
	if changed {
		t.Fatal("changed = true, want false on error")
	}
}

func TestBuildMountModifyOptionsEmptyDelta(t *testing.T) {
	live := map[string]msb.MountConfig{
		"/home/dev":  msb.Mount.Named("home", msb.MountOptions{}),
		"/workspace": msb.Mount.Bind("/repo", msb.MountOptions{}),
		"/tmp":       msb.Mount.Tmpfs(msb.TmpfsOptions{}),
		"/data":      msb.Mount.Bind("/host/data", msb.MountOptions{Readonly: true}),
	}
	desired := mounts.Mounts{"/data": {Source: "/host/data", Readonly: true}}

	got, changed, err := buildMountModifyOptions(live, desired)
	if err != nil {
		t.Fatalf("buildMountModifyOptions() error = %v", err)
	}
	if changed {
		t.Fatalf("changed = true, want false; options = %+v", got)
	}
	if len(got.Mounts) != 0 || len(got.MountsRemove) != 0 {
		t.Errorf("options = %+v, want empty Mounts and MountsRemove", got)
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
