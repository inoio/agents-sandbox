package journeys

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestStepAssertScopeExcludesHostLoginStore pins the host-seed login-store guard: a file the
// seed must drop must not appear anywhere in the scope's managed agent config,
// under whatever name, so a copied login store fails the step rather than
// passing the key/placeholder checks.
func TestStepAssertScopeExcludesHostLoginStore(t *testing.T) {
	t.Parallel()
	const agentName = "opencode2"
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
		t.Fatalf("create project dir: %v", err)
	}
	ctx := &Context{TB: t, Root: root, Agent: agentName, Harness: opencode2Harness, Home: t.TempDir()}

	scopeDir, err := journeyScopeDir(ctx)
	if err != nil {
		t.Fatalf("journeyScopeDir: %v", err)
	}
	configDir := filepath.Join(scopeDir, agentName)
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatalf("create scope config dir: %v", err)
	}
	// A copy under another name, in a nested dir, is still the login store.
	loginStore := filepath.Join(configDir, "nested", "copied-store.json")
	if err := os.MkdirAll(filepath.Dir(loginStore), 0o750); err != nil {
		t.Fatalf("create nested dir: %v", err)
	}
	content := opencode2Harness.Learn.HostLoginStore[opencodeLoginStoreRelPath]
	if err := os.WriteFile(loginStore, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", loginStore, err)
	}
	if err := StepAssertScopeExcludesHostLoginStore().Run(ctx); err == nil {
		t.Error("a copied login store: got nil error, want failure")
	} else if !strings.Contains(err.Error(), "must drop") {
		t.Errorf("error = %v, want the copied-login-store failure", err)
	}
	if err := os.Remove(loginStore); err != nil {
		t.Fatalf("remove %s: %v", loginStore, err)
	}
	if err := StepAssertScopeExcludesHostLoginStore().Run(ctx); err != nil {
		t.Errorf("an absent login store: %v", err)
	}

	unknownRoot := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(unknownRoot, "nonexistent"), 0o750); err != nil {
		t.Fatalf("create the unknown agent's project dir: %v", err)
	}
	unknown := &Context{TB: t, Root: unknownRoot, Agent: "nonexistent", Harness: opencode2Harness, Home: t.TempDir()}
	if err := StepAssertScopeExcludesHostLoginStore().Run(unknown); err == nil {
		t.Error("an unknown agent: got nil error, want failure")
	} else if !strings.Contains(err.Error(), "unknown agent") {
		t.Errorf("error = %v, want the unknown-agent failure", err)
	}

	if err := StepAssertScopeExcludesHostLoginStore().Run(&Context{TB: t, Agent: agentName}); err == nil {
		t.Error("an adapter without a login store: got nil error, want failure")
	}
}

func TestStepAssertNoLearnedCredential(t *testing.T) {
	t.Parallel()
	c := upgradeContext(t, opencode2AgentName, opencode2Harness)
	step := StepAssertNoLearnedCredential(stubProviderAPIKey)
	if err := step.Run(c); err != nil {
		t.Errorf("a missing env.secret.yaml: %v", err)
	}
	dir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(dir, "env.secret.yaml")
	writeTestFile(t, secretFile, "OTHER:\n  value: v\n  host: h.example\n")
	if err := step.Run(c); err != nil {
		t.Errorf("another credential only: %v", err)
	}
	writeTestFile(t, secretFile, stubCredentialEnvVar+":\n  value: v\n  host: h.example\n")
	if err := step.Run(c); err == nil ||
		!strings.Contains(err.Error(), "declares "+stubCredentialEnvVar) {
		t.Errorf("the learned credential: %v", err)
	}
	writeTestFile(t, secretFile, stubCredentialEnvVar+": [\n")
	if err := step.Run(c); err == nil ||
		!strings.Contains(err.Error(), "decode") || errors.Unwrap(err) == nil {
		t.Errorf("a malformed secret file: %v", err)
	}
	if err := os.Remove(secretFile); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secretFile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := step.Run(c); err == nil ||
		!strings.Contains(err.Error(), "read") || errors.Unwrap(err) == nil {
		t.Errorf("an unreadable secret file: %v", err)
	}
	noFacts := &Context{TB: t, Root: c.Root, Agent: opencode2AgentName, Harness: Harness{}, Home: c.Home}
	if err := step.Run(noFacts); err == nil ||
		!strings.Contains(err.Error(), "learn facts") {
		t.Errorf("without learn facts: %v", err)
	}
	noProject := &Context{
		TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir(),
	}
	_, cause := journeyScopeDir(noProject)
	err = step.Run(noProject)
	if cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("a missing project: %v, want %v", err, cause)
	}
}

