package testutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/termio"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

func TestTermUIMock_ReturnsEmptyMock(t *testing.T) {
	mock := termiotest.NewTestMock(t)
	if mock.InfoCalls != nil {
		t.Error("InfoCalls should be nil for empty mock")
	}
	if mock.WarnCalls != nil {
		t.Error("WarnCalls should be nil for empty mock")
	}
	if mock.ErrorCalls != nil {
		t.Error("ErrorCalls should be nil for empty mock")
	}
}

func TestTermUIMock_MockRecordsCalls(t *testing.T) {
	mock := termiotest.NewTestMock(t)

	mock.Info("hello")
	mock.Infof("fmt %s", "args")
	mock.Warn("warning")
	mock.Errorf("error %d", 42)
	mock.Verbose("shh")
	mock.Out("output")
	mock.Spinner("spin")
	mock.Spinnerf("spin %s", "1")
	_, _ = mock.Select("choose", []termio.Choice{{Key: "a"}}, "a")
	_, _ = mock.Input("type?", "default")

	if n := len(mock.InfoCalls); n != 2 {
		t.Errorf("expected 2 InfoCalls, got %d: %v", n, mock.InfoCalls)
	}
	if len(mock.WarnCalls) != 1 {
		t.Errorf("expected 1 WarnCall, got %d", len(mock.WarnCalls))
	}
	if len(mock.ErrorCalls) != 1 {
		t.Errorf("expected 1 ErrorCall, got %d", len(mock.ErrorCalls))
	}
	if mock.ErrorCalls[0].Err != nil {
		t.Error("Errorf with nil err should not set Err field")
	}
	if len(mock.VerboseCalls) != 1 {
		t.Errorf("expected 1 VerboseCall, got %d", len(mock.VerboseCalls))
	}
	if len(mock.OutCalls) != 1 {
		t.Errorf("expected 1 OutCall, got %d", len(mock.OutCalls))
	}
	if len(mock.SpinnerCalls) != 2 {
		t.Errorf("expected 2 SpinnerCalls, got %d", len(mock.SpinnerCalls))
	}
}

func TestTermUIMock_StdoutStderrAreWriters(t *testing.T) {
	mock := termiotest.NewTestMock(t)

	n, err := mock.StdOut().Write([]byte("out"))
	if err != nil {
		t.Fatalf("StdOut().Write: %v", err)
	}
	if n != 3 {
		t.Errorf("wrote %d bytes, want 3", n)
	}
	if got := mock.StdOutBuffer.String(); got != "out" {
		t.Errorf("StdOutBuffer = %q, want %q", got, "out")
	}

	n, err = mock.StdErr().Write([]byte("err"))
	if err != nil {
		t.Fatalf("StdErr().Write: %v", err)
	}
	if n != 3 {
		t.Errorf("wrote %d bytes, want 3", n)
	}
	if got := mock.StdErrBuffer.String(); got != "err" {
		t.Errorf("StdErrBuffer = %q, want %q", got, "err")
	}
}

func TestTermUIMock_SelectReturnsDefault(t *testing.T) {
	mock := termiotest.NewTestMock(t)
	got, err := mock.Select("prompt", []termio.Choice{{Key: "a"}, {Key: "b"}}, "b")
	if err != nil {
		t.Fatalf("Select: %v", err)
	}
	if got != "b" {
		t.Errorf("Select = %q, want %q", got, "b")
	}
}

func TestTermUIMock_InputReturnsDefault(t *testing.T) {
	mock := termiotest.NewTestMock(t)
	got, err := mock.Input("prompt", "hello")
	if err != nil {
		t.Fatalf("Input: %v", err)
	}
	if got != "hello" {
		t.Errorf("Input = %q, want %q", got, "hello")
	}
}

func TestTermUIMock_CustomFnOverrides(t *testing.T) {
	mock := termiotest.NewTestMock(t)

	mock.SelectFn = func(_ string, _ []termio.Choice, _ string) (string, error) {
		return "custom", nil
	}
	got, _ := mock.Select("", nil, "")
	if got != "custom" {
		t.Errorf("SelectFn override = %q, want %q", got, "custom")
	}

	mock.InputFn = func(_ string, _ string) (string, error) {
		return "typed", nil
	}
	got3, _ := mock.Input("", "")
	if got3 != "typed" {
		t.Errorf("InputFn override = %q, want %q", got3, "typed")
	}
}

