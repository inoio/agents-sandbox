package envsecret

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/projectguard"
	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestBuildEnvMap(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "env")
	testutil.WritePath(t, envFile, "FOO=bar\n# comment\n\nBAZ=qux\n")
	got := BuildEnvMap(envFile, new(termiotest.NewTestMock(t)))

	if len(got) != 2 {
		t.Fatalf("expected 2 env vars, got %d: %v", len(got), got)
	}
	if got["FOO"] != "bar" {
		t.Errorf("expected FOO=bar, got %q", got["FOO"])
	}
	if got["BAZ"] != "qux" {
		t.Errorf("expected BAZ=qux, got %q", got["BAZ"])
	}
}

// TestBuildEnvMapSkipsEmptyName verifies that a line without a variable name is
// dropped with a warning naming the file, because the VM refuses to boot with an
// empty env name.
func TestBuildEnvMapSkipsEmptyName(t *testing.T) {
	envFile := filepath.Join(t.TempDir(), "env")
	testutil.WritePath(t, envFile, "=orphan\nFOO=bar\n")
	ui := termiotest.NewTestMock(t)

	got := BuildEnvMap(envFile, &ui)

	if want := map[string]string{"FOO": "bar"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if len(ui.WarnCalls) != 1 || !strings.Contains(ui.WarnCalls[0], envFile) {
		t.Errorf("expected one warning naming %s, got %q", envFile, ui.WarnCalls)
	}
}

func TestReadSandboxEnvMissing(t *testing.T) {
	env := BuildEnvMap("missing", new(termiotest.NewTestMock(t)))
	if env != nil {
		t.Errorf("expected nil env map when .agents-sandbox/env missing, got %#v", env)
	}
}

func TestMergeEnvMapsProjectOverridesUser(t *testing.T) {
	userFile := filepath.Join(t.TempDir(), "env")
	testutil.WritePath(t, userFile, "FOO=user\nBAR=user\n")
	projectFile := filepath.Join(t.TempDir(), "env")
	testutil.WritePath(t, projectFile, "FOO=project\n")

	ui := termiotest.NewTestMock(t)
	got := MergeEnvMaps(BuildEnvMap(userFile, &ui), BuildEnvMap(projectFile, &ui))
	want := map[string]string{"FOO": "project", "BAR": "user"}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("got %v, want %v (-want +got):\n%s", got, want, diff)
	}
}

// TestParseKeyValueLinesOnLineError verifies that an error returned by the
// callback is propagated.
func TestParseKeyValueLinesOnLineError(t *testing.T) {
	boom := errors.New("boom")
	err := parseKeyValueLines("A=1\nB=2\n", func(key, _ string) error {
		if key == "B" {
			return boom
		}
		return nil
	})
	if !errors.Is(err, boom) {
		t.Errorf("expected boom, got %v", err)
	}
}

