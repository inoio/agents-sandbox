package agent

import (
	"context"
	"strings"
)

// opencode2UpdateAPIURL is the opencode update API's "latest" channel for the
// CLI, the same endpoint the v2 installer (`https://opencode.ai/v2/install`)
// queries when it resolves an unpinned version. Resolving through it honors the
// update API's channel/active gating instead of reading an npm dist-tag, and it
// returns the canonical release the installer would fetch (currently
// @opencode/cli 2.x).
var opencode2UpdateAPIURL = "https://opencode.ai/update/api/latest/cli/npm"

// latestOpenCode2Version returns the newest opencode 2 release string by
// querying the update API's "latest" channel.
func latestOpenCode2Version(ctx context.Context) (string, error) {
	return latestVersionFromJSON(ctx, opencode2UpdateAPIURL, "opencode2")
}

// opencode2BetaPrefix is the version shape of the opencode 2 beta snapshots
// published during v2's pre-GA period: 0.0.0-beta-<build>.
const opencode2BetaPrefix = "0.0.0-beta-"

// isOpenCode2PreGABeta reports whether version is a pre-GA 0.0.0-beta-<build>
// snapshot. Resolution no longer yields this shape, but a cached latest or a
// project's recorded version can still be one.
func isOpenCode2PreGABeta(version string) bool {
	return strings.HasPrefix(strings.TrimPrefix(version, "v"), opencode2BetaPrefix)
}
