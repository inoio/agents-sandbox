package reprovision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

const (
	piSettings    = "/home/dev/.pi/agent/settings.json"
	piKeybindings = "/home/dev/.pi/agent/keybindings.json"
	piAgents      = "/home/dev/.pi/agent/AGENTS.md"
	piSkill       = "/home/dev/.pi/agent/skills/review/SKILL.md"
	piSkillConfig = "/home/dev/.pi/agent/skills/review/config.json"
	hostCopyPath  = "/home/dev/.local/state/agents-sandbox/host-copy.json"

	emptyHostCopyRecord = `{"config":{},"content":{}}`
)

// persistentFS keeps what Provision writes, so consecutive runs see one home
// volume, and fails the reads, writes and removals of the named paths.
type persistentFS struct {
	*msbtest.TestFS

	failRead, failWrite, failRemove string
	recordWrites                    int
}

func newPersistentFS(files map[string]string) *persistentFS {
	contents := make(map[string][]byte, len(files))
	for path, content := range files {
		contents[path] = []byte(content)
	}
	return &persistentFS{TestFS: newProvisionTestFS(contents)}
}

func (f *persistentFS) Write(ctx context.Context, path string, data []byte) error {
	if path == f.failWrite {
		return errWriteBoom
	}
	if path == hostCopyPath {
		f.recordWrites++
	}
	f.Contents[path] = data
	return f.TestFS.Write(ctx, path, data)
}

func (f *persistentFS) Read(ctx context.Context, path string) ([]byte, error) {
	if path == f.failRead {
		return nil, errors.New("read boom")
	}
	return f.TestFS.Read(ctx, path)
}

func (f *persistentFS) Remove(ctx context.Context, path string) error {
	if path == f.failRemove {
		return errors.New("remove boom")
	}
	return f.TestFS.Remove(ctx, path)
}

// agentHost is a host home with an agent's config, driven through consecutive
// runs against one home volume.
type agentHost struct {
	t     *testing.T
	agent string
	home  string
	fs    *persistentFS
	// configFiles is what the last run provisioned from.
	configFiles *ConfigFiles
}

func newPiHost(t *testing.T, files map[string]string) *agentHost {
	t.Helper()
	return newAgentHost(t, "pi", files)
}

func newAgentHost(t *testing.T, agentName string, files map[string]string) *agentHost {
	t.Helper()
	configpathstest.WithMockConfigPaths(t)
	host := &agentHost{t: t, agent: agentName, home: t.TempDir(), fs: newPersistentFS(nil)}
	for path, content := range files {
		host.write(path, content)
	}
	return host
}

// hostFile is the host's file for a VM path.
func (h *agentHost) hostFile(vmPath string) string {
	return filepath.Join(h.home, strings.TrimPrefix(vmPath, VMHomeDir))
}

func (h *agentHost) write(vmPath, content string) {
	path := h.hostFile(vmPath)
	configpathstest.CreateDir(filepath.Dir(path))
	testutil.WritePath(h.t, path, content)
}

func (h *agentHost) run(provisionHostConfig bool) (*termiotest.Mock, error) {
	h.t.Helper()
	profile, _ := agent.Lookup(h.agent)
	ui := testLogger(h.t)
	cf, err := LoadConfigFilesForHost(agent.Resolve(profile), "", h.home, VMHomeDir, ui, provisionHostConfig)
	require.NoError(h.t, err)
	h.configFiles = cf
	return ui, Provision(h.t.Context(), &msbtest.MockSandbox{FSValue_: h.fs}, cf, ui)
}

// mount puts the VM paths into its mount table, beside the home volume.
func (h *agentHost) mount(targets ...string) {
	var table strings.Builder
	for _, target := range append([]string{VMHomeDir}, targets...) {
		table.WriteString("host " + target + " virtiofs rw 0 0\n")
	}
	h.fs.Contents[mountTablePath] = []byte(table.String())
}

func (h *agentHost) mustRun(provisionHostConfig bool) *termiotest.Mock {
	h.t.Helper()
	ui, err := h.run(provisionHostConfig)
	require.NoError(h.t, err)
	return ui
}

