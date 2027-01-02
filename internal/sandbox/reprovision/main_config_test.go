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

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/mounts"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
)

// codexMainConfig is codex's main config in the VM, and codexBase where its
// base is recorded.
const (
	codexMainConfig = "/home/dev/.codex/config.toml"
	codexBase       = "/home/dev/.local/state/agents-sandbox/config-base/.codex/config.toml"
)

// agentTrust is a setting codex writes into its own main config.
const agentTrust = "[projects.\"/workspace\"]\ntrust_level = \"trusted\"\n"

func codexConfigFiles(snippet string) *ConfigFiles {
	return &ConfigFiles{
		HasSnippets:    snippet != "",
		Merged:         bytesOrNil(snippet),
		MergedPath:     codexMainConfig,
		MergedBasePath: codexBase,
	}
}

func provisionInto(t *testing.T, fs *msbtest.TestFS, cf *ConfigFiles) []string {
	t.Helper()
	var execCalls []string
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}, ExecCalls: &execCalls}
	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return execCalls
}

func TestProvisionKeepsTheAgentsOwnMainConfigWithoutSnippets(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{codexMainConfig: []byte(agentTrust)})

	provisionInto(t, fs, codexConfigFiles(""))

	if _, written := fs.Writes[codexMainConfig]; written {
		t.Error("the agent's own main config was rewritten")
	}
	if slices.Contains(fs.Removed, codexMainConfig) {
		t.Error("the agent's own main config was removed")
	}
}

func TestProvisionMergesASnippetChangeBesideTheAgentsSettings(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte("model = \"gpt-5\"\n" + agentTrust),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	})

	execCalls := provisionInto(t, fs, codexConfigFiles("model = \"gpt-5.5\"\n"))

	written := string(fs.Writes[codexMainConfig])
	if !strings.Contains(written, "gpt-5.5") || !strings.Contains(written, "trusted") {
		t.Errorf("main config = %q, want the new model and the agent's trust", written)
	}
	if string(fs.Writes[codexBase]) != "model = \"gpt-5.5\"\n" {
		t.Errorf("base = %q, want the launcher's new content", fs.Writes[codexBase])
	}
	if !slices.Contains(execCalls, guest.HelperPath+" chmod 0600 "+codexBase) {
		t.Errorf("exec calls = %v, want the base kept private", execCalls)
	}
}

func TestProvisionLeavesTheMainConfigWhenTheSnippetsAreUnchanged(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte("model = \"gpt-5\"\n" + agentTrust),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	})

	provisionInto(t, fs, codexConfigFiles("model = \"gpt-5\"\n"))

	if _, written := fs.Writes[codexMainConfig]; written {
		t.Error("an unchanged snippet rewrote the main config")
	}
}

func TestProvisionDropsTheLauncherKeysOfRemovedSnippets(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte("model = \"gpt-5\"\n" + agentTrust),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	})

	provisionInto(t, fs, codexConfigFiles(""))

	written := string(fs.Writes[codexMainConfig])
	if strings.Contains(written, "gpt-5") || !strings.Contains(written, "trusted") {
		t.Errorf("main config = %q, want the snippet's model gone and the trust kept", written)
	}
	if !slices.Contains(fs.Removed, codexBase) {
		t.Errorf("removed = %v, want the base removed with the last snippet", fs.Removed)
	}
}

func TestProvisionLeavesMainConfigInBindMountUntouched(t *testing.T) {
	live := "model = \"gpt-5\"\n" + agentTrust
	base := "model = \"gpt-5\"\n"
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte(live),
		codexBase:       []byte(base),
	})
	cf := codexConfigFiles("sandbox_mode = \"workspace-write\"\n")
	cf.BindMounts = mounts.Mounts{filepath.Dir(codexMainConfig): {}}

	var execCalls []string
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}, ExecCalls: &execCalls}
	outcome, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if got := string(fs.Contents[codexMainConfig]); got != live {
		t.Errorf("main config = %q, want mounted host config %q unchanged", got, live)
	}
	if _, written := fs.Writes[codexMainConfig]; written {
		t.Error("the mounted main config was rewritten")
	}
	if got := string(fs.Contents[codexBase]); got != base {
		t.Errorf("base = %q, want %q unchanged while its main config is mounted", got, base)
	}
	if _, written := fs.Writes[codexBase]; written {
		t.Error("the base of a mounted main config was rewritten")
	}
	if outcome.HomeProvisioned {
		t.Error("HomeProvisioned = true when the mounted main config was not reconciled")
	}
	if outcome.LauncherHomeFiles != nil {
		t.Errorf(
			"LauncherHomeFiles = %q, want none when the mounted main config was not reconciled",
			outcome.LauncherHomeFiles,
		)
	}
}

