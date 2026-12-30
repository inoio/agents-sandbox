package transfer

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/inoio/agents-sandbox/internal/configdecode"
	"github.com/inoio/agents-sandbox/internal/sandbox/readback"
)

func parsedEffect(t *testing.T, content string) *configdecode.TransferDocument {
	t.Helper()
	document, err := configdecode.ParseTransfer(configdecode.FormatJSON, []byte(content), readback.MaxHashedBytes)
	require.NoError(t, err)
	return document
}

func fingerprintOf(t *testing.T, content string) EffectFingerprint {
	t.Helper()
	fingerprint, err := FingerprintEffect(opencode2TransferPolicy(), parsedEffect(t, content))
	require.NoError(t, err)
	return fingerprint
}

func TestEffectFingerprintMatchesAnEqualNodeAndNamesAChangedOne(t *testing.T) {
	t.Parallel()
	baseline := fingerprintOf(t, `{"share":"manual","provider":{"x":{"options":{"baseURL":"https://a.example/v1"}}}}`)
	candidate := parsedEffect(t, `{"share":"auto","provider":{"x":{"options":{"baseURL":"https://a.example/v1"}}}}`)

	for path, want := range map[string]NodeComparison{
		"share":                      NodeChanged,
		"provider.x.options.baseURL": NodeEqual,
		"provider.x":                 NodeEqual,
		"provider":                   NodeEqual,
	} {
		keyPath := splitTestPath(path)
		got, err := baseline.Compare(keyPath, lookupMember(candidate, keyPath...))
		require.NoError(t, err)
		require.Equal(t, want, got, path)
	}
}

func TestEffectFingerprintReportsAPathTheBaselineLacks(t *testing.T) {
	t.Parallel()
	baseline := fingerprintOf(t, `{"provider":{"x":{}}}`)
	candidate := parsedEffect(t, `{"provider":{"x":{},"y":{}}}`)

	got, err := baseline.Compare([]string{"provider", "y"}, lookupMember(candidate, "provider", "y"))

	require.NoError(t, err)
	require.Equal(t, NodeAbsent, got)
	require.False(t, baseline.Holds([]string{"provider", "y"}))
	require.True(t, baseline.Holds([]string{"provider", "x"}))
}

func TestEffectFingerprintComparesAMissingCandidateNode(t *testing.T) {
	t.Parallel()
	baseline := fingerprintOf(t, `{"share":"manual"}`)

	held, err := baseline.Compare([]string{"share"}, nil)
	require.NoError(t, err)
	require.Equal(t, NodeChanged, held, "a removal changes a node the baseline holds")

	absent, err := baseline.Compare([]string{"lsp"}, nil)
	require.NoError(t, err)
	require.Equal(t, NodeEqual, absent, "a node neither side holds is unchanged")
}

func TestEffectFingerprintSeesOrder(t *testing.T) {
	t.Parallel()
	for name, documents := range map[string][2]string{
		"array elements": {
			`{"permissions":[{"action":"read"},{"action":"edit"}]}`,
			`{"permissions":[{"action":"edit"},{"action":"read"}]}`,
		},
		"object members": {
			`{"permission":{"bash":"ask","edit":"deny"}}`,
			`{"permission":{"edit":"deny","bash":"ask"}}`,
		},
	} {
		baseline := fingerprintOf(t, documents[0])
		candidate := parsedEffect(t, documents[1])
		key := []string{candidate.Root.Members[0].Key}

		got, err := baseline.Compare(key, lookupMember(candidate, key...))

		require.NoError(t, err)
		require.Equal(t, NodeChanged, got, name)
	}
}

func TestEffectFingerprintOfNoDocumentHoldsNothing(t *testing.T) {
	t.Parallel()
	fingerprint, err := FingerprintEffect(opencode2TransferPolicy(), nil)

	require.NoError(t, err)
	require.Empty(t, fingerprint)
	require.False(t, fingerprint.Holds([]string{"provider"}))
}

