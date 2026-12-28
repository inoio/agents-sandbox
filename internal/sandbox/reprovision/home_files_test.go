package reprovision

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

var errWriteBoom = errors.New("write boom")

type writeFailingFS struct {
	*msbtest.TestFS

	failPath string
}

func (f writeFailingFS) Write(ctx context.Context, path string, data []byte) error {
	if path == f.failPath {
		return errWriteBoom
	}
	return f.TestFS.Write(ctx, path, data)
}

const (
	gitconfigFile = "/home/dev/.gitconfig"
	sshConfigFile = "/home/dev/.ssh/config"
)

func homeConfigFiles(files map[string]string) *ConfigFiles {
	cf := &ConfigFiles{HomeFiles: map[string][]byte{}, Modes: map[string]os.FileMode{}}
	for path, content := range files {
		cf.HomeFiles[path] = []byte(content)
		cf.Modes[path] = 0o600
	}
	return cf
}

// provisionAndCollect provisions cf into a sandbox holding files and returns the
// files it wrote and the messages it reported.
func provisionAndCollect(t *testing.T, cf *ConfigFiles, files map[string][]byte) (map[string][]byte, []string) {
	t.Helper()
	fs := newProvisionTestFS(files)
	ui := testLogger(t)
	if err := Provision(context.Background(), &msbtest.MockSandbox{FSValue_: fs}, cf, ui); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return fs.Writes, ui.InfoCalls
}

func TestProvisionWritesHomeFilesOncePerVMStart(t *testing.T) {
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), nil)
	if string(afterStart[gitconfigFile]) != "a" || afterStart[writtenHomeFilesPath] == nil {
		t.Fatalf("writes = %q, want the home file and its record", afterStart)
	}

	attached, messages := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), afterStart)

	if len(attached) != 0 {
		t.Errorf("writes on attach = %q, want none", attached)
	}
	if len(messages) != 0 {
		t.Errorf("messages = %v, want none for unchanged home files", messages)
	}
}

func TestProvisionNamesHomeFilesChangedOnTheHostSinceTheVMStarted(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*ConfigFiles)
		want   string
	}{
		"content": {func(cf *ConfigFiles) { cf.HomeFiles[gitconfigFile] = []byte("b") }, ": .gitconfig"},
		"mode":    {func(cf *ConfigFiles) { cf.Modes[gitconfigFile] = 0o700 }, ": .gitconfig"},
		"keep-login": {func(cf *ConfigFiles) {
			cf.KeepLogin = map[string]bool{gitconfigFile: true}
		}, ": .gitconfig"},
		"added": {func(cf *ConfigFiles) {
			for _, target := range []string{".e", ".c", ".ssh/config", ".d", ".a", ".b"} {
				cf.HomeFiles[filepath.Join(VMHomeDir, target)] = []byte("b")
			}
		}, ": .a, .b, .c, .d, .e, .ssh/config"},
	} {
		t.Run(name, func(t *testing.T) {
			afterStart, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), nil)
			changed := homeConfigFiles(map[string]string{gitconfigFile: "a"})
			tc.change(changed)

			attached, messages := provisionAndCollect(t, changed, afterStart)

			if len(attached) != 0 {
				t.Errorf("writes on attach = %q, want none", attached)
			}
			if len(messages) != 1 || !strings.HasSuffix(messages[0], tc.want) ||
				!strings.Contains(messages[0], "agents-sandbox stop") {
				t.Errorf("messages = %v, want one ending in %q", messages, tc.want)
			}
		})
	}
}

func TestUnappliedHomeFilesAreThoseChangedSinceTheVMStarted(t *testing.T) {
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), nil)
	cf := homeConfigFiles(map[string]string{gitconfigFile: "b"})
	provisionAndCollect(t, cf, afterStart)

	if got := cf.UnappliedHomeFiles(); !slices.Equal(got, []string{gitconfigFile}) {
		t.Errorf("UnappliedHomeFiles() = %q, want the changed file", got)
	}
}

// A file the home does not hold as the host has it is not what the launcher
// provisioned, which learn mode compares against.
func TestLauncherHomeFilesOmitHomeFilesChangedSinceTheVMStarted(t *testing.T) {
	both := map[string]string{gitconfigFile: "a", sshConfigFile: "a"}
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(both), nil)
	cf := homeConfigFiles(map[string]string{gitconfigFile: "b", sshConfigFile: "a"})
	provisionAndCollect(t, cf, afterStart)

	got, ok := cf.LauncherHomeFiles()

	want := map[string][]byte{sshConfigFile: []byte("a")}
	if !ok || !maps.EqualFunc(got, want, slices.Equal) {
		t.Errorf("LauncherHomeFiles() = %q, %v; want %q, true", got, ok, want)
	}
}

