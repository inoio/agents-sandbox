package reprovision

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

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

// provisionWithOutcome provisions cf into a sandbox holding files and returns
// the provisioning outcome, the files it wrote, and the messages it reported.
func provisionWithOutcome(
	t *testing.T, cf *ConfigFiles, files map[string][]byte,
) (ProvisionOutcome, map[string][]byte, []string) {
	t.Helper()
	fs := newProvisionTestFS(files)
	ui := testLogger(t)
	outcome, err := Provision(context.Background(), &msbtest.MockSandbox{FSValue_: fs}, cf, ui)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return outcome, fs.Writes, ui.InfoCalls
}

// provisionAndCollect provisions cf into a sandbox holding files and returns the
// files it wrote and the messages it reported.
func provisionAndCollect(t *testing.T, cf *ConfigFiles, files map[string][]byte) (map[string][]byte, []string) {
	t.Helper()
	_, writes, messages := provisionWithOutcome(t, cf, files)
	return writes, messages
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
		"removed": {func(cf *ConfigFiles) { delete(cf.HomeFiles, gitconfigFile) }, ": .gitconfig"},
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
	outcome, _, _ := provisionWithOutcome(t, cf, afterStart)

	if got := outcome.UnappliedHomeFiles; !slices.Equal(got, []string{gitconfigFile}) {
		t.Errorf("UnappliedHomeFiles = %q, want the changed file", got)
	}
}

// A removal this run's provisioning applied — it deleted the path from the VM
// or another source now writes it — leaves the VM holding what the host wants,
// so it is not unapplied; a removal it did not apply is.
func TestHomeFilesChangedSinceOmitsRemovalsProvisioningApplied(t *testing.T) {
	written := map[string]string{gitconfigFile: "a digest"}
	for name, tc := range map[string]struct {
		removed []string
		cf      *ConfigFiles
		want    []string
	}{
		"deleted-from-vm":       {removed: []string{gitconfigFile}, cf: &ConfigFiles{}, want: nil},
		"marked-but-left-in-vm": {cf: &ConfigFiles{Remove: []string{gitconfigFile}}, want: []string{gitconfigFile}},
		"drop-in-copy":          {cf: &ConfigFiles{Provisioned: map[string][]byte{gitconfigFile: {}}}, want: nil},
		"mirror":                {cf: &ConfigFiles{Mirror: map[string][]byte{gitconfigFile: {}}}, want: nil},
		"left-in-vm":            {cf: &ConfigFiles{}, want: []string{gitconfigFile}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := homeFilesChangedSince(tc.cf, tc.removed, written); !slices.Equal(got, tc.want) {
				t.Errorf("homeFilesChangedSince() = %q, want %q", got, tc.want)
			}
		})
	}
}

// planRead fakes the sandbox reads the plan makes: the record path returns
// record's content and every home target listed returns its content, both
// readable; everything else reads as absent.
func planRead(record []byte, homeContents map[string][]byte) func(string) ([]byte, bool) {
	return func(path string) ([]byte, bool) {
		if path == writtenHomeFilesPath {
			return record, true
		}
		if content, ok := homeContents[path]; ok {
			return content, true
		}
		return nil, true
	}
}