func TestProvisionLeavesMainConfigAloneWhenItsBaseIsInBindMount(t *testing.T) {
	live := "model = \"gpt-5\"\n" + agentTrust
	base := "model = \"gpt-5\"\n"
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte(live),
		codexBase:       []byte(base),
	})
	cf := codexConfigFiles("sandbox_mode = \"workspace-write\"\n")
	cf.BindMounts = mounts.Mounts{filepath.Dir(codexBase): {}}

	provisionInto(t, fs, cf)

	if got := string(fs.Contents[codexMainConfig]); got != live {
		t.Errorf("main config = %q, want %q unchanged when its base is mounted", got, live)
	}
	if _, written := fs.Writes[codexMainConfig]; written {
		t.Error("the main config was rewritten using a mounted base")
	}
	if got := string(fs.Contents[codexBase]); got != base {
		t.Errorf("base = %q, want mounted base %q unchanged", got, base)
	}
	if _, written := fs.Writes[codexBase]; written {
		t.Error("the mounted base was rewritten")
	}
}

func TestProvisionReconcilesTheDropInCopyOfTheMainConfig(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{codexMainConfig: []byte(agentTrust)})
	cf := codexConfigFiles("")
	cf.Provisioned = map[string][]byte{
		codexMainConfig:              []byte("model = \"gpt-5\"\n"),
		"/home/dev/.codex/AGENTS.md": []byte("Be brief.\n"),
	}

	provisionInto(t, fs, cf)

	if string(fs.Writes["/home/dev/.codex/AGENTS.md"]) != "Be brief.\n" {
		t.Error("the drop-in's other files were not written")
	}

	written := string(fs.Writes[codexMainConfig])
	if !strings.Contains(written, "gpt-5") || !strings.Contains(written, "trusted") {
		t.Errorf("main config = %q, want the host copy's model beside the agent's trust", written)
	}
	if string(fs.Writes[codexBase]) != "model = \"gpt-5\"\n" {
		t.Errorf("base = %q, want the drop-in copy", fs.Writes[codexBase])
	}
}

func TestProvisionReplacesAMainConfigItCannotDecode(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{codexMainConfig: []byte("model = [unterminated\n")})

	provisionInto(t, fs, codexConfigFiles("model = \"gpt-5\"\n"))

	if string(fs.Writes[codexMainConfig]) != "model = \"gpt-5\"\n" {
		t.Errorf("main config = %q, want the launcher's content", fs.Writes[codexMainConfig])
	}
}

// TestProvisionLeavesAMainConfigItCannotRead: the agent's settings may be in a
// file a transient read failure hides, so neither it nor its base is touched.
func TestProvisionLeavesAMainConfigItCannotRead(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{codexMainConfig: []byte(agentTrust)})
	fs.ReadErr = errors.New("read boom")

	provisionInto(t, fs, codexConfigFiles("model = \"gpt-5\"\n"))

	delete(fs.Writes, writtenHomeFilesPath)
	if len(fs.Writes) != 0 || len(fs.Removed) != 0 {
		t.Errorf(
			"writes = %v, removed = %v; want the unreadable main config and its base left alone",
			fs.Writes,
			fs.Removed,
		)
	}
}

