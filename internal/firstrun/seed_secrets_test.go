package firstrun

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configpaths"
	"github.com/inoio/agents-sandbox/internal/configpaths/configpathstest"
	"github.com/inoio/agents-sandbox/internal/sandbox/envsecret"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
	"github.com/inoio/agents-sandbox/internal/sandbox/transfer"
)

// TestHeaderSecretsOfSkipsCredentialsWithoutAHeaderField pins that only a
// header-bound credential becomes a header secret, and that skipping one leaves
// the later credentials of the file in the list.
func TestHeaderSecretsOfSkipsCredentialsWithoutAHeaderField(t *testing.T) {
	t.Parallel()
	file := transferredFile{result: transfer.TransferResult{Credentials: []readback.Credential{
		{Path: []string{"apiKey"}, Hosts: []string{"a.example.net"}, Field: ""},
		{
			Path: []string{"headers", "X-Token"}, Hosts: []string{"b.example.net"},
			Field: "x-token", HeaderFields: []string{"x-token"},
		},
	}}}

	got := headerSecretsOf(file)
	want := []transfer.HeaderSecret{{
		Path: []string{"headers", "X-Token"}, Host: "b.example.net",
		HeaderFields: []string{"x-token"},
	}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("header secrets (-want +got):\n%s", diff)
	}
}

func TestWithCreatedSecretsScopesEachSecretAsOfferedAndLeavesTheInputUntouched(t *testing.T) {
	declared := envsecret.TransferDeclarations{
		Hosts:               map[string][]string{"OLD": {"old.example.com"}},
		HeaderBound:         map[string]envsecret.HeaderScope{},
		LiteralPlaceholders: nil, GroupOwned: nil, AnyHost: nil,
	}

	result := withCreatedSecrets(declared, []transfer.MissingSecret{
		{EnvVar: "TOKEN", Host: "b.example.com", HeaderFields: []string{"authorization"}, Path: nil},
		{EnvVar: "KEY", Host: "a.example.com", HeaderFields: nil, Path: nil},
	})

	require.Equal(t, map[string][]string{"OLD": {"old.example.com"}, "KEY": {"a.example.com"}}, result.Hosts)
	require.Equal(t, map[string]envsecret.HeaderScope{
		"TOKEN": {Hosts: []string{"b.example.com"}, Fields: []string{"authorization"}},
	}, result.HeaderBound)
	require.Equal(t, map[string][]string{"OLD": {"old.example.com"}}, declared.Hosts, "the input is not changed")
	require.Empty(t, declared.HeaderBound, "the input is not changed")
}

func TestUsableSecretValue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		value  string
		usable bool
	}{
		"token":               {"sk-abcdef123456", true},
		"exactly eight":       {"abcdefgh", true},
		"seven bytes":         {"abcdefg", false},
		"empty":               {"", false},
		"one digit":           {"1", false},
		"padded":              {" abcdefghij", false},
		"trailing newline":    {"abcdefghij\n", false},
		"inner newline":       {"abcdef\nghij", false},
		"invalid utf-8":       {"abcdef\xffghij", false},
		"zero width space":    {"abcdef\u200bghij", false},
		"soft hyphen":         {"abcdef\u00adghij", false},
		"line separator":      {"abcdef\u2028ghij", false},
		"paragraph separator": {"abcdef\u2029ghij", false},
		"byte order mark":     {"abcdef\ufeffghij", false},
		"non-ascii letters":   {"schlüssel-äöü-123", true},
		"too long":            {strings.Repeat("a", 8193), false},
		"longest allowed":     {strings.Repeat("a", 8192), true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.usable, usableSecretValue(tc.value))
		})
	}
}

// TestOfferableSecretsLeavesOutANameTwoReferencesScopeDifferently: one secret
// cannot serve two hosts or two header limits.
func TestOfferableSecretsLeavesOutANameTwoReferencesScopeDifferently(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	//exhaustruct:ignore // the offer filter reads only the paths and the environment
	run := seedRun{
		paths: configpaths.Get(), slug: "widget-abc",
		lookupEnv: hostEnvironment(map[string]string{"KEY": hostSecretValue}),
	}
	first := transfer.MissingSecret{
		EnvVar:       "KEY",
		Host:         "a.example.com",
		HeaderFields: []string{"x-api-key"},
		Path:         nil,
	}
	otherHost, otherHeaders := first, first
	otherHost.Host = "b.example.com"
	otherHeaders.HeaderFields = []string{"authorization"}
	offer := func(second transfer.MissingSecret) []transfer.MissingSecret {
		return run.offerableSecrets([]transfer.MissingSecret{first, second}, envsecret.TransferDeclarations{})
	}

	require.Equal(t, []transfer.MissingSecret{first}, offer(first))
	require.Empty(t, offer(otherHost))
	require.Empty(t, offer(otherHeaders))
}