func TestWriteFile_CreatesFile(t *testing.T) {
	dir := t.TempDir()
	WriteFile(t, dir, "hello.txt", "world")

	got, err := os.ReadFile(filepath.Join(dir, "hello.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "world" {
		t.Errorf("file content = %q, want %q", got, "world")
	}
}

func TestWriteFile_SetsPermissions(t *testing.T) {
	dir := t.TempDir()
	WriteFile(t, dir, "file.txt", "content")

	info, err := os.Stat(filepath.Join(dir, "file.txt"))
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	want := os.FileMode(0o600)
	if info.Mode().Perm() != want {
		t.Errorf("file permission = %o, want %o", info.Mode().Perm(), want)
	}
}

func TestWriteFile_CreatesOverwrite(t *testing.T) {
	dir := t.TempDir()
	WriteFile(t, dir, "file.txt", "original")
	WriteFile(t, dir, "file.txt", "overwritten")

	got, err := os.ReadFile(filepath.Join(dir, "file.txt"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "overwritten" {
		t.Errorf("file content = %q, want %q", got, "overwritten")
	}
}

func TestWritePath_WritesToFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "absolute.txt")
	WritePath(t, path, "direct content")

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "direct content" {
		t.Errorf("file content = %q, want %q", got, "direct content")
	}
}

func TestWritePath_OverwritesExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")

	_ = os.WriteFile(path, []byte("old"), 0o600)
	WritePath(t, path, "new")

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "new" {
		t.Errorf("file content = %q, want %q", got, "new")
	}
}

// Without the helper's lock, a concurrently forked child inherits the write
// descriptor and a few percent of these executions fail with ETXTBSY
// (golang/go#22315).
func TestWriteExecutableCanRunWhileOtherTestsFork(t *testing.T) {
	t.Parallel()
	const writers, runsPerWriter = 8, 100
	dir := t.TempDir()
	for writer := range writers {
		t.Run(strconv.Itoa(writer), func(t *testing.T) {
			t.Parallel()
			for run := range runsPerWriter {
				path := filepath.Join(dir, fmt.Sprintf("script-%d-%d", writer, run))
				WriteExecutable(t, path, []byte("#!/bin/sh\nexit 0\n"))
				if err := exec.Command(path).Run(); err != nil {
					t.Fatalf("run %s: %v", path, err)
				}
			}
		})
	}
}

func TestWriteYAML_WritesMap(t *testing.T) {
	dir := t.TempDir()
	WriteYAML(t, dir, "config.yaml", map[string]any{
		"name":  "test",
		"value": 42,
	})

	got, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	content := string(got)
	// YAML marshalling of map with string/float keys produces keys in sorted order.
	if !contains(content, "name: test") && !contains(content, "name:test") {
		t.Errorf("YAML content missing 'name: test':\n%s", content)
	}
	if !contains(content, "value: 42") {
		t.Errorf("YAML content missing 'value: 42':\n%s", content)
	}
}

