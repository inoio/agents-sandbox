package vm

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/sandbox/state"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// TestRecordImageProvenanceWarnsOnUnreadableState pins that a project state
// that cannot be read is a warning and nothing is recorded.
func TestRecordImageProvenanceWarnsOnUnreadableState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	// Make the state file resolve to a directory so os.ReadFile fails with a
	// non-not-exist error, forcing ReadState to return an error.
	if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
		t.Fatal(err)
	}
	fs := msbtest.NewTestFS(map[string][]byte{
		"/etc/agents-sandbox/agent-source": []byte("tool\n"),
	})
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{FSValue_: fs}
	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "", ui)
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "read state for transaction") {
		t.Errorf("expected a warning about the unreadable project state, got %v", ui.WarnCalls)
	}
}

// TestRecordImageProvenanceWarnsWhenStateCannotBeWritten pins that a project
// state that cannot be written is a warning, not a setup failure.
func TestRecordImageProvenanceWarnsWhenStateCannotBeWritten(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	// Persist an initial state first so the subsequent ReadState call succeeds,
	// then deny the write through the seam so it fails while loading still works:
	// chmod 0555 no longer denies once the suite runs as uid 0.
	if err := seedHomeState(k, state.NewHomeState("vol", "digest")); err != nil {
		t.Fatal(err)
	}
	restore := state.OverrideStateWriteForTest(func(string, []byte) error {
		return &os.PathError{Op: "write", Path: state.KeyDir(k), Err: os.ErrPermission}
	})
	t.Cleanup(restore)

	fs := msbtest.NewTestFS(map[string][]byte{
		"/etc/agents-sandbox/agent-source": []byte("user\n"),
	})
	ui := &termiotest.Mock{}
	sb := &msbtest.MockSandbox{FSValue_: fs}
	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "", ui)
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "could not persist project state") {
		t.Errorf("expected a warning about the failed persist, got %v", ui.WarnCalls)
	}
}

// TestRecordImageProvenancePreservesUnrelatedFields pins that recording the
// image's provenance changes only the agent and docker sources: every other
// field of the existing project state survives.
func TestRecordImageProvenancePreservesUnrelatedFields(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seed := state.HomeState{
		HomeVolume:      "vol",
		ImageDigest:     "d",
		AgentVersion:    "1.0.0",
		AgentSource:     state.AgentSourceTool,
		DockerSource:    state.AgentSourceTool,
		OfferedVersions: []string{"1.1.0"},
		EnvState:        state.EnvState{Hash: "e"},
		SecretState:     state.SecretState{Hash: "s"},
		NetworkState:    state.NetworkState{Hash: "n"},
		MountState:      state.MountState{Hash: "m"},
	}
	if err := seedHomeState(k, seed); err != nil {
		t.Fatalf("seed home state: %v", err)
	}
	sb := &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(map[string][]byte{
		agentSourcePath:  []byte(state.AgentSourceUser + "\n"),
		dockerSourcePath: []byte(state.AgentSourceUser + "\n"),
	})}

	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "", &termiotest.Mock{})

	got, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	want := seed
	want.AgentSource = state.AgentSourceUser
	want.DockerSource = state.AgentSourceUser
	if diff := cmp.Diff(want, *got); diff != "" {
		t.Errorf("provenance changed unrelated fields:\n got %+v\nwant %+v (-want +got):\n%s", *got, want, diff)
	}
}

// TestRecordImageProvenanceDetectsToolAgentVersion pins that a tool-installed
// agent's version is detected and recorded with both sources.
func TestRecordImageProvenanceDetectsToolAgentVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	fs := msbtest.NewTestFS(map[string][]byte{
		"/etc/agents-sandbox/agent-source":  []byte("tool\n"),
		"/etc/agents-sandbox/docker-source": []byte("user\n"),
	})
	sb := &msbtest.MockSandbox{
		FSValue_: fs,
		ShellOut: map[string]msb.ShellResult{
			"opencode2 --version": msbtest.NewTestResult(true, 0, "0.5.0\n", "", nil),
		},
	}
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.NewHomeState("vol", "digest")); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "newer-digest", &termiotest.Mock{})

	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentSource != state.AgentSourceTool || hs.DockerSource != state.AgentSourceUser ||
		hs.AgentVersion != "0.5.0" {
		t.Fatalf("provenance = %+v", hs)
	}
}