// TestPlanHomeFilesSelectsTheRunWrites pins the planned-writes selection: a
// record of this VM start plans none of the declared home files and carries
// its digests, an absent or unreadable record plans every declared file with
// the record to store, and a keep-login target holding a renewing login stays
// out of the plan.
func TestPlanHomeFilesSelectsTheRunWrites(t *testing.T) {
	cf := homeConfigFiles(map[string]string{gitconfigFile: "a"})
	digests := homeFileDigests(cf)
	record, _ := json.Marshal(digests)

	t.Run("without a record every declared file is planned", func(t *testing.T) {
		planned := planHomeFiles(planRead(nil, nil), cf)
		if diff := cmp.Diff(cf.HomeFiles, planned.toWrite); diff != "" {
			t.Errorf("toWrite (-want +got):\n%s", diff)
		}
		if string(planned.record) != string(record) {
			t.Errorf("record = %q, want %q", planned.record, record)
		}
		if planned.written != nil {
			t.Errorf("written = %v, want nil: no record exists to compare against", planned.written)
		}
	})

	t.Run("a record the start has plans none of the files", func(t *testing.T) {
		planned := planHomeFiles(planRead(record, nil), cf)
		if len(planned.toWrite) != 0 {
			t.Errorf("toWrite = %v, want none: the start wrote the files", planned.toWrite)
		}
		if planned.record != nil {
			t.Errorf("record = %q, want none: the record exists", planned.record)
		}
		if diff := cmp.Diff(digests, planned.written); diff != "" {
			t.Errorf("written (-want +got):\n%s", diff)
		}
	})

	t.Run("an unreadable record plans the files like its absence", func(t *testing.T) {
		planned := planHomeFiles(planRead([]byte("not json"), nil), cf)
		if diff := cmp.Diff(cf.HomeFiles, planned.toWrite); diff != "" {
			t.Errorf("toWrite (-want +got):\n%s", diff)
		}
		if planned.written != nil {
			t.Errorf("written = %v, want nil", planned.written)
		}
	})

	t.Run("a keep-login target holding a renewing login is not planned", func(t *testing.T) {
		const login = `{"refresh_token":"keep-me"}`
		loginCf := homeConfigFiles(map[string]string{gitconfigFile: login})
		loginCf.KeepLogin = map[string]bool{gitconfigFile: true}
		planned := planHomeFiles(planRead(nil, map[string][]byte{gitconfigFile: []byte(login)}), loginCf)
		if len(planned.toWrite) != 0 {
			t.Errorf("toWrite = %v, want none: the target holds a renewing login", planned.toWrite)
		}
		if planned.record == nil {
			t.Error("record = nil, want the record the run stores once it writes")
		}
	})
}

// TestPlannedHomeFilesUnapplied pins the unapplied naming: a plan without a
// record names nothing — the run writes every home file — while a plan with
// the record's digests names and reports the home files whose host content,
// mode or keep-login flag changed or was removed, unless this run applied the
// removal.
func TestPlannedHomeFilesUnapplied(t *testing.T) {
	cf := homeConfigFiles(map[string]string{gitconfigFile: "a"})
	written := homeFileDigests(cf)

	t.Run("without record digests nothing is named", func(t *testing.T) {
		ui := testLogger(t)
		var planned plannedHomeFiles
		if got := planned.unapplied(cf, nil, ui); got != nil {
			t.Errorf("unapplied = %v, want nil", got)
		}
		if len(ui.InfoCalls) != 0 {
			t.Errorf("info = %v, want none", ui.InfoCalls)
		}
	})

	t.Run("a changed host file is named and reported", func(t *testing.T) {
		ui := testLogger(t)
		changed := homeConfigFiles(map[string]string{gitconfigFile: "b"})
		planned := plannedHomeFiles{toWrite: nil, record: nil, written: written}
		got := planned.unapplied(changed, nil, ui)
		if !slices.Equal(got, []string{gitconfigFile}) {
			t.Errorf("unapplied = %v, want the changed file", got)
		}
		if len(ui.InfoCalls) != 1 || !strings.HasSuffix(ui.InfoCalls[0], ": .gitconfig") {
			t.Errorf("info = %v, want one naming the file", ui.InfoCalls)
		}
	})

	t.Run("a removal this run applied is not named", func(t *testing.T) {
		ui := testLogger(t)
		removedCf := homeConfigFiles(nil)
		removedCf.Remove = []string{gitconfigFile}
		planned := plannedHomeFiles{toWrite: nil, record: nil, written: maps.Clone(written)}
		if got := planned.unapplied(removedCf, []string{gitconfigFile}, ui); got != nil {
			t.Errorf("unapplied = %v, want none: the removal was applied", got)
		}
		if len(ui.InfoCalls) != 0 {
			t.Errorf("info = %v, want none", ui.InfoCalls)
		}
	})
}