func TestProvisionLeavesAMainConfigWhoseExistenceCannotBeChecked(t *testing.T) {
	fs := existsFailingFS{newProvisionTestFS(nil)}

	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}
	if _, err := Provision(
		context.Background(),
		sb,
		codexConfigFiles("model = \"gpt-5\"\n"),
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	delete(fs.Writes, writtenHomeFilesPath)
	if len(fs.Writes) != 0 {
		t.Errorf("writes = %v, want nothing written", fs.Writes)
	}
}

// existsFailingFS cannot tell whether a file exists.
type existsFailingFS struct{ *msbtest.TestFS }

func (f existsFailingFS) Exists(ctx context.Context, path string) (bool, error) {
	if path == guest.HelperPath {
		return f.TestFS.Exists(ctx, path)
	}
	return false, errors.New("exists boom")
}

func TestProvisionRemovesAMainConfigLeftWithoutKeys(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte("model = \"gpt-5\"\n"),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	})

	provisionInto(t, fs, codexConfigFiles(""))

	if !slices.Contains(fs.Removed, codexMainConfig) {
		t.Errorf("removed = %v, want the main config holding only dropped launcher keys removed", fs.Removed)
	}
}

// TestProvisionReportsAMainConfigItCannotRemove pins that a home still holding
// the launcher's dropped keys is not reported provisioned.
func TestProvisionReportsAMainConfigItCannotRemove(t *testing.T) {
	fs := removeFailingFS{TestFS: newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte("model = \"gpt-5\"\n"),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	}), failPath: codexMainConfig}
	cf := codexConfigFiles("")
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

	outcome, err := Provision(context.Background(), sb, cf, testLogger(t))

	if err == nil || !strings.Contains(err.Error(), "remove boom") {
		t.Errorf("Provision() error = %v, want the failed removal", err)
	}
	if outcome.HomeProvisioned {
		t.Error("a home whose main config could not be removed counts as provisioned")
	}
	if outcome.LauncherHomeFiles != nil {
		t.Errorf("LauncherHomeFiles = %q, want none", outcome.LauncherHomeFiles)
	}
}

// TestProvisionReportsABaseItCannotRemove pins that a base left behind is an
// error, since the next run would read it as the launcher's keys, while a base
// already gone counts as removed.
func TestProvisionReportsABaseItCannotRemove(t *testing.T) {
	for name, tc := range map[string]struct {
		files   map[string][]byte
		wantErr bool
	}{
		"a base it cannot remove": {files: map[string][]byte{codexBase: []byte("model = \"gpt-5\"\n")}, wantErr: true},
		"no base to remove":       {files: nil, wantErr: false},
	} {
		t.Run(name, func(t *testing.T) {
			fs := removeFailingFS{TestFS: newProvisionTestFS(tc.files), failPath: codexBase}
			sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

			_, err := Provision(context.Background(), sb, codexConfigFiles(""), testLogger(t))

			if (err != nil) != tc.wantErr {
				t.Errorf("Provision() error = %v, want an error = %v", err, tc.wantErr)
			}
		})
	}
}

func TestProvisionReportsABaseWriteFailure(t *testing.T) {
	cf := codexConfigFiles("model = \"gpt-5\"\n")
	sb := &msbtest.MockSandbox{
		FSValue_:   pathFailingFS{TestFS: newProvisionTestFS(nil), failPath: codexBase},
		ShellCalls: &[]string{},
	}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err == nil {
		t.Error("a failed base write was not reported")
	}
}

func TestProvisionWrapsAMainConfigWriteFailure(t *testing.T) {
	fs := newProvisionTestFS(nil)
	fs.WriteErr = errors.New("write boom")
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

	if _, err := Provision(
		context.Background(),
		sb,
		codexConfigFiles("model = \"gpt-5\"\n"),
		testLogger(t),
	); !errors.Is(
		err,
		fs.WriteErr,
	) {
		t.Errorf("Provision = %v, want the wrapped write failure", err)
	}
}

func TestMainConfigBasePath(t *testing.T) {
	cases := map[string]string{
		"/home/dev/.codex/config.toml": "/home/dev/.local/state/agents-sandbox/config-base/.codex/config.toml",
		"/etc/codex/config.toml":       "",
		"":                             "",
	}
	for mergedPath, want := range cases {
		if got := mainConfigBasePath("/home/dev", mergedPath); got != want {
			t.Errorf("mainConfigBasePath(%q) = %q, want %q", mergedPath, got, want)
		}
	}
}

