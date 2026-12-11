package envsecret

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"

	"github.com/inoio/agents-sandbox/internal/sandbox/msb"
	"github.com/inoio/agents-sandbox/internal/termio/termiotest"
	"github.com/inoio/agents-sandbox/internal/testutil"
)

func TestParseSecretSpecLegacyCreatesEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "FOO=bar@example.org\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecLegacy(path, &testUI)
	want := map[string]SecretSpec{"FOO": {Value: "bar", Hosts: []string{"example.org"}}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("ParseSecretSpecLegacy = %#v, want %#v", specs, want)
	}
}

func TestParseSecretSpecLegacySplitsOnLastAt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "FOO=bar@baz@example.org\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecLegacy(path, &testUI)
	got, ok := specs["FOO"]
	if !ok {
		t.Fatal("expected FOO entry")
	}
	// Legacy format splits on last @: value is everything before, host is after.
	if got.Value != "bar@baz" || !reflect.DeepEqual(got.Hosts, []string{"example.org"}) {
		t.Errorf("got value=%q hosts=%v", got.Value, got.Hosts)
	}
}

func TestParseSecretSpecLegacyMissingFile(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecLegacy(filepath.Join(t.TempDir(), "nope"), &testUI)
	if specs != nil {
		t.Errorf("expected nil map for missing file, got %#v", specs)
	}
}

func TestParseSecretSpecLegacyBadLineWarns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "KEY=secretwithoutat\n")
	mock := termiotest.NewTestMock(t)
	specs := ParseSecretSpecLegacy(path, &mock)
	if len(specs) != 0 {
		t.Errorf("expected 0 entries for a line without @ separator, got %#v", specs)
	}
	warnings := strings.Join(mock.WarnCalls, "\n")
	if !strings.Contains(warnings, "'KEY'") {
		t.Errorf("warnings = %q, want one naming the secret KEY", warnings)
	}
	if strings.Contains(warnings, "secretwithoutat") {
		t.Errorf("warnings = %q, want no part of the secret value", warnings)
	}
}

func TestBuildSecretsFromSpecsNoHostsDropsEntry(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"FOO": {Value: "x"}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 0 {
		t.Fatalf("expected entry with no hosts to be dropped, got %d secrets", len(secrets))
	}
	if len(testUI.WarnCalls) == 0 {
		t.Error("expected a warning for no hosts defined")
	}
}

// TestBuildSecretsFromSpecsDroppedEntryDoesNotStopLaterEntries pins that a
// dropped entry is skipped, not treated as the end of the sorted spec list:
// the lexicographically-earlier spec is dropped, and the later valid one must
// still be built.
func TestBuildSecretsFromSpecsDroppedEntryDoesNotStopLaterEntries(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{
		"AAA": {Value: "dropped"}, // no hosts → dropped by the guard
		"ZZZ": {Value: "kept", Host: "h.example"},
	}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected the valid entry after a dropped one, got %d secrets", len(secrets))
	}
	if secrets[0].EnvVar != "ZZZ" {
		t.Errorf("EnvVar = %q, want ZZZ", secrets[0].EnvVar)
	}
}

