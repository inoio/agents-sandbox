package journeys

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/agent"
	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
)

// ScopeWant is the evidence a journey expects in the per-slug user scope beyond
// the scoped credential, which every learn journey asserts: the harness's
// managed-config keys (LearnFacts.ManagedConfigKeys), and the credential as the
// the managed config's reference to it. What the keys and the env var are
// is the adapter's; whether the journey's path produces them is the journey's.
type ScopeWant struct {
	ManagedConfig bool
	Placeholder   bool
	// HeaderFields are the request headers the credential is scoped to. A
	// provider's inline key names none in its config entry, so a header can only
	// come from the observation.
	HeaderFields []string
}

// scopeExpectation is a ScopeWant resolved against a harness's learn facts: the
// credential's env-var name, the hosts it is scoped to, the config keys the
// managed config must carry, and whether it carries the placeholder. It is
// deliberately semantic, never a full-file golden.
type scopeExpectation struct {
	envVar       string
	value        string
	hosts        []string
	headerFields []string
	configKeys   []string
	placeholder  bool
	reference    string
}

// expectation resolves want against learn for the stub's host: the stub's key
// as the credential's value, and the placeholder only where the harness's
// managed config can hold the credential.
func (want ScopeWant) expectation(learn LearnFacts, host string) scopeExpectation {
	var configKeys []string
	if want.ManagedConfig {
		configKeys = learn.ManagedConfigKeys
	}
	return scopeExpectation{
		envVar:       learn.CredentialEnvVar,
		value:        stubProviderAPIKey,
		hosts:        []string{host},
		headerFields: want.HeaderFields,
		configKeys:   configKeys,
		placeholder:  want.Placeholder && learn.ManagedConfigHoldsCredential,
		reference:    learn.CredentialReference,
	}
}

// learnFacts returns the harness's learn facts, or an error naming a harness no
// learn-mode journey can cover yet.
func learnFacts(c *Context) (LearnFacts, error) {
	if c.Harness.Learn == nil {
		return LearnFacts{}, fmt.Errorf("the %s adapter declares no learn facts", c.Agent)
	}
	return *c.Harness.Learn, nil
}

// StepAssertScopeWritten asserts want's semantic effects in the per-slug user
// scope the run wrote: the credential's env-var name and hosts in
// env.secret.yaml, and the expected config keys with the ${ENVVAR} placeholder
// in the managed agent config.
func StepAssertScopeWritten(want ScopeWant) Step {
	return AsCheck(Step{Name: "the per-slug scope holds the learned credential", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		host, err := contextStubHost(c)
		if err != nil {
			return err
		}
		expectation := want.expectation(learn, host)
		if err := assertSecretScope(dir, expectation); err != nil {
			return err
		}
		return assertManagedConfig(dir, c.Agent, expectation)
	}})
}

// StepAssertNoLearnedCredential asserts the per-slug env.secret.yaml declares
// no credential for the harness and credentialValue is absent from every config
// scope. Its errors identify the file but never include the credential value.
func StepAssertNoLearnedCredential(credentialValue string) Step {
	return AsCheck(Step{Name: "the credential value is absent from every config scope", Run: func(c *Context) error {
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		if err := assertSecretScopeAbsent(dir, learn.CredentialEnvVar); err != nil {
			return err
		}
		scopes := journeyConfigScopes(c, filepath.Base(dir))
		return assertCredentialValueAbsent(scopes, credentialValue)
	}})
}

// assertSecretScopeAbsent checks env.secret.yaml in dir holds no declaration
// for envVar; a missing file is already empty.
func assertSecretScopeAbsent(dir, envVar string) error {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
	path := scope.EnvSecretYAMLFile()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var learned map[string]envsecret.SecretSpec
	if err := yaml.Unmarshal(data, &learned); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	if _, declared := learned[envVar]; declared {
		return fmt.Errorf("env.secret.yaml declares %s", envVar)
	}
	return nil
}

var (
	walkCredentialScopeFiles = filepath.WalkDir
	readCredentialScopeFile  = os.ReadFile
)

// assertCredentialValueAbsent scans every file under each config scope without
// ever including value in a diagnostic.
func assertCredentialValueAbsent(scopes []configpaths.ConfigScope, credentialValue string) error {
	if credentialValue == "" {
		return errors.New("the credential value to exclude is empty")
	}
	for _, scope := range scopes {
		leakedFile, err := credentialValueFileInScope(scope.Dir, credentialValue)
		if err != nil {
			return err
		}
		if leakedFile != "" {
			return fmt.Errorf(
				"config file %s contains a credential value that should be absent (value withheld)",
				leakedFile,
			)
		}
	}
	return nil
}

