package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	mocks "github.com/inoio/agents-sandbox/internal/testutil/mocks"
)

func TestMain(m *testing.M) {
	mocks.InitFailFastMocks(m)
}

func TestRefreshWritesTheExtractOfTheFetchedDocument(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(upstreamFixture))
	}))
	t.Cleanup(server.Close)
	out := filepath.Join(t.TempDir(), "catalogue.json")

	require.NoError(t, refresh(server.Client(), server.URL+"/api.json", out))

	var written extractedCatalogue
	data, err := os.ReadFile(out)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &written))
	digest := sha256.Sum256([]byte(upstreamFixture))
	require.Equal(t, hex.EncodeToString(digest[:]), written.SourceSHA256)
	require.Equal(t, server.URL+"/api.json", written.Source)
	require.Contains(t, written.Providers, "example")
	info, err := os.Stat(out)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o644)&^currentUmask(t), info.Mode().Perm())
}

// currentUmask reads the process umask from a probe file.
func currentUmask(t *testing.T) os.FileMode {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe")
	require.NoError(t, os.WriteFile(probe, nil, 0o777))
	info, err := os.Stat(probe)
	require.NoError(t, err)
	return 0o777 &^ info.Mode().Perm()
}

func TestRefreshRefusesAnUnusableSource(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/missing" {
			http.NotFound(writer, request)
			return
		}
		_, _ = writer.Write([]byte(`{"truncated":`))
	}))
	t.Cleanup(server.Close)
	out := filepath.Join(t.TempDir(), "catalogue.json")

	require.ErrorContains(t, refresh(server.Client(), "http://models.dev/api.json", out), "is not https")
	require.ErrorContains(t, refresh(server.Client(), server.URL+"/missing", out), "404")
	require.ErrorContains(t, refresh(server.Client(), server.URL+"/broken", out), "decode the models.dev document")
	var urlErr *url.Error
	err := refresh(server.Client(), "https://\x7f", out)
	require.ErrorContains(t, err, "request")
	require.ErrorAs(t, err, &urlErr)
	err = refresh(http.DefaultClient, server.URL+"/x", out)
	require.ErrorContains(t, err, "fetch")
	require.ErrorAs(t, err, &urlErr)
	require.NoFileExists(t, out)
}

func TestRefreshRefusesATruncatedBody(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Content-Length", "100")
		_, _ = writer.Write([]byte(`{"a":`))
	}))
	t.Cleanup(server.Close)

	err := refresh(server.Client(), server.URL+"/api.json", filepath.Join(t.TempDir(), "catalogue.json"))

	require.ErrorContains(t, err, "read ")
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
}

func TestRunReportsAFailedRefreshAndAMalformedFlag(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer

	require.Equal(t, 1, run([]string{"-source", "http://models.dev/api.json"}, http.DefaultClient, &stderr))
	require.Contains(t, stderr.String(), "modelsdev: source")
	require.Equal(t, 2, run([]string{"-no-such-flag"}, http.DefaultClient, &stderr))
	require.Contains(t, stderr.String(), "flag provided but not defined: -no-such-flag")
}

func TestRunWritesTheCatalogueAndMainExitsWithItsCode(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(upstreamFixture))
	}))
	t.Cleanup(server.Close)
	out := filepath.Join(t.TempDir(), "catalogue.json")
	var stderr bytes.Buffer

	require.Equal(t, 0, run([]string{"-source", server.URL + "/api.json", "-out", out}, server.Client(), &stderr))
	require.FileExists(t, out)

	restoreExit, restoreArgs, restoreTransport := exit, os.Args, http.DefaultClient.Transport
	t.Cleanup(func() { exit, os.Args, http.DefaultClient.Transport = restoreExit, restoreArgs, restoreTransport })
	code := -1
	exit = func(status int) { code = status }
	http.DefaultClient.Transport = catalogueOnlyTransport{}
	mainOut := filepath.Join(t.TempDir(), "catalogue.json")
	// A malformed flag as the program name shows main parses only the arguments
	// after it, and the default source is never fetched.
	os.Args = []string{"-no-such-flag", "-source=https://catalogue.test/api.json", "-out=" + mainOut}
	main()
	require.Equal(t, 0, code)
	require.FileExists(t, mainOut)
}

// catalogueOnlyTransport serves the upstream fixture for catalogue.test and
// fails every other request, so a test reaches no network.
type catalogueOnlyTransport struct{}

func (catalogueOnlyTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Host != "catalogue.test" {
		return nil, errors.New("no network in tests")
	}
	return &http.Response{
		Status: "200 OK", StatusCode: http.StatusOK, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(upstreamFixture)), Request: request,
	}, nil
}

func TestRefreshKeepsThePinWhenTheDocumentHasNoProvider(t *testing.T) {
	t.Parallel()
	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		_, _ = writer.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	out := filepath.Join(t.TempDir(), "catalogue.json")
	require.NoError(t, os.WriteFile(out, []byte("previous pin"), 0o644))

	err := refresh(server.Client(), server.URL+"/api.json", out)

	require.ErrorContains(t, err, "no provider")
	require.Error(t, errors.Unwrap(err), "the refusal wraps the parse error")
	previous, readErr := os.ReadFile(out)
	require.NoError(t, readErr)
	require.Equal(t, "previous pin", string(previous))
}