func (h *agentHost) requireGone(paths ...string) {
	h.t.Helper()
	for _, path := range paths {
		require.NotContains(h.t, h.fs.Contents, path)
	}
}

func (h *agentHost) requireNoTrace(value string) {
	h.t.Helper()
	for path, content := range h.fs.Contents {
		require.NotContains(h.t, string(content), value, path)
	}
	// The record holds copied config encoded, so it must be empty.
	require.JSONEq(h.t, emptyHostCopyRecord, string(h.fs.Contents[hostCopyPath]))
}

func TestSwitchingTheHostCopyOffTakesBackWhatItWrote(t *testing.T) {
	host := newPiHost(t, map[string]string{
		piSettings: `{"apiKey":"host-secret","theme":"light"}`, piKeybindings: `{"quit":"host-secret"}`,
		piAgents: "Be brief.\n", piSkill: "Review.\n", piSkillConfig: `{"depth":1}`,
	})
	host.mustRun(true)
	require.JSONEq(t, `{"quit":"host-secret"}`, string(host.fs.Contents[piKeybindings]))

	ui := host.mustRun(false)

	host.requireGone(piSettings, piKeybindings, piAgents, piSkill, piSkillConfig)
	host.requireNoTrace("host-secret")
	require.Empty(t, ui.WarnCalls)
}

func TestSwitchingTheHostCopyOffKeepsWhatTheAgentWrote(t *testing.T) {
	host := newPiHost(t, map[string]string{
		piSettings: `{"apiKey":"host-secret"}`, piKeybindings: `{"quit":"q","save":"s"}`,
		piAgents: "Be brief.\n", piSkill: "Review.\n",
	})
	host.mustRun(true)
	host.fs.Contents[piSettings] = []byte(`{"apiKey":"changed","theme":"dark"}`)
	host.fs.Contents[piKeybindings] = []byte(`{"quit":"x","save":"s","open":"o"}`)
	host.fs.Contents[piAgents] = []byte("Be brief.\nRemember this.\n")

	ui := host.mustRun(false)

	require.JSONEq(t, `{"theme":"dark"}`, string(host.fs.Contents[piSettings]))
	require.JSONEq(t, `{"open":"o"}`, string(host.fs.Contents[piKeybindings]))
	require.Equal(t, "Be brief.\nRemember this.\n", string(host.fs.Contents[piAgents]))
	host.requireGone(piSkill)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], "kept "+piAgents)
	require.Empty(t, host.mustRun(false).WarnCalls, "a kept file is named once")
}

func TestTheHostCopyIsTakenBackOnlyOnce(t *testing.T) {
	host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`, piAgents: "Be brief.\n"})
	host.mustRun(true)
	host.mustRun(false)
	host.fs.Contents[piKeybindings] = []byte(`{"quit":"q"}`)
	host.fs.Contents[piAgents] = []byte("Be brief.\n")

	host.mustRun(false)

	require.Contains(t, host.fs.Contents, piKeybindings)
	require.Contains(t, host.fs.Contents, piAgents)
}

func TestTheHostCopyRemembersFilesDeletedOnTheHost(t *testing.T) {
	host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`, piSkill: "Review.\n"})
	host.mustRun(true)
	require.NoError(t, os.Remove(host.hostFile(piKeybindings)))
	require.NoError(t, os.Remove(host.hostFile(piSkill)))
	host.mustRun(true)

	host.mustRun(false)

	host.requireGone(piKeybindings, piSkill)
}

func TestSwitchingOffRemovesACopyThatNoLongerParses(t *testing.T) {
	for name, tc := range map[string]struct{ copied, live string }{
		"the agent broke it":        {`{"apiKey":"host-secret"}`, `{"apiKey":"host-secret",`},
		"the host's was broken too": {`{"apiKey":"host-secret",`, `{"apiKey":"host-secret"}`},
	} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piSettings: tc.copied, piKeybindings: tc.copied})
			host.mustRun(true)
			host.fs.Contents[piSettings] = []byte(tc.live)
			host.fs.Contents[piKeybindings] = []byte(tc.live)

			ui := host.mustRun(false)

			host.requireNoTrace("host-secret")
			host.requireGone(piSettings, piKeybindings)
			require.Len(t, ui.WarnCalls, 2)
			require.Contains(t, ui.WarnCalls[0], piKeybindings)
			require.Contains(t, ui.WarnCalls[1], piSettings)
		})
	}
}