func TestBuildSecretsFromSpecsHostListAndHost(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Host: "a.example", Hosts: []string{"b.example"}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret")
	}
	want := []string{"b.example", "a.example"}
	got := secrets[0].Allow
	if len(got) != len(want) {
		t.Fatalf("Allow = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("Allow[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestBuildSecretsFromSpecsEmptyValueAndHostIsPassedThrough(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "", Hosts: []string{"h"}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret for empty value with host, got %d", len(secrets))
	}
	if secrets[0].Value != "" {
		t.Errorf("Value = %q, want empty string", secrets[0].Value)
	}
}

func TestParseSecretSpecYAML(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	testutil.WritePath(t, path, "FOO:\n  value: \"a@b@c\"\n  host: gw.example\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecYAML(path, &testUI)
	want := map[string]SecretSpec{"FOO": {Value: "a@b@c", Host: "gw.example"}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("got %#v, want %#v", specs, want)
	}
}

func TestParseSecretSpecYAMLJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	testutil.WritePath(t, path, `{"FOO": {"value": "a@b", "hosts": ["h1","h2"]}}`+"\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecYAML(path, &testUI)
	want := map[string]SecretSpec{"FOO": {Value: "a@b", Hosts: []string{"h1", "h2"}}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("got %#v, want %#v", specs, want)
	}
}

func TestParseSecretSpecYAMLMultilineValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	testutil.WritePath(t, path, "PEM:\n  value: |\n    line1\n    line2\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecYAML(path, &testUI)
	got := specs["PEM"].Value
	want := "line1\nline2\n"
	if got != want {
		t.Errorf("multiline value = %q, want %q", got, want)
	}
}

// TestParseSecretSpecYAMLToleratesANilLogger pins that a caller that only probes
// a file's contents can pass no logger: a malformed file yields no specs instead
// of a panic, and a readable one still parses.
func TestParseSecretSpecYAMLToleratesANilLogger(t *testing.T) {
	dir := t.TempDir()
	malformed := filepath.Join(dir, "malformed", "env.secret.yaml")
	_ = os.MkdirAll(filepath.Dir(malformed), 0o750)
	testutil.WritePath(t, malformed, "{ not valid yaml\n")
	if specs := ParseSecretSpecYAML(malformed, nil); specs != nil {
		t.Errorf("malformed file with a nil logger = %#v, want no specs", specs)
	}

	valid := filepath.Join(dir, "valid", "env.secret.yaml")
	_ = os.MkdirAll(filepath.Dir(valid), 0o750)
	testutil.WritePath(t, valid, "FOO:\n  value: v\n  host: h.example\n")
	if specs := ParseSecretSpecYAML(valid, nil); specs["FOO"].Value != "v" {
		t.Errorf("valid file with a nil logger = %#v, want FOO", specs)
	}
}

func TestParseSecretSpecYAMLMissingFile(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecYAML(filepath.Join(t.TempDir(), "nope"), &testUI)
	if specs != nil {
		t.Errorf("expected nil map for missing file, got %#v", specs)
	}
}

func TestParseSecretSpecYAMLMalformedWarns(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	testutil.WritePath(t, path, "{ not valid yaml\n")
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecYAML(path, &testUI)
	if len(specs) != 0 {
		t.Errorf("expected empty map for malformed yaml, got %#v", specs)
	}
	if len(testUI.WarnCalls) == 0 {
		t.Error("expected a warning for malformed yaml")
	}
}

func TestParseSecretSpecYAMLAllowAnyHostDangerous(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	testutil.WritePath(t, path, "DANGER:\n  value: x\n  allow_any_host_dangerous: true\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecYAML(path, &testUI)
	want := map[string]SecretSpec{"DANGER": {Value: "x", AllowAnyHostDangerous: true}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("got %#v, want %#v", specs, want)
	}
}

func TestBuildSecretsFromSpecsAllowAnyHostDangerous(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", AllowAnyHostDangerous: true}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret for allow_any_host_dangerous, got %d", len(secrets))
	}
	if secrets[0].Value != "v" {
		t.Errorf("Value = %q, want v", secrets[0].Value)
	}
	if len(secrets[0].Allow) != 1 || secrets[0].Allow[0] != "*" {
		t.Errorf("Allow = %v, want [*] for dangerous any-host", secrets[0].Allow)
	}
}

func TestBuildSecretsFromSpecsAllowAnyHostDangerousWithHostsPreservesHosts(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", AllowAnyHostDangerous: true, Hosts: []string{"h.example"}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if len(secrets[0].Allow) != 1 || secrets[0].Allow[0] != "h.example" {
		t.Errorf("Allow = %v, want [h.example]", secrets[0].Allow)
	}
}

func TestBuildSecretsFromSpecsWarnsOnDangerousFlag(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	secrets := BuildSecretsFromSpecs(map[string]SecretSpec{
		"DANGER": {Value: "v", AllowAnyHostDangerous: true},
	}, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected the dangerous secret to stay provisioned, got %d", len(secrets))
	}
	warnings := strings.Join(testUI.WarnCalls, "\n")
	for _, want := range []string{
		"DANGER", "allow_any_host_dangerous", "deprecated", "0.10.0", "remove the field", "config harden",
	} {
		if !strings.Contains(warnings, want) {
			t.Errorf("warning %q missing %q", warnings, want)
		}
	}
}

func TestBuildSecretsFromSpecsWarnsWithHostsDeclared(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	BuildSecretsFromSpecs(map[string]SecretSpec{
		"DECLARED": {Value: "v", AllowAnyHostDangerous: true, Hosts: []string{"api.example"}},
	}, nil, &testUI)
	if len(testUI.WarnCalls) != 1 {
		t.Fatalf("WarnCalls = %v, want the deprecation warning", testUI.WarnCalls)
	}
	warning := testUI.WarnCalls[0]
	for _, want := range []string{
		"DECLARED", "allow_any_host_dangerous", "0.10.0", "list its host or hosts explicitly and remove the field",
		"config harden", "reports a generic-user-scope or hostless one",
	} {
		if !strings.Contains(warning, want) {
			t.Errorf("warning %q missing %q", warning, want)
		}
	}
}

func TestBuildSecretsFromSpecsWarnsOncePerDangerousSecret(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	BuildSecretsFromSpecs(map[string]SecretSpec{
		"ONE":   {Value: "v", AllowAnyHostDangerous: true},
		"TWO":   {Value: "v", AllowAnyHostDangerous: true},
		"THREE": {Value: "v", Hosts: []string{"api.example"}},
	}, nil, &testUI)
	var deprecationWarnings []string
	for _, warn := range testUI.WarnCalls {
		if strings.Contains(warn, "allow_any_host_dangerous") {
			deprecationWarnings = append(deprecationWarnings, warn)
		}
	}
	if len(deprecationWarnings) != 2 {
		t.Fatalf("deprecation warnings = %q, want one per dangerous secret (2)", deprecationWarnings)
	}
	for envVar, warning := range map[string]string{"ONE": deprecationWarnings[0], "TWO": deprecationWarnings[1]} {
		if !strings.Contains(warning, "'"+envVar+"'") {
			t.Errorf("warning %q does not name %s", warning, envVar)
		}
	}
}

func TestBuildSecretsFromSpecsNoWarningWithoutDangerousFlag(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	BuildSecretsFromSpecs(map[string]SecretSpec{
		"SAFE": {Value: "v", Hosts: []string{"api.example"}},
	}, nil, &testUI)
	if len(testUI.WarnCalls) != 0 {
		t.Errorf("WarnCalls = %v, want none", testUI.WarnCalls)
	}
}

func TestMergeSecretSpecsLaterWins(t *testing.T) {
	got := MergeSecretSpecs(
		map[string]SecretSpec{"K": {Value: "legacy", Hosts: []string{"a"}}},
		map[string]SecretSpec{"K": {Value: "yaml", Host: "b"}, "J": {Value: "only-yaml"}},
	)
	want := map[string]SecretSpec{
		"K": {Value: "yaml", Host: "b"},
		"J": {Value: "only-yaml"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %#v, want %#v", got, want)
	}
}

func TestMergeSecretSpecsEmpty(t *testing.T) {
	got := MergeSecretSpecs()
	if got == nil {
		t.Fatalf("expected an allocated empty map for no maps, got nil")
	}
	if len(got) != 0 {
		t.Errorf("expected an empty map for no maps, got %#v", got)
	}
}

func TestMergeSecretSpecsDoesNotMutateArguments(t *testing.T) {
	first := map[string]SecretSpec{"K": {Value: "legacy", Hosts: []string{"a.example"}}}
	second := map[string]SecretSpec{
		"K": {Value: "yaml", Host: "b.example"},
		"J": {Value: "only-second"},
	}
	firstBefore := maps.Clone(first)
	secondBefore := maps.Clone(second)

	got := MergeSecretSpecs(first, second)

	if !reflect.DeepEqual(first, firstBefore) {
		t.Errorf("first argument mutated: got %#v, want %#v", first, firstBefore)
	}
	if !reflect.DeepEqual(second, secondBefore) {
		t.Errorf("second argument mutated: got %#v, want %#v", second, secondBefore)
	}
	want := map[string]SecretSpec{
		"K": {Value: "yaml", Host: "b.example"},
		"J": {Value: "only-second"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MergeSecretSpecs = %#v, want %#v", got, want)
	}
}

func TestMergeSecretSpecsSingleMapReturnsCopy(t *testing.T) {
	arg := map[string]SecretSpec{"K": {Value: "only"}}

	got := MergeSecretSpecs(arg)
	delete(got, "K")

	if !reflect.DeepEqual(arg, map[string]SecretSpec{"K": {Value: "only"}}) {
		t.Errorf("mutating the result changed the argument: %#v", arg)
	}
}

func TestBuildSecretsPipelinePrecedence(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(dir, "user.env.secret")
	project := filepath.Join(dir, "project.env.secret")
	userYAML := filepath.Join(dir, "user.env.secret.yaml")
	projectYAML := filepath.Join(dir, "project.env.secret.yaml")
	testutil.WritePath(t, user, "KEY=legacy@a.example\nONLY_LEGACY=v@h\n")
	testutil.WritePath(t, project, "KEY=proj@b.example\n")
	testutil.WritePath(t, userYAML, "KEY:\n  value: user-yaml\n  host: u.example\n")
	testutil.WritePath(t, projectYAML, "KEY:\n  value: proj-yaml@h\n  host: p.example\n")

	testUI := termiotest.NewTestMock(t)
	specs := MergeSecretSpecs(
		ParseSecretSpecLegacy(user, &testUI),
		ParseSecretSpecLegacy(project, &testUI),
		ParseSecretSpecYAML(userYAML, &testUI),
		ParseSecretSpecYAML(projectYAML, &testUI),
	)
	secrets := BuildSecretsFromSpecs(specs, nil, &testUI)

	byVar := map[string]msb.SecretEntry{}
	for _, s := range secrets {
		byVar[s.EnvVar] = s
	}
	if got := byVar["KEY"].Value; got != "proj-yaml@h" {
		t.Errorf("KEY value = %q, want proj-yaml@h (yaml wins, project wins)", got)
	}
	if got := byVar["ONLY_LEGACY"].Value; got != "v" {
		t.Errorf("ONLY_LEGACY value = %q, want v", got)
	}
}

func TestBuildSecretsFromSpecsDangerousFlagWithHosts(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", AllowAnyHostDangerous: true, Hosts: []string{"h.example"}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if secrets[0].Value != "v" {
		t.Errorf("Value = %q, want v", secrets[0].Value)
	}
	if secrets[0].Allow[0] != "h.example" {
		t.Errorf("Allow = %v, want [h.example]", secrets[0].Allow)
	}
}

func TestMergePrecedence4Layers(t *testing.T) {
	dir := t.TempDir()
	userLegacy := filepath.Join(dir, "user.env.secret")
	projectLegacy := filepath.Join(dir, "project.env.secret")
	userYAML := filepath.Join(dir, "user.env.secret.yaml")
	projectYAML := filepath.Join(dir, "project.env.secret.yaml")

	testutil.WritePath(t, userLegacy, "A=user-legacy@h.example\nB=user-legacy@h.example\n")
	testutil.WritePath(t, projectLegacy, "A=proj-legacy@h.example\n")
	testutil.WritePath(
		t,
		userYAML,
		"C:\n  value: user-yaml\n  allow_any_host_dangerous: true\nD:\n  value: user-yaml\n  host: u.example\n",
	)
	testutil.WritePath(
		t,
		projectYAML,
		"C:\n  value: proj-yaml\n  host: p.example\nD:\n  value: proj-yaml\n  allow_any_host_dangerous: true\nE:\n  value: proj-only\n  host: e.example\n",
	)

	testUI := termiotest.NewTestMock(t)
	specs := MergeSecretSpecs(
		ParseSecretSpecLegacy(userLegacy, &testUI),
		ParseSecretSpecLegacy(projectLegacy, &testUI),
		ParseSecretSpecYAML(userYAML, &testUI),
		ParseSecretSpecYAML(projectYAML, &testUI),
	)
	secrets := BuildSecretsFromSpecs(specs, nil, &testUI)

	byVar := map[string]msb.SecretEntry{}
	for _, s := range secrets {
		byVar[s.EnvVar] = s
	}

	// A: project-legacy wins over user-legacy
	if got := byVar["A"].Value; got != "proj-legacy" {
		t.Errorf("A value = %q, want proj-legacy", got)
	}
	// B: user-YAML doesn't override B (B not in YAML), but user-YAML C dangerous doesn't affect B
	if got := byVar["B"].Value; got != "user-legacy" {
		t.Errorf("B value = %q, want user-legacy", got)
	}
	// C: project-YAML overrides user-YAML (full replace)
	if got := byVar["C"].Value; got != "proj-yaml" {
		t.Errorf("C value = %q, want proj-yaml", got)
	}
	// D: user-YAML (host: u.example) overridden by project-YAML (dangerous)
	if got := byVar["D"].Value; got != "proj-yaml" {
		t.Errorf("D value = %q, want proj-yaml", got)
	}
	// E: only in project-YAML
	if got := byVar["E"].Value; got != "proj-only" {
		t.Errorf("E value = %q, want proj-only", got)
	}
}

func TestParseSecretSpecLegacyValueOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "FOO=val@h.example\n")
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecLegacy(path, &testUI)
	want := map[string]SecretSpec{"FOO": {Value: "val", Hosts: []string{"h.example"}}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("got %#v, want %#v", specs, want)
	}
}