func TestEffectFingerprintHoldsNoKeyOrValue(t *testing.T) {
	t.Parallel()
	fingerprint := fingerprintOf(t, `{"provider":{"acme-secret-id":{"options":{"apiKey":"sk-live-abc123def456"}}}}`)

	encoded, err := json.Marshal(fingerprint)
	require.NoError(t, err)
	for _, raw := range []string{"provider", "acme-secret-id", "options", "apiKey", "sk-live-abc123def456"} {
		require.NotContains(t, string(encoded), raw)
	}
}

func TestEffectFingerprintTreatsAnArrayAsOneNode(t *testing.T) {
	t.Parallel()
	fingerprint := fingerprintOf(t, `{"plugin":["a","b"]}`)

	require.Len(t, fingerprint, 2, "the root and the array, not its elements")
}

func splitTestPath(path string) []string {
	return strings.Split(path, ".")
}

func TestEffectFingerprintMarksAnUncomparedProviderEndpoint(t *testing.T) {
	t.Parallel()
	fingerprint := fingerprintOf(t,
		`{"provider":{"url":"https://g.example","p":{"url":"https://a.example","name":"x","options":`+
			`{"endpoint":"https://b.example","baseURL":"https://c.example","note":"https://not-endpoint.example"},`+
			`"models":{"url":"https://h.example"}}},`+
			`"providers":{"q":{"url":"https://d.example","settings":{"base_url":"https://e.example"}}},`+
			`"other":{"url":"https://f.example","p":{"url":"https://i.example"}}}`)

	marked := map[string]bool{}
	for _, path := range []string{
		"provider.url", "provider.p.url", "provider.p.name", "provider.p.options.endpoint",
		"provider.p.options.baseURL", "provider.p.options.note", "provider.p.models.url",
		"providers.q.url", "providers.q.settings.base_url", "other.url", "other.p.url",
	} {
		marked[path] = fingerprint[pathDigest(splitTestPath(path))].Endpoint
	}

	require.Equal(t, map[string]bool{
		"provider.url":                  false,
		"provider.p.url":                true,
		"provider.p.name":               false,
		"provider.p.options.endpoint":   true,
		"provider.p.options.baseURL":    false,
		"provider.p.options.note":       false,
		"provider.p.models.url":         false,
		"providers.q.url":               true,
		"providers.q.settings.base_url": true,
		"other.url":                     false,
		"other.p.url":                   false,
	}, marked)
}

func TestEffectFingerprintFindsARemovedProviderEndpoint(t *testing.T) {
	t.Parallel()
	baseline := fingerprintOf(t, `{"provider":{"p":{"url":"https://a.example"}},"share":"manual"}`)

	require.False(t, baseline.MissingEndpoint(
		parsedEffect(t, `{"provider":{"p":{"url":"https://a.example"}},"share":"manual"}`)))
	require.True(t, baseline.MissingEndpoint(parsedEffect(t, `{"provider":{"p":{}},"share":"manual"}`)))
	require.False(t, baseline.MissingEndpoint(
		parsedEffect(t, `{"provider":{"p":{"url":"https://a.example"}}}`)),
		"a non-endpoint removal is not an endpoint removal")
	require.True(t, baseline.MissingEndpoint(nil))
}

func TestEffectFingerprintMarksThePathsThePolicyCompares(t *testing.T) {
	t.Parallel()
	fingerprint := fingerprintOf(
		t,
		`{"share":"manual","model":"x/y","permission":{"bash":"ask"},"provider":{"x":{"options":{"baseURL":"https://a.example"}}}}`,
	)

	fixed := map[string]bool{}
	for _, path := range []string{
		"share", "model", "permission", "permission.bash", "provider", "provider.x",
		"provider.x.options", "provider.x.options.baseURL",
	} {
		fixed[path] = fingerprint[pathDigest(splitTestPath(path))].Fixed
	}

	require.Equal(t, map[string]bool{
		"share": false, "model": false, "permission": true, "permission.bash": true, "provider": false,
		"provider.x": false, "provider.x.options": false, "provider.x.options.baseURL": true,
	}, fixed)
	require.False(t, fingerprint[pathDigest(nil)].Fixed, "the root is never compared whole")
	require.False(t, fingerprint.lacksFixed(map[string]bool{
		pathDigest([]string{"share"}): true, pathDigest([]string{"permission"}): true,
		pathDigest([]string{"permission", "bash"}):                  true,
		pathDigest([]string{"provider", "x", "options", "baseURL"}): true,
	}))
	require.False(t, fingerprint.lacksFixed(map[string]bool{
		pathDigest([]string{"permission"}):                          true,
		pathDigest([]string{"permission", "bash"}):                  true,
		pathDigest([]string{"provider", "x", "options", "baseURL"}): true,
	}), "share is not fixed")
}

