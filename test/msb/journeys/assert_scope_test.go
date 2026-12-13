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

func TestScopeWantResolvesAgainstTheHarnesssLearnFacts(t *testing.T) {
	learn := LearnFacts{
		CredentialEnvVar:             "STUB_API_KEY",
		ManagedConfigKeys:            []string{"baseURL"},
		ManagedConfigHoldsCredential: true,
	}

	bare := ScopeWant{ManagedConfig: false, Provider: false, Placeholder: false, HeaderFields: nil}.expectation(
		learn,
		"stub.example",
	)
	if bare.envVar != "STUB_API_KEY" || !slices.Equal(bare.hosts, []string{"stub.example"}) || bare.configKeys != nil ||
		bare.placeholder || bare.provider {
		t.Errorf("bare expectation = %+v, want only the scoped credential", bare)
	}
	if len(bare.headerFields) != 0 {
		t.Errorf("bare header fields = %v, want none", bare.headerFields)
	}
	headers := []string{"authorization"}
	observed := ScopeWant{
		ManagedConfig: false,
		Provider:      false,
		Placeholder:   false,
		HeaderFields:  headers,
	}.expectation(
		learn,
		"stub.example",
	)
	if !slices.Equal(observed.headerFields, headers) {
		t.Errorf("header fields = %v, want %v", observed.headerFields, headers)
	}
	full := ScopeWant{ManagedConfig: true, Provider: true, Placeholder: true, HeaderFields: nil}.expectation(
		learn,
		"stub.example",
	)
	if !slices.Equal(full.configKeys, []string{"baseURL"}) || !full.placeholder || !full.provider {
		t.Errorf("full expectation = %+v, want the adapter's keys, provider, and placeholder", full)
	}
	learn.ManagedConfigHoldsCredential = false
	if keyless := (ScopeWant{ManagedConfig: true, Provider: true, Placeholder: true, HeaderFields: nil}).expectation(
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

func TestAssertSecretScopeComparesTheHostsAndHeaders(t *testing.T) {
	for name, tc := range map[string]struct {
		file string
		want []string
		fail string
	}{
		"the wanted header":  {"TOKEN:\n  value: v\n  host: h.example\n  header_fields: [authorization]\n", []string{"authorization"}, ""},
		"no header wanted":   {"TOKEN:\n  value: v\n  host: h.example\n  header_fields: [x-api-key]\n", nil, ""},
		"no header learned":  {"TOKEN:\n  value: v\n  host: h.example\n", []string{"authorization"}, "scopes TOKEN to headers []"},
		"another header":     {"TOKEN:\n  value: v\n  host: h.example\n  header_fields: [x-api-key]\n", []string{"authorization"}, "x-api-key"},
		"an extra header":    {"TOKEN:\n  value: v\n  host: h.example\n  header_fields: [authorization, cookie]\n", []string{"authorization"}, "cookie"},
		"another host":       {"TOKEN:\n  value: v\n  hosts: [h.example.org]\n", nil, "hosts [h.example.org]"},
		"an extra host":      {"TOKEN:\n  value: v\n  hosts: [h.example, x.example]\n", nil, "x.example"},
		"no such credential": {"OTHER:\n  value: v\n  host: h.example\n", nil, "does not declare TOKEN"},
		"another credential": {"OTHER:\n  value: v\n  host: h.example\n  header_fields: [authorization]\nTOKEN:\n  value: v\n  host: h.example\n", []string{"authorization"}, "scopes TOKEN"},
		"a malformed file":   {"TOKEN: [h.example\n", []string{"authorization"}, "decode"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte(tc.file), 0o600); err != nil {
				t.Fatal(err)
			}
			err := assertSecretScope(dir, scopeExpectation{
				envVar: "TOKEN", hosts: []string{"h.example"}, headerFields: tc.want,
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
			if tc.fail == "decode" && errors.Unwrap(err) == nil {
				t.Errorf("err = %v, want the decode failure wrapped", err)
			}
		})
	}
}

// TestAssertManagedConfigProviderKey pins the provider assertion's shape: a root
// `provider` key passes, while the same quoted token nested in a string value or
// anywhere but the root does not.
func TestAssertManagedConfigProviderKey(t *testing.T) {
	cases := []struct {
		name   string
		config string
		want   bool
	}{
		{name: "a root provider key", config: `{"provider":{"stub":{}},"model":"stub/stub"}`, want: true},
		{name: "the token inside a string value", config: `{"note":"{\"provider\":{}}"}`, want: false},
		{name: "the key nested below the root", config: `{"agent":{"provider":{}}}`, want: false},
		{name: "an unrelated key", config: `{"model":"stub/stub"}`, want: false},
		{name: "a document that does not parse", config: `provider: stub`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasRootKey(tc.config, providerConfigKey); got != tc.want {
				t.Errorf("hasRootKey(%s) = %t, want %t", tc.config, got, tc.want)
			}
		})
	}
}

// TestStepAssertManagedConfigExcludesKey pins the pruned-delta check: a managed
// config that still holds the key fails, and the same config without it passes.
func TestStepAssertManagedConfigExcludesKey(t *testing.T) {
	const agentName = "opencode2"
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
		t.Fatalf("create project dir: %v", err)
	}
	c := &Context{TB: t, Root: root, Agent: agentName, Harness: opencode2Harness, Home: t.TempDir()}
	scopeDir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatalf("journeyScopeDir: %v", err)
	}
	configDir := filepath.Join(scopeDir, agentName)
	if err := os.MkdirAll(configDir, 0o750); err != nil {
		t.Fatalf("create config dir: %v", err)
	}
	configPath := filepath.Join(configDir, "opencode.jsonc")
	if err := os.WriteFile(configPath, []byte(`{"default_agent":"plan"}`), 0o600); err != nil {
		t.Fatalf("write %s: %v", configPath, err)
	}
	if err := StepAssertManagedConfigExcludesKey("default_agent").Run(c); err == nil {
		t.Error("a retained higher-layer key: got nil error, want failure")
	}
	if err := os.WriteFile(configPath, []byte(`{"model":"stub/stub"}`), 0o600); err != nil {
		t.Fatalf("rewrite %s: %v", configPath, err)
	}
	if err := StepAssertManagedConfigExcludesKey("default_agent").Run(c); err != nil {
		t.Errorf("a pruned higher-layer key: %v", err)
	}
}