func TestMaterializeKeepsTheAgentsOwnMainConfig(t *testing.T) {
	target := t.TempDir()
	hostMain := filepath.Join(target, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(hostMain), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hostMain, []byte(agentTrust), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := Materialize(codexConfigFiles("model = \"gpt-5\"\n"), VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	content, err := os.ReadFile(hostMain)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "gpt-5") || !strings.Contains(string(content), "trusted") {
		t.Errorf("main config = %q, want the launcher's model beside the agent's trust", content)
	}
	base, err := os.ReadFile(filepath.Join(target, mainConfigBaseDir, ".codex", "config.toml"))
	if err != nil || string(base) != "model = \"gpt-5\"\n" {
		t.Errorf("base = %q, %v; want the launcher's content", base, err)
	}
}

func TestHostConfigStoreTellsAnUnreadableFileFromAMissingOne(t *testing.T) {
	target := t.TempDir()
	if err := os.MkdirAll(filepath.Join(target, ".codex", "config.toml"), 0o755); err != nil {
		t.Fatal(err)
	}
	store := hostConfigStore{vmHome: VMHomeDir, targetDir: target}

	if _, readable := store.read(codexMainConfig); readable {
		t.Error("a directory at the main config path read as readable")
	}
	if content, readable := store.read("/home/dev/.missing"); !readable || content != nil {
		t.Errorf("read of a missing file = %q, %v; want absent", content, readable)
	}
	if content, readable := store.read("/home/dev/.codex/config.toml/below"); !readable || content != nil {
		t.Errorf("read below a file = %q, %v; want absent", content, readable)
	}
	if content, readable := store.read("/elsewhere/x"); !readable || content != nil {
		t.Errorf("read outside the home = %q, %v; want absent", content, readable)
	}
}

func TestProvisionWithoutLauncherContentLeavesAnUnreadableMainConfig(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{
		codexMainConfig: []byte("model = [unterminated\n"),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	})

	provisionInto(t, fs, codexConfigFiles(""))

	if _, written := fs.Writes[codexMainConfig]; written {
		t.Error("a main config was written although the launcher has no content")
	}
}

func TestProvisionWritesNoModeForAMainConfigWithoutOne(t *testing.T) {
	execCalls := provisionInto(t, newProvisionTestFS(nil), codexConfigFiles("model = \"gpt-5\"\n"))

	if slices.ContainsFunc(execCalls, func(call string) bool {
		chmodCall := strings.HasPrefix(call, "chmod ") ||
			strings.HasPrefix(call, guest.HelperPath+" chmod ")
		return chmodCall && strings.Contains(call, codexMainConfig)
	}) {
		t.Errorf("exec calls = %v, want no chmod of the main config through any route", execCalls)
	}
}

func TestProvisionReportsABaseChmodFailure(t *testing.T) {
	chmodErr := errors.New("chmod boom")
	sb := &msbtest.MockSandbox{FSValue_: newProvisionTestFS(nil), ShellCalls: &[]string{}, ExecErr: chmodErr}

	if _, err := Provision(
		context.Background(),
		sb,
		codexConfigFiles("model = \"gpt-5\"\n"),
		testLogger(t),
	); !errors.Is(
		err,
		chmodErr,
	) {
		t.Errorf("Provision = %v, want the wrapped chmod failure of the base", err)
	}
}

func TestMaterializeKeepsTheBasePrivateAndTheMainConfigDefault(t *testing.T) {
	target := t.TempDir()

	if err := Materialize(codexConfigFiles("model = \"gpt-5\"\n"), VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	for rel, want := range map[string]os.FileMode{
		".codex/config.toml":                      0o644,
		mainConfigBaseDir + "/.codex/config.toml": 0o600,
	} {
		info, err := os.Stat(filepath.Join(target, rel))
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, %v; want %v", rel, info, err, want)
		}
	}
}

