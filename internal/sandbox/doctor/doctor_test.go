package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moby/moby/client"

	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker"
	"github.com/inoio/agents-sandbox/internal/sandbox/docker/dockertest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/runtime"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// errMockedEnsureInstalledDoctor is the cause mockEnsureInstalled returns when
// asked to raise, so the tests can assert the cause survives wrapping through
// errors.Is.
var errMockedEnsureInstalledDoctor = errors.New("mocked error")

// mockEnsureInstalled installs a succeeding or failing msb ensure-installed seam
// for the duration of the test. doctor's own tests cannot import doctortest
// (that would close the doctor -> doctortest -> doctor cycle), so they drive the
// same exported setter doctortest drives.
func mockEnsureInstalled(t *testing.T, raise bool) {
	t.Helper()
	previous := SetEnsureInstalled(func(context.Context) error {
		if raise {
			return errMockedEnsureInstalledDoctor
		}
		return nil
	})
	t.Cleanup(func() { SetEnsureInstalled(previous) })
}

// mockCheckDocker installs a succeeding or failing Docker check seam for the
// duration of the test, for the same cycle reason as mockEnsureInstalled.
func mockCheckDocker(t *testing.T, success bool) {
	t.Helper()
	previous := SetCheckDocker(func(context.Context, docker.Client) error {
		if success {
			return nil
		}
		return errors.New("mocked docker not available")
	})
	t.Cleanup(func() { SetCheckDocker(previous) })
}