// TestFingerprintReportsANodeItCannotEncode pins the error path for a tree no
// parser produces: a string that is not valid UTF-8.
func TestFingerprintReportsANodeItCannotEncode(t *testing.T) {
	t.Parallel()
	invalid := &configdecode.TransferValue{Kind: configdecode.TransferString, Scalar: "\xff"}
	root := &configdecode.TransferValue{
		Kind: configdecode.TransferObject, Members: []configdecode.TransferMember{{Key: "a", Value: invalid}},
	}

	policy, ok := PolicyFor("opencode2")
	require.True(t, ok)
	_, err := FingerprintEffect(policy, &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: root})
	require.ErrorContains(t, err, "fingerprint a config node")
	require.Error(t, errors.Unwrap(err), "the encoding error stays inspectable")
	_, err = FingerprintEffect(policy, &configdecode.TransferDocument{Format: configdecode.FormatJSON, Root: invalid})
	require.ErrorContains(t, err, "fingerprint a config node")
	comparison, err := EffectFingerprint{
		pathDigest([]string{"a"}): {Value: "", Fixed: false},
	}.Compare(
		[]string{"a"},
		invalid,
	)
	require.Error(t, err)
	require.Equal(t, NodeChanged, comparison)
}

func TestFingerprintOfADocumentWithoutARootHoldsNothing(t *testing.T) {
	t.Parallel()
	policy, ok := PolicyFor("opencode2")
	require.True(t, ok)

	fingerprint, err := FingerprintEffect(policy, &configdecode.TransferDocument{Format: configdecode.FormatJSON})

	require.NoError(t, err)
	require.NotNil(t, fingerprint, "a nil fingerprint would record as no baseline")
	require.Empty(t, fingerprint)
}

func TestPathDigestSpellsTheRootOnce(t *testing.T) {
	t.Parallel()
	require.Equal(t, pathDigest([]string{}), pathDigest(nil))
}

func TestHeldPathsListsEveryNodeAPatternCoversAndNothingElse(t *testing.T) {
	t.Parallel()
	document := parsedEffect(t, `{"compaction":{"auto":true,"buffer":"1%"},"share":"manual"}`)

	subtree := HeldPaths(document, patterns(t, "compaction.**"))
	exact := HeldPaths(document, patterns(t, "share"))

	require.Len(t, subtree, 3, "the object and each leaf below it")
	require.Len(t, exact, 1)
	require.True(t, slices.IsSorted(subtree))
	require.Empty(t, HeldPaths(document, nil))
	require.Empty(t, HeldPaths(nil, patterns(t, "share")))
	require.Empty(t, HeldPaths(document, patterns(t, "theme")))
	require.Empty(t, HeldPaths(document, patterns(t, "compaction")), "an exact pattern covers no object")
	require.Empty(t, HeldPaths(parsedEffect(t, `{"plugin":["a"]}`), patterns(t, "plugin")), "nor a list")
	require.Len(t, HeldPaths(parsedEffect(t, `{"plugin":["a"]}`), patterns(t, "plugin.**")), 1)
}

func TestLacksHeldNamesAMissingDigest(t *testing.T) {
	t.Parallel()
	require.True(t, lacksHeld([]string{"a", "b"}, map[string]bool{"a": true}))
	require.False(t, lacksHeld([]string{"a"}, map[string]bool{"a": true, "b": true}))
	require.False(t, lacksHeld(nil, nil))
}