// Snippets replace the copy of the main config, so a copy they cannot be
// reconciled with goes, and the record forgets it.
func TestSnippetsTakeOverTheCopiedMainConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		copied, live, want string
		wantWarnings       int
	}{
		"reconciled":     {`{"apiKey":"k"}`, `{"apiKey":"k","theme":"dark"}`, `{"theme":"dark","model":"m"}`, 0},
		"unreconcilable": {`{"apiKey":"k",`, `{"apiKey":"k"}`, `{"model":"m"}`, 1},
	} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piSettings: tc.copied})
			host.mustRun(true)
			host.fs.Contents[piSettings] = []byte(tc.live)
			writePiSnippet(t)

			ui := host.mustRun(true)

			require.JSONEq(t, tc.want, string(host.fs.Contents[piSettings]))
			require.Len(t, ui.WarnCalls, tc.wantWarnings)
			require.JSONEq(t, emptyHostCopyRecord, string(host.fs.Contents[hostCopyPath]))
		})
	}
}

// A run interrupted between the main config and its base leaves only the record.
func TestSwitchingOffTakesBackAMainConfigWithoutABase(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"apiKey":"host-secret"}`})
	host.mustRun(true)
	delete(host.fs.Contents, mainConfigBasePath(VMHomeDir, piSettings))

	host.mustRun(false)

	host.requireGone(piSettings)
}

func TestAVolumeWithoutARecordLosesTheHostsConfigFilesOnce(t *testing.T) {
	for name, record := range map[string]string{"absent": "", "damaged": "{"} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`, piAgents: "Be brief.\n"})
			host.fs = newPersistentFS(map[string]string{piKeybindings: `{"old":"copy"}`, piAgents: "old copy"})
			if record != "" {
				host.fs.Contents[hostCopyPath] = []byte(record)
			}

			ui := host.mustRun(false)

			host.requireGone(piKeybindings)
			require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "removed the content of "+piKeybindings)
			require.Contains(t, host.fs.Contents, piAgents)
			require.JSONEq(t, emptyHostCopyRecord, string(host.fs.Contents[hostCopyPath]))

			host.fs.Contents[piKeybindings] = []byte(`{"agent":"wrote"}`)
			host.mustRun(false)
			require.Contains(t, host.fs.Contents, piKeybindings)
		})
	}
}

func TestATakeBackThatFailsIsRetried(t *testing.T) {
	for name, fail := range map[string]func(*persistentFS){
		"read":   func(fs *persistentFS) { fs.failRead = piKeybindings },
		"write":  func(fs *persistentFS) { fs.failWrite = piKeybindings },
		"remove": func(fs *persistentFS) { fs.failRemove = piSkill },
	} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`, piSkill: "Review.\n"})
			host.mustRun(true)
			host.fs.Contents[piKeybindings] = []byte(`{"quit":"q","open":"o"}`)
			fail(host.fs)

			ui := host.mustRun(false)

			require.Len(t, ui.WarnCalls, 1)
			require.Contains(t, ui.WarnCalls[0], "the next run tries again")

			host.fs.failRead, host.fs.failWrite, host.fs.failRemove = "", "", ""
			require.Empty(t, host.mustRun(false).WarnCalls)
			host.requireGone(piSkill)
			require.JSONEq(t, `{"open":"o"}`, string(host.fs.Contents[piKeybindings]))
		})
	}
}

func TestAnUnreadableMainConfigStaysRecorded(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"apiKey":"k"}`})
	host.mustRun(true)
	host.fs.failRead = piSettings
	warnings := host.mustRun(false).WarnCalls
	require.Len(t, warnings, 1)
	require.Contains(t, warnings[0], "read "+piSettings)
	host.fs.failRead = ""
	host.fs.Contents[piSettings] = []byte(`{"apiKey":"k",`)

	require.Len(t, host.mustRun(false).WarnCalls, 1)
	host.requireGone(piSettings)
}

