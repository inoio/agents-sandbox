package main

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	sandboxmsb "github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/naming"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

var errBoom = errors.New("boom")

func runListCmdTest(t *testing.T, cmdArgs []string, mockSetup func(m *msbtest.MockMsbClient), wantOut,
	wantInfo []string, wantErr bool, wantErrContains string,
) {
	t.Helper()
	mock := &msbtest.MockMsbClient{}
	mockSetup(mock)
	cmd, ui := setupCommandFixtures(t, cmdArgs...)
	msbtest.WithMsbMock(t, mock)

	if err := cmd.Execute(); err != nil {
		if !wantErr {
			t.Fatalf("unexpected error: %v", err)
		}
		if wantErrContains != "" && !strings.Contains(err.Error(), wantErrContains) {
			t.Errorf("error %q should contain %q", err.Error(), wantErrContains)
		}
		return
	}
	if wantErr {
		t.Error("expected error, got none")
		return
	}
	for _, want := range wantOut {
		if !containsNormalized(ui.OutCalls, want) {
			t.Errorf("OutCalls missing %q; got: %v", want, ui.OutCalls)
		}
	}
	for _, want := range wantInfo {
		if !containsNormalized(ui.InfoCalls, want) {
			t.Errorf("InfoCalls missing %q; got: %v", want, ui.InfoCalls)
		}
	}
}

// containsNormalized reports whether any element of got matches want when both
// are whitespace-normalized. Column padding produced by the list renderers
// (e.g. %-50s) depends on identifier widths that change independently of
// test data, so alignment is not part of the assertion.
func containsNormalized(got []string, want string) bool {
	norm := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	wantN := norm(want)
	for _, g := range got {
		if norm(g) == wantN {
			return true
		}
	}
	return false
}

func TestListSandboxes(t *testing.T) {
	type testCase struct {
		name            string
		mockSetup       func(m *msbtest.MockMsbClient)
		wantOut         []string
		wantInfo        []string
		wantErr         bool
		wantErrContains string
	}

	tests := []testCase{
		{
			name:      "empty (no sandboxes found)",
			mockSetup: func(_ *msbtest.MockMsbClient) {},
			wantInfo:  []string{"No sandboxes found."},
		},
		{
			name: "one sandbox running",
			mockSetup: func(m *msbtest.MockMsbClient) {
				m.Sandboxes = []sandboxmsb.SandboxHandle{
					&msbtest.MockSandboxHandle{
						Name_:      "agents-sandbox-vm-abc123",
						Status_:    sandboxmsb.SandboxStatusRunning,
						CreatedAt_: time.Date(2026, 8, 17, 10, 30, 0, 0, time.UTC),
						UpdatedAt_: time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
						Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:latest"},
					},
				}
			},
			wantOut: []string{
				"NAME IMAGE STATUS CREATED",
				"agents-sandbox-vm-abc123 agents-sandbox/runner:latest running 2026-08-17 10:30:00",
			},
		},
		{
			name: "multiple sandboxes",
			mockSetup: func(m *msbtest.MockMsbClient) {
				m.Sandboxes = []sandboxmsb.SandboxHandle{
					&msbtest.MockSandboxHandle{
						Name_:      "agents-sandbox-vm-alpha",
						Status_:    sandboxmsb.SandboxStatusRunning,
						CreatedAt_: time.Date(2026, 8, 17, 9, 0, 0, 0, time.UTC),
						UpdatedAt_: time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
						Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:latest"},
					},
					&msbtest.MockSandboxHandle{
						Name_:      "agents-sandbox-vm-beta",
						Status_:    sandboxmsb.SandboxStatusStopped,
						CreatedAt_: time.Date(2026, 8, 16, 12, 0, 0, 0, time.UTC),
						UpdatedAt_: time.Date(2026, 8, 16, 13, 0, 0, 0, time.UTC),
						Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:v1.0.0"},
					},
					&msbtest.MockSandboxHandle{
						Name_:      "agents-sandbox-vm-gamma",
						Status_:    sandboxmsb.SandboxStatusDraining,
						CreatedAt_: time.Date(2026, 8, 15, 8, 30, 0, 0, time.UTC),
						UpdatedAt_: time.Date(2026, 8, 15, 9, 15, 0, 0, time.UTC),
						Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:v2.0.0"},
					},
				}
			},
			wantOut: []string{
				"agents-sandbox-vm-alpha agents-sandbox/runner:latest running 2026-08-17 09:00:00",
				"agents-sandbox-vm-beta agents-sandbox/runner:v1.0.0 stopped 2026-08-16 12:00:00",
				"agents-sandbox-vm-gamma agents-sandbox/runner:v2.0.0 draining 2026-08-15 08:30:00",
			},
		},
		{
			name: "non-project VMs filtered",
			mockSetup: func(m *msbtest.MockMsbClient) {
				m.Sandboxes = []sandboxmsb.SandboxHandle{
					&msbtest.MockSandboxHandle{Name_: "myvm-other-abc", Status_: sandboxmsb.SandboxStatusRunning},
					&msbtest.MockSandboxHandle{Name_: "legacy-vm-xyz", Status_: sandboxmsb.SandboxStatusRunning},
					&msbtest.MockSandboxHandle{
						Name_:      "agents-sandbox-vm-abc",
						Status_:    sandboxmsb.SandboxStatusRunning,
						CreatedAt_: time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
						UpdatedAt_: time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
						Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:latest"},
					},
				}
			},
			wantOut: []string{
				"agents-sandbox-vm-abc agents-sandbox/runner:latest running 2026-08-17 10:00:00",
			},
		},
		{
			name:            "list sandboxes error",
			mockSetup:       func(m *msbtest.MockMsbClient) { m.ListSandboxesErr = errBoom },
			wantErr:         true,
			wantErrContains: "list sandboxes",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.Parallel() - disabled due to shared global test hook
			runListCmdTest(
				t,
				[]string{cmdList},
				tt.mockSetup,
				tt.wantOut,
				tt.wantInfo,
				tt.wantErr,
				tt.wantErrContains,
			)
		})
	}
}