func TestBuildSecretsEmptyHostname(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Hosts: []string{""}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if secrets[0].Allow[0] != "" {
		t.Errorf("Allow = %v, want [\"\"]", secrets[0].Allow)
	}
}

func TestBuildSecretsYAMLValueOnlyWithNoHostsDropped(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "env.secret")
	yamlPath := filepath.Join(dir, "env.secret.yaml")

	testutil.WritePath(t, legacyPath, "KEY=legacy@h.example\n")
	testutil.WritePath(t, yamlPath, "KEY:\n  value: yaml-only\n")

	testUI := termiotest.NewTestMock(t)
	specs := MergeSecretSpecs(
		ParseSecretSpecLegacy(legacyPath, &testUI),
		ParseSecretSpecYAML(yamlPath, &testUI),
	)
	secrets := BuildSecretsFromSpecs(specs, nil, &testUI)
	// YAML entry with value only fully replaces legacy spec; no hosts → dropped
	if len(secrets) != 0 {
		t.Errorf("expected 0 secrets (YAML value-only replaces legacy hosts), got %d", len(secrets))
	}
	if len(testUI.WarnCalls) == 0 {
		t.Error("expected a warning for the dropped entry")
	}
}

func TestMergeSecretSpecsYAMLOnlyKeyWins(t *testing.T) {
	dir := t.TempDir()
	userYAML := filepath.Join(dir, "user.env.secret.yaml")
	projectYAML := filepath.Join(dir, "project.env.secret.yaml")

	testutil.WritePath(t, userYAML, "KEY:\n  value: user-yaml\n  host: u.example\n")
	testutil.WritePath(
		t,
		projectYAML,
		"KEY:\n  value: proj-yaml\n  host: p.example\nEXTRA:\n  value: extras\n  host: e.example\n",
	)

	testUI := termiotest.NewTestMock(t)
	specs := MergeSecretSpecs(
		ParseSecretSpecYAML(userYAML, &testUI),
		ParseSecretSpecYAML(projectYAML, &testUI),
	)
	secrets := BuildSecretsFromSpecs(specs, nil, &testUI)

	byVar := map[string]msb.SecretEntry{}
	for _, s := range secrets {
		byVar[s.EnvVar] = s
	}

	if got := byVar["KEY"].Value; got != "proj-yaml" {
		t.Errorf("KEY value = %q, want proj-yaml", got)
	}
	if got := byVar["EXTRA"].Value; got != "extras" {
		t.Errorf("EXTRA value = %q, want extras", got)
	}
}

