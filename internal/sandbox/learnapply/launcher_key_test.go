package learnapply

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/network"
	"github.com/inoio/agents-sandbox/internal/sandbox/secretbinding"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
	"github.com/inoio/agents-sandbox/internal/viperconfig"
)

// launcherKeyFlagName names the --provision-host-config flag a caller may
// report as set, so the flag-shadow test mirrors the real flag spelling.
const launcherKeyFlagName = "provision-host-config"

// TestWriteLauncherKeyWritesThePerSlugSetting pins the write itself: the key
// lands in the per-slug user config, shared by every clone of the remote, and
// a second write replaces the value while keeping the file's other keys.
func TestWriteLauncherKeyWritesThePerSlugSetting(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	require.NoError(
		t,
		WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug}),
	)

	value, owned := viperconfig.SettingValue(paths, testSlug, "provision-host-config")
	require.True(t, owned, "the written key should resolve from the per-slug file")
	require.Equal(t, false, value)

	require.NoError(
		t,
		WriteLauncherKey("provision-host-config", true, LauncherKeyOptions{Paths: paths, Slug: testSlug}),
	)
	value, _ = viperconfig.SettingValue(paths, testSlug, "provision-host-config")
	require.Equal(t, true, value, "the second write replaces the value")
}

// TestWriteLauncherKeyWritesLiteralOverrideForLiteralGroupKey pins that a
// single-key launcher write over a group's literal dotted key uses a literal
// dotted override, while a nested group key keeps a nested write.
func TestWriteLauncherKeyWritesLiteralOverrideForLiteralGroupKey(t *testing.T) {
	for _, tc := range []struct {
		name, groupConfig, wantPerSlug string
	}{
		{
			name:        "literal group key",
			groupConfig: "network.profile: public\n",
			wantPerSlug: "network.profile: none\n",
		},
		{
			name:        "nested group key",
			groupConfig: "network:\n  profile: public\n",
			wantPerSlug: "network:\n  profile: none\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupDir, paths := withGroupLauncherConfig(t)
			unsetKeyEnvironment(t, "network.profile")
			testutil.WriteFile(t, groupDir, "config.yaml", tc.groupConfig)

			require.NoError(t, WriteLauncherKey("network.profile", "none", LauncherKeyOptions{
				Paths: paths, Slug: testSlug,
			}))

			content := readFile(t, filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml"))
			require.Equal(t, tc.wantPerSlug, content)
			value, owned := viperconfig.SettingValue(paths, testSlug, "network.profile")
			require.True(t, owned)
			require.Equal(t, "none", value)
			resolver, err := viperconfig.NewResolver(nil, paths, testSlug)
			require.NoError(t, err)
			require.Equal(t, []network.Profile{network.ProfileNone}, resolver.Config().Network.Effective().Profiles)
		})
	}
}

// TestWriteLauncherKeyKeepsTheOtherKeys pins that the single-key write leaves
// the file's unrelated keys and its comments in place.
func TestWriteLauncherKeyKeepsTheOtherKeys(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := paths.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, dir, "config.yaml", "# a comment\nprovision-host-config: true\nagent: pi\n")

	require.NoError(
		t,
		WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug}),
	)

	content, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	require.NoError(t, err)
	require.Equal(t, "# a comment\nprovision-host-config: false\nagent: pi\n", string(content))
}

// TestWriteLauncherKeyRefusesTheFlagShadow pins that a flag that sets the key
// shadows the write: the config value would not take effect, so nothing is
// written.
func TestWriteLauncherKeyRefusesTheFlagShadow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{
		Paths:     paths,
		Slug:      testSlug,
		SetByFlag: func(key string) bool { return key == launcherKeyFlagName },
	})

	require.EqualError(
		t,
		err,
		"provision-host-config is set by the --provision-host-config flag; a written config value would not take effect",
	)
	perSlugSettingIsAbsent(t, paths)
}

// TestWriteLauncherKeyRefusesTheEnvShadow pins that an environment variable
// that sets the key shadows the write the same way a flag does.
func TestWriteLauncherKeyRefusesTheEnvShadow(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	t.Setenv("AGENTS_SANDBOX_PROVISION_HOST_CONFIG", "true")

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug})

	require.EqualError(t, err,
		"provision-host-config is set by the AGENTS_SANDBOX_PROVISION_HOST_CONFIG environment variable; "+
			"a written config value would not take effect")
	perSlugSettingIsAbsent(t, paths)
}

// TestWriteLauncherKeyRefusesTheProjectOwnedKey pins that a key the project
// layer owns refuses the per-slug write: it would not take effect. The
// deliberate channel for that layer is the trusted project write.
func TestWriteLauncherKeyRefusesTheProjectOwnedKey(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	t.Chdir(t.TempDir())
	testutil.WriteFile(t, paths.ProjectConfigDir(), "config.yaml", "provision-host-config: true\n")

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug})

	require.EqualError(t, err,
		"provision-host-config is set by the project config; a per-slug write would not take effect")
	perSlugSettingIsAbsent(t, paths)
}

