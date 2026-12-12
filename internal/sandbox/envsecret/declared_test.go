package envsecret

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/projectguard"
)

// TestDeclaredSecretSpecsReadsBothFormats pins that a name declared in the
// structured file, the legacy file, or both is returned from each.
func TestDeclaredSecretSpecsReadsBothFormats(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret.yaml"),
		[]byte("KEY:\n  value: v1\n  hosts: [a.example]\nOTHER:\n  value: o\n  host: o.example\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret"), []byte("KEY=v2@b.example\n"), 0o600))

	declared, err := DeclaredSecretSpecs(dir, "KEY")

	require.NoError(t, err)
	require.Equal(t, []SecretSpec{
		{Value: "v1", Hosts: []string{"a.example"}},
		{Value: "v2", Hosts: []string{"b.example"}},
	}, declared)
}

// TestDeclaredSecretSpecsCountsAMalformedLegacyLine pins that a legacy line the
// loader skips for want of a host still declares its name, as a spec no
// binding is compatible with, while another name's malformed line does not.
func TestDeclaredSecretSpecsCountsAMalformedLegacyLine(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret"), []byte("KEY=owned\nOTHER=x\n"), 0o600))

	declared, err := DeclaredSecretSpecs(dir, "KEY")

	require.NoError(t, err)
	require.Equal(t, []SecretSpec{{}}, declared)
	require.False(t, SpecsCompatible(declared[0], SecretSpec{Value: "owned", Hosts: []string{"a.example"}}))

	declared, err = DeclaredSecretSpecs(dir, "THIRD")

	require.NoError(t, err)
	require.Empty(t, declared)
}

// TestDeclaredSecretSpecsTreatsAbsentFilesAsNoDeclaration pins that a scope
// without secret files declares nothing and is no error.
func TestDeclaredSecretSpecsTreatsAbsentFilesAsNoDeclaration(t *testing.T) {
	declared, err := DeclaredSecretSpecs(t.TempDir(), "KEY")

	require.NoError(t, err)
	require.Empty(t, declared)
}

// TestDeclaredSecretSpecsRefusesAnUnparseableFile pins that a structured file
// the loader cannot parse is an error, not an absent declaration.
func TestDeclaredSecretSpecsRefusesAnUnparseableFile(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "env.secret.yaml"), []byte("KEY: [unclosed\n"), 0o600))

	_, err := DeclaredSecretSpecs(dir, "KEY")

	require.Error(t, err)
}

// TestDeclaredSecretSpecsReportsAnUnreadableFile pins that a secret file that
// exists but cannot be read is an error.
func TestDeclaredSecretSpecsReportsAnUnreadableFile(t *testing.T) {
	for _, name := range []string{"env.secret.yaml", "env.secret"} {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0o700))

		_, err := DeclaredSecretSpecs(dir, "KEY")

		require.Error(t, err, name)
	}
}

