package runtime

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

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