func TestCheckMsbEnsureInstalledErrorSurfacesErrorWithoutInstallHint(t *testing.T) {
	mockEnsureInstalled(t, true)

	_, err := checkMsb(context.Background())
	if err == nil {
		t.Fatal("expected checkMsb to return an error when ensureInstalled fails")
	}
	if !strings.Contains(err.Error(), "msb runtime setup failed") {
		t.Errorf("expected error to mention 'msb runtime setup failed', got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "mock") {
		t.Errorf("expected error to contain the underlying error, got %q", err.Error())
	}
	if !errors.Is(err, errMockedEnsureInstalledDoctor) {
		t.Errorf("expected error to preserve the ensureInstalled cause for errors.Is, got %v", err)
	}
	if strings.Contains(err.Error(), "Install microsandbox") ||
		strings.Contains(err.Error(), "github.com/microsandbox") {
		t.Errorf("expected no 'install msb' instruction, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "troubleshooting.html#microsandbox-runtime") {
		t.Errorf("expected the msb failure to link its troubleshooting section, got %q", err.Error())
	}
}

func TestCheckMsbReportsPrivateHomeBinPathWithoutPathHints(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mockEnsureInstalled(t, false)
	t.Setenv("PATH", "/nonexistent")
	t.Setenv("SHELL", "/bin/zsh")

	warnings, err := checkMsb(context.Background())
	if err != nil {
		t.Fatalf("checkMsb() error = %v", err)
	}
	home := runtime.PrivateHome()
	binDir := filepath.Join(home, "bin")
	outStr := strings.Join(warnings, " ")
	if !strings.Contains(outStr, binDir) {
		t.Errorf("expected the private-home bin path %q, got %q", binDir, outStr)
	}
	for _, hint := range []string{"PATH", "shellRc", "zshrc", "rc file", "ln -s", "symlink"} {
		if strings.Contains(outStr, hint) {
			t.Errorf("expected no %q hint, got %q", hint, outStr)
		}
	}
}

func TestCheckMsbIgnoresMsbHomeAndMsbPathEnv(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mockEnsureInstalled(t, false)

	legacyHome := filepath.Join(t.TempDir(), "legacy-home")
	t.Setenv("MSB_HOME", legacyHome)
	t.Setenv("MSB_PATH", filepath.Join(legacyHome, "bin", "msb"))
	t.Setenv("PATH", "/nonexistent")

	warnings, err := checkMsb(context.Background())
	if err != nil {
		t.Fatalf("checkMsb() error = %v", err)
	}
	home := runtime.PrivateHome()
	outStr := strings.Join(warnings, " ")
	if !strings.Contains(outStr, filepath.Join(home, "bin")) {
		t.Errorf("expected the private-home bin path, got %q", outStr)
	}
	if strings.Contains(outStr, legacyHome) {
		t.Errorf("expected MSB_HOME/MSB_PATH to be ignored, got %q", outStr)
	}
}

func TestCheckMsbReportsTheShortRuntimeHomeWhenTheDefaultIsTooLongForSockets(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	mockEnsureInstalled(t, false)
	longHome := "/" + strings.Repeat("h", 40)
	t.Setenv("HOME", longHome)
	t.Setenv("XDG_DATA_HOME", "")

	warnings, err := checkMsb(context.Background())
	if err != nil {
		t.Fatalf("checkMsb() error = %v", err)
	}
	want := filepath.Join(longHome, ".asb", "msb", "bin")
	if joined := strings.Join(warnings, " "); !strings.Contains(joined, want) {
		t.Errorf("checkMsb() = %q, want it to name the short runtime home %q", joined, want)
	}
}

// TestCheckMsbReportsImageCacheMarker covers the msb check's image-cache line:
// the marker lives under the private microsandbox home and records the runtime
// version that last refreshed the cache, so a marker equal to the pinned runtime
// reads as current and anything else reads as stale.
func TestCheckMsbReportsImageCacheMarker(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mockEnsureInstalled(t, false)

	markerPath := runtime.ImageCacheMarkerPath()
	pinned := msb.PinnedRuntimeVersion()
	if pinned == "" {
		t.Fatal("expected a non-empty pinned msb runtime version")
	}

	writeMarker := func(t *testing.T, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(markerPath), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(markerPath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("marker matches the pinned runtime", func(t *testing.T) {
		writeMarker(t, pinned+"\n")

		warnings, err := checkMsb(context.Background())
		if err != nil {
			t.Fatalf("checkMsb() error = %v", err)
		}
		joined := strings.Join(warnings, " ")
		if !strings.Contains(joined, "image cache current for msb "+pinned) {
			t.Errorf("expected a current-cache line for %q, got %q", pinned, joined)
		}
	})

	t.Run("marker absent", func(t *testing.T) {
		if err := os.Remove(markerPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}

		warnings, err := checkMsb(context.Background())
		if err != nil {
			t.Fatalf("checkMsb() error = %v", err)
		}
		joined := strings.Join(warnings, " ")
		if !strings.Contains(
			joined,
			"image cache written by msb unknown; it will refresh on the next sandbox-creating run",
		) {
			t.Errorf("expected an unknown-cache line, got %q", joined)
		}
	})

	t.Run("marker names another runtime", func(t *testing.T) {
		writeMarker(t, "0.0.0-stale\n")

		warnings, err := checkMsb(context.Background())
		if err != nil {
			t.Fatalf("checkMsb() error = %v", err)
		}
		joined := strings.Join(warnings, " ")
		if !strings.Contains(
			joined,
			"image cache written by msb 0.0.0-stale; it will refresh on the next sandbox-creating run",
		) {
			t.Errorf("expected a stale-cache line naming the recorded version, got %q", joined)
		}
	})
}

func mockedCollectChecks(t *testing.T, warnings []string, errs []error) {
	orig := collectChecksFunc
	collectChecksFunc = collectChecksMockFunc(warnings, errs)
	t.Cleanup(func() { collectChecksFunc = orig })
}

func collectChecksMockFunc(warnings []string, errs []error) func(context.Context, docker.Client) checkResults {
	return func(context.Context, docker.Client) checkResults { return checkResults{infos: warnings, errs: errs} }
}

func TestCheckAllAggregatesAllFailures(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	mockedCollectChecks(t, nil, []error{
		errors.New("docker broken"),
		errors.New("git broken"),
	})

	if realCheckAll(context.Background(), docker.Get(), &testUI) {
		t.Fatal("expected CheckAll to return false when checks fail")
	}

	got := make([]string, 0, len(testUI.ErrorCalls))
	for _, e := range testUI.ErrorCalls {
		got = append(got, e.Msg)
	}
	if !slices.Contains(got, "docker broken") || !slices.Contains(got, "git broken") {
		t.Errorf("expected every failure rendered, got %q", got)
	}
}

func TestCheckAllRendersWarningsWhenAllPass(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	mockedCollectChecks(t, []string{"msb not in PATH"}, nil)

	if !realCheckAll(context.Background(), docker.Get(), &testUI) {
		t.Fatal("expected CheckAll to return true when there are no fatal failures")
	}
	if !slices.Contains(testUI.InfoCalls, "msb not in PATH") {
		t.Errorf("expected warning rendered, got %q", testUI.WarnCalls)
	}
}

func TestRealCheckDockerPingUnreachable(t *testing.T) {
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		PingFn: func(context.Context, client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, errors.New("boom")
		},
	})

	err := realCheckDocker(context.Background(), docker.Get())
	if err == nil {
		t.Fatal("expected realCheckDocker to fail when the daemon is unreachable")
	}
	if !strings.Contains(err.Error(), "container engine (Docker API) unreachable") {
		t.Errorf("expected error to name the container engine API, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected error to wrap the underlying ping failure, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "docker info") {
		t.Errorf("expected a copy-pasteable verification command, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "troubleshooting.html#container-engine-not-running") {
		t.Errorf("expected the engine failure to link its troubleshooting section, got %q", err.Error())
	}
}

func TestRealCheckDockerPingOK(t *testing.T) {
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{})

	if err := realCheckDocker(context.Background(), docker.Get()); err != nil {
		t.Errorf("expected realCheckDocker to succeed when the ping succeeds, got %v", err)
	}
}

func TestCollectChecksAggregatesFailures(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mockCheckDocker(t, false)
	mockEnsureInstalled(t, false)
	t.Setenv("PATH", "/nonexistent")

	results := collectChecks(context.Background(), docker.Get())
	if len(results.errs) == 0 {
		t.Fatal("expected collectChecks to collect the docker failure")
	}
	joined := strings.Join(errStrings(results.errs), " ")
	if !strings.Contains(joined, "docker not available") {
		t.Errorf("expected a docker failure, got %q", joined)
	}
	if strings.Contains(joined, "binary missing") {
		t.Errorf("expected no msb binary failure, got %q", joined)
	}
	if len(results.infos) == 0 {
		t.Fatal("expected an informational msb message even when the binary is missing")
	}
}

func TestCollectChecksMsbInfoNamesPrivateHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mockCheckDocker(t, true)
	mockEnsureInstalled(t, false)
	t.Setenv("PATH", "/nonexistent")

	results := collectChecks(context.Background(), docker.Get())
	for _, err := range results.errs {
		if strings.Contains(err.Error(), "binary missing") || strings.Contains(err.Error(), "msb") {
			t.Fatalf("expected no msb error, got %v", err)
		}
		if strings.Contains(err.Error(), "mocked docker") {
			t.Fatalf("expected the successful docker mock to report no docker failure, got %v", err)
		}
	}
	home := runtime.PrivateHome()
	joined := strings.Join(results.infos, " ")
	if !strings.Contains(joined, filepath.Join(home, "bin")) {
		t.Errorf("expected the private-home bin path, got %q", joined)
	}
	if strings.Contains(joined, "PATH") {
		t.Errorf("expected no PATH hint, got %q", joined)
	}
}

// TestCollectChecksCollectsMsbError covers collectChecks appending the msb check
// failure when the private runtime cannot be ensured.
func TestCollectChecksCollectsMsbError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	mockCheckDocker(t, true)
	mockEnsureInstalled(t, true)

	results := collectChecks(context.Background(), docker.Get())
	joined := strings.Join(errStrings(results.errs), " ")
	if !strings.Contains(joined, "msb runtime setup failed") {
		t.Errorf("expected an msb setup failure, got %q", joined)
	}
}

func errStrings(errs []error) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Error())
	}
	return out
}