func TestFingerprintRecordsTheElementsOfAListThePolicyComparesByElement(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	document := parsedEffect(t,
		`{"model":"opus","permissions":{"allow":["b","a","b"],"ask":[],"deny":["x"],"additionalDirectories":["/y"]}}`)

	fingerprint, err := FingerprintEffect(policy, document)
	require.NoError(t, err)

	allow := fingerprint[pathDigest([]string{"permissions", "allow"})]
	require.Len(t, allow.Elements, 2, "distinct elements, sorted")
	require.True(t, slices.IsSorted(allow.Elements))
	require.False(t, allow.Fixed, "an allow list may lose rules")
	deny := fingerprint[pathDigest([]string{"permissions", "deny"})]
	require.Len(t, deny.Elements, 1)
	require.True(t, deny.Fixed, "a deny list may not lose rules")
	require.Empty(t, fingerprint[pathDigest([]string{"permissions", "ask"})].Elements)
	require.True(t, fingerprint.Holds([]string{"permissions", "ask"}))
	require.Empty(t, fingerprint[pathDigest([]string{"permissions", "additionalDirectories"})].Elements)
	require.Empty(t, fingerprint[pathDigest([]string{"model"})].Elements)
	require.Empty(t, fingerprint[pathDigest(nil)].Elements)
}

func TestFingerprintsAreEqualOnlyWhenTheyRecordTheSameNodes(t *testing.T) {
	t.Parallel()
	policy, ok := WriteBackPolicyFor("claude-code")
	require.True(t, ok)
	claudeFingerprint := func(content string) EffectFingerprint {
		fingerprint, err := FingerprintEffect(policy, parsedEffect(t, content))
		require.NoError(t, err)
		return fingerprint
	}
	base := claudeFingerprint(`{"permissions":{"allow":["a"]}}`)

	require.True(t, base.Equal(claudeFingerprint(`{"permissions":{"allow":["a"]}}`)))
	require.False(t, base.Equal(claudeFingerprint(`{"permissions":{"allow":["b"]}}`)))
	require.False(
		t,
		claudeFingerprint(`{"model":"a"}`).Equal(claudeFingerprint(`{"model":"b"}`)),
		"a value alone differs",
	)
	require.False(t, base.Equal(claudeFingerprint(`{"permissions":{"allow":["a"]},"model":"x"}`)))

	tampered := claudeFingerprint(`{"permissions":{"allow":["a"]}}`)
	key := pathDigest([]string{"permissions", "allow"})
	entry := tampered[key]
	entry.Elements = nil
	tampered[key] = entry
	require.False(t, base.Equal(tampered), "the recorded elements count")
	entry = base[key]
	entry.Fixed = true
	tampered = claudeFingerprint(`{"permissions":{"allow":["a"]}}`)
	tampered[key] = entry
	require.False(t, base.Equal(tampered), "the fixed mark counts")

	withEndpoint := fingerprintOf(t, `{"provider":{"p":{"url":"https://a.example"}}}`)
	key = pathDigest([]string{"provider", "p", "url"})
	entry = withEndpoint[key]
	entry.Endpoint = false
	tampered = fingerprintOf(t, `{"provider":{"p":{"url":"https://a.example"}}}`)
	tampered[key] = entry
	require.False(t, withEndpoint.Equal(tampered), "the endpoint mark counts")
}

