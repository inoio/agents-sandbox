package analyser

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/sandbox/channel"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

// piHomeKey is a read-back report of a key pi's /login stored: its store names
// no endpoint, so it carries no hosts.
var piHomeKey = readback.ExposedKey{
	Source:   ".pi/agent/auth.json",
	Provider: "openrouter",
	EnvVar:   "OPENROUTER_API_KEY",
	Value:    "sk-or-v1-real",
	FollowUp: "Run /login openrouter.",
}

// realUse is an attribution of the key's real value at host in header.
func realUse(host, header string) channel.Attribution {
	//exhaustruct:ignore // a real-value attribution names no placeholder
	return channel.Attribution{
		Host: host, Path: "/api/v1/chat/completions", Credential: "OPENROUTER_API_KEY",
		HeaderNames: []string{header}, SawReal: true,
	}
}

// homeKeyFindingFor returns the one secret-bearing or exposed-key finding the
// session yields for piHomeKey, ignoring the network finding.
func homeKeyFindingFor(t *testing.T, homeKeys map[string]string, attribution ...channel.Attribution) Finding {
	t.Helper()
	return keyFindingFor(t, piHomeKey, homeKeys, attribution...)
}

func keyFindingFor(
	t *testing.T, key readback.ExposedKey, homeKeys map[string]string, attribution ...channel.Attribution,
) Finding {
	t.Helper()
	//exhaustruct:ignore // only the home key and its attribution matter
	findings := ObservationFindings(SessionFacts{
		ReadBack:    readback.ReadBack{Exposed: []readback.ExposedKey{key}},
		Observation: channel.Observation{Attribution: attribution},
		Current:     narrowNone(),
		HomeKeys:    homeKeys,
	})
	var keyFindings []Finding
	for _, finding := range findings {
		if strings.Contains(finding.Evidence.Summary, "~/"+piHomeKey.Source) {
			keyFindings = append(keyFindings, finding)
		}
	}
	require.Len(t, keyFindings, 1)
	return keyFindings[0]
}

func TestAHomeKeyUsedAtOneHostBecomesASecretScopedThere(t *testing.T) {
	t.Parallel()

	anotherSecret := realUse("other.example", "x-api-key")
	anotherSecret.Credential = "OTHER_KEY"
	noHost := realUse("", "x-api-key")
	finding := homeKeyFindingFor(t, map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-real")},
		anotherSecret, noHost, realUse("OpenRouter.ai", "authorization"), realUse("openrouter.ai", "authorization"))

	require.True(t, finding.AlwaysAsk, "Save all does not accept a learned scope")
	require.Equal(t, evidenceChannelProxy, finding.Evidence.Channel)
	require.Equal(t, []string{"openrouter.ai"}, finding.Evidence.Destinations)
	require.Contains(t, finding.Evidence.Summary, "openrouter.ai")
	require.Contains(t, finding.Evidence.Summary, "authorization")
	secret := secretWriteOf(t, finding)
	//exhaustruct:ignore // a proposal never removes; the read-back resolves the value
	require.Equal(t, SecretWrite{
		EnvVar: "OPENROUTER_API_KEY", Provider: "openrouter",
		Hosts: []string{"openrouter.ai"}, HeaderFields: []string{"authorization"},
	}, *secret)
	require.Contains(t, writeTexts(finding), piHomeKey.FollowUp)
	for _, write := range finding.Writes {
		require.Nil(t, write.HomeFile(), "nothing is provisioned in the store's place")
	}
}

func TestAHomeKeyIsNotScopedWithoutItsOwnObservedUse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		homeKeys    map[string]string
		attribution []channel.Attribution
	}{
		"a replay holds no looked-up value": {
			attribution: []channel.Attribution{realUse("openrouter.ai", "authorization")},
		},
		"the proxy resolved another value": {
			homeKeys:    map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-older")},
			attribution: []channel.Attribution{realUse("openrouter.ai", "authorization")},
		},
		"the session never sent it": {
			homeKeys: map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-real")},
		},
		"only a placeholder crossed": {
			homeKeys: map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-real")},
			attribution: []channel.Attribution{{
				Host: "openrouter.ai", Credential: "OPENROUTER_API_KEY",
				HeaderNames: []string{"authorization"}, SawPlaceholder: true,
			}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			finding := homeKeyFindingFor(t, tc.homeKeys, tc.attribution...)

			requireReportOnly(t, finding)
			require.Contains(t, finding.Evidence.Summary, "did not show where it is used")
			require.Contains(t, writeTexts(finding)[0], "run --learn")
		})
	}
}

