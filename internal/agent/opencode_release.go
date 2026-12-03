package agent

import (
	"context"
	"fmt"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// opencodeGitHubReleasesURL lists opencode's GitHub releases newest-first.
// releases/latest is not usable: the repository now publishes opencode 2.x as
// its latest release, while the v1 profile must keep installing a 1.x release
// (the v1 installer refuses 2.x).
var opencodeGitHubReleasesURL = "https://api.github.com/repos/anomalyco/opencode/releases?per_page=100"

// opencodeV1Major is the major version the v1 profile installs.
const opencodeV1Major = 1

// opencodeReleasePages bounds how many releases pages are scanned for a 1.x
// release. The newest 1.x release normally sits on the first page; the bound
// keeps a repository that stops publishing 1.x from being paged indefinitely.
const opencodeReleasePages = 10

type opencodeRelease struct {
	TagName    string `json:"tag_name"`
	Prerelease bool   `json:"prerelease"`
	Draft      bool   `json:"draft"`
}

// latestOpenCodeVersion returns the newest stable opencode 1.x release string
// (leading "v" stripped) by scanning GitHub's releases newest-first. opencode
// publishes 2.x releases to the same repository, so selecting the latest
// release overall would hand the v1 profile a version its installer refuses.
func latestOpenCodeVersion(ctx context.Context) (string, error) {
	for page := 1; page <= opencodeReleasePages; page++ {
		url := opencodeReleasesPageURL(opencodeGitHubReleasesURL, page)
		var releases []opencodeRelease
		if err := fetchReleaseJSON(ctx, url, "opencode", &releases); err != nil {
			return "", err
		}
		if len(releases) == 0 {
			break
		}
		for _, release := range releases {
			if release.Draft || release.Prerelease {
				continue
			}
			version, found := strings.CutPrefix(release.TagName, "v")
			if !found || !isOpenCodeV1Version(version) {
				continue
			}
			return version, nil
		}
	}
	return "", fmt.Errorf("latest opencode release: no stable %d.x release", opencodeV1Major)
}

// isOpenCodeV1Version reports whether version is a stable opencode 1.x release.
func isOpenCodeV1Version(version string) bool {
	parsed, err := semver.NewVersion(strings.TrimPrefix(version, "v"))
	return err == nil && parsed.Major() == opencodeV1Major && parsed.Prerelease() == ""
}

// opencodeReleasesPageURL adds the page parameter to base, which may or may not
// already carry a query.
func opencodeReleasesPageURL(base string, page int) string {
	separator := "?"
	if strings.Contains(base, "?") {
		separator = "&"
	}
	return fmt.Sprintf("%s%spage=%d", base, separator, page)
}

// newerOpenCodeThan reports whether a is a strictly newer semantic version than b,
// ignoring a leading "v" on either string.
func newerOpenCodeThan(a, b string) (bool, error) {
	return newerVersionThan(a, b)
}
