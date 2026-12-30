package vm

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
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
	if diff := cmp.Diff([]string{"B"}, got.EnvRemove); diff != "" {
		t.Errorf("EnvRemove = %v, want %v (-want +got):\n%s", got.EnvRemove, []string{"B"}, diff)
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
	if diff := cmp.Diff([]string{"A", "M", "Z"}, got.EnvRemove); diff != "" {
		t.Errorf("EnvRemove = %v, want sorted %v (-want +got):\n%s", got.EnvRemove, []string{"A", "M", "Z"}, diff)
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
	if diff := cmp.Diff(wantMounts, got.Mounts); diff != "" {
		t.Errorf("Mounts = %+v, want %+v (-want +got):\n%s", got.Mounts, wantMounts, diff)
	}
	if diff := cmp.Diff([]string{"/b"}, got.MountsRemove); diff != "" {
		t.Errorf("MountsRemove = %v, want %v (-want +got):\n%s", got.MountsRemove, []string{"/b"}, diff)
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
	if diff := cmp.Diff([]string{"/a", "/m", "/z"}, got.MountsRemove); diff != "" {
		t.Errorf(
			"MountsRemove = %v, want sorted %v (-want +got):\n%s",
			got.MountsRemove,
			[]string{"/a", "/m", "/z"},
			diff,
		)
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
		"/data": msb.Mount.Bind("/host/data", msb.MountOptions{
			Readonly:           true,
			StatVirtualization: msb.StatVirtualizationStrict,
			HostPermissions:    msb.HostPermissionsPrivate,
		}),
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

func TestBindMountMatchesNormalizesRuntimeDefaults(t *testing.T) {
	unset := msb.MountOptions{}
	concrete := msb.MountOptions{
		StatVirtualization: msb.StatVirtualizationStrict,
		HostPermissions:    msb.HostPermissionsPrivate,
	}
	cases := []struct {
		name    string
		live    msb.MountConfig
		desired msb.MountConfig
		want    bool
	}{
		{
			name:    "concrete runtime defaults match unset launcher defaults",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", unset),
			want:    true,
		},
		{
			name:    "unset live defaults match concrete desired defaults",
			live:    msb.Mount.Bind("/host", unset),
			desired: msb.Mount.Bind("/host", concrete),
			want:    true,
		},
		{
			name: "relaxed stat virtualization differs from default strict",
			live: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationRelaxed,
				HostPermissions:    msb.HostPermissionsPrivate,
			}),
			desired: msb.Mount.Bind("/host", unset),
			want:    false,
		},
		{
			name: "mirror host permissions differ from default private",
			live: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsMirror,
			}),
			desired: msb.Mount.Bind("/host", unset),
			want:    false,
		},
		{
			name:    "concrete defaults differ from relaxed desired stat virtualization",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", msb.MountOptions{StatVirtualization: msb.StatVirtualizationRelaxed}),
			want:    false,
		},
		{
			name:    "concrete defaults differ from mirror desired host permissions",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", msb.MountOptions{HostPermissions: msb.HostPermissionsMirror}),
			want:    false,
		},
		{
			name:    "readonly differs",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", msb.MountOptions{Readonly: true}),
			want:    false,
		},
		{
			name:    "noexec differs",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", msb.MountOptions{Noexec: true}),
			want:    false,
		},
		{
			name:    "nosuid differs",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", msb.MountOptions{Nosuid: true}),
			want:    false,
		},
		{
			name:    "nodev differs",
			live:    msb.Mount.Bind("/host", concrete),
			desired: msb.Mount.Bind("/host", msb.MountOptions{Nodev: true}),
			want:    false,
		},
		{
			name:    "source differs",
			live:    msb.Mount.Bind("/other", concrete),
			desired: msb.Mount.Bind("/host", unset),
			want:    false,
		},
		{
			name: "owner differs",
			live: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsPrivate,
				Owner:              &msb.MountOwner{UID: 1},
			}),
			desired: msb.Mount.Bind("/host", unset),
			want:    false,
		},
		{
			name: "equal nonnil owners match",
			live: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsPrivate,
				Owner:              &msb.MountOwner{UID: 1000, GID: 1000},
			}),
			desired: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsPrivate,
				Owner:              &msb.MountOwner{UID: 1000, GID: 1000},
			}),
			want: true,
		},
		{
			name: "differing nonnil owners differ",
			live: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsPrivate,
				Owner:              &msb.MountOwner{UID: 1000, GID: 1000},
			}),
			desired: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsPrivate,
				Owner:              &msb.MountOwner{UID: 1001, GID: 1000},
			}),
			want: false,
		},
		{
			name: "quota differs",
			live: msb.Mount.Bind("/host", msb.MountOptions{
				StatVirtualization: msb.StatVirtualizationStrict,
				HostPermissions:    msb.HostPermissionsPrivate,
				QuotaMiB:           10,
			}),
			desired: msb.Mount.Bind("/host", unset),
			want:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := bindMountMatches(tc.live, tc.desired); got != tc.want {
				t.Errorf("bindMountMatches() = %v, want %v", got, tc.want)
			}
		})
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

// TestBeginLiveModifyWithoutWriterFailsClosed pins that a live action refuses
// to mutate the VM when no pending-record writer is configured.
func TestBeginLiveModifyWithoutWriterFailsClosed(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	token, resumed, err := beginLiveModify(ProjectVMCreation{UI: &ui}, LiveModifyEnv)
	if err == nil || !strings.Contains(err.Error(), "no pending live-modify writer configured") {
		t.Fatalf("beginLiveModify error = %v, want the missing-writer rejection", err)
	}
	if token != "" || resumed {
		t.Errorf("beginLiveModify = (%q, %v), want zero result on missing writer", token, resumed)
	}
}

// TestCompleteLiveModifyWithoutCallbackWarns pins that an immediate completion
// without a configured callback warns and continues instead of panicking or
// silently swallowing the missing writer.
func TestCompleteLiveModifyWithoutCallbackWarns(t *testing.T) {
	ui := termiotest.NewTestMock(t)
	completeLiveModify(ProjectVMCreation{UI: &ui}, LiveModifyEnv, "token")
	warnings := strings.Join(ui.WarnCalls, "\n")
	if !strings.Contains(warnings, "no live-modify completion callback configured") {
		t.Errorf("warnings = %v, want the missing-completion-callback warning", ui.WarnCalls)
	}
}

// TestModifyAndCheckConflictsWrapsModifyError pins that a live Modify failure
// stays unwrap-able for callers classifying the runtime error.
func TestModifyAndCheckConflictsWrapsModifyError(t *testing.T) {
	cause := errors.New("modify failed")
	handle := &msbtest.MockSandboxHandle{Name_: "vm", ModifyErr: cause}

	err := modifyAndCheckConflicts(context.Background(), handle, msb.ModifyOptions{}, "env")
	if !errors.Is(err, cause) {
		t.Fatalf("modifyAndCheckConflicts error = %v, want it to wrap %v", err, cause)
	}
	if !strings.Contains(err.Error(), "modify env") {
		t.Errorf("modifyAndCheckConflicts error = %q, want it to name the operation", err)
	}
}
