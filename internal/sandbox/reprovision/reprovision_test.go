package reprovision

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	cmp "github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/sandbox/guest"
	"github.com/inoio/agents-sandbox/internal/sandbox/guesthelper"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb/msbtest"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// testLogger returns a logger for Provision. These tests pin the write and
// removal behavior, not the removal log line.
func testLogger(t *testing.T) *termiotest.Mock {
	t.Helper()
	ui := termiotest.NewTestMock(t)
	return &ui
}

func TestProvisionReturnsTheExplicitHomeOutcome(t *testing.T) {
	cf := &ConfigFiles{
		HasSnippets: true,
		Merged:      []byte("{\n  \"model\": \"x\"\n}\n"),
		MergedPath:  opencodeMergedPath,
		HomeFiles:   map[string][]byte{gitconfigFile: []byte("a")},
		Modes:       map[string]os.FileMode{gitconfigFile: 0o600},
	}
	fs := newProvisionTestFS(nil)

	outcome, err := Provision(context.Background(), &msbtest.MockSandbox{FSValue_: fs}, cf, testLogger(t))
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !outcome.HomeProvisioned {
		t.Error("HomeProvisioned = false after a successful provisioning")
	}
	want := map[string][]byte{
		gitconfigFile:      []byte("a"),
		opencodeMergedPath: []byte("{\n  \"model\": \"x\"\n}\n"),
	}
	if diff := cmp.Diff(want, outcome.LauncherHomeFiles); diff != "" {
		t.Errorf("LauncherHomeFiles (-want +got):\n%s", diff)
	}
	if len(outcome.UnappliedHomeFiles) != 0 {
		t.Errorf("UnappliedHomeFiles = %q, want none", outcome.UnappliedHomeFiles)
	}
}

func TestProvisionWritesOpenCodeAndHomeFiles(t *testing.T) {
	cf := &ConfigFiles{
		HasSnippets: true,
		Merged:      []byte("{\n  \"model\": \"x\"\n}\n"),
		MergedPath:  opencodeMergedPath,
		HomeFiles: map[string][]byte{
			"/home/dev/.config/tool/cfg.toml": []byte("k=v\n"),
		},
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs}
	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if fs.Writes[opencodeMergedPath] == nil {
		t.Error("expected opencode.json to be written")
	}
	if fs.Writes["/home/dev/.config/tool/cfg.toml"] == nil {
		t.Error("expected home file to be written")
	}
}

func TestProvisionRequiresGuestHelperBeforeMutatingState(t *testing.T) {
	stale := "/home/dev/.config/opencode/stale.json"
	cf := &ConfigFiles{
		Remove:     []string{stale},
		HomeFiles:  map[string][]byte{"/home/dev/.config/opencode/new.json": []byte("{}")},
		MergedPath: opencodeMergedPath,
	}
	fs := msbtest.NewTestFS(map[string][]byte{stale: []byte("{}")})
	sb := &msbtest.MockSandbox{FSValue_: fs}

	outcome, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, guesthelper.ErrHelperMissing) {
		t.Fatalf("Provision error = %v, want helper-missing failure", err)
	}
	if len(fs.Writes) != 0 || len(fs.Mkdirs) != 0 || len(fs.Removed) != 0 {
		t.Errorf("Provision mutated state without the helper: writes %v, mkdirs %v, removed %v",
			fs.Writes, fs.Mkdirs, fs.Removed)
	}
	if outcome.HomeProvisioned || outcome.LauncherHomeFiles != nil || outcome.UnappliedHomeFiles != nil {
		t.Errorf(
			"outcome = %+v, want the zero outcome after the helper preflight failed",
			outcome,
		)
	}
}

func TestProvisionNoSnippetsSkipsOpenCode(t *testing.T) {
	cf := &ConfigFiles{Merged: nil, HomeFiles: map[string][]byte{}}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs}
	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, ok := fs.Writes[opencodeMergedPath]; ok {
		t.Error("did not expect opencode.json when HasSnippets=false")
	}
}