func TestParseSecretSpecLegacyValueWithAtAtEnd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "FOO=value@@h.example\n")
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecLegacy(path, &testUI)
	want := map[string]SecretSpec{"FOO": {Value: "value@", Hosts: []string{"h.example"}}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("got %#v, want %#v", specs, want)
	}
}

func TestBuildSecretsFromSpecsOnlySingleHost(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Host: "h.example"}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if secrets[0].Allow[0] != "h.example" {
		t.Errorf("Allow = %v, want [h.example]", secrets[0].Allow)
	}
}

func TestBuildSecretsFromSpecsAppliesAllowPlaceholderFor(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Hosts: []string{"git.example"}}}
	secrets := BuildSecretsFromSpecs(in, []string{"model.example"}, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if !slices.Equal(secrets[0].Passthrough, []string{"model.example"}) {
		t.Errorf("Passthrough = %v, want [model.example]", secrets[0].Passthrough)
	}
}

// TestBuildSecretsFromSpecsAllowPlaceholderForExcludesAllowedHost pins that a
// host a secret already allows keeps substitution: it must not also be a
// placeholder-passthrough host, because the runtime rejects a host listed in
// both.
func TestBuildSecretsFromSpecsAllowPlaceholderForExcludesAllowedHost(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Hosts: []string{"model.example"}}}
	secrets := BuildSecretsFromSpecs(in, []string{"model.example"}, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if len(secrets[0].Passthrough) != 0 {
		t.Errorf("Passthrough = %v, want empty (host is already allowed)", secrets[0].Passthrough)
	}
}