// projectSandbox builds a running project-VM mock handle with the given label map.
func projectSandbox(name string, labels map[string]string) *msbtest.MockSandboxHandle {
	return &msbtest.MockSandboxHandle{
		Name_:      name,
		Status_:    sandboxmsb.SandboxStatusRunning,
		CreatedAt_: time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
		UpdatedAt_: time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
		Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:latest", Labels: labels},
	}
}

func TestListSandboxesLabelFilter(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-match",
			map[string]string{naming.LabelProject: "myslug"}),
		projectSandbox("agents-sandbox-vm-other",
			map[string]string{naming.LabelProject: "otherslug"}),
	}
	mock.ListSandboxesFn = func(_ context.Context, labels map[string]string) ([]sandboxmsb.SandboxHandle, error) {
		var filtered []sandboxmsb.SandboxHandle
		for _, h := range mock.Sandboxes {
			cfg, _ := h.Config()
			if labelsMatch(cfg.Labels, labels) {
				filtered = append(filtered, h)
			}
		}
		return filtered, nil
	}
	cmd, ui := setupCommandFixtures(t, cmdList, "--label", "org.agents-sandbox.project=myslug")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-match agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("matching sandbox row missing; got: %v", ui.OutCalls)
	}
	if containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-other agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("non-matching sandbox row should be absent; got: %v", ui.OutCalls)
	}
}

// TestListSandboxesIncludeTasks pins the escape hatch: the default listing hides a
// task sandbox, and --include-tasks shows it, including one identified only by its
// pre-label name.
func TestListSandboxesIncludeTasks(t *testing.T) {
	task := &msbtest.MockSandboxHandle{
		Name_:      "agents-sandbox-task-proj-opencode-1729000000000000000",
		Status_:    sandboxmsb.SandboxStatusRunning,
		CreatedAt_: time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
		UpdatedAt_: time.Date(2026, 8, 17, 11, 0, 0, 0, time.UTC),
		Cfg:        &sandboxmsb.SandboxConfig{Image: "agents-sandbox/runner:latest"},
	}
	taskRow := "agents-sandbox-task-proj-opencode-1729000000000000000 " +
		"agents-sandbox/runner:latest running 2026-08-17 10:00:00"

	defaults, ui := setupCommandFixtures(t, cmdList)
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []sandboxmsb.SandboxHandle{task}})
	if err := defaults.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if containsNormalized(ui.OutCalls, taskRow) {
		t.Errorf("default listing showed a task sandbox; got: %v", ui.OutCalls)
	}

	withTasks, ui := setupCommandFixtures(t, cmdList, "--include-tasks")
	msbtest.WithMsbMock(t, &msbtest.MockMsbClient{Sandboxes: []sandboxmsb.SandboxHandle{task}})
	if err := withTasks.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsNormalized(ui.OutCalls, taskRow) {
		t.Errorf("--include-tasks listing missing the task sandbox; got: %v", ui.OutCalls)
	}
}