// A failed provisioning after the home-file comparison still reports the
// unapplied files it found, while never reporting the home as provisioned.
func TestProvisionOutcomeKeepsUnappliedHomeFilesWhenALaterWriteFails(t *testing.T) {
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), nil)

	changed := homeConfigFiles(map[string]string{gitconfigFile: "b"})
	changed.Mirror = map[string][]byte{"/home/dev/mirror/file": []byte("m")}
	fs := pathFailingFS{TestFS: newProvisionTestFS(afterStart), failPath: "/home/dev/mirror"}

	outcome, err := Provision(
		context.Background(), &msbtest.MockSandbox{FSValue_: fs}, changed, testLogger(t),
	)

	if err == nil {
		t.Fatal("Provision succeeded, want the mirror failure")
	}
	if outcome.HomeProvisioned {
		t.Error("HomeProvisioned = true after a failed provisioning")
	}
	if outcome.LauncherHomeFiles != nil {
		t.Errorf("LauncherHomeFiles = %q, want none after a failed provisioning", outcome.LauncherHomeFiles)
	}
	if !slices.Equal(outcome.UnappliedHomeFiles, []string{gitconfigFile}) {
		t.Errorf("UnappliedHomeFiles = %q, want the changed file", outcome.UnappliedHomeFiles)
	}
	if outcome.RefusedBeforeWrite {
		t.Error("RefusedBeforeWrite = true; the failure came after the plan's writes")
	}
}

// A file the home does not hold as the host has it is not what the launcher
// provisioned, which learn mode compares against.
func TestLauncherHomeFilesOmitHomeFilesChangedSinceTheVMStarted(t *testing.T) {
	both := map[string]string{gitconfigFile: "a", sshConfigFile: "a"}
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(both), nil)
	cf := homeConfigFiles(map[string]string{gitconfigFile: "b", sshConfigFile: "a"})
	outcome, _, _ := provisionWithOutcome(t, cf, afterStart)

	want := map[string][]byte{sshConfigFile: []byte("a")}
	if !outcome.HomeProvisioned || cmp.Diff(want, outcome.LauncherHomeFiles) != "" {
		t.Errorf(
			"LauncherHomeFiles, HomeProvisioned = %q, %v; want %q, true (-want +got):\n%s",
			outcome.LauncherHomeFiles, outcome.HomeProvisioned, want, cmp.Diff(want, outcome.LauncherHomeFiles),
		)
	}
}

func TestProvisionWritesHomeFilesAgainAfterAFailure(t *testing.T) {
	cf := homeConfigFiles(map[string]string{gitconfigFile: "a"})
	cf.Mirror = map[string][]byte{"/home/dev/mirror/file": []byte("m")}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: pathFailingFS{TestFS: fs, failPath: "/home/dev/mirror"}}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err == nil {
		t.Fatal("Provision succeeded, want the mirror failure")
	}

	if fs.Writes[writtenHomeFilesPath] != nil {
		t.Error("a failed provisioning recorded its home files as written")
	}
}

func TestProvisionReportsARecordItCannotWrite(t *testing.T) {
	fs := writeFailingFS{TestFS: newProvisionTestFS(nil), failPath: writtenHomeFilesPath}
	cf := homeConfigFiles(nil)

	outcome, err := Provision(context.Background(), &msbtest.MockSandbox{FSValue_: fs}, cf, testLogger(t))

	if !errors.Is(err, errWriteBoom) {
		t.Errorf("Provision error = %v, want the failed record", err)
	}
	if outcome.HomeProvisioned {
		t.Error("an unrecorded provisioning counts as provisioned")
	}
	if outcome.LauncherHomeFiles != nil {
		t.Errorf("LauncherHomeFiles = %q, want none for an unrecorded provisioning", outcome.LauncherHomeFiles)
	}
}

func TestProvisionWritesHomeFilesOverAnUnreadableRecord(t *testing.T) {
	writes, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}),
		map[string][]byte{writtenHomeFilesPath: []byte("not json")})

	if string(writes[gitconfigFile]) != "a" {
		t.Errorf("writes = %q, want the home file", writes)
	}
}

// symlinkedHomeResolutions stages the resolution answers of a home file the VM
// replaced with a symlink into /workspace — and of the record path, which the
// VM since made point there too — while its parent and /tmp resolve on
// themselves, what a healthy VM answers for them. The record's own staged
// resolution into /workspace keeps an unjudged record-write from mattering: an
// attach writes none of them.
func symlinkedHomeResolutions(gitconfigSymlink pathResolution) map[string]pathResolution {
	return map[string]pathResolution{
		"/workspace":         {resolved: "/workspace"},
		"/home/dev":          {resolved: "/home/dev"},
		gitconfigFile:        gitconfigSymlink,
		writtenHomeFilesPath: {resolved: "/workspace/victim", symlink: writtenHomeFilesPath},
		"/tmp":               {resolved: "/tmp"},
	}
}

