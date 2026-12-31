package envsecret

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	oneyaml "oneyaml.dev/go"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
)

// readBackSpecs parses dir/env.secret.yaml through the loader the VM build
// uses, so a test asserts the written file round-trips rather than only
// matching an expected byte string.
func readBackSpecs(t *testing.T, dir string) map[string]SecretSpec {
	t.Helper()
	testUI := termiotest.NewTestMock(t)
	return ParseSecretSpecYAML(filepath.Join(dir, "env.secret.yaml"), &testUI)
}

func TestWriteSecretSpecCreatesFileMode0600(t *testing.T) {
	dir := t.TempDir()

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "s3cret", Host: "api.example"}))

	path := filepath.Join(dir, "env.secret.yaml")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	want := map[string]SecretSpec{"FOO": {Value: "s3cret", Host: "api.example"}}
	assert.Equal(t, want, readBackSpecs(t, dir))
}

func TestWriteSecretSpecSecondKeyPreservesFirst(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "first", Host: "a.example"}))

	require.NoError(t, WriteSecretSpec(dir, "BAR", SecretSpec{Value: "second", Hosts: []string{"b.example"}}))

	want := map[string]SecretSpec{
		"FOO": {Value: "first", Host: "a.example"},
		"BAR": {Value: "second", Hosts: []string{"b.example"}},
	}
	assert.Equal(t, want, readBackSpecs(t, dir))
}

// TestWriteSecretSpecPreservesCommentsAndOtherKeys pins the merge contract: the
// file is edited in place, so a comment and an unrelated entry survive the
// write. The unrelated entry is itself a secret-shaped mapping, because the
// loader reads the whole file into SecretSpec values and a scalar there would
// make the file unparseable for it.
func TestWriteSecretSpecPreservesCommentsAndOtherKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte(
		"# keep this comment\n"+
			"FOO:\n  value: old\n  host: a.example\n"+
			"# trailing comment\n"+
			"BAR:\n  value: kept\n  host: c.example\n",
	), 0o600))

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"}))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "# keep this comment")
	assert.Contains(t, string(data), "# trailing comment")
	assert.Equal(t, map[string]SecretSpec{
		"FOO": {Value: "new", Host: "b.example"},
		"BAR": {Value: "kept", Host: "c.example"},
	}, readBackSpecs(t, dir))
}

// TestWriteSecretSpecReplacesExistingKey pins that a replacement is a whole
// entry replace, not a field merge: a field the previous spec set and the new
// one does not must not survive, or the earlier spec would leak into the new
// secret's host set.
func TestWriteSecretSpecReplacesExistingKey(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "old", Host: "a.example"}))

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Hosts: []string{"b.example"}}))

	want := map[string]SecretSpec{"FOO": {Value: "new", Hosts: []string{"b.example"}}}
	assert.Equal(t, want, readBackSpecs(t, dir))
}

// TestWriteSecretSpecRefusesEmptyValue pins the contract that a spec the VM
// build would not honour is refused rather than persisted: an empty value
// substitutes nothing.
func TestWriteSecretSpecRefusesEmptyValue(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "keep", Host: "a.example"}))
	before := readFile(t, filepath.Join(dir, "env.secret.yaml"))

	err := WriteSecretSpec(dir, "BAR", SecretSpec{Value: "", Host: "b.example"})

	require.ErrorContains(t, err, "value is empty")
	assert.Equal(t, before, readFile(t, filepath.Join(dir, "env.secret.yaml")))
}

// TestWriteSecretSpecRefusesHostlessSpec pins the second half of the contract:
// a spec with neither hosts nor the explicit dangerous flag is dropped from the
// built entries, so writing it would persist a secret the VM never provisions.
func TestWriteSecretSpecRefusesHostlessSpec(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "keep", Host: "a.example"}))
	before := readFile(t, filepath.Join(dir, "env.secret.yaml"))

	err := WriteSecretSpec(dir, "BAR", SecretSpec{Value: "orphan"})

	require.ErrorContains(t, err, "no hosts and no allow_any_host_dangerous")
	assert.Equal(t, before, readFile(t, filepath.Join(dir, "env.secret.yaml")))
}

// TestWriteSecretSpecAcceptsDangerousFlag pins that the explicit dangerous flag
// is a host substitute: BuildSecretsFromSpecs provisions such a secret, so the
// writer must not refuse it.
func TestWriteSecretSpecAcceptsDangerousFlag(t *testing.T) {
	dir := t.TempDir()

	require.NoError(t, WriteSecretSpec(dir, "DANGER", SecretSpec{Value: "v", AllowAnyHostDangerous: true}))

	want := map[string]SecretSpec{"DANGER": {Value: "v", AllowAnyHostDangerous: true}}
	assert.Equal(t, want, readBackSpecs(t, dir))
}

// TestWriteSecretSpecWritesEveryField pins that a spec with a host list and
// header fields survives the round trip unchanged, so the applier can persist
// an attributed learned secret.
func TestWriteSecretSpecWritesEveryField(t *testing.T) {
	dir := t.TempDir()
	spec := SecretSpec{
		Value:        "multi\nline\nvalue",
		Hosts:        []string{"a.example", "b.example"},
		HeaderFields: []string{"authorization"},
	}

	require.NoError(t, WriteSecretSpec(dir, "FULL", spec))

	assert.Equal(t, map[string]SecretSpec{"FULL": spec}, readBackSpecs(t, dir))
}

// TestWriteSecretSpecRoundTripsPlaceholder pins that an explicit placeholder
// survives the write/parse round trip, so a later build reads back the same
// placeholder the managed config file carries.
func TestWriteSecretSpecRoundTripsPlaceholder(t *testing.T) {
	dir := t.TempDir()
	spec := SecretSpec{Value: "s3cret", Host: "api.example", Placeholder: PlaceholderFor("FOO")}

	require.NoError(t, WriteSecretSpec(dir, "FOO", spec))

	assert.Equal(t, map[string]SecretSpec{"FOO": spec}, readBackSpecs(t, dir))
}