func labelsMatch(got, want map[string]string) bool {
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

func TestListSandboxesLabelInvalid(t *testing.T) {
	runListCmdTest(t, []string{cmdList, "--label", "missing-equals"},
		func(_ *msbtest.MockMsbClient) {}, nil, nil, true, "invalid label")
}

func TestListSandboxesLimit(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-alpha", nil),
		projectSandbox("agents-sandbox-vm-beta", nil),
	}
	cmd, ui := setupCommandFixtures(t, cmdList, "--limit", "1")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-alpha agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("alpha row missing; got: %v", ui.OutCalls)
	}
	if containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-beta agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("beta row should be absent when limited to 1; got: %v", ui.OutCalls)
	}
}

func TestListSandboxesLimitZeroMeansNoLimit(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-alpha", nil),
		projectSandbox("agents-sandbox-vm-beta", nil),
	}
	cmd, ui := setupCommandFixtures(t, cmdList, "--limit", "0")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"agents-sandbox-vm-alpha agents-sandbox/runner:latest running 2026-08-17 10:00:00",
		"agents-sandbox-vm-beta agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	} {
		if !containsNormalized(ui.OutCalls, want) {
			t.Errorf("OutCalls missing row %q with --limit 0 (should mean no limit); got: %v", want, ui.OutCalls)
		}
	}
}

func TestListSandboxesRunningOnly(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-running", nil),
		projectSandbox("agents-sandbox-vm-stopped", nil),
	}
	mock.Sandboxes[1].(*msbtest.MockSandboxHandle).Status_ = sandboxmsb.SandboxStatusStopped
	cmd, ui := setupCommandFixtures(t, cmdList, "--running")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-running agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("running sandbox row missing; got: %v", ui.OutCalls)
	}
	if containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-stopped agents-sandbox/runner:latest stopped 2026-08-17 10:00:00",
	) {
		t.Errorf("stopped sandbox row should be absent; got: %v", ui.OutCalls)
	}
}

func TestListSandboxesStoppedOnly(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-running", nil),
		projectSandbox("agents-sandbox-vm-stopped", nil),
	}
	mock.Sandboxes[1].(*msbtest.MockSandboxHandle).Status_ = sandboxmsb.SandboxStatusStopped
	cmd, ui := setupCommandFixtures(t, cmdList, "--stopped")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-stopped agents-sandbox/runner:latest stopped 2026-08-17 10:00:00",
	) {
		t.Errorf("stopped sandbox row missing; got: %v", ui.OutCalls)
	}
	if containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-running agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("running sandbox row should be absent; got: %v", ui.OutCalls)
	}
}

func TestListSandboxesBothFlagsRunningWins(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-running", nil),
		projectSandbox("agents-sandbox-vm-stopped", nil),
	}
	mock.Sandboxes[1].(*msbtest.MockSandboxHandle).Status_ = sandboxmsb.SandboxStatusStopped
	cmd, ui := setupCommandFixtures(t, cmdList, "--running", "--stopped")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-running agents-sandbox/runner:latest running 2026-08-17 10:00:00",
	) {
		t.Errorf("running sandbox row missing; got: %v", ui.OutCalls)
	}
	if containsNormalized(
		ui.OutCalls,
		"agents-sandbox-vm-stopped agents-sandbox/runner:latest stopped 2026-08-17 10:00:00",
	) {
		t.Errorf("stopped sandbox row should be absent when running wins; got: %v", ui.OutCalls)
	}
}

// TestListNamesFlagRemoved pins that the deprecated --names alias is gone; the
// global --quiet/-q prints identifiers only.
func TestListNamesFlagRemoved(t *testing.T) {
	cmd, _ := setupCommandFixtures(t, cmdList, "--names")
	err := cmd.Execute()
	if err == nil {
		t.Fatal("list --names must be rejected after the alias removal")
	}
	if !strings.Contains(err.Error(), "names") {
		t.Errorf("error = %q, want it to name the unknown --names flag", err)
	}
}