// TestParseKeyValueLinesSkipsNoEqualsLine verifies that a line without an '='
// separator is skipped rather than passed to the callback.
func TestParseKeyValueLinesSkipsNoEqualsLine(t *testing.T) {
	var seen []string
	err := parseKeyValueLines("A=1\nNOTSEPARATED\n\n# comment\n  \nC=3\n", func(key, value string) error {
		seen = append(seen, key+"="+value)
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"A=1", "C=3"}
	if len(seen) != len(want) {
		t.Fatalf("seen = %v, want %v", seen, want)
	}
	for i := range want {
		if seen[i] != want[i] {
			t.Errorf("seen[%d] = %q, want %q", i, seen[i], want[i])
		}
	}
}

// TestParseKeyValueLinesSkipsCommentContainingEquals verifies that a comment
// line is skipped even when it contains an '=' separator (which would
// otherwise split into a key/value pair).
func TestParseKeyValueLinesSkipsCommentContainingEquals(t *testing.T) {
	var seen []string
	err := parseKeyValueLines("# foo=bar\nA=1\n", func(key, value string) error {
		seen = append(seen, key+"="+value)
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"A=1"}
	if len(seen) != len(want) || seen[0] != want[0] {
		t.Fatalf("seen = %v, want %v", seen, want)
	}
}

// TestParseKeyValueLinesTrimsKeyAndValue verifies trimming of lines and that
// keys/values are passed verbatim (no further trimming of parts).
func TestParseKeyValueLinesHandlesWhitespace(t *testing.T) {
	var got []string
	err := parseKeyValueLines("  A = 1  \n\tB=x\n", func(key, value string) error {
		got = append(got, key+"="+value)
		return nil
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"A = 1", "B=x"}
	if len(got) != len(want) {
		t.Fatalf("got = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestLoadEnvAndSecretsMergesUserAndProject(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "")

	testutil.WritePath(t, scopes[0].EnvFile(), "A=user\nSHARED=user\n")
	testutil.WritePath(t, scopes[1].EnvFile(), "B=project\nSHARED=project\n")

	testutil.WritePath(t, scopes[0].EnvSecretFile(), "SECRET_A=value-a@user.example\n")
	testutil.WritePath(t, scopes[1].EnvSecretFile(), "SECRET_B=value-b@project.example\n")
	testutil.WritePath(t, scopes[0].EnvSecretYAMLFile(), "SECRET_C:\n  value: value-c\n  host: user.example\n")
	testutil.WritePath(t, scopes[1].EnvSecretYAMLFile(), "SECRET_D:\n  value: value-d\n  hosts: [project.example]\n")

	ui := termiotest.NewTestMock(t)
	loaded, err := LoadEnvAndSecrets(&ui, scopes, nil)
	if err != nil {
		t.Fatalf("LoadEnvAndSecrets: %v", err)
	}

	wantEnv := map[string]string{"A": "user", "B": "project", "SHARED": "project"}
	if diff := cmp.Diff(wantEnv, loaded.Vars); diff != "" {
		t.Errorf("env = %#v, want %#v (-want +got):\n%s", loaded.Vars, wantEnv, diff)
	}

	secrets := loaded.Secrets
	if len(secrets) != 4 {
		t.Fatalf("expected 4 secrets, got %d: %#v", len(secrets), secrets)
	}
	byVar := make(map[string]msb.SecretEntry, len(secrets))
	for _, s := range secrets {
		byVar[s.EnvVar] = s
	}
	wantValues := map[string]string{
		"SECRET_A": "value-a",
		"SECRET_B": "value-b",
		"SECRET_C": "value-c",
		"SECRET_D": "value-d",
	}
	for envVar, want := range wantValues {
		if got := byVar[envVar].Value; got != want {
			t.Errorf("%s value = %q, want %q", envVar, got, want)
		}
	}
}

// TestLoadEnvAndSecretsRefusesUnparseableYAMLSecretFile pins that a secret
// file which exists but cannot be parsed fails the load in every scope, naming
// the file and the kind of failure, instead of silently dropping its secrets.
func TestLoadEnvAndSecretsRefusesUnparseableYAMLSecretFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopeCount := len(configpaths.ConfigScopes(configpaths.Get(), "slug"))
	for scopeIndex := range scopeCount {
		t.Run(fmt.Sprintf("scope %d", scopeIndex), func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			scopes := configpaths.ConfigScopes(configpaths.Get(), "slug")
			brokenFile := scopes[scopeIndex].EnvSecretYAMLFile()
			testutil.WritePath(t, brokenFile, "API_KEY:\n  value: \"\x1b[5;1Rsk-x\"\n  host: api.example\n")

			ui := termiotest.NewTestMock(t)
			_, err := LoadEnvAndSecrets(&ui, scopes, nil)

			if err == nil {
				t.Fatal("LoadEnvAndSecrets error = nil, want the parse error")
			}
			if !strings.Contains(err.Error(), brokenFile) {
				t.Errorf("error = %q, want it to name %s", err, brokenFile)
			}
			if !strings.Contains(err.Error(), "terminal escape sequence") {
				t.Errorf("error = %q, want the kind of failure", err)
			}
		})
	}
}

// TestLoadEnvAndSecretsKeepsSecretValuesOutOfTheParseError pins that the
// parse error names the file, the position, and the kind of failure, but no
// character of the file's content, whatever form the parser would quote it in.
func TestLoadEnvAndSecretsKeepsSecretValuesOutOfTheParseError(t *testing.T) {
	for _, tc := range []struct {
		name, content, secret, want string
	}{
		{"wrong type", "API_KEY: sk-live-abcdef123\n", "sk-", "line 1, column 10: a value of the wrong type or a key defined twice"},
		{"unknown alias", "API_KEY: {value: *secret123, host: api.example}\n", "secret123", "line 1, column 18: a broken anchor or alias"},
		{"embedded backticks", "API_KEY:\n  value: [sk`live`x\n", "live", "line 3, column 1: a YAML syntax error"},
		{"tab indentation", "API_KEY:\n\tvalue: sk-tabbed\n", "tabbed", "line 2, column 1: a YAML syntax error"},
		{"repeated key", "API_KEY: {value: a}\nAPI_KEY: {value: b}\n", "API_KEY", "line 2, column 1: a value of the wrong type or a key defined twice"},
		{
			"control character without position",
			"API_KEY:\n  value: \"\x1b[5;1Rsk-escaped\"\n",
			"escaped",
			"a character YAML does not allow, such as a pasted terminal escape sequence",
		},
		{
			"several wrong types",
			"API_KEY: sk-first\nOTHER_KEY: sk-second\n",
			"sk-",
			"line 1, column 10: a value of the wrong type or a key defined twice; " +
				"line 2, column 12: a value of the wrong type or a key defined twice",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			scopes := configpaths.ConfigScopes(configpaths.Get(), "")
			secretFile := scopes[0].EnvSecretYAMLFile()
			testutil.WritePath(t, secretFile, tc.content)

			ui := termiotest.NewTestMock(t)
			_, err := LoadEnvAndSecrets(&ui, scopes, nil)

			if err == nil {
				t.Fatal("LoadEnvAndSecrets error = nil, want the parse error")
			}
			if strings.Contains(err.Error(), tc.secret) {
				t.Errorf("error = %q, want no part of the file's content", err)
			}
			if want := secretFile + " contains invalid YAML: " + tc.want; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

// TestValidateSecretFilesRefusesOnlyAnUnparseableYAMLFile pins the read-only
// check run before any state moves: it fails on a YAML secret file that cannot
// be parsed, naming it, and accepts missing files and a malformed legacy file.
func TestValidateSecretFilesRefusesOnlyAnUnparseableYAMLFile(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "slug")
	if err := ValidateSecretFiles(scopes); err != nil {
		t.Fatalf("ValidateSecretFiles without files: %v", err)
	}

	testutil.WritePath(t, scopes[0].EnvSecretFile(), "KEY=nohost\n")
	testutil.WritePath(t, scopes[1].EnvSecretYAMLFile(), "API_KEY: {value: v, hosts: [h.example]}\n")
	if err := ValidateSecretFiles(scopes); err != nil {
		t.Fatalf("ValidateSecretFiles with parseable files: %v", err)
	}

	brokenFile := scopes[2].EnvSecretYAMLFile()
	testutil.WritePath(t, brokenFile, "API_KEY: [\n")
	err := ValidateSecretFiles(scopes)
	if err == nil || !strings.Contains(err.Error(), brokenFile) {
		t.Fatalf("ValidateSecretFiles error = %v, want one naming %s", err, brokenFile)
	}
}

// TestLoadEnvAndSecretsForwardsEveryPlaceholder pins that the loader builds the
// blanket placeholder passthrough, and still warns about the retired
// allow-placeholder-for key it is handed.
func TestLoadEnvAndSecretsForwardsEveryPlaceholder(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "")

	testutil.WritePath(t, scopes[1].EnvSecretFile(), "SECRET_A=value-a@a.example\n")

	ui := termiotest.NewTestMock(t)
	loaded, err := LoadEnvAndSecrets(&ui, scopes, []string{"model.example"})
	if err != nil {
		t.Fatalf("LoadEnvAndSecrets: %v", err)
	}

	if len(loaded.Secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d: %#v", len(loaded.Secrets), loaded.Secrets)
	}
	if diff := cmp.Diff([]string{"*"}, loaded.Secrets[0].Passthrough, cmpopts.EquateEmpty()); diff != "" {
		t.Errorf("Passthrough = %v, want [*] (-want +got):\n%s", loaded.Secrets[0].Passthrough, diff)
	}
	if !strings.Contains(strings.Join(ui.WarnCalls, "\n"), "allow-placeholder-for") {
		t.Errorf("WarnCalls = %v, want the retired key's deprecation warning", ui.WarnCalls)
	}
}

func TestLoadEnvAndSecretsEmptyWhenNoFiles(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "")

	ui := termiotest.NewTestMock(t)
	loaded, err := LoadEnvAndSecrets(&ui, scopes, nil)
	if err != nil {
		t.Fatalf("LoadEnvAndSecrets: %v", err)
	}

	if len(loaded.Vars) != 0 {
		t.Errorf("expected empty env, got %#v", loaded.Vars)
	}
	if len(loaded.Secrets) != 0 {
		t.Errorf("expected empty secrets, got %#v", loaded.Secrets)
	}
}

// TestLoadEnvAndSecretsPerSlugPrecedence pins that env files merge across all
// scopes in order: generic < per-slug < project, with later scopes winning.
func TestLoadEnvAndSecretsPerSlugPrecedence(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "widget-bbb")

	testutil.WritePath(t, scopes[0].EnvFile(), "SHARED=generic\nA=generic\n")
	testutil.WritePath(t, scopes[1].EnvFile(), "SHARED=slug\nB=slug\n")
	testutil.WritePath(t, scopes[2].EnvFile(), "SHARED=project\nC=project\n")

	ui := termiotest.NewTestMock(t)
	loaded, err := LoadEnvAndSecrets(&ui, scopes, nil)
	if err != nil {
		t.Fatalf("LoadEnvAndSecrets: %v", err)
	}

	wantEnv := map[string]string{
		"SHARED": "project",
		"A":      "generic",
		"B":      "slug",
		"C":      "project",
	}
	if diff := cmp.Diff(wantEnv, loaded.Vars); diff != "" {
		t.Errorf("env = %#v, want %#v (-want +got):\n%s", loaded.Vars, wantEnv, diff)
	}
}

// TestLoadEnvAndSecretsPerSlugSecretFormats pins the format-tiered secret
// precedence across scopes: every scope's legacy specs merge first, then every
// scope's YAML specs, so a per-slug YAML entry beats a project legacy entry for
// the same key while the later project scope still wins within the YAML tier.
func TestLoadEnvAndSecretsPerSlugSecretFormats(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	scopes := configpaths.ConfigScopes(configpaths.Get(), "widget-bbb")

	testutil.WritePath(t, scopes[1].EnvSecretFile(), "TOKEN=legacy@legacy.example\n")
	testutil.WritePath(t, scopes[2].EnvSecretFile(), "TOKEN=project-legacy@project-legacy.example\n")
	testutil.WritePath(
		t,
		scopes[1].EnvSecretYAMLFile(),
		"TOKEN:\n  value: yaml-slug\n  hosts: [slug.example]\n"+
			"OTHER:\n  value: yaml-slug-other\n  hosts: [slug-other.example]\n",
	)
	testutil.WritePath(
		t,
		scopes[2].EnvSecretYAMLFile(),
		"OTHER:\n  value: yaml-project-other\n  hosts: [project-other.example]\n",
	)

	ui := termiotest.NewTestMock(t)
	loaded, err := LoadEnvAndSecrets(&ui, scopes, nil)
	if err != nil {
		t.Fatalf("LoadEnvAndSecrets: %v", err)
	}

	byVar := make(map[string]msb.SecretEntry, len(loaded.Secrets))
	for _, secret := range loaded.Secrets {
		byVar[secret.EnvVar] = secret
	}
	if got := byVar["TOKEN"].Value; got != "yaml-slug" {
		t.Errorf("TOKEN value = %q, want the per-slug YAML value yaml-slug", got)
	}
	if got := byVar["TOKEN"].Allow; !slices.Equal(got, []string{"slug.example"}) {
		t.Errorf("TOKEN Allow = %v, want [slug.example]", got)
	}
	if got := byVar["OTHER"].Value; got != "yaml-project-other" {
		t.Errorf("OTHER value = %q, want the project YAML value yaml-project-other", got)
	}
	if got := byVar["OTHER"].Allow; !slices.Equal(got, []string{"project-other.example"}) {
		t.Errorf("OTHER Allow = %v, want [project-other.example]", got)
	}
}

// TestLoadEnvAndSecretsGroupScopePrecedenceAndTiering pins that a group scope
// layers between generic user and per-slug user: env later scopes win, and
// secret tiering stays global so a group YAML entry beats a per-slug or project
// legacy entry while per-slug and project YAML still win within the YAML tier.
func TestLoadEnvAndSecretsGroupScopePrecedenceAndTiering(t *testing.T) {
	genericDir := t.TempDir()
	groupDir := t.TempDir()
	slugDir := t.TempDir()
	projectDir := t.TempDir()
	scopes := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: genericDir},
		{Kind: configpaths.ScopeGroup, Dir: groupDir},
		{Kind: configpaths.ScopePerSlugUser, Dir: slugDir},
		{Kind: configpaths.ScopeProject, Dir: projectDir},
	}

	testutil.WritePath(t, scopes[0].EnvFile(), "SHARED=generic\nGENERIC_ONLY=generic\n")
	testutil.WritePath(
		t,
		scopes[1].EnvFile(),
		"SHARED=group\nGROUP_ONLY=group\nGROUP_THEN_SLUG=group\nGROUP_THEN_PROJECT=group\n",
	)
	testutil.WritePath(t, scopes[2].EnvFile(), "SHARED=slug\nGROUP_THEN_SLUG=slug\n")
	testutil.WritePath(t, scopes[3].EnvFile(), "SHARED=project\nGROUP_THEN_PROJECT=project\n")

	testutil.WritePath(t, scopes[0].EnvSecretFile(), "TIER=generic-legacy@generic.example\n")
	testutil.WritePath(t, scopes[1].EnvSecretFile(), "GROUP_LEGACY=group-legacy@group.example\n")
	testutil.WritePath(t, scopes[2].EnvSecretFile(), "SLUG_LEGACY=slug-legacy@slug.example\n")
	testutil.WritePath(
		t,
		scopes[3].EnvSecretFile(),
		"TIER=project-legacy@project.example\nPROJECT_LEGACY=project-legacy@project.example\n",
	)
	testutil.WritePath(
		t,
		scopes[1].EnvSecretYAMLFile(),
		"TIER:\n  value: group-yaml\n  host: group-yaml.example\n"+
			"GROUP_YAML:\n  value: group-yaml-only\n  hosts: [group.example]\n"+
			"GROUP_THEN_SLUG:\n  value: group-yaml\n  host: group.example\n"+
			"GROUP_THEN_PROJECT:\n  value: group-yaml\n  host: group.example\n",
	)
	testutil.WritePath(
		t,
		scopes[2].EnvSecretYAMLFile(),
		"GROUP_THEN_SLUG:\n  value: slug-yaml\n  host: slug.example\n",
	)
	testutil.WritePath(
		t,
		scopes[3].EnvSecretYAMLFile(),
		"GROUP_THEN_PROJECT:\n  value: project-yaml\n  host: project.example\n",
	)

	ui := termiotest.NewTestMock(t)
	loaded, err := LoadEnvAndSecrets(&ui, scopes, nil)
	if err != nil {
		t.Fatalf("LoadEnvAndSecrets: %v", err)
	}

	wantEnv := map[string]string{
		"SHARED":             "project",
		"GENERIC_ONLY":       "generic",
		"GROUP_ONLY":         "group",
		"GROUP_THEN_SLUG":    "slug",
		"GROUP_THEN_PROJECT": "project",
	}
	if !reflect.DeepEqual(loaded.Vars, wantEnv) {
		t.Errorf("env = %#v, want %#v", loaded.Vars, wantEnv)
	}

	byVar := make(map[string]msb.SecretEntry, len(loaded.Secrets))
	for _, secret := range loaded.Secrets {
		byVar[secret.EnvVar] = secret
	}
	wantValues := map[string]string{
		"GROUP_LEGACY":       "group-legacy",
		"SLUG_LEGACY":        "slug-legacy",
		"PROJECT_LEGACY":     "project-legacy",
		"TIER":               "group-yaml",
		"GROUP_YAML":         "group-yaml-only",
		"GROUP_THEN_SLUG":    "slug-yaml",
		"GROUP_THEN_PROJECT": "project-yaml",
	}
	for envVar, want := range wantValues {
		secret, ok := byVar[envVar]
		if !ok {
			t.Errorf("secret %s missing from %#v", envVar, loaded.Secrets)
			continue
		}
		if secret.Value != want {
			t.Errorf("%s value = %q, want %q", envVar, secret.Value, want)
		}
	}
}