// TestWriteSecretSpecRefusalLeavesMissingFileAbsent pins that a refused write
// creates nothing: the guard runs before the file is touched.
func TestWriteSecretSpecRefusalLeavesMissingFileAbsent(t *testing.T) {
	dir := t.TempDir()

	err := WriteSecretSpec(dir, "BAR", SecretSpec{Value: ""})

	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(dir, "env.secret.yaml"))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

// TestWriteSecretSpecRejectsEmptyKey pins that an empty environment-variable
// name is refused: the runtime refuses to boot with an empty env name, and the
// key is the file's YAML key.
func TestWriteSecretSpecRejectsEmptyKey(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "keep", Host: "a.example"}))
	before := readFile(t, filepath.Join(dir, "env.secret.yaml"))

	err := WriteSecretSpec(dir, "", SecretSpec{Value: "v", Host: "a.example"})

	require.ErrorContains(t, err, "environment variable name is empty")
	assert.Equal(t, before, readFile(t, filepath.Join(dir, "env.secret.yaml")))
}

// TestWriteSecretSpecRejectsUnparseableFile pins that a file the env.secret.yaml
// loader cannot parse is never rewritten: editing it would silently drop what
// the launcher previously ignored with a warning.
func TestWriteSecretSpecRejectsUnparseableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	malformed := "{ not valid yaml\n"
	require.NoError(t, os.WriteFile(path, []byte(malformed), 0o600))

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "a.example"})

	require.Error(t, err)
	assert.Equal(t, malformed, readFile(t, path))
}

// TestWriteSecretSpecSurfacesANonMappingRoot pins that a file whose root cannot
// hold a mapping key is refused rather than rewritten.
func TestWriteSecretSpecSurfacesANonMappingRoot(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("42\n"), 0o600))

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "h.example"})

	require.Error(t, err)
	assert.Equal(t, "42\n", readFile(t, path))
}

// TestWriteSecretSpecSurfacesAnAmbiguousDuplicateKey pins that a key occurring
// twice has no unambiguous target, so the write is refused and the file is left
// untouched rather than editing an arbitrary one of the entries.
func TestWriteSecretSpecSurfacesAnAmbiguousDuplicateKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	content := "FOO:\n  value: v\n  host: h.example\nFOO:\n  value: w\n  host: h.example\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v2", Host: "h.example"})

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the pointer error must be preserved with %w")
	assert.Equal(t, content, readFile(t, path))
}

// TestRemoveSecretSpecSurfacesAnAmbiguousDuplicateKey covers the same ambiguous
// key through the remover, so both entry points fail closed.
func TestRemoveSecretSpecSurfacesAnAmbiguousDuplicateKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	content := "FOO:\n  value: v\n  host: h.example\nFOO:\n  value: w\n  host: h.example\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	err := RemoveSecretSpec(dir, "FOO")

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the pointer error must be preserved with %w")
	assert.Equal(t, content, readFile(t, path))
}

// TestRemoveSecretSpecRefusesAnAnchorInUse pins that removing an anchored entry
// an alias elsewhere references is refused: the alias would be left dangling.
func TestRemoveSecretSpecRefusesAnAnchorInUse(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	content := "FOO: &x\n  value: v\n  host: h.example\nBAR: *x\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	err := RemoveSecretSpec(dir, "FOO")

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the removal error must be preserved with %w")
	assert.Equal(t, content, readFile(t, path))
}

// TestWriteSecretSpecSurfacesAReadFailure pins that a path the reader cannot
// read (a directory named like the secret file) is refused, never treated as an
// absent file to create over.
func TestWriteSecretSpecSurfacesAReadFailure(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "env.secret.yaml"), 0o700))

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "h.example"})

	require.Error(t, err)
}

// TestWriteSecretSpecSurfacesAWriteFailure pins that a failed atomic write is
// returned rather than swallowed, so a caller knows the secret did not land.
func TestWriteSecretSpecSurfacesAWriteFailure(t *testing.T) {
	dir := t.TempDir()
	orig := writeSecretFile
	writeSecretFile = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
	t.Cleanup(func() { writeSecretFile = orig })

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "h.example"})

	require.ErrorContains(t, err, "disk full")
}

// TestValidateSecretFileKeepsSecretValuesOutOfTheParseError pins that the
// writer's parse error, which carries the YAML library's own message, names the
// file and position but no character of a value, so a library update that
// starts quoting input fails here.
func TestValidateSecretFileKeepsSecretValuesOutOfTheParseError(t *testing.T) {
	for _, tc := range []struct {
		name, content, secret string
	}{
		{"control character", "API_KEY:\n  value: \"\x1b[5;1Rsk-escaped\"\n", "sk-"},
		{"unclosed flow sequence", "API_KEY:\n  value: [sk`live`x\n", "live"},
		{"tab indentation", "API_KEY:\n\tvalue: sk-tabbed\n", "tabbed"},
		{"unclosed double quote", "API_KEY: \"sk-unterminated\n", "unterminated"},
		{"unclosed single quote", "API_KEY: 'sk-single\n", "single"},
		{"unclosed flow mapping", "API_KEY: {value: sk-live-x, host: a\n", "sk-"},
		{"colon in a plain value", "API_KEY: sk-live: x\n", "sk-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(secretPath(dir), []byte(tc.content), 0o600))

			err := ValidateSecretFile(dir)

			require.Error(t, err)
			assert.Contains(t, err.Error(), secretPath(dir))
			message := strings.ReplaceAll(err.Error(), secretPath(dir), "")
			assert.Contains(t, message, "line ")
			assert.NotContains(t, message, tc.secret)
		})
	}
}

// TestValidateSecretFileReportsWhatCanBeEdited pins the validator's contract:
// an absent or parseable file can be edited, an unparseable one cannot.
func TestValidateSecretFileReportsWhatCanBeEdited(t *testing.T) {
	absent := t.TempDir()
	require.NoError(t, ValidateSecretFile(absent))

	valid := t.TempDir()
	require.NoError(t, WriteSecretSpec(valid, "FOO", SecretSpec{Value: "v", Host: "h.example"}))
	require.NoError(t, ValidateSecretFile(valid))

	unparseable := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(unparseable, "env.secret.yaml"), []byte("{ not yaml\n"), 0o600))
	require.Error(t, ValidateSecretFile(unparseable))
}

