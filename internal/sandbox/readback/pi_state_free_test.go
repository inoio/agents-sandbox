package readback

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/require"
)

// mergedPiSettings is the settings.json the launcher merges pi's config from
// before a session: a generic default of the shared scope, the settings the
// per-slug import copied, a project snippet's tweak, and a sibling snippet's.
// The per-slug managed copy holds only the imported settings, so the file pi
// starts with matches no single outside copy and can only be judged against
// itself, before and after the session.
const mergedPiSettings = `{
  "tuiMode": "fullscreen",
  "theme": "solarized",
  "defaultProvider": "openrouter",
  "defaultModel": "xai/grok-4",
  "hideThinkingBlock": false,
  "quietStartup": false,
  "images": {"blockImages": true},
  "outputPad": 1
}`

// piSettingsReindentedWithState is pi's save of mergedPiSettings in a session
// that changed no setting (pi 1.12.0): the whole file re-indented, and the keys
// pi records about its own use appended — setLastChangelogVersion on the fresh
// interactive start, setRadiusIntroShown at the intro, setExtensionChangelogVersion
// beside a package extension's changelog, getOrCreateDeviceId, and the
// trackingId its analytics opt-in generates.
const piSettingsReindentedWithState = `{
  "tuiMode": "fullscreen",
  "theme": "solarized",
  "defaultProvider": "openrouter",
  "defaultModel": "xai/grok-4",
  "hideThinkingBlock": false,
  "quietStartup": false,
  "images": { "blockImages": true },
  "outputPad": 1,
  "lastChangelogVersion": "1.12.0",
  "radiusIntroShown": true,
  "extensionChangelogVersions": {"codemode": "1.12.0"},
  "deviceId": "0d9c1d33-9d68-4758-927c-5c047874b8a4",
  "trackingId": "a4890e4f-2f37-4f6a-9dd0-241b8a3f47bb"
}`

// piSettingsReordered is mergedPiSettings with its member order rewritten, the
// shape a settings writer that does not keep the loaded order produces. Since
// pi reads its settings by name, the order of its own rewrite is no change.
const piSettingsReordered = `{
  "outputPad": 1,
  "quietStartup": false,
  "images": {"blockImages": true},
  "hideThinkingBlock": false,
  "defaultModel": "xai/grok-4",
  "defaultProvider": "openrouter",
  "theme": "solarized",
  "tuiMode": "fullscreen"
}`

// piSettingsWithAChangedModel is pi's save of a session that changed one
// setting: the defaultModel a project snippet held changed to another value, a
// state-free difference the digest must see, beside pi's own state.
const piSettingsWithAChangedModel = `{
  "tuiMode": "fullscreen",
  "theme": "solarized",
  "defaultProvider": "openrouter",
  "defaultModel": "xai/quasar-alpha",
  "hideThinkingBlock": false,
  "quietStartup": false,
  "images": { "blockImages": true },
  "outputPad": 1,
  "lastChangelogVersion": "1.12.0",
  "radiusIntroShown": true,
  "deviceId": "0d9c1d33-9d68-4758-927c-5c047874b8a4"
}`

// plainDigestOf hashes content the way a manifest entry hashes it plain.
func plainDigestOf(content []byte) string {
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// TestPiSettingsStateKeys pins the key set the state-free digest drops: what
// pi records in its settings about its own use, verified against the published
// pi 1.12.0 SettingsManager, plus the schema link pi rewrites, which no setting
// reads.
func TestPiSettingsStateKeys(t *testing.T) {
	require.Equal(t, []string{
		"$schema", "deviceId", "extensionChangelogVersions", "lastChangelogVersion", "radiusIntroShown", "trackingId",
	}, PiSettingsStateKeys)
}

// TestPiStateFreeHash pins the digest the read-back takes for pi's settings at
// both points of a session: pi's own state, its re-indentation, and the member
// order of its rewrite all digest like the file they rewrote, a changed setting
// does not, an unreadable rewrite keeps the plain digest, and every file
// hashed outside pi's settings hashes plain.
func TestPiStateFreeHash(t *testing.T) {
	t.Run("pi's state-only rewrite digests like the file it rewrote", func(t *testing.T) {
		require.Equal(
			t,
			piStateFreeHash(piSettingsKey, []byte(mergedPiSettings)),
			piStateFreeHash(piSettingsKey, []byte(piSettingsReindentedWithState)),
		)
	})
	t.Run("pi's reordered rewrite digests like the file it rewrote", func(t *testing.T) {
		require.Equal(
			t,
			piStateFreeHash(piSettingsKey, []byte(mergedPiSettings)),
			piStateFreeHash(piSettingsKey, []byte(piSettingsReordered)),
		)
	})
	t.Run("a setting the session changed digests differently", func(t *testing.T) {
		require.NotEqual(
			t,
			piStateFreeHash(piSettingsKey, []byte(mergedPiSettings)),
			piStateFreeHash(piSettingsKey, []byte(piSettingsWithAChangedModel)),
		)
	})
	t.Run("an unparsable rewrite hashes plain", func(t *testing.T) {
		require.Equal(t, plainDigestOf([]byte("{")), piStateFreeHash(piSettingsKey, []byte("{")))
	})
	t.Run("a value the canonical encoding refuses hashes plain", func(t *testing.T) {
		// A JSON5 NaN or Infinity parses, and pi's own save never re-encodes
		// either, so its digest is the plain content digest both ways.
		require.Equal(
			t,
			plainDigestOf([]byte(`{"tuiMode":NaN}`)),
			piStateFreeHash(piSettingsKey, []byte(`{"tuiMode":NaN}`)),
		)
	})
	t.Run("every other key hashes plain", func(t *testing.T) {
		models := []byte(`{"providers":{"stub":{"baseUrl":"https://stub.example/v1"}}}`)
		require.Equal(t, plainDigestOf(models), piStateFreeHash(".pi/agent/models.json", models))
	})
}
