package readback

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"
)

// opencodeConfigPath is a declared opencode read-back path.
const opencodeConfigPath = ".config/opencode/opencode.jsonc"

// hostProviderConfig is an opencode config holding an inline key, standing in
// for a host file an agent could point a symlink at.
const hostProviderConfig = `{"provider":{"corp":{"options":{"apiKey":"sk-host-secret","baseURL":"https://llm.corp.example"}}}}`

func TestReadDoesNotBlockOnAFIFOAtADeclaredPath(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.Dir(opencodeConfigPath)), 0o750))
	require.NoError(t, syscall.Mkfifo(filepath.Join(home, opencodeConfigPath), 0o600))

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.ConfigPaths, "a FIFO is not a config file")
	requireNoManifestEntries(t, home, "opencode2")
}

// requireNoManifestEntries asserts the agent's manifest records nothing: an
// entry with neither size nor mtime would pass for a probe and stay out of
// ConfigPaths, so the read-back alone cannot show a refused file was skipped.
func requireNoManifestEntries(t *testing.T, home, agentName string) {
	t.Helper()
	manifest, err := TakeManifest(home, agentName)
	require.NoError(t, err)
	require.Empty(t, manifestEntriesWithoutProbe(manifest))
}

func TestReadDoesNotFollowADeclaredFileSymlinkOutOfTheHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	hostFile := filepath.Join(t.TempDir(), "host.jsonc")
	require.NoError(t, os.WriteFile(hostFile, []byte(hostProviderConfig), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.Dir(opencodeConfigPath)), 0o750))
	require.NoError(t, os.Symlink(hostFile, filepath.Join(home, opencodeConfigPath)))

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.ConfigPaths)
	require.Empty(t, readBack.Static, "a host file's key never reaches the read-back")
	requireNoManifestEntries(t, home, "opencode2")
}

func TestReadDoesNotFollowASymlinkedParentDirectoryOutOfTheHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	hostConfig := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(hostConfig, "opencode"), 0o750))
	require.NoError(
		t,
		os.WriteFile(filepath.Join(hostConfig, "opencode", "opencode.jsonc"), []byte(hostProviderConfig), 0o600),
	)
	require.NoError(t, os.Symlink(hostConfig, filepath.Join(home, ".config")))

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.ConfigPaths)
	require.Empty(t, readBack.Static)
	requireNoManifestEntries(t, home, "opencode2")
}

func TestReadSkipsARefusedFileAndKeepsItsSiblings(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".config", "opencode"), 0o750))
	// "a-pipe" sorts before the config file, so the refusal comes first.
	require.NoError(t, syscall.Mkfifo(filepath.Join(home, ".config", "opencode", "a-pipe"), 0o600))
	writeFile(t, home, opencodeConfigPath, "{}")

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Equal(t, []string{opencodeConfigPath}, readBack.ConfigPaths)
}

func TestReadRecordsAnOpencode2DatabaseBehindASymlinkedParentUnreadable(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	hostHome := t.TempDir()
	writeOpenCode2DB(t, hostHome, [2]string{"openai", `{"type":"key","key":"sk-host"}`})
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".local"), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(hostHome, ".local", "share"), filepath.Join(home, ".local", "share")))

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Static)
	require.Equal(t, []string{opencode2ProbeKey}, readBack.Unreadable)
}

func TestReadOfAMissingHomeFindsNothing(t *testing.T) {
	t.Parallel()

	readBack, err := Read(filepath.Join(t.TempDir(), "gone"), "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Static)
	require.Empty(t, readBack.Unreadable, "a home that does not exist yet stored no credential")
}

func TestReadFollowsASymlinkThatStaysInTheHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, "dotfiles/opencode.jsonc", hostProviderConfig)
	require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.Dir(opencodeConfigPath)), 0o750))
	require.NoError(
		t,
		os.Symlink(filepath.Join("..", "..", "dotfiles", "opencode.jsonc"), filepath.Join(home, opencodeConfigPath)),
	)

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Equal(t, []string{opencodeConfigPath}, readBack.ConfigPaths)
	require.Len(t, readBack.Static, 1)
}

