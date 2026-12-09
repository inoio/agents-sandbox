package main

import (
	"testing"
)

// TestVolumeOpsRejectRemovedRebuildFlag pins that the restored deprecated
// --rebuild no-op is gone from the three volume ops, so the flag is a clean
// unknown rather than a silently accepted no-op.
func TestVolumeOpsRejectRemovedRebuildFlag(t *testing.T) {
	cmd, _ := setupCommandFixtures(t)
	for _, name := range []string{cmdMigrate, cmdReset, cmdEdit} {
		sub, _, err := cmd.Find([]string{cmdVolume, name})
		if err != nil {
			t.Fatalf("find volume %s: %v", name, err)
		}
		if flag := sub.Flags().Lookup(flagRebuild); flag != nil {
			t.Errorf("volume %s must not register --rebuild after its removal", name)
		}
	}
}