func TestReconcileMainConfigWithoutAMainConfigDoesNothing(t *testing.T) {
	if reconciled, err := reconcileMainConfig(hostConfigStore{}, &ConfigFiles{}, nil); err != nil || !reconciled {
		t.Errorf("reconcileMainConfig = %v, %v; want nothing to reconcile, done", reconciled, err)
	}
}

// memoryMainConfigStore is an in-memory mainConfigStore whose contents persist
// across reconciliations, so a test can drive the same VM file and base through
// consecutive runs.
type memoryMainConfigStore struct {
	files     map[string][]byte
	removeErr error
}

func newMemoryMainConfigStore(files map[string][]byte) *memoryMainConfigStore {
	contents := make(map[string][]byte, len(files))
	maps.Copy(contents, files)
	return &memoryMainConfigStore{files: contents}
}

// read reports a missing key as an absent file, as hostConfigStore does.
func (s *memoryMainConfigStore) read(path string) ([]byte, bool) { return s.files[path], true }

func (s *memoryMainConfigStore) write(path string, data []byte, _ os.FileMode) error {
	s.files[path] = data
	return nil
}

// replace installs data directly: the in-memory store has no partial file to
// guard against.
func (s *memoryMainConfigStore) replace(path string, data []byte, _ os.FileMode) error {
	s.files[path] = data
	return nil
}

func (s *memoryMainConfigStore) remove(path string) error {
	if s.removeErr != nil {
		return s.removeErr
	}
	delete(s.files, path)
	return nil
}

// TestReconcileMainConfigKeylessLauncherIsAFixedPoint pins the review finding
// that a keyless launcher document (a snippet merging to no keys, or a host
// drop-in decoding to none) must not be recorded as the base: recording its raw
// bytes would make the next run read them as a base and delete an agent file the
// first run kept. A keyless live document is present-but-nonempty, so the
// byte-empty check alone would not have kept it.
func TestReconcileMainConfigKeylessLauncherIsAFixedPoint(t *testing.T) {
	const opencodeBase = "/home/dev/.local/state/agents-sandbox/config-base/.config/opencode/opencode.jsonc"
	for name, live := range map[string]string{
		"keyless JSON document": `{}`,
		"null JSON document":    `null`,
		"whitespace document":   " \n",
		"comment-only document": "// nothing\n",
	} {
		t.Run(name, func(t *testing.T) {
			store := newMemoryMainConfigStore(map[string][]byte{opencodeMergedPath: []byte(live)})
			cf := &ConfigFiles{
				HasSnippets:    true,
				Merged:         []byte(`{}`),
				MergedPath:     opencodeMergedPath,
				MergedBasePath: opencodeBase,
			}

			for run := range 4 {
				if _, err := reconcileMainConfig(store, cf, nil); err != nil {
					t.Fatalf("run %d: reconcileMainConfig = %v", run, err)
				}
				if got, _ := store.read(opencodeMergedPath); string(got) != live {
					t.Fatalf("run %d: main config = %q, want the agent's own %q kept", run, got, live)
				}
				if recorded, _ := store.read(opencodeBase); recorded != nil {
					t.Fatalf("run %d: a keyless launcher was recorded as the base", run)
				}
			}
		})
	}
}

// TestReconcileMainConfigKeylessDropInIsAFixedPoint pins the same rule for the
// drop-in copy of a host file: a host file at the main config path that decodes
// to zero keys is no launcher content, so it is not recorded as a base and does
// not delete the agent's file on a later run.
func TestReconcileMainConfigKeylessDropInIsAFixedPoint(t *testing.T) {
	const opencodeBase = "/home/dev/.local/state/agents-sandbox/config-base/.config/opencode/opencode.jsonc"
	store := newMemoryMainConfigStore(map[string][]byte{opencodeMergedPath: []byte(`{"theme":"dark"}`)})
	cf := &ConfigFiles{
		MergedPath:     opencodeMergedPath,
		MergedBasePath: opencodeBase,
		Provisioned:    map[string][]byte{opencodeMergedPath: []byte("{}\n")},
	}

	for run := range 4 {
		if _, err := reconcileMainConfig(store, cf, nil); err != nil {
			t.Fatalf("run %d: reconcileMainConfig = %v", run, err)
		}
		if got, _ := store.read(opencodeMergedPath); string(got) != `{"theme":"dark"}` {
			t.Fatalf("run %d: main config = %q, want the agent's own settings kept", run, got)
		}
		if recorded, _ := store.read(opencodeBase); recorded != nil {
			t.Fatalf("run %d: a keyless drop-in was recorded as the base", run)
		}
	}
}