func TestListSandboxesQuiet(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-alpha", nil),
		projectSandbox("agents-sandbox-vm-beta", nil),
	}
	cmd, ui := setupCommandFixtures(t, cmdList, "--quiet")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"agents-sandbox-vm-alpha", "agents-sandbox-vm-beta"} {
		if !containsNormalized(ui.PrintCalls, want) {
			t.Errorf("PrintCalls missing name %q; got: %v", want, ui.PrintCalls)
		}
	}
	if len(ui.OutCalls) != 0 {
		t.Errorf("quiet list should not write table output, got: %v", ui.OutCalls)
	}
}

// TestListSandboxesEnvQuiet proves an env/config-driven quiet (no --quiet flag)
// still selects identifiers-only output, since the handlers key off the
// effective UI quiet rather than the raw flag.
func TestListSandboxesEnvQuiet(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_QUIET", "true")
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-alpha", nil),
		projectSandbox("agents-sandbox-vm-beta", nil),
	}
	cmd, ui := setupCommandFixtures(t, cmdList)
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"agents-sandbox-vm-alpha", "agents-sandbox-vm-beta"} {
		if !containsNormalized(ui.PrintCalls, want) {
			t.Errorf("PrintCalls missing name %q; got: %v", want, ui.PrintCalls)
		}
	}
	if len(ui.OutCalls) != 0 {
		t.Errorf("env quiet list should not write table output, got: %v", ui.OutCalls)
	}
}

func TestListSandboxesFormatJSON(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Sandboxes = []sandboxmsb.SandboxHandle{
		projectSandbox("agents-sandbox-vm-abc",
			map[string]string{naming.LabelProject: "myslug"}),
	}
	cmd, ui := setupCommandFixtures(t, cmdList, "--format", "json")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	var got []struct {
		Name    string            `json:"name"`
		Status  string            `json:"status"`
		Image   string            `json:"image"`
		Labels  map[string]string `json:"labels"`
		Created time.Time         `json:"created"`
		Updated time.Time         `json:"updated"`
	}
	if err := json.Unmarshal([]byte(joined), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v; output: %q", err, joined)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 sandbox in JSON, got %d: %q", len(got), joined)
	}
	s := got[0]
	if s.Name != "agents-sandbox-vm-abc" || s.Status != "running" ||
		s.Image != "agents-sandbox/runner:latest" || s.Labels[naming.LabelProject] != "myslug" {
		t.Errorf("unexpected JSON fields: %+v", s)
	}
	if s.Created.IsZero() || s.Updated.IsZero() {
		t.Errorf("created/updated should unmarshal as times, got %v / %v", s.Created, s.Updated)
	}
}

func TestListSandboxesFormatJSONQuietConflict(t *testing.T) {
	runListCmdTest(t, []string{cmdList, "--quiet", "--format", "json"},
		func(_ *msbtest.MockMsbClient) {}, nil, nil, true, "mutually exclusive")
}

func TestListSandboxesFormatUnknown(t *testing.T) {
	runListCmdTest(t, []string{cmdList, "--format", "yaml"},
		func(_ *msbtest.MockMsbClient) {}, nil, nil, true, "unsupported format")
}

