package agent

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestOpencode2VersionURLUsesUpdateAPI guards against resolving the version
// from an npm dist-tag: the deprecated @opencode-ai/cli beta tarball ships
// bin/opencode2, which the v2 installer (expecting bin/opencode) cannot
// install. Resolution must mirror the v2 installer's own source, the update
// API's "latest" channel.
func TestOpencode2VersionURLUsesUpdateAPI(t *testing.T) {
	if !strings.Contains(opencode2UpdateAPIURL, "opencode.ai/update/api/latest/cli/npm") {
		t.Errorf("opencode2UpdateAPIURL = %q, want the update API latest channel", opencode2UpdateAPIURL)
	}
	if strings.Contains(opencode2UpdateAPIURL, "registry.npmjs.org") {
		t.Errorf("opencode2UpdateAPIURL = %q must not read an npm dist-tag", opencode2UpdateAPIURL)
	}
}

// overrideOpenCode2VersionURL swaps opencode2UpdateAPIURL for the duration of
// a test. It returns a restore func.
func overrideOpenCode2VersionURL(url string) func() {
	orig := opencode2UpdateAPIURL
	opencode2UpdateAPIURL = url
	return func() { opencode2UpdateAPIURL = orig }
}

func TestOpencode2LatestVersionReadsUpdateAPI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(
			[]byte(`{"channel":"latest","name":"cli","version":"2.0.32","metadata":{"package":"@opencode/cli"}}`),
		)
	}))
	t.Cleanup(srv.Close)
	restore := overrideOpenCode2VersionURL(srv.URL)
	t.Cleanup(restore)

	got, err := latestOpenCode2Version(context.Background())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "2.0.32" {
		t.Errorf("latestOpenCode2Version() = %q, want 2.0.32", got)
	}
}

func TestOpencode2LatestVersionNon200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	restore := overrideOpenCode2VersionURL(srv.URL)
	t.Cleanup(restore)

	if _, err := latestOpenCode2Version(context.Background()); err == nil {
		t.Fatal("expected error on non-200 response")
	}
}

func TestOpencode2LatestVersionDecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("not json"))
	}))
	t.Cleanup(srv.Close)
	restore := overrideOpenCode2VersionURL(srv.URL)
	t.Cleanup(restore)

	if _, err := latestOpenCode2Version(context.Background()); err == nil {
		t.Fatal("expected error on undecodable response")
	}
}

func TestOpencode2LatestVersionEmptyVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"version":""}`))
	}))
	t.Cleanup(srv.Close)
	restore := overrideOpenCode2VersionURL(srv.URL)
	t.Cleanup(restore)

	if _, err := latestOpenCode2Version(context.Background()); err == nil {
		t.Fatal("expected error for empty version")
	}
}

func TestIsOpenCode2PreGABeta(t *testing.T) {
	for _, tc := range []struct {
		version string
		want    bool
	}{
		{version: "0.0.0-beta-18866", want: true},
		{version: "v0.0.0-beta-5", want: true},
		{version: "2.2.6", want: false},
		{version: "v2.2.6", want: false},
		{version: "0.0.0", want: false},
		{version: "", want: false},
	} {
		if got := isOpenCode2PreGABeta(tc.version); got != tc.want {
			t.Errorf("isOpenCode2PreGABeta(%q) = %v, want %v", tc.version, got, tc.want)
		}
	}
}