func TestOwnershipRefusalNamesAProjectGroupDeclaration(t *testing.T) {
	declared := envsecret.TransferDeclarations{GroupOwned: map[string]bool{"SHARED": true}}

	require.Contains(t, ownershipRefusal(declared, "SHARED"), "declared by a project group")
	require.Empty(t, ownershipRefusal(declared, "OTHER"))
}

func TestAddCreatedSecretsRefusesANameAProjectGroupDeclares(t *testing.T) {
	var file admittedTransfer
	file.result.Dependencies = []string{"SHARED"}
	secret := transfer.MissingSecret{
		EnvVar: "SHARED", Host: "a.example.com", HeaderFields: nil, Path: nil,
	}
	declared := envsecret.TransferDeclarations{GroupOwned: map[string]bool{"SHARED": true}}

	names, refusal := (seedRun{}).addCreatedSecrets(
		[]transfer.MissingSecret{secret}, []admittedTransfer{file}, declared,
	)

	require.Nil(t, names)
	require.Contains(t, refusal, "SHARED is declared by a project group")
}

func TestOfferableSecretsSkipsANameAProjectGroupOwns(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	//exhaustruct:ignore // the offer filter reads only the paths and the environment
	run := seedRun{
		paths: configpaths.Get(), slug: "widget-abc",
		lookupEnv: hostEnvironment(map[string]string{"SHARED": hostSecretValue}),
	}
	secret := transfer.MissingSecret{
		EnvVar: "SHARED", Host: "a.example.com", HeaderFields: nil, Path: nil,
	}

	offer := run.offerableSecrets(
		[]transfer.MissingSecret{secret},
		envsecret.TransferDeclarations{GroupOwned: map[string]bool{"SHARED": true}},
	)

	require.Empty(t, offer)
}

// Every ownership or scope declaration keeps a matching name from being
// offered as a created secret.
func TestOfferableSecretsSkipsANameADeclarationForbids(t *testing.T) {
	configpathstest.WithMockConfigPaths(t)
	//exhaustruct:ignore // the offer filter reads only the paths and the environment
	run := seedRun{
		paths: configpaths.Get(), slug: "widget-abc",
		lookupEnv: hostEnvironment(map[string]string{"SHARED": hostSecretValue}),
	}
	secret := transfer.MissingSecret{
		EnvVar: "SHARED", Host: "a.example.com", HeaderFields: nil, Path: nil,
	}
	for name, declared := range map[string]envsecret.TransferDeclarations{
		"header bound": {
			HeaderBound: map[string]envsecret.HeaderScope{
				"SHARED": {Hosts: []string{"a.example.com"}, Fields: []string{"authorization"}},
			},
		},
		"group owned": {GroupOwned: map[string]bool{"SHARED": true}},
		"any host":    {AnyHost: map[string]bool{"SHARED": true}},
	} {
		t.Run(name, func(t *testing.T) {
			require.Empty(t, run.offerableSecrets([]transfer.MissingSecret{secret}, declared))
		})
	}
}

func TestOfferableSecretsDoesNotOfferAnAlreadyRestrictedName(t *testing.T) {
	cases := map[string]envsecret.TransferDeclarations{
		"header-bound": {
			HeaderBound: map[string]envsecret.HeaderScope{
				"KEY": {Hosts: []string{"api.example.com"}, Fields: []string{"authorization"}},
			},
		},
		"any-host": {AnyHost: map[string]bool{"KEY": true}},
	}
	for name, declared := range cases {
		t.Run(name, func(t *testing.T) {
			configpathstest.WithMockConfigPaths(t)
			run := seedRun{
				paths: configpaths.Get(), slug: "widget-abc",
				lookupEnv: hostEnvironment(map[string]string{"KEY": hostSecretValue}),
			}
			missing := transfer.MissingSecret{
				EnvVar: "KEY", Host: "api.example.com", HeaderFields: []string{"authorization"}, Path: nil,
			}

			require.Empty(t, run.offerableSecrets([]transfer.MissingSecret{missing}, declared))
		})
	}
}