// TestStepAssertScopeNotWritten pins the declined-consent outcome: a scope with
// a secret or a managed config fails, and an empty one passes.
func TestStepAssertScopeNotWritten(t *testing.T) {
	const agentName = "opencode2"
	root := t.TempDir()
	if err := os.MkdirAll(driver.ProjectDir(root, agentName), 0o750); err != nil {
		t.Fatalf("create project dir: %v", err)
	}
	c := &Context{TB: t, Root: root, Agent: agentName, Harness: opencode2Harness, Home: t.TempDir()}
	scopeDir, err := journeyScopeDir(c)
	if err != nil {
		t.Fatalf("journeyScopeDir: %v", err)
	}
	if err := StepAssertScopeNotWritten().Run(c); err != nil {
		t.Errorf("an unwritten scope: %v", err)
	}
	secretPath := configpaths.ConfigScope{
		Kind: configpaths.ScopePerSlugUser,
		Dir:  scopeDir,
	}.EnvSecretYAMLFile()
	if err := os.MkdirAll(scopeDir, 0o750); err != nil {
		t.Fatalf("create scope dir: %v", err)
	}
	if err := os.WriteFile(secretPath, []byte("STUB_API_KEY:\n  value: v\n"), 0o600); err != nil {
		t.Fatalf("write %s: %v", secretPath, err)
	}
	if err := StepAssertScopeNotWritten().Run(c); err == nil {
		t.Error("a written secret: got nil error, want failure")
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