// TestWriteSecretSpecEscapesKey pins that a key whose characters JSON-pointer
// escaping would otherwise mangle is written and re-read under its own spelling:
// the write escapes the key for oneyaml's pointer and compares the resolved key
// node against the literal key.
func TestWriteSecretSpecEscapesKey(t *testing.T) {
	dir := t.TempDir()
	key := "WEIRD~1KEY/NAME"

	require.NoError(t, WriteSecretSpec(dir, key, SecretSpec{Value: "v", Host: "h.example"}))
	require.NoError(t, WriteSecretSpec(dir, key, SecretSpec{Value: "v2", Host: "h.example"}))

	specs := readBackSpecs(t, dir)
	assert.Equal(t, map[string]SecretSpec{key: {Value: "v2", Host: "h.example"}}, specs)
}

// TestWriteSecretSpecWritesThroughSymlink pins that a symlinked env.secret.yaml
// is edited at its target: a rename-based atomic write over the link would
// replace the link with a regular file.
func TestWriteSecretSpecWritesThroughSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secrets.yaml")
	require.NoError(t, os.WriteFile(target, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o600))
	link := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.Symlink(target, link))
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"}))

	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link must survive the write")
	data, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Contains(t, string(data), "new")
}

// TestWriteSecretSpecReplacesDanglingSymlink pins the uncontended contract: a
// dangling env.secret.yaml symlink reads as an absent file, and the write
// replaces the link itself with a regular file rather than reporting a conflict
// or creating the missing target.
func TestWriteSecretSpecReplacesDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	missingTarget := filepath.Join(dir, "missing.yaml")
	link := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.Symlink(missingTarget, link))

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "a.example"}))

	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.Zero(t, info.Mode()&os.ModeSymlink, "the dangling link must be replaced by a regular file")
	assert.Equal(t, map[string]SecretSpec{"FOO": {Value: "v", Host: "a.example"}}, readBackSpecs(t, dir))
	_, statErr := os.Stat(missingTarget)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "the dangling link's target must not be created")
}

// TestWriteSecretSpecReplacesRelativeDanglingSymlink pins that a dangling
// relative symlink is read as absent and replaced by a regular file, never
// resolved against the wrong directory or leaving its target created.
func TestWriteSecretSpecReplacesRelativeDanglingSymlink(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.Symlink("missing.yaml", link))

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "a.example"}))

	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.Zero(t, info.Mode()&os.ModeSymlink, "the dangling link must be replaced by a regular file")
	assert.Equal(t, map[string]SecretSpec{"FOO": {Value: "v", Host: "a.example"}}, readBackSpecs(t, dir))
	_, statErr := os.Stat(filepath.Join(dir, "missing.yaml"))
	assert.ErrorIs(t, statErr, os.ErrNotExist, "the dangling link's target must not be created")
}

// TestWriteSecretSpecFailsWhenRelativeDanglingSymlinkRetargeted pins that a
// relative dangling link's resolved destination is part of its version: a
// competing retarget to another relative missing path is a conflict.
func TestWriteSecretSpecFailsWhenRelativeDanglingSymlinkRetargeted(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.Symlink("missing.yaml", link))
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Symlink("other-missing.yaml", link))
	})

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "a.example"})

	require.ErrorIs(t, err, ErrSecretFileChanged)
	linkTarget, readErr := os.Readlink(link)
	require.NoError(t, readErr)
	assert.Equal(t, "other-missing.yaml", linkTarget)
	_, statErr := os.Stat(filepath.Join(dir, "other-missing.yaml"))
	assert.ErrorIs(t, statErr, os.ErrNotExist, "a conflict must not create the new link's target")
}

// TestDanglingSymlinkTargetResolvesRelativeAndAbsoluteDestinations pins that a
// relative link target is resolved against the link's directory while an
// absolute target keeps its path, with the existing prefix resolved.
func TestDanglingSymlinkTargetResolvesRelativeAndAbsoluteDestinations(t *testing.T) {
	for _, test := range []struct {
		name   string
		target func(dir string) string
	}{
		{name: "relative target", target: func(string) string { return "missing.yaml" }},
		{name: "absolute target", target: func(dir string) string { return filepath.Join(dir, "missing.yaml") }},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			resolvedDir, err := filepath.EvalSymlinks(dir)
			require.NoError(t, err)
			link := filepath.Join(dir, "env.secret.yaml")
			require.NoError(t, os.Symlink(test.target(dir), link))

			assert.Equal(t, filepath.Join(resolvedDir, "missing.yaml"), danglingSymlinkTarget(link))
		})
	}
}

// TestResolvePathPrefixResolvesAnExistingPath pins that a fully existing path
// resolves through EvalSymlinks rather than being reported empty.
func TestResolvePathPrefixResolvesAnExistingPath(t *testing.T) {
	dir := t.TempDir()
	resolvedDir, err := filepath.EvalSymlinks(dir)
	require.NoError(t, err)

	assert.Equal(t, resolvedDir, resolvePathPrefix(dir))
}

// TestCheckedSecretTargetRejectsAnUnreadableFileWithoutComparingBytes pins that
// a read failure is a competing edit even when the parsed bytes were empty, so
// the error is never discarded in favor of a byte comparison.
func TestCheckedSecretTargetRejectsAnUnreadableFileWithoutComparingBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.NoError(t, os.Truncate(path, configread.MaxBytes+1))
	version := secretFileVersion{target: resolvedSecretTarget(path), existed: true, bytes: nil}

	target, err := checkedSecretTarget(path, "FOO", version)

	require.ErrorIs(t, err, ErrSecretFileChanged)
	require.Empty(t, target)
}