// TestProvisionChownsHomeFiles verifies that Provision writes the home files and
// the merged opencode config, then chowns every provisioned path to dev:dev so
// the files are readable by the runtime user.
func TestProvisionChownsHomeFiles(t *testing.T) {
	cf := &ConfigFiles{
		HasSnippets: true,
		Merged:      []byte(`{"model":"x"}`),
		MergedPath:  opencodeMergedPath,
		HomeFiles: map[string][]byte{
			"/home/dev/.gitconfig":            []byte("user.name=X\n"),
			"/home/dev/.config/tool/cfg.toml": []byte("k=v\n"),
		},
		Modes: map[string]os.FileMode{"/home/dev/.gitconfig": 0o755},
	}
	fs := newProvisionTestFS(nil)
	var calls []string
	var execCalls []string
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &calls, ExecCalls: &execCalls}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	for path := range cf.HomeFiles {
		if _, ok := fs.Writes[path]; !ok {
			t.Errorf("home file %s was not written", path)
		}
	}
	if _, ok := fs.Writes[opencodeMergedPath]; !ok {
		t.Error("opencode config was not written")
	}

	if len(calls) != 0 {
		t.Fatalf("expected no shell calls, got %d: %v", len(calls), calls)
	}
	var chownCalls []string
	for _, call := range execCalls {
		if strings.HasPrefix(call, guest.HelperPath+" chown --recursive ") {
			chownCalls = append(chownCalls, call)
		}
	}
	if len(chownCalls) != 1 {
		t.Fatalf("expected 1 chown helper call, got %d: %v", len(chownCalls), execCalls)
	}
	wantChown := guest.HelperPath + " chown --recursive dev:dev /home /home/dev /home/dev/.config /home/dev/.config/opencode " +
		"/home/dev/.config/opencode/opencode.jsonc /home/dev/.config/tool /home/dev/.config/tool/cfg.toml " +
		"/home/dev/.gitconfig"
	if chownCalls[0] != wantChown {
		t.Errorf("chown call = %q, want %q", chownCalls[0], wantChown)
	}
	if !slices.Contains(execCalls, guest.HelperPath+" chmod 0755 /home/dev/.gitconfig") {
		t.Errorf("exec calls = %v, want home-file chmod", execCalls)
	}
}

// TestProvisionBatchesChmodByMode pins that files sharing a mode are chmodded
// with one exec per mode instead of one exec per file.
func TestProvisionBatchesChmodByMode(t *testing.T) {
	mode0644Paths := []string{
		"/home/dev/.config/opencode/one.json",
		"/home/dev/.config/opencode/two.json",
	}
	mode0755Paths := []string{
		"/home/dev/.config/opencode/bin/one",
		"/home/dev/.config/opencode/bin/two",
	}
	unmodedPath := "/home/dev/.config/opencode/plain.json"
	provisioned := map[string][]byte{}
	modes := map[string]os.FileMode{}
	for _, p := range mode0644Paths {
		provisioned[p] = []byte("x")
		modes[p] = 0o644
	}
	for _, p := range mode0755Paths {
		provisioned[p] = []byte("x")
		modes[p] = 0o755
	}
	provisioned[unmodedPath] = []byte("x")
	cf := &ConfigFiles{Provisioned: provisioned, Modes: modes}
	var execCalls []string
	sb := &msbtest.MockSandbox{FSValue_: newProvisionTestFS(nil), ExecCalls: &execCalls}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	var chmodCalls [][]string
	for _, call := range execCalls {
		if strings.HasPrefix(call, guest.HelperPath+" chmod ") {
			chmodCalls = append(chmodCalls, strings.Fields(call))
		}
	}
	if len(chmodCalls) != 2 {
		t.Fatalf("chmod calls = %v, want one per mode (2)", chmodCalls)
	}
	wantByMode := map[string][]string{"0644": mode0644Paths, "0755": mode0755Paths}
	for _, call := range chmodCalls {
		mode := call[2]
		want, ok := wantByMode[mode]
		if !ok {
			t.Errorf("unexpected chmod mode %q in %v", mode, call)
			continue
		}
		got := append([]string(nil), call[3:]...)
		wantSorted := append([]string(nil), want...)
		slices.Sort(got)
		slices.Sort(wantSorted)
		if diff := cmp.Diff(wantSorted, got, cmpopts.EquateEmpty()); diff != "" {
			t.Errorf("chmod %s paths = %v, want %v (-want +got):\n%s", mode, got, want, diff)
		}
		delete(wantByMode, mode)
	}
	if len(wantByMode) != 0 {
		t.Errorf("missing chmod calls for modes %v", wantByMode)
	}
	for _, call := range chmodCalls {
		if slices.Contains(call, unmodedPath) {
			t.Errorf("chmod %v included the file without a configured mode", call)
		}
	}
}