func TestStepAssertNoLearnedCredentialRejectsDeclinedValueFromEveryConfigScope(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		kind configpaths.ScopeKind
	}{
		{name: "generic user", kind: configpaths.ScopeGenericUser},
		{name: "per-slug user", kind: configpaths.ScopePerSlugUser},
		{name: "project", kind: configpaths.ScopeProject},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			c := upgradeContext(t, claudeCodeAgentName, claudeCodeHarness)
			perSlugDir, err := journeyScopeDir(c)
			if err != nil {
				t.Fatalf("journeyScopeDir: %v", err)
			}
			scopeDir := map[configpaths.ScopeKind]string{
				configpaths.ScopeGenericUser: filepath.Join(c.Home, isolatedConfigDir, launcherConfigDirName),
				configpaths.ScopePerSlugUser: perSlugDir,
				configpaths.ScopeProject:     filepath.Join(c.LaunchDirectory(), configpaths.ProjectConfigDir),
				configpaths.ScopeGroup:       "",
			}[test.kind]
			if scopeDir == "" {
				t.Fatalf("no directory for config scope %s", test.name)
			}
			writeTestFile(t, filepath.Join(scopeDir, "alternate-credential.json"),
				`{"OTHER_API_KEY":"`+exposedLoginKeyValue+`"}`)

			err = StepAssertNoLearnedCredential(exposedLoginKeyValue).Run(c)
			if err == nil {
				t.Fatal("the declined credential in another config file was not rejected")
			}
			if strings.Contains(err.Error(), exposedLoginKeyValue) {
				t.Fatal("the assertion error exposed the declined credential value")
			}
		})
	}
}

func TestAssertCredentialValueAbsentRejectsAnEmptyValue(t *testing.T) {
	t.Parallel()
	if err := assertCredentialValueAbsent(nil, ""); err == nil {
		t.Fatal("an empty credential value was accepted")
	}
}

func TestAssertCredentialValueAbsentReportsScopeInspectionErrors(t *testing.T) {
	t.Parallel()
	dirWithTooLongComponent := filepath.Join(t.TempDir(), strings.Repeat("x", 300))
	err := assertCredentialValueAbsent([]configpaths.ConfigScope{{
		Kind: configpaths.ScopeGenericUser, Dir: dirWithTooLongComponent,
	}}, "unmatched")
	if !errors.Is(err, syscall.ENAMETOOLONG) || !strings.Contains(err.Error(), "inspect config scope") {
		t.Fatalf("err = %v, want the wrapped inspection error", err)
	}

	nonDirectory := filepath.Join(t.TempDir(), "scope")
	writeTestFile(t, nonDirectory, "not a directory")
	err = assertCredentialValueAbsent([]configpaths.ConfigScope{{
		Kind: configpaths.ScopeGenericUser, Dir: nonDirectory,
	}}, "unmatched")
	if err == nil || !strings.Contains(err.Error(), "is not a directory") {
		t.Fatal("a file used as a config scope was accepted")
	}
}

func TestAssertCredentialValueAbsentReportsWalkErrors(t *testing.T) {
	// Not parallel: replaces the package-level walk seam.
	dir := t.TempDir()
	file := filepath.Join(dir, "settings.json")
	writeTestFile(t, file, "{}")
	originalWalk := walkCredentialScopeFiles
	walkCredentialScopeFiles = func(root string, walkFn fs.WalkDirFunc) error {
		return walkFn(file, nil, fs.ErrPermission)
	}
	t.Cleanup(func() { walkCredentialScopeFiles = originalWalk })

	err := assertCredentialValueAbsent([]configpaths.ConfigScope{{
		Kind: configpaths.ScopeGenericUser, Dir: dir,
	}}, "unmatched")
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatal("a failed config-scope walk was accepted")
	}
}

func TestAssertCredentialValueAbsentReportsFileInspectionErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "broken-link")); err != nil {
		t.Fatal(err)
	}
	err := assertCredentialValueAbsent([]configpaths.ConfigScope{{
		Kind: configpaths.ScopeGenericUser, Dir: dir,
	}}, "unmatched")
	if err == nil {
		t.Fatal("a file that cannot be inspected was accepted")
	}
}