// TestWriteSecretSpecRefusesUnapprovedSymlinkedProjectFile pins that a symlinked
// project secret file is verified at its link path, where the guard keys the
// approval: a link whose resolved bytes differ from the approved bytes is
// refused. Reading the resolved target instead would let a link pointing outside
// the guarded project dir fall through to an unverified read, so a planted
// symlink could bypass the trust gate and rewrite its target.
func TestWriteSecretSpecRefusesUnapprovedSymlinkedProjectFile(t *testing.T) {
	projectDir := t.TempDir()
	outsideDir := t.TempDir()
	target := filepath.Join(outsideDir, "secrets.yaml")
	content := []byte("FOO:\n  value: planted\n  host: a.example\n")
	require.NoError(t, os.WriteFile(target, content, 0o600))
	link := filepath.Join(projectDir, "env.secret.yaml")
	require.NoError(t, os.Symlink(target, link))
	t.Cleanup(projectguard.Install(
		[]string{projectDir},
		map[string]projectguard.Approval{link: projectguard.ApprovalOf([]byte("different bytes"))},
	))
	before := readFile(t, target)

	err := WriteSecretSpec(projectDir, "FOO", SecretSpec{Value: "new", Host: "b.example"})

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	assert.Equal(t, before, readFile(t, target), "the refused write must not rewrite the symlink's target")
}

// TestWriteSecretSpecVerifiesApprovedIntraProjectSymlink pins the other side of
// the same key: a symlink to another file in the same guarded project dir whose
// resolved bytes are the approved bytes is verified, not spuriously refused.
// Resolving the target for the read would refuse it, since the target itself is
// under the guarded root but not an approved input.
func TestWriteSecretSpecVerifiesApprovedIntraProjectSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "secrets.yaml")
	content := []byte("FOO:\n  value: old\n  host: a.example\n")
	require.NoError(t, os.WriteFile(target, content, 0o600))
	link := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.Symlink(target, link))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{link: projectguard.ApprovalOf(content)},
	))

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"}))

	info, err := os.Lstat(link)
	require.NoError(t, err)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the link must survive the write")
	assert.Contains(t, readFile(t, target), "new")

	approved, err := projectguard.ReadFile(link, os.ReadFile)
	require.NoError(t, err, "the launcher's own write must become the approved bytes")
	assert.Contains(t, string(approved), "new")
}

// TestWriteSecretSpecRefusesUnapprovedProjectFile pins the trust contract: a
// project secret file the approval does not cover (or whose bytes changed since
// it was approved) is refused, so a learn-mode write can never launder a
// changed project file.
func TestWriteSecretSpecRefusesUnapprovedProjectFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o600))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{path: projectguard.ApprovalOf([]byte("different bytes"))},
	))
	before := readFile(t, path)

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"})

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	assert.Equal(t, before, readFile(t, path))
}

// TestWriteSecretSpecRefusesDeletedApprovedProjectFile pins the deleted half of
// the trust contract: projectguard refuses an approved file that has since been
// deleted, and that refusal wraps fs.ErrNotExist alongside ErrNotApproved. The
// writer must honour the refusal rather than read it as an absent file, or it
// would recreate and re-bless a file the approval says must exist.
func TestWriteSecretSpecRefusesDeletedApprovedProjectFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	content := []byte("FOO:\n  value: old\n  host: a.example\n")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{path: projectguard.ApprovalOf(content)},
	))
	require.NoError(t, os.Remove(path))

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"})

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	_, statErr := os.Stat(path)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "the refused write must not recreate the file")
}

// TestRemoveSecretSpecRefusesDeletedApprovedProjectFile covers the same deleted
// branch through the remover, so both entry points fail closed.
func TestRemoveSecretSpecRefusesDeletedApprovedProjectFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	content := []byte("FOO:\n  value: old\n  host: a.example\n")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{path: projectguard.ApprovalOf(content)},
	))
	require.NoError(t, os.Remove(path))

	err := RemoveSecretSpec(dir, "FOO")

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

func TestRemoveSecretSpecDeletesOneKeyAndLeavesOthers(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "first", Host: "a.example"}))
	require.NoError(t, WriteSecretSpec(dir, "BAR", SecretSpec{Value: "second", Host: "b.example"}))

	require.NoError(t, RemoveSecretSpec(dir, "FOO"))

	assert.Equal(t, map[string]SecretSpec{"BAR": {Value: "second", Host: "b.example"}}, readBackSpecs(t, dir))
}

// TestRemoveSecretSpecPreservesOtherEntriesComments pins that removing one key
// leaves the rest of the document intact. The comment above the removed key
// belongs to that entry (oneyaml drops it with the entry); a comment attached to
// a surviving entry is kept.
func TestRemoveSecretSpecPreservesOtherEntriesComments(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte(
		"FOO:\n  value: v\n  host: a.example\n"+
			"# keep this comment\n"+
			"BAR:\n  value: w\n  host: b.example\n",
	), 0o600))

	require.NoError(t, RemoveSecretSpec(dir, "FOO"))

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "# keep this comment")
	assert.Equal(t, map[string]SecretSpec{"BAR": {Value: "w", Host: "b.example"}}, readBackSpecs(t, dir))
}

func TestRemoveSecretSpecAbsentKeyIsNoOp(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "first", Host: "a.example"}))
	before := readFile(t, filepath.Join(dir, "env.secret.yaml"))

	require.NoError(t, RemoveSecretSpec(dir, "MISSING"))

	assert.Equal(t, before, readFile(t, filepath.Join(dir, "env.secret.yaml")))
}

func TestRemoveSecretSpecAbsentFileIsNoOp(t *testing.T) {
	dir := t.TempDir()

	require.NoError(t, RemoveSecretSpec(dir, "FOO"))

	_, err := os.Stat(filepath.Join(dir, "env.secret.yaml"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// TestRemoveSecretSpecLastKeyRemovesOnlyTheKey pins that deleting the only
// entry leaves an empty (but parseable) document rather than an error: the
// removal is a per-key edit, not a file delete.
func TestRemoveSecretSpecLastKeyRemovesOnlyTheKey(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "only", Host: "a.example"}))

	require.NoError(t, RemoveSecretSpec(dir, "FOO"))

	assert.Empty(t, readBackSpecs(t, dir))
}