func TestProvisionWritesHomeFilesAgainAfterAFailure(t *testing.T) {
	cf := homeConfigFiles(map[string]string{gitconfigFile: "a"})
	cf.Mirror = map[string][]byte{"/home/dev/mirror/file": []byte("m")}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: pathFailingFS{TestFS: fs, failPath: "/home/dev/mirror"}}

	if err := Provision(context.Background(), sb, cf, testLogger(t)); err == nil {
		t.Fatal("Provision succeeded, want the mirror failure")
	}

	if fs.Writes[writtenHomeFilesPath] != nil {
		t.Error("a failed provisioning recorded its home files as written")
	}
}

func TestProvisionReportsARecordItCannotWrite(t *testing.T) {
	fs := writeFailingFS{TestFS: newProvisionTestFS(nil), failPath: writtenHomeFilesPath}
	cf := homeConfigFiles(nil)

	err := Provision(context.Background(), &msbtest.MockSandbox{FSValue_: fs}, cf, testLogger(t))

	if !errors.Is(err, errWriteBoom) {
		t.Errorf("Provision error = %v, want the failed record", err)
	}
	if _, provisioned := cf.LauncherHomeFiles(); provisioned {
		t.Error("an unrecorded provisioning counts as provisioned")
	}
}

func TestProvisionWritesHomeFilesOverAnUnreadableRecord(t *testing.T) {
	writes, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}),
		map[string][]byte{writtenHomeFilesPath: []byte("not json")})

	if string(writes[gitconfigFile]) != "a" {
		t.Errorf("writes = %q, want the home file", writes)
	}
}

// Stale removal must not take a home: target along, which an attach would not
// write again and whose keep-login check reads its current content.
func TestLoadConfigFilesDoesNotRemoveHomeTargets(t *testing.T) {
	hostHome := t.TempDir()
	configpathstest.WithMockConfigPaths(t)
	userDir := configpathstest.CreateDir(configpaths.Get().UserConfigDir())
	testutil.WriteFile(t, userDir, "config.yaml",
		"home:\n  .config/opencode/opencode.json: opencode.json\n  .local/share/opencode/auth.json: auth.json\n")
	testutil.WriteFile(t, userDir, "opencode.json", "{}")
	testutil.WriteFile(t, userDir, "auth.json", "{}")
	share := filepath.Join(hostHome, ".local", "share", "opencode")
	if err := os.MkdirAll(share, 0o755); err != nil {
		t.Fatal(err)
	}
	testutil.WriteFile(t, share, "auth.json", "{}")
	ui := termiotest.NewTestMock(t)

	cf, err := LoadConfigFilesForHost(agent.Resolve(opencodeTestAgent()), "", hostHome, VMHomeDir, &ui, false)
	if err != nil {
		t.Fatalf("LoadConfigFilesForHost: %v", err)
	}

	if len(cf.HomeFiles) != 2 {
		t.Fatalf("HomeFiles = %v, want both targets", cf.HomeFiles)
	}
	removed := slices.Concat(cf.Remove, cf.unrecordedHostConfig())
	if slices.Contains(removed, "") {
		t.Errorf("removed = %q, want no empty path", removed)
	}
	for target := range cf.HomeFiles {
		if slices.Contains(removed, target) {
			t.Errorf("removed = %v, must not contain the home target %s", removed, target)
		}
	}
}

func TestUnappliedHomeFilesWithoutConfigFiles(t *testing.T) {
	var cf *ConfigFiles
	if got := cf.UnappliedHomeFiles(); got != nil {
		t.Errorf("UnappliedHomeFiles() = %q, want none", got)
	}
}

func TestProvisionWritesHomeFilesAgainAfterTheyAreForgotten(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{writtenHomeFilesPath: []byte("{}")})
	sb := &msbtest.MockSandbox{FSValue_: fs}

	if err := ForgetWrittenHomeFiles(context.Background(), sb); err != nil {
		t.Fatalf("ForgetWrittenHomeFiles: %v", err)
	}
	if err := Provision(context.Background(), sb, homeConfigFiles(map[string]string{gitconfigFile: "b"}),
		testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if string(fs.Writes[gitconfigFile]) != "b" {
		t.Errorf("writes = %q, want the home file", fs.Writes)
	}
}

func TestForgetWrittenHomeFilesReportsARecordItCannotRemove(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{writtenHomeFilesPath: []byte("{}")})

	err := ForgetWrittenHomeFiles(context.Background(), &msbtest.MockSandbox{FSValue_: unremovableFS{fs}})

	if !errors.Is(err, errRemove) {
		t.Errorf("ForgetWrittenHomeFiles = %v, want the failed removal", err)
	}
}