// TestBuildSecretsFromSpecsAllowPlaceholderForContinuesPastSkippedHost pins
// that a skipped host earlier in the list does not stop the scan: the allowed
// host is excluded with continue, and the later passthrough host must survive.
// A break would stop at the first host and drop every host after it.
func TestBuildSecretsFromSpecsAllowPlaceholderForContinuesPastSkippedHost(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Hosts: []string{"git.example"}}}
	secrets := BuildSecretsFromSpecs(in, []string{"git.example", "model.example"}, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if !slices.Equal(secrets[0].Passthrough, []string{"model.example"}) {
		t.Errorf(
			"Passthrough = %v, want [model.example] (the allowed host is skipped, not a loop stop)",
			secrets[0].Passthrough,
		)
	}
}

// TestBuildSecretsFromSpecsAllowPlaceholderForSkipsAllowAnyHostSecret pins that
// a secret allowing every host (Allow ["*"]) gets no placeholder passthrough:
// it already substitutes everywhere, and the runtime rejects the combination.
func TestBuildSecretsFromSpecsAllowPlaceholderForSkipsAllowAnyHostSecret(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", AllowAnyHostDangerous: true}}
	secrets := BuildSecretsFromSpecs(in, []string{"model.example"}, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if len(secrets[0].Passthrough) != 0 {
		t.Errorf("Passthrough = %v, want empty for an allow-any-host secret", secrets[0].Passthrough)
	}
}

func TestBuildSecretsFromSpecsEmptyAllowPlaceholderForLeavesPassthroughNil(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Hosts: []string{"git.example"}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if secrets[0].Passthrough != nil {
		t.Errorf("Passthrough = %v, want nil so the fingerprint does not flip", secrets[0].Passthrough)
	}
}

// TestBuildSecretsFromSpecsAllowPlaceholderForDedupesAndSorts pins that the
// placeholder-passthrough hosts are deduplicated and sorted, so the same config
// with reordered entries yields an identical entry (and an identical
// fingerprint).
func TestBuildSecretsFromSpecsAllowPlaceholderForDedupesAndSorts(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Hosts: []string{"git.example"}}}
	secrets := BuildSecretsFromSpecs(in, []string{"b.example", "a.example", "b.example"}, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if !slices.Equal(secrets[0].Passthrough, []string{"a.example", "b.example"}) {
		t.Errorf("Passthrough = %v, want [a.example b.example]", secrets[0].Passthrough)
	}
}

