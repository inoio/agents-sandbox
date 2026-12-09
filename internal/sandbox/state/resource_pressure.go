package state

import "time"

// ResourcePressureState is the per-project marker for a detected VM
// resource-limit hit. OOMSeenAt fingerprints the newest observed hit (the OOM
// victim's log timestamp, or the time a headroom trip was first seen);
// OfferedAt is set only when the user actually answers a raise offer, so a hit
// recorded by a non-interactive run survives to the next interactive launch.
type ResourcePressureState struct {
	Kind     string `yaml:"kind,omitempty"`
	Evidence string `yaml:"evidence,omitempty"`
	Victim   string `yaml:"victim,omitempty"`
	// OOMSeenAt is the timestamp of the newest observed hit.
	OOMSeenAt time.Time `yaml:"oom_seen_at,omitempty"`
	// OfferedAt is zero until the user answers an offer for this hit.
	OfferedAt time.Time `yaml:"offered_at,omitempty"`
}