// A sidecar is compared with a fingerprint of the provisioned config, so one
// recorded by an earlier release has to come out byte for byte.
func TestFingerprintOfARecordedSidecarIsUnchanged(t *testing.T) {
	t.Parallel()
	for name, recorded := range map[string]struct{ config, sidecar string }{
		"opencode2": {
			config:  `{"model":"p/m","share":"manual","provider":{"p":{"options":{"baseURL":"https://h.test/v1","headers":{"a":"b"}}}}}`,
			sidecar: `{"4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945":{"value":"d6b0575f4dc8f8c4005ed7b1ea69576c14c04de4a9b7098c2891b18818ff6642"},"5a07dabde138857140f9ba744697c7b83502b7dae09318379c6054d80ba5c4ee":{"value":"773dc30a35f94149ef4b515d579d980c6f8b059eccf0f5a86c339bd2daa5f818"},"80c05cedd3431d184612a6c4a808841b9f28b7b8ac2ebd2e117b543f9b889d85":{"value":"1b118bd9666df519365d2501a0f007f5de3b399786b964df8848480887d7599f"},"8678caee92d817891a87294e084e651c76065c09975a44fdbbd76a4aceb75ee5":{"value":"077510db888a157077140bdc5a9b675da2e96d746b6d1e02b0f834998e10b180"},"a4226181b332f1e7cbc54d4dda0cf4e3b97144f956dae03d821293807132132d":{"value":"c12574554cc882dee163b2e08766c68eedf1b85123eb93a6806f6030b2c0bbe4"},"c245567cf1543faf6e731158a5b037020df179415e1ee41b736ec03b4c44eed1":{"value":"a140bd6d8685541c9e3ef8156c9904ad00cd6cc46593af2b4dca19f2744702ec"},"c513e945ff45081e31577275818b24914009c838d41c25066c03cad1ecb5d32a":{"value":"115978ee19a00244ccfccc6a9a4a773bc40d10e2c77ff76ec5032b77be5bf1ad"},"dc2385f1b4cb432601a5523e692f17c3f2909eba741a7e0646ef426062e56c44":{"value":"113d530f401320c41e14fb130a885a910d9d0d6bb468f164f4304e93db033c9c"},"f7a86c80a89a301189713b0072b11d71a9a51bee0fceeb13c60b3e237e7b4fd0":{"value":"baef9e89ab58135f6c6192b05d213bce29dad5bb8418a276a8e70715caef3391","fixed":true}}`,
		},
		"claude-code": {
			config:  `{"model":"opus","apiKeyHelper":"h","env":{"ANTHROPIC_CUSTOM_HEADERS":"a: b"},"permissions":{"allow":["Read"]}}`,
			sidecar: `{"0a6b0912329122a81f41ab90c8cc7dcd9b4cc9bf575fd6e781b5362eb45f76e5":{"value":"7746e8c1ef754eaa6b133a4c8fbaf3032b16e5a42d87a7cb6d16cf63095e5d98"},"4f53cda18c2baa0c0354bb5f9a3ecbe5ed12ab4d8e11ba873c2f11161202b945":{"value":"e2a1db1dfecd0a542627f371c7e0d89106372ec44b43df35a2ab7d112d3eb061"},"4f6bb775278e61c5433bc963c7676c7fc6bc93ed1b1ea938801f4c27fdbcbd60":{"value":"ee9a91cb5975559c117085529e743ed5483e32f9ed16a70896f3dc3aef0cc7ba"},"524dda164ba9da4464c896a0f513789d8826cd3cb760636c54e63eba9e9a4017":{"value":"2918caffa5d79acdbd5d2b4ed3f1ad34a9f119e721698eebe8d43232e4eb4360","elements":["0b64e65c7450e969c577e8dcc59473dfe2997265a11d1a1dcfa868817ec2842a"]},"a4226181b332f1e7cbc54d4dda0cf4e3b97144f956dae03d821293807132132d":{"value":"349aa87312bd62b9dd5dbd3d294ae6bf14f1dbea57062c72f3234ade0aa08136"},"d65a33c9c37138ca360aee47ff59e1b2947aa0d92fea176e01554b99d742d93d":{"value":"cee0ebda283d6289d23003201d46ecde63bb98b3914b38f1948d7fc3b2af2e17"},"e9bc673e4762a8b2c1c795c04b0455669f3d0efb5315f25cd11626739040c8f3":{"value":"07b88e6344484722ba3f4947a2ee0bc6f5c6585d704b41686f9cddfe0862e84d"}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			policy, ok := PolicyFor(name)
			require.True(t, ok)
			var replayed EffectFingerprint
			require.NoError(t, json.Unmarshal([]byte(recorded.sidecar), &replayed))

			fingerprint, err := FingerprintEffect(policy, parsedEffect(t, recorded.config))
			require.NoError(t, err)
			encoded, err := json.Marshal(fingerprint)
			require.NoError(t, err)

			require.Equal(t, recorded.sidecar, string(encoded))
			require.True(t, replayed.Equal(fingerprint))
		})
	}
}
