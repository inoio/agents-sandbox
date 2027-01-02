package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestPrivateHomeUsesDataDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	got := PrivateHome()
	want := filepath.Join(configpaths.Get().UserDataDir(), "msb")
	if got != want || filepath.Base(got) != "msb" {
		t.Errorf("PrivateHome() = %q, want %q", got, want)
	}
}

func TestApplyHomeSetsMSBHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "MSB_HOME")
	home, err := ApplyHome()
	if err != nil {
		t.Fatal(err)
	}
	//testenv:allow asserts the MSB_HOME the runtime ApplyHome step exported
	got := os.Getenv("MSB_HOME")
	if got != home {
		t.Errorf("MSB_HOME = %q, want %q", got, home)
	}
}

func TestApplyHomeDropsTheUsersRuntimePathOverrides(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	for _, name := range runtimePathOverrides {
		t.Setenv(name, filepath.Join(t.TempDir(), "other-runtime"))
	}

	if _, err := ApplyHome(); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"MSB_PATH", "MSB_LIBKRUNFW_PATH"} {
		//testenv:allow asserts the runtime overrides the ApplyHome step removed
		if value, set := os.LookupEnv(name); set {
			t.Errorf("%s = %q after ApplyHome, want it unset so the SDK uses the private runtime", name, value)
		}
	}
}

func TestApplyHomeDefaultsSecretStoreToFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "MSB_SECRET_STORE")

	if _, err := ApplyHome(); err != nil {
		t.Fatal(err)
	}

	//testenv:allow asserts the secret store backend the ApplyHome step exported
	if got := os.Getenv("MSB_SECRET_STORE"); got != defaultSecretStore {
		t.Errorf("MSB_SECRET_STORE = %q, want %q", got, defaultSecretStore)
	}
}

func TestApplyHomeKeepsAnExplicitSecretStore(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	t.Setenv("MSB_SECRET_STORE", "keyring")

	if _, err := ApplyHome(); err != nil {
		t.Fatal(err)
	}

	//testenv:allow asserts the ApplyHome step left the caller's backend in place
	if got := os.Getenv("MSB_SECRET_STORE"); got != "keyring" {
		t.Errorf("MSB_SECRET_STORE = %q, want the explicit %q", got, "keyring")
	}
}

func TestApplyHomeWrapsSecretStoreSetenvError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "MSB_HOME")
	testutil.UnsetEnv(t, "MSB_SECRET_STORE")
	wantErr := errors.New("setenv boom")
	orig := setenv
	setenv = func(name, value string) error {
		if name == secretStoreEnv {
			return wantErr
		}
		return orig(name, value)
	}
	t.Cleanup(func() { setenv = orig })

	if _, err := ApplyHome(); !errors.Is(err, wantErr) {
		t.Fatalf("ApplyHome() error = %v, want %v", err, wantErr)
	}
}

func TestApplyHomeWrapsUnsetenvError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	testutil.UnsetEnv(t, "MSB_HOME")
	wantErr := errors.New("unsetenv boom")
	orig := unsetenv
	unsetenv = func(string) error { return wantErr }
	t.Cleanup(func() { unsetenv = orig })

	if _, err := ApplyHome(); !errors.Is(err, wantErr) {
		t.Fatalf("ApplyHome() error = %v, want %v", err, wantErr)
	}
}

func TestApplyHomeWrapsSetenvError(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	wantErr := errors.New("setenv boom")
	orig := setenv
	setenv = func(string, string) error { return wantErr }
	t.Cleanup(func() { setenv = orig })

	if _, err := ApplyHome(); !errors.Is(err, wantErr) {
		t.Fatalf("ApplyHome() error = %v, want %v", err, wantErr)
	}
}

func TestLegacyHomeUsesUserHome(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	home, err := configpaths.Get().UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	got, err := LegacyHome()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(home, ".microsandbox"); got != want {
		t.Errorf("LegacyHome() = %q, want %q", got, want)
	}
}

func TestLegacyHomePropagatesHomeError(t *testing.T) {
	configpathstest.WithMockConfigPathsHomeError(t, errors.New("home unavailable"))

	if _, err := LegacyHome(); err == nil {
		t.Fatal("LegacyHome() error = nil, want home resolution error")
	}
}

func TestImageCacheMarkerPathSharesStateDir(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if got, want := ImageCacheStateDir(), runtimeLockDir(); got != want {
		t.Errorf("ImageCacheStateDir() = %q, want runtimeLockDir() %q", got, want)
	}
	if got, want := ImageCacheMarkerPath(), filepath.Join(ImageCacheStateDir(), "image-cache.version"); got != want {
		t.Errorf("ImageCacheMarkerPath() = %q, want %q", got, want)
	}
}

func TestImageCacheVersion(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)

	if version, ok := ImageCacheVersion(); ok || version != "" {
		t.Errorf("ImageCacheVersion() = (%q, %v), want (\"\", false) without a marker", version, ok)
	}

	if err := os.MkdirAll(ImageCacheStateDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ImageCacheMarkerPath(), []byte("  0.8.3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if version, ok := ImageCacheVersion(); !ok || version != "0.8.3" {
		t.Errorf("ImageCacheVersion() = (%q, %v), want (0.8.3, true) trimmed", version, ok)
	}
}

func TestPrivateHomeUsesTheShortHomeWhenTheDefaultIsTooLongForSockets(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	longHome := "/" + strings.Repeat("h", 40)
	t.Setenv("HOME", longHome)
	t.Setenv("XDG_DATA_HOME", "")

	got := PrivateHome()
	want := filepath.Join(longHome, ".asb", "msb")
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("PrivateHome() mismatch (-want +got):\n%s", diff)
	}
}

func TestApplyHomePointsAtTheShortHomeWhenTheDefaultIsTooLongForSockets(t *testing.T) {
	configpathstest.WithRealConfigPaths(t)
	longHome := "/" + strings.Repeat("h", 40)
	t.Setenv("HOME", longHome)
	t.Setenv("XDG_DATA_HOME", "")
	testutil.UnsetEnv(t, "MSB_HOME")

	home, err := ApplyHome()
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(longHome, ".asb", "msb")
	if diff := cmp.Diff(want, home); diff != "" {
		t.Errorf("ApplyHome() mismatch (-want +got):\n%s", diff)
	}
	//testenv:allow asserts the MSB_HOME the runtime ApplyHome step exported
	if diff := cmp.Diff(want, os.Getenv("MSB_HOME")); diff != "" {
		t.Errorf("MSB_HOME mismatch (-want +got):\n%s", diff)
	}
}