func TestWriteYAML_MarshalsNestedMap(t *testing.T) {
	dir := t.TempDir()
	WriteYAML(t, dir, "nested.yaml", map[string]any{
		"outer": map[string]any{
			"inner": "value",
		},
	})

	got, err := os.ReadFile(filepath.Join(dir, "nested.yaml"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	content := string(got)
	if !contains(content, "inner:") {
		t.Errorf("YAML content missing nested 'inner':\n%s", content)
	}
	if !contains(content, "value") {
		t.Errorf("YAML content missing 'value':\n%s", content)
	}
}

func TestWriteYAML_MarshalsSlice(t *testing.T) {
	dir := t.TempDir()
	WriteYAML(t, dir, "slice.yaml", map[string]any{
		"items": []string{"a", "b", "c"},
	})

	got, err := os.ReadFile(filepath.Join(dir, "slice.yaml"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	content := string(got)
	if !contains(content, "items:") {
		t.Errorf("YAML content missing 'items:':\n%s", content)
	}
	if !contains(content, "- a") || !contains(content, "- b") {
		t.Errorf("YAML slice items missing:\n%s", content)
	}
}

func TestWriteYAML_ProducesValidYAML(t *testing.T) {
	dir := t.TempDir()
	WriteYAML(t, dir, "valid.yaml", map[string]any{
		"string":  "hello",
		"int":     123,
		"float":   3.14,
		"bool":    true,
		"nothing": nil,
		"list":    []int{1, 2},
	})

	b, err := os.ReadFile(filepath.Join(dir, "valid.yaml"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	var result map[string]any
	if err := yaml.Unmarshal(b, &result); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}

	if result["string"] != "hello" {
		t.Errorf("string field = %v, want %v", result["string"], "hello")
	}
	if result["int"] != 123 {
		t.Errorf("int field = %v, want 123", result["int"])
	}
	if result["bool"] != true {
		t.Errorf("bool field = %v, want true", result["bool"])
	}
}

// contains is a small helper to check if a string contains a substring.
func contains(s, substr string) bool {
	return len(s) >= len(substr) && indexOf(s, substr) >= 0
}

func indexOf(s, substr string) int {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}

func TestWritePathReportsAnUnwritablePath(t *testing.T) {
	fake := &recordingTB{}
	path := filepath.Join(t.TempDir(), "missing-dir", "file.txt")
	message := captureFatalf(t, fake, func() {
		WritePath(fake, path, "content")
	})
	if !strings.Contains(message, path) {
		t.Errorf("WritePath fatal message %q does not name the path %q", message, path)
	}
}

func TestWriteYAMLReportsAMarshalError(t *testing.T) {
	fake := &recordingTB{}
	message := captureFatalf(t, fake, func() {
		WriteYAML(fake, t.TempDir(), "bad.yaml", map[string]any{"bad": failingMarshaler{}})
	})
	if !strings.Contains(message, "marshal yaml") {
		t.Errorf("WriteYAML fatal message %q does not mention YAML marshalling", message)
	}
}

func TestScrubRemovedLauncherEnv(t *testing.T) {
	const (
		openCodeCPUs       = "OPENCODE_SANDBOX_CPUS"
		openCodeProfile    = "OPENCODE_SANDBOX_NETWORK_PROFILE"
		removedDind        = "AGENTS_SANDBOX_DIND"
		canonicalCPUs      = "AGENTS_SANDBOX_CPUS"
		canonicalCPUsValue = "4"
	)
	t.Setenv(openCodeCPUs, "2")
	t.Setenv(openCodeProfile, "none")
	t.Setenv(removedDind, "true")
	t.Setenv(canonicalCPUs, canonicalCPUsValue)

	ScrubRemovedLauncherEnv()

	for _, name := range []string{openCodeCPUs, openCodeProfile, removedDind} {
		if _, ok := os.LookupEnv(name); ok { //testenv:allow asserts ScrubRemovedLauncherEnv removed the variable
			t.Errorf("%s is still set after ScrubRemovedLauncherEnv", name)
		}
	}
	value, ok := os.LookupEnv(canonicalCPUs) //testenv:allow asserts the canonical control survives
	if !ok || value != canonicalCPUsValue {
		t.Errorf("%s = %q (present=%v), want %q present", canonicalCPUs, value, ok, canonicalCPUsValue)
	}
}

func TestUnsetEnvRemovesAPresentVariable(t *testing.T) {
	const name = "TESTUTIL_UNSET_ENV_PRESENT"
	t.Setenv(name, "before")

	UnsetEnv(t, name)

	if _, ok := os.LookupEnv(name); ok { //testenv:allow asserts the variable UnsetEnv removed
		t.Errorf("%s is still set after UnsetEnv", name)
	}
}

func TestUnsetEnvKeepsAnAbsentVariableAbsent(t *testing.T) {
	const name = "TESTUTIL_UNSET_ENV_ABSENT"
	if value, ok := os.LookupEnv(name); ok { //testenv:allow guards a name this test expects to be unset
		t.Skipf("%s is set in the ambient environment (%q)", name, value)
	}

	UnsetEnv(t, name)

	if _, ok := os.LookupEnv(name); ok { //testenv:allow asserts UnsetEnv left the absent variable absent
		t.Errorf("%s is set after UnsetEnv", name)
	}
}

func TestUnsetEnvRestoresTheVariableOnCleanup(t *testing.T) {
	const name = "TESTUTIL_UNSET_ENV_RESTORE"
	t.Setenv(name, "original")

	// UnsetEnv registers its restore on the subtest, so the subtest's cleanups
	// run before this assertion and the parent observes the restored value.
	t.Run("removed for the subtest duration", func(t *testing.T) {
		UnsetEnv(t, name)
		if _, ok := os.LookupEnv(name); ok { //testenv:allow asserts UnsetEnv removed the variable
			t.Errorf("%s is still set inside the subtest", name)
		}
	})

	value, ok := os.LookupEnv(name) //testenv:allow asserts UnsetEnv restored the variable on cleanup
	if !ok || value != "original" {
		t.Errorf("after cleanup %s = %q (present=%v), want %q present", name, value, ok, "original")
	}
}

func TestWriteExecutableOpensTheFileToItsOwnerAlone(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "script")

	WriteExecutable(t, path, []byte("#!/bin/sh\n"))

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 || mode&0o700 != 0o700 {
		t.Errorf("mode = %o, want the owner alone to read, write, and execute", mode)
	}
}