func bytesOrNil(text string) []byte {
	if text == "" {
		return nil
	}
	return []byte(text)
}

func TestChangedAgentConfigPathsIgnoresTheAgentsOwnWrites(t *testing.T) {
	cf := codexConfigFiles("model = \"gpt-5\"\n")
	vmData := map[string][]byte{
		codexMainConfig: []byte("model = \"gpt-5\"\n" + agentTrust),
		codexBase:       []byte("model = \"gpt-5\"\n"),
	}
	if changed := ChangedAgentConfigPaths(cf, vmData); len(changed) != 0 {
		t.Errorf("changed = %v, want none for the agent's own writes", changed)
	}
	vmData[codexBase] = []byte("model = \"gpt-4\"\n")
	if changed := ChangedAgentConfigPaths(cf, vmData); !slices.Equal(changed, []string{codexMainConfig}) {
		t.Errorf("changed = %v, want the main config for a snippet change", changed)
	}
}

func TestChangedAgentConfigPathsWithoutABaseComparesTheFile(t *testing.T) {
	cf := codexConfigFiles("model = \"gpt-5\"\n")
	vmData := map[string][]byte{codexMainConfig: []byte("model = \"gpt-4\"\n")}
	if changed := ChangedAgentConfigPaths(cf, vmData); !slices.Equal(changed, []string{codexMainConfig}) {
		t.Errorf("changed = %v, want the main config", changed)
	}
}

// TestChangedAgentConfigPathsWithAKeylessLauncher pins the shared keyless rule:
// a launcher document with no keys owns nothing, and recordMainConfigBase removes
// the base for it, so the reconfig comparison must not fall back to comparing the
// raw keyless bytes against the agent's live file and report a change every run.
func TestChangedAgentConfigPathsWithAKeylessLauncher(t *testing.T) {
	const (
		opencodeBase   = "/home/dev/.local/state/agents-sandbox/config-base/.config/opencode/opencode.jsonc"
		agentSettings  = `{"theme":"dark"}`
		launcherWithIt = `{"model":"gpt-5","theme":"dark"}`
	)
	keyless := &ConfigFiles{
		HasSnippets:    true,
		Merged:         []byte("{}\n"),
		MergedPath:     opencodeMergedPath,
		MergedBasePath: opencodeBase,
	}
	for name, live := range map[string]string{
		"the agent's own settings": agentSettings,
		"also the launcher's keys": launcherWithIt,
	} {
		t.Run(name, func(t *testing.T) {
			vmData := map[string][]byte{opencodeMergedPath: []byte(live)}
			if changed := ChangedAgentConfigPaths(keyless, vmData); len(changed) != 0 {
				t.Errorf("changed = %v, want none for a keyless launcher with no recorded base", changed)
			}
		})
	}

	t.Run("a recorded base reports a change", func(t *testing.T) {
		vmData := map[string][]byte{
			opencodeMergedPath: []byte(launcherWithIt),
			opencodeBase:       []byte(`{"model":"gpt-5"}`),
		}
		if changed := ChangedAgentConfigPaths(keyless, vmData); !slices.Equal(changed, []string{opencodeMergedPath}) {
			t.Errorf("changed = %v, want the main config for a dropped key", changed)
		}
	})
}

func TestComparedPathsAddsTheBase(t *testing.T) {
	cf := codexConfigFiles("x = 1\n")
	cf.Keys = []string{codexMainConfig}
	if got := cf.ComparedPaths(); cmp.Diff([]string{codexMainConfig, codexBase}, got) != "" {
		t.Errorf("ComparedPaths (-want +got):\n%s", cmp.Diff([]string{codexMainConfig, codexBase}, got))
	}
	cf.MergedBasePath = ""
	if got := cf.ComparedPaths(); cmp.Diff([]string{codexMainConfig}, got) != "" {
		t.Errorf("ComparedPaths without a base (-want +got):\n%s", cmp.Diff([]string{codexMainConfig}, got))
	}
}

