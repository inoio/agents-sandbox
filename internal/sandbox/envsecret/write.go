package envsecret

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"go.yaml.in/yaml/v4"
	oneyaml "oneyaml.dev/go"

	"github.com/inoio/agents-sandbox/internal/atomicwrite"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configread"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/yamlfmt"
)

// secretFileName is the structured secret file the writer edits, inside the
// directory the caller resolved (a config scope directory).
const secretFileName = configpaths.EnvSecretFileName + ".yaml"

// writeSecretFile is the durable writer the secret store edits through. Tests
// substitute it to exercise the write-failure path a full disk or a vanished
// directory otherwise produces.
var writeSecretFile = atomicwrite.WriteFileMode

// beforeSecretFileCheck runs after a secret file is parsed and before its
// version is checked and the edit installed. Tests substitute it to make a
// competing edit land deterministically in that window.
var beforeSecretFileCheck = func() {}

// ErrSecretFileChanged reports that env.secret.yaml at the link-resolved path
// no longer has the existence and bytes the operation parsed, so the edit or
// removal was abandoned rather than overwriting a competing edit.
var ErrSecretFileChanged = errors.New("secret file changed since it was parsed")

// secretFileVersion is the version of env.secret.yaml an operation parsed: the
// link-resolved target path, whether the file existed, its exact bytes, and the
// destination of a dangling symlink. An absent file, an empty file, and a
// dangling symlink are different versions.
type secretFileVersion struct {
	target         string
	existed        bool
	bytes          []byte
	danglingTarget string
}

// SecretEdit is what one write of env.secret.yaml read and what it wrote.
type SecretEdit struct {
	// Existed is false when the write found no file; Before is then empty.
	Existed       bool
	Before, After []byte
}

// WriteSecretSpec merges one keyed secret spec into <dir>/env.secret.yaml,
// creating the file mode 0600 when absent and preserving every other key and
// comment. It never writes a spec with an empty value or with neither hosts nor
// an explicit dangerous flag (that spec would be dropped at VM build). A
// competing edit since the file was parsed aborts with ErrSecretFileChanged.
func WriteSecretSpec(dir, envVar string, spec SecretSpec) error {
	_, err := EditSecretSpec(dir, envVar, spec)
	return err
}

// EditSecretSpec is WriteSecretSpec, also returning the edit it made, so a
// caller can tell its own write from anyone else's. An error wrapping
// atomicwrite.ErrInstalled comes with the edit, which is in place. A conflict
// with a competing edit returns ErrSecretFileChanged and no edit.
func EditSecretSpec(dir, envVar string, spec SecretSpec) (SecretEdit, error) {
	if reason, refused := refuseWrite(envVar, spec); refused {
		return SecretEdit{}, fmt.Errorf("write secret %q: %s", envVar, reason)
	}
	document, version, err := readSecretDocument(dir)
	if err != nil {
		return SecretEdit{}, err
	}
	// An unedited document renders the bytes it was parsed from.
	before := bytes.Clone(document.Bytes())
	if err := setEntry(document, envVar, secretSpecValue(spec)); err != nil {
		return SecretEdit{}, fmt.Errorf("write secret %q in %s: %w", envVar, filepath.Join(dir, secretFileName), err)
	}
	edit := SecretEdit{Existed: version.existed, Before: before, After: document.Bytes()}
	if err := writeSecretDocument(dir, envVar, document, version); err != nil {
		if errors.Is(err, ErrSecretFileChanged) {
			return SecretEdit{}, err
		}
		return edit, err
	}
	return edit, nil
}