func TestListImages(t *testing.T) {
	type testCase struct {
		name            string
		mockSetup       func(m *msbtest.MockMsbClient)
		wantOut         []string
		wantInfo        []string
		wantErr         bool
		wantErrContains string
	}

	tests := []testCase{
		{
			name:      "empty (no images found)",
			mockSetup: func(_ *msbtest.MockMsbClient) {},
			wantInfo:  []string{"No images found."},
		},
		{
			name: "one image",
			mockSetup: func(m *msbtest.MockMsbClient) {
				m.Images = []sandboxmsb.ImageHandle{
					&msbtest.MockImageHandle{
						Reference_:      "agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest",
						ManifestDigest_: "sha256-abc123def456",
						SizeBytes_:      int64PtrCLI(2 * 1024 * 1024 * 1024),
						CreatedAt_:      time.Date(2026, 8, 17, 10, 42, 36, 0, time.UTC),
					},
				}
			},
			wantOut: []string{
				"REFERENCE DIGEST SIZE CREATED",
				"agents-sandbox/runner-proj-1mjusbm3wikhb0:opencode-latest sha256-abc123def456 2 GiB 2026-08-17 10:42:36",
			},
		},
		{
			name: "multiple images",
			mockSetup: func(m *msbtest.MockMsbClient) {
				m.Images = []sandboxmsb.ImageHandle{
					&msbtest.MockImageHandle{
						Reference_:      "agents-sandbox/runner-alpha-1mjusbm3wikhb0:opencode-latest",
						ManifestDigest_: "sha256-aaa",
						SizeBytes_:      int64PtrCLI(864256000),
						CreatedAt_:      time.Date(2026, 8, 17, 9, 0, 0, 0, time.UTC),
					},
					&msbtest.MockImageHandle{
						Reference_:      "agents-sandbox/runner-beta-1mjusbm3wikhb0:pi-latest",
						ManifestDigest_: "sha256-bbb",
						SizeBytes_:      int64PtrCLI(1024),
						CreatedAt_:      time.Date(2026, 8, 16, 12, 0, 0, 0, time.UTC),
					},
					&msbtest.MockImageHandle{
						Reference_:      "agents-sandbox/runner-gamma-1mjusbm3wikhb0:opencode-latest",
						ManifestDigest_: "sha256-ccc",
					},
				}
			},
			wantOut: []string{
				"agents-sandbox/runner-alpha-1mjusbm3wikhb0:opencode-latest sha256-aaa 824.2 MiB 2026-08-17 09:00:00",
				"agents-sandbox/runner-beta-1mjusbm3wikhb0:pi-latest sha256-bbb 1 KiB 2026-08-16 12:00:00",
				"agents-sandbox/runner-gamma-1mjusbm3wikhb0:opencode-latest sha256-ccc unknown",
			},
		},
		{
			name: "non-opencode images filtered",
			mockSetup: func(m *msbtest.MockMsbClient) {
				m.Images = []sandboxmsb.ImageHandle{
					&msbtest.MockImageHandle{
						Reference_:      "agents-sandbox/runner-xyz-1mjusbm3wikhb0:opencode-latest",
						ManifestDigest_: "sha256-abc123",
						SizeBytes_:      int64PtrCLI(512),
						CreatedAt_:      time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
					},
					&msbtest.MockImageHandle{Reference_: "docker.io/some/img:latest", ManifestDigest_: "sha256-xxx"},
				}
			},
			wantOut: []string{
				"agents-sandbox/runner-xyz-1mjusbm3wikhb0:opencode-latest sha256-abc123 512 B 2026-08-17 10:00:00",
			},
		},
		{
			name:            "list images error",
			mockSetup:       func(m *msbtest.MockMsbClient) { m.ListImagesErr = errBoom },
			wantErr:         true,
			wantErrContains: "list images",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// t.Parallel() - disabled due to shared global test hook
			runListCmdTest(
				t,
				[]string{cmdImage, cmdList},
				tt.mockSetup,
				tt.wantOut,
				tt.wantInfo,
				tt.wantErr,
				tt.wantErrContains,
			)
		})
	}
}

func TestListImagesQuiet(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Images = []sandboxmsb.ImageHandle{
		&msbtest.MockImageHandle{
			Reference_:      "agents-sandbox/runner-aaa-1mjusbm3wikhb0:opencode-latest",
			ManifestDigest_: "sha256-aaa",
		},
		&msbtest.MockImageHandle{
			Reference_:      "agents-sandbox/runner-bbb-1mjusbm3wikhb0:pi-latest",
			ManifestDigest_: "sha256-bbb",
		},
	}
	cmd, ui := setupCommandFixtures(t, cmdImage, cmdList, "--quiet")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"agents-sandbox/runner-aaa-1mjusbm3wikhb0:opencode-latest",
		"agents-sandbox/runner-bbb-1mjusbm3wikhb0:pi-latest",
	} {
		if !containsNormalized(ui.PrintCalls, want) {
			t.Errorf("PrintCalls missing reference %q; got: %v", want, ui.PrintCalls)
		}
	}
	if containsNormalized(ui.OutCalls, "REFERENCE DIGEST SIZE CREATED") {
		t.Errorf("column header should be absent in quiet mode; got: %v", ui.OutCalls)
	}
}