// TestRecordImageProvenanceSkipsVersionDetectionForUnchangedImage pins that a
// boot of the same image reuses the recorded agent version instead of running
// the profile's version command: the installed version cannot change without
// the image digest changing.
func TestRecordImageProvenanceSkipsVersionDetectionForUnchangedImage(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	seed := state.NewHomeState("vol", "image-digest")
	seed.AgentVersion = "1.0.0"
	if err := seedHomeState(k, seed); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	fs := msbtest.NewTestFS(map[string][]byte{
		agentSourcePath:  []byte("tool\n"),
		dockerSourcePath: []byte("user\n"),
	})
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		FSValue_:   fs,
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			"opencode2 --version": msbtest.NewTestResult(true, 0, "9.9.9\n", "", nil),
		},
	}

	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "image-digest", &termiotest.Mock{})

	if len(shellCalls) != 0 {
		t.Errorf("shell calls = %v, want no version command for an unchanged image", shellCalls)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "1.0.0" {
		t.Errorf("AgentVersion = %q, want the recorded 1.0.0", hs.AgentVersion)
	}
	if hs.AgentSource != state.AgentSourceTool || hs.DockerSource != state.AgentSourceUser {
		t.Errorf("provenance sources = %q/%q, want tool/user", hs.AgentSource, hs.DockerSource)
	}
}

// TestRecordImageProvenanceDetectsVersionWhenOnlyDigestMatches pins that an
// unchanged image with no recorded version (a first boot or a failed earlier
// detection) still runs the version command.
func TestRecordImageProvenanceDetectsVersionWhenOnlyDigestMatches(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.NewHomeState("vol", "image-digest")); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	fs := msbtest.NewTestFS(map[string][]byte{
		agentSourcePath: []byte("tool\n"),
	})
	sb := &msbtest.MockSandbox{
		FSValue_: fs,
		ShellOut: map[string]msb.ShellResult{
			"opencode2 --version": msbtest.NewTestResult(true, 0, "0.5.0\n", "", nil),
		},
	}

	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "image-digest", &termiotest.Mock{})

	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentVersion != "0.5.0" {
		t.Errorf("AgentVersion = %q, want the detected 0.5.0", hs.AgentVersion)
	}
}

// TestRecordImageProvenanceSkipsMissingState pins that a first boot with no
// prior state.yaml writes nothing: the provenance write must not create a
// document with home_volume: "" (#430).
func TestRecordImageProvenanceSkipsMissingState(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "freshproj", Agent: "opencode2"}
	fs := msbtest.NewTestFS(map[string][]byte{
		agentSourcePath:  []byte(state.AgentSourceUser + "\n"),
		dockerSourcePath: []byte(state.AgentSourceUser + "\n"),
	})
	sb := &msbtest.MockSandbox{FSValue_: fs}

	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "", &termiotest.Mock{})

	if _, err := state.ReadState(k); !errors.Is(err, state.ErrStateNotFound) {
		t.Fatalf("ReadState error = %v, want ErrStateNotFound (no state created)", err)
	}
	if _, err := os.Stat(filepath.Join(state.KeyDir(k), "state.yaml")); !os.IsNotExist(err) {
		t.Errorf("state.yaml exists after provenance recording with no prior state: err = %v", err)
	}
}

// TestAgentVersionNeedsDetection pins when a boot runs the agent's version
// command: only an unchanged image with a recorded version is reused, and the
// reuse is a read-only check that reports itself at verbose level.
func TestAgentVersionNeedsDetection(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	cases := []struct {
		name        string
		digest      string
		seed        *state.HomeState
		unreadable  bool
		want        bool
		wantVerbose bool
	}{
		{
			name:   "empty digest forces detection even when the recorded digest is empty",
			digest: "",
			seed:   &state.HomeState{AgentVersion: "1.0.0"},
			want:   true,
		},
		{
			name:        "unchanged image reuses the recorded version",
			digest:      "image-digest",
			seed:        &state.HomeState{ImageDigest: "image-digest", AgentVersion: "1.0.0"},
			want:        false,
			wantVerbose: true,
		},
		{
			name:   "changed image with a recorded version detects",
			digest: "new-digest",
			seed:   &state.HomeState{ImageDigest: "old-digest", AgentVersion: "1.0.0"},
			want:   true,
		},
		{
			name:   "unchanged image without a version detects",
			digest: "image-digest",
			seed:   &state.HomeState{ImageDigest: "image-digest"},
			want:   true,
		},
		{
			name:   "missing state detects",
			digest: "image-digest",
			want:   true,
		},
		{
			name:       "unreadable state detects",
			digest:     "image-digest",
			unreadable: true,
			want:       true,
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			k := state.Key{Slug: fmt.Sprintf("proj-%d", i), Agent: "opencode2"}
			if tc.seed != nil {
				if err := seedHomeState(k, *tc.seed); err != nil {
					t.Fatalf("seedHomeState: %v", err)
				}
			}
			if tc.unreadable {
				// A directory at the state path makes ReadState fail with a
				// non-not-exist error.
				if err := os.MkdirAll(filepath.Join(state.KeyDir(k), "state.yaml"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			writes := 0
			restore := state.OverrideStateWriteForTest(func(string, []byte) error {
				writes++
				return nil
			})
			defer restore()

			ui := &termiotest.Mock{}
			if got := agentVersionNeedsDetection(k, tc.digest, ui); got != tc.want {
				t.Errorf("agentVersionNeedsDetection = %v, want %v", got, tc.want)
			}
			if writes != 0 {
				t.Errorf("agentVersionNeedsDetection wrote state %d times, want a read-only check", writes)
			}
			verbose := strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "reusing recorded agent version")
			if verbose != tc.wantVerbose {
				t.Errorf("verbose reuse note = %v, want %v (calls %v)", verbose, tc.wantVerbose, ui.VerboseCalls)
			}
		})
	}
}

// TestRecordImageProvenanceSkipsVersionForUserAgent pins that a user-provided
// agent's version is not recorded: the tool does not own it.
func TestRecordImageProvenanceSkipsVersionForUserAgent(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	fs := msbtest.NewTestFS(map[string][]byte{
		"/etc/agents-sandbox/agent-source": []byte("user\n"),
	})
	var shellCalls []string
	sb := &msbtest.MockSandbox{
		FSValue_:   fs,
		ShellCalls: &shellCalls,
		ShellOut: map[string]msb.ShellResult{
			"opencode2 --version": msbtest.NewTestResult(true, 0, "0.5.0\n", "", nil),
		},
	}
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.NewHomeState("vol", "digest")); err != nil {
		t.Fatalf("seedHomeState: %v", err)
	}
	recordImageProvenance(context.Background(), k, opencodeResolved(t), sb, "", &termiotest.Mock{})

	if len(shellCalls) != 0 {
		t.Errorf("shell calls = %v, want no version command for a user-provided agent", shellCalls)
	}
	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentSource != state.AgentSourceUser {
		t.Errorf("AgentSource = %q, want user", hs.AgentSource)
	}
	if hs.AgentVersion != "" {
		t.Errorf("AgentVersion = %q, want empty for a user-provided agent", hs.AgentVersion)
	}
}