// TestBuildSecretsFromSpecsDeterministicOrder pins that secret entries are
// emitted in a stable order. The specs input is map-backed and therefore
// unordered, so without sorting the entry order (and any dependent output)
// varies run to run.
func TestBuildSecretsFromSpecsDeterministicOrder(t *testing.T) {
	specs := map[string]SecretSpec{
		"ZED":     {Value: "z", Host: "z.example"},
		"ALPHA":   {Value: "a", Host: "a.example"},
		"MIKE":    {Value: "m", Host: "m.example"},
		"BRAVO":   {Value: "b", Host: "b.example"},
		"CHARLIE": {Value: "c", Host: "c.example"},
	}
	testUI := termiotest.NewTestMock(t)

	for range 50 {
		entries := BuildSecretsFromSpecs(specs, nil, &testUI)
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.EnvVar)
		}
		if !slices.IsSorted(names) {
			t.Fatalf("secret entries must be emitted in a stable sorted order, got %v", names)
		}
	}
}

func TestParseSecretSpecYAMLHeaderFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret.yaml")
	testutil.WritePath(t, path, "FOO:\n  value: x\n  host: h.example\n  header_fields: [X-Api-Key, Authorization]\n")
	testUI := termiotest.NewTestMock(t)

	specs := ParseSecretSpecYAML(path, &testUI)
	want := map[string]SecretSpec{"FOO": {
		Value: "x", Host: "h.example", HeaderFields: []string{"X-Api-Key", "Authorization"},
	}}
	if !reflect.DeepEqual(specs, want) {
		t.Errorf("got %#v, want %#v", specs, want)
	}
}