// TestRemoveSecretSpecRejectsUnparseableFile pins that a removal never rewrites
// a file the loader cannot parse, so it cannot silently discard the file's
// content.
func TestRemoveSecretSpecRejectsUnparseableFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	malformed := "{ not valid yaml\n"
	require.NoError(t, os.WriteFile(path, []byte(malformed), 0o600))

	err := RemoveSecretSpec(dir, "FOO")

	require.Error(t, err)
	assert.Equal(t, malformed, readFile(t, path))
}

func TestRemoveSecretSpecRoundTripsWithWrite(t *testing.T) {
	dir := t.TempDir()
	spec := SecretSpec{Value: "v", Hosts: []string{"a.example"}, HeaderFields: []string{"x-api-key"}}
	require.NoError(t, WriteSecretSpec(dir, "K", spec))
	assert.Equal(t, spec, readBackSpecs(t, dir)["K"])

	require.NoError(t, RemoveSecretSpec(dir, "K"))

	assert.Empty(t, readBackSpecs(t, dir))
}

// TestParseSecretDocumentReportsExistence pins the reader's three outcomes: an
// absent file is an empty document that did not exist, a present file exists,
// and an unreadable or unparseable one is an error reporting no existence.
func TestParseSecretDocumentReportsExistence(t *testing.T) {
	absent := t.TempDir()
	_, existed, err := parseSecretDocument(absent)
	require.NoError(t, err)
	assert.False(t, existed, "an absent file did not exist")

	present := t.TempDir()
	require.NoError(t, WriteSecretSpec(present, "FOO", SecretSpec{Value: "v", Host: "h.example"}))
	_, existed, err = parseSecretDocument(present)
	require.NoError(t, err)
	assert.True(t, existed, "a present file exists")

	malformed := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(malformed, "env.secret.yaml"), []byte("{ not yaml\n"), 0o600))
	_, existed, err = parseSecretDocument(malformed)
	require.Error(t, err)
	assert.False(t, existed, "an unparseable file reports no existence")

	unreadable := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(unreadable, "env.secret.yaml"), 0o700))
	_, existed, err = parseSecretDocument(unreadable)
	require.Error(t, err)
	assert.False(t, existed, "an unreadable file reports no existence")
}

// TestParseSecretDocumentRefusesAnUnapprovedFile pins that a trust refusal is
// returned as itself and does not report the file as an existing one.
func TestParseSecretDocumentRefusesAnUnapprovedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{
			path: projectguard.ApprovalOf([]byte("FOO:\n  value: v\n  host: h.example\n")),
		},
	))

	_, existed, err := parseSecretDocument(dir)

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	assert.False(t, existed, "a refused read reports no existence")
}

// TestReadSecretFileAtSurfacesAReadError pins that a genuine read failure (a
// directory where the file should be) is returned as an error that preserves
// its cause.
func TestReadSecretFileAtSurfacesAReadError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.MkdirAll(path, 0o700))

	_, err := readSecretFileAt(path)

	require.Error(t, err)
	require.Error(t, errors.Unwrap(err), "the read error must be preserved with %w")
}

// TestReadSecretFileAtReportsTrustErrorsUnwrapped pins the reader's contract
// that a guard refusal and an absent file are returned unwrapped and
// unmodified, so the caller distinguishes them by errors.Is rather than an
// extra wrapper.
func TestReadSecretFileAtReportsTrustErrorsUnwrapped(t *testing.T) {
	absent := t.TempDir()
	_, err := readSecretFileAt(filepath.Join(absent, "env.secret.yaml"))
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.False(t, strings.HasPrefix(err.Error(), "read "),
		"an absent file must be returned unwrapped, not re-labelled")

	guarded := t.TempDir()
	path := filepath.Join(guarded, "env.secret.yaml")
	t.Cleanup(projectguard.Install([]string{guarded}, map[string]projectguard.Approval{
		path: projectguard.ApprovalOf([]byte("FOO:\n  value: v\n  host: h.example\n")),
	}))
	_, err = readSecretFileAt(path)
	require.ErrorIs(t, err, projectguard.ErrNotApproved)
	assert.False(t, strings.HasPrefix(err.Error(), "read "),
		"a trust refusal must be returned unwrapped, not re-labelled")
}

// TestEntryValuePointerReportsAnAmbiguousKey pins that a key occurring twice has
// no pointer and is reported as not found, so the caller refuses rather than
// editing an arbitrary entry.
func TestEntryValuePointerReportsAnAmbiguousKey(t *testing.T) {
	document, err := oneyaml.Parse(
		[]byte("FOO:\n  value: v\n  host: a.example\nFOO:\n  value: w\n  host: b.example\n"),
		oneyaml.Untrusted(),
	)
	require.NoError(t, err)

	pointer, found, err := entryValuePointer(document, "FOO")

	require.Error(t, err)
	assert.False(t, found)
	assert.Empty(t, pointer)
}

// TestRemoveSecretSpecRemovesAKeyAfterAnother pins that the lookup scans past a
// non-matching entry rather than stopping at it: removing a key that is not the
// first entry still removes it.
func TestRemoveSecretSpecRemovesAKeyAfterAnother(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte(
		"BAR:\n  value: b\n  host: b.example\n"+
			"FOO:\n  value: v\n  host: a.example\n",
	), 0o600))

	require.NoError(t, RemoveSecretSpec(dir, "FOO"))

	got := readFile(t, path)
	assert.NotContains(t, got, "FOO", "the addressed key must be removed")
	assert.Contains(t, got, "BAR", "the other key must survive")
}

// TestWriteSecretSpecKeepsAnExistingFileMode pins that an edit keeps the secret
// file's permissions, so a shared secret file does not turn private.
func TestWriteSecretSpecKeepsAnExistingFileMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))

	require.NoError(t, WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "a.example"}))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(data)
}