func TestListImagesEnvQuiet(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_QUIET", "true")
	mock := &msbtest.MockMsbClient{}
	mock.Images = []sandboxmsb.ImageHandle{
		&msbtest.MockImageHandle{
			Reference_:      "agents-sandbox/runner-aaa-1mjusbm3wikhb0:opencode-latest",
			ManifestDigest_: "sha256-aaa",
		},
		&msbtest.MockImageHandle{
			Reference_:      "agents-sandbox/runner-bbb-1mjusbm3wikhb0:pi-latest",
			ManifestDigest_: "sha256-bbb",
		},
	}
	cmd, ui := setupCommandFixtures(t, cmdImage, cmdList)
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{
		"agents-sandbox/runner-aaa-1mjusbm3wikhb0:opencode-latest",
		"agents-sandbox/runner-bbb-1mjusbm3wikhb0:pi-latest",
	} {
		if !containsNormalized(ui.PrintCalls, want) {
			t.Errorf("PrintCalls missing reference %q; got: %v", want, ui.PrintCalls)
		}
	}
	if len(ui.OutCalls) != 0 {
		t.Errorf("env quiet image list should not write table output, got: %v", ui.OutCalls)
	}
}

func TestListImagesFormatUnknown(t *testing.T) {
	runListCmdTest(t, []string{cmdImage, cmdList, "--format", "yaml"},
		func(_ *msbtest.MockMsbClient) {}, nil, nil, true, "unsupported format")
}

func TestListImagesFormatJSON(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	reference := "agents-sandbox/runner-abc-1mjusbm3wikhb0:opencode-latest"
	mock.Images = []sandboxmsb.ImageHandle{
		&msbtest.MockImageHandle{
			Reference_:      reference,
			ManifestDigest_: "sha256-abc",
			SizeBytes_:      int64PtrCLI(1024),
			CreatedAt_:      time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
		},
	}
	cmd, ui := setupCommandFixtures(t, cmdImage, cmdList, "--format", "json")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	var got []struct {
		Reference string `json:"reference"`
		Digest    string `json:"digest"`
		Size      string `json:"size"`
		Created   string `json:"created"`
	}
	if err := json.Unmarshal([]byte(joined), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v; output: %q", err, joined)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 image in JSON, got %d: %q", len(got), joined)
	}
	if got[0].Reference != reference || got[0].Digest != "sha256-abc" ||
		got[0].Size != "1 KiB" ||
		got[0].Created != "2026-08-17 10:00:00" {
		t.Errorf("unexpected JSON fields: %+v", got[0])
	}
}

func TestListImagesFormatJSONEmpty(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	cmd, ui := setupCommandFixtures(t, cmdImage, cmdList, "--format", "json")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.TrimSpace(strings.Join(ui.OutCalls, "\n"))
	if joined != "[]" {
		t.Errorf("empty image list JSON = %q, want %q", joined, "[]")
	}
}

func TestListVolumesQuiet(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	mock.Volumes = []sandboxmsb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-aaa", Kind_: sandboxmsb.VolumeKindDir},
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-bbb", Kind_: sandboxmsb.VolumeKindDir},
	}
	cmd, ui := setupCommandFixtures(t, cmdVolume, cmdList, "--quiet")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"agents-sandbox-home-aaa", "agents-sandbox-home-bbb"} {
		if !containsNormalized(ui.PrintCalls, want) {
			t.Errorf("PrintCalls missing name %q; got: %v", want, ui.PrintCalls)
		}
	}
	if containsNormalized(ui.OutCalls, "NAME KIND SIZE CREATED") {
		t.Errorf("column header should be absent in quiet mode; got: %v", ui.OutCalls)
	}
}