// The files in a bind mount are the host's own, so nothing is removed there. The
// record stays for the copy in the home volume that the mount may hide.
func TestTheHostCopyIsNeverTakenBackFromAMount(t *testing.T) {
	files := map[string]string{piSettings: `{"theme":"dark"}`, piKeybindings: `{"quit":"q"}`, piSkill: "Review.\n"}
	for name, tc := range map[string]struct{ copiedBefore, mountedWhileCopying bool }{
		"mounted while copying": {true, true},
		"mounted later":         {true, false},
		"never copied":          {false, false},
	} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, files)
			if tc.mountedWhileCopying {
				host.mount("/home/dev/.pi/agent")
			}
			if tc.copiedBefore {
				host.mustRun(true)
			}
			for path, content := range files {
				host.fs.Contents[path] = []byte(content)
			}
			host.mount("/home/dev/.pi/agent")

			require.Empty(t, host.mustRun(false).WarnCalls)

			for path, content := range files {
				require.Equal(t, content, string(host.fs.Contents[path]), path)
			}
			host.mount()
			host.mustRun(false)
			host.requireGone(piKeybindings)
			if tc.copiedBefore {
				host.requireGone(piSettings, piSkill, mainConfigBasePath(VMHomeDir, piSettings))
				host.requireNoTrace("dark")
			}
		})
	}
}

func TestStaleConfigIsNotRemovedFromAMount(t *testing.T) {
	const sibling = "/home/dev/.config/opencode/opencode.json"
	host := newAgentHost(t, "opencode2", nil)
	host.fs.Contents[sibling] = []byte(`{"a":1}`)
	host.mount("/home/dev/.config/opencode")
	host.mustRun(false)
	require.Contains(t, host.fs.Contents, sibling)

	host.mount()
	host.mustRun(false)

	host.requireGone(sibling)
}

func TestNothingIsProvisionedWithoutTheMountTable(t *testing.T) {
	host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`})
	host.fs.Contents[mountTablePath] = nil
	host.fs.failRead = mountTablePath

	_, err := host.run(true)

	require.ErrorContains(t, err, mountTablePath)
	host.requireGone(piKeybindings, hostCopyPath)
}

// The record covers every version a run may have left in place, because a run
// can stop between storing the record and writing the file.
func TestAnInterruptedCopyLosesNoKey(t *testing.T) {
	for name, path := range map[string]string{"main config": piSettings, "config file": piKeybindings, "skill": piSkill} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{path: `{"old":"host-secret"}`})
			host.mustRun(true)
			host.write(path, `{"new":"x"}`)
			host.fs.failWrite = path
			_, err := host.run(true)
			require.ErrorIs(t, err, errWriteBoom)
			host.fs.failWrite = ""

			host.mustRun(false)

			host.requireGone(path)
			host.requireNoTrace("host-secret")
		})
	}
}

func TestAMainConfigNewerThanItsBaseIsTakenBack(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"old":1}`})
	host.mustRun(true)
	host.write(piSettings, `{"new":"host-secret"}`)
	host.fs.failWrite = mainConfigBasePath(VMHomeDir, piSettings)
	_, err := host.run(true)
	require.ErrorIs(t, err, errWriteBoom)
	host.fs.failWrite = ""

	host.mustRun(false)

	host.requireGone(piSettings)
	host.requireNoTrace("host-secret")
}

// A base from before the record can hold keys that the record does not.
func TestTheMainConfigIsAlsoTakenBackByItsBase(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"new":1}`})
	host.mustRun(true)
	host.fs.Contents[mainConfigBasePath(VMHomeDir, piSettings)] = []byte(`{"old":1}`)
	host.fs.Contents[piSettings] = []byte(`{"old":1,"new":1,"agent":1}`)

	host.mustRun(false)

	require.JSONEq(t, `{"agent":1}`, string(host.fs.Contents[piSettings]))
}

// Keys once unknown stay unknown, although the host's file was repaired.
func TestACopyThatDidNotParseIsRemovedWhole(t *testing.T) {
	host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"host-secret",`})
	host.mustRun(true)
	host.write(piKeybindings, `{"quit":"q"}`)
	host.mustRun(true)
	host.fs.Contents[piKeybindings] = []byte(`{"open":"o"}`)

	ui := host.mustRun(false)

	host.requireGone(piKeybindings)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], piKeybindings)
}