// A configured secret of the key's name is what the session's attribution under
// that name saw: with another value, an unrelated header that set off the lookup
// does not make it the home key's use; with the key's own value, it is.
func TestAHomeKeyIsScopedUnderAConfiguredNameOnlyForTheSameValue(t *testing.T) {
	t.Parallel()
	keyFinding := func(t *testing.T, configuredValue string) Finding {
		t.Helper()
		//exhaustruct:ignore // only the home key, the configured secret, and the attribution matter
		findings := ObservationFindings(SessionFacts{
			ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{piHomeKey}},
			Observation: channel.Observation{Attribution: []channel.Attribution{
				realUse("openrouter.ai", "authorization"),
			}},
			Current: narrowNone(),
			ConfiguredSecrets: map[string]ConfiguredSecret{
				"OPENROUTER_API_KEY": {Value: configuredValue, Hosts: []string{"openrouter.ai"}},
			},
			HomeKeys: map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-real")},
		})
		var keyFindings []Finding
		for _, finding := range findings {
			if strings.Contains(finding.Evidence.Summary, "~/"+piHomeKey.Source) {
				keyFindings = append(keyFindings, finding)
			}
		}
		require.Len(t, keyFindings, 1)
		return keyFindings[0]
	}

	t.Run("another value", func(t *testing.T) {
		t.Parallel()
		finding := keyFinding(t, "sk-or-v1-configured")
		requireReportOnly(t, finding)
		require.Contains(t, finding.Evidence.Summary, "did not show where it is used")
	})
	t.Run("the key's own value", func(t *testing.T) {
		t.Parallel()
		finding := keyFinding(t, piHomeKey.Value)
		require.Equal(t, []string{"openrouter.ai"}, secretWriteOf(t, finding).Hosts)
	})
}

// The channel never looked up a name the map lacks, so even a key whose value
// reads as empty is not matched against the missing entry.
func TestAHomeKeyTheChannelNeverLookedUpIsNotScoped(t *testing.T) {
	t.Parallel()
	valueless := piHomeKey
	valueless.Value = ""

	finding := keyFindingFor(t, valueless, map[string]string{"OTHER_KEY": HomeKeyDigest("x")},
		realUse("openrouter.ai", "authorization"))

	requireReportOnly(t, finding)
}

// Every exposed key yields its finding, whichever kind comes first.
func TestEveryExposedKeyYieldsItsFinding(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the exposed keys matter
	findings := ObservationFindings(SessionFacts{
		ReadBack: readback.ReadBack{Exposed: []readback.ExposedKey{piHomeKey, exposedCodexKey}},
		Current:  narrowNone(),
	})

	var sources []string
	for _, finding := range findings {
		for _, source := range []string{piHomeKey.Source, exposedCodexKey.Source} {
			if strings.Contains(finding.Evidence.Summary, "~/"+source) {
				sources = append(sources, source)
			}
		}
	}
	require.Equal(t, []string{piHomeKey.Source, exposedCodexKey.Source}, sources)
	require.Len(t, findings, 2, "an unconflicted key yields no conflict report")
}

func TestAHomeKeySentToTwoDestinationsIsNotScoped(t *testing.T) {
	t.Parallel()
	for name, attribution := range map[string][]channel.Attribution{
		"two hosts":   {realUse("openrouter.ai", "authorization"), realUse("exfil.example", "authorization")},
		"two headers": {realUse("openrouter.ai", "authorization"), realUse("openrouter.ai", "x-api-key")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			finding := homeKeyFindingFor(
				t,
				map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-real")},
				attribution...)

			requireReportOnly(t, finding)
			require.Contains(t, finding.Evidence.Summary, "more than one destination")
			require.NotContains(t, writeTexts(finding)[0], "run --learn", "learning again sees the same traffic")
			require.Contains(t, writeTexts(finding)[0], "declare OPENROUTER_API_KEY as an env secret")
			require.NotEmpty(t, finding.Evidence.Destinations)
		})
	}
}

func TestAHomeKeyClaimsItsNameLikeAnyOtherKey(t *testing.T) {
	t.Parallel()
	//exhaustruct:ignore // only the claims on the name matter
	findings := ObservationFindings(SessionFacts{
		ReadBack: readback.ReadBack{
			Exposed: []readback.ExposedKey{piHomeKey},
			Static: []readback.Credential{{
				Kind: readback.CredentialStatic, EnvVar: "OPENROUTER_API_KEY", Value: "sk-or-v1-real",
				Hosts: []string{"openrouter.example"},
			}},
		},
		Observation: channel.Observation{Attribution: []channel.Attribution{realUse("openrouter.ai", "authorization")}},
		Current:     narrowNone(),
		HomeKeys:    map[string]string{"OPENROUTER_API_KEY": HomeKeyDigest("sk-or-v1-real")},
	})

	for _, finding := range findings {
		for _, write := range finding.Writes {
			require.Nil(t, write.Secret(), "a name two sources scope differently is refused: %+v", finding)
		}
	}
}

func requireReportOnly(t *testing.T, finding Finding) {
	t.Helper()
	require.False(t, finding.AlwaysAsk)
	for _, write := range finding.Writes {
		require.True(t, writeOnlyRendersText(write), "a report-only finding writes nothing: %+v", write)
	}
}

func secretWriteOf(t *testing.T, finding Finding) *SecretWrite {
	t.Helper()
	for _, write := range finding.Writes {
		if write.Secret() != nil {
			return write.Secret()
		}
	}
	t.Fatalf("finding proposes no secret: %+v", finding)
	return nil
}

func writeTexts(finding Finding) []string {
	var texts []string
	for _, write := range finding.Writes {
		texts = append(texts, write.Text)
	}
	return texts
}