func TestAssertCredentialValueAbsentSkipsDirectories(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "nested"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := assertCredentialValueAbsent([]configpaths.ConfigScope{{
		Kind: configpaths.ScopeGenericUser, Dir: dir,
	}}, "unmatched"); err != nil {
		t.Fatalf("a nested directory without the credential: %v", err)
	}
}

func TestAssertCredentialValueAbsentReportsFileReadErrors(t *testing.T) {
	// Not parallel: replaces the package-level read seam.
	dir := t.TempDir()
	writeTestFile(t, filepath.Join(dir, "settings.json"), "{}")
	originalRead := readCredentialScopeFile
	readCredentialScopeFile = func(string) ([]byte, error) {
		return nil, fs.ErrPermission
	}
	t.Cleanup(func() { readCredentialScopeFile = originalRead })

	err := assertCredentialValueAbsent([]configpaths.ConfigScope{{
		Kind: configpaths.ScopeGenericUser, Dir: dir,
	}}, "unmatched")
	if err == nil || !errors.Is(err, fs.ErrPermission) {
		t.Fatal("an unreadable config file was accepted")
	}
}

func TestScopeWantResolvesAgainstTheHarnesssLearnFacts(t *testing.T) {
	t.Parallel()
	learn := LearnFacts{
		CredentialEnvVar:             "STUB_API_KEY",
		ManagedConfigKeys:            []string{"baseURL"},
		ManagedConfigHoldsCredential: true,
	}

	bare := ScopeWant{ManagedConfig: false, Placeholder: false, HeaderFields: nil}.expectation(learn, "stub.example")
	if bare.envVar != "STUB_API_KEY" || bare.value != stubProviderAPIKey ||
		cmp.Diff([]string{"stub.example"}, bare.hosts) != "" || bare.configKeys != nil ||
		bare.placeholder {
		t.Errorf("bare expectation = %+v, want only the scoped credential", bare)
	}
	if len(bare.headerFields) != 0 {
		t.Errorf("bare header fields = %v, want none", bare.headerFields)
	}
	headers := []string{"authorization"}
	observed := ScopeWant{
		ManagedConfig: false,
		Placeholder:   false,
		HeaderFields:  headers,
	}.expectation(
		learn,
		"stub.example",
	)
	if diff := cmp.Diff(headers, observed.headerFields); diff != "" {
		t.Errorf("header fields = %v, want %v (-want +got):\n%s", observed.headerFields, headers, diff)
	}
	full := ScopeWant{ManagedConfig: true, Placeholder: true, HeaderFields: nil}.expectation(learn, "stub.example")
	if cmp.Diff([]string{"baseURL"}, full.configKeys) != "" || !full.placeholder {
		t.Errorf("full expectation = %+v, want the adapter's keys and the placeholder", full)
	}
	learn.ManagedConfigHoldsCredential = false
	if keyless := (ScopeWant{ManagedConfig: true, Placeholder: true, HeaderFields: nil}).expectation(
		learn,
		"stub.example",
	); keyless.placeholder {
		t.Errorf(
			"expectation for a harness whose managed config holds no credential = %+v, want no placeholder",
			keyless,
		)
	}
}

func TestLearnStepsNeedTheHarnesssLearnFacts(t *testing.T) {
	t.Parallel()
	if _, err := learnFacts(&Context{Agent: "codex"}); err == nil || !strings.Contains(err.Error(), "codex") {
		t.Errorf("learnFacts without facts = %v, want an error naming the harness", err)
	}
}