func TestLoadConfigFilesRecordsTheMainConfigBasePath(t *testing.T) {
	if got := mainConfigBasePath(VMHomeDir, opencodeMergedPath); got !=
		"/home/dev/.local/state/agents-sandbox/config-base/.config/opencode/opencode.jsonc" {
		t.Errorf("base path = %q", got)
	}
}

func TestMaterializeRemovesAMainConfigLeftWithoutKeys(t *testing.T) {
	target := t.TempDir()
	for rel, content := range map[string]string{
		".codex/config.toml":                      "model = \"gpt-5\"\n",
		mainConfigBaseDir + "/.codex/config.toml": "model = \"gpt-5\"\n",
	} {
		path := filepath.Join(target, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := Materialize(codexConfigFiles(""), VMHomeDir, target); err != nil {
		t.Fatalf("Materialize: %v", err)
	}

	for _, rel := range []string{".codex/config.toml", mainConfigBaseDir + "/.codex/config.toml"} {
		if _, err := os.Stat(filepath.Join(target, rel)); !os.IsNotExist(err) {
			t.Errorf("%s still exists (%v), want it removed", rel, err)
		}
	}
}

func TestLauncherHomeFilesAreWhatProvisioningWrites(t *testing.T) {
	const (
		homeFile   = "/home/dev/.journeys/note.txt"
		dropIn     = "/home/dev/.codex/AGENTS.md"
		mirrorFile = "/home/dev/.codex/prompts/review.md"
		loginStore = "/home/dev/.codex/auth.json"
	)
	withFiles := func(snippet string) *ConfigFiles {
		files := codexConfigFiles(snippet)
		files.HomeFiles = map[string][]byte{homeFile: []byte("note"), loginStore: []byte("{}")}
		files.KeepLogin = map[string]bool{loginStore: true}
		files.Provisioned = map[string][]byte{dropIn: []byte("rules"), codexMainConfig: []byte("model = \"o4\"\n")}
		files.Mirror = map[string][]byte{mirrorFile: []byte("prompt")}
		return files
	}
	for name, tc := range map[string]struct {
		files      *ConfigFiles
		mainConfig string
	}{
		"the merged snippets":          {files: withFiles("model = \"o3\"\n"), mainConfig: "model = \"o3\"\n"},
		"the drop-in without snippets": {files: withFiles(""), mainConfig: "model = \"o4\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			fs := newProvisionTestFS(nil)
			sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}, ExecCalls: &[]string{}}
			outcome, err := Provision(context.Background(), sb, tc.files, testLogger(t))
			if err != nil {
				t.Fatalf("Provision: %v", err)
			}
			want := map[string][]byte{
				codexMainConfig: []byte(tc.mainConfig), homeFile: []byte("note"),
				dropIn: []byte("rules"), mirrorFile: []byte("prompt"),
			}
			if !outcome.HomeProvisioned || cmp.Diff(want, outcome.LauncherHomeFiles) != "" {
				t.Errorf(
					"LauncherHomeFiles, HomeProvisioned = %q, %v; want %q, true (-want +got):\n%s",
					outcome.LauncherHomeFiles,
					outcome.HomeProvisioned,
					want,
					cmp.Diff(want, outcome.LauncherHomeFiles),
				)
			}
		})
	}
}

func TestLauncherHomeFilesOmitAKeylessMainConfig(t *testing.T) {
	files := codexConfigFiles("# only a comment\n")
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}, ExecCalls: &[]string{}}
	outcome, err := Provision(context.Background(), sb, files, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !outcome.HomeProvisioned || len(outcome.LauncherHomeFiles) != 0 {
		t.Errorf(
			"LauncherHomeFiles, HomeProvisioned = %q, %v; want none for a keyless main config",
			outcome.LauncherHomeFiles, outcome.HomeProvisioned,
		)
	}
}