// writeHomeEntry maps the VM paths to a host file with content.
func writeHomeEntry(t *testing.T, content string, paths ...string) {
	t.Helper()
	source := filepath.Join(t.TempDir(), "source")
	testutil.WritePath(t, source, content)
	entries := map[string]any{}
	for _, path := range paths {
		entries[strings.TrimPrefix(path, VMHomeDir+"/")] = source
	}
	testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{"home": entries})
}

func TestAnUnrecordedTargetOfAHomeEntryIsNotTakenBack(t *testing.T) {
	host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`})
	writeHomeEntry(t, `{"quit":"q"}`, piKeybindings)

	host.mustRun(false)
	host.mustRun(false)

	require.JSONEq(t, `{"quit":"q"}`, string(host.fs.Contents[piKeybindings]))
	require.NotContains(t, host.fs.Removed, piKeybindings)
	require.JSONEq(t, emptyHostCopyRecord, string(host.fs.Contents[hostCopyPath]))
}

// A home: entry added while the VM runs is not written before its next start,
// so until then the copy is still in place and must stay recorded.
func TestACopyThatAHomeEntryWillReplaceStaysRecorded(t *testing.T) {
	for name, vmRestarts := range map[string]bool{"the VM restarts": true, "the entry is removed again": false} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"host-secret"}`, piSkill: "host-secret"})
			host.mustRun(true)
			writeHomeEntry(t, `{"mapped":1}`, piKeybindings, piSkill)

			host.mustRun(false)

			require.Contains(t, string(host.fs.Contents[piKeybindings]), "host-secret")
			if vmRestarts {
				delete(host.fs.Contents, writtenHomeFilesPath)
			} else {
				testutil.WriteYAML(t, configpaths.Get().UserConfigDir(), "config.yaml", map[string]any{})
			}
			require.Empty(t, host.mustRun(false).WarnCalls)
			host.requireNoTrace("host-secret")
			if vmRestarts {
				require.JSONEq(t, `{"mapped":1}`, string(host.fs.Contents[piKeybindings]))
				require.JSONEq(t, `{"mapped":1}`, string(host.fs.Contents[piSkill]))
			}
		})
	}
}

// The agent changed the copied skill, but the home: entry replaces it anyway.
func TestAChangedCopyThatAHomeEntryReplacesIsNotNamed(t *testing.T) {
	host := newPiHost(t, map[string]string{piSkill: "Review.\n"})
	host.mustRun(true)
	host.fs.Contents[piSkill] = []byte("changed")
	writeHomeEntry(t, "mapped", piSkill)
	delete(host.fs.Contents, writtenHomeFilesPath)

	require.Empty(t, host.mustRun(false).WarnCalls)

	require.Equal(t, "mapped", string(host.fs.Contents[piSkill]))
}

func TestTheRecordCannotNameAPathOutsideTheHome(t *testing.T) {
	host := newPiHost(t, nil)
	host.fs = newPersistentFS(map[string]string{
		"/etc/app.json": `{"a":1}`, "/etc/motd": "hi",
		hostCopyPath: `{"config":{"../../etc/app.json":"eyJhIjoxfQ=="},"content":{"../../etc/motd":["` +
			contentDigest([]byte("hi")) + `"]}}`,
	})

	host.mustRun(false)

	require.Contains(t, host.fs.Contents, "/etc/app.json")
	require.Contains(t, host.fs.Contents, "/etc/motd")
}

func TestNothingIsCopiedThatCannotBeRecorded(t *testing.T) {
	for name, fail := range map[string]func(*persistentFS){
		"unreadable record": func(fs *persistentFS) {
			fs.Contents[hostCopyPath] = []byte(`{}`)
			fs.failRead = hostCopyPath
		},
		"unwritable record": func(fs *persistentFS) { fs.failWrite = hostCopyPath },
	} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piSettings: `{"apiKey":"k"}`, piKeybindings: `{"quit":"q"}`})
			fail(host.fs)

			_, err := host.run(true)

			require.ErrorContains(t, err, "copied host files")
			if host.fs.failWrite != "" {
				require.ErrorIs(t, err, errWriteBoom)
			}
			host.requireGone(piSettings, piKeybindings)
		})
	}
}

