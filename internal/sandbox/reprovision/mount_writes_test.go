package reprovision

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
)

func TestValidateMountWritesReportsAllConflicts(t *testing.T) {
	cf := &ConfigFiles{
		HostHome:   "/hosthome",
		MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
		Provisioned: map[string][]byte{
			"/home/dev/.config/opencode/opencode.json":  []byte(`{}`),
			"/home/dev/.config/opencode/opencode.jsonc": []byte(`{}`),
		},
		HomeFiles: map[string][]byte{
			"/home/dev/.m2/settings.xml":             []byte("settings"),
			"/home/dev/.config/opencode/agents/x.md": []byte("agent"),
		},
		HomeDeclarations: map[string]HomeDeclaration{
			"/home/dev/.m2/settings.xml": {
				Key:        ".m2/settings.xml",
				ConfigFile: "/cfg/proj/config.yaml",
			},
			"/home/dev/.config/opencode/agents/x.md": {
				Key:        ".config/opencode/agents/x.md",
				ConfigFile: "/cfg/prj/config.yaml",
			},
		},
		Mirror: map[string][]byte{
			"/home/dev/.config/opencode/tui.json": []byte(`{}`),
		},
		MirrorHostPaths: map[string]string{
			"/home/dev/.config/opencode/tui.json": "/host/opencode/tui.json",
		},
		StateDefaults: []StateDefault{
			{VMPath: "/home/dev/.m2/state.json"},
			{VMPath: "/home/dev/.claude.json"},
		},
		Remove:  []string{"/home/dev/.m2/stale.json"},
		Retired: []string{"/home/dev/.config/opencode/retired.json"},
	}
	configured := mounts.Mounts{
		"/home/dev/.cache": {
			Source: "/host/.cache",
		},
		"/home/dev/.m2": {
			Source:           "/host/.m2",
			ConfiguredSource: "~/.m2",
			ConfigFile:       "/cfg/user/config.yaml",
		},
		"/home/dev/.config/opencode": {
			Source:           "/host/opencode",
			ConfiguredSource: "/host/opencode",
			ConfigFile:       "/cfg/project/config.yaml",
		},
	}

	err := ValidateMountWrites(cf, configured)

	want := `mount "/home/dev/.config/opencode" (/host/opencode, declared in /cfg/project/config.yaml) contains files the launcher would write:
  drop-in file /hosthome/.config/opencode/opencode.json
  home entry ".config/opencode/agents/x.md" (declared in /cfg/prj/config.yaml)
  mirror file /host/opencode/tui.json
mount "/home/dev/.m2" (~/.m2, declared in /cfg/user/config.yaml) contains files the launcher would write:
  home entry ".m2/settings.xml" (declared in /cfg/proj/config.yaml)
  state default /home/dev/.m2/state.json
Mount a subdirectory instead, or remove these entries or files.`
	if err == nil {
		t.Fatalf("ValidateMountWrites() = nil, want an error:\n%s", want)
	}
	if diff := cmp.Diff(want, err.Error()); diff != "" {
		t.Errorf("ValidateMountWrites() error (-want +got):\n%s", diff)
	}
}

func TestValidateMountWritesAllowsMountsWithoutWrites(t *testing.T) {
	for name, tc := range map[string]struct {
		cf         *ConfigFiles
		configured mounts.Mounts
	}{
		"mount inside the home entry parent": {
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.m2/settings.xml": []byte("x")},
			},
			configured: mounts.Mounts{"/home/dev/.m2/repository": {Source: "/host/repo"}},
		},
		"cleanup and main config reconciliation are skipped, not rejected": {
			cf: &ConfigFiles{
				MergedPath: "/home/dev/.config/opencode/opencode.jsonc",
				Provisioned: map[string][]byte{
					"/home/dev/.config/opencode/opencode.jsonc": []byte(`{}`),
				},
				Remove:  []string{"/home/dev/.config/opencode/stale.json"},
				Retired: []string{"/home/dev/.config/opencode/retired.json"},
			},
			configured: mounts.Mounts{"/home/dev/.config/opencode": {Source: "/host/opencode"}},
		},
		"mount with no provisioning input": {
			cf:         &ConfigFiles{},
			configured: mounts.Mounts{"/home/dev/.codex": {Source: "/host/codex"}},
		},
		"no configured mounts": {
			cf:         &ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.m2/settings.xml": []byte("x")}},
			configured: mounts.Mounts{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := ValidateMountWrites(tc.cf, tc.configured); err != nil {
				t.Errorf("ValidateMountWrites() = %v, want nil", err)
			}
		})
	}
}

func TestValidateMountWritesRejectsFileAtTheMountTarget(t *testing.T) {
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.m2/settings.xml": []byte("x")},
		HomeDeclarations: map[string]HomeDeclaration{
			"/home/dev/.m2/settings.xml": {Key: ".m2/settings.xml", ConfigFile: "/cfg/config.yaml"},
		},
	}
	configured := mounts.Mounts{
		"/home/dev/.m2/settings.xml": {Source: "/host/settings.xml", ConfigFile: "/cfg/config.yaml"},
	}

	err := ValidateMountWrites(cf, configured)
	if err == nil {
		t.Fatal("ValidateMountWrites() = nil, want a conflict at the mount target")
	}
	want := `mount "/home/dev/.m2/settings.xml" (/host/settings.xml, declared in /cfg/config.yaml) contains files the launcher would write:
  home entry ".m2/settings.xml" (declared in /cfg/config.yaml)
Mount a subdirectory instead, or remove these entries or files.`
	if diff := cmp.Diff(want, err.Error()); diff != "" {
		t.Errorf("ValidateMountWrites() error (-want +got):\n%s", diff)
	}
}

func TestValidateMountWritesAllowsNilConfig(t *testing.T) {
	if err := ValidateMountWrites(
		nil,
		mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}},
	); err != nil {
		t.Errorf("ValidateMountWrites(nil, ...) = %v, want nil", err)
	}
}

func TestValidateMountWritesNamesDeclaredKeyOrRelativePath(t *testing.T) {
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{
			"/home/dev/.m2/custom.json":  []byte("custom"),
			"/home/dev/.m2/settings.xml": []byte("settings"),
		},
		HomeDeclarations: map[string]HomeDeclaration{
			"/home/dev/.m2/custom.json": {Key: "custom-key", ConfigFile: "/cfg/config.yaml"},
		},
	}
	configured := mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}}

	err := ValidateMountWrites(cf, configured)
	if err == nil {
		t.Fatal("ValidateMountWrites() = nil, want a conflict")
	}
	want := `mount "/home/dev/.m2" (/host/.m2) contains files the launcher would write:
  home entry ".m2/settings.xml"
  home entry "custom-key" (declared in /cfg/config.yaml)
Mount a subdirectory instead, or remove these entries or files.`
	if diff := cmp.Diff(want, err.Error()); diff != "" {
		t.Errorf("ValidateMountWrites() error (-want +got):\n%s", diff)
	}
}

func TestValidateMountWritesUsesTheVMPathWhenAMirrorSourceIsUnknown(t *testing.T) {
	cf := &ConfigFiles{
		Mirror: map[string][]byte{"/home/dev/.m2/tui.json": []byte(`{}`)},
	}
	err := ValidateMountWrites(cf, mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}})
	if err == nil || !strings.Contains(err.Error(), "mirror file /home/dev/.m2/tui.json") {
		t.Fatalf("ValidateMountWrites() error = %v, want the mirror VM path named", err)
	}
}