// TestProvisionReportsWhetherItProvisionedTheHome pins the flag the write-back
// baseline trusts: only a provisioning that wrote every file and reconciled
// the main config reports the launcher's files as what the home holds.
func TestProvisionReportsWhetherItProvisionedTheHome(t *testing.T) {
	unreadable := newProvisionTestFS(map[string][]byte{codexMainConfig: []byte(agentTrust)})
	unreadable.ReadErr = errors.New("read boom")
	failing := newProvisionTestFS(nil)
	failing.WriteErr = errors.New("write boom")
	for name, tc := range map[string]struct {
		fs   msb.SandboxFS
		want bool
	}{
		"every file written":           {fs: newProvisionTestFS(nil), want: true},
		"a main config it cannot read": {fs: unreadable, want: false},
		"a failed write":               {fs: failing, want: false},
	} {
		t.Run(name, func(t *testing.T) {
			cf := codexConfigFiles("model = \"gpt-5\"\n")
			sb := &msbtest.MockSandbox{FSValue_: tc.fs, ShellCalls: &[]string{}, ExecCalls: &[]string{}}

			outcome, _ := Provision(context.Background(), sb, cf, testLogger(t))

			if outcome.HomeProvisioned != tc.want {
				t.Errorf("HomeProvisioned = %v, want %v", outcome.HomeProvisioned, tc.want)
			}
			if !tc.want && outcome.LauncherHomeFiles != nil {
				t.Errorf("LauncherHomeFiles = %q, want none", outcome.LauncherHomeFiles)
			}
		})
	}
}

// TestProvisionCountsNoHomeWhoseFilesItCouldNotHandOver pins that a home whose
// files stay root-owned is not provisioned, though its config was reconciled.
func TestProvisionCountsNoHomeWhoseFilesItCouldNotHandOver(t *testing.T) {
	cf := codexConfigFiles("model = \"gpt-5\"\n")
	sb := &failingExecSandbox{
		MockSandbox: &msbtest.MockSandbox{
			FSValue_:   newProvisionTestFS(map[string][]byte{guest.HelperPath: []byte("helper")}),
			ShellCalls: &[]string{},
		},
		verb: "chown",
		err:  errors.New("chown boom"),
	}

	outcome, err := Provision(context.Background(), sb, cf, testLogger(t))

	if err == nil || !strings.Contains(err.Error(), "chown boom") {
		t.Fatalf("Provision() error = %v, want the failed chown", err)
	}
	if outcome.HomeProvisioned {
		t.Error("a home whose files could not be handed over counts as provisioned")
	}
	if outcome.LauncherHomeFiles != nil {
		t.Errorf("LauncherHomeFiles = %q, want none", outcome.LauncherHomeFiles)
	}
}

var errRemove = errors.New("remove boom")

// unremovableFS can neither remove a file nor tell whether it exists.
type unremovableFS struct{ *msbtest.TestFS }

func (unremovableFS) Remove(context.Context, string) error { return errRemove }

func (unremovableFS) Exists(context.Context, string) (bool, error) {
	return false, errors.New("exists boom")
}

func TestSandboxConfigStoreReportsARemovalItCannotConfirm(t *testing.T) {
	store := &sandboxConfigStore{ctx: context.Background(), fs: unremovableFS{newProvisionTestFS(nil)}}

	err := store.remove(codexBase)

	if !errors.Is(err, errRemove) {
		t.Errorf("remove() error = %v, want the removal's own error", err)
	}
}

func TestLauncherHomeFilesHoldNoMainConfigWithoutItsPath(t *testing.T) {
	cf := &ConfigFiles{HasSnippets: true, Merged: []byte(`{"a":1}`)}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}, ExecCalls: &[]string{}}

	outcome, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if !outcome.HomeProvisioned || len(outcome.LauncherHomeFiles) != 0 {
		t.Errorf(
			"LauncherHomeFiles, HomeProvisioned = %q, %v; want no files",
			outcome.LauncherHomeFiles, outcome.HomeProvisioned,
		)
	}
}
