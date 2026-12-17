// Command gen refreshes the pinned models.dev catalogue: it fetches the
// upstream document over HTTPS, records its SHA-256 and fetch time, and writes
// the policy extract. Run it through `make modelsdev-catalogue`.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/inoio/agents-sandbox/internal/modelsdev"
)

// maxUpstreamBytes bounds the fetched document.
//
// gomutants:disable-next-line INTEGER_DECREMENT,INTEGER_INCREMENT reason="a test cannot serve a document near the bound, and the real one is a fraction of it"
const maxUpstreamBytes = 64 << 20

// exit ends the process. It is a seam so a test can run main.
var exit = os.Exit

func main() {
	exit(run(os.Args[1:], http.DefaultClient, os.Stderr))
}

// run parses args, refreshes the catalogue with client, and returns the exit
// code; a failure is reported on stderr.
func run(args []string, client *http.Client, stderr io.Writer) int {
	flags := flag.NewFlagSet("gen", flag.ContinueOnError)
	flags.SetOutput(stderr)
	source := flags.String("source", "https://models.dev/api.json", "the models.dev document URL (https)")
	out := flags.String("out", "internal/modelsdev/data/catalogue.json", "the catalogue file to write")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if err := refresh(client, *source, *out); err != nil {
		_, _ = fmt.Fprintln(stderr, "modelsdev:", err)
		return 1
	}
	return 0
}

// refresh fetches source with client and writes the catalogue extract to out.
func refresh(client *http.Client, source, out string) error {
	if !strings.HasPrefix(source, "https://") {
		return fmt.Errorf("source %q is not https", source)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return fmt.Errorf("request %s: %w", source, err)
	}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("fetch %s: %w", source, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("fetch %s: %s", source, response.Status)
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxUpstreamBytes))
	if err != nil {
		return fmt.Errorf("read %s: %w", source, err)
	}
	digest := sha256.Sum256(raw)
	catalogue, err := Extract(raw, source, time.Now().UTC(), hex.EncodeToString(digest[:]))
	if err != nil {
		return err
	}
	if _, err := modelsdev.Parse(catalogue); err != nil {
		return fmt.Errorf("refuse to replace the pin: %w", err)
	}
	//nolint:gosec // G306: the catalogue is a checked-in, world-readable source file
	return os.WriteFile(out, catalogue, 0o644)
}