func TestListVolumesFormatJSON(t *testing.T) {
	capacity := uint64(1024 * 1024 * 1024)
	mock := &msbtest.MockMsbClient{}
	mock.Volumes = []sandboxmsb.VolumeHandle{
		&msbtest.MockVolumeHandle{
			Name_:          "agents-sandbox-home-proj",
			Kind_:          sandboxmsb.VolumeKindDisk,
			CapacityBytes_: &capacity,
			CreatedAt_:     time.Date(2026, 8, 17, 10, 0, 0, 0, time.UTC),
		},
	}
	cmd, ui := setupCommandFixtures(t, cmdVolume, cmdList, "--format", "json")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(ui.OutCalls, "\n")
	var got []struct {
		Name      string `json:"name"`
		Kind      string `json:"kind"`
		Size      string `json:"size"`
		CreatedAt string `json:"created"`
	}
	if err := json.Unmarshal([]byte(joined), &got); err != nil {
		t.Fatalf("json.Unmarshal: %v; output: %q", err, joined)
	}
	if len(got) != 1 {
		t.Fatalf("expected 1 volume in JSON, got %d: %q", len(got), joined)
	}
	if got[0].Name != "agents-sandbox-home-proj" || got[0].Kind != "disk" ||
		got[0].Size != "1 GiB" || got[0].CreatedAt != "2026-08-17 10:00:00" {
		t.Errorf("unexpected JSON fields: %+v", got[0])
	}
}

func TestListVolumesFormatJSONEmpty(t *testing.T) {
	mock := &msbtest.MockMsbClient{}
	cmd, ui := setupCommandFixtures(t, cmdVolume, cmdList, "--format", "json")
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.TrimSpace(strings.Join(ui.OutCalls, "\n"))
	if joined != "[]" {
		t.Errorf("empty volume list JSON = %q, want %q", joined, "[]")
	}
}

func TestListVolumesEnvQuiet(t *testing.T) {
	t.Setenv("AGENTS_SANDBOX_QUIET", "true")
	mock := &msbtest.MockMsbClient{}
	mock.Volumes = []sandboxmsb.VolumeHandle{
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-aaa", Kind_: sandboxmsb.VolumeKindDir},
		&msbtest.MockVolumeHandle{Name_: "agents-sandbox-home-bbb", Kind_: sandboxmsb.VolumeKindDir},
	}
	cmd, ui := setupCommandFixtures(t, cmdVolume, cmdList)
	msbtest.WithMsbMock(t, mock)
	if err := cmd.Execute(); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, want := range []string{"agents-sandbox-home-aaa", "agents-sandbox-home-bbb"} {
		if !containsNormalized(ui.PrintCalls, want) {
			t.Errorf("PrintCalls missing name %q; got: %v", want, ui.PrintCalls)
		}
	}
	if len(ui.OutCalls) != 0 {
		t.Errorf("env quiet volume list should not write table output, got: %v", ui.OutCalls)
	}
}

func TestListVolumesFormatUnknown(t *testing.T) {
	runListCmdTest(t, []string{cmdVolume, cmdList, "--format", "yaml"},
		func(_ *msbtest.MockMsbClient) {}, nil, nil, true, "unsupported format")
}

func int64PtrCLI(n int64) *int64 { return new(n) }

// TestParseLabelFlagsRejectsEmptyKey pins that a label without a key is
// rejected rather than stored under the empty string.
func TestParseLabelFlagsRejectsEmptyKey(t *testing.T) {
	if _, err := parseLabelFlags([]string{"=value"}); err == nil {
		t.Error("expected an error for an empty label key")
	}
	labels, err := parseLabelFlags([]string{"k=v"})
	if err != nil || labels["k"] != "v" {
		t.Errorf("parseLabelFlags(k=v) = %v, %v; want map[k:v]", labels, err)
	}
}

// TestBuildSandboxCmdHasListAndRun pins that the sandbox group still registers
// the list and run subcommands.
func TestBuildSandboxCmdHasListAndRun(t *testing.T) {
	cmd := buildSandboxCmd(&termiotest.Mock{})
	names := map[string]bool{}
	for _, sub := range cmd.Commands() {
		names[sub.Name()] = true
	}
	if !names[cmdList] || !names[cmdRun] {
		t.Errorf("sandbox subcommands = %v, want %q and %q", names, cmdList, cmdRun)
	}
}

// TestBuildListLimitDefault pins the --limit default of 0.
func TestBuildListLimitDefault(t *testing.T) {
	cmd := buildListCmd(&termiotest.Mock{})
	if got := cmd.Flags().Lookup(flagLimit).DefValue; got != "0" {
		t.Errorf("--%s default = %q, want %q", flagLimit, got, "0")
	}
}