// TestProvisionKeepsAnAttachHomeFileTheVMSymlinkedIntoAMount pins the planned
// home writes: the record of this VM start selects what the pass writes, so an
// attach plans no home write and does not stop on a symlink that meanwhile
// replaced a provisioned file — the VM's change of it stays until the next
// start — while an unreadable record plans every home file and still stops the
// pass on that symlink.
func TestProvisionKeepsAnAttachHomeFileTheVMSymlinkedIntoAMount(t *testing.T) {
	symlinked := symlinkedHomeResolutions(
		pathResolution{resolved: "/workspace/.gitconfig", symlink: gitconfigFile},
	)
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), nil)
	cf := homeConfigFiles(map[string]string{gitconfigFile: "a"})

	t.Run("a running VM keeps the home file its symlink meanwhile replaced", func(t *testing.T) {
		fs := newProvisionTestFS(afterStart)
		outcome, err := Provision(
			context.Background(),
			resolutionSandbox(fs, symlinked),
			cf,
			testLogger(t),
		)
		if err != nil {
			t.Fatalf("Provision error = %v, want the attach to keep the symlinked file", err)
		}
		if len(fs.Writes) != 0 {
			t.Errorf("writes = %v, want none: the attach plans no home-file write", fs.Writes)
		}
		if len(fs.Removed) != 0 {
			t.Errorf("removed = %v, want none on the attach", fs.Removed)
		}
		if got := outcome.UnappliedHomeFiles; len(got) != 0 {
			t.Errorf("UnappliedHomeFiles = %v, want none: the VM holds what the record holds", got)
		}
	})

	t.Run("an unreadable record still plans the file and stops on its symlink", func(t *testing.T) {
		files := maps.Clone(afterStart)
		files[writtenHomeFilesPath] = []byte("not json")
		_, err := Provision(
			context.Background(),
			resolutionSandbox(newProvisionTestFS(files), symlinked),
			cf,
			testLogger(t),
		)
		if !errors.Is(err, ErrMountConflict) {
			t.Fatalf("Provision error = %v, want the conflict the planned home write still stops on", err)
		}
	})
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
	if slices.Contains(cf.Remove, "") {
		t.Errorf("Remove = %q, want no empty path", cf.Remove)
	}
	for target := range cf.HomeFiles {
		if slices.Contains(cf.Remove, target) {
			t.Errorf("Remove = %v, must not contain the home target %s", cf.Remove, target)
		}
	}
}

// The host removed a home: entry whose target is a stale config file, so the
// real loader marks the target for removal and Provision deletes it from the VM
// before comparing the written record. The removal is applied: the attach
// neither names the file nor counts it as unapplied.
func TestProvisionDoesNotNameAHomeFileRemovalItApplied(t *testing.T) {
	hostHome := t.TempDir()
	configpathstest.WithMockConfigPaths(t)
	userDir := configpathstest.CreateDir(configpaths.Get().UserConfigDir())
	testutil.WriteFile(t, userDir, "config.yaml",
		"home:\n  .config/opencode/opencode.json: opencode.json\n")
	testutil.WriteFile(t, userDir, "opencode.json", "{}")
	loadUI := termiotest.NewTestMock(t)
	load := func() *ConfigFiles {
		t.Helper()
		cf, err := LoadConfigFilesForHost(agent.Resolve(opencodeTestAgent()), "", hostHome, VMHomeDir, &loadUI, false)
		if err != nil {
			t.Fatalf("LoadConfigFilesForHost: %v", err)
		}
		return cf
	}

	// The VM start writes the home file and records its digest.
	afterStart, _ := provisionAndCollect(t, load(), nil)

	// The host removes the home: entry; the target is now a stale config file.
	testutil.WriteFile(t, userDir, "config.yaml", "")
	attached := load()

	fs := newProvisionTestFS(afterStart)
	ui := testLogger(t)
	outcome, err := Provision(context.Background(), &msbtest.MockSandbox{FSValue_: fs}, attached, ui)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}

	const target = "/home/dev/.config/opencode/opencode.json"
	if !slices.Contains(fs.Removed, target) {
		t.Errorf("Removed = %v, want the stale target %s removed from the VM", fs.Removed, target)
	}
	if got := outcome.UnappliedHomeFiles; len(got) != 0 {
		t.Errorf("UnappliedHomeFiles = %q, want none: provisioning applied the removal", got)
	}
	if len(ui.InfoCalls) != 0 {
		t.Errorf("messages = %v, want none for a removal provisioning applied", ui.InfoCalls)
	}
}

