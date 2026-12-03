package state

import "time"

// DiskPressureState is the per-project marker for one disk limit's detected
// hit, keyed by kind in HomeState.DiskPressure. It keeps the probed size and
// free space so the next launch can offer the raise without probing again.
// OfferedAt is set only when the user answers an offer for this hit.
type DiskPressureState struct {
	// SeenAt is when the hit was first observed.
	SeenAt time.Time `yaml:"seen_at,omitempty"`
	// SizeKiB and AvailKiB are the mount's size and free space at the hit.
	SizeKiB  uint64 `yaml:"size_kib,omitempty"`
	AvailKiB uint64 `yaml:"avail_kib,omitempty"`
	// OfferedAt is zero until the user answers an offer for this hit.
	OfferedAt time.Time `yaml:"offered_at,omitempty"`
}
