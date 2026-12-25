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
		"share": true, "model": false, "permission": true, "permission.bash": true, "provider": false,
		"provider.x": false, "provider.x.options": false, "provider.x.options.baseURL": true,
	}, fixed)
	require.False(t, fingerprint[pathDigest(nil)].Fixed, "the root is never compared whole")
	require.False(t, fingerprint.lacksFixed(map[string]bool{
		pathDigest([]string{"share"}): true, pathDigest([]string{"permission"}): true,
		pathDigest([]string{"permission", "bash"}):                  true,
		pathDigest([]string{"provider", "x", "options", "baseURL"}): true,
	}))
	require.True(t, fingerprint.lacksFixed(map[string]bool{pathDigest([]string{"share"}): true}))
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
}