// A removal that failed leaves the file in the VM, so provisioning did not
// apply it: the attach still names it.
func TestProvisionNamesAHomeFileRemovalThatFailed(t *testing.T) {
	afterStart, _ := provisionAndCollect(t, homeConfigFiles(map[string]string{gitconfigFile: "a"}), nil)

	changed := homeConfigFiles(nil)
	changed.Remove = []string{gitconfigFile}
	fs := removeFailingFS{TestFS: newProvisionTestFS(afterStart), failPath: gitconfigFile}
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

	outcome, err := Provision(context.Background(), sb, changed, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if got := outcome.UnappliedHomeFiles; !slices.Equal(got, []string{gitconfigFile}) {
		t.Errorf("UnappliedHomeFiles = %q, want the file the VM still holds", got)
	}
}

func TestProvisionWritesHomeFilesAgainAfterTheyAreForgotten(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{writtenHomeFilesPath: []byte("{}")})
	sb := &msbtest.MockSandbox{FSValue_: fs}

	if err := ForgetWrittenHomeFiles(context.Background(), sb); err != nil {
		t.Fatalf("ForgetWrittenHomeFiles: %v", err)
	}
	if _, err := Provision(context.Background(), sb, homeConfigFiles(map[string]string{gitconfigFile: "b"}),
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

func TestBootSetupDoneReportsMissingThenPresent(t *testing.T) {
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs}

	done, err := BootSetupDone(context.Background(), sb)
	if err != nil || done {
		t.Fatalf("BootSetupDone on a fresh VM = (%v, %v), want false/nil", done, err)
	}
	if err := MarkBootSetupDone(context.Background(), sb); err != nil {
		t.Fatalf("MarkBootSetupDone: %v", err)
	}
	if fs.Writes[bootSetupDonePath] == nil {
		t.Errorf("writes = %q, want the boot-setup marker", fs.Writes)
	}
	fs.Contents[bootSetupDonePath] = fs.Writes[bootSetupDonePath]
	done, err = BootSetupDone(context.Background(), sb)
	if err != nil || !done {
		t.Errorf("BootSetupDone after mark = (%v, %v), want true/nil", done, err)
	}
}

func TestBootSetupDoneReportsAReadError(t *testing.T) {
	readErr := errors.New("read failed")
	fs := newProvisionTestFS(map[string][]byte{bootSetupDonePath: []byte("done\n")})
	fs.ReadErr = readErr

	done, err := BootSetupDone(context.Background(), &msbtest.MockSandbox{FSValue_: fs})
	if done {
		t.Error("BootSetupDone = true on a read error, want false")
	}
	if !errors.Is(err, readErr) {
		t.Errorf("BootSetupDone error = %v, want the read failure", err)
	}
}

func TestMarkBootSetupDoneReportsAWriteError(t *testing.T) {
	fs := writeFailingFS{TestFS: newProvisionTestFS(nil), failPath: bootSetupDonePath}

	err := MarkBootSetupDone(context.Background(), &msbtest.MockSandbox{FSValue_: fs})
	if !errors.Is(err, errWriteBoom) {
		t.Errorf("MarkBootSetupDone error = %v, want the write failure", err)
	}
}

type bootMarkerExistsFailingFS struct {
	*msbtest.TestFS

	cause error
}

func (f bootMarkerExistsFailingFS) Exists(ctx context.Context, path string) (bool, error) {
	if path == bootSetupDonePath {
		return false, f.cause
	}
	return f.TestFS.Exists(ctx, path)
}

func TestBootSetupDoneReportsAnExistsError(t *testing.T) {
	cause := errors.New("exists boom")
	fs := bootMarkerExistsFailingFS{TestFS: newProvisionTestFS(nil), cause: cause}
	sb := &msbtest.MockSandbox{FSValue_: fs}

	done, err := BootSetupDone(context.Background(), sb)
	if done {
		t.Error("BootSetupDone = true on an Exists error, want false")
	}
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "exists boom") {
		t.Errorf("BootSetupDone error = %v, want the wrapped Exists failure", err)
	}
}