// TestSpecsCompatibleAcceptsOnlyTheSameBinding pins which existing declaration
// a new binding may reuse: the same value, placeholder, hosts, and header
// fields, compared as case-insensitive sets, and never an any-host spec.
func TestSpecsCompatibleAcceptsOnlyTheSameBinding(t *testing.T) {
	proposed := SecretSpec{
		Value:        "v",
		Hosts:        []string{"a.example", "b.example"},
		HeaderFields: []string{"x-api-key"},
		Placeholder:  "${KEY}",
	}
	cases := map[string]struct {
		existing SecretSpec
		want     bool
	}{
		"the same binding": {proposed, true},
		"hosts in another order, case, and form": {SecretSpec{
			Value: "v", Host: "B.example", Hosts: []string{"a.example", "a.example"},
			HeaderFields: []string{"X-Api-Key"}, Placeholder: "${KEY}",
		}, true},
		"a different value": {SecretSpec{
			Value: "w", Hosts: proposed.Hosts, HeaderFields: proposed.HeaderFields, Placeholder: "${KEY}",
		}, false},
		"no placeholder": {SecretSpec{
			Value: "v", Hosts: proposed.Hosts, HeaderFields: proposed.HeaderFields,
		}, false},
		"a broader host set": {SecretSpec{
			Value: "v", Hosts: []string{"a.example", "b.example", "c.example"},
			HeaderFields: proposed.HeaderFields, Placeholder: "${KEY}",
		}, false},
		"a narrower host set": {SecretSpec{
			Value: "v", Hosts: []string{"a.example"}, HeaderFields: proposed.HeaderFields, Placeholder: "${KEY}",
		}, false},
		"other header fields": {SecretSpec{
			Value: "v", Hosts: proposed.Hosts, Placeholder: "${KEY}",
		}, false},
		"any host": {SecretSpec{
			Value: "v", Hosts: proposed.Hosts, HeaderFields: proposed.HeaderFields, Placeholder: "${KEY}",
			AllowAnyHostDangerous: true,
		}, false},
	}
	for name, tc := range cases {
		require.Equal(t, tc.want, SpecsCompatible(tc.existing, proposed), name)
	}
	anyHost := proposed
	anyHost.AllowAnyHostDangerous = true
	require.False(t, SpecsCompatible(anyHost, anyHost), "an any-host binding is never reused")
}

// TestSpecsCompatibleRefusesAnAnyHostProposal pins that a proposal granting any
// host never reuses a declaration, however alike the rest.
func TestSpecsCompatibleRefusesAnAnyHostProposal(t *testing.T) {
	existing := SecretSpec{Value: "v", Hosts: []string{"a.example"}}
	proposed := existing
	proposed.AllowAnyHostDangerous = true

	require.True(t, SpecsCompatible(existing, existing))
	require.False(t, SpecsCompatible(existing, proposed))
}

// TestDeclaredSecretSpecsRefusesADeletedApprovedFile pins that a guard refusal
// of an approved, since deleted secret file is an error, not an absent file.
func TestDeclaredSecretSpecsRefusesADeletedApprovedFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "env.secret.yaml")
	content := []byte("KEY:\n  value: v\n  host: a.example\n")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	t.Cleanup(projectguard.Install(
		[]string{dir},
		map[string]projectguard.Approval{path: projectguard.ApprovalOf(content)},
	))
	require.NoError(t, os.Remove(path))

	_, err := DeclaredSecretSpecs(dir, "KEY")

	require.ErrorIs(t, err, projectguard.ErrNotApproved)
}

// TestDeclaredEnvVarsReturnsTheEffectiveHostScope pins that a declaration
// resolves to its host list per env-var name, later scopes override earlier
// ones, and no value is exposed.
func TestDeclaredEnvVarsReturnsTheEffectiveHostScope(t *testing.T) {
	generic := t.TempDir()
	perSlug := t.TempDir()
	require.NoError(t, os.WriteFile(
		filepath.Join(generic, "env.secret.yaml"),
		[]byte(
			"KEY:\n  value: generic-value\n  hosts: [generic.example]\nKEEP:\n  value: keep\n  host: keep.example\n",
		),
		0o600,
	))
	require.NoError(t, os.WriteFile(filepath.Join(perSlug, "env.secret.yaml"),
		[]byte("KEY:\n  value: slug-value\n  host: slug.example\n"), 0o600))

	declared, err := DeclaredEnvVars([]configpaths.ConfigScope{
		{Kind: configpaths.ScopeGenericUser, Dir: generic},
		{Kind: configpaths.ScopePerSlugUser, Dir: perSlug},
	})

	require.NoError(t, err)
	require.Equal(t, []string{"slug.example"}, declared["KEY"], "the later scope overrides")
	require.Equal(t, []string{"keep.example"}, declared["KEEP"])
	require.NotContains(t, declared, "generic-value")
	for _, hosts := range declared {
		require.NotContains(t, hosts, "generic-value")
		require.NotContains(t, hosts, "slug-value")
		require.NotContains(t, hosts, "keep")
	}
}