func TestBuildSecretsFromSpecsHeaderFieldsScoped(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {
		Value: "v", Host: "h.example", HeaderFields: []string{"authorization", "x-api-key"},
	}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if !slices.Equal(secrets[0].Substitution.HeaderFields, []string{"authorization", "x-api-key"}) {
		t.Errorf("HeaderFields = %v, want [authorization x-api-key]", secrets[0].Substitution.HeaderFields)
	}
}

func TestBuildSecretsFromSpecsHeaderFieldsAbsentIsAllHeaders(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Host: "h.example"}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if len(secrets[0].Substitution.HeaderFields) != 0 {
		t.Errorf("HeaderFields = %v, want empty so all headers substitute", secrets[0].Substitution.HeaderFields)
	}
}

func TestBuildSecretsFromSpecsHeaderFieldsEmptySliceIsAllHeaders(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {Value: "v", Host: "h.example", HeaderFields: []string{}}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if len(secrets[0].Substitution.HeaderFields) != 0 {
		t.Errorf("HeaderFields = %v, want empty so all headers substitute", secrets[0].Substitution.HeaderFields)
	}
}

// TestBuildSecretsFromSpecsHeaderFieldsCanonical pins that case-, order- and
// duplicate-only differences collapse to one canonical slice, so the built
// entry (and its fingerprint) is identical for equivalent inputs.
func TestBuildSecretsFromSpecsHeaderFieldsCanonical(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {
		Value: "v", Host: "h.example",
		HeaderFields: []string{"X-Api-Key", "authorization", "x-api-key", "AUTHORIZATION"},
	}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if !slices.Equal(secrets[0].Substitution.HeaderFields, []string{"authorization", "x-api-key"}) {
		t.Errorf("HeaderFields = %v, want [authorization x-api-key]", secrets[0].Substitution.HeaderFields)
	}
}