func credentialValueFileInScope(scopeDir, credentialValue string) (string, error) {
	info, err := os.Stat(scopeDir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("inspect config scope %s: %w", scopeDir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("config scope %s is not a directory", scopeDir)
	}

	scan := credentialScopeScan{credentialValue: credentialValue}
	if err := walkCredentialScopeFiles(scopeDir, scan.visit); err != nil {
		return "", fmt.Errorf("read config scope %s: %w", scopeDir, err)
	}
	return scan.leakedFile, nil
}

type credentialScopeScan struct {
	credentialValue string
	leakedFile      string
}

func (scan *credentialScopeScan) visit(path string, _ fs.DirEntry, walkErr error) error {
	if walkErr != nil {
		return walkErr
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	data, err := readCredentialScopeFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	if strings.Contains(string(data), scan.credentialValue) {
		scan.leakedFile = path
		// gomutants:disable-next-line RETURN_ERROR_NIL reason="leakedFile is checked after the walk, so continuing after a match still returns an error"
		return filepath.SkipAll
	}
	return nil
}

// StepAssertScopeExcludesHostLoginStore asserts no file in the per-slug scope's
// managed agent config is the harness's host login store
// (Harness.Learn.HostLoginStore): none takes the store's file name, and none
// holds its content, which catches a copy under another name as long as the
// store holds no static value the host seed would rewrite. A login credential
// store such as opencode's auth.json must never be copied into the scope, and
// its absence is not covered by the key/placeholder checks.
func StepAssertScopeExcludesHostLoginStore() Step {
	return AsCheck(Step{Name: "the per-slug scope excludes the host login store", Run: func(c *Context) error {
		learn, err := learnFacts(c)
		if err != nil {
			return err
		}
		if len(learn.HostLoginStore) == 0 {
			return fmt.Errorf("the %s adapter declares no host login store", c.Agent)
		}
		dir, err := journeyScopeDir(c)
		if err != nil {
			return err
		}
		files, err := managedConfigFiles(dir, c.Agent)
		if err != nil {
			return err
		}
		for relPath, content := range learn.HostLoginStore {
			for path, data := range files {
				if filepath.Base(path) == filepath.Base(relPath) || strings.Contains(data, content) {
					return fmt.Errorf(
						"the per-slug scope copied the host login store %s as %s, which the host seed must drop",
						relPath,
						path,
					)
				}
			}
		}
		return nil
	}})
}

// assertSecretScope checks env.secret.yaml in dir for the wanted env-var name,
// value, and host and header scoping. Its errors name paths, names and scopes
// only, never the file content or a secret value.
func assertSecretScope(dir string, want scopeExpectation) error {
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
	path := scope.EnvSecretYAMLFile()
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	var learned map[string]envsecret.SecretSpec
	if err := yaml.Unmarshal(data, &learned); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	secret, declared := learned[want.envVar]
	if !declared {
		return fmt.Errorf("env.secret.yaml does not declare %s", want.envVar)
	}
	if secret.Value != want.value {
		return fmt.Errorf("env.secret.yaml declares %s with a value other than expected", want.envVar)
	}
	hosts := secret.Hosts
	if secret.Host != "" {
		hosts = append(hosts, secret.Host)
	}
	if !slices.Equal(hosts, want.hosts) {
		return fmt.Errorf("env.secret.yaml scopes %s to hosts %v, want %v", want.envVar, hosts, want.hosts)
	}
	if len(want.headerFields) != 0 && !slices.Equal(secret.HeaderFields, want.headerFields) {
		return fmt.Errorf(
			"env.secret.yaml scopes %s to headers %v, want %v",
			want.envVar, secret.HeaderFields, want.headerFields,
		)
	}
	return nil
}

// assertManagedConfig checks the managed agent config in dir for the wanted
// config keys and the ${ENVVAR} placeholder.
func assertManagedConfig(dir, agentName string, want scopeExpectation) error {
	if len(want.configKeys) == 0 && !want.placeholder {
		return nil
	}
	text, err := managedConfigText(dir, agentName)
	if err != nil {
		return err
	}
	for _, key := range want.configKeys {
		if !strings.Contains(text, key) {
			return fmt.Errorf("the managed agent config in %s does not carry key %q:\n%s", dir, key, text)
		}
	}
	if want.placeholder {
		return assertCredentialReference(dir, text, want)
	}
	return nil
}

// assertCredentialReference checks that the managed config text refers to the
// credential by the harness's reference form, ${ENVVAR} by default.
func assertCredentialReference(dir, text string, want scopeExpectation) error {
	if want.envVar == "" {
		return errors.New("a placeholder assertion needs the credential's env-var name")
	}
	placeholder := want.reference
	if placeholder == "" {
		placeholder = "${" + want.envVar + "}"
	} else {
		// A write-back re-encodes TOML, which quotes strings with ' where the
		// seed's substitution keeps ".
		text = strings.ReplaceAll(text, "'", `"`)
		if strings.Contains(text, "experimental_bearer_token") {
			return fmt.Errorf("the managed agent config in %s still carries an inline token:\n%s", dir, text)
		}
	}
	if !strings.Contains(text, placeholder) {
		return fmt.Errorf("the managed agent config in %s does not carry %s:\n%s", dir, placeholder, text)
	}
	return nil
}

// readConfigFiles adds every config file under dir, recursively, to files: a
// regular file or a symlink to one, skipping an installed package tree
// (node_modules), whose text is not config. A missing dir adds nothing, so the
// absence of a managed config is reported by the assertions, not as an I/O
// error.
func readConfigFiles(dir string, files map[string]string) error {
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		files[path] = string(data)
		return nil
	})
	if err != nil {
		return fmt.Errorf("read %s: %w", dir, err)
	}
	return nil
}

// managedConfigText is the concatenated content of managedConfigFiles.
func managedConfigText(dir, agentName string) (string, error) {
	files, err := managedConfigFiles(dir, agentName)
	if err != nil {
		return "", err
	}
	var text strings.Builder
	for _, path := range slices.Sorted(maps.Keys(files)) {
		text.WriteString(files[path])
	}
	return text.String(), nil
}

// managedConfigFiles maps every config file under each of the agent's config
// dirs in the per-slug scope at dir to its content, so an assertion does not
// depend on which config dir the read-back or the host seed writes to.
func managedConfigFiles(dir, agentName string) (map[string]string, error) {
	profile, ok := agent.Lookup(agentName)
	if !ok {
		return nil, fmt.Errorf("unknown agent %q", agentName)
	}
	names, err := agent.ConfigDirNames(profile)
	if err != nil {
		return nil, fmt.Errorf("agent %s config-dir names: %w", agentName, err)
	}
	scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
	files := map[string]string{}
	for _, name := range names {
		if err := readConfigFiles(scope.AgentConfigDir(name), files); err != nil {
			return nil, err
		}
	}
	return files, nil
}
