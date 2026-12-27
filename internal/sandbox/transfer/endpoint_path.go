package transfer

import (
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/inoio/agents-sandbox/internal/sandbox/secretshape"
)

// hexIdentifier is a segment that reads as a hex token or a UUID.
var hexIdentifier = regexp.MustCompile(`^[0-9a-fA-F-]{16,}$`)

// mayHoldToken reports whether a URL path or a model id may carry a token.
func mayHoldToken(value string) bool {
	return secretshape.LooksLikeSecretValue(value) || holdsOpaqueRun(value) ||
		slices.ContainsFunc(strings.Split(value, "/"), hexIdentifier.MatchString)
}

// withoutPath returns rawURL without its path, or "", which no endpoint check
// admits, when it does not parse, has a query or fragment, or has a path that
// carriesToken.
func withoutPath(rawURL string, carriesToken func(urlPath string) bool) string {
	endpoint, err := url.Parse(rawURL)
	// A "#" without a fragment is lost when the URL is written again.
	if err != nil || strings.ContainsAny(rawURL, "?#") || carriesToken(endpoint.Path) {
		return ""
	}
	endpoint.Path, endpoint.RawPath = "", ""
	return endpoint.String()
}
