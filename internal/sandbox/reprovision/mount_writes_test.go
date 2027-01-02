package reprovision

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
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

func TestValidateResolvedMountWriteConflictsThroughASymlink(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cf        *ConfigFiles
		resolved  map[string]pathResolution
		wantError string
	}{
		{
			name: "a home file symlinked into /workspace",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.config/tool/cfg.toml": []byte("x")},
				HomeDeclarations: map[string]HomeDeclaration{
					"/home/dev/.config/tool/cfg.toml": {
						Key:        ".config/tool/cfg.toml",
						ConfigFile: "/cfg/tool/config.yaml",
					},
				},
			},
			resolved: map[string]pathResolution{
				"/workspace":                      {resolved: "/workspace"},
				"/home/dev/.config/tool/cfg.toml": {resolved: "/workspace/host-data/cfg.toml", symlink: "/home/dev/.config/tool"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/workspace" contains files the launcher would write:
  home entry ".config/tool/cfg.toml" (declared in /cfg/tool/config.yaml) via symlink /home/dev/.config/tool
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "a home file symlinked into a configured mount",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.data/settings.xml": []byte("settings")},
				HomeDeclarations: map[string]HomeDeclaration{
					"/home/dev/.data/settings.xml": {
						Key:        ".data/settings.xml",
						ConfigFile: "/cfg/tool/config.yaml",
					},
				},
				BindMounts: mounts.Mounts{
					"/home/dev/.m2": {Source: "/host/.m2", ConfiguredSource: "~/.m2", ConfigFile: "/cfg/user/config.yaml"},
				},
			},
			resolved: map[string]pathResolution{
				"/home/dev/.m2":                {resolved: "/home/dev/.m2"},
				"/home/dev/.data/settings.xml": {resolved: "/home/dev/.m2/settings.xml", symlink: "/home/dev/.data"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.m2" (~/.m2, declared in /cfg/user/config.yaml) contains files the launcher would write:
  home entry ".data/settings.xml" (declared in /cfg/tool/config.yaml) via symlink /home/dev/.data
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "every write kind names its symlink",
			cf: &ConfigFiles{
				HostHome: "/hosthome",
				Provisioned: map[string][]byte{
					"/home/dev/.data/opencode.json": []byte(`{}`),
				},
				Mirror: map[string][]byte{
					"/home/dev/.m2/tui.json": []byte(`{}`),
				},
				MirrorHostPaths: map[string]string{
					"/home/dev/.m2/tui.json": "/host/mirror/tui.json",
				},
				StateDefaults: []StateDefault{
					{VMPath: "/home/dev/.mastate.json"},
				},
				HomeFiles: map[string][]byte{
					"/home/dev/.data/settings.xml": []byte("settings"),
				},
			},
			resolved: map[string]pathResolution{
				"/workspace":                    {resolved: "/workspace"},
				"/home/dev/.mastate.json":       {resolved: "/workspace/state.json", symlink: "/home/dev/.mastate.json"},
				"/home/dev/.data/opencode.json": {resolved: "/workspace/drop-in.json", symlink: "/home/dev/.data"},
				"/home/dev/.data/settings.xml":  {resolved: "/workspace/drop-in/settings.xml", symlink: "/home/dev/.data"},
				"/home/dev/.m2/tui.json":        {resolved: "/workspace/mirror/tui.json", symlink: "/home/dev/.m2"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/workspace" contains files the launcher would write:
  drop-in file /hosthome/.data/opencode.json via symlink /home/dev/.data
  home entry ".data/settings.xml" via symlink /home/dev/.data
  mirror file /host/mirror/tui.json via symlink /home/dev/.m2
  state default /home/dev/.mastate.json via symlink /home/dev/.mastate.json
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "a write resolving exactly onto the mount target",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.data": []byte("settings")},
				BindMounts: mounts.Mounts{
					"/home/dev/.m2": {Source: "/host/.m2"},
				},
			},
			resolved: map[string]pathResolution{
				"/home/dev/.m2":   {resolved: "/home/dev/.m2"},
				"/home/dev/.data": {resolved: "/home/dev/.m2", symlink: "/home/dev/.data"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.m2" (/host/.m2) contains files the launcher would write:
  home entry ".data" via symlink /home/dev/.data
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "a state default whose temporary file is symlinked into /workspace",
			cf: &ConfigFiles{
				StateDefaults: []StateDefault{{VMPath: claudeState}},
			},
			resolved: map[string]pathResolution{
				"/workspace":                  {resolved: "/workspace"},
				claudeState:                   {resolved: claudeState},
				claudeState + stateTempSuffix: {resolved: "/workspace/victim.json", symlink: claudeState + stateTempSuffix},
			},
			wantError: `provisioning would write into a bind mount:
mount "/workspace" contains files the launcher would write:
  state default /home/dev/.claude.json (temporary file) via symlink /home/dev/.claude.json.agents-sandbox.tmp
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "the written-home-files record symlinked into /workspace",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.link/info.json": []byte(`{}`)},
			},
			resolved: map[string]pathResolution{
				"/workspace":                {resolved: "/workspace"},
				"/home/dev/.link/info.json": {resolved: "/home/dev/.link/info.json"},
				writtenHomeFilesPath:        {resolved: "/workspace/victim", symlink: writtenHomeFilesPath},
			},
			wantError: `provisioning would write into a bind mount:
mount "/workspace" contains files the launcher would write:
  written home files record /tmp/agents-sandbox-home-files.json via symlink /tmp/agents-sandbox-home-files.json
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "a mount target reached through a symlink, write with none of its own",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.m2/sub/file": []byte("settings")},
				BindMounts: mounts.Mounts{
					"/home/dev/.m2": {Source: "/host/.m2", ConfigFile: "/cfg/user/config.yaml"},
				},
			},
			resolved: map[string]pathResolution{
				// Only the target redirects; the write sits on its resolved
				// location without a symlink of its own, so the mount line
				// names the target's symlink and where it leads.
				"/home/dev/.m2":          {resolved: "/workspace/bind", symlink: "/home/dev/.m2"},
				"/home/dev/.m2/sub/file": {resolved: "/workspace/bind/sub/file"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.m2" (/host/.m2, declared in /cfg/user/config.yaml, via symlink /home/dev/.m2, which leads to /workspace/bind) contains files the launcher would write:
  home entry ".m2/sub/file"
mount "/workspace" contains files the launcher would write:
  home entry ".m2/sub/file"
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "an entry declared at the symlinked target's destination",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/.real/victim.txt": []byte("settings")},
				HomeDeclarations: map[string]HomeDeclaration{
					"/home/dev/.real/victim.txt": {Key: ".real/victim.txt", ConfigFile: "/cfg/user/config.yaml"},
				},
				BindMounts: mounts.Mounts{
					"/home/dev/.mnt": {Source: "/host/.mnt", ConfiguredSource: "~/.mnt", ConfigFile: "/cfg/user/config.yaml"},
				},
			},
			resolved: map[string]pathResolution{
				// .mnt links to .real, so the entry at the link's destination
				// is a conflict while no symlink rides its declaring route.
				"/home/dev/.mnt":             {resolved: "/home/dev/.real", symlink: "/home/dev/.mnt"},
				"/home/dev/.real/victim.txt": {resolved: "/home/dev/.real/victim.txt"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.mnt" (~/.mnt, declared in /cfg/user/config.yaml, via symlink /home/dev/.mnt, which leads to /home/dev/.real) contains files the launcher would write:
  home entry ".real/victim.txt" (declared in /cfg/user/config.yaml)
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "an entry inside the mount target whose final link escapes it",
			cf: &ConfigFiles{
				HomeFiles:  map[string][]byte{"/home/dev/.m2/escaped.json": []byte(`{}`)},
				BindMounts: mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}},
			},
			resolved: map[string]pathResolution{
				"/home/dev/.m2":              {resolved: "/home/dev/.m2"},
				"/home/dev/.m2/escaped.json": {resolved: "/home/dev/elsewhere/escaped.json"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.m2" (/host/.m2) contains files the launcher would write:
  home entry ".m2/escaped.json"
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "a home write whose parent resolves into the mount while the file escapes it",
			cf: &ConfigFiles{
				HomeFiles:  map[string][]byte{"/home/dev/.data/config.json": []byte(`{}`)},
				BindMounts: mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}},
			},
			resolved: map[string]pathResolution{
				// .data links at the mounted directory, and the config.json
				// inside it links straight back out: the create acts on the
				// .data/config.json entry through the parent alone, whose
				// resolution places it in the mount, while the path's own
				// resolution leads elsewhere and names both of its links.
				"/home/dev/.m2":               {resolved: "/home/dev/.m2"},
				"/home/dev/.data":             {resolved: "/home/dev/.m2", symlink: "/home/dev/.data"},
				"/home/dev/.data/config.json": {resolved: "/home/dev/elsewhere/config.json", symlink: "/home/dev/.data/config.json"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.m2" (/host/.m2) contains files the launcher would write:
  home entry ".data/config.json" via symlink /home/dev/.data/config.json
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "an entry whose mount target resolves through a symlink elsewhere",
			cf: &ConfigFiles{
				HomeFiles:  map[string][]byte{"/home/dev/.m2/escaped.json": []byte(`{}`)},
				BindMounts: mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}},
			},
			resolved: map[string]pathResolution{
				"/home/dev/.m2":              {resolved: "/mnt/bind", symlink: "/home/dev/.m2"},
				"/home/dev/.m2/escaped.json": {resolved: "/home/dev/elsewhere/escaped.json"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/home/dev/.m2" (/host/.m2, via symlink /home/dev/.m2, which leads to /mnt/bind) contains files the launcher would write:
  home entry ".m2/escaped.json"
Mount a subdirectory instead, or remove these entries or files.`,
		},
		{
			name: "an entry directly in /workspace whose final link escapes",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/workspace/provision.json": []byte(`{}`)},
			},
			resolved: map[string]pathResolution{
				"/workspace":                {resolved: "/workspace"},
				"/workspace/provision.json": {resolved: "/home/dev/escaped.json"},
			},
			wantError: `provisioning would write into a bind mount:
mount "/workspace" contains files the launcher would write:
  home entry "/workspace/provision.json"
Mount a subdirectory instead, or remove these entries or files.`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateResolvedMountWrites(tc.cf, tc.resolved, plannedValidationWrites(tc.cf))
			if err == nil {
				t.Fatalf("validateResolvedMountWrites() = nil, want an error:\n%s", tc.wantError)
			}
			if !errors.Is(err, ErrMountConflict) {
				t.Errorf("validateResolvedMountWrites() error = %v, want it to wrap ErrMountConflict", err)
			}
			if diff := cmp.Diff(tc.wantError, err.Error()); diff != "" {
				t.Errorf("validateResolvedMountWrites() error (-want +got):\n%s", diff)
			}
		})
	}
}

func TestValidateResolvedMountWritesAllowsCleanResolutions(t *testing.T) {
	for name, tc := range map[string]struct {
		cf       *ConfigFiles
		resolved map[string]pathResolution
	}{
		"resolution misses every mount": {
			cf: &ConfigFiles{
				HostHome:   "/hosthome",
				MergedPath: opencodeMergedPath,
				Provisioned: map[string][]byte{
					opencodeMergedPath: []byte(`{}`),
				},
				HomeFiles: map[string][]byte{"/home/dev/.m2/settings.xml": []byte("x")},
				Remove:    []string{"/home/dev/.clean/stale"},
			},
			resolved: map[string]pathResolution{
				"/workspace":                 {resolved: "/workspace"},
				opencodeMergedPath:           {resolved: opencodeMergedPath},
				"/home/dev/.m2/settings.xml": {resolved: "/home/dev/.m2/settings.xml"},
				"/home/dev/.clean/stale":     {resolved: "/home/dev/.clean/stale"},
			},
		},
		"no provisioning input": {
			cf:       &ConfigFiles{},
			resolved: nil,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if err := validateResolvedMountWrites(tc.cf, tc.resolved, plannedValidationWrites(tc.cf)); err != nil {
				t.Errorf("validateResolvedMountWrites() = %v, want nil", err)
			}
		})
	}
}

// plannedValidationWrites builds the plan a start's validation judges: every
// declared home file plus the record write, which the tests' staged
// resolutions judge where one exists.
func plannedValidationWrites(cf *ConfigFiles) plannedHomeFiles {
	return plannedHomeFiles{toWrite: cf.HomeFiles, record: []byte("{}"), written: nil}
}

func TestValidateResolvedMountWritesIndexesTheWorkspaceWithoutConfiguredMounts(t *testing.T) {
	// A mount target reached through a symlink (the target spells into the
	// same place the resolution yields) is still the mount target.
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.link/info.json": []byte(`{}`)},
	}
	resolved := map[string]pathResolution{
		"/workspace":                {resolved: "/workspace"},
		"/home/dev/.link/info.json": {resolved: "/workspace/.link/info.json", symlink: "/home/dev/.link"},
	}

	err := validateResolvedMountWrites(cf, resolved, plannedValidationWrites(cf))

	if err == nil || !strings.Contains(err.Error(), `mount "/workspace" contains files`) {
		t.Fatalf("validateResolvedMountWrites() error = %v, want the workspace section", err)
	}
}

func TestResolveProvisioningPathsResolvesInOneExec(t *testing.T) {
	cf := &ConfigFiles{
		HasSnippets: true,
		Merged:      []byte(`{"model":"x"}`),
		MergedPath:  opencodeMergedPath,
		HomeFiles: map[string][]byte{
			"/home/dev/.m2/settings.xml": []byte("settings"),
			"/home/dev/.m2/repository":   []byte("repo"),
		},
		Provisioned: map[string][]byte{
			opencodeMergedPath:                    []byte(`{}`),
			"/home/dev/.config/opencode/tui.json": []byte(`{}`),
		},
		Mirror: map[string][]byte{
			"/home/dev/.config/opencode/tui.json": []byte(`{}`),
		},
		StateDefaults: []StateDefault{
			{VMPath: claudeState, BasePath: mainConfigBasePath(VMHomeDir, claudeState)},
			{VMPath: claudeState},
		},
		Remove:  []string{"/home/dev/.config/opencode/stale.json", opencodeMergedPath},
		Retired: []string{"/home/dev/.service/old.json"},
		BindMounts: mounts.Mounts{
			"/home/dev/.m2":              {},
			"/home/dev/.config/opencode": {},
		},
	}
	wantPaths := []string{
		// Each touched path and its parent directory, the entry a write,
		// rename-over, or remove acts on: there are the paths whose resolutions
		// the entry check judges beyond the path's own.
		"/home/dev",
		claudeState,
		claudeState + stateTempSuffix,
		"/home/dev/.config/opencode",
		opencodeMergedPath,
		"/home/dev/.config/opencode/stale.json",
		"/home/dev/.config/opencode/tui.json",
		"/home/dev/.local/state/agents-sandbox/config-base",
		"/home/dev/.local/state/agents-sandbox/config-base/.claude.json",
		"/home/dev/.m2",
		"/home/dev/.m2/repository",
		"/home/dev/.m2/settings.xml",
		"/home/dev/.service",
		"/home/dev/.service/old.json",
		"/tmp",
		writtenHomeFilesPath,
		"/workspace",
	}
	wantResolved := make(map[string]pathResolution, len(wantPaths))
	for _, path := range wantPaths {
		wantResolved[path] = pathResolution{resolved: path}
	}

	var stdin []byte
	var args []string
	var user string
	execCalls := 0
	sb := &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
		ExecFn: func(_ context.Context, command string, execArgs []string, req msb.ExecRequest) (msb.ShellResult, error) {
			execCalls++
			stdin = req.StdinBytes
			args = execArgs
			user = req.User
			pairs := make([][2]string, 0, len(msbtest.PathResolutionPaths(req.StdinBytes)))
			for _, path := range msbtest.PathResolutionPaths(req.StdinBytes) {
				pairs = append(pairs, [2]string{path, ""})
			}
			return msbtest.NewTestResult(true, guest.ExitOK, resolutionReply(pairs...), "", nil), nil
		},
	}

	resolved, err := resolveProvisioningPaths(context.Background(), sb, cf)
	if err != nil {
		t.Fatalf("resolveProvisioningPaths: %v", err)
	}
	if execCalls != 1 {
		t.Fatalf("resolveProvisioningPaths execed %d times, want exactly one", execCalls)
	}
	if diff := cmp.Diff(wantPaths, msbtest.PathResolutionPaths(stdin)); diff != "" {
		t.Errorf("resolution stdin paths (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]string{msbtest.PathResolutionVerb}, args); diff != "" {
		t.Errorf("resolution argv (-want +got):\n%s", diff)
	}
	if user != guest.RootUser {
		t.Errorf("resolution exec user = %q, want %q", user, guest.RootUser)
	}
	if diff := cmp.Diff(wantResolved, resolved, cmpopts.EquateComparable(pathResolution{})); diff != "" {
		t.Errorf("resolved paths (-want +got):\n%s", diff)
	}
}

func TestResolveProvisioningPathsFailsClosed(t *testing.T) {
	for name, tc := range map[string]msbtest.MockSandboxExecutor{
		"exec refused": {
			FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
			ExecFn: func(_ context.Context, _ string, _ []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				return nil, errors.New("exec refused")
			},
		},
		"non-zero exit": {
			FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
			ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				if !resolutionExec(command, args) {
					return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
				}
				return msbtest.NewTestResult(false, guest.ExitFailure, "", "resolve failed: could not check /home/dev: boom", nil), nil
			},
		},
		"empty answer": {
			FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
			ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				if !resolutionExec(command, args) {
					return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
				}
				return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
			},
		},
		"missing field": {
			FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
			ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				if !resolutionExec(command, args) {
					return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
				}
				return msbtest.NewTestResult(true, guest.ExitOK, "/workspace\x00", "", nil), nil
			},
		},
		"missing location": {
			FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
			ExecFn: func(_ context.Context, command string, args []string, req msb.ExecRequest) (msb.ShellResult, error) {
				if !resolutionExec(command, args) {
					return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
				}
				// One pair per requested path, none of them a location: the
				// parsed count matches, so the empty-location rejection is what
				// fails the answer, not the field count.
				pairs := make([][2]string, 0, len(msbtest.PathResolutionPaths(req.StdinBytes)))
				for range msbtest.PathResolutionPaths(req.StdinBytes) {
					pairs = append(pairs, [2]string{"", ""})
				}
				return msbtest.NewTestResult(true, guest.ExitOK, resolutionReply(pairs...), "", nil), nil
			},
		},
		"extra field": {
			FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
			ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
				if !resolutionExec(command, args) {
					return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
				}
				return msbtest.NewTestResult(true, guest.ExitOK, resolutionReply([2]string{"", ""}, [2]string{"", ""}, [2]string{"", ""}), "", nil), nil
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			cf := &ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.a": []byte("x")}}

			resolved, err := resolveProvisioningPaths(context.Background(), &tc, cf)

			if !errors.Is(err, ErrPathResolution) {
				t.Fatalf("resolveProvisioningPaths error = %v, want it to wrap ErrPathResolution", err)
			}
			if !strings.Contains(err.Error(), "could not be checked against the mounts") {
				t.Errorf("resolveProvisioningPaths error = %v, want the failed mount check named", err)
			}
			if resolved != nil {
				t.Errorf("resolved paths = %v, want nil on a failed resolution", resolved)
			}
		})
	}
}

// TestResolveProvisioningPathsRejectsAnOutdatedHelper pins the running-VM case
// whose image predates the resolution verb: the resolution does not become the
// ordinary provisioning failure but a fatal one with recreation guidance.
func TestResolveProvisioningPathsRejectsAnOutdatedHelper(t *testing.T) {
	sb := &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
		ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
			if !resolutionExec(command, args) {
				return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
			}
			return msbtest.NewTestResult(
				false,
				guest.ExitUsage,
				"",
				"usage: agents-sandbox-guest <verb> [flags] [arguments...]",
				nil,
			), nil
		},
	}

	resolved, err := resolveProvisioningPaths(context.Background(), sb, &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.a": []byte("x")},
	})

	if !errors.Is(err, ErrHelperOutdated) {
		t.Fatalf("resolveProvisioningPaths error = %v, want it to wrap ErrHelperOutdated", err)
	}
	if !strings.Contains(err.Error(), "recreate the VM to adopt the current runner image") {
		t.Errorf("resolveProvisioningPaths error = %v, want recreation guidance", err)
	}
	if resolved != nil {
		t.Errorf("resolved paths = %v, want nil on a failed resolution", resolved)
	}
}

// provisioningResolvedReplyStub is the resolution side of a mock executor that
// answers the resolve exec with a refusal other than the usage exit.
func refusedResolutionExit(exitCode int, stderr string) *msbtest.MockSandboxExecutor {
	return &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
		ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
			if !resolutionExec(command, args) {
				return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
			}
			return msbtest.NewTestResult(false, exitCode, "", stderr, nil), nil
		},
	}
}

func TestProvisionedMountTargetsSortAndDeduplicateTheWorkspaceBind(t *testing.T) {
	for name, tc := range map[string]struct {
		bindMounts mounts.Mounts
		want       []string
	}{
		"no configured mounts": {
			bindMounts: mounts.Mounts{},
			want:       []string{mounts.WorkspaceMountPath},
		},
		"targets sorted around the workspace bind": {
			bindMounts: mounts.Mounts{
				"/home/dev/.m2": {Source: "/host/.m2"},
			},
			want: []string{"/home/dev/.m2", mounts.WorkspaceMountPath},
		},
		"a target past the workspace bind is re-ordered in front of it": {
			bindMounts: mounts.Mounts{
				"/zz-mount": {Source: "/host"},
			},
			want: []string{mounts.WorkspaceMountPath, "/zz-mount"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got := provisionedMountTargets(tc.bindMounts)
			if diff := cmp.Diff(tc.want, got); diff != "" {
				t.Errorf("provisionedMountTargets (-want +got):\n%s", diff)
			}
		})
	}
}

// TestResolveProvisioningPathsNamesTheRefusedExit pins the resolution's refused
// exec: a non-zero, non-usage exit names its code and the helper's stderr
// instead of falling through to the garbled-reply failure, so the launch
// report says what the helper said.
func TestResolveProvisioningPathsNamesTheRefusedExit(t *testing.T) {
	sb := refusedResolutionExit(
		guest.ExitConnect, "resolve failed: could not check /home/dev: helper boom")

	resolved, err := resolveProvisioningPaths(context.Background(), sb, &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.a": []byte("x")},
	})

	want := fmt.Sprintf(
		"provisioning paths could not be checked against the mounts: "+
			"resolve provisioning paths (exit code %d): resolve failed: could not check /home/dev: helper boom",
		guest.ExitConnect)
	if err == nil || err.Error() != want {
		t.Fatalf("resolveProvisioningPaths error = %v, want %q", err, want)
	}
	if resolved != nil {
		t.Errorf("resolved paths = %v, want nil on a failed resolution", resolved)
	}
}

// TestResolveProvisioningPathsKeepsTheParseFailureCauseWrapped pins that a
// garbled answer's parse failure stays on the returned error: the wrap keeps
// the cause visible for errors.Is-based callers of the resolution.
func TestResolveProvisioningPathsKeepsTheParseFailureCauseWrapped(t *testing.T) {
	sb := &msbtest.MockSandboxExecutor{
		FSFn: func() msb.SandboxFS { return newProvisionTestFS(nil) },
		ExecFn: func(_ context.Context, command string, args []string, _ msb.ExecRequest) (msb.ShellResult, error) {
			if !resolutionExec(command, args) {
				return msbtest.NewTestResult(true, guest.ExitOK, "", "", nil), nil
			}
			// One path asked, one field answered: a garbled reply.
			return msbtest.NewTestResult(true, guest.ExitOK, "/x\x00", "", nil), nil
		},
	}

	resolved, err := resolveProvisioningPaths(context.Background(), sb, &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.a": []byte("x")},
	})

	if err == nil {
		t.Fatal("resolveProvisioningPaths() = nil, want the parse failure")
	}
	if !errors.Is(err, ErrPathResolution) {
		t.Errorf("error = %v, want it to wrap ErrPathResolution", err)
	}
	if !strings.Contains(err.Error(), "resolve provisioning paths:") {
		t.Errorf("error = %v, want the resolution named", err)
	}
	if !strings.Contains(err.Error(), "expected a location and a symlink per each") {
		t.Errorf("error = %v, want the parse failure's cause kept reachable", err)
	}
	if resolved != nil {
		t.Errorf("resolved paths = %v, want nil on a failed resolution", resolved)
	}
}

// TestValidateResolvedMountWritesContinuesAfterACleanMount pins the conflict
// scan's sweep: a mount target with nothing to reject does not stop the scan,
// so a later mount's conflicts are still reported.
func TestValidateResolvedMountWritesContinuesAfterACleanMount(t *testing.T) {
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.m2/settings.xml": []byte("x")},
		BindMounts: mounts.Mounts{
			"/home/dev/.aaa": {Source: "/host/.aaa"},
			"/home/dev/.m2":  {Source: "/host/.m2"},
		},
	}
	resolved := map[string]pathResolution{
		"/workspace":                 {resolved: "/workspace"},
		"/home/dev/.aaa":             {resolved: "/home/dev/.aaa"},
		"/home/dev/.m2":              {resolved: "/home/dev/.m2"},
		"/home/dev/.m2/settings.xml": {resolved: "/home/dev/.m2/settings.xml"},
	}

	err := validateResolvedMountWrites(cf, resolved, plannedValidationWrites(cf))
	if err == nil {
		t.Fatal("validateResolvedMountWrites() = nil, want the later mount's conflict")
	}
	want := `provisioning would write into a bind mount:
mount "/home/dev/.m2" (/host/.m2) contains files the launcher would write:
  home entry ".m2/settings.xml"
Mount a subdirectory instead, or remove these entries or files.`
	if diff := cmp.Diff(want, err.Error()); diff != "" {
		t.Errorf("validateResolvedMountWrites() error (-want +got):\n%s", diff)
	}
}

// TestMountConfiguredDetailNamesTheSourceAndItsDeclaration pins the mount line
// detail: the source as the user configured it, with the declaring config file
// when there is one, and no detail for the workspace bind.
func TestMountConfiguredDetailNamesTheSourceAndItsDeclaration(t *testing.T) {
	for name, tc := range map[string]struct {
		mount mounts.BindMount
		want  string
	}{
		"no declaring detail": {
			mount: mounts.BindMount{},
			want:  "",
		},
		"the configured spelling wins": {
			mount: mounts.BindMount{Source: "/host/.m2", ConfiguredSource: "~/.m2"},
			want:  "~/.m2",
		},
		"the resolved source": {
			mount: mounts.BindMount{Source: "/host/.m2"},
			want:  "/host/.m2",
		},
		"the configured source alone": {
			mount: mounts.BindMount{ConfiguredSource: "~/.m2"},
			want:  "~/.m2",
		},
		"the resolved source with its declaration": {
			mount: mounts.BindMount{Source: "/host/.m2", ConfigFile: "/cfg/config.yaml"},
			want:  "/host/.m2, declared in /cfg/config.yaml",
		},
		"the configured spelling with its declaration": {
			mount: mounts.BindMount{ConfiguredSource: "~/.m2", ConfigFile: "/cfg/config.yaml"},
			want:  "~/.m2, declared in /cfg/config.yaml",
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := mountConfiguredDetail(tc.mount); got != tc.want {
				t.Errorf("mountConfiguredDetail() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestValidateResolvedMountWritesNamesDeclaredKeyOrRelativePath(t *testing.T) {
	cf := &ConfigFiles{
		Mirror: map[string][]byte{"/home/dev/.m2/tui.json": []byte(`{}`)},
	}
	err := ValidateMountWrites(cf, mounts.Mounts{"/home/dev/.m2": {Source: "/host/.m2"}})
	if err == nil || !strings.Contains(err.Error(), "mirror file /home/dev/.m2/tui.json") {
		t.Fatalf("ValidateMountWrites() error = %v, want the mirror VM path named", err)
	}
}