// TestSecretSpecNames pins the declared-name lookup: an absent file declares
// nothing, every top-level key of a present file is reported, and an unparsable
// file is an error rather than an empty set, so a caller that must not install a
// placeholder without its secret refuses instead of assuming absence.
func TestSecretSpecNames(t *testing.T) {
	absent := t.TempDir()
	names, err := SecretSpecNames(absent)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{}, names, "an absent file declares nothing")

	present := t.TempDir()
	require.NoError(t, WriteSecretSpec(present, "FOO", SecretSpec{Value: "v", Host: "a.example"}))
	require.NoError(t, WriteSecretSpec(present, "BAR", SecretSpec{Value: "v", Host: "b.example"}))
	names, err = SecretSpecNames(present)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"FOO": true, "BAR": true}, names)

	broken := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(broken, "env.secret.yaml"), []byte("FOO: [broken\n"), 0o600))
	_, err = SecretSpecNames(broken)
	require.Error(t, err, "an unparsable file is an error, not an empty set")
}

// TestSecretSpecNamesFollowsMergeKeys pins that the declared-name lookup reads
// the names the session loader's YAML decode reaches, so a key only a merge key
// reaches — through an alias, a list of mappings, or a merge source's own merge
// key — counts as declared, and a file the decode refuses (a merge value of the
// wrong kind, or a key defined twice) is an error like an unparsable one.
func TestSecretSpecNamesFollowsMergeKeys(t *testing.T) {
	for name, tc := range map[string]struct {
		file    string
		want    map[string]bool
		wantErr bool
	}{
		"a root merge key holding its mapping inline": {
			file: "<<: &base\n  MERGED_KEY:\n    value: sk-project\n    host: api.example\n",
			want: map[string]bool{"MERGED_KEY": true},
		},
		"a root merge key naming another mapping": {
			file: "BASE: &base\n  MERGED_KEY:\n    value: sk-project\n    host: api.example\n<<: *base\n",
			want: map[string]bool{"BASE": true, "MERGED_KEY": true},
		},
		"a root merge key naming a list of mappings": {
			file: "FIRST: &first\n  FIRST_KEY:\n    value: sk\n    host: a.example\nSECOND: &second\n  SECOND_KEY:\n    value: sk\n    host: b.example\n<<: [*first, *second]\n",
			want: map[string]bool{"FIRST": true, "FIRST_KEY": true, "SECOND": true, "SECOND_KEY": true},
		},
		"a merge source holding its own merge key": {
			file: "NESTED: &base\n  NESTED_KEY:\n    value: sk\n    host: a.example\n  <<: &inner\n    INNER_KEY:\n      value: sk\n      host: b.example\nROOT_KEY:\n  value: sk\n  host: c.example\n<<: *base\n",
			want: map[string]bool{"NESTED": true, "NESTED_KEY": true, "INNER_KEY": true, "ROOT_KEY": true},
		},
		"a merge value of the wrong kind": {
			file:    "MERGED_KEY:\n  value: sk\n  host: a.example\nBROKEN:\n  <<: scalar-not-a-mapping\n",
			wantErr: true,
		},
		"a key defined twice": {
			file:    "TWICE_KEY:\n  value: sk\n  host: a.example\nTWICE_KEY:\n  value: sk\n  host: b.example\n",
			wantErr: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte(tc.file), 0o600))

			names, err := SecretSpecNames(dir)

			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, names)
		})
	}
}

// TestLegacySecretSpecNames pins the legacy name lookup: an absent file defines
// nothing, a NAME=value@host line defines NAME, and a comment, a line without a
// host, or one without a name defines nothing, as the loader reads them.
func TestLegacySecretSpecNames(t *testing.T) {
	absent := t.TempDir()
	names, err := LegacySecretSpecNames(absent)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{}, names, "an absent file defines nothing")

	present := t.TempDir()
	content := "# FOO=commented@a.example\nFOO=v@a.example\n BAR = v@b.example\nNOHOST=v\n=v@c.example\n"
	require.NoError(t, os.WriteFile(filepath.Join(present, "env.secret"), []byte(content), 0o600))
	names, err = LegacySecretSpecNames(present)
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"FOO": true, "BAR": true}, names)

	unreadable := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(unreadable, "env.secret"), 0o700))
	_, err = LegacySecretSpecNames(unreadable)
	require.Error(t, err, "an unreadable file is an error, not an empty set")
	require.NotErrorIs(t, err, os.ErrNotExist)

	deleted := t.TempDir()
	deletedPath := filepath.Join(deleted, "env.secret")
	require.NoError(t, os.WriteFile(deletedPath, []byte("FOO=v@a.example\n"), 0o600))
	t.Cleanup(projectguard.Install(
		[]string{deleted},
		map[string]projectguard.Approval{deletedPath: projectguard.ApprovalOf([]byte("FOO=v@a.example\n"))},
	))
	require.NoError(t, os.Remove(deletedPath))
	_, err = LegacySecretSpecNames(deleted)
	require.ErrorIs(t, err, projectguard.ErrNotApproved, "a deleted approved file is refused, not read as absent")
}

func TestEditSecretSpecReportsWhatItReadAndWrote(t *testing.T) {
	dir := t.TempDir()
	spec := SecretSpec{Value: "v", Hosts: []string{"api.example"}}

	created, err := EditSecretSpec(dir, "FIRST", spec)
	require.NoError(t, err)
	first, err := os.ReadFile(filepath.Join(dir, "env.secret.yaml"))
	require.NoError(t, err)
	require.False(t, created.Existed)
	require.Equal(t, first, created.After)

	edited, err := EditSecretSpec(dir, "SECOND", spec)
	require.NoError(t, err)
	second, err := os.ReadFile(filepath.Join(dir, "env.secret.yaml"))
	require.NoError(t, err)
	require.True(t, edited.Existed)
	require.Equal(t, first, edited.Before)
	require.Equal(t, second, edited.After)
}