// failAfterWritesFS fails any write after a fixed number of successful ones, so
// a group write can fail with earlier files already written.
type failAfterWritesFS struct {
	*msbtest.TestFS

	remaining int
	err       error
}

func (f *failAfterWritesFS) Write(ctx context.Context, path string, data []byte) error {
	if f.remaining == 0 {
		return f.err
	}
	f.remaining--
	return f.TestFS.Write(ctx, path, data)
}

// TestWriteFileGroupAppliesModesBeforeAWriteFailure pins that files written
// before a later write fails still get their configured mode, so a failed group
// cannot leave an already-written secret file with the SDK's default mode.
func TestWriteFileGroupAppliesModesBeforeAWriteFailure(t *testing.T) {
	first := "/home/dev/.config/opencode/one.json"
	second := "/home/dev/.config/opencode/two.json"
	writeErr := errors.New("disk full")
	fs := &failAfterWritesFS{
		TestFS:    newProvisionTestFS(nil),
		remaining: 1,
		err:       writeErr,
	}
	var execCalls []string
	sb := &msbtest.MockSandbox{ExecCalls: &execCalls}
	files := map[string][]byte{first: []byte("one"), second: []byte("two")}
	modes := map[string]os.FileMode{first: 0o600, second: 0o600}

	written, err := writeFileGroup(context.Background(), sb, fs, files, modes, "config")
	if !errors.Is(err, writeErr) {
		t.Fatalf("writeFileGroup error = %v, want the write failure", err)
	}
	var writtenFiles []string
	for _, path := range written {
		if _, ok := files[path]; ok {
			writtenFiles = append(writtenFiles, path)
		}
	}
	if len(writtenFiles) != 1 {
		t.Fatalf("written files = %v, want exactly the file written before the failure", writtenFiles)
	}
	wantPath := writtenFiles[0]
	var chmodCalls [][]string
	for _, call := range execCalls {
		if strings.HasPrefix(call, guest.HelperPath+" chmod ") {
			chmodCalls = append(chmodCalls, strings.Fields(call))
		}
	}
	if len(chmodCalls) != 1 {
		t.Fatalf("chmod calls = %v, want one for the file written before the failure", chmodCalls)
	}
	if got := chmodCalls[0]; got[2] != "0600" || len(got) != 4 || got[3] != wantPath {
		t.Errorf("chmod call = %v, want 0600 %s", got, wantPath)
	}
}

func TestProvisionReturnsHomeChmodError(t *testing.T) {
	path := "/home/dev/.gitconfig"
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{path: []byte("user.name=X\n")},
		Modes:     map[string]os.FileMode{path: 0o755},
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{
		FSValue_: fs,
		ExecOut: map[string]msb.ShellResult{
			guest.HelperPath + " chmod 0755 " + path: msbtest.NewTestResult(false, 1, "", "chmod failed", nil),
		},
	}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err == nil || !strings.Contains(err.Error(), "chmod home file") {
		t.Fatalf("Provision error = %v, want home-file chmod error", err)
	}
}