// TestNormalizeHeaderFields exercises the helper's contract directly. An
// empty or nil list collapses to nil (the SDK's all-headers default), a
// single field is kept rather than treated as empty, and the dedup loop must
// keep scanning after a repeat so a later distinct field survives.
func TestNormalizeHeaderFields(t *testing.T) {
	tests := []struct {
		name string
		in   []string
		want []string
	}{
		{"nil stays nil", nil, nil},
		{"empty collapses to nil", []string{}, nil},
		{"single field", []string{"Authorization"}, []string{"authorization"}},
		{
			"duplicate before distinct",
			[]string{"X-Api-Key", "X-API-KEY", "Authorization"},
			[]string{"authorization", "x-api-key"},
		},
		{
			"case and order only",
			[]string{"X-Api-Key", "authorization", "x-api-key", "AUTHORIZATION"},
			[]string{"authorization", "x-api-key"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := normalizeHeaderFields(tt.in)
			if !slices.Equal(got, tt.want) {
				t.Errorf("normalizeHeaderFields(%v) = %v, want %v", tt.in, got, tt.want)
			}
			if tt.want == nil && got != nil {
				t.Errorf("normalizeHeaderFields(%v) = %v, want nil (all-headers default)", tt.in, got)
			}
		})
	}
}

// TestPlaceholderFor pins the placeholder form a managed config carries
// verbatim: the runtime substitutes it, so the helper must produce exactly
// "${" + envVar + "}".
func TestPlaceholderFor(t *testing.T) {
	if got := PlaceholderFor("OPENAI_API_KEY"); got != "${OPENAI_API_KEY}" {
		t.Errorf("PlaceholderFor = %q, want %q", got, "${OPENAI_API_KEY}")
	}
}

// TestBuildSecretsFromSpecsCarriesPlaceholder pins that a spec's explicit
// placeholder reaches the built entry, so the runtime substitutes the same
// placeholder a managed config file was written with.
func TestBuildSecretsFromSpecsCarriesPlaceholder(t *testing.T) {
	testUI := termiotest.NewTestMock(t)
	in := map[string]SecretSpec{"K": {
		Value: "v", Host: "h.example", Placeholder: PlaceholderFor("K"),
	}}
	secrets := BuildSecretsFromSpecs(in, nil, &testUI)
	if len(secrets) != 1 {
		t.Fatalf("expected 1 secret, got %d", len(secrets))
	}
	if secrets[0].Placeholder != "${K}" {
		t.Errorf("Placeholder = %q, want %q", secrets[0].Placeholder, "${K}")
	}
}

// TestParseSecretSpecLegacyTrimsKey pins that the legacy parser trims
// surrounding whitespace from a key; the line is trimmed as a whole, but the
// part before '=' can still carry trailing spaces.
func TestParseSecretSpecLegacyTrimsKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "KEY =value@h.example\n")
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecLegacy(path, &testUI)
	if _, ok := specs["KEY"]; !ok {
		t.Errorf("expected trimmed key \"KEY\", got %#v", specs)
	}
}

// TestParseSecretSpecLegacyEmptyKey verifies that a line with an empty (after
// trimming) key is skipped.
func TestParseSecretSpecLegacyEmptyKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "env.secret")
	testutil.WritePath(t, path, "=val@h.example\nFOO=bar@baz.example\n")
	testUI := termiotest.NewTestMock(t)
	specs := ParseSecretSpecLegacy(path, &testUI)
	if _, ok := specs["FOO"]; !ok {
		t.Error("expected FOO to be parsed")
	}
	if len(specs) != 1 {
		t.Errorf("expected only 1 spec (empty key skipped), got %d", len(specs))
	}
}

// TestSafeYAMLDiagnosticFallsBackWithoutContent pins the description of a
// failure the stage table does not know: an error that is no load error, and a
// load error from a stage without a description, keep the position but never
// the parser's message.
func TestSafeYAMLDiagnosticFallsBackWithoutContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"not a load error", errors.New("secret-text"), unknownYAMLFailure},
		{
			"unknown stage",
			yaml.NewLoadError(yaml.EmitterStage, "secret-text", yaml.Mark{Line: 2, Column: 3}, nil),
			"line 2, column 3: " + unknownYAMLFailure,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := safeYAMLDiagnostic(tc.err); got != tc.want {
				t.Errorf("safeYAMLDiagnostic = %q, want %q", got, tc.want)
			}
		})
	}
}