// afterSecretParsingBeforeWrite installs a one-shot competing edit at the
// boundary between parsing env.secret.yaml and checking its version before the
// write.
func afterSecretParsingBeforeWrite(t *testing.T, competingEdit func()) {
	t.Helper()
	original := beforeSecretFileCheck
	t.Cleanup(func() { beforeSecretFileCheck = original })
	ran := false
	beforeSecretFileCheck = func() {
		if ran {
			return
		}
		ran = true
		competingEdit()
	}
}

// TestEditSecretSpecFailsWhenFileChangesBeforeWrite pins the lost-update guard:
// a direct save between parsing and installing the edit leaves the competing
// bytes in place and returns a conflict, not an installed edit.
func TestEditSecretSpecFailsWhenFileChangesBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o600))
	competing := "FOO:\n  value: competing-secret\n  host: b.example\n"
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.WriteFile(path, []byte(competing), 0o600))
	})

	edit, err := EditSecretSpec(dir, "FOO", SecretSpec{Value: "new-secret", Host: "c.example"})

	require.ErrorIs(t, err, ErrSecretFileChanged)
	require.NotErrorIs(t, err, atomicwrite.ErrInstalled)
	assert.Equal(t, SecretEdit{}, edit, "a conflict installs no edit")
	assert.Equal(t, competing, readFile(t, path), "the competing edit must survive")
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "FOO")
	assert.NotContains(t, err.Error(), "competing-secret")
	assert.NotContains(t, err.Error(), "new-secret")
}

// TestWriteSecretSpecPreservesCompetingFileAndModeOnConflict pins that a
// conflict changes neither the competing bytes nor the file's mode.
func TestWriteSecretSpecPreservesCompetingFileAndModeOnConflict(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o644))
	require.NoError(t, os.Chmod(path, 0o644))
	competing := "FOO:\n  value: competing\n  host: b.example\n"
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.WriteFile(path, []byte(competing), 0o644))
	})

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "c.example"})

	require.ErrorIs(t, err, ErrSecretFileChanged)
	assert.Equal(t, competing, readFile(t, path))
	info, statErr := os.Stat(path)
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}

// TestRemoveSecretSpecFailsWhenFileChangesBeforeWrite pins the same guard for a
// removal: a competing save between parse and install aborts the removal and
// leaves the competing file untouched.
func TestRemoveSecretSpecFailsWhenFileChangesBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte(
		"FOO:\n  value: old\n  host: a.example\n"+
			"BAR:\n  value: kept\n  host: b.example\n",
	), 0o600))
	competing := "FOO:\n  value: competing-secret\n  host: c.example\n" +
		"BAR:\n  value: kept\n  host: b.example\n"
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.WriteFile(path, []byte(competing), 0o600))
	})

	err := RemoveSecretSpec(dir, "FOO")

	require.ErrorIs(t, err, ErrSecretFileChanged)
	assert.Equal(t, competing, readFile(t, path))
	assert.Contains(t, err.Error(), path)
	assert.Contains(t, err.Error(), "FOO")
	assert.NotContains(t, err.Error(), "competing-secret")
}

// TestWriteSecretSpecFailsWhenFileCreatedBeforeWrite pins that an absent file
// parsed at the start is not overwritten if another writer creates it before
// the install.
func TestWriteSecretSpecFailsWhenFileCreatedBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	competing := "BAR:\n  value: competing\n  host: b.example\n"
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.WriteFile(path, []byte(competing), 0o644))
	})

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "a.example"})

	require.ErrorIs(t, err, ErrSecretFileChanged)
	assert.Equal(t, competing, readFile(t, path))
	info, statErr := os.Stat(path)
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
}

// TestWriteSecretSpecFailsWhenFileDeletedBeforeWrite pins that a file parsed as
// present is not recreated if another writer deletes it before the install.
func TestWriteSecretSpecFailsWhenFileDeletedBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o600))
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.Remove(path))
	})

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"})

	require.ErrorIs(t, err, ErrSecretFileChanged)
	_, statErr := os.Stat(path)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "a conflict must not recreate a deleted file")
}

// TestRemoveSecretSpecFailsWhenFileDeletedBeforeWrite pins the deletion case
// for removal too: the removal does not recreate or install an empty file.
func TestRemoveSecretSpecFailsWhenFileDeletedBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o600))
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.Remove(path))
	})

	err := RemoveSecretSpec(dir, "FOO")

	require.ErrorIs(t, err, ErrSecretFileChanged)
	_, statErr := os.Stat(path)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "a conflict must not recreate a deleted file")
}

// TestWriteSecretSpecFailsWhenSymlinkRetargetedBeforeWrite pins that the
// version check cannot be redirected: retargeting the link after the parse
// aborts the write instead of editing the new destination.
func TestWriteSecretSpecFailsWhenSymlinkRetargetedBeforeWrite(t *testing.T) {
	dir := t.TempDir()
	originalTarget := filepath.Join(dir, "original.yaml")
	newTarget := filepath.Join(dir, "new.yaml")
	original := "FOO:\n  value: old\n  host: a.example\n"
	competing := "FOO:\n  value: competing\n  host: b.example\n"
	require.NoError(t, os.WriteFile(originalTarget, []byte(original), 0o600))
	require.NoError(t, os.WriteFile(newTarget, []byte(competing), 0o600))
	link := filepath.Join(dir, "env.secret.yaml")
	require.NoError(t, os.Symlink(originalTarget, link))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{link: projectguard.ApprovalOf([]byte(original))},
	))
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Symlink(newTarget, link))
	})

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "c.example"})

	require.ErrorIs(t, err, ErrSecretFileChanged)
	require.NotErrorIs(t, err, projectguard.ErrNotApproved)
	assert.Equal(t, original, readFile(t, originalTarget), "the old target must not be rewritten")
	assert.Equal(t, competing, readFile(t, newTarget), "the new target must not be rewritten")
	info, lstatErr := os.Lstat(link)
	require.NoError(t, lstatErr)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the retargeted link must survive")
	retarget, readlinkErr := os.Readlink(link)
	require.NoError(t, readlinkErr)
	assert.Equal(t, newTarget, retarget)
}