// RemoveSecretSpec deletes envVar from <dir>/env.secret.yaml, preserving the
// rest; a no-op when the file or key is absent, and an abort with
// ErrSecretFileChanged when a competing edit landed after the parse.
func RemoveSecretSpec(dir, envVar string) error {
	document, version, err := readSecretDocument(dir)
	if err != nil {
		return err
	}
	pointer, found, err := entryValuePointer(document, envVar)
	if err != nil {
		return fmt.Errorf("remove secret %q from %s: %w", envVar, filepath.Join(dir, secretFileName), err)
	}
	if !found {
		return nil
	}
	if err := document.Remove(pointer); err != nil {
		return fmt.Errorf("remove secret %q from %s: %w", envVar, filepath.Join(dir, secretFileName), err)
	}
	return writeSecretDocument(dir, envVar, document, version)
}

// refuseWrite reports why a spec must not be persisted, or that it may be.
// BuildSecretsFromSpecs drops a spec with no value, or with neither hosts nor
// the explicit dangerous flag, so persisting one would record a secret the VM
// never provisions. An empty key is refused too: it is the file's YAML key, and
// the runtime refuses to boot an empty env name.
func refuseWrite(envVar string, spec SecretSpec) (string, bool) {
	switch {
	case envVar == "":
		return "environment variable name is empty", true
	case spec.Value == "":
		return "value is empty", true
	case spec.Host == "" && len(spec.Hosts) == 0 && !spec.AllowAnyHostDangerous:
		return "no hosts and no allow_any_host_dangerous; the spec would be dropped at VM build", true
	default:
		return "", false
	}
}

// secretSpecValue renders a spec as the mapping the YAML loader decodes into
// SecretSpec: the same field names, omitempty-style, so a written entry never
// carries a field the spec did not set.
func secretSpecValue(spec SecretSpec) map[string]any {
	value := map[string]any{"value": spec.Value}
	if spec.Host != "" {
		value["host"] = spec.Host
	}
	if len(spec.Hosts) > 0 {
		value["hosts"] = spec.Hosts
	}
	if len(spec.HeaderFields) > 0 {
		value["header_fields"] = spec.HeaderFields
	}
	if spec.Placeholder != "" {
		value["placeholder"] = spec.Placeholder
	}
	if spec.AllowAnyHostDangerous {
		value["allow_any_host_dangerous"] = true
	}
	return value
}

// secretPath returns the file the writer edits in dir.
func secretPath(dir string) string {
	return filepath.Join(dir, secretFileName)
}

// parseSecretDocument parses dir's env.secret.yaml losslessly, so an edit keeps
// every other key, comment and style. An absent file yields an empty document
// and existed false. A file the loader cannot parse yields an error: editing it
// would silently drop content the launcher previously skipped with a warning.
func parseSecretDocument(dir string) (*oneyaml.Document, bool, error) {
	document, version, err := readSecretDocument(dir)
	return document, version.existed, err
}

// readSecretDocument parses dir's env.secret.yaml and records the version it
// read: the link-resolved target, whether the file existed, the exact bytes
// parsed, and a dangling link's destination.
func readSecretDocument(dir string) (*oneyaml.Document, secretFileVersion, error) {
	path := secretPath(dir)
	target := resolvedSecretTarget(path)
	data, err := readSecretFileAt(path)
	switch {
	// A refusal wraps fs.ErrNotExist when the approved file has been deleted, so
	// it must be checked before the absent-file branch.
	case errors.Is(err, projectguard.ErrNotApproved):
		return nil, secretFileVersion{}, err
	case errors.Is(err, os.ErrNotExist):
		// An absent file is an empty document; oneyaml.Parse of no input
		// cannot fail.
		document, _ := oneyaml.Parse(nil, oneyaml.Untrusted())
		return document, secretFileVersion{
			target: target, existed: false, bytes: nil,
			danglingTarget: danglingSymlinkTarget(path),
		}, nil
	case err != nil:
		return nil, secretFileVersion{}, err
	}
	document, err := oneyaml.Parse(data, oneyaml.Untrusted())
	if err != nil {
		return nil, secretFileVersion{}, yamlfmt.WrapErr(path, err)
	}
	return document, secretFileVersion{target: target, existed: true, bytes: data, danglingTarget: ""}, nil
}