// TestProvisionNoFilesSkipsChown verifies that Provision does not run a chown
// when there are no files to provision.
func TestProvisionNoFilesSkipsChown(t *testing.T) {
	var shellCalls, execCalls []string
	sb := &msbtest.MockSandbox{
		FSValue_:   newProvisionTestFS(nil),
		ShellCalls: &shellCalls,
		ExecCalls:  &execCalls,
	}
	if _, err := Provision(context.Background(), sb, &ConfigFiles{}, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if len(shellCalls) != 0 || len(execCalls) != 0 {
		t.Errorf("calls = shell %v, exec %v; want none", shellCalls, execCalls)
	}
}

// TestProvisionJoinsErrors verifies that when a write fails and the deferred
// chown also fails, both errors are surfaced via errors.Join.
func TestProvisionJoinsErrors(t *testing.T) {
	writeErr := errors.New("write boom")
	chownErr := errors.New("chown boom")
	cf := &ConfigFiles{HomeFiles: map[string][]byte{"/home/dev/.gitconfig": []byte("x\n")}}
	fs := newProvisionTestFS(map[string][]byte{guest.HelperPath: []byte("helper")})
	fs.WriteErr = writeErr
	sb := &failingExecSandbox{
		MockSandbox: &msbtest.MockSandbox{FSValue_: fs},
		verb:        "chown",
		err:         chownErr,
	}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, writeErr) {
		t.Errorf("Provision error does not wrap write error: %v", err)
	}
	if !errors.Is(err, chownErr) {
		t.Errorf("Provision error does not wrap chown error: %v", err)
	}
}

type failingExecSandbox struct {
	*msbtest.MockSandbox

	verb string
	err  error
}

func (s *failingExecSandbox) Exec(
	ctx context.Context,
	command string,
	args []string,
	req msb.ExecRequest,
) (msb.ShellResult, error) {
	if command == guest.HelperPath && len(args) > 0 && args[0] == s.verb {
		return nil, s.err
	}
	return s.MockSandbox.Exec(ctx, command, args, req)
}

func TestProvisionRemovesTheRetiredPathsFromTheVM(t *testing.T) {
	serviceFile := "/home/dev/.config/opencode/service.json"
	fs := newProvisionTestFS(map[string][]byte{serviceFile: []byte(`{"password":"host"}`)})
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}
	cf := &ConfigFiles{Retired: []string{serviceFile}}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if diff := cmp.Diff([]string{serviceFile}, fs.Removed, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("Removed = %v, want %s (-want +got):\n%s", fs.Removed, serviceFile, diff)
	}
}

// TestProvisionRemovesStalePaths verifies that Provision removes the marked
// stale paths before writing the merged config.
func TestProvisionRemovesStalePaths(t *testing.T) {
	cf := &ConfigFiles{
		HasSnippets: true,
		Merged:      []byte(`{"model":"x"}`),
		MergedPath:  opencodeMergedPath,
		Remove: configFileFamilyPaths(
			opencodeMergedPath,
			resolveConfigSubject(agent.Resolve(opencodeTestAgent()), VMHomeDir).familyNames,
		),
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}
	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if len(fs.Removed) != len(cf.Remove) {
		t.Fatalf("expected %d removals, got %v", len(cf.Remove), fs.Removed)
	}
	for i, p := range cf.Remove {
		if i >= len(fs.Removed) || fs.Removed[i] != p {
			t.Errorf("Remove order = %v, want %v", fs.Removed, cf.Remove)
			break
		}
	}
	if fs.Writes[opencodeMergedPath] == nil {
		t.Error("expected merged config written after removal")
	}
}