func TestReadRecordsASymlinkedOpencode2DatabaseUnreadable(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	hostHome := t.TempDir()
	writeOpenCode2DB(t, hostHome, [2]string{"openai", `{"type":"key","key":"sk-host"}`})
	require.NoError(t, os.MkdirAll(filepath.Join(home, filepath.Dir(opencode2DBPath)), 0o750))
	require.NoError(t, os.Symlink(filepath.Join(hostHome, opencode2DBPath), filepath.Join(home, opencode2DBPath)))

	readBack, err := Read(home, "opencode2", Manifest{})

	require.NoError(t, err)
	require.Empty(t, readBack.Static, "a host database's key never reaches the read-back")
	require.Equal(t, []string{opencode2ProbeKey}, readBack.Unreadable)
}

func TestReadHomeFile(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, "small.json", "{}")
	writeFileSized(t, home, "large.json", 11)
	outside := filepath.Join(t.TempDir(), "outside.json")
	require.NoError(t, os.WriteFile(outside, []byte("{}"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(home, "escape.json")))

	content, ok := ReadHomeFile(home, "small.json", 10)
	require.True(t, ok)
	require.Equal(t, "{}", string(content))
	for name, rel := range map[string]string{
		"over the cap":     "large.json",
		"missing":          "gone.json",
		"symlink out":      "escape.json",
		"a directory":      ".",
		"escaping by path": "../outside.json",
	} {
		_, ok := ReadHomeFile(home, rel, 10)
		require.False(t, ok, name)
	}
	_, ok = ReadHomeFile(filepath.Join(home, "no-such-home"), "small.json", 10)
	require.False(t, ok, "a missing home")
}

func TestReadHomeDirectoryListsOnlyInHomeDirectories(t *testing.T) {
	home := t.TempDir()
	writeFile(t, home, "config/z.json", "{}")
	writeFile(t, home, "config/a.json", "{}")
	require.NoError(t, os.Symlink("config", filepath.Join(home, "inside")))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(home, "outside")))
	root, err := os.OpenRoot(home)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	for _, path := range []string{"config", "inside"} {
		entries := readHomeDirectory(root, path, maxGlobDirectoryEntries)
		var names []string
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		require.ElementsMatch(t, []string{"a.json", "z.json"}, names)
	}
	for _, path := range []string{"missing", "outside", "config/a.json"} {
		require.Empty(t, readHomeDirectory(root, path, maxGlobDirectoryEntries), path)
	}
}

// TestStatInHomeFollowsOnlyTheSymlinksInsideTheHome pins the StatInHome
// contract beside LstatInHome: a symlink to a regular file inside the home
// describes the file it leads to, a link that leads out of the home or past a
// missing segment has nothing to describe, and a FIFO's kind stays what it is.
func TestStatInHomeFollowsOnlyTheSymlinksInsideTheHome(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	writeFile(t, home, "dotfiles/pi/models.json", "{}")
	writeFile(t, home, "plain.json", "{}")
	require.NoError(t, os.Symlink("dotfiles/pi/models.json", filepath.Join(home, "linked.json")))
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "outside.json"), filepath.Join(home, "out.json")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(home, "pipe.json"), 0o600))

	info, err := StatInHome(home, "linked.json")
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular(), "a link to a regular file describes the file")

	info, err = StatInHome(home, "plain.json")
	require.NoError(t, err)
	require.True(t, info.Mode().IsRegular())

	info, err = StatInHome(home, "pipe.json")
	require.NoError(t, err)
	require.False(t, info.Mode().IsRegular(), "a FIFO stays a named pipe")

	_, err = StatInHome(home, "out.json")
	require.Error(t, err, "a link out of the home is refused")
	_, err = StatInHome(home, "missing.json")
	require.Error(t, err)
	_, err = StatInHome(home, "linked.json/inside.json")
	require.Error(t, err)
}