// ValidateSecretFile reports whether dir's env.secret.yaml can be edited: it is
// absent, or it parses. It returns the parse or trust-gate error otherwise and
// writes nothing, so a caller that plans several writes can refuse a finding
// whose secret file cannot be edited before the first write runs.
func ValidateSecretFile(dir string) error {
	_, _, err := parseSecretDocument(dir)
	return err
}

// SecretSpecNames returns the env-var names dir's env.secret.yaml declares: the
// keys the session loader's YAML decode reaches when it reads the file into
// specs, so a name a merge key declares — through an alias, a list of mappings,
// or a merge source's own merge key — counts as declared. An absent file
// declares none; a file the loader cannot parse is an error, so a caller that
// must not install a placeholder without its secret can refuse rather than
// assume absence.
func SecretSpecNames(dir string) (map[string]bool, error) {
	document, _, err := parseSecretDocument(dir)
	if err != nil {
		return nil, err
	}
	return decodeSpecNames(document.Bytes(), secretPath(dir))
}

// decodeSpecNames are a YAML document's top-level mapping keys, read the way the
// session loader decodes a secret file: merge keys expand, and a spec body the
// SecretSpec binding would reject still contributes its name. The error names
// the file and the failure kind alone, never the failed YAML content.
func decodeSpecNames(data []byte, path string) (map[string]bool, error) {
	var decoded map[string]any
	if err := yaml.Unmarshal(data, &decoded); err != nil {
		return nil, fmt.Errorf("read %s: %s", path, safeYAMLDiagnostic(err))
	}
	names := make(map[string]bool, len(decoded))
	for name := range decoded {
		names[name] = true
	}
	return names, nil
}

// LegacySecretSpecNames returns the env-var names dir's legacy env.secret
// defines, read as the loader reads them: a line without a host defines none.
// An absent file defines none; a file the project guard refuses or that cannot
// be read is an error.
func LegacySecretSpecNames(dir string) (map[string]bool, error) {
	data, err := readSecretFileAt(filepath.Join(dir, configpaths.EnvSecretFileName))
	// A refusal wraps fs.ErrNotExist when the approved file has been deleted, so
	// it is an error although it also reads as absent. An absent file parses as
	// no lines.
	if errors.Is(err, projectguard.ErrNotApproved) || err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	names := map[string]bool{}
	for name := range parseLegacySpecs(data, func(string, string) {}) {
		names[name] = true
	}
	return names, nil
}

// readSecretFileAt reads path through the project guard, verifying the approved
// bytes at the link path the guard keys its approval on; the read itself follows
// a symlink to its target, so a symlinked file is read at its target while
// verified as the approved link. A guard refusal and an absent file are both
// returned unwrapped and unmodified: parseSecretDocument tells them apart by
// errors.Is, and a refusal also wraps fs.ErrNotExist when the approved file has
// been deleted.
func readSecretFileAt(path string) ([]byte, error) {
	// The file is a project secret file, so the read is verified against the
	// approved content the trust gate installed.
	data, err := projectguard.ReadFile(path, configread.ReadFile)
	if err == nil {
		return data, nil
	}
	if errors.Is(err, projectguard.ErrNotApproved) || errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return nil, fmt.Errorf("read %s: %w", path, err)
}

// setEntry sets mapping key to value in document, replacing the entry of the
// same literal key when present and appending it otherwise.
func setEntry(document *oneyaml.Document, key string, value any) error {
	if !document.Root().IsValid() {
		return document.Set("", map[string]any{key: value})
	}
	return document.Set(oneyaml.Pointer(key), value)
}