// TestRecordImageProvenanceReadErrorLeavesStateUntouched pins the pre-provenance
// skip: when the agent-source read fails the function must return before writing
// anything (so an existing provenance survives) and log the skip.
func TestRecordImageProvenanceReadErrorLeavesStateUntouched(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	k := state.Key{Slug: "proj", Agent: "opencode2"}
	if err := seedHomeState(k, state.HomeState{AgentSource: state.AgentSourceUser}); err != nil {
		t.Fatal(err)
	}
	fs := msbtest.NewTestFS(nil) // every ReadString fails: no provenance files
	ui := termiotest.NewTestMock(t)
	recordImageProvenance(context.Background(), k, opencodeResolved(t), &msbtest.MockSandbox{FSValue_: fs}, "", &ui)

	hs, err := state.ReadState(k)
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if hs.AgentSource != state.AgentSourceUser {
		t.Errorf("AgentSource = %q, want the pre-existing %q (a read failure must not rewrite state)",
			hs.AgentSource, state.AgentSourceUser)
	}
	if !strings.Contains(strings.Join(ui.VerboseCalls, "\n"), "no agent-source file in image") {
		t.Errorf("expected the pre-provenance verbose note, got %v", ui.VerboseCalls)
	}
}

// TestDetectToolAgentVersion pins that only an agent that reports its version
// has one detected, and that a version command that fails or prints no version
// is a warning with no version.
func TestDetectToolAgentVersion(t *testing.T) {
	cases := []struct {
		name     string
		agent    agent.Resolved
		sb       *msbtest.MockSandbox
		wantWarn string
	}{
		{name: "agent without a version command", agent: agent.Resolve(&fakeAgent{}), sb: &msbtest.MockSandbox{}},
		{
			name:     "version command fails",
			agent:    opencodeResolved(t),
			sb:       &msbtest.MockSandbox{ShellErr: errors.New("shell failed")},
			wantWarn: "could not detect agent version",
		},
		{
			name:  "unparsable version output",
			agent: opencodeResolved(t),
			sb: &msbtest.MockSandbox{ShellOut: map[string]msb.ShellResult{
				"opencode2 --version": msbtest.NewTestResult(true, 0, "not a version string", "", nil),
			}},
			wantWarn: "could not parse agent version",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ui := &termiotest.Mock{}
			version, ok := detectToolAgentVersion(context.Background(), tc.agent, tc.sb, ui)
			if ok || version != "" {
				t.Errorf("detectToolAgentVersion = (%q, %v), want no version", version, ok)
			}
			warnings := strings.Join(ui.WarnCalls, "\n")
			if (tc.wantWarn == "") != (warnings == "") || !strings.Contains(warnings, tc.wantWarn) {
				t.Errorf("warnings = %v, want %q", ui.WarnCalls, tc.wantWarn)
			}
		})
	}
}