// TestWriteSecretSpecFailsWhenDanglingSymlinkChangesBeforeWrite pins that a
// dangling link's identity is part of the parsed version: retargeting or
// removing the link, or creating its target, between parse and install is a
// conflict rather than an uncontended replacement.
func TestWriteSecretSpecFailsWhenDanglingSymlinkChangesBeforeWrite(t *testing.T) {
	for name, tc := range map[string]struct {
		competingEdit func(t *testing.T, dir, link string)
		assertKept    func(t *testing.T, dir, link string)
	}{
		"retargeted to another missing path": {
			competingEdit: func(t *testing.T, dir, link string) {
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.Symlink(filepath.Join(dir, "other-missing.yaml"), link))
			},
			assertKept: func(t *testing.T, dir, link string) {
				linkTarget, err := os.Readlink(link)
				require.NoError(t, err)
				assert.Equal(t, filepath.Join(dir, "other-missing.yaml"), linkTarget)
				_, statErr := os.Stat(filepath.Join(dir, "other-missing.yaml"))
				assert.ErrorIs(t, statErr, os.ErrNotExist, "a conflict must not create the new link's target")
			},
		},
		"removed": {
			competingEdit: func(t *testing.T, _ string, link string) {
				require.NoError(t, os.Remove(link))
			},
			assertKept: func(t *testing.T, _ string, link string) {
				_, statErr := os.Lstat(link)
				assert.ErrorIs(t, statErr, os.ErrNotExist, "a conflict must not recreate a deleted link")
			},
		},
		"target created": {
			competingEdit: func(t *testing.T, dir, _ string) {
				require.NoError(t, os.WriteFile(
					filepath.Join(dir, "missing.yaml"),
					[]byte("BAR:\n  value: competing\n  host: b.example\n"),
					0o600,
				))
			},
			assertKept: func(t *testing.T, dir, _ string) {
				assert.Equal(t, "BAR:\n  value: competing\n  host: b.example\n",
					readFile(t, filepath.Join(dir, "missing.yaml")))
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			link := filepath.Join(dir, "env.secret.yaml")
			require.NoError(t, os.Symlink(filepath.Join(dir, "missing.yaml"), link))
			afterSecretParsingBeforeWrite(t, func() { tc.competingEdit(t, dir, link) })

			err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "a.example"})

			require.ErrorIs(t, err, ErrSecretFileChanged)
			tc.assertKept(t, dir, link)
		})
	}
}

// TestSecretFileReplacedByFIFOBeforeWriteFailsPromptly pins that the version
// check rejects a non-regular replacement without opening it: opening a FIFO
// with no writer would block instead of reporting the competing edit.
func TestSecretFileReplacedByFIFOBeforeWriteFailsPromptly(t *testing.T) {
	operations := map[string]func(dir string) error{
		"write": func(dir string) error {
			return WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "b.example"})
		},
		"remove": func(dir string) error {
			return RemoveSecretSpec(dir, "FOO")
		},
	}
	for name, operation := range operations {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "env.secret.yaml")
			require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: old\n  host: a.example\n"), 0o600))
			var replaceErr error
			afterSecretParsingBeforeWrite(t, func() {
				if err := os.Remove(path); err != nil {
					replaceErr = err
					return
				}
				replaceErr = syscall.Mkfifo(path, 0o600)
			})

			done := make(chan error, 1)
			go func() { done <- operation(dir) }()
			var err error
			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("secret file write blocked on the FIFO instead of reporting a conflict")
			}

			require.NoError(t, replaceErr, "replace the secret file with a FIFO")
			require.ErrorIs(t, err, ErrSecretFileChanged)
			assert.Contains(t, err.Error(), path)
			assert.Contains(t, err.Error(), "FOO")
			info, lstatErr := os.Lstat(path)
			require.NoError(t, lstatErr)
			assert.NotZero(t, info.Mode()&os.ModeNamedPipe, "the competing FIFO must survive")
		})
	}
}

// TestSecretWriteConflictLeavesProjectguardApprovalUnchanged pins that a
// conflict does not accept the competing bytes into the project guard: after
// restoring the approved bytes, the guard still recognises them.
func TestSecretWriteConflictLeavesProjectguardApprovalUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	original := "FOO:\n  value: old\n  host: a.example\n"
	require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{path: projectguard.ApprovalOf([]byte(original))},
	))
	afterSecretParsingBeforeWrite(t, func() {
		require.NoError(t, os.WriteFile(path, []byte("FOO:\n  value: competing\n  host: b.example\n"), 0o600))
	})

	err := WriteSecretSpec(dir, "FOO", SecretSpec{Value: "new", Host: "c.example"})
	require.ErrorIs(t, err, ErrSecretFileChanged)

	require.NoError(t, os.WriteFile(path, []byte(original), 0o600))
	approved, readErr := projectguard.ReadFile(path, os.ReadFile)
	require.NoError(t, readErr, "the approved digest must still be the original bytes")
	assert.Equal(t, original, string(approved))
}

// TestEditSecretSpecReportsInstalledEditOnErrInstalled pins that the existing
// ErrInstalled contract is unchanged: an error after the rename still returns
// the in-place edit, not a conflict.
func TestEditSecretSpecReportsInstalledEditOnErrInstalled(t *testing.T) {
	dir := t.TempDir()
	original := writeSecretFile
	t.Cleanup(func() { writeSecretFile = original })
	writeSecretFile = func(path string, data []byte, perm os.FileMode) error {
		if err := original(path, data, perm); err != nil {
			return err
		}
		return fmt.Errorf("sync dir: %w", atomicwrite.ErrInstalled)
	}

	edit, err := EditSecretSpec(dir, "FOO", SecretSpec{Value: "v", Host: "a.example"})

	require.ErrorIs(t, err, atomicwrite.ErrInstalled)
	require.NotErrorIs(t, err, ErrSecretFileChanged)
	assert.False(t, edit.Existed)
	assert.Equal(t, edit.After, []byte(readFile(t, secretPath(dir))))
	assert.Equal(t, map[string]SecretSpec{"FOO": {Value: "v", Host: "a.example"}}, readBackSpecs(t, dir))
}