func TestCheckPlatform(t *testing.T) {
	_, err := os.Stat("/dev/kvm") //testenv:allow probes the host device the platform check reads
	switch {
	case err == nil:
		if err := checkPlatform(); err != nil {
			t.Errorf("expected checkPlatform to pass with /dev/kvm present, got %v", err)
		}
	case os.IsNotExist(err):
		if err := checkPlatform(); err == nil {
			t.Error("expected checkPlatform to fail without /dev/kvm")
		}
	default:
		t.Skipf("cannot stat /dev/kvm: %v", err)
	}
}

func TestCheckAllDelegates(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	mockedCollectChecks(t, nil, []error{errors.New("broken")})

	orig := checkAllFunc
	checkAllFunc = realCheckAll
	t.Cleanup(func() { checkAllFunc = orig })

	if CheckAll(context.Background(), docker.Get(), &testUI) {
		t.Fatal("expected CheckAll to return false when a check fails")
	}
}

// TestCheckAllReportsMsbRuntimeFailureWithDocsLink drives a failing msb runtime
// install through the exported CheckAll (not checkMsb directly) and asserts the
// failure is reported with its troubleshooting link while the other checks still
// run and report (#423).
func TestCheckAllReportsMsbRuntimeFailureWithDocsLink(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	dockertest.WithDockerMock(t, &dockertest.MockDockerClient{
		PingFn: func(context.Context, client.PingOptions) (client.PingResult, error) {
			return client.PingResult{}, errors.New("docker down")
		},
	})
	mockEnsureInstalled(t, true)

	origCheckAll := checkAllFunc
	checkAllFunc = realCheckAll
	t.Cleanup(func() { checkAllFunc = origCheckAll })
	origCheckDocker := checkDockerFunc
	checkDockerFunc = realCheckDocker
	t.Cleanup(func() { checkDockerFunc = origCheckDocker })

	testUI := termiotest.NewTestMock(t)
	if CheckAll(context.Background(), docker.Get(), &testUI) {
		t.Fatal("expected CheckAll to fail when the msb runtime cannot be ensured")
	}

	joined := strings.Builder{}
	for _, call := range testUI.ErrorCalls {
		joined.WriteString(call.Msg)
		joined.WriteByte('\n')
	}
	joinedMessages := joined.String()
	if !strings.Contains(joinedMessages, "msb runtime setup failed") {
		t.Errorf("expected the msb runtime failure reported, got %q", joinedMessages)
	}
	if !strings.Contains(joinedMessages, "troubleshooting.html#microsandbox-runtime") {
		t.Errorf("expected the msb runtime failure to link troubleshooting, got %q", joinedMessages)
	}
	if !strings.Contains(joinedMessages, "container engine (Docker API) unreachable") {
		t.Errorf("expected the engine check still reported alongside the runtime failure, got %q", joinedMessages)
	}
}