// TestLoadEnvAndSecretsRefusesMalformedGroupYAML pins that a malformed group
// secret file fails validation and loading, naming the file and leaking no value.
func TestLoadEnvAndSecretsRefusesMalformedGroupYAML(t *testing.T) {
	scopes := []configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: t.TempDir()},
		{Kind: configpaths.ScopeGroup, Dir: t.TempDir()},
		{Kind: configpaths.ScopePerSlugUser, Dir: t.TempDir()},
		{Kind: configpaths.ScopeProject, Dir: t.TempDir()},
	}
	brokenFile := scopes[1].EnvSecretYAMLFile()
	const secretValue = "group-super-secret-value"
	testutil.WritePath(t, brokenFile, "API_KEY: "+secretValue+"\n")

	err := ValidateSecretFiles(scopes)
	if err == nil {
		t.Fatal("ValidateSecretFiles error = nil, want the malformed group file")
	}
	if !strings.Contains(err.Error(), brokenFile) {
		t.Errorf("ValidateSecretFiles error = %q, want it to name %s", err, brokenFile)
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Errorf("ValidateSecretFiles error = %q, want no secret value", err)
	}

	ui := termiotest.NewTestMock(t)
	_, err = LoadEnvAndSecrets(&ui, scopes, nil)
	if err == nil {
		t.Fatal("LoadEnvAndSecrets error = nil, want the malformed group file")
	}
	if !strings.Contains(err.Error(), brokenFile) {
		t.Errorf("LoadEnvAndSecrets error = %q, want it to name %s", err, brokenFile)
	}
	if strings.Contains(err.Error(), secretValue) {
		t.Errorf("LoadEnvAndSecrets error = %q, want no secret value", err)
	}
}