func TestProvisionLeavesCleanupPathsInBindMountsUntouched(t *testing.T) {
	const bindMount = "/home/dev/.config/opencode"
	sibling := bindMount + "/config.json"
	retired := bindMount + "/service.json"
	nearby := "/home/dev/.config/opencode-old/stale.json"
	fs := newProvisionTestFS(map[string][]byte{
		sibling: []byte(`{"host":"sibling"}`),
		retired: []byte(`{"host":"retired"}`),
		nearby:  []byte(`{"host":"nearby"}`),
	})
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}
	cf := &ConfigFiles{
		BindMountTargets: []string{bindMount},
		Remove:           []string{sibling, nearby},
		Retired:          []string{retired},
	}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}

	if diff := cmp.Diff([]string{nearby}, fs.Removed, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("removed = %v, want only the path outside the bind mount (-want +got):\n%s", fs.Removed, diff)
	}
	for path, want := range map[string]string{
		sibling: `{"host":"sibling"}`,
		retired: `{"host":"retired"}`,
	} {
		if got := string(fs.Contents[path]); got != want {
			t.Errorf("%s = %q, want mounted file %q unchanged", path, got, want)
		}
	}
}

func TestIsMountedPath(t *testing.T) {
	const bindMount = "/home/dev/.config/opencode"
	for _, test := range []struct {
		name string
		path string
		want bool
	}{
		{name: "empty", path: "", want: false},
		{name: "target", path: bindMount, want: true},
		{name: "descendant", path: bindMount + "/opencode.json", want: true},
		{name: "prefix sibling", path: bindMount + "-old/opencode.json", want: false},
		{name: "parent", path: filepath.Dir(bindMount), want: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := isMountedPath(test.path, []string{bindMount}); got != test.want {
				t.Errorf("isMountedPath(%q) = %t, want %t", test.path, got, test.want)
			}
		})
	}
}

// TestProvisionWritesProvisioned verifies that Provision writes the default
// drop-in copy just like home files.
func TestProvisionWritesProvisioned(t *testing.T) {
	cf := &ConfigFiles{
		Provisioned: map[string][]byte{
			"/home/dev/.config/opencode/opencode.json":  []byte(`{"a":1}`),
			"/home/dev/.local/share/opencode/auth.json": []byte(`{"t":"x"}`),
		},
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}
	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	for p := range cf.Provisioned {
		if _, ok := fs.Writes[p]; !ok {
			t.Errorf("provisioned file %s was not written", p)
		}
	}
}

func TestProvisionAppliesProvisionedFileMode(t *testing.T) {
	path := "/home/dev/.config/opencode/bin/launcher"
	cf := &ConfigFiles{
		Provisioned: map[string][]byte{path: []byte("#!/bin/sh\n")},
		Modes:       map[string]os.FileMode{path: 0o755},
	}
	fs := newProvisionTestFS(nil)
	var execCalls []string
	sb := &msbtest.MockSandbox{
		FSValue_:  fs,
		ExecCalls: &execCalls,
	}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if !slices.Contains(execCalls, guest.HelperPath+" chmod 0755 "+path) {
		t.Errorf("exec calls = %v, want chmod for %s", execCalls, path)
	}
}