// entryValuePointer returns the pointer of the mapping entry whose key is
// literally key, and whether that entry exists. The document's own pointer is
// compared against the entry's, so a key oneyaml escapes (a '/' or '~' becomes
// "~1"/"~0") is still the entry that a later write replaces.
func entryValuePointer(document *oneyaml.Document, key string) (string, bool, error) {
	for existingKey, existingValue := range document.Root().Entries() {
		if existingKey.Value() != key {
			continue
		}
		pointer, err := existingValue.Pointer()
		if err != nil {
			return "", false, err
		}
		return pointer, true, nil
	}
	return "", false, nil
}

// writeSecretDocument writes document to dir's env.secret.yaml atomically,
// creating the file mode 0600 when it did not exist and keeping an existing
// file's permissions. It first verifies that the link-resolved target still has
// the version parsed; a mismatch aborts with ErrSecretFileChanged before any
// bytes or mode change and before the project guard accepts anything. The write
// targets the same link-resolved path it checked, so a symlinked secret file is
// edited at its target rather than replaced by a regular file, while a
// dangling symlink is replaced by a regular file. The edited bytes are accepted
// as the approved project content, so a later read in the same command does not
// refuse the write.
func writeSecretDocument(dir, envVar string, document *oneyaml.Document, version secretFileVersion) error {
	beforeSecretFileCheck()
	path := secretPath(dir)
	target, err := checkedSecretTarget(path, envVar, version)
	if err != nil {
		return err
	}
	perm := os.FileMode(0o600)
	if version.existed {
		if info, err := os.Stat(target); err == nil {
			perm = info.Mode().Perm()
		}
	}
	edited := document.Bytes()
	if err := writeSecretFile(target, edited, perm); err != nil {
		return err
	}
	projectguard.Accept(path, edited)
	return nil
}

// checkedSecretTarget verifies that path still resolves to the version's target
// and holds the parsed existence and exact bytes, returning the link-resolved
// target to write. A dangling symlink matches only the same dangling destination
// and is replaced in place; any other difference is a competing edit and fails
// with ErrSecretFileChanged naming the file and env-var name only.
func checkedSecretTarget(path, envVar string, version secretFileVersion) (string, error) {
	target := resolvedSecretTarget(path)
	changed := func() error {
		return fmt.Errorf("secret %q in %s: %w", envVar, path, ErrSecretFileChanged)
	}
	if target != version.target {
		return "", changed()
	}
	if !version.existed {
		if version.danglingTarget != "" {
			if danglingSymlinkTarget(path) != version.danglingTarget {
				return "", changed()
			}
			return target, nil
		}
		if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
			return "", changed()
		}
		return target, nil
	}
	// Only a regular file is read: a FIFO would block, and any other type is
	// not the file that was parsed.
	info, err := os.Lstat(target)
	if err != nil || !info.Mode().IsRegular() {
		return "", changed()
	}
	current, err := configread.ReadFile(target)
	if err != nil || !bytes.Equal(current, version.bytes) {
		return "", changed()
	}
	return target, nil
}

// resolvedSecretTarget returns path's link target when it is a symlink and that
// target resolves, and path itself otherwise. An absent file resolves to itself,
// which is where a created file belongs.
func resolvedSecretTarget(path string) string {
	target, err := filepath.EvalSymlinks(path)
	if err != nil {
		return path
	}
	return target
}

// danglingSymlinkTarget returns the path a symlink at path points to with its
// existing prefix resolved, or "" when path is not a symlink. It resolves a
// missing destination too, so retargeting a dangling link changes the result
// and an absent path is told apart from a dangling one.
func danglingSymlinkTarget(path string) string {
	target, err := os.Readlink(path)
	if err != nil {
		return ""
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	return resolvePathPrefix(target)
}

// resolvePathPrefix resolves path's symlinks and leaves the missing suffix as
// it is, so a dangling destination still reports its resolved location.
func resolvePathPrefix(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved
	}
	// Resolution stops at "/" or ".", both of which EvalSymlinks resolves even
	// when the suffix below them is missing.
	return filepath.Join(resolvePathPrefix(filepath.Dir(path)), filepath.Base(path))
}