// TestWriteLauncherKeyRefusesTheNonYAMLTarget pins that a per-slug config the
// launcher cannot edit format-preservingly refuses the whole write.
func TestWriteLauncherKeyRefusesTheNonYAMLTarget(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := paths.UserSlugConfigDir(testSlug)
	testutil.WriteFile(t, dir, "config.json", `{"agent":"pi"}`)

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug})

	require.ErrorContains(t, err, "non-YAML config file")
	require.ErrorContains(t, err, viperconfig.ErrUnsupportedConfigFormat.Error())
	require.NoFileExists(t, filepath.Join(dir, "config.yaml"))
}

// TestWriteLauncherKeyTakesThePerSlugLockAroundTheWrite pins that the write
// runs under the per-slug learn-apply lock, keyed on the slug and the lock
// name the cooperative writers share, and that the lock is released when the
// write returns.
func TestWriteLauncherKeyTakesThePerSlugLockAroundTheWrite(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	configPath := filepath.Join(paths.UserSlugConfigDir(testSlug), "config.yaml")
	var locked []string
	writtenWhileHeld := false
	restore := acquireApplyLock
	t.Cleanup(func() { acquireApplyLock = restore })
	acquireApplyLock = func(slug, name string, onWait func()) (func(), error) {
		locked = append(locked, slug+"/"+name)
		return func() { writtenWhileHeld = true }, nil
	}

	require.NoError(
		t,
		WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug}),
	)

	require.Equal(t, []string{testSlug + "/" + secretbinding.LockName}, locked)
	require.True(t, writtenWhileHeld, "the write ran under the lock")
	require.FileExists(t, configPath)
}

// TestWriteLauncherKeySaysWhyItWaits pins that a write that waits for the lock
// another launcher holds names the config it waits for.
func TestWriteLauncherKeySaysWhyItWaits(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	ui := &termiotest.Mock{}
	restore := acquireApplyLock
	t.Cleanup(func() { acquireApplyLock = restore })
	acquireApplyLock = func(_ string, _ string, onWait func()) (func(), error) {
		onWait()
		return func() {}, nil
	}

	require.NoError(
		t,
		WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{
			Paths: paths, Slug: testSlug, Logger: ui,
		}),
	)

	require.Equal(t, []string{secretbinding.LockWaitNotice(testSlug)}, ui.InfoCalls)
}

// TestWriteLauncherKeyKeepsTheLockReleasedOnARefusal pins that a refused write
// still releases the lock it took.
func TestWriteLauncherKeyKeepsTheLockReleasedOnARefusal(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	t.Chdir(t.TempDir())
	testutil.WriteFile(t, paths.ProjectConfigDir(), "config.yaml", "provision-host-config: true\n")
	released := 0
	restore := acquireApplyLock
	t.Cleanup(func() { acquireApplyLock = restore })
	acquireApplyLock = func(string, string, func()) (func(), error) {
		return func() { released++ }, nil
	}

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug})

	require.ErrorContains(t, err, "the project config")
	require.Equal(t, 1, released)
}

// TestWriteLauncherKeySurfacesALockFailure pins that a lock the caller cannot
// take reaches the caller as the error, with nothing written.
func TestWriteLauncherKeySurfacesALockFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	restore := acquireApplyLock
	t.Cleanup(func() { acquireApplyLock = restore })
	unavailable := errors.New("lock unavailable")
	acquireApplyLock = func(string, string, func()) (func(), error) { return nil, unavailable }

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug})

	require.ErrorIs(t, err, unavailable)
	perSlugSettingIsAbsent(t, paths)
}

// TestWriteLauncherKeySurfacesAWriteFailure pins that a write the filesystem
// refuses reaches the caller, so the gate does not report a switch-off that
// never happened. The per-slug config file is a directory, so the target path
// refuses the rename for every euid.
func TestWriteLauncherKeySurfacesAWriteFailure(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	paths := configpaths.Get()
	dir := configpathstest.CreateDir(paths.UserSlugConfigDir(testSlug))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "config.yaml"), 0o755))

	err := WriteLauncherKey("provision-host-config", false, LauncherKeyOptions{Paths: paths, Slug: testSlug})

	require.Error(t, err)
}

// perSlugSettingIsAbsent asserts the per-slug user config holds no
// provision-host-config value, so a refusal writes nothing. The project layer
// is without it, so the read is the per-slug write's own target.
func perSlugSettingIsAbsent(t *testing.T, paths configpaths.ConfigPaths) {
	t.Helper()
	_, owned := viperconfig.SettingValue(configpaths.WithoutProjectLayer(paths), testSlug, "provision-host-config")
	require.False(t, owned)
}