func TestProvisionReturnsChmodError(t *testing.T) {
	path := "/home/dev/.config/opencode/bin/launcher"
	cf := &ConfigFiles{
		Provisioned: map[string][]byte{path: []byte("#!/bin/sh\n")},
		Modes:       map[string]os.FileMode{path: 0o755},
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{
		FSValue_: fs,
		ExecOut: map[string]msb.ShellResult{
			guest.HelperPath + " chmod 0755 " + path: msbtest.NewTestResult(false, 1, "", "chmod failed", nil),
		},
	}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err == nil || !strings.Contains(err.Error(), "chmod") {
		t.Fatalf("Provision error = %v, want chmod error", err)
	}
}

func TestProvisionReturnsChmodExecError(t *testing.T) {
	path := "/home/dev/.config/opencode/bin/launcher"
	wantErr := errors.New("exec failed")
	cf := &ConfigFiles{
		Provisioned: map[string][]byte{path: []byte("#!/bin/sh\n")},
		Modes:       map[string]os.FileMode{path: 0o755},
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{FSValue_: fs, ExecErr: wantErr}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, wantErr) {
		t.Fatalf("Provision error = %v, want %v", err, wantErr)
	}
}

func TestProvisionReturnsMirrorChmodError(t *testing.T) {
	path := "/home/dev/.config/opencode/bin/launcher"
	cf := &ConfigFiles{
		Mirror: map[string][]byte{path: []byte("#!/bin/sh\n")},
		Modes:  map[string]os.FileMode{path: 0o755},
	}
	fs := newProvisionTestFS(nil)
	sb := &msbtest.MockSandbox{
		FSValue_: fs,
		ExecOut: map[string]msb.ShellResult{
			guest.HelperPath + " chmod 0755 " + path: msbtest.NewTestResult(false, 1, "", "chmod failed", nil),
		},
	}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if err == nil || !strings.Contains(err.Error(), "chmod mirror file") {
		t.Fatalf("Provision error = %v, want mirror-file chmod error", err)
	}
}

// TestProvisionWritesMirror verifies that Provision writes the verbatim mirror
// files just like home files and drop-in copies.
func TestProvisionWritesMirror(t *testing.T) {
	launcherPath := "/home/dev/.config/opencode/bin/launcher"
	cf := &ConfigFiles{
		Mirror: map[string][]byte{
			"/home/dev/.config/opencode/tui.json":        []byte(`{"theme":"dark"}`),
			"/home/dev/.config/opencode/agents/coder.md": []byte("# coder\n"),
			launcherPath: []byte("#!/bin/sh\n"),
		},
		Modes: map[string]os.FileMode{launcherPath: 0o755},
	}
	fs := newProvisionTestFS(nil)
	var execCalls []string
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}, ExecCalls: &execCalls}

	if _, err := Provision(context.Background(), sb, cf, testLogger(t)); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	for p := range cf.Mirror {
		if _, ok := fs.Writes[p]; !ok {
			t.Errorf("mirror file %s was not written", p)
		}
	}
	if !slices.Contains(execCalls, guest.HelperPath+" chmod 0755 "+launcherPath) {
		t.Errorf("exec calls = %v, want chmod for %s", execCalls, launcherPath)
	}
}

// TestProvisionPropagatesMkdirError verifies a failure creating the merged
// config's parent directory aborts provisioning instead of silently continuing.
func TestProvisionPropagatesMkdirError(t *testing.T) {
	mkdirErr := errors.New("mkdir boom")
	cf := &ConfigFiles{
		HasSnippets: true,
		Merged:      []byte(`{"model":"x"}`),
		MergedPath:  filepath.Join(VMHomeDir, ".config", "opencode", "opencode.jsonc"),
	}
	fs := newProvisionTestFS(nil)
	fs.MkdirErr = mkdirErr
	sb := &msbtest.MockSandbox{FSValue_: fs}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, mkdirErr) {
		t.Errorf("expected mkdir error to be surfaced, got %v", err)
	}
}

// TestProvisionWriteOpenCodeError verifies that a write failure for the
// opencode config surfaces an error.
func TestProvisionWriteOpenCodeError(t *testing.T) {
	writeErr := errors.New("write boom")
	cf := &ConfigFiles{HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: opencodeMergedPath}
	fs := newProvisionTestFS(nil)
	fs.WriteErr = writeErr
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellErr: nil}
	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, writeErr) {
		t.Errorf("expected write error to be surfaced, got %v", err)
	}
}

// TestProvisionReturnsMkdirError verifies that a failure creating a parent
// directory surfaces from Provision.
func TestProvisionReturnsMkdirError(t *testing.T) {
	mkdirErr := errors.New("mkdir boom")
	cf := &ConfigFiles{
		HomeFiles: map[string][]byte{"/home/dev/.config/tool/cfg.toml": []byte("k=v\n")},
	}
	fs := newProvisionTestFS(nil)
	fs.MkdirErr = mkdirErr
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, mkdirErr) {
		t.Fatalf("Provision error = %v, want %v", err, mkdirErr)
	}
}

func TestProvisionReturnsErrorWhenProvisionedWriteFails(t *testing.T) {
	writeErr := errors.New("provisioned write boom")
	cf := &ConfigFiles{
		Provisioned: map[string][]byte{"/home/dev/.config/tool/cfg.toml": []byte("k=v\n")},
	}
	fs := newProvisionTestFS(nil)
	fs.WriteErr = writeErr
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

	_, err := Provision(context.Background(), sb, cf, testLogger(t))
	if !errors.Is(err, writeErr) {
		t.Errorf("Provision error = %v, want to wrap %v", err, writeErr)
	}
}