func TestTheRecordIsStoredBeforeTheCopyAndOnlyWhenItChanged(t *testing.T) {
	host := newPiHost(t, map[string]string{piKeybindings: `{"quit":"q"}`})
	host.fs.failWrite = piKeybindings
	_, err := host.run(true)
	require.Error(t, err)
	require.Equal(t, 1, host.fs.recordWrites)

	host.fs.failWrite = ""
	host.mustRun(true)
	require.Equal(t, 1, host.fs.recordWrites, "an unchanged record is not stored again")
}

func TestAnAgentWithoutADropInCopyKeepsNoRecord(t *testing.T) {
	fs := newPersistentFS(nil)
	cf := &ConfigFiles{MergedPath: codexMainConfig, MergedBasePath: codexBase}

	require.NoError(t, Provision(t.Context(), &msbtest.MockSandbox{FSValue_: fs}, cf, testLogger(t)))

	require.NotContains(t, fs.Contents, hostCopyPath)
	require.Nil(t, configSubject{}.hostCopy(t.TempDir(), true))
}

func TestProvisionNeedsTheHelperOnlyWithWork(t *testing.T) {
	for name, tc := range map[string]struct {
		configFiles *ConfigFiles
		want        error
	}{
		"record":       {&ConfigFiles{HostCopy: &HostCopy{}}, guesthelper.ErrHelperMissing},
		"stale config": {&ConfigFiles{Remove: []string{piKeybindings}}, guesthelper.ErrHelperMissing},
		"nothing":      {&ConfigFiles{}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			sb := &msbtest.MockSandbox{FSValue_: msbtest.NewTestFS(nil)}
			require.ErrorIs(t, Provision(t.Context(), sb, tc.configFiles, testLogger(t)), tc.want)
		})
	}
}

const (
	opencodeAuth  = "/home/dev/.local/share/opencode/auth.json"
	opencodeExtra = "/home/dev/.config/opencode/extra.json"
)

func TestSwitchingOffTakesBackConfigInEveryDirectory(t *testing.T) {
	host := newAgentHost(t, "opencode2", map[string]string{
		opencodeMergedPath: `{"key":"host-secret"}`, opencodeExtra: `{"a":1}`, opencodeAuth: `{"key":"host-secret"}`,
	})
	host.mustRun(true)

	host.mustRun(false)

	host.requireGone(opencodeMergedPath, opencodeExtra, opencodeAuth)
	host.requireNoTrace("host-secret")
}

func TestAFailedRemovalWithoutARecordIsRetriedAlone(t *testing.T) {
	host := newAgentHost(t, "opencode2", map[string]string{opencodeExtra: `{"a":1}`, opencodeAuth: `{"b":1}`})
	host.fs = newPersistentFS(map[string]string{opencodeExtra: `{"a":1}`, opencodeAuth: `{"b":1}`})
	host.fs.failRemove = opencodeExtra

	ui := host.mustRun(false)

	host.requireGone(opencodeAuth)
	require.Contains(t, strings.Join(ui.WarnCalls, "\n"), "remove boom")
	host.fs.failRemove = ""
	host.fs.Contents[opencodeAuth] = []byte(`{"agent":"login"}`)

	host.mustRun(false)

	host.requireGone(opencodeExtra)
	require.Contains(t, host.fs.Contents, opencodeAuth, "a file the agent wrote after its removal stays")
}

