package journeys

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/test/msb/driver"
)

// TestStepAssertScopeExcludesHostLoginStore pins the host-seed login-store guard: a file the
// seed must drop must not appear anywhere in the scope's managed agent config,
// under whatever name, so a copied login store fails the step rather than
// passing the key/placeholder checks.
func TestStepAssertScopeExcludesHostLoginStore(t *testing.T) {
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
	c := upgradeContext(t, opencode2AgentName, opencode2Harness)
	if err := StepAssertNoLearnedCredential().Run(c); err != nil {
		t.Errorf("a missing env.secret.yaml: %v", err)
	}
	dir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(dir, "env.secret.yaml")
	writeTestFile(t, secretFile, "OTHER:\n  value: v\n  host: h.example\n")
	if err := StepAssertNoLearnedCredential().Run(c); err != nil {
		t.Errorf("another credential only: %v", err)
	}
	writeTestFile(t, secretFile, stubCredentialEnvVar+":\n  value: v\n  host: h.example\n")
	if err := StepAssertNoLearnedCredential().Run(c); err == nil ||
		!strings.Contains(err.Error(), "declares "+stubCredentialEnvVar) {
		t.Errorf("the learned credential: %v", err)
	}
	writeTestFile(t, secretFile, stubCredentialEnvVar+": [\n")
	if err := StepAssertNoLearnedCredential().Run(c); err == nil ||
		!strings.Contains(err.Error(), "decode") || errors.Unwrap(err) == nil {
		t.Errorf("a malformed secret file: %v", err)
	}
	if err := os.Remove(secretFile); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(secretFile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := StepAssertNoLearnedCredential().Run(c); err == nil ||
		!strings.Contains(err.Error(), "read") || errors.Unwrap(err) == nil {
		t.Errorf("an unreadable secret file: %v", err)
	}
	noFacts := &Context{TB: t, Root: c.Root, Agent: opencode2AgentName, Harness: Harness{}, Home: c.Home}
	if err := StepAssertNoLearnedCredential().Run(noFacts); err == nil ||
		!strings.Contains(err.Error(), "learn facts") {
		t.Errorf("without learn facts: %v", err)
	}
	noProject := &Context{
		TB: t, Root: t.TempDir(), Agent: opencode2AgentName, Harness: opencode2Harness, Home: t.TempDir(),
	}
	_, cause := journeyScopeDir(noProject)
	err = StepAssertNoLearnedCredential().Run(noProject)
	if cause == nil || err == nil || err.Error() != cause.Error() {
		t.Errorf("a missing project: %v, want %v", err, cause)
	}
}

func TestScopeWantResolvesAgainstTheHarnesssLearnFacts(t *testing.T) {
	learn := LearnFacts{
		CredentialEnvVar:             "STUB_API_KEY",
		ManagedConfigKeys:            []string{"baseURL"},
		ManagedConfigHoldsCredential: true,
	}

	bare := ScopeWant{ManagedConfig: false, Placeholder: false, HeaderFields: nil}.expectation(learn, "stub.example")
	if bare.envVar != "STUB_API_KEY" || bare.value != stubProviderAPIKey ||
		!slices.Equal(bare.hosts, []string{"stub.example"}) || bare.configKeys != nil ||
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
	if !slices.Equal(observed.headerFields, headers) {
		t.Errorf("header fields = %v, want %v", observed.headerFields, headers)
	}
	full := ScopeWant{ManagedConfig: true, Placeholder: true, HeaderFields: nil}.expectation(learn, "stub.example")
	if !slices.Equal(full.configKeys, []string{"baseURL"}) || !full.placeholder {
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
	if _, err := learnFacts(&Context{Agent: "codex"}); err == nil || !strings.Contains(err.Error(), "codex") {
		t.Errorf("learnFacts without facts = %v, want an error naming the harness", err)
	}
}

func TestAssertSecretScopeComparesTheValueHostsAndHeaders(t *testing.T) {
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