// TestChownPathsReportsUnsuccessfulHelper verifies the error branch when the
// chown helper reports a failed (non-zero) exit status.
func TestChownPathsReportsUnsuccessfulHelper(t *testing.T) {
	cmd := guest.HelperPath + " chown --recursive dev:dev /a /b"
	sb := &msbtest.MockSandbox{
		FSValue_: newProvisionTestFS(nil),
		ExecOut: map[string]msb.ShellResult{
			cmd: msbtest.NewTestResult(false, 1, "", "permission denied", nil),
		},
	}
	err := chownPaths(context.Background(), sb, []string{"/b", "/a"})
	if err == nil {
		t.Error("expected an error when chown reports a failed exit status")
	}
}

// TestMkdirAllFSExisting verifies that an existing directory short-circuits.
func TestMkdirAllFSExisting(t *testing.T) {
	fs := newProvisionTestFS(map[string][]byte{"/home/dev/.config/opencode": nil})
	made, err := mkdirAllFS(context.Background(), fs, "/home/dev/.config/opencode")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(made) != 0 {
		t.Errorf("expected no dirs created for existing path, got %v", made)
	}
}

// TestMkdirAllFSRootPath verifies the root/empty/`.` short-circuit branches.
func TestMkdirAllFSRootPath(t *testing.T) {
	fs := newProvisionTestFS(nil)
	for _, p := range []string{"", "/", "."} {
		made, err := mkdirAllFS(context.Background(), fs, p)
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", p, err)
		}
		if len(made) != 0 {
			t.Errorf("expected no dirs for %q, got %v", p, made)
		}
	}
}

// pathFailingFS fails Mkdir and Write for one path only, so a test can stop
// provisioning midway.
type pathFailingFS struct {
	*msbtest.TestFS

	failPath string
}

func (f pathFailingFS) Mkdir(ctx context.Context, path string) error {
	if path == f.failPath {
		return errors.New("mkdir boom")
	}
	return f.TestFS.Mkdir(ctx, path)
}

func (f pathFailingFS) Write(ctx context.Context, path string, data []byte) error {
	if path == f.failPath {
		return errors.New("write boom")
	}
	return f.TestFS.Write(ctx, path, data)
}

