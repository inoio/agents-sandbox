package readback

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/inoio/agents-sandbox/internal/configdecode"
)

// piSettingsKey is pi's settings file in the home read-back, the file pi
// rewrites in every session with its own state beside the settings.
const piSettingsKey = ".pi/agent/settings.json"

// PiSettingsStateKeys are the top-level settings.json keys pi records about its
// own use, verified against the published pi 1.12.0 SettingsManager — the
// changelog and extension changelog versions, the radius intro marker,
// deviceId, and trackingId — plus the schema link pi rewrites, which no setting
// reads. The transfer's pi walk drops the same keys, so the state-free digest
// and the seed hold one idea of pi's bookkeeping.
var PiSettingsStateKeys = []string{
	"$schema", "deviceId", "extensionChangelogVersions", "lastChangelogVersion", "radiusIntroShown", "trackingId",
}

// piStateFreeHash hashes content for the manifest digest of key. For pi's
// settings it hashes the state-free canonical encoding: the keys pi records
// about itself are dropped and the rest re-encoded with sorted names, so pi's
// state-only rewrites — with whatever formatting and order its save brings —
// digest like the file they rewrote. Content it cannot parse hashes plain, so
// an unreadable rewrite stays a change.
func piStateFreeHash(key string, content []byte) string {
	if key == piSettingsKey {
		if stateFree, ok := piSettingsWithoutOwnState(content); ok {
			content = stateFree
		}
	}
	digest := sha256.Sum256(content)
	return hex.EncodeToString(digest[:])
}

// piSettingsWithoutOwnState returns pi's settings re-encoded without its own
// state keys: parsed, the state dropped, and the members serialized sorted, so
// the order a save's writer chose is not part of the digest. ok is false for
// content the settings parser cannot read, for which the caller keeps the plain
// digest.
func piSettingsWithoutOwnState(content []byte) ([]byte, bool) {
	values, err := configdecode.Decode(configdecode.FormatJSON, bytes.TrimPrefix(content, []byte("\ufeff")))
	if err != nil {
		return nil, false
	}
	for _, key := range PiSettingsStateKeys {
		delete(values, key)
	}
	canonical, err := json.Marshal(values)
	if err != nil {
		return nil, false
	}
	return canonical, true
}