func TestAssertSecretScopeComparesTheValueHostsAndHeaders(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		file string
		want []string
		fail string
	}{
		"the wanted header":  {"TOKEN:\n  value: TOPSECRET\n  host: h.example\n  header_fields: [authorization]\n", []string{"authorization"}, ""},
		"no header wanted":   {"TOKEN:\n  value: TOPSECRET\n  host: h.example\n  header_fields: [x-api-key]\n", nil, ""},
		"no header learned":  {"TOKEN:\n  value: TOPSECRET\n  host: h.example\n", []string{"authorization"}, "scopes TOKEN to headers []"},
		"another header":     {"TOKEN:\n  value: TOPSECRET\n  host: h.example\n  header_fields: [x-api-key]\n", []string{"authorization"}, "x-api-key"},
		"an extra header":    {"TOKEN:\n  value: TOPSECRET\n  host: h.example\n  header_fields: [authorization, cookie]\n", []string{"authorization"}, "cookie"},
		"another host":       {"TOKEN:\n  value: TOPSECRET\n  hosts: [h.example.org]\n", nil, "hosts [h.example.org]"},
		"an extra host":      {"TOKEN:\n  value: TOPSECRET\n  hosts: [h.example, x.example]\n", nil, "x.example"},
		"another value":      {"TOKEN:\n  value: other-secret\n  host: h.example\n", nil, "value other than expected"},
		"no such credential": {"OTHER:\n  value: TOPSECRET\n  host: h.example\n", nil, "does not declare TOKEN"},
		"another credential": {"OTHER:\n  value: TOPSECRET\n  host: h.example\n  header_fields: [authorization]\nTOKEN:\n  value: TOPSECRET\n  host: h.example\n", []string{"authorization"}, "scopes TOKEN"},
		"a malformed file":   {"TOKEN: [h.example\n", []string{"authorization"}, "decode"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			err := assertSecretScope(dir, scopeExpectation{
				envVar: "TOKEN", value: "TOPSECRET", hosts: []string{"h.example"}, headerFields: tc.want,
			})
			if tc.fail == "" {
				if err != nil {
					t.Errorf("err = %v, want none", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.fail) {
				t.Errorf("err = %v, want it to name %q", err, tc.fail)
			}
			if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "other-secret") {
				t.Errorf("err = %v, want no secret value printed", err)
			}
			if tc.fail == "decode" && errors.Unwrap(err) == nil {
				t.Errorf("err = %v, want the decode failure wrapped", err)
			}
		})
	}
}

func TestStepAssertScopeWrittenNeedsAStub(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, opencode2AgentName), 0o750); err != nil {
		t.Fatal(err)
	}
	c := &Context{TB: t, Root: root, Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir()}
	if err := StepAssertScopeWritten(
		uc1Scope,
	).Run(c); err == nil ||
		!strings.Contains(err.Error(), "no stub provider") {
		t.Errorf("err = %v, want the missing stub named", err)
	}
}

// Without a reference form of its own, a harness is checked for ${ENVVAR}.
func TestAssertManagedConfigExpectsTheEnvVarPlaceholderByDefault(t *testing.T) {
	t.Parallel()
	expectation := scopeExpectation{envVar: "STUB_API_KEY", placeholder: true}
	for content, wantError := range map[string]bool{"key = '${STUB_API_KEY}'": false, "key = 'literal'": true} {
		dir := t.TempDir()
		scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
		writeTestFile(t, filepath.Join(scope.AgentConfigDir("codex"), "config.toml"), content)
		if err := assertManagedConfig(dir, codexAgentName, expectation); (err != nil) != wantError {
			t.Errorf("assertManagedConfig(%q) = %v, want an error: %t", content, err, wantError)
		}
	}
}

// A harness whose config names the credential's env var its own way is checked
// for that form instead of ${ENVVAR}.
func TestAssertManagedConfigAcceptsTheHarnesssOwnCredentialReference(t *testing.T) {
	t.Parallel()
	learn := *codexHarness.Learn
	expectation := ScopeWant{
		ManagedConfig: false,
		Placeholder:   true,
		HeaderFields:  nil,
	}.expectation(
		learn,
		"stub.example",
	)
	for content, wantError := range map[string]bool{
		`env_key = "STUB_API_KEY"`:                      false,
		`env_key = 'STUB_API_KEY'`:                      false,
		`experimental_bearer_token = "${STUB_API_KEY}"`: true,
		// The reference next to the token it should have replaced is a leak.
		"env_key = \"STUB_API_KEY\"\nexperimental_bearer_token = 'raw'": true,
	} {
		dir := t.TempDir()
		scope := configpaths.ConfigScope{Kind: configpaths.ScopePerSlugUser, Dir: dir}
		writeTestFile(t, filepath.Join(scope.AgentConfigDir("codex"), "config.toml"), content)
		if err := assertManagedConfig(dir, codexAgentName, expectation); (err != nil) != wantError {
			t.Errorf("assertManagedConfig(%q) = %v, want an error: %t", content, err, wantError)
		}
	}
}