// TestProvisionChownsWhatItCreatedBeforeAFailure pins the finalizer: files
// written and directories created before a failure are still chowned to the
// runtime user, so no root-owned leftovers remain.
func TestProvisionChownsWhatItCreatedBeforeAFailure(t *testing.T) {
	cases := []struct {
		name      string
		cf        *ConfigFiles
		failPath  string
		execOut   map[string]msb.ShellResult
		wantChown string
	}{
		{
			name:      "an intermediate directory creation fails",
			cf:        &ConfigFiles{Provisioned: map[string][]byte{"/home/dev/.config/tool/cfg.toml": []byte("k=v\n")}},
			failPath:  "/home/dev",
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home",
		},
		{
			name: "chmod after a write fails",
			cf: &ConfigFiles{
				HomeFiles: map[string][]byte{"/home/dev/run.sh": []byte("#!/bin/sh\n")},
				Modes:     map[string]os.FileMode{"/home/dev/run.sh": 0o755},
			},
			execOut: map[string]msb.ShellResult{
				guest.HelperPath + " chmod 0755 /home/dev/run.sh": msbtest.NewTestResult(
					false, 1, "", "chmod failed", nil,
				),
			},
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home /home/dev /home/dev/run.sh",
		},
		{
			name:      "directory creation fails",
			cf:        &ConfigFiles{Provisioned: map[string][]byte{"/home/dev/.config/tool/cfg.toml": []byte("k=v\n")}},
			failPath:  "/home/dev/.config/tool",
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home /home/dev /home/dev/.config",
		},
		{
			name:      "merged config directory creation fails",
			cf:        &ConfigFiles{HasSnippets: true, Merged: []byte(`{"model":"x"}`), MergedPath: opencodeMergedPath},
			failPath:  "/home/dev/.config/opencode",
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home /home/dev /home/dev/.config",
		},
		{
			name: "a later write fails",
			cf: &ConfigFiles{
				HomeFiles:   map[string][]byte{"/home/dev/.gitconfig": []byte("x=y\n")},
				Provisioned: map[string][]byte{"/home/dev/cfg.toml": []byte("k=v\n")},
			},
			failPath:  "/home/dev/cfg.toml",
			wantChown: guest.HelperPath + " chown --recursive dev:dev /home /home/dev /home/dev/.gitconfig",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			sb := &msbtest.MockSandbox{
				FSValue_:  pathFailingFS{TestFS: newProvisionTestFS(nil), failPath: tc.failPath},
				ExecCalls: &calls,
				ExecOut:   tc.execOut,
			}
			if _, err := Provision(context.Background(), sb, tc.cf, testLogger(t)); err == nil {
				t.Fatal("Provision error = nil, want the failure")
			}
			var chownCalls []string
			for _, call := range calls {
				if strings.HasPrefix(call, guest.HelperPath+" chown --recursive ") {
					chownCalls = append(chownCalls, call)
				}
			}
			if len(chownCalls) != 1 || chownCalls[0] != tc.wantChown {
				t.Errorf("chown calls = %v, want [%q]", chownCalls, tc.wantChown)
			}
		})
	}
}

// removeFailingFS fails the Remove of failPath (every path when it is empty)
// and records the others.
type removeFailingFS struct {
	*msbtest.TestFS

	failPath string
}

func (f removeFailingFS) Remove(ctx context.Context, path string) error {
	if f.failPath == "" || path == f.failPath {
		return errors.New("remove boom")
	}
	return f.TestFS.Remove(ctx, path)
}

// TestProvisionReportsEachStaleRemoval pins that a removal, and a failed one,
// is reported rather than silent, and that a failed removal does not stop
// provisioning.
func TestProvisionReportsEachStaleRemoval(t *testing.T) {
	stale := "/home/dev/.config/opencode/config.json"
	for name, tc := range map[string]struct {
		fs   msb.SandboxFS
		want string
	}{
		"removed": {newProvisionTestFS(nil), "removed stale config " + stale},
		"failed": {
			removeFailingFS{TestFS: newProvisionTestFS(nil), failPath: ""},
			"remove stale config " + stale + " failed: remove boom",
		},
	} {
		ui := testLogger(t)
		sb := &msbtest.MockSandbox{FSValue_: tc.fs, ShellCalls: &[]string{}}
		if _, err := Provision(context.Background(), sb, &ConfigFiles{Remove: []string{stale}}, ui); err != nil {
			t.Fatalf("%s: Provision: %v", name, err)
		}
		if !slices.Contains(ui.VerboseCalls, tc.want) {
			t.Errorf("%s: verbose = %v, want %q", name, ui.VerboseCalls, tc.want)
		}
	}
}

// TestProvisionKeepsRemovingAfterAFailedRemoval: one stale path that cannot be
// removed must not leave the later ones behind to shadow the main config.
func TestProvisionKeepsRemovingAfterAFailedRemoval(t *testing.T) {
	first := "/home/dev/.config/opencode/config.json"
	second := "/home/dev/.config/opencode/opencode.json"
	fs := removeFailingFS{TestFS: newProvisionTestFS(nil), failPath: first}
	sb := &msbtest.MockSandbox{FSValue_: fs, ShellCalls: &[]string{}}

	if _, err := Provision(
		context.Background(),
		sb,
		&ConfigFiles{Remove: []string{first, second}},
		testLogger(t),
	); err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if diff := cmp.Diff([]string{second}, fs.Removed, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("removed = %v, want the path after the failed one removed (-want +got):\n%s", fs.Removed, diff)
	}
}