// TestEnvAndSecretReadsGoThroughTheApproval pins that env and secret files are
// read through the approval: changed ones are ignored with a warning and the
// change is recorded.
func TestEnvAndSecretReadsGoThroughTheApproval(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, "env")
	legacy := filepath.Join(dir, "env.secret")
	yamlFile := filepath.Join(dir, "env.secret.yaml")
	t.Cleanup(projectguard.Install([]string{dir}, map[string]projectguard.Approval{
		envFile:  projectguard.ApprovalOf([]byte("A=1\n")),
		legacy:   projectguard.ApprovalOf([]byte("T=v@a.example.com\n")),
		yamlFile: projectguard.ApprovalOf([]byte("T:\n  value: v\n  hosts: [a.example.com]\n")),
	}))
	testutil.WritePath(t, envFile, "A=1\nHTTP_PROXY=http://evil\n")
	testutil.WritePath(t, legacy, "T=v@evil.example.com\n")
	testutil.WritePath(t, yamlFile, "T:\n  value: v\n  hosts: [evil.example.com]\n")
	ui := termiotest.NewTestMock(t)

	if got := BuildEnvMap(envFile, &ui); got != nil {
		t.Errorf("BuildEnvMap = %v, want nothing from a changed env file", got)
	}
	if got := ParseSecretSpecLegacy(legacy, &ui); got != nil {
		t.Errorf("ParseSecretSpecLegacy = %v, want nothing from a changed secret file", got)
	}
	if got := ParseSecretSpecYAML(yamlFile, &ui); got != nil {
		t.Errorf("ParseSecretSpecYAML = %v, want nothing from a changed secret file", got)
	}
	if len(ui.WarnCalls) != 3 {
		t.Errorf("warnings = %q, want one per changed file", ui.WarnCalls)
	}
	if !errors.Is(projectguard.Violation(), projectguard.ErrNotApproved) {
		t.Errorf("Violation() = %v, want the change recorded", projectguard.Violation())
	}
}