// The order of members counts in opencode's config, so a key the snippets now
// supply keeps its place instead of moving behind the agent's own.
func TestSwitchingOffWithSnippetsKeepsTheMemberOrder(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"model":"host"}`})
	host.mustRun(true)
	host.fs.Contents[piSettings] = []byte(`{"model":"host","theme":"dark"}`)
	writePiSnippet(t)

	host.mustRun(false)

	written := string(host.fs.Contents[piSettings])
	require.JSONEq(t, `{"model":"m","theme":"dark"}`, written)
	require.Less(t, strings.Index(written, "model"), strings.Index(written, "theme"))
}

func TestSnippetsStillReachAMountedMainConfig(t *testing.T) {
	host := newPiHost(t, nil)
	host.mount("/home/dev/.pi")
	host.mustRun(false)
	_, provisioned := host.configFiles.LauncherHomeFiles()
	require.True(t, provisioned, "a mounted main config the launcher has nothing for counts as reconciled")
	writePiSnippet(t)

	host.mustRun(false)

	require.JSONEq(t, `{"model":"m"}`, string(host.fs.Contents[piSettings]))
}

func TestAMountProtectsOnlyWhatLiesInIt(t *testing.T) {
	host := newPiHost(
		t,
		map[string]string{piKeybindings: `{"quit":"q"}`, piAgents: "Be brief.\n", piSkill: "Review.\n"},
	)
	host.mount("/home/dev/.pi/agent/skills")
	host.mustRun(true)

	host.mustRun(false)

	host.requireGone(piKeybindings, piAgents)
	require.Contains(t, host.fs.Contents, piSkill)
}

func TestOnlyASwitchedOffCopyHasUnrecordedConfig(t *testing.T) {
	for enabled, want := range map[bool][]string{true: nil, false: {piKeybindings}} {
		cf := &ConfigFiles{HostCopy: &HostCopy{Enabled: enabled, ConfigPaths: []string{piKeybindings}}}
		require.Equal(t, want, cf.unrecordedHostConfig())
	}
}

func writePiSnippet(t *testing.T) {
	t.Helper()
	testutil.WriteFile(t, configpathstest.CreateDir(filepath.Join(configpaths.Get().UserConfigDir(), "pi")),
		"settings.json", `{"model":"m"}`)
}

func TestProvisionNamesWhichMainConfigStepFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		failWrite, want    string
		provisionHostFiles bool
	}{
		"main config":        {piSettings, "write the agent's main config", true},
		"record after a run": {hostCopyPath, "record the copied host files", false},
	} {
		t.Run(name, func(t *testing.T) {
			host := newPiHost(t, map[string]string{piSettings: `{"theme":"dark"}`})
			host.fs.failWrite = tc.failWrite

			_, err := host.run(tc.provisionHostFiles)

			require.ErrorIs(t, err, errWriteBoom)
			require.ErrorContains(t, err, tc.want)
		})
	}
}

func TestADamagedBaseDoesNotHideWhatTheCopyWrote(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"new":"x"}`})
	host.mustRun(true)
	host.fs.Contents[mainConfigBasePath(VMHomeDir, piSettings)] = []byte(`{"old":`)
	host.fs.Contents[piSettings] = []byte(`{"old":"host-secret","new":"x"}`)

	ui := host.mustRun(false)

	host.requireGone(piSettings)
	require.Len(t, ui.WarnCalls, 1)
	require.Contains(t, ui.WarnCalls[0], piSettings)
}

func TestAMainConfigTheAgentDeletedNeedsNoTakingBack(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"apiKey":"host-secret",`})
	host.mustRun(true)
	delete(host.fs.Contents, piSettings)

	require.Empty(t, host.mustRun(false).WarnCalls)

	host.requireNoTrace("host-secret")
}

func TestSnippetsInAMountDoNotForgetTheHiddenMainConfig(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"apiKey":"k"}`})
	host.mustRun(true)
	host.mount("/home/dev/.pi")
	writePiSnippet(t)
	host.mustRun(false)
	host.mount()
	host.fs.Contents[piSettings] = []byte(`{"apiKey":"k","model":"m"}`)

	host.mustRun(false)

	require.JSONEq(t, `{"model":"m"}`, string(host.fs.Contents[piSettings]))
}

func TestARecordThatCannotForgetTheMainConfigFailsTheRun(t *testing.T) {
	host := newPiHost(t, map[string]string{piSettings: `{"apiKey":"k"}`})
	host.mustRun(true)
	host.fs.failWrite = hostCopyPath

	_, err := host.run(false)

	require.ErrorIs(t, err, errWriteBoom)
	host.fs.failWrite = ""
	host.mustRun(false)
	require.JSONEq(t, emptyHostCopyRecord, string(host.fs.Contents[hostCopyPath]))
}
