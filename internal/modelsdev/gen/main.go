// Command gen regenerates the pinned models.dev catalogue the transfer
// policies read (internal/modelsdev/data/catalogue.json). It is a maintainer
// tool: the launcher embeds the file it writes and never fetches the feed.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"time"
)

const (
	defaultSourceURL = "https://models.dev/api.json"
	defaultOutPath   = "internal/modelsdev/data/catalogue.json"
	fetchTimeout     = 2 * time.Minute
	catalogueMode    = 0o644
)

func main() {
	sourceURL := flag.String("source", defaultSourceURL, "models.dev api.json URL to read")
	outPath := flag.String("out", defaultOutPath, "path to write the extracted catalogue to")
	flag.Parse()

	if err := regenerate(*sourceURL, *outPath); err != nil {
		fmt.Fprintln(os.Stderr, "modelsdev-catalogue:", err)
		os.Exit(1)
	}
}

func regenerate(sourceURL, outPath string) error {
	if err := validateSource(sourceURL); err != nil {
		return err
	}
	raw, err := fetch(sourceURL)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(raw)
	catalogue, err := Extract(raw, sourceURL, time.Now().UTC(), hex.EncodeToString(digest[:]))
	if err != nil {
		return err
	}
	// The catalogue is a committed, reviewed file; 0600 would make it
	// unreadable to another checkout, so the mode is the checked-in one.
	if err := os.WriteFile(
		outPath,
		catalogue,
		catalogueMode,
	); err != nil {
		return fmt.Errorf("write catalogue: %w", err)
	}
	fmt.Fprintf(
		os.Stdout,
		"wrote %s (%d bytes) from %s\n",
		outPath,
		len(catalogue),
		sourceURL,
	)
	return nil
}

// validateSource checks the `-source` value before it is fetched: the feed is
// read over https, and http only from this machine (localhost or a loopback
// IP), so a local mirror can serve a test run without a plaintext remote
// fetch. The errors name the flag and the scheme, never the URL's host:port.
func validateSource(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Host == "" {
		return fmt.Errorf("-source must be an https URL, or http on a loopback host")
	}
	switch parsed.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopbackHost(parsed.Hostname()) {
			return nil
		}
		return fmt.Errorf("-source may use http only on a loopback host; use https")
	default:
		return fmt.Errorf("-source must use https, not %q", parsed.Scheme)
	}
}

func fetch(sourceURL string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build request for %s: %w", sourceURL, err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("fetch %s: %w", sourceURL, err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch %s: unexpected status %s", sourceURL, response.Status)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", sourceURL, err)
	}
	return body, nil
}
